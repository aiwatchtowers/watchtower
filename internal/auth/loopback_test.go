package auth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/oauthpage"
)

// loopbackFixture runs RunLoopback on a fresh loopback listener. The
// browser opener hands the authorize URL to onOpen (in its own goroutine,
// as a real browser would hit the callback asynchronously).
type loopbackFixture struct {
	listener net.Listener
	base     string
	out      bytes.Buffer
}

func newLoopbackFixture(t *testing.T) *loopbackFixture {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() })
	return &loopbackFixture{listener: ln, base: "http://" + ln.Addr().String() + "/callback"}
}

func (f *loopbackFixture) spec(onOpen func(authorizeURL string)) LoopbackSpec {
	return LoopbackSpec{
		Out:          &f.out,
		CallbackPath: "/callback",
		AuthorizeURL: func(state, challenge string) string {
			return "https://vendor.example.com/authorize?" + url.Values{"state": {state}, "code_challenge": {challenge}}.Encode()
		},
		PageName:    "Acme",
		BrowserName: "Acme",
		OpenBrowser: func(u string) { go onOpen(u) },
		Timeout:     time.Hour,
		Denied: func(reason string) error {
			return fmt.Errorf("acme authorization denied: %s", reason)
		},
	}
}

func (f *loopbackFixture) get(t *testing.T, query url.Values) (int, string) {
	t.Helper()
	resp, err := http.Get(f.base + "?" + query.Encode())
	if err != nil {
		t.Errorf("callback request: %v", err)
		return 0, ""
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func authorizeParam(t *testing.T, authorizeURL, key string) string {
	t.Helper()
	u, err := url.Parse(authorizeURL)
	require.NoError(t, err)
	return u.Query().Get(key)
}

func TestRunLoopback_SuccessExchangesCodeAndClosesServer(t *testing.T) {
	f := newLoopbackFixture(t)
	type page struct {
		status int
		body   string
	}
	pages := make(chan page, 1)
	challenges := make(chan string, 1)
	spec := f.spec(func(u string) {
		challenges <- authorizeParam(t, u, "code_challenge")
		status, body := f.get(t, url.Values{"state": {authorizeParam(t, u, "state")}, "code": {"the-code"}})
		pages <- page{status, body}
	})

	var gotCode, gotVerifier string
	res, err := RunLoopback(context.Background(), f.listener, spec, func(ctx context.Context, code, verifier string) (string, error) {
		_, hasDeadline := ctx.Deadline()
		assert.True(t, hasDeadline, "exchange runs under the login timeout")
		gotCode, gotVerifier = code, verifier
		return "token", nil
	})
	require.NoError(t, err)
	assert.Equal(t, "token", res)
	assert.Equal(t, "the-code", gotCode)

	// The verifier handed to exchange matches the challenge in the URL.
	sum := sha256.Sum256([]byte(gotVerifier))
	assert.Equal(t, base64.RawURLEncoding.EncodeToString(sum[:]), <-challenges)

	p := <-pages
	assert.Equal(t, http.StatusOK, p.status)
	assert.Equal(t, oauthpage.Success("Acme", false), p.body)

	assert.Contains(t, f.out.String(), "Opening browser for Acme authorization...\n")
	assert.Contains(t, f.out.String(), "If the browser doesn't open, visit this URL:\n\n  https://vendor.example.com/authorize?")

	// The callback server is gone once RunLoopback returns.
	_, err = http.Get(f.base)
	assert.Error(t, err)
}

func TestRunLoopback_StaleStateIgnored(t *testing.T) {
	f := newLoopbackFixture(t)
	staleStatus := make(chan int, 1)
	spec := f.spec(func(u string) {
		// A leftover tab from an earlier attempt: 400 and the login goes on.
		status, _ := f.get(t, url.Values{"state": {"stale"}, "error": {"access_denied"}})
		staleStatus <- status
		f.get(t, url.Values{"state": {authorizeParam(t, u, "state")}, "code": {"good"}})
	})
	res, err := RunLoopback(context.Background(), f.listener, spec, func(_ context.Context, code, _ string) (string, error) {
		return code, nil
	})
	require.NoError(t, err)
	assert.Equal(t, "good", res)
	assert.Equal(t, http.StatusBadRequest, <-staleStatus)
}

func TestRunLoopback_ErrorCallbackUsesDenied(t *testing.T) {
	f := newLoopbackFixture(t)
	bodies := make(chan string, 1)
	spec := f.spec(func(u string) {
		_, body := f.get(t, url.Values{"state": {authorizeParam(t, u, "state")}, "error": {"access_denied"}})
		bodies <- body
	})
	spec.AppReturn = true
	exchanged := false
	_, err := RunLoopback(context.Background(), f.listener, spec, func(context.Context, string, string) (string, error) {
		exchanged = true
		return "", nil
	})
	require.EqualError(t, err, "acme authorization denied: access_denied")
	assert.False(t, exchanged)
	assert.Equal(t, oauthpage.Error("access_denied", true), <-bodies)
}

func TestRunLoopback_NoCode(t *testing.T) {
	f := newLoopbackFixture(t)
	spec := f.spec(func(u string) {
		f.get(t, url.Values{"state": {authorizeParam(t, u, "state")}})
	})
	_, err := RunLoopback(context.Background(), f.listener, spec, func(context.Context, string, string) (string, error) {
		return "", nil
	})
	require.EqualError(t, err, "no authorization code received")
}

func TestRunLoopback_ExchangeErrorWrapped(t *testing.T) {
	f := newLoopbackFixture(t)
	spec := f.spec(func(u string) {
		f.get(t, url.Values{"state": {authorizeParam(t, u, "state")}, "code": {"c"}})
	})
	boom := errors.New("boom")
	_, err := RunLoopback(context.Background(), f.listener, spec, func(context.Context, string, string) (string, error) {
		return "", boom
	})
	require.ErrorIs(t, err, boom)
	assert.EqualError(t, err, "exchanging code for token: boom")
}

func TestRunLoopback_CancelledIsTimedOut(t *testing.T) {
	f := newLoopbackFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	spec := f.spec(func(string) { cancel() })
	spec.SkipBrowserOpen = true
	spec.OpenBrowser = func(string) { t.Error("browser opened despite SkipBrowserOpen") }
	cancel()

	_, err := RunLoopback(ctx, f.listener, spec, func(context.Context, string, string) (string, error) {
		t.Error("exchange called without a callback")
		return "", nil
	})
	require.ErrorIs(t, err, oauthpage.ErrLoginTimedOut)
	assert.EqualError(t, err, "login timed out after 1h0m0s")
	assert.True(t, strings.HasPrefix(f.out.String(), "Authorize URL:\n\n  https://vendor.example.com/authorize?"))
	assert.True(t, strings.HasSuffix(f.out.String(), "\n\nWaiting for authorization callback...\n"))

	_, err = http.Get(f.base)
	assert.Error(t, err, "callback server closed after a timeout")
}
