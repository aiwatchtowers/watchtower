package agentbrowser

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"watchtower/internal/browserwire"
	"watchtower/internal/db"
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
}

const (
	defaultWorkbenchWait = 2 * time.Minute
	requestPoll          = time.Second
)

// Answers of Request beside "allowed: …" and "waits for the owner, ask #N".
const (
	requestOff     = "off"
	requestRefused = "refused"
	// MsgCardExpired is F21's copy, also the expired card's error.
	MsgCardExpired = "not answered within 15 minutes; ask again when needed"
)

const grantCardWithdrawn = "withdrawn: the chat stopped waiting for it"

// errGrantWaits rolls back an ask whose request already waits.
var errGrantWaits = errors.New("a request already waits for the owner")

// Request asks the owner to let the caller key ("session:N" or "chat:N")
// browse hosts and waits for the answer (spec §5.1, §9.1). A live grant
// covering hosts answers at once; a request that still waits is taken over,
// so one browser instance never has two. A session's ask outlives the wait
// and the call; a chat's card is closed with either.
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
	if c.sessionID, c.conversationID, err = parseKey(key); err != nil {
		return "", err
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
	return r.wait(ctx, g, deadline)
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

// connected runs f on a connection of its own, so none stays open while the
// owner thinks.
func (r *request) connected(ctx context.Context, f func(instance string) error) error {
	instance, err := r.connect(ctx)
	if r.client != nil {
		defer func() { _ = r.client.Close(); r.client = nil }()
	}
	if err != nil {
		return err
	}
	return f(instance)
}

// start settles what is live for the Desktop's current browser: the answer
// when a grant in force covers the hosts, else the row to wait on, filed
// now unless one already waits.
func (r *request) start(ctx context.Context) (g db.BrowserGrant, text string, err error) {
	err = r.connected(ctx, func(instance string) error {
		gs, err := r.grants(ctx, instance)
		if err != nil {
			return err
		}
		waits := false
		for _, u := range gs { // newest first: one the owner just allowed is in force
			if isGranted(u) {
				if r.covers(u) {
					text = allowed(u, nil)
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
					text = allowed(u, notes)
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
		g, err = r.file(instance)
		return err
	})
	return g, text, err
}

func (r *request) logf(format string, args ...any) { r.deps.Logf("agentbrowser: "+format, args...) }

func (r *request) covers(g db.BrowserGrant) bool {
	return !slices.ContainsFunc(r.hosts, func(h string) bool { return !DomainAllowed(h, g.GrantedDomains) })
}

func allowed(g db.BrowserGrant, notes []string) string {
	return strings.Join(append([]string{"allowed: " + strings.Join(g.GrantedDomains, ", ")}, notes...), "\n")
}

// file files the owner's question with its grant row in one transaction. Of
// two calls at once the first to commit files it; the other gets that row.
func (r *request) file(instance string) (db.BrowserGrant, error) {
	g := db.BrowserGrant{InstanceKey: r.key, InstanceID: instance, Domains: r.hosts, CreatedAt: db.BrowserStamp(r.deps.Now())}
	if r.conversationID > 0 {
		card, err := r.deps.Chat.card(r.conversationID, r.key, r.hosts, r.reason)
		if err != nil {
			return g, err
		}
		return r.deps.DB.FileBrowserGrantCard(card, g)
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

// wait looks at g's answer until there is one, the deadline passes or the
// caller stops.
func (r *request) wait(ctx context.Context, g db.BrowserGrant, deadline time.Time) (string, error) {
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
				return fmt.Sprintf("waits for the owner, ask #%d", g.AskID), nil
			}
			closed, err := r.deps.DB.CloseBrowserGrantCard(g.ActionID, MsgCardExpired, r.deps.Now())
			if err != nil {
				r.deps.Logf("agentbrowser: expiring grant card #%d failed (%s)", g.ActionID, errKind(err))
				return "", failed("card #%d could not be closed; call browser_request again", g.ActionID)
			}
			if closed {
				return MsgCardExpired, nil
			}
			// The owner was first: the answer counts.
			text, done, err := r.look(ctx, g)
			if err == nil && !done {
				err = failed("the answer to card #%d could not be read; try again", g.ActionID)
			}
			return text, err
		}
		if r.deps.Clock(ctx, requestPoll) != nil {
			return "", r.stopped(ctx, g)
		}
	}
}

// stopped ends a wait whose chat or session stopped. A chat's card goes with
// it; a session's ask stays, and the next request takes it over.
func (r *request) stopped(ctx context.Context, g db.BrowserGrant) error {
	if g.ActionID != 0 {
		if _, err := r.deps.DB.CloseBrowserGrantCard(g.ActionID, grantCardWithdrawn, r.deps.Now()); err != nil {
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
		return allowed(gs[i], nil), true, nil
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
		return "", true, noGrant("%s", msg)
	case i < 0:
		if err := r.checkSwitch(ctx); err != nil {
			return "", true, err
		}
		return "", true, noGrant(msgEnded)
	case state != answerGrants:
		return "", false, nil
	}
	err = r.connected(ctx, func(instance string) error {
		if instance != g.InstanceID { // Watchtower restarted under the question
			if err := r.deps.DB.EndUngrantedBrowserGrant(ctx, g.ID, r.deps.Now()); err != nil {
				r.deps.Logf("agentbrowser: ending grant #%d failed (%s)", g.ID, errKind(err))
			}
			return noGrant(msgRestarted)
		}
		granted, notes, err := r.decide(ctx, g)
		if err != nil {
			return withNotes(notes, err)
		}
		text = allowed(granted, notes)
		return nil
	})
	return text, true, err
}
