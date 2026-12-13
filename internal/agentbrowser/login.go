package agentbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"watchtower/internal/asks"
	"watchtower/internal/db"
)

// Sign-in: browser_login(domain) opens a visible window on a granted
// domain and files an ask; the owner signs in there and presses Done. The
// next tool call reads the answer: on Done the window's state is exported,
// the domain's browser_logins row written (source signin), the window
// closed and the headless browser restarted with the new cookies. See
// "Sign-in" in docs/superpowers/specs/2026-12-12-agent-browser-design.md.

const (
	signinQuestionID = "signin"
	optDone          = "Done"
	optCancel        = "Cancel"
)

// signinWindow is the owner's open sign-in window and its ask, bound to
// the grant it was opened under (grant: that grant's ask id): it ends with
// that grant.
type signinWindow struct {
	askID  int64
	grant  int64
	domain string
	b      browser
}

// signinDir is the sign-in window's output dir, under its grant's.
func signinDir(out string) string { return filepath.Join(out, "signin") }

// login is browser_login. The window may go anywhere in the grant (a
// sign-in hops between the grant's hosts: SSO); only the requested
// domain's state is saved. Its first page must open inside the grant, or
// the window closes and no ask is filed.
func (s *Server) login(ctx context.Context, args map[string]any) (*mcp.CallToolResult, int64) {
	g := s.current()
	if g == nil {
		return toolError("no browser is open: call browser_open first"), 0
	}
	domain, err := grantDomain(argString(args, "domain"))
	if err != nil {
		return toolError(err.Error()), g.askID
	}
	if !DomainAllowed(domain, g.domains) {
		return toolError(domain + " is outside the domains the owner granted"), g.askID
	}
	s.mu.Lock()
	w := s.signin
	s.mu.Unlock()
	if w != nil {
		return toolError(fmt.Sprintf("the sign-in window for %s still waits for the owner, ask #%d; end your turn", w.domain, w.askID)), g.askID
	}
	b, _, err := s.start(ctx, g.askID, g.domains, emptyState(), true)
	if err != nil {
		s.logf("grant ask #%d: the sign-in window did not start", g.askID)
		return toolError("the sign-in window did not open: " + err.Error()), g.askID
	}
	if msg := s.openSigninPage(ctx, b, domain, g); msg != "" {
		b.Stop()
		return toolError(msg + "; the window was closed and no ask was filed"), g.askID
	}
	if s.life.Err() != nil || ctx.Err() != nil { // Close ran (or the call ended): no ask after it
		b.Stop()
		return toolError("the browser server is shutting down"), g.askID
	}
	id, err := s.fileAsk(asks.Input{
		Kind:  asks.KindQuestion,
		Title: "Sign in to " + domain + " in the window, then press Done",
		Summary: "A Chrome window is open on " + domain + " for the agent's browser. Sign in there, then answer Done: " +
			"the login is saved and the agent's browser uses it. Cancel closes the window and saves nothing.",
		Questions: []asks.Question{{ID: signinQuestionID, Question: "Signed in to " + domain + "?",
			Options: []asks.Option{{Label: optDone}, {Label: optCancel}}}},
	}, nil)
	if err != nil {
		b.Stop()
		s.logf("filing the sign-in ask failed (%s)", errKind(err))
		return toolError("the sign-in ask could not be filed: " + err.Error()), g.askID
	}
	if s.afterSigninAsk != nil {
		s.afterSigninAsk()
	}
	w = &signinWindow{askID: id, grant: g.askID, domain: domain, b: b}
	s.mu.Lock()
	if s.closed || s.active != g {
		s.mu.Unlock()
		b.Stop()
		s.withdrawSignin(w)
		return toolError("the browser server is shutting down"), g.askID
	}
	s.signin = w
	s.mu.Unlock()
	s.logf("sign-in window open for grant ask #%d, ask #%d", g.askID, id)
	return textResult(fmt.Sprintf("a window is open for the owner to sign in to %s; waits for the owner, ask #%d. "+
		"End your turn: the answer arrives as a message; the next browser tool call picks the login up.", domain, id), false), g.askID
}

