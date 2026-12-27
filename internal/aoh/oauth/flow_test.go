package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/db"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
)

func TestMain(m *testing.M) {
	if err := db.InitTestTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	secretstore.SetBackend(secretstoretest.New())
	os.Exit(m.Run())
}

const (
	testSecret   = "client-secret-canary"
	testVerifier = "never-in-peer"
	testToken    = "token-canary"
)

type oneRing struct{ k peer.WorkspaceKey }

func (r oneRing) Key(e uint32) (peer.WorkspaceKey, bool) { return r.k, e == r.k.Epoch }
func (r oneRing) Current() (peer.WorkspaceKey, bool)     { return r.k, true }

// world is a relay with one peer zone, the AOH and the Mac each holding
// their own TransportZone over it, and a relay clock the test moves.
type world struct {
	f        *memfake.Fake
	zoneName string
	key      peer.WorkspaceKey
	mu       sync.Mutex
	now      time.Time
	aoh, mac *TransportZone
	host     *Host
	prov     *fakeProvider
	logs     []string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{key: peer.NewWorkspaceKey(), now: time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC), zoneName: transport.PeerZone("link-1")}
	w.f = memfake.New(transport.KindRelay, func() time.Time { w.mu.Lock(); defer w.mu.Unlock(); return w.now })
	require.NoError(t, w.f.CreatePeerZone(t.Context(), w.zoneName))
	w.aoh = &TransportZone{T: w.f, Zone: w.zoneName, Keys: oneRing{w.key}}
	w.mac = &TransportZone{T: w.f, Zone: w.zoneName, Keys: oneRing{w.key}}
	w.prov = &fakeProvider{email: "owner@example.com"}
	d := db.OpenTestDB(t)
	w.host = &Host{
		Env:       Env{DB: d, WorkspaceDir: t.TempDir(), HubDir: t.TempDir()},
		Zone:      w.aoh,
		Providers: Providers{"google": w.prov},
		Logf:      func(f string, a ...any) { w.mu.Lock(); w.logs = append(w.logs, fmt.Sprintf(f, a...)); w.mu.Unlock() },
	}
	return w
}

func (w *world) advance(d time.Duration) {
	w.mu.Lock()
	w.now = w.now.Add(d)
	w.mu.Unlock()
}

// fakeProvider redeems any code whose verifier matches the challenge it
// was issued for, as a provider does, and stores a google account.
type fakeProvider struct {
	mu       sync.Mutex
	email    string
	redeemed map[string]bool // codes used
	err      error
	verifier string // the verifier it saw last
}

type fakeGrant struct{ email string }

func (g fakeGrant) Key() string     { return "google:" + strings.ToLower(g.email) }
func (g fakeGrant) Display() string { return g.email }
func (g fakeGrant) Store(ctx context.Context, env Env) (string, int64, string, error) {
	var id int64
	err := env.DB.QueryRowContext(ctx, `SELECT id FROM google_accounts WHERE email = ?`, g.email).Scan(&id)
	if err == sql.ErrNoRows {
		res, err := env.DB.ExecContext(ctx, `INSERT INTO google_accounts (email, label, client_id, calendar_enabled, gmail_enabled) VALUES (?, '', '', 1, 1)`, g.email)
		if err != nil {
			return "", 0, "", err
		}
		id, _ = res.LastInsertId()
	} else if err != nil {
		return "", 0, "", err
	}
	if err := os.WriteFile(filepath.Join(env.WorkspaceDir, fmt.Sprintf("google_token_%d.json", id)), []byte(testToken), 0o600); err != nil {
		return "", 0, "", err
	}
	return "google", id, strings.ToLower(g.email), nil
}

func (p *fakeProvider) Exchange(_ context.Context, _ Env, r Redeem) (Grant, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return nil, p.err
	}
	if p.redeemed == nil {
		p.redeemed = map[string]bool{}
	}
	if p.redeemed[r.Code] {
		return nil, fmt.Errorf("invalid_grant: %w", ErrCodeRejected)
	}
	p.redeemed[r.Code] = true
	p.verifier = r.Verifier
	return fakeGrant{p.email}, nil
}

