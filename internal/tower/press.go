package tower

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"

	"watchtower/internal/db"
	"watchtower/internal/tower/api"
)

// errPressBegun is what Write returns to a guarded handler when this host
// already holds a begun row of the call's press: another delivery of it
// began and may be acting, so the write rolled back and Call answers
// unknown.
var errPressBegun = errors.New("tower: another delivery of the press began")

// otherActionSentence refuses a press id that names another command,
// target or verb than the call's (only a phone bug sends one).
const otherActionSentence = "The press id belongs to another action."

// pressFound is what the rows of a press say about a call of it.
type pressFound int

const (
	pressNone  pressFound = iota // no row, or only void ones: go on
	pressOther                   // a row of another command, target or verb
	pressDone                    // a done row: its result is the answer
	pressBegun                   // a begun row and no done one
)

// findPress reads recs, every host's rows of k's press id: another action
// first, then done over begun across the hosts. result is the done row's.
func findPress(recs []db.PressRecord, k db.PressKey) (found pressFound, result string) {
	for _, r := range recs {
		if r.Command != k.Command || r.Target != k.Target || r.Verb != k.Verb {
			return pressOther, ""
		}
	}
	for _, r := range recs {
		if r.State == "done" {
			return pressDone, r.ResultJSON
		}
	}
	for _, r := range recs {
		if r.State == "begun" {
			return pressBegun, ""
		}
	}
	return pressNone, ""
}

// pressAnswer answers a call of c.press from the press's rows on either
// host, before the lease check (a read, so a non-holder answers too):
// another action is refused unsupported, a done press answers its stored
// result, a begun one unknown. false: no row decides, the call goes on.
func (t *Tower) pressAnswer(ctx context.Context, resp api.Response, c *Ctx) (api.Response, bool) {
	recs, err := t.db.PressRecords(ctx, c.press.PressID)
	if err != nil {
		return t.fail(resp, c.command, err), true
	}
	switch found, result := findPress(recs, *c.press); found {
	case pressOther:
		return refused(resp, api.CodeUnsupported, otherActionSentence), true
	case pressDone:
		return ok(resp, json.RawMessage(result)), true
	case pressBegun:
		return unknown(resp), true
	default:
		return resp, false
	}
}

// pressCheckTx reads c.press's rows of both hosts inside tx, under the
// write lock, and returns pressVerdict's error for them: nil, the call goes
// on. The early lookup (pressAnswer) runs before the lease check, so a row
// the peer's hand-back applied since then is seen only here.
func (c *Ctx) pressCheckTx(tx *sql.Tx) error {
	recs, err := db.PressRecordsTx(tx, c.press.PressID)
	if err != nil {
		return err
	}
	return c.pressVerdict(recs)
}

// pressVerdict is what recs say to a call of c.press that is about to
// write: a done row sets c.stored (errAlreadyDone), a begun one sets
// c.pressBegun (errPressBegun), another action refuses unsupported. nil: no
// row decides.
func (c *Ctx) pressVerdict(recs []db.PressRecord) error {
	switch found, result := findPress(recs, *c.press); found {
	case pressDone:
		c.stored = json.RawMessage(result)
		return errAlreadyDone
	case pressBegun:
		c.pressBegun = true
		return errPressBegun
	case pressOther:
		return Refuse(api.CodeUnsupported, otherActionSentence)
	default:
		return nil
	}
}

// pressSettled answers a ledger transaction's err that pressCheckTx
// decided, or a press row of this host that got there first
// (db.ErrPressRecorded): the stored result, or unknown. false: err is not
// one of them.
func (t *Tower) pressSettled(resp api.Response, c *Ctx, err error) (api.Response, bool) {
	switch {
	case errors.Is(err, errAlreadyDone):
		return ok(resp, c.stored), true
	case errors.Is(err, errPressBegun), errors.Is(err, db.ErrPressRecorded):
		return unknown(resp), true
	default:
		return resp, false
	}
}

// pressLocks is a lock per press id, held by a guarded delivery from its
// press lookup through its run and its record. The zero value is ready.
type pressLocks struct {
	mu   sync.Mutex
	held map[string]*pressLock
	// onWait, a test seam, runs when a delivery finds the lock held and
	// starts waiting for it.
	onWait func()
}

type pressLock struct {
	ch    chan struct{} // holds one token while a delivery owns the lock
	users int           // deliveries holding or waiting for ch
}

// lock takes id's lock and returns its release. A wait ends with ctx: the
// error is ctx's and nothing is held, so a retry the caller already
// answered never runs after the delivery holding the lock settles.
func (l *pressLocks) lock(ctx context.Context, id string) (func(), error) {
	l.mu.Lock()
	if l.held == nil {
		l.held = map[string]*pressLock{}
	}
	p := l.held[id]
	if p == nil {
		p = &pressLock{ch: make(chan struct{}, 1)}
		l.held[id] = p
	}
	p.users++
	onWait := l.onWait
	l.mu.Unlock()
	leave := func() {
		l.mu.Lock()
		if p.users--; p.users == 0 {
			delete(l.held, id)
		}
		l.mu.Unlock()
	}
	select {
	case p.ch <- struct{}{}:
	default:
		if onWait != nil {
			onWait()
		}
		select {
		case p.ch <- struct{}{}:
		case <-ctx.Done():
			leave()
			return nil, ctx.Err()
		}
	}
	return func() {
		<-p.ch
		leave()
	}, nil
}