// openSigninPage opens https://domain/ in the sign-in window and checks
// where it landed: "" when the current tab shows a loaded http(s) page
// inside g's grant and no tab is outside it, else why not (hosts only). A
// window left on about:blank (a failed or download navigation) is no
// sign-in page: the owner would get an ask for an empty window.
func (s *Server) openSigninPage(ctx context.Context, b browser, domain string, g *activeGrant) string {
	res, err := b.Call(ctx, NavigateTool, map[string]any{"url": "https://" + domain + "/"})
	if err != nil {
		s.logf("grant ask #%d: the sign-in window did not open its page (%s)", g.askID, sessionErrorKind(err))
		return "the sign-in window did not open " + domain + " (" + sessionErrorKind(err) + ")"
	}
	if res.IsError {
		s.logf("grant ask #%d: the sign-in window's page was refused (%d bytes)", g.askID, len(resultText(res)))
		return "the sign-in window could not open " + domain
	}
	res, err = b.Call(ctx, "browser_tabs", map[string]any{"action": "list"})
	if err != nil || res.IsError {
		return "where the sign-in window landed could not be read"
	}
	current, urls := parseTabList(resultText(res))
	for _, u := range urls {
		if !urlAllowed(u, g.domains) {
			return "the sign-in page went to " + shownHost(u) + ", outside the domains the owner granted " +
				"(a sign-in through another site needs that domain in the grant: browser_close, then browser_open with it)"
		}
	}
	if current < 0 || !grantPage(urls[current], g.domains) {
		return "the sign-in window shows no page inside the granted domains (nothing loaded)"
	}
	return ""
}

// grantPage reports whether u is an http(s) page inside the grant: not
// about:blank, which urlAllowed lets through as an empty tab.
func grantPage(u string, domains []string) bool {
	return u != blankPage && urlAllowed(u, domains)
}

// withdrawSignin withdraws w's ask if it is still open.
func (s *Server) withdrawSignin(w *signinWindow) {
	err := s.cfg.DB.WithdrawOwnerAsk(s.cfg.WorkbenchID, w.askID, db.WithdrawnByAgent)
	if err != nil && !errors.Is(err, db.ErrAskNotOpen) {
		s.logf("withdrawing sign-in ask #%d failed (%s)", w.askID, errKind(err))
	}
}

// settleSignin reads the answer of the open sign-in window, if any, and
// returns what to tell the agent ("" while it still waits) and whether
// that is a failure (anything but a saved and reloaded login or the
// owner's Cancel). closing (at browser_close) closes a window that is
// still waiting and withdraws its ask. Every path but a wait closes the
// window. Nothing is saved unless the window's grant is still the live
// one and the window is still open.
func (s *Server) settleSignin(ctx context.Context, closing bool) (string, bool) {
	s.mu.Lock()
	w := s.signin
	s.mu.Unlock()
	if w == nil {
		return "", false
	}
	done := func(msg string, failed bool) (string, bool) {
		s.mu.Lock()
		if s.signin == w {
			s.signin = nil
		}
		s.mu.Unlock()
		w.b.Stop()
		return msg, failed
	}
	if g := s.current(); g == nil || g.askID != w.grant {
		// shutGrant closes the window with its grant; this guards one
		// that outlived it.
		s.withdrawSignin(w)
		return done(fmt.Sprintf("the grant of sign-in ask #%d ended: window closed, nothing saved", w.askID), true)
	}
	ask, err := s.cfg.DB.GetOwnerAskByID(w.askID)
	switch {
	case errors.Is(err, db.ErrAskNotFound):
		return done(fmt.Sprintf("sign-in ask #%d is gone: window closed, nothing saved", w.askID), true)
	case err != nil:
		s.logf("reading sign-in ask #%d: %v", w.askID, err)
		if closing {
			return done("the sign-in answer could not be read: window closed, nothing saved", true)
		}
		return "", false
	}
	switch ask.Status {
	case "open":
		if !closing {
			return "", false
		}
		s.withdrawSignin(w)
		return done(fmt.Sprintf("sign-in ask #%d was not answered: window closed, nothing saved", w.askID), false)
	case "answered", "delivered":
	default:
		return done(fmt.Sprintf("sign-in ask #%d was withdrawn: window closed, nothing saved", w.askID), true)
	}
	byWatchman, err := s.cfg.DB.AskAnsweredByWatchman(ctx, w.askID)
	if err != nil || byWatchman {
		s.logf("sign-in ask #%d: not the owner's answer (check failed: %t)", w.askID, err != nil)
		return done(fmt.Sprintf("sign-in ask #%d was not answered by the owner: window closed, nothing saved", w.askID), true)
	}
	if !answeredDone(ask.Answer) {
		return done("sign-in cancelled: window closed, nothing saved", false)
	}
	if !s.windowShowsGrant(ctx, w) {
		return done("window closed, nothing saved", true)
	}
	raw, err := w.b.ExportState(ctx)
	if errors.Is(err, ErrClosed) || errors.Is(err, ErrRestarted) {
		return done("window closed, nothing saved", true)
	}
	if err != nil {
		s.logf("sign-in ask #%d: exporting the window's state failed (%s)", w.askID, sessionErrorKind(err))
		return done("the window's login could not be read: window closed, nothing saved", true)
	}
	var st StorageState
	if err := json.Unmarshal(raw, &st); err != nil {
		return done("the window's login does not parse: window closed, nothing saved", true)
	}
	st = stateFor(st, []string{w.domain})
	if len(st.Cookies) == 0 && len(st.Origins) == 0 {
		// A closed window's context exports empty: saving it would
		// overwrite the domain's saved login with nothing.
		return done("the window holds no login for "+w.domain+": window closed, nothing saved", true)
	}
	done("", false) // the window goes before the headless browser restarts
	var msg string
	failed := false
	row, err := s.loginRow(w.domain, st, "signin")
	if err == nil {
		err = s.cfg.DB.UpsertBrowserLogin(ctx, row)
	}
	if err != nil {
		s.logf("sign-in ask #%d: saving the login failed (%s)", w.askID, errKind(err))
		msg, failed = fmt.Sprintf("signed in to %s, but the login was not saved (%v)", w.domain, err), true
	} else {
		msg = fmt.Sprintf("signed in to %s: login saved", w.domain)
	}
	reload, ok := s.reloadWith(ctx, w.domain, st)
	return msg + "; " + reload, failed || !ok
}

