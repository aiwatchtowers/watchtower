package agentbrowser

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"watchtower/internal/asks"
	"watchtower/internal/browserwire"
	"watchtower/internal/db"
)

// The sign-in ask's one question and its options.
const (
	signinQuestionID = "signin"
	optDone          = "Done"
	optCancel        = "Cancel"
)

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

// The `login` verb. The sign-in happens in the agent's own browser, in the
// Desktop; its ref ties that panel to the owner's question: "ask:N" (an
// owner ask, filed here) for a session, "action:N" (a chat card, filed by
// Deps.SigninCard) for a chat. Each call moves it one step: files and
// opens it, reports that it waits, or reads its outcome, which saves the
// host's cookies on Done and nothing otherwise (F14).
//
// The wire:
//
//	login_open  {host, ref} -> {host, ref}         the sign-in in effect: an
//	                                               earlier one stays
//	login_state {}          -> {state, host, ref}  state: none, open, done, cancelled
//	login_state {clear: R}  -> the same            forgets R, done twice is fine
const (
	panelNone      = "none"
	panelOpen      = "open"
	panelDone      = "done"
	panelCancelled = "cancelled"
)

// The states of a login Result.
const (
	LoginPending   = "pending"
	LoginDone      = "done"
	LoginCancelled = "cancelled"
)

// signin is the Desktop's sign-in of the caller.
type signin struct {
	Host  string `json:"host"`
	Ref   string `json:"ref"`
	State string `json:"state"`
}

// question names the owner's question of a ref.
func (s signin) question() string {
	if id, ok := refID(s.Ref, "action"); ok {
		return fmt.Sprintf("card #%d", id)
	}
	id, _ := refID(s.Ref, "ask")
	return fmt.Sprintf("ask #%d", id)
}

const (
	signinTitleLead = "Sign in to "
	signinTitleTail = " in the agent's browser, then press Done"
)

func (c *call) login(ctx context.Context, g db.BrowserGrant) (Result, error) {
	host := c.args.Host
	if !DomainAllowed(host, g.GrantedDomains) {
		return Result{}, outside(host, g)
	}
	// Twice: a cancelled sign-in to another host makes room for this one.
	for range 2 {
		var s signin
		if err := c.client.Call(ctx, browserwire.CmdLoginState, nil, &s); err != nil {
			return Result{}, err
		}
		if s.State == panelNone {
			return c.openSignin(ctx)
		}
		outcome, err := c.signinOutcome(ctx, s)
		if err != nil {
			return Result{}, err
		}
		switch {
		case outcome == panelOpen && s.Host == host:
			return pendingSignin(s), nil
		case outcome == panelOpen:
			return Result{}, failed("a sign-in to %s still waits for the owner, %s; one at a time", s.Host, s.question())
		case outcome == panelDone && s.Host == host:
			return c.saveSignin(ctx, s)
		case outcome == panelDone:
			return Result{}, failed("the owner signed in to %s: run login %s first, it saves that login", s.Host, s.Host)
		}
		c.forgetSignin(ctx, s)
		if s.Host == host {
			return Result{Text: "sign-in cancelled, nothing saved", State: LoginCancelled}, nil
		}
	}
	return Result{}, failed("another sign-in is in the way; try again")
}

func pendingSignin(s signin) Result {
	return Result{State: LoginPending, Ref: s.Ref, Text: fmt.Sprintf(
		"the sign-in to %s is open in the agent's browser and waits for the owner, %s. End your turn; once it is answered, run login %s again to save the login",
		s.Host, s.question(), s.Host)}
}

// signinOutcome is where s stands: panelOpen, panelDone or
// panelCancelled. An answered ask decides for a session, and only the
// owner's answer does (BROWSER-04); before it the owner may have ended the
// sign-in in the panel, which takes the ask back.
func (c *call) signinOutcome(ctx context.Context, s signin) (string, error) {
	if s.State != panelOpen && s.State != panelDone && s.State != panelCancelled {
		return "", failed("Watchtower answered an unknown sign-in state %q", s.State)
	}
	id, isAsk := refID(s.Ref, "ask")
	if !isAsk {
		return s.State, nil
	}
	ask, err := c.deps.DB.GetOwnerAskByID(id)
	if errors.Is(err, db.ErrAskNotFound) {
		return panelCancelled, nil
	}
	if err != nil {
		c.deps.Logf("agentbrowser: reading sign-in ask #%d failed (%s)", id, errKind(err))
		return "", failed("the answer to ask #%d could not be read; try again", id)
	}
	switch ask.Status {
	case "open":
		if s.State != panelOpen {
			c.withdrawAsk(id)
		}
		return s.State, nil
	case "answered", "delivered":
	default: // withdrawn: by the line above when the panel said done
		if s.State == panelDone {
			return panelDone, nil
		}
		return panelCancelled, nil
	}
	byWatchman, err := c.deps.DB.AskAnsweredByWatchman(ctx, id)
	if err != nil {
		c.deps.Logf("agentbrowser: checking who answered sign-in ask #%d failed (%s)", id, errKind(err))
		return "", failed("who answered ask #%d could not be checked; try again", id)
	}
	if byWatchman {
		c.deps.Logf("agentbrowser: sign-in ask #%d was answered by Watchman: nothing saved", id)
		c.forgetSignin(ctx, s)
		return "", failed("nothing saved: ask #%d was not answered by the owner; run login %s again to ask the owner", id, s.Host)
	}
	if answeredDone(ask.Answer) {
		return panelDone, nil
	}
	return panelCancelled, nil
}

