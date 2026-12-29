package agentbrowser

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"watchtower/internal/browserwire"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/ownerconfirm"
)

// RequestDeps are what Request runs on: the verbs' Deps, the waits, and
// where a chat's card shows.
type RequestDeps struct {
	Deps
	// Clock waits d between two looks at the answer, or until ctx ends with
	// its error; nil is a timer. The waits themselves are measured by Now.
	Clock func(ctx context.Context, d time.Duration) error
	// WorkbenchWait is how long a session's call waits; 0 is
	// defaultWorkbenchWait. The ask stays after it.
	WorkbenchWait time.Duration
	// ChatWait is how long a chat's card waits before it expires
	// (chat.GateApprovalTimeout; this package does not import chat).
	ChatWait time.Duration
	Chat     CardChat
	// Bin is the watchtower binary the `allowed` answer names, the one the
	// allow rule holds (devpack.BrowserCommand). Anything but an absolute path
	// names none.
	Bin string
}

const (
	defaultWorkbenchWait = 2 * time.Minute
	requestPoll          = time.Second
	// desktopCheck is how often a wait asks whether Watchtower still runs the
	// browser the question is for.
	desktopCheck = 10 * time.Second
	// askerWait is how long a chat's call waits for the hub to store the step
	// it was made in; past it the card names nobody.
	askerWait = 2 * time.Second
	askerPoll = 50 * time.Millisecond
)

// errWhoAsked ends settle before it files a card whose caller is not looked
// up yet.
var errWhoAsked = errors.New("who asked is not looked up yet")

// Answers of Request beside "allowed: …" and "waits for the owner, ask #N".
const (
	requestOff     = "off"
	requestRefused = "refused"
	waitsForOwner  = "waits for the owner, "
)

// CardExpired is F21's copy for a card that waited wait (ChatWait) unanswered,
// also the expired card's error.
func CardExpired(wait time.Duration) string {
	within := "within " + wait.String()
	switch {
	case wait <= 0:
		within = "in time"
	case wait == time.Minute:
		within = "within 1 minute"
	case wait%time.Minute == 0:
		within = fmt.Sprintf("within %d minutes", wait/time.Minute)
	}
	return "not answered " + within + "; ask again when needed"
}

// errNoBrowser ends a wait whose browser is gone with Watchtower running: the
// owner's Stop, a page that crashed twice, or a restart.
var errNoBrowser = noGrant("the question was withdrawn: its browser was stopped or Watchtower restarted; " +
	"call browser_request again if you still need it")

// errRestarted ends one whose browser another one took the place of.
var errRestarted = noGrant(msgRestarted)

const grantCardWithdrawn = "withdrawn: the chat stopped waiting for it"

// errGrantWaits rolls back an ask whose request already waits.
var errGrantWaits = errors.New("a request already waits for the owner")

// Request asks the owner to let the caller key ("session:N" or "chat:N")
// browse hosts and waits for the answer (spec §5.1, §9.1). A live grant
// covering hosts answers at once; a request that still waits is taken over,
// so one browser instance never has two. A session's ask outlives the wait
// and the call; a chat's card is closed with either, by the call that filed
// it or took it over last. A wait also ends when Watchtower closes or
// restarts: the browser the question is for is gone.
func Request(ctx context.Context, deps RequestDeps, key string, hosts []string, reason string) (string, error) {
	deps.Deps = deps.Deps.withDefaults()
	if deps.Clock == nil {
		deps.Clock = waitTimer
	}
	if deps.WorkbenchWait == 0 {
		deps.WorkbenchWait = defaultWorkbenchWait
	}
	c := &call{deps: deps.Deps, key: key}
	var err error
	if c.sessionID, c.conversationID, c.connectRun, err = parseKey(key); err != nil {
		return "", err
	}
	if c.connectRun > 0 { // its one grant is GrantConnect's, and there is no owner's question
		return "", &browserwire.Error{Code: browserwire.CodeUnknownKey, Message: MsgNoIdentity}
	}
	r := &request{call: c, deps: deps, reason: strings.Join(strings.Fields(reason), " ")}
	if r.hosts, err = grantDomains(hosts); err != nil {
		return "", badArgs("%v", err)
	}
	switch {
	case len(r.hosts) == 0:
		return "", badArgs("hosts is required: the sites you need, such as example.com")
	case r.reason == "":
		return "", badArgs("reason is required: say what you need the browser for")
	}
	text, err := r.run(ctx)
	switch codeOf(err) {
	case browserwire.CodeNoDesktop:
		return browserwire.MsgNoDesktop, nil
	case browserwire.CodeOff:
		return requestOff, nil
	}
	return text, err
}

