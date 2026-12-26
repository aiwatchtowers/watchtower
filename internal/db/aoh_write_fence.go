package db

import "database/sql"

// WithWriteFence returns a copy of the handle whose fenced writes ask fence
// inside their transaction, with the write lock held and before they write:
// an error ends the write with nothing written and comes back wrapped. It is
// the always-on hub's writer-lease re-check for a write a tower call makes
// outside Ctx.Write (an Inbox approval's decision and claim, a reminder's
// Done or Snooze): a lease lost since the call's pre-check writes nothing.
// The fenced writes are the ones that go through execW or askWriteFence:
// InsertAgentAction, TransitionAgentAction, ClaimAgentAction,
// ApproveAgentActionWithArgs, ApproveAgentActionWithRule,
// RejectAgentAction, DismissAgentAction, MarkReminderDone and
// SnoozeReminder. Every other write of the copy runs as on the handle.
// fence must not touch the database. A nil fence returns the handle itself.
func (db *DB) WithWriteFence(fence func() error) *DB {
	if fence == nil {
		return db
	}
	c := *db
	c.writeFence = fence
	return &c
}

// execW is Exec, or on a fenced copy the same statement in its own
// transaction with the fence asked first. The fence's error is returned as
// it is; the caller wraps it like any other failed write.
func (db *DB) execW(query string, args ...any) (sql.Result, error) {
	if db.writeFence == nil {
		return db.Exec(query, args...)
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := db.writeFence(); err != nil {
		return nil, err
	}
	res, err := tx.Exec(query, args...)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return res, nil
}

// askWriteFence is the fence of a fenced copy (nil on a plain handle), for
// a write that opens its own transaction: asked right after its Begin.
func (db *DB) askWriteFence() error {
	if db.writeFence == nil {
		return nil
	}
	return db.writeFence()
}