// saveSignin writes the host's cookies as its saved login. A failed export
// or write keeps the sign-in, so the same call tries again.
func (c *call) saveSignin(ctx context.Context, s signin) (Result, error) {
	var cookies []Cookie
	err := c.client.Call(ctx, browserwire.CmdCookies, struct {
		Host string `json:"host"`
	}{s.Host}, &cookies)
	if err != nil {
		var we *browserwire.Error
		if errors.As(err, &we) && we.Code != browserwire.CodeClosed {
			return Result{}, &browserwire.Error{Code: we.Code, Message: "nothing saved: " + we.Message}
		}
		return Result{}, err
	}
	st := stateFor(StorageState{Cookies: cookies}, []string{s.Host})
	if len(st.Cookies) == 0 {
		c.forgetSignin(ctx, s)
		return Result{}, failed("nothing saved: the browser holds no cookies of %s after the sign-in", s.Host)
	}
	row, err := loginRow(s.Host, st, "signin", c.deps.Now())
	if err == nil {
		err = c.deps.DB.UpsertBrowserLogin(ctx, row)
	}
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		c.deps.Logf("agentbrowser: saving the login of %s failed (%s)", s.question(), errKind(err))
		return Result{}, failed("nothing saved: the login could not be written; run login %s again", s.Host)
	}
	c.forgetSignin(ctx, s)
	return Result{State: LoginDone, Text: fmt.Sprintf("signed in, login saved for %s", s.Host)}, nil
}

// forgetSignin tells the Desktop that s is settled. One it does not forget
// is settled again by the next login, the same way.
func (c *call) forgetSignin(ctx context.Context, s signin) {
	err := c.client.Call(ctx, browserwire.CmdLoginState, struct {
		Clear string `json:"clear"`
	}{s.Ref}, nil)
	if err != nil {
		c.deps.Logf("agentbrowser: the sign-in of %s was not cleared (%s)", s.question(), errKind(err))
	}
}

// openSignin files the owner's question and opens the sign-in for it. When
// two calls do so at once the Desktop keeps the first, and the second takes
// its own ask back.
func (c *call) openSignin(ctx context.Context) (Result, error) {
	mine := signin{Host: c.args.Host}
	var err error
	if c.conversationID > 0 {
		if c.deps.SigninCard == nil {
			return Result{}, failed("sign-in in a chat comes with browser_request")
		}
		mine.Ref, err = c.deps.SigninCard(ctx, c.key, mine.Host)
	} else {
		mine.Ref, err = c.signinAsk(ctx, mine.Host)
	}
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, failed("the sign-in could not be put to the owner: %v", err)
	}
	var now signin
	err = c.client.Call(ctx, browserwire.CmdLoginOpen, struct {
		Host string `json:"host"`
		Ref  string `json:"ref"`
	}{mine.Host, mine.Ref}, &now)
	if err != nil || now.Ref != mine.Ref {
		if id, ok := refID(mine.Ref, "ask"); ok {
			c.withdrawAsk(id)
		}
	}
	switch {
	case err != nil:
		return Result{}, err
	case now.Host != mine.Host:
		return Result{}, failed("a sign-in to %s still waits for the owner, %s; one at a time", now.Host, now.question())
	}
	return pendingSignin(now), nil
}

// signinAsk is the ref of the session's open sign-in ask for host: the one
// left by a Desktop that restarted under it, else a new one. Open ones for
// other hosts have no panel any more and are withdrawn.
func (c *call) signinAsk(ctx context.Context, host string) (string, error) {
	open, err := c.deps.DB.OpenBrowserSignins(ctx, c.sessionID)
	if err != nil {
		return "", err
	}
	title := signinTitleLead + host + signinTitleTail
	var id int64
	for _, o := range open {
		switch {
		case o.Title == title && id == 0:
			id = o.AskID
		case strings.HasPrefix(o.Title, signinTitleLead) && strings.HasSuffix(o.Title, signinTitleTail):
			c.withdrawAsk(o.AskID)
		}
	}
	if id == 0 {
		id, err = insertAsk(c.deps.DB, c.workbenchID, c.sessionID, asks.Input{
			Kind:  asks.KindQuestion,
			Title: title,
			Summary: "The agent's browser is open on " + host + " for you to sign in. Sign in there, then answer Done: " +
				"the login is saved and the agent's browser uses it. Cancel saves nothing.",
			Questions: []asks.Question{{ID: signinQuestionID, Question: "Signed in to " + host + "?",
				Options: []asks.Option{{Label: optDone}, {Label: optCancel}}}},
		}, func(tx *sql.Tx, askID int64) error { return c.deps.DB.InsertBrowserSigninTx(tx, askID, c.deps.Now()) })
		if err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("ask:%d", id), nil
}

// withdrawAsk takes a sign-in ask of the session back. One already settled
// stays as it is; a failure leaves a stale open ask, logged.
func (c *call) withdrawAsk(id int64) {
	if err := c.deps.DB.WithdrawOwnerAsk(c.workbenchID, id, db.WithdrawnByAgent); err != nil && !errors.Is(err, db.ErrAskNotOpen) {
		c.deps.Logf("agentbrowser: withdrawing sign-in ask #%d failed (%s)", id, errKind(err))
	}
}