// macBrowser answers the AOH's request with a code and the state, the way
// the provider's redirect does; it checks the AOH sent a challenge.
func macBrowser(t *testing.T, code string, stateOverride string) Browser {
	return func(_ context.Context, req RequestRecord) (CodeRecord, error) {
		assert.NotEmpty(t, req.CodeChallenge)
		assert.Equal(t, "S256", req.ChallengeMethod)
		st := req.State
		if stateOverride != "" {
			st = stateOverride
		}
		return CodeRecord{Code: code, State: st}, nil
	}
}

// runSignin runs the Mac's sign-in while the AOH ticks.
func (w *world) runSignin(t *testing.T, start ClientRecord, b Browser) (RequestRecord, []Event, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var mu sync.Mutex
	var events []Event
	done := make(chan struct{})
	var req RequestRecord
	var err error
	go func() {
		defer close(done)
		req, err = Signin{Zone: w.mac, Start: start, Browse: b, Poll: 5 * time.Millisecond, Progress: func(e Event) { mu.Lock(); events = append(events, e); mu.Unlock() }}.Run(ctx)
	}()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-done:
			// One more tick so the AOH sees the Mac's records gone.
			_ = w.host.Tick(ctx)
			mu.Lock()
			defer mu.Unlock()
			return req, events, err
		case <-tick.C:
			_ = w.host.Tick(ctx)
		}
	}
}

func googleStart() ClientRecord {
	return ClientRecord{Kind: KindProvider, Provider: "google", Redirect: "http://127.0.0.1:18501/callback",
		Client: Client{ID: "client-id", Secret: testSecret}}
}

// allRecords reads every record of the zone opened, by name.
func (w *world) allRecords(t *testing.T) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	b, err := w.f.Changes(t.Context(), w.zoneName, 0)
	require.NoError(t, err)
	for _, c := range b.Changed {
		plain, err := peer.Open(oneRing{w.key}, c.Name, c.Envelope)
		require.NoError(t, err)
		out[c.Name] = plain
	}
	return out
}

func TestAOHOAuthSigninRedeemsAndVerifies(t *testing.T) {
	w := newWorld(t)
	req, events, err := w.runSignin(t, googleStart(), macBrowser(t, "code-1", ""))
	require.NoError(t, err)
	assert.Equal(t, StatusRedeemed, req.Status)
	assert.Equal(t, "owner@example.com", req.Account)
	var steps []string
	for _, e := range events {
		steps = append(steps, e.Step)
	}
	assert.Equal(t, []string{"started", "authorize", "code_sent", "redeemed"}, steps)

	// The account is mapped (accounts.Verify ran).
	var key string
	require.NoError(t, w.host.Env.DB.QueryRow(`SELECT account_key FROM handback_account_map WHERE account_source = 'google'`).Scan(&key))
	assert.Equal(t, "google:owner@example.com", key)
	// The verifier the provider saw matches no record and the flow is gone
	// from the zone and from the AOH's disk.
	assert.NotEmpty(t, w.prov.verifier)
	assert.Empty(t, w.allRecords(t), "every record of the flow deleted")
	ids, err := newPendingStore(w.host.Env.HubDir).list()
	require.NoError(t, err)
	assert.Empty(t, ids)
}

// TestAOHOAuthPeerPayloadHasNoVerifier decodes every peer record written
// during a sign-in: no verifier, no token; the client secret only inside
// the client record; a code with a wrong state is refused.
func TestAOHOAuthPeerPayloadHasNoVerifier(t *testing.T) {
	w := newWorld(t)
	// Record every record as it is saved.
	seen := map[string][]string{}
	var mu sync.Mutex
	w.mac = &TransportZone{T: recordingT{Transport: w.f, key: w.key, seen: seen, mu: &mu}, Zone: w.zoneName, Keys: oneRing{w.key}}
	w.aoh.T = recordingT{Transport: w.f, key: w.key, seen: seen, mu: &mu}
	req, _, err := w.runSignin(t, googleStart(), macBrowser(t, "code-1", ""))
	require.NoError(t, err)
	require.Equal(t, StatusRedeemed, req.Status)

	verifier := w.prov.verifier
	require.NotEmpty(t, verifier)
	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, seen)
	for name, plains := range seen {
		for _, p := range plains {
			assert.NotContains(t, p, verifier, name)
			assert.NotContains(t, p, testToken, name)
			if !strings.HasSuffix(name, "/client") {
				assert.NotContains(t, p, testSecret, name)
			}
		}
	}

	// A wrong state is refused, nothing redeemed.
	w2 := newWorld(t)
	req, _, err = w2.runSignin(t, googleStart(), macBrowser(t, "code-2", "forged-state"))
	require.NoError(t, err)
	assert.Equal(t, StatusFailed, req.Status)
	assert.Equal(t, ReasonStateMismatch, req.Reason)
	assert.Empty(t, w2.prov.verifier, "no redeem on a wrong state")
}

