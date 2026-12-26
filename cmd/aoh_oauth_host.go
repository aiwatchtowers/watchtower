package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"strings"
	"time"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/caldav"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/externalmcp"
	"watchtower/internal/mcpoauth"
)

// The AOH's side of a sign-in (Task 24): the adapters oauth.Host calls to
// register, redeem and store on this host. They reuse main's add-account
// paths, so a row signed in on the AOH looks like one added there by hand.

// aohMCPSigner signs a Quick Connection in on the AOH.
type aohMCPSigner struct{ cfg *config.Config }

// Register discovers the server and registers the AOH's own public client
// with the Mac's loopback redirect. The metadata goes into the flow file
// (meta) so Exchange need not discover again.
func (s aohMCPSigner) Register(ctx context.Context, _ oauth.Env, srv oauth.MCPServer, redirect string) (oauth.Authorize, oauth.Client, []byte, error) {
	// The name and the policy are checked before the server is contacted:
	// a refused connection is never discovered, registered or redeemed.
	if name := (aohMCPGrant{srv: srv}).connName(); externalmcp.ReservedName(name) {
		return oauth.Authorize{}, oauth.Client{}, nil, fmt.Errorf("connection name %q: %w", name, errReservedName)
	}
	if err := connectionPolicyError(srv.Name, "http", srv.URL, ""); err != nil {
		return oauth.Authorize{}, oauth.Client{}, nil, err
	}
	md, err := mcpoauth.Discover(ctx, srv.URL)
	if err != nil {
		return oauth.Authorize{}, oauth.Client{}, nil, err
	}
	if md.RegistrationEndpoint == "" {
		return oauth.Authorize{}, oauth.Client{}, nil, oauth.ErrRegistrationUnsupported
	}
	id, secret, err := mcpoauth.Register(ctx, md, redirect)
	if err != nil {
		return oauth.Authorize{}, oauth.Client{}, nil, err
	}
	meta, err := json.Marshal(md)
	if err != nil {
		return oauth.Authorize{}, oauth.Client{}, nil, err
	}
	az := oauth.Authorize{Endpoint: md.AuthorizationEndpoint, ClientID: id, Resource: srv.URL}
	return az, oauth.Client{ID: id, Secret: secret}, meta, nil
}

