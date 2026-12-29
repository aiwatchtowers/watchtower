package tower

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"watchtower/internal/db"
	"watchtower/internal/tower/api"
)

// errAlreadyDone is what Write returns to a guarded handler when another
// call with the same request_id committed first: the write rolled back, and
// Call answers that call's stored result.
var errAlreadyDone = errors.New("tower: the request was already applied")

// callWrite runs a write command through the request ledger:
//   - a repeat of a done id answers the stored result without running;
//   - a guarded (idempotent) command writes its done row inside its own
//     write transaction (Ctx.Write), so done exists exactly when the write
//     committed, and a begun row is re-run;
//   - a non-idempotent command commits a begun row in its own short
//     transaction before it acts; a repeat of begun answers unknown;
//   - a Replicated hub call carrying the phone's press_id is also deduped
//     by that press across request ids and hosts (press.go, owner_presses):
//     its rows answer before the lease check, and this host's row is
//     written with the ledger's own rows.
func (t *Tower) callWrite(ctx context.Context, resp api.Response, c *Ctx,
	run func(context.Context, *Ctx) (any, error), params json.RawMessage) api.Response {
	var wp api.WriteParams
	if err := json.Unmarshal(params, &wp); err != nil || wp.RequestID == "" {
		return refused(resp, api.CodeUnsupported, "Watchtower couldn't apply this: the request has no id. Update the app.")
	}
	guarded, err := t.opts.Registry.IsIdempotent(c.command, params)
	if err != nil {
		return t.fail(resp, c.command, err)
	}
	c.requestID, c.guarded = wp.RequestID, guarded
	row, err := t.db.GetTowerRequest(ctx, c.requestID)
	if err != nil {
		return t.fail(resp, c.command, err)
	}
	if row != nil {
		switch {
		case row.Command != c.command:
			return refused(resp, api.CodeUnsupported, "Watchtower couldn't apply this: the request id belongs to another action.")
		case row.State == "done":
			return t.storedAnswer(resp, c.command, row)
		case !guarded:
			return unknown(resp)
		}
	}
	if c.spec.Replicated && c.spec.PressKeyFor != nil && c.Origin.Transport == "hub" && wp.PressID != "" {
		target, verb, err := c.spec.PressKeyFor(params)
		if err != nil {
			return t.fail(resp, c.command, err)
		}
		c.press = &db.PressKey{PressID: wp.PressID, Command: c.command, Target: target, Verb: verb}
		if guarded {
			// A guarded handler may act on its own handle and record its
			// press only after it: deliveries of one press on this host run
			// one at a time, so a second one looks up after the first's
			// record and answers it.
			release, err := t.presses.lock(ctx, wp.PressID)
			if err != nil {
				// Cancelled while queued: nothing begun, nothing written.
				return t.fail(resp, c.command, err)
			}
			defer release()
		}
		if r, answered := t.pressAnswer(ctx, resp, c); answered {
			return r
		}
	}
	if c.spec.Replicated && c.spec.LocalFor != nil && c.Origin.Transport == "hub" {
		if c.local, err = c.spec.LocalFor(ctx, c, params); err != nil {
			return t.fail(resp, c.command, err)
		}
		if c.local {
			// Its rows never ship and only this host writes them: no record.
			c.press = nil
		}
	}
	if err := c.holderCheck(); err != nil {
		// Before any ledger row: a resend here once this host holds the
		// lease runs it afresh.
		return refused(resp, err.Code, err.Sentence)
	}
	if guarded {
		return t.runGuarded(ctx, resp, c, run)
	}
	return t.runOnce(ctx, resp, c, run)
}

// notHolderSentence is the not_holder refusal's sentence (AOH spec P1).
const notHolderSentence = "This host doesn't hold the always-on hub's writer lease now; nothing was written. Send it to the other host."

// Holds reports whether this host holds the always-on hub's writer lease
// (Options.Holder; nil: always). It has no side effect and reads no
// database, so a handler may ask it inside its write transaction, right
// before an insert whose id only the holder may pick (AOH spec P4 (a)).
func (c *Ctx) Holds() bool {
	h := c.tower.opts.Holder
	return h == nil || h()
}

// HolderFence is Ctx.Write's lease re-check for a write a handler makes
// outside Write, on its own handle (a tools registry decision, a reminder
// write): asked inside that write's transaction, under the write lock
// (db.WithWriteFence), it refuses not_holder — nothing written — while a
// Spec.Replicated call from the hub reaches a host that no longer holds the
// writer lease. nil = this call may write.
func (c *Ctx) HolderFence() error {
	if r := c.holderCheck(); r != nil {
		return r
	}
	return nil
}

