package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// The twin's work items (00202, spec §6): one row per wait point, queued by
// the writers of the wait, leased by the twin worker, finished in the same
// transaction as the answer. Nothing here writes the feedback columns: only the
// owner does, from the Desktop's journal or the phone (WatchmanItemFeedback).

// WatchmanItem is one wait point and the twin's handling of it.
type WatchmanItem struct {
	ID                  int64
	WorkbenchID         int64
	SessionID, TargetID int64 // 0 = none
	Kind, RefKind       string
	RefID               int64
	State, Outcome      string
	Attempts            int
	Moves               int // review_code: times its diff moved after a decision (00207)
	LeaseUntil          *time.Time
	NotBefore           *time.Time
	Question            string // redacted, at most 2048 runes
	Choice, Rationale   string
	PrecedentIDs        []int64
	Confidence          string
	Importance          string
	Category            string
	Unsure              bool
	ParkReason          string
	Delivery            string
	RoundID             int64
	CostUSD             float64
	Error               string
	CreatedAt           time.Time
	DecidedAt           *time.Time
	Feedback            string
	FeedbackText        string
	FeedbackAt          *time.Time
	CheckDoneAt         *time.Time
	// Merge items (00215): the PR head the review approved, why and at which
	// head a fix was requested, and how many fixes were requested so far.
	ApprovedHead, FixReason, FixHead string
	FixRequests                      int
	// FixRequestedAt is when the latest fix was requested (the 6 h wait counts
	// from it); nil = never. Written by WaitFixWatchmanItem,
	// NoteFixRequestWatchmanItem (and put back by UnnoteFixRequestWatchmanItem)
	// and, for a refused fix start, DeferFixStartWatchmanItem.
	FixRequestedAt *time.Time
	// WorkbenchFolderID is a merge item's repository, read once at queue
	// time (0 = the home folder).
	WorkbenchFolderID int64
	// Owner-merge (00223, #2730): since when the merge waits for the owner
	// because the project's auto_merge stops it (nil = it does not), the
	// card's facts as the last pass saw them, and the owner's pending gesture
	// with when he made it (zero = none). Written by watchman_owner_merge.go
	// only.
	OwnerMergeSince *time.Time
	OwnerMergeCard  *OwnerMergeCard
	OwnerMergeAsk   OwnerMergeAsk
	// Guard items (00259, watchman_guard.go): the stopped call's key, its
	// redacted text while a check or an owner's stop is open, the branch it
	// worked on, and its one-time pass (PassBy "", watchman or owner).
	GuardKey, GuardText, GuardBranch string
	PassUntil, PassUsedAt            *time.Time
	PassBy                           string
	// MergePR is a stopped merge's pull request; PushRefs a stopped push's
	// remote, refs and commits (JSON, "" = none), PushUsedAt when the pre-push
	// hook let it through; GuardTask the target an Allow was for (0 = none).
	MergePR    *GuardPR
	PushRefs   string
	PushUsedAt *time.Time
	GuardTask  int64
}

// WatchmanOutcome is what a finished item records.
type WatchmanOutcome struct {
	Outcome, Choice, Rationale, Confidence, Importance, Category, ParkReason, Delivery, Error string
	PrecedentIDs                                                                              []int64
	RoundID                                                                                   int64
	CostUSD                                                                                   float64
	DecidedAt                                                                                 time.Time
}

// WatchmanExtraLimit is a limit the owner added to the built-in table.
type WatchmanExtraLimit struct {
	ID            int64
	Kind, Pattern string
	// AddedVia is where the owner added it: chat or cli ("" = before 00223).
	AddedVia string
}

const (
	watchmanQuestionMax  = 2048
	watchmanLeaseScanMax = 200
	watchmanItemCols     = `id, workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, attempts,
		lease_until, not_before, question, choice, rationale, precedent_ids, confidence, importance, category,
		unsure, park_reason, delivery, round_id, cost_usd, error, created_at, decided_at,
		feedback, feedback_text, feedback_at, check_done_at, COALESCE(moves, 0),
		approved_head, fix_reason, fix_head, fix_requests, fix_requested_at, COALESCE(workbench_folder_id, 0),
		owner_merge_since, owner_merge_card, COALESCE(owner_merge_ask, ''), COALESCE(owner_merge_ask_at, ''),
		guard_key, guard_text, guard_branch, pass_until, pass_used_at, pass_by, merge_pr, push_refs, push_used_at, COALESCE(guard_task, 0)`
)

func wmNullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return wmTime(*t)
}

func wmNullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func wmParseNullTime(s sql.NullString) (*time.Time, error) {
	if !s.Valid || s.String == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, s.String)
	if err != nil {
		return nil, fmt.Errorf("parsing watchman time %q: %w", s.String, err)
	}
	return &t, nil
}

func scanWatchmanItem(sc interface{ Scan(...any) error }) (*WatchmanItem, error) {
	var it WatchmanItem
	var sess, tgt, round sql.NullInt64
	var lease, notBefore, decided, fbAt, checkDone, fixAt, ownerSince, ownerCard, passUntil, passUsed, pushUsed sql.NullString
	var prec, created, mergePR string
	var unsure int
	if err := sc.Scan(&it.ID, &it.WorkbenchID, &sess, &tgt, &it.Kind, &it.RefKind, &it.RefID, &it.State, &it.Outcome, &it.Attempts,
		&lease, &notBefore, &it.Question, &it.Choice, &it.Rationale, &prec, &it.Confidence, &it.Importance, &it.Category,
		&unsure, &it.ParkReason, &it.Delivery, &round, &it.CostUSD, &it.Error, &created, &decided,
		&it.Feedback, &it.FeedbackText, &fbAt, &checkDone, &it.Moves,
		&it.ApprovedHead, &it.FixReason, &it.FixHead, &it.FixRequests, &fixAt, &it.WorkbenchFolderID,
		&ownerSince, &ownerCard, &it.OwnerMergeAsk.Ask, &it.OwnerMergeAsk.At,
		&it.GuardKey, &it.GuardText, &it.GuardBranch, &passUntil, &passUsed, &it.PassBy, &mergePR, &it.PushRefs, &pushUsed, &it.GuardTask); err != nil {
		return nil, err
	}
	it.SessionID, it.TargetID, it.RoundID = sess.Int64, tgt.Int64, round.Int64
	it.Unsure = unsure != 0
	if prec != "" {
		if err := json.Unmarshal([]byte(prec), &it.PrecedentIDs); err != nil {
			return nil, fmt.Errorf("parsing watchman precedent ids %q: %w", prec, err)
		}
	}
	var err error
	if it.CreatedAt, err = time.Parse(time.RFC3339, created); err != nil {
		return nil, fmt.Errorf("parsing watchman created_at %q: %w", created, err)
	}
	for _, f := range []struct {
		in  sql.NullString
		out **time.Time
	}{{lease, &it.LeaseUntil}, {notBefore, &it.NotBefore}, {decided, &it.DecidedAt}, {fbAt, &it.FeedbackAt}, {checkDone, &it.CheckDoneAt}, {fixAt, &it.FixRequestedAt}, {ownerSince, &it.OwnerMergeSince},
		{passUntil, &it.PassUntil}, {passUsed, &it.PassUsedAt}, {pushUsed, &it.PushUsedAt}} {
		if *f.out, err = wmParseNullTime(f.in); err != nil {
			return nil, err
		}
	}
	if ownerCard.Valid && ownerCard.String != "" {
		// A garbled card must not stop the queue: it reads as none, and the
		// next pass rewrites it.
		var card OwnerMergeCard
		if err := json.Unmarshal([]byte(ownerCard.String), &card); err != nil {
			slog.Warn("watchman: unreadable owner-merge card", "item", it.ID, "err", err)
		} else {
			it.OwnerMergeCard = &card
		}
	}
	if mergePR != "" {
		// Unreadable is none too: a merge without its PR is never allowed.
		var pr GuardPR
		if err := json.Unmarshal([]byte(mergePR), &pr); err != nil {
			slog.Warn("watchman: unreadable guard merge PR", "item", it.ID, "err", err)
		} else {
			it.MergePR = &pr
		}
	}
	return &it, nil
}

