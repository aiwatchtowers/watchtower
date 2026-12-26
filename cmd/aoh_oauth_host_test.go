package cmd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/oauth"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/caldav"
	"watchtower/internal/calendar"
	"watchtower/internal/db"
	"watchtower/internal/dpop"
	"watchtower/internal/externalmcp"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/policy/policytest"
)

type aohTestRing struct{ k peer.WorkspaceKey }

func (r aohTestRing) Key(e uint32) (peer.WorkspaceKey, bool) { return r.k, e == r.k.Epoch }
func (r aohTestRing) Current() (peer.WorkspaceKey, bool)     { return r.k, true }

// aohSigninWorld is a relay with one peer zone, the AOH's host as the
// runner builds it (aohOAuthHost) and the Mac's view of the zone.
type aohSigninWorld struct {
	f    *memfake.Fake
	zone string
	key  peer.WorkspaceKey
	mac  *oauth.TransportZone
	host *oauth.Host
	ws   string
	db   *db.DB
}

func newAOHSigninWorld(t *testing.T) *aohSigninWorld {
	t.Helper()
	d := writeActionsConfig(t)
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	w := &aohSigninWorld{key: peer.NewWorkspaceKey(), zone: transport.PeerZone("link-1"), db: d, ws: cfg.WorkspaceDir()}
	w.f = memfake.New(transport.KindRelay, time.Now)
	require.NoError(t, w.f.CreatePeerZone(t.Context(), w.zone))
	w.mac = &oauth.TransportZone{T: w.f, Zone: w.zone, Keys: aohTestRing{w.key}}
	w.host = aohOAuthHost(cfg, d, t.TempDir(), &oauth.TransportZone{T: w.f, Zone: w.zone, Keys: aohTestRing{w.key}})
	return w
}

// run drives the Mac's sign-in while the AOH ticks.
func (w *aohSigninWorld) run(t *testing.T, start oauth.ClientRecord, b oauth.Browser) (oauth.RequestRecord, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	done := make(chan struct{})
	var req oauth.RequestRecord
	var err error
	go func() {
		defer close(done)
		req, err = oauth.Signin{Zone: w.mac, Start: start, Browse: b, Poll: 5 * time.Millisecond}.Run(ctx)
	}()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-done:
			_ = w.host.Tick(ctx)
			return req, err
		case <-tick.C:
			_ = w.host.Tick(ctx)
		}
	}
}

// records opens every record the zone ever held (the relay's change log).
func (w *aohSigninWorld) records(t *testing.T) []string {
	t.Helper()
	b, err := w.f.Changes(t.Context(), w.zone, 0)
	require.NoError(t, err)
	var out []string
	for _, c := range b.Changed {
		plain, err := peer.Open(aohTestRing{w.key}, c.Name, c.Envelope)
		require.NoError(t, err)
		out = append(out, string(plain))
	}
	return out
}

func mcpStart(serverURL string) oauth.ClientRecord {
	return oauth.ClientRecord{Kind: oauth.KindMCP, Redirect: "http://127.0.0.1:18541/callback",
		MCP: &oauth.MCPServer{Name: "tracker", URL: serverURL}}
}

