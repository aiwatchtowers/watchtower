package auth

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"watchtower/internal/oauthpage"
)

// LoopbackSpec is what one vendor's loopback OAuth login brings to
// RunLoopback: its authorize URL, callback path, page and printed names,
// browser opener, timeout and denial error. Everything else — state, PKCE,
// the callback server, the wait — is shared.
type LoopbackSpec struct {
	// Out receives the "Opening browser…" / "Authorize URL:" lines.
	Out io.Writer
	// CallbackPath is the path the redirect URI points at.
	CallbackPath string
	// AuthorizeURL builds the URL the owner opens from the login's state and
	// PKCE code_challenge (a vendor without PKCE ignores the challenge).
	AuthorizeURL func(state, codeChallenge string) string
	// PageName names the account on the callback success page.
	PageName string
	// BrowserName names the vendor in "Opening browser for <name> authorization...".
	BrowserName string
	// AppReturn adds the "Back to Watchtower" link to the callback pages.
	AppReturn bool
	// SkipBrowserOpen prints the URL instead of opening the browser.
	SkipBrowserOpen bool
	// OpenBrowser opens the authorize URL (the vendor's test-replaceable opener).
	OpenBrowser func(string)
	// Timeout bounds the wait for the callback and the code exchange.
	Timeout time.Duration
	// Denied turns the provider's `error` callback parameter into the error
	// the login returns.
	Denied func(reason string) error
}

// RunLoopback runs a loopback OAuth authorization-code login on listener:
// it generates the state and a PKCE pair, serves the callback
// (NewCallbackHandler), prints or opens the authorize URL, waits for the
// callback or for ctx/spec.Timeout (oauthpage.ErrLoginTimedOut), and hands
// the code and PKCE verifier to exchange under the same timeout. The
// callback server is closed (oauthpage.CloseCallbackServer) once exchange
// returns. The caller owns listener.
func RunLoopback[T any](ctx context.Context, listener net.Listener, spec LoopbackSpec, exchange func(ctx context.Context, code, verifier string) (T, error)) (T, error) {
	var zero T
	state, err := RandomState()
	if err != nil {
		return zero, fmt.Errorf("generating state: %w", err)
	}
	pkce, err := NewPKCEPair()
	if err != nil {
		return zero, err
	}
	authorizeURL := spec.AuthorizeURL(state, pkce.Challenge)

	successPage := oauthpage.Success(spec.PageName, spec.AppReturn)
	errorPage := func(reason string) string { return oauthpage.Error(reason, spec.AppReturn) }

	mux := http.NewServeMux()
	callback, resultCh := NewCallbackHandler(state, successPage, errorPage)
	mux.HandleFunc(spec.CallbackPath, callback)

	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go server.Serve(listener)
	defer oauthpage.CloseCallbackServer(server)

	out := spec.Out
	if spec.SkipBrowserOpen {
		fmt.Fprintf(out, "Authorize URL:\n\n  %s\n\n", authorizeURL)
		fmt.Fprintf(out, "Waiting for authorization callback...\n")
	} else {
		fmt.Fprintf(out, "Opening browser for %s authorization...\n", spec.BrowserName)
		fmt.Fprintf(out, "If the browser doesn't open, visit this URL:\n\n  %s\n\n", authorizeURL)
		spec.OpenBrowser(authorizeURL)
	}

	ctx, cancel := context.WithTimeout(ctx, spec.Timeout)
	defer cancel()

	var cb CallbackResult
	select {
	case cb = <-resultCh:
	case <-ctx.Done():
		return zero, fmt.Errorf("%w after %s", oauthpage.ErrLoginTimedOut, spec.Timeout)
	}

	if cb.Err != "" {
		return zero, spec.Denied(cb.Err)
	}
	if cb.Code == "" {
		return zero, fmt.Errorf("no authorization code received")
	}

	res, err := exchange(ctx, cb.Code, pkce.Verifier)
	if err != nil {
		return zero, fmt.Errorf("exchanging code for token: %w", err)
	}
	return res, nil
}
