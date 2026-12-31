package chatengine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// editRowsEvery is how often the open artifact_edit rows of the subscribed
// conversations are read, the helper steps of helper_waits.go, the
// browser cards of card_waits.go and the waiting lines of line_state.go.
const editRowsEvery = time.Second

// An approved artifact_edit is applied by another process (the Mac app's
// `actions apply`, the daemon's settle pass), often after its turn ended, so
// no turn event says the card settled. While a subscribed conversation has
// such a row open, the engine reads the status of those rows once a second
// and wakes the conversation when one settles. What to watch comes with each
// read of a subscription, so a restarted engine watches again from the first
// snapshot; nothing is stored.
//
// Locks: editRows and editRowsTicking are under subMu; e.mu is never taken
// while subMu is held.

// editRow is one artifact_edit row still to settle.
type editRow struct {
	conv   int64
	status string
	since  string // the decision's time, else the proposal's
}

func newEditRow(conv int64, status, decidedAt, createdAt string) editRow {
	if decidedAt == "" {
		decidedAt = createdAt
	}
	return editRow{conv: conv, status: status, since: decidedAt}
}

// open: the row still waits on the owner or on its writer.
func (r editRow) open() bool { return r.status == "pending" || r.applying() }

func (r editRow) applying() bool { return r.status == "approved" || r.status == "executing" }

// stranded: the row was decided db.StrandedArtifactEditAge ago or earlier and
// is still applying, the rule db.ScrubStrandedArtifactEdits clears its text
// by. A pending row waits on the owner and has no limit.
func (r editRow) stranded(now time.Time) bool {
	return r.applying() && r.since <= now.Add(-db.StrandedArtifactEditAge).UTC().Format("2006-01-02T15:04:05Z")
}

// openEditRowsTx is conv's artifact_edit rows to watch: open, not stranded.
func openEditRowsTx(ctx context.Context, tx *sql.Tx, conv int64, now time.Time) (map[int64]editRow, error) {
	rows, err := scanEditRows(tx.QueryContext(ctx, `SELECT id, conversation_id, status, decided_at, created_at FROM agent_actions
		WHERE conversation_id = ? AND tool = ? AND status IN ('pending','approved','executing')`, conv, tools.ArtifactEditTool))
	for id, r := range rows {
		if r.stranded(now) {
			delete(rows, id)
		}
	}
	return rows, err
}

func scanEditRows(rows *sql.Rows, err error) (map[int64]editRow, error) {
	if err != nil {
		return nil, fmt.Errorf("reading open artifact edits: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]editRow{}
	for rows.Next() {
		var id, conv int64
		var status, decidedAt, createdAt string
		if err := rows.Scan(&id, &conv, &status, &decidedAt, &createdAt); err != nil {
			return nil, fmt.Errorf("reading open artifact edits: %w", err)
		}
		out[id] = newEditRow(conv, status, decidedAt, createdAt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading open artifact edits: %w", err)
	}
	return out, nil
}

// watchRows replaces the rows s watches with those of its latest read f and
// starts the ticker for the first one.
func (e *Engine) watchRows(s *Subscription, f Feed) {
	e.subMu.Lock()
	if _, ok := e.subs[s]; !ok { // closed while it read
		e.subMu.Unlock()
		return
	}
	s.editRows, s.helperWaits, s.cardWait, s.lineWaits = f.openEdits, f.helperWaits, f.cardWait, f.lineWaits
	start := (len(f.openEdits)+len(f.helperWaits)+len(f.lineWaits) > 0 || f.cardWait != nil) && !e.editRowsTicking
	if start {
		e.editRowsTicking = true
	}
	e.subMu.Unlock()
	if !start {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed { // no ticker any more; the flag stays, so none is tried
		return
	}
	e.wg.Add(1)
	go e.tickEditRows()
}

// tickEditRows calls checkEditRows, checkHelperWaits, checkCardWaits and checkLineWaits once a second until
// no subscription watches a row or the engine stops.
func (e *Engine) tickEditRows() {
	defer e.wg.Done()
	t := time.NewTicker(editRowsEvery)
	defer t.Stop()
	failing := false
	for {
		select {
		case <-e.stopCtx.Done():
			e.subMu.Lock()
			e.editRowsTicking = false
			e.subMu.Unlock()
			return
		case <-t.C:
		}
		err := errors.Join(e.checkEditRows(e.c.Clock()), e.checkHelperWaits(), e.checkCardWaits(), e.checkLineWaits())
		if err != nil && !failing && e.stopCtx.Err() == nil {
			log.Printf("chatengine: reading the rows other processes write failed (%s)", errClass(err))
		}
		failing = err != nil
		e.subMu.Lock()
		if len(e.watchedEditRowsLocked()) == 0 && len(e.watchedHelperWaitsLocked()) == 0 && len(e.watchedCardWaitsLocked()) == 0 &&
			len(e.watchedLineWaitsLocked()) == 0 {
			e.editRowsTicking = false
			e.subMu.Unlock()
			return
		}
		e.subMu.Unlock()
	}
}

// watchedEditRowsLocked is every row a live subscription watches.
func (e *Engine) watchedEditRowsLocked() map[int64]editRow {
	out := map[int64]editRow{}
	for s := range e.subs {
		for id, r := range s.editRows {
			out[id] = r
		}
	}
	return out
}

// checkEditRows is one pass over the watched rows: a conversation with a row
// that settled (or is gone) is woken once. A row that strands is dropped
// unread and wakes its conversation too, so its card says it was interrupted.
// Nothing watched, nothing read; a failed read keeps the rows for the next
// pass.
func (e *Engine) checkEditRows(now time.Time) error {
	e.subMu.Lock()
	watched := e.watchedEditRowsLocked()
	e.subMu.Unlock()
	var done, ids []int64
	for id, r := range watched {
		if r.stranded(now) {
			done = append(done, id)
		} else {
			ids = append(ids, id)
		}
	}
	var current map[int64]editRow
	var err error
	if len(ids) > 0 {
		in, args := inList(ids)
		current, err = scanEditRows(e.c.Read.QueryContext(e.stopCtx, `SELECT id, conversation_id, status, decided_at, created_at
			FROM agent_actions WHERE id IN (`+in+`)`, args...))
		if err == nil {
			for _, id := range ids {
				if !current[id].open() { // a deleted row has no status
					done = append(done, id)
				}
			}
		}
	}
	e.dropEditRows(done, current)
	woken := map[int64]bool{}
	for _, id := range done {
		if conv := watched[id].conv; !woken[conv] {
			woken[conv] = true
			e.changed(conv)
		}
	}
	return err
}

// dropEditRows stops watching done and keeps the read state of the rest (a
// card approved since has its decision's time now).
func (e *Engine) dropEditRows(done []int64, current map[int64]editRow) {
	e.subMu.Lock()
	defer e.subMu.Unlock()
	for s := range e.subs {
		for id := range s.editRows {
			if r, ok := current[id]; ok {
				s.editRows[id] = r
			}
		}
		for _, id := range done {
			delete(s.editRows, id)
		}
	}
}