// TestAOHMcpSigninRegistersOnAOH: the AOH registers its own client with the
// Mac's redirect, redeems the code and keeps the grant in its own secret
// file; no token reaches peer, and the connection is added and enabled.
func TestAOHMcpSigninRegistersOnAOH(t *testing.T) {
	w := newAOHSigninWorld(t)
	as := newConnectionsFakeOAuthServer(t)
	var authorize oauth.RequestRecord
	req, err := w.run(t, mcpStart(as.server.URL+"/mcp"), func(_ context.Context, r oauth.RequestRecord) (oauth.CodeRecord, error) {
		authorize = r
		return oauth.CodeRecord{Code: "code-1", State: r.State}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, oauth.StatusRedeemed, req.Status, req.Reason)
	require.NotNil(t, authorize.Authorize)
	assert.Equal(t, "cid", authorize.Authorize.ClientID, "the AOH's own registration")
	assert.Equal(t, as.server.URL+"/authorize", authorize.Authorize.Endpoint)

	conns, err := w.db.ListExternalConnections()
	require.NoError(t, err)
	require.Len(t, conns, 1)
	assert.Equal(t, "tracker", conns[0].Name)
	assert.True(t, conns[0].Enabled)
	sec, err := externalmcp.NewSecretStore(w.ws, conns[0].ID).Load()
	require.NoError(t, err)
	require.NotNil(t, sec.OAuth)
	assert.Equal(t, "refresh-tok", sec.OAuth.RefreshToken)

	for _, r := range w.records(t) {
		assert.NotContains(t, r, "access-tok")
		assert.NotContains(t, r, "refresh-tok")
	}
}

// TestAOHMcpSigninRegistrationUnsupported: a server without dynamic
// registration ends the flow with its own reason before any browser step;
// nothing is added.
func TestAOHMcpSigninRegistrationUnsupported(t *testing.T) {
	w := newAOHSigninWorld(t)
	as := newConnectionsFakeOAuthServer(t)
	as.NoRegistrationEndpoint = true
	req, err := w.run(t, mcpStart(as.server.URL+"/mcp"), func(context.Context, oauth.RequestRecord) (oauth.CodeRecord, error) {
		t.Error("the browser opened for a server the AOH cannot register with")
		return oauth.CodeRecord{}, errors.New("unexpected")
	})
	require.NoError(t, err)
	assert.Equal(t, oauth.StatusFailed, req.Status)
	assert.Equal(t, oauth.ReasonRegistrationUnsup, req.Reason)
	conns, err := w.db.ListExternalConnections()
	require.NoError(t, err)
	assert.Empty(t, conns)
}

// TestAOHGoogleExchangeMapsErrors: a token endpoint without DPoP, and a
// used code, end with their own reasons; nothing is stored.
func TestAOHGoogleExchangeMapsErrors(t *testing.T) {
	orig := aohGoogleComplete
	t.Cleanup(func() { aohGoogleComplete = orig })
	env := oauth.Env{HubDir: t.TempDir()}
	for _, tc := range []struct {
		err  error
		want error
	}{
		{fmt.Errorf("redeem: %w", dpop.ErrUnsupported), oauth.ErrDPoPUnsupported},
		{errors.New(`token endpoint: 400 {"error":"invalid_grant"}`), oauth.ErrCodeRejected},
	} {
		aohGoogleComplete = func(_ context.Context, cfg calendar.GoogleOAuthConfig, _, _, _ string) (*calendar.OAuthToken, error) {
			assert.NotNil(t, cfg.DPoP, "the AOH redeems under its DPoP key")
			return nil, tc.err
		}
		_, err := aohGoogle{}.Exchange(t.Context(), env, oauth.Redeem{Client: oauth.Client{ID: "cid"}, Code: "c", Verifier: "v"})
		assert.ErrorIs(t, err, tc.want)
	}
}

// TestAOHGoogleStoreTwiceOneRow: a Store retried after a crash finds the
// row it added (same address, any case): one account, token saved, ok.
func TestAOHGoogleStoreTwiceOneRow(t *testing.T) {
	d := writeActionsConfig(t)
	env := oauth.Env{DB: d, WorkspaceDir: t.TempDir(), HubDir: t.TempDir()}
	g := aohGoogleGrant{cfg: calendar.GoogleOAuthConfig{ClientID: "cid", ClientSecret: "cs"},
		token: &calendar.OAuthToken{AccessToken: "at", RefreshToken: "rt", TokenType: "DPoP"}, email: "Owner@example.com", cal: true}
	src, id1, ident, err := g.Store(t.Context(), env)
	require.NoError(t, err)
	assert.Equal(t, "google", src)
	assert.Equal(t, "Owner@example.com", ident)
	g.email = "owner@example.com"
	g.cfg.ClientID = "cid-2" // signed in again with another client
	_, id2, _, err := g.Store(t.Context(), env)
	require.NoError(t, err)
	assert.Equal(t, id1, id2)
	accts, err := d.ListGoogleAccounts()
	require.NoError(t, err)
	require.Len(t, accts, 1)
	assert.Equal(t, "ok", accts[0].Status)
	assert.Equal(t, "cid-2", accts[0].ClientID, "the row refreshes with its new grant's client")
	assert.Equal(t, "google:owner@example.com", g.Key())
}

// TestAOHGoogleStorePurgeDuringSignInRefused (#2521 on the AOH): a purge of
// the row that runs to its end after Store's first check refuses the grant
// under the token lock — no token saved, no ok written.
func TestAOHGoogleStorePurgeDuringSignInRefused(t *testing.T) {
	d := writeActionsConfig(t)
	env := oauth.Env{DB: d, WorkspaceDir: t.TempDir(), HubDir: t.TempDir()}
	g := aohGoogleGrant{cfg: calendar.GoogleOAuthConfig{ClientID: "cid", ClientSecret: "cs"},
		token: &calendar.OAuthToken{AccessToken: "at", RefreshToken: "rt"}, email: "owner@example.com", cal: true}
	_, id, _, err := g.Store(t.Context(), env)
	require.NoError(t, err)

	onLoginPurgeCheckAt(t, "google", id, 1, func(string) string {
		startAndFinishPurge(t, d, env.WorkspaceDir, "google", id)
		backdatePurge(t, d, "google", id)
		return earlierCheck
	})
	g.token = &calendar.OAuthToken{AccessToken: "stale", RefreshToken: "rt"}
	_, _, _, err = g.Store(t.Context(), env)
	require.ErrorIs(t, err, errLoginDuringPurge)
	assert.NotEqual(t, "ok", rowStatus(t, d, "google_accounts", id))
	tok, err := calendar.NewAccountTokenStore(env.WorkspaceDir, id).Load()
	if err == nil {
		assert.NotEqual(t, "stale", tok.AccessToken, "the refused grant saved nothing")
	}
}

// TestAOHICSStoreTwiceOneAccount: the feed already added (or a retried
// Store) is reused; the feed URL is the identity.
func TestAOHICSStoreTwiceOneAccount(t *testing.T) {
	d := writeActionsConfig(t)
	env := oauth.Env{DB: d, WorkspaceDir: t.TempDir()}
	g := aohICSGrant{feed: oauth.ICSFeed{URL: "https://cal.example.com/f.ics", Name: "Team"}}
	src, id1, ident, err := g.Store(t.Context(), env)
	require.NoError(t, err)
	assert.Equal(t, "calendar", src)
	assert.Equal(t, g.feed.URL, ident)
	_, id2, _, err := g.Store(t.Context(), env)
	require.NoError(t, err)
	assert.Equal(t, id1, id2)
	creds, err := caldav.NewCredentialStore(env.WorkspaceDir, id1).Load()
	require.NoError(t, err)
	assert.Equal(t, g.feed.URL, creds.FeedURL)
}

// TestAOHDPoPSignerOnlyWithKeyOrLink: a hub dir with neither the AOH link
// nor the key (the Mac) gets no signer, so its tokens stay bearer; the key
// file alone turns it on, and dpop.For then signs configs that name none.
func TestAOHDPoPSignerOnlyWithKeyOrLink(t *testing.T) {
	dir := t.TempDir()
	assert.Nil(t, aohDPoPSigner(dir))
	require.NoError(t, os.WriteFile(filepath.Join(dir, dpop.KeyFileName), []byte("{}"), 0o600))
	s := aohDPoPSigner(dir)
	require.NotNil(t, s)
	dpop.SetHost(s)
	t.Cleanup(func() { dpop.SetHost(nil) })
	assert.Same(t, s, dpop.For(nil))
	other := dpop.NewSigner(t.TempDir())
	assert.Same(t, other, dpop.For(other), "an explicit signer wins")
	assert.True(t, strings.HasSuffix(filepath.Join(dir, dpop.KeyFileName), "dpop_google.json"))
}

// TestAOHMcpReservedNameRefusedBeforeDiscovery: a reserved connection name
// is refused before the AOH contacts the server, so nothing is discovered,
// registered or redeemed for it.
func TestAOHMcpReservedNameRefusedBeforeDiscovery(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		http.NotFound(w, nil)
	}))
	t.Cleanup(srv.Close)
	_, _, _, err := aohMCPSigner{}.Register(t.Context(), oauth.Env{}, oauth.MCPServer{Name: "Watchtower_x", URL: srv.URL + "/mcp"}, "http://127.0.0.1:1/callback")
	require.ErrorIs(t, err, errReservedName)
	assert.Zero(t, hits, "the server was never contacted")
}