// HubFence is the writer-lease fence of a write a hub action handler makes
// outside any tower call (the chat's action answers): the same refusal as
// Ctx.HolderFence, asked inside that write's transaction. nil when the tower
// has no Options.Holder (a host that never checks the lease), so such a
// write stays the single autocommit statement it is.
func (t *Tower) HubFence() func() error {
	h := t.opts.Holder
	if h == nil {
		return nil
	}
	return func() error {
		if h() {
			return nil
		}
		return &RefusalError{Code: api.CodeNotHolder, Sentence: notHolderSentence}
	}
}

// holderCheck refuses a Spec.Replicated write from the hub while
// Options.Holder says this host does not hold the writer lease, unless
// Spec.LocalFor found the call writes only rows that are never journalled.
func (c *Ctx) holderCheck() *RefusalError {
	if !c.spec.Replicated || c.Origin.Transport != "hub" || c.local {
		return nil
	}
	if c.Holds() {
		return nil
	}
	return &RefusalError{Code: api.CodeNotHolder, Sentence: notHolderSentence}
}

func (t *Tower) runGuarded(ctx context.Context, resp api.Response, c *Ctx,
	run func(context.Context, *Ctx) (any, error)) api.Response {
	if c.press != nil {
		// A handler writing on its own handle commits its effect before
		// the press record below: the settle window keeps a hand-back
		// from releasing the lease between the two.
		end, opened := t.callWindow(c)
		if !opened {
			return refused(resp, api.CodeNotHolder, notHolderSentence)
		}
		defer end()
	}
	out, err := run(ctx, c)
	if c.stored != nil {
		return ok(resp, c.stored)
	}
	if c.pressBegun {
		// Another delivery of the press began here and may be acting.
		return unknown(resp)
	}
	if err != nil {
		// Nothing committed: a resend may succeed.
		return t.fail(resp, c.command, err)
	}
	// The handler never called Write (it wrote on its own handle, or
	// nothing): record done after it, and the press done with it, so a
	// later delivery of the press on either host answers this result.
	b, err := json.Marshal(out)
	if err != nil {
		return t.fail(resp, c.command, fmt.Errorf("marshal the response: %w", err))
	}
	err = t.ledgerTx(ctx, func(tx *sql.Tx) error {
		if err := db.FinishTowerRequestTx(tx, c.requestID, c.command, string(b), c.Now()); err != nil {
			return err
		}
		if c.press == nil {
			return nil
		}
		if err := c.pressCheckTx(tx); err != nil {
			return err
		}
		return db.RecordDonePressTx(tx, *c.press, c.requestID, string(b), c.Now())
	})
	if errors.Is(err, db.ErrTowerRequestExists) {
		return t.storedResult(ctx, resp, c)
	}
	if r, answered := t.pressSettled(resp, c, err); answered {
		return r
	}
	if err != nil {
		return t.fail(resp, c.command, err)
	}
	return ok(resp, b)
}