func waitTimer(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type request struct {
	*call
	deps   RequestDeps
	hosts  []string
	reason string
	filed  bool // this call filed the question it waits on
	// granted is what the owner allowed, once this call's wait read it.
	granted db.BrowserGrant
	// asker is who in the chat made this call, looked up once.
	asker      db.ChatCaller
	askerAsked bool
}

func (r *request) run(ctx context.Context) (string, error) {
	if err := r.checkSwitch(ctx); err != nil {
		return "", err
	}
	deadline := r.deps.Now().Add(r.deps.WorkbenchWait)
	if r.conversationID > 0 {
		deadline = r.deps.Now().Add(r.deps.ChatWait)
	}
	g, text, err := r.start(ctx)
	if err != nil || text != "" {
		return text, err
	}
	if g.ActionID != 0 && !r.filed {
		// From here on only this call expires or withdraws the card. Not
		// taken: the owner or its call closed it first, which look reads.
		asked, took, err := r.deps.DB.TakeBrowserGrantCard(g.ActionID, r.deps.Now())
		if err != nil {
			r.deps.Logf("agentbrowser: taking over grant card #%d failed (%s)", g.ActionID, errKind(err))
			return "", failed("card #%d could not be taken over; try again", g.ActionID)
		}
		if took {
			g.CreatedAt = asked // the mark of the card's owner
		}
	}
	if err := r.showWaiting(ctx); err != nil {
		return "", r.stopped(ctx, g)
	}
	text, err = r.wait(ctx, g, deadline)
	if err != nil || text == "" {
		return text, err
	}
	return text + r.othersNote(g, text), nil
}

// othersNote says which sites g's question is for, or its answer allowed, to
// a call that needs others: it waited on the question that was open, so
// nobody asked for them.
func (r *request) othersNote(g db.BrowserGrant, text string) string {
	const again = "call browser_request again with every site you need."
	if !slices.ContainsFunc(r.hosts, func(h string) bool { return !DomainAllowed(h, g.Domains) }) {
		return "" // it asked for them all, so the answer is the owner's word on each
	}
	if isGranted(r.granted) {
		if r.covers(r.granted) {
			return ""
		}
		return fmt.Sprintf("\nThat grant is for %s only; %s", strings.Join(r.granted.GrantedDomains, ", "), again)
	}
	sites := strings.Join(g.Domains, ", ")
	if strings.HasPrefix(text, waitsForOwner) {
		return fmt.Sprintf("\nThat question is for %s only; once it is answered, %s", sites, again)
	}
	return fmt.Sprintf("\nThat question was for %s only; %s", sites, again)
}

// checkSwitch is switchOn with an unreadable switch told from one that is
// off: "off" sends the agent to the owner.
func (r *request) checkSwitch(ctx context.Context) error {
	on, err := r.switchState(ctx)
	if err != nil {
		r.deps.Logf("agentbrowser: reading the switch of %s failed (%s)", r.key, errKind(err))
		return failed("whether the agent browser is on could not be read; try again")
	}
	if !on {
		return &browserwire.Error{Code: browserwire.CodeOff, Message: requestOff}
	}
	return nil
}

// connected runs f with the instance cmd names (connectFor), on a connection
// of its own, so none stays open while the owner thinks.
func (r *request) connected(ctx context.Context, cmd string, f func(instance string) error) error {
	instance, err := r.connectFor(ctx, cmd)
	if err == nil && instance == "" {
		err = errNoBrowser
	}
	if r.client != nil {
		defer func() { _ = r.client.Close(); r.client = nil }()
	}
	if err != nil {
		return err
	}
	return f(instance)
}

// start is settle, with the caller looked up before a card is filed. The
// lookup may wait, and the owner may stop the browser or answer another
// request meanwhile, so what is live is read again after it.
func (r *request) start(ctx context.Context) (db.BrowserGrant, string, error) {
	g, text, err := r.settle(ctx)
	if !errors.Is(err, errWhoAsked) {
		return g, text, err
	}
	if err := r.findAsker(ctx); err != nil {
		return g, "", err
	}
	return r.settle(ctx)
}

// settle settles what is live for the Desktop's current browser: the answer
// when a grant in force covers the hosts, else the row to wait on, filed
// now unless one already waits.
func (r *request) settle(ctx context.Context) (g db.BrowserGrant, text string, err error) {
	err = r.connected(ctx, browserwire.CmdEnsure, func(instance string) error {
		gs, err := r.grants(ctx, instance)
		if err != nil {
			return err
		}
		waits := false
		for _, u := range gs { // newest first: one the owner just allowed is in force
			if isGranted(u) {
				if r.covers(u) {
					text = r.allowed(u, nil)
					return nil
				}
				break // it replaced the older ones
			}
			_, _, state := readGrant(ctx, r.deps.DB, r.logf, u, "browser_request")
			switch state {
			case answerDead:
				// A dead row left live would be taken for a request that waits.
				if err := r.deps.DB.EndUngrantedBrowserGrant(ctx, u.ID, r.deps.Now()); err != nil {
					r.deps.Logf("agentbrowser: ending refused grant #%d failed (%s)", u.ID, errKind(err))
					return failed("the last request could not be closed; try again")
				}
				continue
			case answerGrants:
				u, notes, err := r.decide(ctx, u)
				if err != nil {
					return withNotes(notes, err)
				}
				if r.covers(u) {
					text = r.allowed(u, notes)
					return nil
				}
			default:
				if !waits {
					g, waits = u, true
				}
				continue
			}
			break
		}
		if waits {
			return nil
		}
		if r.asksWho() {
			return errWhoAsked
		}
		g, err = r.file(instance)
		return err
	})
	return g, text, err
}

func (r *request) logf(format string, args ...any) { r.deps.Logf("agentbrowser: "+format, args...) }

func (r *request) covers(g db.BrowserGrant) bool {
	return !slices.ContainsFunc(r.hosts, func(h string) bool { return !DomainAllowed(h, g.GrantedDomains) })
}

// allowed is the answer of a grant in force: its domains, what it started
// without, and the command to run. The allow rule of a session and the gate of
// a chat know the binary by its path, so a bare `watchtower` may cost a card.
func (r *request) allowed(g db.BrowserGrant, notes []string) string {
	lines := append([]string{"allowed: " + strings.Join(g.GrantedDomains, ", ")}, notes...)
	if filepath.IsAbs(r.deps.Bin) {
		lines = append(lines, "run it as: "+devpack.BrowserCommand(r.deps.Bin)+" <verb>")
	}
	return strings.Join(lines, "\n")
}

// file files the owner's question with its grant row in one transaction. Of
// two calls at once the first to commit files it; the other gets that row.
func (r *request) file(instance string) (db.BrowserGrant, error) {
	g := db.BrowserGrant{InstanceKey: r.key, InstanceID: instance, Domains: r.hosts, CreatedAt: db.BrowserStamp(r.deps.Now())}
	if r.conversationID > 0 {
		card, err := r.deps.Chat.card(r.conversationID, r.key, r.hosts, r.reason, r.asker)
		if err != nil {
			return g, err
		}
		g, r.filed, err = r.deps.DB.FileBrowserGrantCard(card, g)
		return g, err
	}
	_, err := insertAsk(r.deps.DB, r.workbenchID, r.sessionID, grantAsk(r.hosts, r.reason), func(tx *sql.Tx, askID int64) error {
		waiting, ok, err := r.deps.DB.UngrantedBrowserGrantTx(tx, r.key, instance)
		if err != nil {
			return err
		}
		if ok {
			g = waiting
			return errGrantWaits
		}
		g.AskID = askID
		g.ID, err = r.deps.DB.InsertBrowserGrantTx(tx, g)
		return err
	})
	if err != nil && !errors.Is(err, errGrantWaits) {
		return g, fmt.Errorf("filing the request: %w", err)
	}
	return g, nil
}

// asksWho is whether the caller can be looked up and was not yet.
func (r *request) asksWho() bool {
	return !r.askerAsked && r.conversationID != 0 && r.deps.Chat.ToolUseID != ""
}

// findAsker looks up, once, who in the chat made this call. The hub stores a
// helper's step from the chat's stream while this server gets the call from
// the same process, so it may be a moment behind. A caller not found in
// askerWait, or that cannot be read, stays unknown: nobody is named for it.
// The error is ctx's.
func (r *request) findAsker(ctx context.Context) error {
	if !r.asksWho() {
		return nil
	}
	r.askerAsked = true
	for waited := time.Duration(0); ; waited += askerPoll {
		c, err := r.deps.DB.ChatCaller(ctx, r.conversationID, r.deps.Chat.ToolUseID)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			r.deps.Logf("agentbrowser: who asked for the browser in %s could not be read (%s)", r.key, errKind(err))
			return nil
		case c.Known:
			r.asker = c
			return nil
		case waited >= askerWait:
			return nil
		}
		if err := r.deps.Clock(ctx, askerPoll); err != nil {
			return err
		}
	}
}