// TestAOHMcpStoreKeepsTwoNamesAtOneURL: two connections at one URL under
// different names are two rows; signing in the second never overwrites
// the first's grant.
func TestAOHMcpStoreKeepsTwoNamesAtOneURL(t *testing.T) {
	d := writeActionsConfig(t)
	env := oauth.Env{DB: d, WorkspaceDir: t.TempDir()}
	url := "https://mcp.example.com/mcp"
	a := aohMCPGrant{srv: oauth.MCPServer{Name: "work", URL: url}, grant: &externalmcp.OAuthGrant{AccessToken: "at-a"}}
	b := aohMCPGrant{srv: oauth.MCPServer{Name: "personal", URL: url}, grant: &externalmcp.OAuthGrant{AccessToken: "at-b"}}
	_, _, _, err := a.Store(t.Context(), env)
	require.NoError(t, err)
	_, _, _, err = b.Store(t.Context(), env)
	require.NoError(t, err)
	conns, err := d.ListExternalConnections()
	require.NoError(t, err)
	require.Len(t, conns, 2)
	for _, c := range conns {
		s, err := externalmcp.NewSecretStore(env.WorkspaceDir, c.ID).Load()
		require.NoError(t, err)
		require.NotNil(t, s.OAuth)
		want := map[string]string{"work": "at-a", "personal": "at-b"}[c.Name]
		assert.Equal(t, want, s.OAuth.AccessToken, c.Name)
	}
}