// recordingT records the opened plaintext of every saved record.
type recordingT struct {
	transport.Transport
	key  peer.WorkspaceKey
	seen map[string][]string
	mu   *sync.Mutex
}

func (r recordingT) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	r.mu.Lock()
	for _, it := range items {
		plain, err := peer.Open(oneRing{r.key}, it.Record.WireName(), it.Record.Envelope())
		if err == nil {
			r.seen[it.Record.WireName()] = append(r.seen[it.Record.WireName()], string(plain))
		}
	}
	r.mu.Unlock()
	return r.Transport.Save(ctx, items)
}

func TestAOHOAuthRequestExpires(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	buf, _ := json.Marshal(googleStart().withFormat())
	n, _ := NewFlowID()
	require.NoError(t, w.mac.Put(ctx, ClientName(n), buf))
	require.NoError(t, w.host.Tick(ctx))
	recs := w.allRecords(t)
	require.Contains(t, recs, RequestName(n), "the AOH answered")
	ids, _ := newPendingStore(w.host.Env.HubDir).list()
	require.Equal(t, []string{n}, ids)

	// The Mac crashed: no code. Ten minutes of relay time later the AOH
	// cleans the flow, the Mac's records included.
	w.advance(FlowTTL)
	require.NoError(t, w.host.Tick(ctx))
	assert.Empty(t, w.allRecords(t))
	ids, _ = newPendingStore(w.host.Env.HubDir).list()
	assert.Empty(t, ids)

	// A Mac that sees its flow expire reports ErrFlowExpired.
	w2 := newWorld(t)
	_, err := Signin{Zone: w2.mac, Start: googleStart(), Poll: time.Millisecond, Browse: func(context.Context, RequestRecord) (CodeRecord, error) {
		t.Fatal("no request, no browser")
		return CodeRecord{}, nil
	}, Progress: func(e Event) {
		if e.Step == "started" {
			w2.advance(FlowTTL)
		}
	}}.Run(ctx)
	assert.ErrorIs(t, err, ErrFlowExpired)
}

func (c ClientRecord) withFormat() ClientRecord { c.Format = Format; return c }

// A crash of the AOH between the flow file and the request record: the
// next tick writes the same challenge again.
func TestAOHOAuthCrashBeforeRequestRewritesSameChallenge(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	buf, _ := json.Marshal(googleStart().withFormat())
	n, _ := NewFlowID()
	require.NoError(t, w.mac.Put(ctx, ClientName(n), buf))
	require.NoError(t, w.host.Tick(ctx))
	var first RequestRecord
	require.NoError(t, json.Unmarshal(w.allRecords(t)[RequestName(n)], &first))
	// Lose the request record (the save did not land).
	_, err := w.f.Delete(ctx, w.zoneName, []transport.DeleteItem{{Name: RequestName(n)}})
	require.NoError(t, err)
	require.NoError(t, w.host.Tick(ctx))
	var again RequestRecord
	require.NoError(t, json.Unmarshal(w.allRecords(t)[RequestName(n)], &again))
	assert.Equal(t, first, again)
}

// A crash after the code is redeemed and before the status is written:
// the outcome in the flow file is written again, the code never redeemed
// twice. A crash before the redeem: the code is redeemed once on restart.
func TestAOHOAuthCrashAfterRedeemWritesStatusOnce(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	buf, _ := json.Marshal(googleStart().withFormat())
	n, _ := NewFlowID()
	require.NoError(t, w.mac.Put(ctx, ClientName(n), buf))
	require.NoError(t, w.host.Tick(ctx))
	var req RequestRecord
	require.NoError(t, json.Unmarshal(w.allRecords(t)[RequestName(n)], &req))
	code, _ := json.Marshal(CodeRecord{Format: Format, Code: "code-1", State: req.State})
	require.NoError(t, w.mac.Put(ctx, CodeName(n), code))

	// The status save fails once (the host closes after the redeem).
	w.f.FailNext("save", fmt.Errorf("closed"))
	require.Error(t, w.host.Tick(ctx))
	p, ok, err := newPendingStore(w.host.Env.HubDir).load(n)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, StatusRedeemed, p.Status)
	assert.Empty(t, p.Verifier, "the verifier goes once used")

	require.NoError(t, w.host.Tick(ctx))
	require.NoError(t, json.Unmarshal(w.allRecords(t)[RequestName(n)], &req))
	assert.Equal(t, StatusRedeemed, req.Status)
	assert.Len(t, w.prov.redeemed, 1)
}

