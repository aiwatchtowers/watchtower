package cmd

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/db"
	"watchtower/internal/hub"
)

// scriptHub serves dir's control socket to one connection with script.
func scriptHub(t *testing.T, dir string, script func(dec *json.Decoder, enc *json.Encoder)) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	l, err := net.Listen("unix", filepath.Join(dir, hub.SocketName))
	require.NoError(t, err)
	served := make(chan struct{})
	go func() {
		defer close(served)
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		script(json.NewDecoder(bufio.NewReader(conn)), json.NewEncoder(conn))
	}()
	t.Cleanup(func() { _ = l.Close(); <-served })
}

// aohSigninSeams listens on any free port and replaces the browser with
// visit (nil: no visit).
func aohSigninSeams(t *testing.T, visit func(u *url.URL)) {
	t.Helper()
	origListen, origOpen := aohListen, aohOpenBrowser
	aohListen = func(string) (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }
	aohOpenBrowser = func(raw string) {
		if visit == nil {
			return
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Errorf("browser url: %v", err)
			return
		}
		go visit(u)
	}
	t.Cleanup(func() { aohListen, aohOpenBrowser = origListen, origOpen })
}

// callBack visits the redirect of authorize URL u with query q.
func callBack(t *testing.T, u *url.URL, q url.Values) {
	redirect := u.Query().Get("redirect_uri")
	resp, err := http.Get(redirect + "?" + q.Encode())
	if err != nil {
		t.Errorf("callback: %v", err)
		return
	}
	_ = resp.Body.Close()
}

func googleSigninSetup(t *testing.T) int64 {
	t.Helper()
	database := writeActionsConfig(t)
	t.Setenv("WATCHTOWER_GOOGLE_CLIENT_ID", "cid.example")
	t.Setenv("WATCHTOWER_GOOGLE_CLIENT_SECRET", "csecret")
	id, err := database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true})
	require.NoError(t, err)
	return id
}

func aohJSONLines(t *testing.T, out string) []map[string]any {
	t.Helper()
	var evs []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(l), &m), l)
		evs = append(evs, m)
	}
	return evs
}

// TestAOHSigninGoogleJSONStream: the Mac starts the flow with the
// account's client and key, builds Google's URL from the AOH's challenge
// and state, catches the code on its loopback and hands it over.
func TestAOHSigninGoogleJSONStream(t *testing.T) {
	id := googleSigninSetup(t)
	dir := hubShortDir(t)
	aohSigninSeams(t, func(u *url.URL) {
		assert.Equal(t, testChallenge, u.Query().Get("code_challenge"))
		assert.Equal(t, "S256", u.Query().Get("code_challenge_method"))
		assert.Equal(t, "cid.example", u.Query().Get("client_id"))
		callBack(t, u, url.Values{"code": {"the-code"}, "state": {u.Query().Get("state")}})
	})
	got := make(chan hub.ControlRequest, 2)
	scriptHub(t, dir, func(dec *json.Decoder, enc *json.Encoder) {
		var r hub.ControlRequest
		if dec.Decode(&r) != nil {
			return
		}
		got <- r
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, OK: true})
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, Event: hub.EventAOHSigninStep, OK: true, Reason: "started"})
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, Event: hub.EventAOHSigninStep, OK: true, Reason: "authorize",
			OAuthRequest: &oauth.RequestRecord{State: "st-1", CodeChallenge: testChallenge, Status: oauth.StatusPending}})
		var c hub.ControlRequest
		if dec.Decode(&c) != nil {
			return
		}
		got <- c
		_ = enc.Encode(hub.ControlAnswer{Op: c.Op, OK: true})
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, Event: hub.EventAOHSigninStep, OK: true, Reason: "code_sent"})
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, Event: hub.EventAOHSigninDone, OK: true, Name: "a@example.com"})
		_ = dec.Decode(&c)
	})
	out, err := runAOH(t, "", "signin", "--provider", "google", "--account", itoa(id), "--json", "--stream")
	require.NoError(t, err, out)

	start := <-got
	require.Equal(t, hub.OpAOHSignin, start.Op)
	require.NotNil(t, start.OAuthStart)
	assert.Equal(t, oauth.KindProvider, start.OAuthStart.Kind)
	assert.Equal(t, "google", start.OAuthStart.Provider)
	assert.Equal(t, "google:a@example.com", start.OAuthStart.ExpectKey)
	assert.Equal(t, "cid.example", start.OAuthStart.Client.ID)
	assert.True(t, strings.HasPrefix(start.OAuthStart.Redirect, "http://127.0.0.1:"), start.OAuthStart.Redirect)
	code := <-got
	require.Equal(t, hub.OpAOHSigninCode, code.Op)
	assert.Equal(t, oauth.CodeRecord{Code: "the-code", State: "st-1"}, *code.OAuthCode)

	evs := aohJSONLines(t, out)
	require.Len(t, evs, 4, out)
	assert.Equal(t, "started", evs[0]["event"])
	assert.Equal(t, "authorize", evs[1]["event"])
	assert.Contains(t, evs[1]["url"], "code_challenge="+testChallenge)
	assert.Equal(t, "code_sent", evs[2]["event"])
	assert.Equal(t, map[string]any{"event": "done", "ok": true, "account": "a@example.com"}, evs[3])
	assert.NotContains(t, out, "csecret", "the client secret goes to the hub only")
}