// showWaiting marks the step of the helper that made this call as waiting for
// the owner, whoever's card it waits on. The step's own end clears the mark,
// and so does the end of its helper or of the chat's answer.
func (r *request) showWaiting(ctx context.Context) error {
	if err := r.findAsker(ctx); err != nil || r.asker.HelperStepID == 0 {
		return err
	}
	if err := r.deps.DB.MarkChatHelperStepWaiting(ctx, r.asker.HelperStepID); err != nil && ctx.Err() == nil {
		r.deps.Logf("agentbrowser: showing that a helper of %s waits failed (%s)", r.key, errKind(err))
	}
	return ctx.Err()
}

// wait looks at g's answer until there is one, the deadline passes, the
// caller stops or the Desktop's browser is gone.
func (r *request) wait(ctx context.Context, g db.BrowserGrant, deadline time.Time) (string, error) {
	checked := r.deps.Now() // start was connected to it
	for {
		text, done, err := r.look(ctx, g)
		if ctx.Err() != nil {
			return "", r.stopped(ctx, g)
		}
		if done || err != nil {
			return text, err
		}
		if !r.deps.Now().Before(deadline) {
			if g.ActionID == 0 {
				return fmt.Sprintf(waitsForOwner+"ask #%d", g.AskID), nil
			}
			closed, err := r.deps.DB.CloseBrowserGrantCard(g.ActionID, g.CreatedAt, CardExpired(r.deps.ChatWait), r.deps.Now())
			if err != nil {
				r.deps.Logf("agentbrowser: expiring grant card #%d failed (%s)", g.ActionID, errKind(err))
				return "", failed("card #%d could not be closed; call browser_request again", g.ActionID)
			}
			if closed {
				return CardExpired(r.deps.ChatWait), nil
			}
			if r.takenOver(ctx, g) {
				return fmt.Sprintf(waitsForOwner+"card #%d", g.ActionID), nil
			}
			// The owner was first: the answer counts.
			text, done, err := r.look(ctx, g)
			if err == nil && !done {
				err = failed("the answer to card #%d could not be read; try again", g.ActionID)
			}
			return text, err
		}
		if now := r.deps.Now(); now.Sub(checked) >= desktopCheck {
			checked = now
			err := r.desktopGone(ctx, g, deadline.Sub(now))
			if err != nil {
				r.endUnanswered(g)
				return "", err
			}
			if !r.deps.Now().Before(deadline) {
				continue
			}
		}
		if r.deps.Clock(ctx, requestPoll) != nil {
			return "", r.stopped(ctx, g)
		}
	}
}