// Exchange redeems the code with the AOH's verifier.
func (s aohMCPSigner) Exchange(ctx context.Context, _ oauth.Env, srv oauth.MCPServer, meta []byte, r oauth.Redeem) (oauth.Grant, error) {
	var md mcpoauth.Metadata
	if err := json.Unmarshal(meta, &md); err != nil {
		return nil, fmt.Errorf("flow metadata: %w", err)
	}
	tok, err := mcpoauth.ExchangeCode(ctx, &md, r.Client.ID, r.Client.Secret, r.Code, r.Redirect, r.Verifier, srv.URL)
	if errors.Is(err, mcpoauth.ErrInvalidGrant) {
		return nil, oauth.ErrCodeRejected
	}
	if err != nil {
		return nil, err
	}
	g := &externalmcp.OAuthGrant{
		AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken,
		TokenEndpoint: md.TokenEndpoint, ClientID: r.Client.ID, ClientSecret: r.Client.Secret,
		Scope: tok.Scope, Resource: srv.URL, RevocationEndpoint: md.RevocationEndpoint,
	}
	if tok.ExpiresIn > 0 {
		g.ExpiresAt = mcpoauth.Now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	return aohMCPGrant{cfg: s.cfg, srv: srv, grant: g}, nil
}

type aohMCPGrant struct {
	cfg   *config.Config
	srv   oauth.MCPServer
	grant *externalmcp.OAuthGrant
}

func (g aohMCPGrant) Key() string { return "" } // a connection, no account

func (g aohMCPGrant) Display() string {
	if g.srv.Name != "" {
		return g.srv.Name
	}
	if u, err := url.Parse(g.srv.URL); err == nil {
		return u.Host
	}
	return ""
}

// connName is the connection's name on the AOH: the Mac's, or the
// server's host.
func (g aohMCPGrant) connName() string {
	if g.srv.Name != "" {
		return g.srv.Name
	}
	return g.Display()
}

// Store finds the connection by its name and URL or adds it, then saves
// the grant under the secret's lock as `connections oauth` does. A retried
// Store (a crash after it) finds the row it added: no second connection.
// Two connections at one URL under different names stay two: the match
// is on both.
func (g aohMCPGrant) Store(ctx context.Context, env oauth.Env) (string, int64, string, error) {
	name := g.connName()
	if externalmcp.ReservedName(name) {
		return "", 0, "", fmt.Errorf("connection name %q: %w", name, errReservedName)
	}
	conns, err := env.DB.ListExternalConnections()
	if err != nil {
		return "", 0, "", err
	}
	var id int64
	for _, c := range conns {
		// A URL and a name: a stdio connection has no URL.
		if c.URL == g.srv.URL && c.Name == name {
			id = c.ID
			break
		}
	}
	if id == 0 {
		if id, err = env.DB.InsertExternalConnection(db.ExternalConnection{Name: name, Kind: "http", URL: g.srv.URL}); err != nil {
			return "", 0, "", err
		}
		if g.srv.AllowedTools != nil {
			if err := env.DB.SetExternalConnectionAllowTools(id, g.srv.AllowedTools); err != nil {
				return "", 0, "", err
			}
		}
	}
	store := externalmcp.NewSecretStore(env.WorkspaceDir, id)
	lockCtx, cancel := context.WithTimeout(ctx, oauthLockWait)
	defer cancel()
	unlock, err := store.Lock(lockCtx)
	if err != nil {
		return "", 0, "", err
	}
	secret, err := loadOrInitSecret(store)
	if err == nil {
		secret.OAuth = g.grant
		err = store.Save(secret)
	}
	unlock()
	if err != nil {
		return "", 0, "", err
	}
	if err := env.DB.SetExternalConnectionEnabled(id, true); err != nil {
		return "", 0, "", err
	}
	if err := env.DB.SetExternalConnectionStatus(id, "ok", ""); err != nil {
		return "", 0, "", err
	}
	if g.cfg != nil {
		refreshToolsAfterEnable(io.Discard, io.Discard, g.cfg, env.DB, id)
	}
	return "", id, "", nil
}

// aohICSAdder adds an ICS feed on the AOH, as `caldav add-ics` does.
type aohICSAdder struct{}

func (aohICSAdder) Add(ctx context.Context, env oauth.Env, feed oauth.ICSFeed) (oauth.Grant, error) {
	cal, err := caldav.FetchICS(ctx, feed.URL)
	if err != nil {
		return nil, fmt.Errorf("fetching the feed: %w", err)
	}
	hint := ""
	if p := cal.Props.Get("X-WR-CALNAME"); p != nil {
		if text, err := p.Text(); err == nil {
			hint = text
		}
	}
	return aohICSGrant{feed: feed, hint: hint}, nil
}

type aohICSGrant struct {
	feed oauth.ICSFeed
	hint string
}

func (g aohICSGrant) Key() string { return accounts.ICSKey(g.feed.URL) }

func (g aohICSGrant) Display() string {
	if g.feed.Name != "" {
		return g.feed.Name
	}
	return db.ICSAccountLabel(g.hint, g.feed.URL)
}

// Store reuses an ICS account whose saved feed URL is this one (a retried
// Store after a crash, or the feed added before), else adds it. The
// identity is the feed URL: accounts.Verify keys it by its hash. An ICS
// account with no saved credentials is another feed; one whose credentials cannot be
// read fails the Store with nothing added, since it may be this feed
// (a second account for it would sync it twice).
func (g aohICSGrant) Store(_ context.Context, env oauth.Env) (string, int64, string, error) {
	accts, err := env.DB.ListCalendarAccounts()
	if err != nil {
		return "", 0, "", err
	}
	want := strings.TrimSpace(g.feed.URL)
	for _, a := range accts {
		if a.Provider != "ics" {
			continue
		}
		creds, err := caldav.NewCredentialStore(env.WorkspaceDir, a.ID).Load()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", 0, "", fmt.Errorf("reading the feed of calendar account %d: %w", a.ID, err)
		}
		if creds != nil && strings.TrimSpace(creds.FeedURL) == want {
			return "calendar", a.ID, g.feed.URL, nil
		}
	}
	id, err := createCalendarAccountWithCredentials(env.DB, env.WorkspaceDir, db.CalendarAccount{
		Provider: "ics", Label: g.feed.Name, LabelHint: db.ICSAccountLabel(g.hint, g.feed.URL),
	}, &caldav.Credentials{FeedURL: g.feed.URL}, io.Discard)
	if err != nil {
		return "", 0, "", err
	}
	return "calendar", id, g.feed.URL, nil
}