// WatchmanAskItemKind is the item kind of an ask of askKind: a review is
// review_doc, a check is check, a question (and anything else) is ask.
func WatchmanAskItemKind(askKind string) string {
	switch askKind {
	case "review":
		return "review_doc"
	case "check":
		return "check"
	}
	return "ask"
}

// WatchmanAskText is the text an ask's item shows, before redaction.
func WatchmanAskText(title, summary string) string {
	return strings.TrimSpace(strings.TrimSpace(title) + "\n" + strings.TrimSpace(summary))
}

// WatchmanPermissionText is the text a permission request's item shows,
// before redaction.
func WatchmanPermissionText(tool, summary string) string {
	return strings.TrimSpace("Tool: " + tool + "\n" + strings.TrimSpace(summary))
}

// QueueWatchmanWaitPoint queues it when its session is armed — for an ask,
// one neither an automation run filed nor a session an automation started
// (the scan's filter) — unless the wait point already has an item of any
// kind but a stall; id is that item's then, inserted false. id 0 and nothing written
// when the wait point is not the twin's. The arming read and the insert are
// two statements: a disarm between them leaves a queued item the twin does
// not act on (WATCHMAN-04).
func (db *DB) QueueWatchmanWaitPoint(it WatchmanItem) (id int64, inserted bool, err error) {
	if it.SessionID == 0 {
		return 0, false, nil
	}
	armed, err := db.WatchmanSessionArmed(it.SessionID)
	if err != nil || !armed {
		return 0, false, err
	}
	if it.RefKind == "ask" {
		// Only an owner's live session: none an automation started, none
		// being deleted (NotDeletingSQL), and no ask an automation filed.
		var ownerAsk bool
		if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM terminal_sessions WHERE id = ? AND automation_run_id IS NULL AND `+NotDeletingSQL+`)
			AND NOT EXISTS (SELECT 1 FROM owner_asks WHERE id = ? AND automation_run_id IS NOT NULL)`, it.SessionID, it.RefID).Scan(&ownerAsk); err != nil {
			return 0, false, fmt.Errorf("reading ask %d's automation: %w", it.RefID, err)
		}
		if !ownerAsk {
			return 0, false, nil
		}
	}
	return db.queueWatchmanItemOnce(it)
}

// watchmanHandoverBeforeWrite runs just before PromoteWatchmanHandover's
// write transaction; a seam for the race test.
var watchmanHandoverBeforeWrite = func() {}

// WatchmanHandoverHeld is the error of a handover item that waits for its
// session's finish gate: finish_session promotes the ask before the Watchman
// review gate runs and holds it there; the lease skips it until a finish
// that passes clears it, so the twin never continues a session that has not
// finished.
const WatchmanHandoverHeld = "waiting for the session's finish check to pass"

// watchmanHeldSQL is WatchmanHandoverHeld as an SQL literal.
var watchmanHeldSQL = `'` + strings.ReplaceAll(WatchmanHandoverHeld, "'", "''") + `'`

// watchmanNotHeld is the lease's filter of a held handover: one whose ask
// still waits for the finish (open, or answered by the twin as a question)
// is skipped; one whose ask went (deleted, withdrawn, answered by the owner)
// is leased, and the twin closes it without a decision.
var watchmanNotHeld = ` AND NOT (kind = 'handover' AND error = ` + watchmanHeldSQL + `
	AND EXISTS (SELECT 1 FROM owner_asks a WHERE a.id = watchman_items.ref_id AND ` + watchmanAskWaitsSQL + `))`

// watchmanAskWaitsSQL is true for owner_asks row "a" whose held handover still
// waits for the finish: the ask open, or answered by the twin as a question
// (a done non-handover item of it with outcome answered). One the owner
// answered, withdrawn or deleted does not wait.
const watchmanAskWaitsSQL = `(a.status = 'open'
		OR (a.status IN ('answered','delivered') AND EXISTS (SELECT 1 FROM watchman_items t
			WHERE t.ref_kind = 'ask' AND t.ref_id = a.id AND t.kind != 'handover' AND t.state = 'done' AND t.outcome = 'answered')))`

// SettleWatchmanHandoversTx settles session's held handovers inside the
// finish's own write transaction (a finish that passed): the one of ask
// askID (one of session's own items) is released to be decided, every other
// is closed superseded (a retry named another ask, or none). released reports
// the release.
func (db *DB) SettleWatchmanHandoversTx(tx *sql.Tx, sessionID, askID int64, now time.Time) (released bool, err error) {
	if _, err := tx.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'superseded', error = '', decided_at = ?
		WHERE session_id = ? AND kind = 'handover' AND state = 'queued' AND error = ? AND ref_id != ?`,
		wmTime(now), sessionID, WatchmanHandoverHeld, askID); err != nil {
		return false, fmt.Errorf("closing session %d's other handovers: %w", sessionID, err)
	}
	if askID == 0 {
		return false, nil
	}
	// Only sessionID's own item: an ask a restart carried to the replacement
	// (moveHeldHandoversTx) after this finish validated it is not released by
	// the old session.
	res, err := tx.Exec(`UPDATE watchman_items SET error = ''
		WHERE session_id = ? AND ref_kind = 'ask' AND ref_id = ? AND kind = 'handover' AND state IN ('queued','deciding') AND error = ?`,
		sessionID, askID, WatchmanHandoverHeld)
	if err != nil {
		return false, fmt.Errorf("releasing the handover of ask %d: %w", askID, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// watchmanSessionLiveSQL is true for a watchman_items row (unaliased)
// whose session is live: not finished, not being deleted. A held handover of
// it may still pass a finish and be released, and an open check of it be
// answered; those of any other session are closed by upkeep
// (CloseStaleWatchmanHandovers, CloseStaleGuardChecks) and never leased.
const watchmanSessionLiveSQL = `EXISTS (SELECT 1 FROM terminal_sessions ts WHERE ts.id = watchman_items.session_id
		AND ts.finished_at IS NULL AND ts.` + NotDeletingSQL + `)`

// CloseStaleWatchmanHandovers closes superseded every held handover whose
// session will not pass a finish any more: it ended without one, is being
// deleted or is gone, or is no longer armed (daemon upkeep, every cycle).
// A held handover queued, or deciding under a lease that expired (its
// worker died mid-decision), is closed; a live lease is left to its worker.
func (db *DB) CloseStaleWatchmanHandovers(now time.Time) (int64, error) {
	nowS := wmTime(now)
	res, err := db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'superseded', error = '', decided_at = ?1, lease_until = NULL
		WHERE kind = 'handover' AND error = ?2
		  AND (state = 'queued' OR (state = 'deciding' AND lease_until < ?1))
		  AND (NOT `+watchmanSessionLiveSQL+` OR NOT `+watchmanItemCoveredOn(watchmanArmingTable)+`)`, nowS, WatchmanHandoverHeld)
	if err != nil {
		return 0, fmt.Errorf("closing stale watchman handovers: %w", err)
	}
	return res.RowsAffected()
}

