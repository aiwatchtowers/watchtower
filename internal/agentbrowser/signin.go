package agentbrowser

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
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
// Deps.SigninCard) for a chat. A connect run has no question, and its
// key is the ref (connectLogin). Each call moves it one step: files and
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

// question names the owner's question of a ref; for a connect run, whose
// sign-in has none, the run.
func (s signin) question() string {
	if strings.HasPrefix(s.Ref, connectKeyPrefix) {
		return s.Ref
	}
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
		return Result{}, c.outside(host, g)
	}
	if c.connectRun > 0 {
		return c.connectLogin(ctx, g)
	}
	// Twice: a cancelled sign-in to another host makes room for this one.
	for range 2 {
		var s signin
		if err := c.send(ctx, browserwire.CmdLoginState, nil, &s); err != nil {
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
			return c.saveSignin(ctx, g, s)
		case outcome == panelDone:
			return Result{}, failed("the owner signed in to %s: run login %s first, it saves that login", s.Host, s.Host)
		}
		c.forgetSignin(ctx, s)
		if s.Host == host {
			return loginCancelled(), nil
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
// panelCancelled. A sign-in the owner cancelled in the panel is cancelled,
// whatever the ask says (F14). Else the answered ask or card decides,
// and only the owner's answer does (BROWSER-04); before it the owner may
// have pressed done in the panel, which takes the ask back.
func (c *call) signinOutcome(ctx context.Context, s signin) (string, error) {
	if s.State != panelOpen && s.State != panelDone && s.State != panelCancelled {
		return "", failed("Watchtower answered an unknown sign-in state %q", s.State)
	}
	if id, isCard := refID(s.Ref, "action"); isCard {
		return c.signinCard(ctx, s, id)
	}
	id, isAsk := refID(s.Ref, "ask")
	if !isAsk {
		return s.State, nil
	}
	if s.State == panelCancelled {
		c.withdrawAsk(id)
		return panelCancelled, nil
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
// or write keeps the sign-in, so the same call tries again; cookies too
// large to save end it, as they would be the next time too.
//
// Cookies never travel through a file: the agent reads the grant's folder.
// A reply that names one is refused unread, and the file removed.
func (c *call) saveSignin(ctx context.Context, g db.BrowserGrant, s signin) (Result, error) {
	var cookies []Cookie
	file, err := c.reply(ctx, g, browserwire.CmdCookies, struct {
		Host string `json:"host"`
	}{s.Host}, &cookies)
	if file.Path != "" {
		if err == nil { // in the grant's folder
			if rerr := os.Remove(file.Path); rerr != nil {
				c.deps.Logf("agentbrowser: removing the cookie file of %s failed (%s)", s.question(), errKind(rerr))
			}
		}
		return Result{}, c.cookiesTooLarge(ctx, s)
	}
	if err != nil {
		var we *browserwire.Error
		if errors.As(err, &we) && we.Code != browserwire.CodeClosed {
			return Result{}, we.WithMessage("nothing saved: " + we.Message)
		}
		return Result{}, err
	}
	st := stateFor(StorageState{Cookies: cookies}, []string{s.Host})
	if len(st.Cookies) == 0 {
		c.forgetSignin(ctx, s)
		return Result{}, failed("nothing saved: the browser holds no cookies of %s after the sign-in", s.Host)
	}
	if _, fit := cookiesFit(st.Cookies); !fit {
		return Result{}, c.cookiesTooLarge(ctx, s)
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
		again := "run login " + s.Host + " again"
		if c.connectRun > 0 {
			again = "call browser_login again"
		}
		return Result{}, failed("nothing saved: the login could not be written; %s", again)
	}
	c.forgetSignin(ctx, s)
	return Result{State: LoginDone, Text: fmt.Sprintf("signed in, login saved for %s", s.Host)}, nil
}

// cookiesTooLarge ends s, whose cookies no install_grant could carry.
func (c *call) cookiesTooLarge(ctx context.Context, s signin) error {
	c.forgetSignin(ctx, s)
	return failed("nothing saved: the cookies of %s are too large to save; a login saved earlier stays as it was. "+
		"The browser keeps what it is signed in to until the grant ends; this sign-in is closed, and another one would end the same way", s.Host)
}

// forgetSignin tells the Desktop that s is settled. One it does not forget
// is settled again by the next login, the same way. A connect login's has its
// own time: an outcome that lands as LoginWait ends is settled too.
func (c *call) forgetSignin(ctx context.Context, s signin) {
	if c.connectRun > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), browserwire.HelloTimeout)
		defer cancel()
	}
	err := c.send(ctx, browserwire.CmdLoginState, struct {
		Clear string `json:"clear"`
	}{s.Ref}, nil)
	if err != nil {
		c.deps.Logf("agentbrowser: the sign-in of %s was not cleared (%s)", s.question(), errKind(err))
	}
}

// openSignin files the owner's question and opens the sign-in for it. When
// several calls do so at once, the Desktop's first login_open wins, whoever
// filed first. Only the winner takes back the questions of other sign-ins; a
// loser takes back the one it filed itself and touches no other.
func (c *call) openSignin(ctx context.Context) (Result, error) {
	mine := signin{Host: c.args.Host}
	var ask signinAsk // of a session
	var filed bool
	var err error
	if c.conversationID > 0 {
		if c.deps.SigninCard == nil {
			return Result{}, failed("sign-in in a chat comes with browser_request")
		}
		mine.Ref, filed, err = c.deps.SigninCard(ctx, c.key, mine.Host)
	} else {
		ask, err = c.signinAsk(ctx, mine.Host)
		mine.Ref, filed = fmt.Sprintf("ask:%d", ask.id), ask.filed
	}
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, failed("the sign-in could not be put to the owner: %v", err)
	}
	var now signin
	err = c.send(ctx, browserwire.CmdLoginOpen, struct {
		Host string `json:"host"`
		Ref  string `json:"ref"`
	}{mine.Host, mine.Ref}, &now)
	switch {
	case err == nil && now.Ref == mine.Ref:
		c.withdrawOthers(mine.Ref, ask.others)
	case filed && (err == nil || c.notOpened(ctx, mine.Ref)):
		if id, isCard := refID(mine.Ref, "action"); isCard {
			c.withdrawCard(id)
		} else {
			c.withdrawAsk(ask.id)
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

// withdrawOthers takes back the questions of the sign-ins that the open one,
// ref, left without a panel.
func (c *call) withdrawOthers(ref string, asks []int64) {
	for _, id := range asks {
		c.withdrawAsk(id)
	}
	id, isCard := refID(ref, "action")
	if !isCard {
		return
	}
	if err := c.deps.DB.CloseOtherBrowserSigninCards(c.conversationID, id, signinCardWithdrawn); err != nil {
		c.deps.Logf("agentbrowser: withdrawing the other sign-in cards of %s failed (%s)", c.key, errKind(err))
	}
}

// notOpened reports, after a failed login_open, that the Desktop has no
// sign-in of ref. The call may have failed after the Desktop opened it, and
// another call for the same host may have opened it with the same ask. When
// the Desktop cannot say, the ask stays: the next login takes it over.
func (c *call) notOpened(ctx context.Context, ref string) bool {
	// On its own connection and time: either may be what failed.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), browserwire.HelloTimeout)
	defer cancel()
	cl, err := c.deps.Dial(ctx, browserwire.SocketPath(c.dbPath), c.hello())
	var s signin
	if err == nil {
		defer func() { _ = cl.Close() }()
		err = cl.Call(ctx, browserwire.CmdLoginState, nil, &s)
	}
	switch codeOf(err) {
	case browserwire.CodeNoDesktop, browserwire.CodeNoGrant:
		return true // the sign-in went with the Desktop, or with the grant
	}
	return err == nil && (s.State == panelNone || s.Ref != ref)
}

// signinAsk is the session's ask of one sign-in.
type signinAsk struct {
	id     int64
	filed  bool    // by this call; else taken over from another
	others []int64 // the session's other open sign-in asks
}

// signinAsk is the session's open sign-in ask for host: the one an earlier call
// left or another files at this moment, else a new one. (An ask whose browser
// ended is withdrawn by the Desktop with the grant.) The others have no panel
// once this one's sign-in is open.
func (c *call) signinAsk(ctx context.Context, host string) (signinAsk, error) {
	open, err := c.deps.DB.OpenBrowserSignins(ctx, c.sessionID)
	if err != nil {
		return signinAsk{}, err
	}
	title := signinTitleLead + host + signinTitleTail
	var ask signinAsk
	for _, o := range open {
		switch {
		case o.Title == title && ask.id == 0:
			ask.id = o.AskID
		case strings.HasPrefix(o.Title, signinTitleLead) && strings.HasSuffix(o.Title, signinTitleTail):
			ask.others = append(ask.others, o.AskID)
		}
	}
	if ask.id != 0 {
		return ask, nil
	}
	ask.filed = true
	ask.id, err = insertAsk(c.deps.DB, c.workbenchID, c.sessionID, asks.Input{
		Kind:  asks.KindQuestion,
		Title: title,
		Summary: "The agent's browser is open on " + host + " for you to sign in. Sign in there, then answer Done: " +
			"the login is saved and the agent's browser uses it. Cancel saves nothing.",
		Questions: []asks.Question{{ID: signinQuestionID, Question: "Signed in to " + host + "?",
			Options: []asks.Option{{Label: optDone}, {Label: optCancel}}}},
	}, func(tx *sql.Tx, askID int64) error { return c.deps.DB.InsertBrowserSigninTx(tx, askID, c.deps.Now()) })
	if err != nil {
		return signinAsk{}, err
	}
	return ask, nil
}

// withdrawAsk takes a sign-in ask of the session back. One already settled
// stays as it is; a failure leaves a stale open ask, logged.
func (c *call) withdrawAsk(id int64) {
	if err := c.deps.DB.WithdrawOwnerAsk(c.workbenchID, id, db.WithdrawnByAgent); err != nil && !errors.Is(err, db.ErrAskNotOpen) {
		c.deps.Logf("agentbrowser: withdrawing sign-in ask #%d failed (%s)", id, errKind(err))
	}
}