// windowShowsGrant reports whether the owner's sign-in window still
// shows a page: a tab on an http(s) page inside the live grant. A child
// that exited, a list that cannot be read, or tabs on about:blank only
// mean the window was closed: @playwright/mcp's tab list opens a fresh
// about:blank tab when none is left, so a non-empty list proves nothing.
func (s *Server) windowShowsGrant(ctx context.Context, w *signinWindow) bool {
	g := s.current()
	if g == nil {
		return false
	}
	res, err := w.b.Call(ctx, "browser_tabs", map[string]any{"action": "list"})
	if err != nil || res.IsError {
		return false
	}
	_, urls := parseTabList(resultText(res))
	for _, u := range urls {
		if grantPage(u, g.domains) {
			return true
		}
	}
	return false
}

// answeredDone reports whether a sign-in answer is Done.
func answeredDone(raw string) bool {
	a, err := asks.ParseAnswer([]byte(raw))
	if err != nil || a.Dismissed {
		return false
	}
	for _, qa := range a.Answers {
		if qa.ID == signinQuestionID {
			return len(qa.Labels) == 1 && qa.Labels[0] == optDone
		}
	}
	return false
}

// reloadWith restarts the headless browser on its own state merged with
// signin, domain's login from the sign-in window (whose cookies win), and
// reports whether it did. A browser that does not come back ends the grant.
func (s *Server) reloadWith(ctx context.Context, domain string, signin StorageState) (string, bool) {
	g := s.current()
	if g == nil {
		return "no browser was open to reload", false
	}
	st := emptyState()
	if raw, err := g.b.ExportState(ctx); err == nil {
		if json.Unmarshal(raw, &st) != nil {
			st = emptyState()
		}
	} else {
		s.logf("grant ask #%d: exporting before the reload failed (%s)", g.askID, sessionErrorKind(err))
	}
	st = stateFor(mergeState(st, signin), g.domains)
	b, l, err := s.start(ctx, g.askID, g.domains, st, false)
	if err != nil {
		s.logf("grant ask #%d: the browser did not restart after the sign-in", g.askID)
		s.shutGrant(g)
		return "the browser did not restart with it; the grant ended, call browser_open again", false
	}
	// The signed-in domain's login is now the browser's: browser_close
	// may save it.
	loaded := maps.Clone(g.loaded)
	if loaded == nil {
		loaded = map[string]bool{}
	}
	loaded[domain] = true
	fresh := &activeGrant{askID: g.askID, domains: g.domains, loaded: loaded, b: b, l: l}
	s.mu.Lock()
	if s.closed || s.active != g {
		s.mu.Unlock()
		b.Stop()
		return "the browser closed meanwhile", false
	}
	s.active = fresh
	s.mu.Unlock()
	g.b.Stop()
	return "the browser restarted with it (page state is lost: navigate again)", true
}