// PromoteWatchmanHandover makes ask it.RefID the twin's handover in one write
// transaction, held (WatchmanHandoverHeld) when held is true, released when
// it is false: a queued or deciding item of the ask that is not a handover
// yet, or a held one, becomes kind handover with that hold (the twin
// deciding it as a question re-reads the kind in its finish transaction and
// takes it again as a handover). With no item at all a handover is inserted —
// only for an open ask that no automation run filed, of an armed session no
// automation started (QueueWatchmanWaitPoint's guards). An ask the twin
// already answered as a question (its item done, outcome answered) gets a
// second row, the handover, beside it — the earlier answer stays in the
// journal and the twin decides the handover without answering the ask
// again. A handover closed superseded whose ask still waits (open, or
// answered by the twin as a question) reopens, so a session re-armed, or a
// finish that names the ask again, hands it over after all — the same row,
// so its created_at, cost and moves carry over and the superseded close is
// not journalled apart; any other handover released or done is left. So
// a scan or writer racing it ends with exactly one handover row. It
// carries the insert's workbench, session, target and
// question; promoted reports a handover it wrote, inserted a new row. A
// folder suggestion is never promoted (both false).
func (db *DB) PromoteWatchmanHandover(it WatchmanItem, held bool) (promoted, inserted bool, err error) {
	watchmanHandoverBeforeWrite()
	q := []rune(it.Question)
	if len(q) > watchmanQuestionMax {
		q = q[:watchmanQuestionMax]
	}
	hold := ""
	if held {
		hold = WatchmanHandoverHeld
	}
	err = db.WithTx(func(tx *sql.Tx) error {
		// A folder suggestion is never the twin's, not even as a handover.
		var folderAsk int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM owner_asks WHERE id = ? AND kind = ?`, it.RefID, AskKindFolder).Scan(&folderAsk); err != nil {
			return err
		}
		if folderAsk > 0 {
			return nil
		}
		res, err := tx.Exec(`UPDATE watchman_items SET kind = 'handover', error = ?
			WHERE ref_kind = 'ask' AND ref_id = ? AND state IN ('queued','deciding')
			  AND (kind != 'handover' OR error = ?)`, hold, it.RefID, WatchmanHandoverHeld)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			promoted = true
			return nil
		}
		var armed int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM (`+armedSessionsFrom()+` AND ts.id = ?)`, it.SessionID).Scan(&armed); err != nil {
			return err
		}
		if armed == 0 {
			return nil
		}
		// A handover closed superseded (its hold went stale: the session was
		// disarmed, or a finish named another ask) whose ask still waits is
		// offered again: it reopens as a fresh handover with this hold.
		res, err = tx.Exec(`UPDATE watchman_items SET state = 'queued', outcome = '', error = ?1, attempts = 0, lease_until = NULL,
				not_before = NULL, decided_at = NULL, session_id = ?2, target_id = ?3, question = ?4
			WHERE ref_kind = 'ask' AND ref_id = ?5 AND kind = 'handover' AND state = 'done' AND outcome = 'superseded'
			  AND EXISTS (SELECT 1 FROM owner_asks a WHERE a.id = ?5 AND a.automation_run_id IS NULL
			              AND (a.status = 'open' OR (a.status IN ('answered','delivered') AND EXISTS (SELECT 1 FROM watchman_items t
			                   WHERE t.ref_kind = 'ask' AND t.ref_id = a.id AND t.kind != 'handover' AND t.state = 'done' AND t.outcome = 'answered'))))
			  AND EXISTS (SELECT 1 FROM terminal_sessions WHERE id = ?2 AND automation_run_id IS NULL AND `+NotDeletingSQL+`)`,
			hold, wmNullID(it.SessionID), wmNullID(it.TargetID), string(q), it.RefID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			promoted = true
			return nil
		}
		// No row: an open ask. Only a done question the twin answered: that
		// ask, answered or delivered.
		res, err = tx.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, question, error, created_at)
			SELECT ?1, ?2, ?3, 'handover', 'ask', ?4, ?5, ?6, ?7
			WHERE NOT EXISTS (SELECT 1 FROM watchman_items WHERE ref_kind = 'ask' AND ref_id = ?4
			                  AND (kind = 'handover' OR state != 'done' OR outcome != 'answered'))
			  AND EXISTS (SELECT 1 FROM owner_asks WHERE id = ?4 AND automation_run_id IS NULL
			              AND CASE WHEN EXISTS (SELECT 1 FROM watchman_items WHERE ref_kind = 'ask' AND ref_id = ?4)
			                   THEN status IN ('answered','delivered') ELSE status = 'open' END)
			  AND EXISTS (SELECT 1 FROM terminal_sessions WHERE id = ?2 AND automation_run_id IS NULL AND `+NotDeletingSQL+`)
			ON CONFLICT(ref_kind, ref_id, kind) DO NOTHING`,
			it.WorkbenchID, wmNullID(it.SessionID), wmNullID(it.TargetID), it.RefID, string(q), hold, wmTime(time.Now()))
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		inserted = n > 0
		promoted = inserted
		return nil
	})
	if err != nil {
		return false, false, fmt.Errorf("marking ask %d Watchman's handover: %w", it.RefID, err)
	}
	return promoted, inserted, nil
}

// WatchmanAskAnsweredByTwin reports whether the twin answered ask askID as a
// question (a done item of the ask, not its handover, outcome answered).
func (db *DB) WatchmanAskAnsweredByTwin(askID int64) (bool, error) {
	var yes bool
	err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM watchman_items WHERE ref_kind = 'ask' AND ref_id = ?
		AND kind != 'handover' AND state = 'done' AND outcome = 'answered')`, askID).Scan(&yes)
	if err != nil {
		return false, fmt.Errorf("reading the twin's answer of ask %d: %w", askID, err)
	}
	return yes, nil
}

// watchmanScanBeforeInsert runs between the scan's read and its inserts; a
// seam for the race test.
var watchmanScanBeforeInsert = func() {}