func (t *Tower) runOnce(ctx context.Context, resp api.Response, c *Ctx,
	run func(context.Context, *Ctx) (any, error)) api.Response {
	end, opened := t.callWindow(c)
	if !opened {
		// The runner refused the window (the gate closed since the
		// pre-check): begin nothing, even if the gate reopens before the
		// begin, since the hand-back would not wait for this call.
		return refused(resp, api.CodeNotHolder, notHolderSentence)
	}
	defer end()
	if t.beforeBegin != nil {
		t.beforeBegin()
	}
	err := t.ledgerTx(ctx, func(tx *sql.Tx) error {
		// The lease again under the write lock: lost since the pre-check,
		// the call begins nothing (spec 2026-12-22 shared press key §3.2).
		if r := c.holderCheck(); r != nil {
			return r
		}
		if err := db.BeginTowerRequestTx(tx, c.requestID, c.command, c.Now()); err != nil {
			return err
		}
		if c.press == nil {
			return nil
		}
		// The press again under the write lock: a row of it (the peer's,
		// applied during a hand-back) may have landed since the lookup.
		if err := c.pressCheckTx(tx); err != nil {
			return err
		}
		return db.BeginPressTx(tx, *c.press, c.requestID, c.Now())
	})
	if r, answered := t.pressSettled(resp, c, err); answered {
		return r
	}
	var r *RefusalError
	if errors.As(err, &r) {
		return refused(resp, r.Code, r.Sentence)
	}
	if errors.Is(err, db.ErrTowerRequestExists) || errors.Is(err, db.ErrPressRecorded) {
		// A duplicate (of the request or of the press) began first and is
		// acting now, or the press settled since the lookup.
		return unknown(resp)
	}
	if err != nil {
		return t.fail(resp, c.command, err)
	}
	out, err := run(ctx, c)
	if errors.As(err, &r) && r.Code == api.CodeNotHolder && !c.wrote {
		// The lease went between the begin and the write, and nothing was
		// written: drop the begun row and void the press, so a resend once
		// this host holds the lease again runs afresh instead of replaying
		// not_holder.
		if derr := t.ledgerTx(ctx, func(tx *sql.Tx) error {
			if err := db.DropBegunTowerRequestTx(tx, c.requestID); err != nil {
				return err
			}
			return c.voidPressTx(tx)
		}); derr != nil {
			log.Printf("tower: %s refused not_holder, but its begun row was not dropped: %v", c.command, derr)
		}
		return refused(resp, r.Code, r.Sentence)
	}
	if errors.As(err, &r) {
		// A refusal is a definite no-act: record it done, so a resend of
		// this id answers the same refusal instead of unknown.
		ref := api.Refusal{Code: r.Code, Sentence: r.Sentence}
		b, merr := json.Marshal(ref)
		if merr == nil {
			merr = t.ledgerTx(ctx, func(tx *sql.Tx) error {
				if err := db.RefuseTowerRequestTx(tx, c.requestID, c.command, string(b), c.Now()); err != nil {
					return err
				}
				// Nothing acted: a later delivery of the press runs afresh.
				return c.voidPressTx(tx)
			})
		}
		if merr != nil {
			// The begun row stays: a resend answers unknown and never acts.
			log.Printf("tower: %s refused, but its refusal was not recorded: %v", c.command, merr)
		}
		return refused(resp, r.Code, r.Sentence)
	}
	if err != nil {
		// It may have acted before it failed.
		log.Printf("tower: %s failed after it began: %v", c.command, err)
		return unknown(resp)
	}
	b, err := json.Marshal(out)
	if err != nil {
		log.Printf("tower: %s acted, but its response could not be marshalled: %v", c.command, err)
		return unknown(resp)
	}
	if err := t.ledgerTx(ctx, func(tx *sql.Tx) error {
		if err := db.FinishTowerRequestTx(tx, c.requestID, c.command, string(b), c.Now()); err != nil {
			return err
		}
		if c.press != nil {
			return db.FinishPressTx(tx, c.press.PressID, string(b), c.Now())
		}
		return nil
	}); err != nil {
		// It acted; a resend answers unknown rather than acting again (the
		// press stays begun too).
		log.Printf("tower: %s acted, but its done row was not recorded: %v", c.command, err)
	}
	return ok(resp, b)
}

// voidPressTx voids this call's begun press row, if it has a press.
func (c *Ctx) voidPressTx(tx *sql.Tx) error {
	if c.press == nil {
		return nil
	}
	return db.VoidPressTx(tx, c.press.PressID, c.Now())
}

// storedResult answers the done row a concurrent duplicate committed.
func (t *Tower) storedResult(ctx context.Context, resp api.Response, c *Ctx) api.Response {
	row, err := t.db.GetTowerRequest(ctx, c.requestID)
	if err != nil {
		return t.fail(resp, c.command, err)
	}
	if row == nil || row.State != "done" {
		return t.fail(resp, c.command, fmt.Errorf("tower: the done row of %s is gone", c.command))
	}
	return t.storedAnswer(resp, c.command, row)
}

// storedAnswer answers a done row: its stored result, or its stored refusal.
func (t *Tower) storedAnswer(resp api.Response, command string, row *db.TowerRequest) api.Response {
	if row.RefusalJSON == "" {
		return ok(resp, json.RawMessage(row.ResultJSON))
	}
	var r api.Refusal
	if err := json.Unmarshal([]byte(row.RefusalJSON), &r); err != nil {
		return t.fail(resp, command, fmt.Errorf("tower: read the stored refusal of %s: %w", command, err))
	}
	return refused(resp, r.Code, r.Sentence)
}

// ledgerTx runs fn in one short write transaction.
func (t *Tower) ledgerTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := t.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("tower: begin the ledger write: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("tower: commit the ledger write: %w", err)
	}
	return nil
}

