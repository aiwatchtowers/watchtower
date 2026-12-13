package agentbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// signinWindow is the owner's open sign-in window and its ask.
type signinWindow struct {
	askID  int64
	domain string
	b      browser
}

// signinDir is the sign-in window's output dir, under the server's.
func signinDir(out string) string { return filepath.Join(out, "signin") }

// login is browser_login.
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
	b, _, err := s.start(ctx, []string{domain}, emptyState(), true)
	if err != nil {
		s.logf("grant ask #%d: the sign-in window did not start", g.askID)
		return toolError("the sign-in window did not open: " + err.Error()), g.askID
	}
	if _, err := b.Call(ctx, NavigateTool, map[string]any{"url": "https://" + domain + "/"}); err != nil {
		s.logf("grant ask #%d: the sign-in window did not open its page (%s)", g.askID, sessionErrorKind(err))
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
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		b.Stop()
		return toolError("the browser server is shutting down"), g.askID
	}
	s.signin = &signinWindow{askID: id, domain: domain, b: b}
	s.mu.Unlock()
	s.logf("sign-in window open for grant ask #%d, ask #%d", g.askID, id)
	return textResult(fmt.Sprintf("a window is open for the owner to sign in to %s; waits for the owner, ask #%d. "+
		"End your turn: the answer arrives as a message; the next browser tool call picks the login up.", domain, id), false), g.askID
}

// settleSignin reads the answer of the open sign-in window, if any, and
// returns what to tell the agent ("" while it still waits). closing (at
// browser_close) closes a window that is still waiting and withdraws its
// ask. Every path but a wait closes the window.
func (s *Server) settleSignin(ctx context.Context, closing bool) string {
	s.mu.Lock()
	w := s.signin
	s.mu.Unlock()
	if w == nil {
		return ""
	}
	done := func(msg string) string {
		s.mu.Lock()
		if s.signin == w {
			s.signin = nil
		}
		s.mu.Unlock()
		w.b.Stop()
		return msg
	}
	ask, err := s.cfg.DB.GetOwnerAskByID(w.askID)
	switch {
	case errors.Is(err, db.ErrAskNotFound):
		return done(fmt.Sprintf("sign-in ask #%d is gone: window closed, nothing saved", w.askID))
	case err != nil:
		s.logf("reading sign-in ask #%d: %v", w.askID, err)
		if closing {
			return done("the sign-in answer could not be read: window closed, nothing saved")
		}
		return ""
	}
	switch ask.Status {
	case "open":
		if !closing {
			return ""
		}
		if err := s.cfg.DB.WithdrawOwnerAsk(s.cfg.WorkbenchID, w.askID, db.WithdrawnByAgent); err != nil {
			s.logf("withdrawing sign-in ask #%d: %v", w.askID, err)
		}
		return done(fmt.Sprintf("sign-in ask #%d was not answered: window closed, nothing saved", w.askID))
	case "answered", "delivered":
	default:
		return done(fmt.Sprintf("sign-in ask #%d was withdrawn: window closed, nothing saved", w.askID))
	}
	byWatchman, err := s.cfg.DB.AskAnsweredByWatchman(ctx, w.askID)
	if err != nil || byWatchman {
		s.logf("sign-in ask #%d: not the owner's answer (check failed: %t)", w.askID, err != nil)
		return done(fmt.Sprintf("sign-in ask #%d was not answered by the owner: window closed, nothing saved", w.askID))
	}
	if !answeredDone(ask.Answer) {
		return done("sign-in cancelled: window closed, nothing saved")
	}
	raw, err := w.b.ExportState(ctx)
	if errors.Is(err, ErrClosed) || errors.Is(err, ErrRestarted) {
		return done("window closed, nothing saved")
	}
	if err != nil {
		s.logf("sign-in ask #%d: exporting the window's state failed (%s)", w.askID, sessionErrorKind(err))
		return done("the window's login could not be read: window closed, nothing saved")
	}
	var st StorageState
	if err := json.Unmarshal(raw, &st); err != nil {
		return done("the window's login does not parse: window closed, nothing saved")
	}
	st = stateFor(st, []string{w.domain})
	done("") // the window goes before the headless browser restarts
	var msg string
	if saveErr := s.saveLogin(ctx, w.domain, st, "signin"); saveErr != nil {
		s.logf("sign-in ask #%d: saving the login failed (%s)", w.askID, errKind(saveErr))
		msg = fmt.Sprintf("signed in to %s, but the login was not saved (%v)", w.domain, saveErr)
	} else {
		msg = fmt.Sprintf("signed in to %s: login saved", w.domain)
	}
	return msg + "; " + s.reloadWith(ctx, st)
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
// signin (whose cookies win). A browser that does not come back ends the
// grant.
func (s *Server) reloadWith(ctx context.Context, signin StorageState) string {
	g := s.current()
	if g == nil {
		return "no browser was open to reload"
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
	b, l, err := s.start(ctx, g.domains, st, false)
	if err != nil {
		s.logf("grant ask #%d: the browser did not restart after the sign-in", g.askID)
		s.shutGrant(g)
		return "the browser did not restart with it; the grant ended, call browser_open again"
	}
	fresh := &activeGrant{askID: g.askID, domains: g.domains, b: b, l: l}
	s.mu.Lock()
	if s.closed || s.active != g {
		s.mu.Unlock()
		b.Stop()
		return "the browser closed meanwhile"
	}
	s.active = fresh
	s.mu.Unlock()
	g.b.Stop()
	return "the browser restarted with it (page state is lost: navigate again)"
}