// queueWatchmanItemOnce inserts it queued unless (ref_kind, ref_id) already
// has an item of any kind — one statement, so a writer racing the scan, or
// an item whose kind changed (a handover), never gets a second row. When
// one exists, its id (the oldest) is returned with inserted false. A stall
// does not count: it is a journal line, not a wait point, and shares the ref
// ('session', S) with the review before the session's first round.
func (db *DB) queueWatchmanItemOnce(it WatchmanItem) (id int64, inserted bool, err error) {
	created := it.CreatedAt
	if created.IsZero() {
		created = time.Now()
	}
	q := []rune(it.Question)
	if len(q) > watchmanQuestionMax {
		q = q[:watchmanQuestionMax]
	}
	res, err := db.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, not_before, question, created_at)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?
		WHERE NOT EXISTS (SELECT 1 FROM watchman_items WHERE ref_kind = ? AND ref_id = ? AND kind != 'stall')
		ON CONFLICT(ref_kind, ref_id, kind) DO NOTHING`,
		it.WorkbenchID, wmNullID(it.SessionID), wmNullID(it.TargetID), it.Kind, it.RefKind, it.RefID, wmNullTime(it.NotBefore), string(q), wmTime(created),
		it.RefKind, it.RefID)
	if err != nil {
		return 0, false, fmt.Errorf("queueing watchman item %s/%d: %w", it.RefKind, it.RefID, err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		id, err = res.LastInsertId()
		return id, true, err
	}
	err = db.QueryRow(`SELECT id FROM watchman_items WHERE ref_kind = ? AND ref_id = ? AND kind != 'stall' ORDER BY id LIMIT 1`, it.RefKind, it.RefID).Scan(&id)
	if err != nil {
		return 0, false, fmt.Errorf("reading queued watchman item %s/%d: %w", it.RefKind, it.RefID, err)
	}
	return id, false, nil
}

// WatchmanItemByRef is the item of kind for wait point (refKind, refID);
// nil when there is none.
func (db *DB) WatchmanItemByRef(refKind string, refID int64, kind string) (*WatchmanItem, error) {
	it, err := scanWatchmanItem(db.QueryRow(`SELECT `+watchmanItemCols+` FROM watchman_items
		WHERE ref_kind = ? AND ref_id = ? AND kind = ?`, refKind, refID, kind))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading watchman item %s/%d: %w", refKind, refID, err)
	}
	return it, nil
}

// ScanWatchmanWaitPoints queues the wait points of armed sessions that have
// no item: open asks (none of an automation's) and pending permission
// requests — the recovery of a writer whose insert failed (spec §7).
// question turns an item's text into its stored question (redacted and
// clipped; internal/db cannot import the redactor). n is how many it queued.
func (db *DB) ScanWatchmanWaitPoints(now time.Time, question func(string) string) (n int, err error) {
	sessions, err := db.WatchmanArmedSessions()
	if err != nil {
		return 0, err
	}
	var missed []WatchmanItem
	for _, s := range sessions {
		items, err := db.watchmanMissedWaitPoints(s.SessionID)
		if err != nil {
			return 0, err
		}
		missed = append(missed, items...)
	}
	watchmanScanBeforeInsert()
	for _, it := range missed {
		it.Question, it.CreatedAt = question(it.Question), now
		if _, inserted, err := db.queueWatchmanItemOnce(it); err != nil {
			return n, err
		} else if inserted {
			n++
		}
	}
	return n, nil
}

// watchmanMissedWaitPoints lists session's open asks (not an automation's,
// and never a folder suggestion: its answer acts on the Mac and is the
// owner's alone) and pending permission requests with no item of any kind, their Question
// the unredacted text.
func (db *DB) watchmanMissedWaitPoints(session int64) ([]WatchmanItem, error) {
	rows, err := db.Query(`SELECT 'ask', a.id, a.project_id, COALESCE(a.target_id, 0), a.kind, a.title, a.summary
		FROM owner_asks a JOIN terminal_sessions s ON s.id = a.session_id
		WHERE a.session_id = ? AND a.status = 'open' AND a.kind != '`+AskKindFolder+`'
		  AND a.automation_run_id IS NULL AND s.automation_run_id IS NULL AND s.`+NotDeletingSQL+`
		  AND NOT EXISTS (SELECT 1 FROM watchman_items w WHERE w.ref_kind = 'ask' AND w.ref_id = a.id)
		UNION ALL
		SELECT 'permission', r.id, r.workbench_id, 0, '', r.tool_name, r.summary
		FROM permission_requests r
		WHERE r.terminal_session_id = ? AND r.status = 'pending' AND r.terminal_call_id = ''
		  AND NOT EXISTS (SELECT 1 FROM watchman_items w WHERE w.ref_kind = 'permission' AND w.ref_id = r.id)
		ORDER BY 1, 2`, session, session)
	if err != nil {
		return nil, fmt.Errorf("scanning watchman wait points of session %d: %w", session, err)
	}
	defer rows.Close()
	var out []WatchmanItem
	for rows.Next() {
		it := WatchmanItem{SessionID: session}
		var askKind, a, b string
		if err := rows.Scan(&it.RefKind, &it.RefID, &it.WorkbenchID, &it.TargetID, &askKind, &a, &b); err != nil {
			return nil, err
		}
		if it.RefKind == "ask" {
			it.Kind, it.Question = WatchmanAskItemKind(askKind), WatchmanAskText(a, b)
		} else {
			it.Kind, it.Question = "permission", WatchmanPermissionText(a, b)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// LeaseArmedWatchmanItem takes the oldest queued or waiting_fix item
// (not_before reached; a merge item waiting for the agent's fix looks at the
// PR again) or deciding item whose lease expired that eligible accepts, and moves it
// to deciding with attempts+1 and lease_until = now+lease. Nil when none.
// The move is a compare-and-set, so two workers never get the same item; it
// also requires the item's session to be armed at that statement
// (armedSessionsFrom; a handover by its arming row), so a disarm between
// the caller's arming read and the lease leaves the item queued
// (WATCHMAN-04). A check of a command (guard) is taken only while no other
// one is being decided, so checks hold one of the pool's places at most
// (watchmanOneCheck), and one tried before goes behind those tried less often,
// so a check that keeps failing does not keep that place. armedOnly false (tests) leaves the arming out.
func (db *DB) LeaseArmedWatchmanItem(now time.Time, lease time.Duration, eligible func(WatchmanItem) bool) (*WatchmanItem, error) {
	return db.leaseWatchmanItem(now, lease, eligible, true)
}

// watchmanOneCheck keeps a guard item from being leased while another one is
// being decided; its one argument is the time now.
const watchmanOneCheck = ` AND (kind != 'guard' OR NOT EXISTS (SELECT 1 FROM watchman_items g
	WHERE g.kind = 'guard' AND g.state = 'deciding' AND g.lease_until >= ? AND g.id != watchman_items.id))`

// watchmanLeasable is true for an item that may be leased; it binds the time
// now three times.
var watchmanLeasable = `((state IN ('queued','waiting_fix') AND (not_before IS NULL OR not_before <= ?)) OR (state = 'deciding' AND lease_until < ?))` +
	watchmanNotHeld + watchmanOneCheck

func (db *DB) leaseWatchmanItem(now time.Time, lease time.Duration, eligible func(WatchmanItem) bool, armedOnly bool) (*WatchmanItem, error) {
	armed := ""
	if armedOnly {
		armed = ` AND ` + watchmanItemArmedSQL()
	}
	nowS := wmTime(now)
	until := now.Add(lease)
	take := func(c *WatchmanItem) (bool, error) {
		if eligible != nil && !eligible(*c) {
			return false, nil
		}
		res, err := db.Exec(`UPDATE watchman_items SET state = 'deciding', attempts = attempts + 1, lease_until = ?
			WHERE id = ? AND kind = ? AND attempts = ?
			  AND `+watchmanLeasable+armed,
			wmTime(until), c.ID, c.Kind, c.Attempts, nowS, nowS, nowS)
		if err != nil {
			return false, fmt.Errorf("leasing watchman item %d: %w", c.ID, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return false, nil // another worker took it, its kind changed or its session was disarmed
		}
		c.State, c.Attempts = "deciding", c.Attempts+1
		u := until.UTC().Truncate(time.Second)
		c.LeaseUntil = &u
		return true, nil
	}
	afterCreated, afterID, checksSeen := "", int64(0), false
	for {
		cands, err := db.watchmanLeaseCandidates(nowS, afterCreated, afterID)
		if err != nil {
			return nil, err
		}
		for _, c := range cands {
			turn := []*WatchmanItem{c}
			if c.Kind == "guard" && checksSeen {
				continue
			}
			if c.Kind == "guard" && c.Attempts > 0 {
				// The checks' turn, but not this one's before the others.
				checksSeen = true
				if turn, err = db.watchmanCheckCandidates(nowS); err != nil {
					return nil, err
				}
			}
			for _, c := range turn {
				if ok, err := take(c); err != nil {
					return nil, err
				} else if ok {
					return c, nil
				}
			}
		}
		if len(cands) < watchmanLeaseScanMax {
			return nil, nil
		}
		last := cands[len(cands)-1]
		afterCreated, afterID = wmTime(last.CreatedAt), last.ID
	}
}

// watchmanLeaseCandidates returns one page of leasable items after the
// (created_at, id) cursor, oldest first.
func (db *DB) watchmanLeaseCandidates(nowS, afterCreated string, afterID int64) ([]*WatchmanItem, error) {
	return db.scanWatchmanLeasable(`(created_at > ? OR (created_at = ? AND id > ?)) ORDER BY created_at, id`, nowS, afterCreated, afterCreated, afterID)
}

// watchmanCheckCandidates returns the leasable checks in the order they take
// their place: tried less often first, then the oldest.
func (db *DB) watchmanCheckCandidates(nowS string) ([]*WatchmanItem, error) {
	return db.scanWatchmanLeasable(`kind = 'guard' ORDER BY attempts, created_at, id`, nowS)
}

// scanWatchmanLeasable returns the first watchmanLeaseScanMax leasable items
// under rest, a filter with its order, and its arguments.
func (db *DB) scanWatchmanLeasable(rest, nowS string, args ...any) ([]*WatchmanItem, error) {
	args = append(append([]any{nowS, nowS, nowS}, args...), watchmanLeaseScanMax)
	rows, err := db.Query(`SELECT `+watchmanItemCols+` FROM watchman_items WHERE `+watchmanLeasable+` AND `+rest+` LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("scanning watchman items: %w", err)
	}
	defer rows.Close()
	var out []*WatchmanItem
	for rows.Next() {
		it, err := scanWatchmanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// CountDecidingWatchmanItems counts items whose lease is still running.
func (db *DB) CountDecidingWatchmanItems(now time.Time) (int, error) {
	return db.CountDecidingWatchmanItemsExcept(now)
}

// CountDecidingWatchmanItemsExcept counts items whose lease is still running,
// leaving out the given kinds (a merge makes no model call, so it does not
// take a slot of the strong-tier pool).
func (db *DB) CountDecidingWatchmanItemsExcept(now time.Time, kinds ...string) (int, error) {
	q := `SELECT COUNT(*) FROM watchman_items WHERE state = 'deciding' AND lease_until >= ?`
	args := []any{wmTime(now)}
	if len(kinds) > 0 {
		q += ` AND kind NOT IN (?` + strings.Repeat(`, ?`, len(kinds)-1) + `)`
		for _, k := range kinds {
			args = append(args, k)
		}
	}
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting deciding watchman items: %w", err)
	}
	return n, nil
}