// TestAOHSigninMCPPolicyOnTheMac: a Quick Connection the Mac's managed
// policy refuses opens no browser and sends no start record: the plan is
// refused before either.
func TestAOHSigninMCPPolicyOnTheMac(t *testing.T) {
	d := writeActionsConfig(t)
	id, err := d.InsertExternalConnection(db.ExternalConnection{Name: "other", Kind: "http", URL: "https://other.example.com/mcp"})
	require.NoError(t, err)
	listened := false
	old := aohListen
	aohListen = func(string) (net.Listener, error) { listened = true; return nil, errors.New("must not listen") }
	t.Cleanup(func() { aohListen = old })
	policytest.Set(t, map[string]any{"AllowedQuickConnections": []any{"https://mcp.example.com"}})
	_, err = aohSigninMCPPlan(d, id)
	require.Error(t, err)
	assert.False(t, listened, "no loopback listener, no browser")
}

// TestAOHICSStoreUnreadableFeedRefused: an ICS account whose credentials
// file cannot be read may be this very feed, so Store fails and adds no
// second account; one with no credentials file is another feed.
func TestAOHICSStoreUnreadableFeedRefused(t *testing.T) {
	d := writeActionsConfig(t)
	env := oauth.Env{DB: d, WorkspaceDir: t.TempDir()}
	g := aohICSGrant{feed: oauth.ICSFeed{URL: "https://cal.example.com/f.ics", Name: "Team"}}
	_, id, _, err := g.Store(t.Context(), env)
	require.NoError(t, err)
	path := filepath.Join(env.WorkspaceDir, fmt.Sprintf("caldav_credentials_%d.json", id))
	require.NoError(t, os.WriteFile(path, []byte("{"), 0o600))

	_, _, _, err = g.Store(t.Context(), env)
	require.Error(t, err)
	accts, err := d.ListCalendarAccounts()
	require.NoError(t, err)
	assert.Len(t, accts, 1, "no second account for a feed that may be the same")

	require.NoError(t, os.Remove(path))
	_, id2, _, err := g.Store(t.Context(), env)
	require.NoError(t, err)
	assert.NotEqual(t, id, id2, "an account with no credentials file is another feed")
}