// Write runs fn in one write transaction (BEGIN IMMEDIATE) and commits it.
// For a guarded command it writes the done ledger row with fn's marshalled
// result in the same transaction, so fn's result is the command's response,
// and a guarded command calls Write once; a call of a phone press records
// the press done there too, and another delivery of the press that got
// there first rolls the write back (its stored result, or unknown). After
// the commit it calls Options.Changed with the command's ChangeTables. fn's error rolls the
// transaction back and is returned as is (a Refuse error refuses the call).
// Keep fn short: no network, LLM call or slow render inside it.
func (c *Ctx) Write(ctx context.Context, fn func(tx *sql.Tx) (any, error)) (any, error) {
	if c.guarded && c.stored != nil {
		return nil, fmt.Errorf("tower: %s is guarded and already wrote", c.command)
	}
	tx, err := c.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("tower: begin %s: %w", c.command, err)
	}
	defer func() { _ = tx.Rollback() }()
	// Again under the write lock, right before the write: a lease lost
	// since the call began writes nothing (AOH spec P1).
	if rerr := c.holderCheck(); rerr != nil {
		return nil, rerr
	}
	if c.guarded && c.press != nil {
		// The press again under the write lock, before fn writes anything.
		if err := c.pressCheckTx(tx); err != nil {
			return nil, err
		}
	}
	if c.guarded {
		// The ledger again under the write lock: a duplicate that committed
		// since the call began answers before fn compares anything with what
		// that duplicate wrote (a revision, say).
		done, err := db.TowerRequestDoneTx(ctx, tx, c.requestID)
		if err != nil {
			return nil, err
		}
		if done {
			return nil, c.alreadyDone(ctx, tx)
		}
	}
	res, err := fn(tx)
	if err != nil {
		return nil, err
	}
	var stored []byte
	if c.guarded {
		if stored, err = json.Marshal(res); err != nil {
			return nil, fmt.Errorf("tower: marshal the %s response: %w", c.command, err)
		}
		err = db.FinishTowerRequestTx(tx, c.requestID, c.command, string(stored), c.Now())
		if errors.Is(err, db.ErrTowerRequestExists) {
			return nil, c.alreadyDone(ctx, tx)
		}
		if err != nil {
			return nil, err
		}
		if c.press != nil {
			if err := db.RecordDonePressTx(tx, *c.press, c.requestID, string(stored), c.Now()); err != nil {
				return nil, c.pressConflict(ctx, tx, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("tower: commit %s: %w", c.command, err)
	}
	c.wrote = true
	if c.guarded {
		c.stored = stored
	}
	if changed := c.tower.opts.Changed; changed != nil && len(c.spec.ChangeTables) > 0 {
		changed(c.spec.ChangeTables)
	}
	return res, nil
}

// alreadyDone rolls a guarded Write back and keeps the result that another
// call with the same request_id committed, for errAlreadyDone's answer.
func (c *Ctx) alreadyDone(ctx context.Context, tx *sql.Tx) error {
	_ = tx.Rollback()
	row, err := c.DB.GetTowerRequest(ctx, c.requestID)
	if err != nil {
		return err
	}
	if row == nil {
		return fmt.Errorf("tower: the done row of %s is gone", c.command)
	}
	c.stored = json.RawMessage(row.ResultJSON)
	return errAlreadyDone
}

// pressConflict is a guarded Write's answer to err from recording its press
// done: on ErrPressRecorded another delivery of the press committed or
// began here first, so the write rolls back and the call answers that
// delivery's result (errAlreadyDone) or unknown (errPressBegun).
func (c *Ctx) pressConflict(ctx context.Context, tx *sql.Tx, err error) error {
	if !errors.Is(err, db.ErrPressRecorded) {
		return err
	}
	_ = tx.Rollback()
	recs, rerr := c.DB.PressRecords(ctx, c.press.PressID)
	if rerr != nil {
		return rerr
	}
	if verr := c.pressVerdict(recs); verr != nil {
		return verr
	}
	return fmt.Errorf("tower: the row of press %q that %s conflicted with is gone", c.press.PressID, c.command)
}

// callWindow opens the runner's settle window (Options.Call) for a
// replicated, non-local hub call and returns its close; a call that needs
// none gets a no-op close. opened is false when the runner refused the
// window: the call must refuse not_holder and do nothing.
func (t *Tower) callWindow(c *Ctx) (end func(), opened bool) {
	if t.opts.Call == nil || !c.spec.Replicated || c.Origin.Transport != "hub" || c.local {
		return func() {}, true
	}
	if end = t.opts.Call(); end == nil {
		return nil, false
	}
	return end, true
}