// FinishWatchmanItemTx records the outcome inside tx (the answer's transaction)
// while the item is still deciding under the lease the caller holds; false
// when the lease is stale and nothing was written. A merge item's owner-merge
// columns are dropped with it.
func (db *DB) FinishWatchmanItemTx(tx *sql.Tx, id int64, lease time.Time, o WatchmanOutcome) (bool, error) {
	prec := o.PrecedentIDs
	if prec == nil {
		prec = []int64{}
	}
	precJSON, err := json.Marshal(prec)
	if err != nil {
		return false, err
	}
	decided := o.DecidedAt
	if decided.IsZero() {
		decided = time.Now()
	}
	res, err := tx.Exec(`UPDATE watchman_items SET state = 'done', outcome = ?, choice = ?, rationale = ?, confidence = ?,
			importance = ?, category = ?, park_reason = ?, delivery = ?, error = ?, precedent_ids = ?, round_id = ?,
			cost_usd = cost_usd + ?, decided_at = ?, lease_until = NULL, `+dropOwnerMerge+`
		WHERE id = ? AND state = 'deciding' AND lease_until = ?`,
		o.Outcome, o.Choice, o.Rationale, o.Confidence, o.Importance, o.Category, o.ParkReason, o.Delivery, o.Error,
		string(precJSON), wmNullID(o.RoundID), o.CostUSD, wmTime(decided), id, wmTime(lease))
	if err != nil {
		return false, fmt.Errorf("finishing watchman item %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RequeueWatchmanItem hands a deciding item back to the queue, not before
// notBefore, keeping errText; costUSD, what the attempt's calls cost, is added
// to the item's cost. False when the lease is stale. The attempt judged
// nothing, so a merge item's owner-merge card and gesture stay (served and now:
// ownerMergeNotBefore).
func (db *DB) RequeueWatchmanItem(id int64, lease time.Time, notBefore time.Time, errText string, costUSD float64, served OwnerMergeAsk, now time.Time) (bool, error) {
	// A handover promoted and held meanwhile keeps its hold.
	res, err := db.Exec(`UPDATE watchman_items SET state = 'queued', lease_until = NULL, cost_usd = cost_usd + ?, `+ownerMergeNotBefore+`,
			error = CASE WHEN kind = 'handover' AND error = ? THEN error ELSE ? END
		WHERE id = ? AND state = 'deciding' AND lease_until = ?`, costUSD, served.Ask, served.At, wmTime(now), wmTime(notBefore), WatchmanHandoverHeld, errText, id, wmTime(lease))
	if err != nil {
		return false, fmt.Errorf("requeueing watchman item %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DropWatchmanItem deletes a deciding item under the caller's lease — its
// wait point went away before the twin answered (the ask was withdrawn or
// superseded), so there is nothing to journal; false when the lease is stale.
func (db *DB) DropWatchmanItem(id int64, lease time.Time) (bool, error) {
	res, err := db.Exec(`DELETE FROM watchman_items WHERE id = ? AND state = 'deciding' AND lease_until = ?`, id, wmTime(lease))
	if err != nil {
		return false, fmt.Errorf("dropping watchman item %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReleaseWatchmanItem hands a deciding item back to the queue as if this
// attempt never ran (attempts-1), not before notBefore — a short backoff, so
// a release that repeats (a kind changed, a read that failed) cannot spin
// the twin's wake-on-finish: the worker stopped (shutdown) or the item
// changed under it. costUSD, what the released attempt's calls cost, is
// added to the item's cost. The attempt judged nothing, so a merge item's
// owner-merge card and gesture stay (served and now: ownerMergeNotBefore).
// False when the lease is stale.
func (db *DB) ReleaseWatchmanItem(id int64, lease time.Time, costUSD float64, notBefore time.Time, served OwnerMergeAsk, now time.Time) (bool, error) {
	res, err := db.Exec(`UPDATE watchman_items SET state = 'queued', lease_until = NULL, attempts = MAX(attempts - 1, 0),
			cost_usd = cost_usd + ?, `+ownerMergeNotBefore+`
		WHERE id = ? AND state = 'deciding' AND lease_until = ?`, costUSD, served.Ask, served.At, wmTime(now), wmTime(notBefore), id, wmTime(lease))
	if err != nil {
		return false, fmt.Errorf("releasing watchman item %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DeferWatchmanItem hands a deciding item back to the queue, not before
// notBefore, as if this attempt never ran (attempts-1): the item waits for
// something outside the twin (a spec review still running, the owner
// writing review comments), or — moved — its diff moved after the
// decision, counted in moves (never in attempts). costUSD, what the
// attempt's calls cost, is added to the item's cost. fresh gives every spent
// attempt back, not only this one: the pass succeeded, so failures before it
// no longer count. A merge item that waits
// here is off the owner-merge gate: its card, but for a kept reason
// (leaveOwnerMerge), and its gesture are dropped (served and now:
// ownerMergeNotBefore). False when the lease is stale.
func (db *DB) DeferWatchmanItem(id int64, lease, notBefore time.Time, costUSD float64, moved, fresh bool, served OwnerMergeAsk, now time.Time) (bool, error) {
	move := 0
	if moved {
		move = 1
	}
	res, err := db.Exec(`UPDATE watchman_items SET state = 'queued', lease_until = NULL,
			attempts = CASE WHEN ? THEN 0 ELSE MAX(attempts - 1, 0) END,
			`+ownerMergeNotBefore+`, cost_usd = cost_usd + ?, moves = COALESCE(moves, 0) + ?,
			`+leaveOwnerMerge+`
		WHERE id = ? AND state = 'deciding' AND lease_until = ?`, fresh, served.Ask, served.At, wmTime(now), wmTime(notBefore), costUSD, move, id, wmTime(lease))
	if err != nil {
		return false, fmt.Errorf("deferring watchman item %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// WatchmanTwinReviewRounds counts the review rounds the twin sent on
// sessionID asking for changes since its last Approve there (review_code
// items finished changes after the newest one finished approved).
func (db *DB) WatchmanTwinReviewRounds(sessionID int64) (int, error) {
	var n int
	err := db.QueryRow(`SELECT COUNT(*) FROM watchman_items
		WHERE session_id = ? AND kind = 'review_code' AND state = 'done' AND outcome = 'changes'
		  AND id > COALESCE((SELECT MAX(id) FROM watchman_items
			WHERE session_id = ? AND kind = 'review_code' AND state = 'done' AND outcome = 'approved'), 0)`,
		sessionID, sessionID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("counting Watchman's review rounds of session %d: %w", sessionID, err)
	}
	return n, nil
}

// WatchmanItemKindTx is item id's kind inside tx (the finish transaction's
// re-read).
func (db *DB) WatchmanItemKindTx(tx *sql.Tx, id int64) (string, error) {
	var kind string
	if err := tx.QueryRow(`SELECT kind FROM watchman_items WHERE id = ?`, id).Scan(&kind); err != nil {
		return "", fmt.Errorf("reading watchman item %d kind: %w", id, err)
	}
	return kind, nil
}

// DoneWatchmanItemsWithError lists answered done items of kind whose error
// is exactly errText, oldest first (a step after the answer still owed).
func (db *DB) DoneWatchmanItemsWithError(kind, errText string) ([]WatchmanItem, error) {
	rows, err := db.Query(`SELECT `+watchmanItemCols+` FROM watchman_items
		WHERE kind = ? AND state = 'done' AND outcome = 'answered' AND error = ? ORDER BY id`, kind, errText)
	if err != nil {
		return nil, fmt.Errorf("listing watchman items with an owed step: %w", err)
	}
	defer rows.Close()
	var out []WatchmanItem
	for rows.Next() {
		it, err := scanWatchmanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

// SetWatchmanItemError moves a done item's error from was to errText (a
// compare-and-set on the error: the step a later step owes); false when it
// was no longer was.
func (db *DB) SetWatchmanItemError(id int64, was, errText string) (bool, error) {
	res, err := db.Exec(`UPDATE watchman_items SET error = ? WHERE id = ? AND state = 'done' AND error = ?`, errText, id, was)
	if err != nil {
		return false, fmt.Errorf("setting watchman item %d error: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

var errWatchmanStepOver = errors.New("the owed step is over")

// ClaimWatchmanItemStep is SetWatchmanItemError for a step that is tried a
// bounded number of times: it also counts the try in attempts (reset by
// ResetWatchmanItemAttemptsTx when the step became owed) and returns the
// count. The claim also requires the start's arming (watchmanStartArmed: the
// session's row or an armed target covering the destination) in the same
// statement; claimed false when the
// error was no longer was or the item is no longer armed. A handover whose ask
// is gone is not claimed. One that starts alone (WatchmanStartAlone) is not
// claimed on a closed target: the owner's or an agent's close that commits
// first wins, one after it leaves the start to go on. One once
// refused for an unguarded agent is also not claimed when its start is over
// (watchmanStartOverTx) or another handover's start on its target is under way.
func (db *DB) ClaimWatchmanItemStep(id int64, was, errText string) (tries int, claimed bool, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		//nolint:gosec // G202: watchmanStartArmed is a constant predicate built once from a constant table name; every value is a bound arg.
		res, err := tx.Exec(`UPDATE watchman_items SET error = ?, attempts = attempts + 1
			WHERE id = ? AND state = 'done' AND error = ? AND `+watchmanStartArmed,
			errText, id, was)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		over, refused, err := watchmanStartOverTx(context.Background(), tx, id)
		if err != nil {
			return err
		}
		if over == WatchmanOverHandoverGone {
			return errWatchmanStepOver // rolls the claim back
		}
		if over == WatchmanOverTargetClosed {
			var session int64
			if err := tx.QueryRow(`SELECT COALESCE(session_id, 0) FROM watchman_items WHERE id = ?`, id).Scan(&session); err != nil {
				return err
			}
			alone, err := WatchmanStartAlone(context.Background(), tx, session)
			if err != nil {
				return err
			}
			if alone {
				return errWatchmanStepOver
			}
		}
		if refused {
			var other bool
			if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM watchman_items o JOIN watchman_items wi ON wi.id = ? AND o.target_id = wi.target_id
				WHERE o.kind = 'handover' AND o.state = 'done' AND o.error = ? AND o.id <> wi.id)`, id, errText).Scan(&other); err != nil {
				return err
			}
			if over != "" || other {
				return errWatchmanStepOver
			}
		}
		claimed = true
		return tx.QueryRow(`SELECT attempts FROM watchman_items WHERE id = ?`, id).Scan(&tries)
	})
	if errors.Is(err, errWatchmanStepOver) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("claiming watchman item %d step: %w", id, err)
	}
	return tries, claimed, nil
}

// ResetWatchmanItemAttemptsTx zeroes a finished item's attempts inside tx: the
// count is the owed step's from then on.
func (db *DB) ResetWatchmanItemAttemptsTx(tx *sql.Tx, id int64) error {
	if _, err := tx.Exec(`UPDATE watchman_items SET attempts = 0 WHERE id = ?`, id); err != nil {
		return fmt.Errorf("resetting watchman item %d attempts: %w", id, err)
	}
	return nil
}

// The error of a "Continue" handover whose next session is owed: pending
// until a start claims it, claimed while that start runs.
const (
	WatchmanStartPending = "next session not started yet"
	WatchmanStartClaimed = "next session starting"
)

// watchmanArmingTable is the arming relation the twin's rules read. The
// rules are built over a relation name (…On) so WatchmanCoveringTargetTx can
// run the very same rules over one target's arming alone.
const watchmanArmingTable = "watchman_arming"

// watchmanArmedTargetsOn is every target an armed target in arming covers
// (its subtree).
func watchmanArmedTargetsOn(arming string) string {
	return `WITH RECURSIVE sub(id) AS (
			SELECT ref_id FROM ` + arming + ` WHERE scope = 'target'
			UNION
			SELECT t.id FROM targets t JOIN sub ON t.parent_id = sub.id
		) SELECT id FROM sub`
}

// watchmanItemOwnArmedOn is a watchman_items row's arming in its session's own
// right, finished session or not: its session's own arming row, or an armed
// target covering the item's target or its session's target. It is never
// NULL: a NULL session or target (none, or a session gone) is not armed.
func watchmanItemOwnArmedOn(arming string) string {
	return `COALESCE(watchman_items.session_id IN (SELECT ref_id FROM ` + arming + ` WHERE scope = 'session')
	OR watchman_items.target_id IN (` + watchmanArmedTargetsOn(arming) + `)
	OR (SELECT ts.target_id FROM terminal_sessions ts WHERE ts.id = watchman_items.session_id AND ts.` + NotDeletingSQL + `)
		IN (` + watchmanArmedTargetsOn(arming) + `), 0)`
}

// watchmanItemCoveredOn is watchmanItemOwnArmedOn, or the item's session
// covered through its parent (coveredCTE), finished or not; never NULL, so NOT
// of it holds too (CloseStaleWatchmanHandovers).
func watchmanItemCoveredOn(arming string) string {
	return `(` + watchmanItemOwnArmedOn(arming) + ` OR COALESCE(watchman_items.session_id IN (
		` + armedTargetsCTE(arming) + `, ` + coveredCTE(arming) + ` SELECT id FROM covered), 0))`
}

// watchmanItemArmedSQL is the lease's arming rule on a watchman_items row
// (unaliased). A merge outlives its session (finish_session ends it before
// the PR's CI is through) and acts on a branch, so it needs the session's own
// arming row or a target (watchmanItemOwnArmedOn). A handover outlives it
// too, but only decides: a covered parent is enough. Every other kind needs a
// live covered session.
func watchmanItemArmedSQL() string {
	return `(CASE watchman_items.kind WHEN 'merge' THEN ` + watchmanItemOwnArmedOn(watchmanArmingTable) + `
	WHEN 'handover' THEN ` + watchmanItemCoveredOn(watchmanArmingTable) + `
	ELSE watchman_items.session_id IN (SELECT id FROM (` + armedSessionsFrom() + `)) END)`
}

// watchmanStartArmed authorises starting a handover's next session on the
// item's target (its destination): the session's own arming row, or an armed
// target covering that destination — never the source session's target.
var watchmanStartArmed = watchmanStartArmedOn(watchmanArmingTable)

func watchmanStartArmedOn(arming string) string {
	return `(watchman_items.session_id IN (SELECT ref_id FROM ` + arming + ` WHERE scope = 'session')
	OR watchman_items.target_id IN (` + watchmanArmedTargetsOn(arming) + `))`
}

// WatchmanStartArmed reports whether the twin may start the next session of
// a handover of session on target (its destination): the session armed
// directly, or target or one of its ancestors armed. The source session's
// own target does not count (WatchmanItemArmed's lease fallback).
func (db *DB) WatchmanStartArmed(sessionID, targetID int64) (bool, error) {
	var n int
	err := db.QueryRow(watchmanStartArmedSQL, targetID, sessionID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("checking watchman start arming of session %d / target %d: %w", sessionID, targetID, err)
	}
	return n > 0, nil
}

// watchmanItemOpenSQL is a watchman_items row (unaliased) the twin still
// acts on as the lease scans it: queued, waiting_fix or deciding. A held
// handover counts only while its session can still pass the finish that
// releases it (watchmanSessionLiveSQL); the lease skips it while its ask
// waits (watchmanNotHeld) and upkeep closes it once the session cannot
// finish (CloseStaleWatchmanHandovers). An ask-bound item counts only while
// its ask is the twin's to answer (twin handle): open, or — for a handover —
// answered by the twin as a question (watchmanAskWaitsSQL); one the owner
// answered or withdrew, or that is gone, closes with no decision.
var watchmanItemOpenSQL = `watchman_items.state IN ('queued', 'waiting_fix', 'deciding')
	AND NOT (watchman_items.kind = 'handover' AND watchman_items.error = ` + watchmanHeldSQL + ` AND NOT ` + watchmanSessionLiveSQL + `)
	AND (watchman_items.ref_kind <> 'ask' OR EXISTS (SELECT 1 FROM owner_asks a WHERE a.id = watchman_items.ref_id
		AND (a.status = 'open' OR (watchman_items.kind = 'handover' AND ` + watchmanAskWaitsSQL + `))))`

// watchmanStartOwedSQL is a watchman_items row (unaliased) that owes its
// handover's next session's start (?2, ?3: WatchmanStartPending,
// WatchmanStartClaimed).
const watchmanStartOwedSQL = `watchman_items.kind = 'handover' AND watchman_items.state = 'done' AND watchman_items.error IN (?2, ?3)`

// watchmanSessionActsOn is true when the arming in relation arming lets the
// twin act for session ?1 in its own right, by the rules it acts under: a
// live session (ownArmedSessionsOn), an open handover or merge that outlives
// its session (watchmanItemOwnArmedOn) or a handover's owed start it claims
// (watchmanStartArmed). The items are only the candidates in JSON array ?4
// (watchmanCoverCandidatesTx), read by id. Coverage through a parent is
// named apart (WatchmanCoveringSessionTx).
func watchmanSessionActsOn(arming string) string {
	return `EXISTS (SELECT 1 FROM (` + ownArmedSessionsOn(arming) + ` AND ts.id = ?1))
	OR EXISTS (SELECT 1 FROM watchman_items WHERE watchman_items.id IN (SELECT value FROM json_each(?4))
		AND watchman_items.session_id = ?1 AND ` + watchmanItemOpenSQL + ` AND watchman_items.kind IN ('handover', 'merge')
		AND ` + watchmanItemOwnArmedOn(arming) + `)
	OR EXISTS (SELECT 1 FROM watchman_items WHERE watchman_items.id IN (SELECT value FROM json_each(?4))
		AND watchman_items.session_id = ?1 AND ` + watchmanStartOwedSQL + ` AND ` + watchmanStartArmedOn(arming) + `)`
}

// WatchmanCoveringTargetTx is the oldest-armed target whose arming alone
// still lets the twin act for sessionID (0 = none), read in tx: each
// candidate target is run through the twin's own rules
// (watchmanSessionActsOn) as the only arming row, so the answer cannot drift
// from what the twin does. Call it after the session's own row is gone. The
// work is bounded by the session: its open items and owed starts are read
// once, and only the armed targets at or above their targets or the
// session's are tried (every rule covers a target's subtree, so no other
// can count). It parses no timestamp, so a bad row elsewhere does not stop a
// Take back.
func WatchmanCoveringTargetTx(ctx context.Context, tx *sql.Tx, sessionID int64) (int64, error) {
	items, targets, err := watchmanCoverCandidatesTx(ctx, tx, sessionID)
	if err != nil {
		return 0, err
	}
	q := `WITH one_arming(scope, ref_id) AS (SELECT 'target', ?5) SELECT ` + watchmanSessionActsOn("one_arming")
	for _, id := range targets {
		var acts bool
		if err := tx.QueryRowContext(ctx, q, sessionID, WatchmanStartPending, WatchmanStartClaimed, items, id).Scan(&acts); err != nil {
			return 0, fmt.Errorf("reading whether target %d covers session %d: %w", id, sessionID, err)
		}
		if acts {
			return id, nil
		}
	}
	return 0, nil
}

// watchmanCoverCandidatesTx reads what WatchmanCoveringTargetTx tries, in
// two reads: items, the JSON array of sessionID's open items and owed
// starts; targets, the armed targets at or above those items' targets or
// the session's own (not being deleted), oldest-armed first.
func watchmanCoverCandidatesTx(ctx context.Context, tx *sql.Tx, sessionID int64) (items string, targets []int64, err error) {
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(json_group_array(watchman_items.id), '[]') FROM watchman_items
		WHERE watchman_items.session_id = ?1 AND ((`+watchmanItemOpenSQL+`) OR (`+watchmanStartOwedSQL+`))`,
		sessionID, WatchmanStartPending, WatchmanStartClaimed).Scan(&items)
	if err != nil {
		return "", nil, fmt.Errorf("reading the open work of session %d: %w", sessionID, err)
	}
	rows, err := tx.QueryContext(ctx, `WITH RECURSIVE seed(id) AS (
			SELECT target_id FROM terminal_sessions WHERE id = ?1 AND target_id IS NOT NULL AND `+NotDeletingSQL+`
			UNION
			SELECT target_id FROM watchman_items WHERE id IN (SELECT value FROM json_each(?2)) AND target_id IS NOT NULL
		), up(id) AS (
			SELECT id FROM seed
			UNION
			SELECT t.parent_id FROM targets t JOIN up ON t.id = up.id WHERE t.parent_id IS NOT NULL
		)
		SELECT ref_id FROM watchman_arming WHERE scope = 'target' AND ref_id IN (SELECT id FROM up)
		ORDER BY armed_at, ref_id`, sessionID, items)
	if err != nil {
		return "", nil, fmt.Errorf("listing the armed targets above session %d: %w", sessionID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return "", nil, fmt.Errorf("listing the armed targets above session %d: %w", sessionID, err)
		}
		targets = append(targets, id)
	}
	if err := rows.Err(); err != nil {
		return "", nil, fmt.Errorf("listing the armed targets above session %d: %w", sessionID, err)
	}
	return items, targets, nil
}

// WatchmanCoveringSessionTx is the session above live session sessionID
// through which alone Watchman has it, 0 = none or sessionID is covered in
// its own right: the one the owner takes back.
func WatchmanCoveringSessionTx(ctx context.Context, tx *sql.Tx, sessionID int64) (int64, error) {
	var via int64
	err := tx.QueryRowContext(ctx, armedTargetsCTE(watchmanArmingTable)+`, `+coveredCTE(watchmanArmingTable)+`
		SELECT covered.via FROM covered JOIN terminal_sessions ts ON ts.id = covered.id
		WHERE covered.id = ? AND covered.via <> covered.id AND ts.finished_at IS NULL AND ts.`+NotDeletingSQL, sessionID).Scan(&via)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading the session that covers session %d: %w", sessionID, err)
	}
	return via, nil
}

// WatchmanSessionRowCovers reports whether sessionID, live or finished, has an
// arming row of its own or is covered through its parents: the part of the
// cover its own target does not show.
func WatchmanSessionRowCovers(ctx context.Context, q Querier, sessionID int64) (covers bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM watchman_arming WHERE scope = 'session' AND ref_id = ?1)
		OR ?1 IN (`+armedTargetsCTE(watchmanArmingTable)+`, `+coveredCTE(watchmanArmingTable)+` SELECT id FROM covered WHERE via <> id)`,
		sessionID).Scan(&covers)
	if err != nil {
		return false, fmt.Errorf("reading the arming of session %d: %w", sessionID, err)
	}
	return covers, nil
}

// WatchmanItemCovered reports whether the twin may still decide or speak for
// an item of session and target: WatchmanItemArmed, or the session covered
// through its parent (the session itself may have ended).
func (db *DB) WatchmanItemCovered(sessionID, targetID int64) (bool, error) {
	return watchmanItemCovered(db.QueryRow, sessionID, targetID)
}

// WatchmanItemCoveredTx is WatchmanItemCovered read inside tx.
func WatchmanItemCoveredTx(tx *sql.Tx, sessionID, targetID int64) (bool, error) {
	return watchmanItemCovered(tx.QueryRow, sessionID, targetID)
}

func watchmanItemCovered(queryRow func(query string, args ...any) *sql.Row, sessionID, targetID int64) (bool, error) {
	if armed, err := watchmanItemArmed(queryRow, sessionID, targetID); err != nil || armed {
		return armed, err
	}
	var n int
	err := queryRow(armedTargetsCTE(watchmanArmingTable)+`, `+coveredCTE(watchmanArmingTable)+`
		SELECT COUNT(*) FROM covered WHERE id = ?`, sessionID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("checking whether session %d is covered through its parent: %w", sessionID, err)
	}
	return n > 0, nil
}

// WatchmanItemArmed reports whether the twin may still act on the work of an
// item of session and target in the session's own right (merge, start, close):
// the session armed directly, or the item's target, the session's target or
// one of their ancestors armed (the session itself may have ended). A
// question of who may decide for the session is WatchmanItemCovered.
func (db *DB) WatchmanItemArmed(sessionID, targetID int64) (bool, error) {
	return watchmanItemArmed(db.QueryRow, sessionID, targetID)
}

// WatchmanItemArmedTx is WatchmanItemArmed read inside tx (a write that must
// not land after a Take back re-reads it in its own transaction).
func WatchmanItemArmedTx(tx *sql.Tx, sessionID, targetID int64) (bool, error) {
	return watchmanItemArmed(tx.QueryRow, sessionID, targetID)
}

func watchmanItemArmed(queryRow func(query string, args ...any) *sql.Row, sessionID, targetID int64) (bool, error) {
	var n int
	err := queryRow(`WITH RECURSIVE up(id) AS (
			SELECT ? WHERE ? > 0
			UNION
			SELECT target_id FROM terminal_sessions WHERE id = ? AND target_id IS NOT NULL AND `+NotDeletingSQL+`
			UNION
			SELECT t.parent_id FROM targets t JOIN up ON t.id = up.id WHERE t.parent_id IS NOT NULL
		)
		SELECT COUNT(*) FROM watchman_arming
		WHERE (scope = 'session' AND ref_id = ?) OR (scope = 'target' AND ref_id IN (SELECT id FROM up))`,
		targetID, targetID, sessionID, sessionID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("checking watchman arming of session %d / target %d: %w", sessionID, targetID, err)
	}
	return n > 0, nil
}

// NoteWatchmanItemDelivery records, on a done item, how its answer reached
// the session (the answer's line is typed after the commit that finished the
// item). It never touches error: the finish set it, and a start may have
// moved it since. "held" never replaces a value already there: the held
// line's retry runs in the background and may report its outcome
// (NoteWatchmanHeldDelivery) before this first note is written.
func (db *DB) NoteWatchmanItemDelivery(id int64, delivery string) error {
	if _, err := db.Exec(`UPDATE watchman_items SET delivery = ?1 WHERE id = ?2 AND state = 'done'
		AND (?1 != 'held' OR delivery = '')`,
		delivery, id); err != nil {
		return fmt.Errorf("noting watchman item %d delivery: %w", id, err)
	}
	return nil
}

// wmLineItems selects the done items whose answer or round line the
// answerer delivers: an answered ask, or a round Watchman sent or approved.
// Parked, handed, owner_first, merge and relevance items never match.
const wmLineItems = `state = 'done' AND outcome IN ('answered','approved','changes')
	AND kind NOT IN ('merge','relevance','drive') AND delivery IN ('','held')`

// NoteWatchmanHeldDelivery records the final outcome of a held answer line
// (askID) or round line (roundID) on the done items it belongs to. Only a
// delivery still ” or 'held' changes: an outcome already noted stays.
func (db *DB) NoteWatchmanHeldDelivery(askID, roundID int64, delivery string) error {
	if _, err := db.Exec(`UPDATE watchman_items SET delivery = ?1
		WHERE `+wmLineItems+` AND ((?2 != 0 AND ref_kind = 'ask' AND ref_id = ?2) OR (?3 != 0 AND round_id = ?3))`,
		delivery, askID, roundID); err != nil {
		return fmt.Errorf("noting the held delivery of ask %d / round %d: %w", askID, roundID, err)
	}
	return nil
}

// SettleWatchmanDeliveries runs once, before the twin's first pass: a held
// line that did not outlive the last daemon (a round line is never reloaded;
// an answer line whose record is gone) gets its outcome. 'submitted' when the
// agent read the ask or the round ('delivered'), else 'unknown'. The asks in
// pending still have a held line in this process and keep their value.
func (db *DB) SettleWatchmanDeliveries(pending []int64) error {
	b, err := json.Marshal(append([]int64{}, pending...))
	if err != nil {
		return fmt.Errorf("settling watchman deliveries: %w", err)
	}
	if _, err := db.Exec(`UPDATE watchman_items SET delivery = CASE
			WHEN ref_kind = 'ask' AND EXISTS (SELECT 1 FROM owner_asks a WHERE a.id = watchman_items.ref_id AND a.status = 'delivered') THEN 'submitted'
			WHEN round_id IS NOT NULL AND EXISTS (SELECT 1 FROM review_rounds r WHERE r.id = watchman_items.round_id AND r.status = 'delivered') THEN 'submitted'
			ELSE 'unknown' END
		WHERE `+wmLineItems+` AND (ref_kind = 'ask' OR round_id IS NOT NULL)
		AND NOT (ref_kind = 'ask' AND ref_id IN (SELECT value FROM json_each(?)))`, string(b)); err != nil {
		return fmt.Errorf("settling watchman deliveries: %w", err)
	}
	return nil
}

// AddWatchmanGap records a span the Mac slept through.
func (db *DB) AddWatchmanGap(start, end time.Time) error {
	if _, err := db.Exec(`INSERT INTO watchman_gaps (started_at, ended_at) VALUES (?, ?)`, wmTime(start), wmTime(end)); err != nil {
		return fmt.Errorf("adding watchman gap: %w", err)
	}
	return nil
}

// WatchmanExtraLimits lists the owner's added limits, oldest first.
func (db *DB) WatchmanExtraLimits() ([]WatchmanExtraLimit, error) {
	return db.WatchmanExtraLimitsContext(context.Background())
}

// WatchmanExtraLimitsContext is WatchmanExtraLimits under ctx.
func (db *DB) WatchmanExtraLimitsContext(ctx context.Context) ([]WatchmanExtraLimit, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, kind, pattern, COALESCE(added_via, '') FROM watchman_extra_limits ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("listing watchman extra limits: %w", err)
	}
	defer rows.Close()
	var out []WatchmanExtraLimit
	for rows.Next() {
		var l WatchmanExtraLimit
		if err := rows.Scan(&l.ID, &l.Kind, &l.Pattern, &l.AddedVia); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// AddWatchmanExtraLimit adds a limit the owner gave via (chat or cli); the
// same (kind, pattern) again returns its id with created false, and the first
// add's via is kept.
func (db *DB) AddWatchmanExtraLimit(kind, pattern, via string) (id int64, created bool, err error) {
	if via != "chat" && via != "cli" {
		return 0, false, fmt.Errorf("watchman extra limit added via %q, want chat or cli", via)
	}
	switch err := db.QueryRow(`INSERT INTO watchman_extra_limits (kind, pattern, created_at, added_via) VALUES (?, ?, ?, ?)
		ON CONFLICT(kind, pattern) DO NOTHING RETURNING id`, kind, pattern, wmTime(time.Now()), via).Scan(&id); {
	case err == nil:
		return id, true, nil
	case !errors.Is(err, sql.ErrNoRows):
		return 0, false, fmt.Errorf("adding watchman extra limit: %w", err)
	}
	if err := db.QueryRow(`SELECT id FROM watchman_extra_limits WHERE kind = ? AND pattern = ?`, kind, pattern).Scan(&id); err != nil {
		return 0, false, fmt.Errorf("reading watchman extra limit: %w", err)
	}
	return id, false, nil
}

// DeleteWatchmanExtraLimit removes one added limit; false when it was gone.
func (db *DB) DeleteWatchmanExtraLimit(id int64) (bool, error) {
	res, err := db.Exec(`DELETE FROM watchman_extra_limits WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("deleting watchman extra limit %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