// TestAOHSigninDeniedInBrowser: a cancelled consent hands over the error
// (no code) and the hub's denied end exits 1 with the reason.
func TestAOHSigninDeniedInBrowser(t *testing.T) {
	id := googleSigninSetup(t)
	dir := hubShortDir(t)
	aohSigninSeams(t, func(u *url.URL) {
		callBack(t, u, url.Values{"error": {"access_denied"}, "state": {u.Query().Get("state")}})
	})
	codes := make(chan oauth.CodeRecord, 1)
	scriptHub(t, dir, func(dec *json.Decoder, enc *json.Encoder) {
		var r hub.ControlRequest
		if dec.Decode(&r) != nil {
			return
		}
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, OK: true})
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, Event: hub.EventAOHSigninStep, OK: true, Reason: "authorize",
			OAuthRequest: &oauth.RequestRecord{State: "st-2", CodeChallenge: testChallenge}})
		var c hub.ControlRequest
		if dec.Decode(&c) != nil {
			return
		}
		codes <- *c.OAuthCode
		_ = enc.Encode(hub.ControlAnswer{Op: c.Op, OK: true})
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, Event: hub.EventAOHSigninDone, Error: oauth.ReasonDenied})
		_ = dec.Decode(&c)
	})
	out, err := runAOH(t, "", "signin", "--provider", "google", "--account", itoa(id))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cancelled in the browser")
	select {
	case got := <-codes:
		assert.Equal(t, oauth.CodeRecord{State: "st-2", Error: "access_denied"}, got)
	default:
		t.Fatal("no code record reached the hub")
	}
	assert.Contains(t, out, "Open this URL")
}

// TestAOHSigninHubGoneMidFlow: the hub closing while the browser is open
// ends the command with its own line (the AOH's flow then expires).
func TestAOHSigninHubGoneMidFlow(t *testing.T) {
	id := googleSigninSetup(t)
	dir := hubShortDir(t)
	aohSigninSeams(t, nil)
	scriptHub(t, dir, func(dec *json.Decoder, enc *json.Encoder) {
		var r hub.ControlRequest
		if dec.Decode(&r) != nil {
			return
		}
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, OK: true})
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, Event: hub.EventAOHSigninStep, OK: true, Reason: "authorize",
			OAuthRequest: &oauth.RequestRecord{State: "st-3", CodeChallenge: testChallenge}})
	})
	_, err := runAOH(t, "", "signin", "--provider", "google", "--account", itoa(id), "--no-open")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the hub stopped during the sign-in")
}

// TestAOHSigninNotLinked: no linked AOH is a line of its own.
func TestAOHSigninNotLinked(t *testing.T) {
	id := googleSigninSetup(t)
	dir := hubShortDir(t)
	aohSigninSeams(t, nil)
	scriptHub(t, dir, func(dec *json.Decoder, enc *json.Encoder) {
		var r hub.ControlRequest
		if dec.Decode(&r) != nil {
			return
		}
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, Error: hub.AOHErrNotLinked})
	})
	_, err := runAOH(t, "", "signin", "--provider", "google", "--account", itoa(id))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no always-on host linked")
}

// TestAOHSigninICSNoBrowser: an ICS feed goes in the client record (read
// from stdin, never argv) and has no browser step.
func TestAOHSigninICSNoBrowser(t *testing.T) {
	writeActionsConfig(t)
	dir := hubShortDir(t)
	aohSigninSeams(t, func(*url.URL) { t.Error("an ICS sign-in opened a browser") })
	got := make(chan hub.ControlRequest, 1)
	scriptHub(t, dir, func(dec *json.Decoder, enc *json.Encoder) {
		var r hub.ControlRequest
		if dec.Decode(&r) != nil {
			return
		}
		got <- r
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, OK: true})
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, Event: hub.EventAOHSigninDone, OK: true, Name: "Team"})
		_ = dec.Decode(&r)
	})
	out, err := runAOH(t, "https://cal.example.com/feed/secret.ics\n", "signin", "--ics", "--label", "Team")
	require.NoError(t, err)
	assert.Contains(t, out, "Signed in on the always-on host: Team.")
	r := <-got
	require.NotNil(t, r.OAuthStart.ICS)
	assert.Equal(t, oauth.KindICS, r.OAuthStart.Kind)
	assert.Equal(t, "https://cal.example.com/feed/secret.ics", r.OAuthStart.ICS.URL)
	assert.Empty(t, r.OAuthStart.Redirect)
}