// takenOver reports whether another call of the same chat owns g's card now:
// that one waits for the answer, and ends the card if none comes.
func (r *request) takenOver(ctx context.Context, g db.BrowserGrant) bool {
	card, err := r.deps.DB.GetAgentAction(g.ActionID)
	if err != nil || card == nil || card.Status != "pending" {
		return false
	}
	gs, err := r.deps.DB.InstanceBrowserGrants(ctx, g.InstanceKey, g.InstanceID)
	return err == nil && slices.ContainsFunc(gs, func(o db.BrowserGrant) bool {
		return o.ID == g.ID && o.CreatedAt != g.CreatedAt
	})
}

// desktopGone is how a call ends once the browser g's question is for no
// longer runs, nil while it does. It opens no browser in its place. A Desktop
// that only fails to answer within that time, or whose signature check did not
// finish, is asked again later.
func (r *request) desktopGone(ctx context.Context, g db.BrowserGrant, within time.Duration) error {
	checkCtx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	err := r.connected(checkCtx, browserwire.CmdStatus, func(instance string) error {
		if instance != g.InstanceID {
			return errRestarted
		}
		return nil
	})
	switch {
	case ctx.Err() != nil:
		return nil // the wait itself ends as stopped
	case errors.Is(err, errRestarted), errors.Is(err, errNoBrowser),
		codeOf(err) == browserwire.CodeNoDesktop && !unfinishedCheck(err):
		return err
	case err != nil:
		r.deps.Logf("agentbrowser: checking on the Desktop failed (%s)", errKind(err))
	}
	return nil
}