// The provider refuses a code (single-use, used before a crash): the flow
// fails code_rejected so the screen offers a retry.
func TestAOHOAuthCodeRejectedOffersRetry(t *testing.T) {
	w := newWorld(t)
	w.prov.err = fmt.Errorf("invalid_grant: %w", ErrCodeRejected)
	req, _, err := w.runSignin(t, googleStart(), macBrowser(t, "code-1", ""))
	require.NoError(t, err)
	assert.Equal(t, StatusFailed, req.Status)
	assert.Equal(t, ReasonCodeRejected, req.Reason)
	var n int
	require.NoError(t, w.host.Env.DB.QueryRow(`SELECT COUNT(*) FROM google_accounts`).Scan(&n))
	assert.Zero(t, n)
}

// A grant of another identity than the Mac's account is refused and not
// stored.
func TestAOHOAuthIdentityMismatchNotStored(t *testing.T) {
	w := newWorld(t)
	start := googleStart()
	start.ExpectKey = "google:someone-else@example.com"
	req, _, err := w.runSignin(t, start, macBrowser(t, "code-1", ""))
	require.NoError(t, err)
	assert.Equal(t, ReasonIdentityMismatch, req.Reason)
	var n int
	require.NoError(t, w.host.Env.DB.QueryRow(`SELECT COUNT(*) FROM google_accounts`).Scan(&n))
	assert.Zero(t, n)
}

// The owner cancels in the browser; an unknown provider; a bad record.
func TestAOHOAuthFailuresEndTheFlow(t *testing.T) {
	w := newWorld(t)
	req, _, err := w.runSignin(t, googleStart(), func(_ context.Context, r RequestRecord) (CodeRecord, error) {
		return CodeRecord{Error: "access_denied", State: r.State}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, ReasonDenied, req.Reason)

	start := googleStart()
	start.Provider = "nope"
	req, _, err = w.runSignin(t, start, nil)
	require.NoError(t, err)
	assert.Equal(t, ReasonUnknownProvider, req.Reason)

	start = googleStart()
	start.Redirect = ""
	req, _, err = w.runSignin(t, start, nil)
	require.NoError(t, err)
	assert.Equal(t, ReasonBadRequest, req.Reason)
	assert.Empty(t, w.allRecords(t))
}

// TestFILES01_AOHOAuthLogsNoCodes: the AOH's log lines carry classes only,
// never a code, a state, a verifier or a provider's message.
func TestFILES01_AOHOAuthLogsNoCodes(t *testing.T) {
	w := newWorld(t)
	w.prov.err = fmt.Errorf("provider said code=secret-code-canary token=%s: %w", testToken, ErrCodeRejected)
	var state string
	req, _, err := w.runSignin(t, googleStart(), func(_ context.Context, r RequestRecord) (CodeRecord, error) {
		state = r.State
		return CodeRecord{Code: "secret-code-canary", State: r.State}, nil
	})
	require.NoError(t, err)
	require.Equal(t, StatusFailed, req.Status)
	require.NotEmpty(t, state)
	w.mu.Lock()
	defer w.mu.Unlock()
	require.NotEmpty(t, w.logs)
	for _, l := range w.logs {
		assert.NotContains(t, l, "secret-code-canary")
		assert.NotContains(t, l, testToken)
		assert.NotContains(t, l, state)
	}
}

func TestParseName(t *testing.T) {
	n := strings.Repeat("a", 32)
	for name, want := range map[string]string{RequestName(n): PartRequest, ClientName(n): PartClient, CodeName(n): PartCode} {
		got, part, ok := ParseName(name)
		require.True(t, ok, name)
		assert.Equal(t, n, got)
		assert.Equal(t, want, part)
	}
	for _, bad := range []string{"oauth/x", "oauth/" + n + "/other", "lease", "oauth/" + strings.Repeat("A", 32)} {
		_, _, ok := ParseName(bad)
		assert.False(t, ok, bad)
	}
}