// TestAOHSigninUsage: one selector; --json and --stream together; a
// provider not wired on the AOH is named.
func TestAOHSigninUsage(t *testing.T) {
	writeActionsConfig(t)
	hubShortDir(t)
	for _, args := range [][]string{
		{"signin"},
		{"signin", "--ics", "--connection", "3"},
		{"signin", "--ics", "--json"},
		{"signin", "--provider", "google"},
		{"signin", "--provider", "slack", "--account", "1"},
	} {
		_, err := runAOH(t, "", args...)
		assert.Error(t, err, args)
	}
}

// TestAOHSigninMCPAuthURL: the URL is the AOH's registration plus the
// Mac's redirect; an endpoint that is not https (or loopback http) is
// refused, so a forged request cannot send the browser anywhere.
func TestAOHSigninMCPAuthURL(t *testing.T) {
	challenge := strings.Repeat("c", 43)
	req := oauth.RequestRecord{State: "s", CodeChallenge: challenge,
		Authorize: &oauth.Authorize{Endpoint: "https://as.example.com/authorize?x=1", ClientID: "dyn", Resource: "https://mcp.example.com"}}
	u, err := aohMCPAuthURL(req, "http://127.0.0.1:18541/callback")
	require.NoError(t, err)
	p, err := url.Parse(u)
	require.NoError(t, err)
	q := p.Query()
	assert.Equal(t, "1", q.Get("x"))
	assert.Equal(t, "dyn", q.Get("client_id"))
	assert.Equal(t, challenge, q.Get("code_challenge"))
	assert.Equal(t, "S256", q.Get("code_challenge_method"))
	assert.Equal(t, "https://mcp.example.com", q.Get("resource"))
	assert.Empty(t, q.Get("scope"))

	for _, ep := range []string{"http://as.example.com/authorize", "javascript:alert(1)", ""} {
		req.Authorize.Endpoint = ep
		_, err := aohMCPAuthURL(req, "http://127.0.0.1:18541/callback")
		assert.Error(t, err, ep)
	}

	// No state or no S256 challenge: no URL (the browser never opens a
	// flow without PKCE).
	req.Authorize.Endpoint = "https://as.example.com/authorize"
	for _, r := range []oauth.RequestRecord{
		{State: "", CodeChallenge: challenge, Authorize: req.Authorize},
		{State: "s", CodeChallenge: "", Authorize: req.Authorize},
		{State: "s", CodeChallenge: "short", Authorize: req.Authorize},
	} {
		_, err := aohMCPAuthURL(r, "http://127.0.0.1:18541/callback")
		assert.Error(t, err)
	}
}

// TestAOHAccountsJSON: the Mac's accounts with their host state, a
// host-only sign-in, as_of and relay_now; no secret in the output.
func TestAOHAccountsJSON(t *testing.T) {
	database := writeActionsConfig(t)
	_, err := database.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true})
	require.NoError(t, err)
	_, err = database.CreateGoogleAccount(db.GoogleAccount{Email: "b@example.com", CalendarEnabled: true})
	require.NoError(t, err)
	dir := hubShortDir(t)
	asOf := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	scriptHub(t, dir, func(dec *json.Decoder, enc *json.Encoder) {
		var r hub.ControlRequest
		if dec.Decode(&r) != nil {
			return
		}
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, OK: true, AOHAccounts: &oauth.HostList{Found: true, AsOf: asOf, RelayNow: asOf.Add(time.Minute),
			Accounts: []journal.HostAccount{
				{Key: "google:a@example.com", Source: "google", Display: "a@example.com", State: oauth.StateSignedIn},
				{Key: "google:c@example.com", Source: "google", Display: "c@example.com", State: oauth.StateRevoked},
			}}})
	})
	out, err := runAOH(t, "", "accounts", "--json")
	require.NoError(t, err)
	var v oauth.AccountsView
	require.NoError(t, json.Unmarshal([]byte(out), &v), out)
	require.Len(t, v.Accounts, 2)
	assert.Equal(t, oauth.StateSignedIn, v.Accounts[0].HostState)
	assert.Equal(t, oauth.HostNone, v.Accounts[1].HostState)
	require.Len(t, v.HostOnly, 1)
	assert.Equal(t, "c@example.com", v.HostOnly[0].Display)
	assert.True(t, v.AsOf.Equal(asOf))
	assert.True(t, v.RelayNow.Equal(asOf.Add(time.Minute)))
	for _, bad := range []string{"token", "secret", "client_id"} {
		assert.NotContains(t, strings.ToLower(out), bad)
	}
}

// testChallenge is a well-formed S256 challenge (43 base64url characters).
var testChallenge = strings.Repeat("A", 43)