// unfinishedCheck reports a dial that says nothing about the Desktop.
func unfinishedCheck(err error) bool { return errors.Is(err, ownerconfirm.ErrCheckDidNotFinish) }

// endUnanswered ends g with the question nobody can act on any more. One the
// owner answered at this moment stays, and the next call reads the answer.
func (r *request) endUnanswered(g db.BrowserGrant) {
	var err error
	if g.ActionID != 0 {
		_, err = r.deps.DB.CloseBrowserGrantCard(g.ActionID, g.CreatedAt, db.BrowserGrantCardWithdrawn, r.deps.Now())
	} else {
		_, err = r.deps.DB.CloseBrowserGrantAsk(r.workbenchID, g.AskID, r.deps.Now())
	}
	if err != nil { // the next Desktop's start ends it
		r.deps.Logf("agentbrowser: ending grant #%d of a closed Desktop failed (%s)", g.ID, errKind(err))
	}
}

// stopped ends a wait whose chat or session stopped. A chat's card goes with
// it, unless a newer call took it over; a session's ask stays, and the next
// request takes it over.
func (r *request) stopped(ctx context.Context, g db.BrowserGrant) error {
	if g.ActionID != 0 {
		if _, err := r.deps.DB.CloseBrowserGrantCard(g.ActionID, g.CreatedAt, grantCardWithdrawn, r.deps.Now()); err != nil {
			r.deps.Logf("agentbrowser: withdrawing grant card #%d failed (%s)", g.ActionID, errKind(err))
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return context.Canceled
}

// look reads what became of g once; done says the wait is over.
func (r *request) look(ctx context.Context, g db.BrowserGrant) (text string, done bool, err error) {
	gs, err := r.deps.DB.InstanceBrowserGrants(ctx, g.InstanceKey, g.InstanceID)
	if err != nil {
		r.deps.Logf("agentbrowser: reading the grants of %s failed (%s)", r.key, errKind(err))
		return "", false, nil // the next look may read it
	}
	i := slices.IndexFunc(gs, func(o db.BrowserGrant) bool { return o.ID == g.ID })
	if i >= 0 && isGranted(gs[i]) { // a verb read the answer first
		r.granted = gs[i]
		return r.allowed(gs[i], nil), true, nil
	}
	dec, msg, state := readGrant(ctx, r.deps.DB, r.logf, g, "browser_request")
	switch {
	case state == answerDead:
		if i >= 0 {
			if err := r.deps.DB.EndUngrantedBrowserGrant(ctx, g.ID, r.deps.Now()); err != nil {
				r.deps.Logf("agentbrowser: ending refused grant #%d failed (%s)", g.ID, errKind(err))
			}
		}
		if dec.refused {
			return requestRefused, true, nil
		}
		if err := r.checkSwitch(ctx); codeOf(err) == browserwire.CodeOff {
			return "", true, err // turning it off withdrew the question
		}
		// Its exit or the next start withdrew it; with no browser, msg says what
		// became of the question.
		if err := r.desktopGone(ctx, g, desktopCheck); err != nil && !errors.Is(err, errNoBrowser) {
			return "", true, err
		}
		return "", true, noGrant("%s", msg)
	case i < 0:
		if err := r.checkSwitch(ctx); err != nil {
			return "", true, err
		}
		if err := r.desktopGone(ctx, g, desktopCheck); err != nil {
			return "", true, err
		}
		return "", true, noGrant(msgEnded)
	case state != answerGrants:
		return "", false, nil
	}
	err = r.connected(ctx, browserwire.CmdStatus, func(instance string) error {
		if instance != g.InstanceID { // Watchtower restarted under the question
			return errRestarted
		}
		granted, notes, err := r.decide(ctx, g)
		if err != nil {
			return withNotes(notes, err)
		}
		r.granted, text = granted, r.allowed(granted, notes)
		return nil
	})
	switch {
	case unfinishedCheck(err):
		return "", false, nil // the next look may reach it
	case errors.Is(err, errRestarted), errors.Is(err, errNoBrowser):
		if err := r.deps.DB.EndUngrantedBrowserGrant(ctx, g.ID, r.deps.Now()); err != nil {
			r.deps.Logf("agentbrowser: ending grant #%d failed (%s)", g.ID, errKind(err))
		}
	}
	return text, true, err
}
