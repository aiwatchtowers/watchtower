package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The guard hook's stopped calls as watchman_items rows of kind guard
// (00259, spec 2026-12-25-watchman-fewer-handoffs "A review, step by step"):
// a check Watchman answers (queued, then answered allow or deny), a call sent
// back to rewrite (answered at once) and the owner's stop (parked, the only
// one that waits for him). An allow is a one-time pass for the identical call
// of the same session. The raw call is never stored: GuardCall.Key is its
// hash and GuardCall.Text and Question come redacted.

const (
	// GuardPassFor is how long a pass lasts from the answer, and how long a
	// refusal stands before the same call is checked again.
	GuardPassFor = 30 * time.Minute

	// GuardByWatchman and GuardByOwner are who gave a pass (pass_by).
	GuardByWatchman = "watchman"
	GuardByOwner    = "owner"

	guardAllow = "allow"
	guardDeny  = "deny"
	// GuardRewrite is the choice of a call that went back to the agent to be
	// rewritten, a stopped one or a permission prompt: Go's own answer.
	GuardRewrite = "rewrite"

	// GuardNotChecked is the reason of a refusal Watchman could not check,
	// GuardRefusedNoWhy of one he gave no reason for.
	GuardNotChecked   = "Watchman could not check this. Do it another way."
	GuardRefusedNoWhy = "Do it another way."
	// GuardOwnerRefused is the reason while the owner's own no stands.
	GuardOwnerRefused = "The owner did not allow it. Do it another way."

	// GuardOwnerUnread and GuardOwnerWriting are the error of a refusal of the
	// moment, of a check or a permission prompt: what the owner wrote in the
	// session could not be read, or he wrote more each time Watchman decided.
	// The same call is checked anew whenever it is run again.
	GuardOwnerUnread  = "could not read what the owner wrote in this session"
	GuardOwnerWriting = "the owner is writing in this session"

	guardChecksOpen    = 5
	guardChecksAnHour  = 30
	guardIsCheckClause = `kind = 'guard' AND outcome != 'parked' AND choice != '` + GuardRewrite + `'`
)

// watchmanSentBackSQL holds for a permission prompt Go sent back to the agent
// (alias-free columns): a command that was handled, as a guard item is, and
// no decision of the twin's. WatchmanTwinDecision.isSentBack is the same
// rule on the Mac and the phone.
const watchmanSentBackSQL = `(kind = 'permission' AND choice = '` + GuardRewrite + `')`

// WatchmanSentBack is watchmanSentBackSQL on one item.
func WatchmanSentBack(it WatchmanItem) bool {
	return it.Kind == "permission" && it.Choice == GuardRewrite
}

// WatchmanShownChoiceSQL is an item's choice as the goal chat, the timeline
// and the phone show it (alias-free columns): a guard item's, or a prompt's
// that was sent back (watchmanSentBackSQL), is the title of
// what became of the command ("" while open or parked), never a bare
// allow/deny. The Desktop's WatchmanItem.guardTitle has the same titles.
const WatchmanShownChoiceSQL = `CASE WHEN kind != 'guard' AND NOT ` + watchmanSentBackSQL + ` THEN choice
	WHEN outcome != 'answered' THEN ''
	WHEN choice = '` + guardAllow + `' THEN 'Command allowed once'
	WHEN choice = '` + GuardRewrite + `' THEN 'Command sent back to rewrite'
	WHEN error != '' THEN 'Command not checked'
	ELSE 'Command refused' END`

// ErrTooManyChecks is a session with 5 open checks, or 30 new ones in the
// last hour: nothing is queued.
var ErrTooManyChecks = errors.New("too many checks of commands are waiting")

// ErrOwnersPassWaits is a call the owner allowed since the hook looked for his
// pass: nothing is queued, the caller takes the pass.
var ErrOwnersPassWaits = errors.New("the owner's pass for the call waits")

// GuardCall is a call the guard hook stopped. Text and Question are redacted
// by the caller; Limit is the limit that stopped it.
type GuardCall struct {
	WorkbenchID, SessionID, TargetID   int64
	Key, Text, Branch, Question, Limit string
	// MergePR is the pull request of a merge Watchman checks by its state on
	// GitHub, with no model; nil for any other call.
	MergePR *GuardPR
	// PassKeys are the keys a pass of the owner's for the call may have, when Key
	// is none of them (a merge's check).
	PassKeys []string
}

// GuardPR is the pull request of a stopped merge (merge_pr). Moved: the head
// changed after the owner was asked.
type GuardPR struct {
	// Host is where Repo is, set only where gh might take another than
	// github.com (GH_HOST).
	Host   string     `json:"host,omitempty"`
	Repo   string     `json:"repo"`
	Number int        `json:"number"`
	Method string     `json:"method"`
	Title  string     `json:"title"`
	Head   string     `json:"head"`
	Moved  bool       `json:"moved"`
	ReadAt *time.Time `json:"read_at,omitempty"`
	Tries  int        `json:"tries"`
	Error  string     `json:"error"`
	// Base is the branch it merges into and Default the repository's default
	// branch, both as last read; BaseMoved and HeadMoved:
	// what Moved is about; they stay until the owner answers.
	// Branch is the branch that is merged, as read with them.
	Branch    string `json:"branch,omitempty"`
	Base      string `json:"base,omitempty"`
	Default   string `json:"default,omitempty"`
	BaseMoved bool   `json:"base_moved,omitempty"`
	HeadMoved bool   `json:"head_moved,omitempty"`
	// Folder is the workbench folder of Repo, 0 = not known. The item has it in
	// workbench_folder_id.
	Folder int64 `json:"-"`
}

// GuardState is what TakeGuardPass found for a call.
type GuardState struct {
	Passed  bool   // a pass was taken by this call
	Open    int64  // the item still being checked; 0 = none
	Refused string // the stored reason, when refused within GuardPassFor; "" = not refused
	// OwnerMerges: a merge's pass is there and was left unused, the merge is
	// the owner's now (TakeMergeGuardPass only).
	OwnerMerges bool
}

// TakeGuardPass takes one unused, still valid pass by gave (GuardByWatchman
// or GuardByOwner) for any of keys in sessionID; of two calls at once one
// wins. With none left it reports, for Watchman's only, the newest item of
// those keys: still being checked, or refused. An owner's stop is neither, so
// for GuardByOwner nothing but Passed is ever set. Finding no pass writes
// nothing and takes no write lock: the hook runs on every tool call.
func (db *DB) TakeGuardPass(sessionID int64, keys []string, by string, now time.Time) (GuardState, error) {
	return db.takeGuardPass(sessionID, keys, by, now, nil)
}

// TakeMergeGuardPass is TakeGuardPass for Watchman's pass of a merge into the
// default branch, by a session on targetID. The merge rule and the session's
// own right are read again in the transaction that takes the pass: a rule
// narrowed since the caller read it, or a session no longer handed over in its
// own right, wins, the pass stays unused and OwnerMerges is set. What cannot be
// read is an error, and the pass stays too.
func (db *DB) TakeMergeGuardPass(ctx context.Context, workbenchID, sessionID, targetID int64, key string, now time.Time) (GuardState, error) {
	return db.takeGuardPass(sessionID, []string{key}, GuardByWatchman, now, watchmanMergesOn(ctx, workbenchID, sessionID, targetID))
}

// watchmanMergesOn reports, in the transaction it is given, whether the
// session's merge into the default branch is Watchman's: the merge rule leaves
// it to him and the session is handed over in its own right. Through its parent
// a session gets no merge (WATCHMAN-04).
func watchmanMergesOn(ctx context.Context, workbenchID, sessionID, targetID int64) func(*sql.Tx) (bool, error) {
	return func(tx *sql.Tx) (bool, error) {
		if own, err := WatchmanItemArmedTx(tx, sessionID, 0); err != nil || !own {
			return false, err
		}
		rule, err := WatchmanMergeRuleOn(ctx, tx, workbenchID, sessionID, targetID)
		return err == nil && rule.Mode == "all", err
	}
}

// takeGuardPass is TakeGuardPass; allowed, when not nil, is asked in the
// transaction that takes a pass, and false leaves the pass (OwnerMerges).
func (db *DB) takeGuardPass(sessionID int64, keys []string, by string, now time.Time, allowed func(*sql.Tx) (bool, error)) (GuardState, error) {
	if sessionID == 0 {
		return GuardState{}, errors.New("a guard pass needs a session")
	}
	if by != GuardByWatchman && by != GuardByOwner {
		return GuardState{}, fmt.Errorf("unknown giver of a guard pass %q", by)
	}
	args := []any{sessionID}
	for _, k := range keys {
		if k != "" {
			args = append(args, k)
		}
	}
	if len(args) == 1 {
		return GuardState{}, nil
	}
	// The newest item is read before the pass: an answer that lands between
	// the two reads is then found as a pass, not missed by both.
	var state GuardState
	if by == GuardByWatchman {
		var err error
		if state, err = db.newestGuardState(args, now); err != nil {
			return GuardState{}, fmt.Errorf("reading the guard checks of session %d: %w", sessionID, err)
		}
	}
	pass := guardPassSQL(len(args) - 1)
	passArgs := append(args[:len(args):len(args)], by, wmTime(now))
	var id int64
	err := db.QueryRow(pass, passArgs...).Scan(&id)
	take := func(q interface {
		QueryRow(query string, args ...any) *sql.Row
	}) error {
		// The pass is chosen again inside the write: another call may have
		// taken the one just read.
		return q.QueryRow(`UPDATE watchman_items SET pass_used_at = ?, guard_text = ''
			WHERE id = (`+pass+`) AND pass_used_at IS NULL RETURNING id`, append([]any{wmTime(now)}, passArgs...)...).Scan(&id)
	}
	left := false
	switch {
	case err != nil:
	case allowed == nil:
		err = take(db)
	default:
		err = db.WithTx(func(tx *sql.Tx) error {
			ok, err := allowed(tx)
			if err != nil {
				return err
			}
			if !ok {
				left = true
				return nil
			}
			return take(tx)
		})
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return state, nil
	case err != nil:
		return GuardState{}, fmt.Errorf("taking a guard pass of session %d: %w", sessionID, err)
	}
	if left {
		return GuardState{OwnerMerges: true}, nil
	}
	return GuardState{Passed: true}, nil
}

// guardCallSQL is the WHERE clause of the guard items of a session's call
// with n keys: the session, then the keys.
func guardCallSQL(n int) string {
	return `session_id = ? AND guard_key IN (?` + strings.Repeat(`, ?`, n-1) + `) AND kind = 'guard'`
}

// guardNewestSQL reads the newest item of a call with n keys.
func guardNewestSQL(n int) string {
	return `SELECT id, state, outcome, choice, rationale, error, decided_at FROM watchman_items
		WHERE ` + guardCallSQL(n) + ` ORDER BY id DESC LIMIT 1`
}

// guardPassSQL picks the pass of a call with n keys that ends first; its
// giver and the time now follow the call's arguments.
func guardPassSQL(n int) string {
	return `SELECT id FROM watchman_items WHERE ` + guardCallSQL(n) + `
		AND pass_by = ? AND pass_used_at IS NULL AND pass_until > ? ORDER BY pass_until, id LIMIT 1`
}

// newestGuardState is the owner's own no within GuardPassFor, else the newest
// item of a call (args: the session, then
// the keys): open, or refused within GuardPassFor; the zero state for
// anything else, a refusal of the moment (GuardOwnerUnread) among them.
func (db *DB) newestGuardState(args []any, now time.Time) (GuardState, error) {
	no, err := db.ownerRefusedGuardCall(context.Background(), args)
	if err != nil {
		return GuardState{}, err
	}
	if no != nil && now.Before(no.Add(GuardPassFor)) {
		return GuardState{Refused: GuardOwnerRefused}, nil
	}
	var id int64
	var state, outcome, choice, reason, errText string
	var decided sql.NullString
	err = db.QueryRow(guardNewestSQL(len(args)-1), args...).Scan(&id, &state, &outcome, &choice, &reason, &errText, &decided)
	if errors.Is(err, sql.ErrNoRows) {
		return GuardState{}, nil
	}
	if err != nil {
		return GuardState{}, err
	}
	if state != "done" {
		return GuardState{Open: id}, nil
	}
	at, err := wmParseNullTime(decided)
	if err != nil {
		return GuardState{}, err
	}
	if outcome != "answered" || choice != guardDeny || errText == GuardOwnerUnread || errText == GuardOwnerWriting || at == nil || !now.Before(at.Add(GuardPassFor)) {
		return GuardState{}, nil
	}
	if errText != "" {
		reason = cmp.Or(reason, GuardNotChecked)
	}
	return GuardState{Refused: cmp.Or(reason, GuardRefusedNoWhy)}, nil
}

// OwnerRefusedGuardCall is when the owner said no to the call key of the
// session; nil when he did not, or allowed it since.
func (db *DB) OwnerRefusedGuardCall(ctx context.Context, sessionID int64, key string) (*time.Time, error) {
	no, err := db.ownerRefusedGuardCall(ctx, []any{sessionID, key})
	if err != nil {
		return nil, fmt.Errorf("reading the owner's answer to a call of session %d: %w", sessionID, err)
	}
	return no, nil
}

// ownerRefusedGuardCall is OwnerRefusedGuardCall for args: the session, then
// the call's keys.
func (db *DB) ownerRefusedGuardCall(ctx context.Context, args []any) (*time.Time, error) {
	var choice string
	var at sql.NullString
	err := db.QueryRowContext(ctx, `SELECT choice, owner_done_at FROM watchman_items WHERE `+guardCallSQL(len(args)-1)+`
		AND outcome = 'parked' AND owner_done_at IS NOT NULL AND (choice = '`+guardDeny+`' OR pass_by = '`+GuardByOwner+`')
		ORDER BY owner_done_at DESC, id DESC LIMIT 1`, args...).Scan(&choice, &at)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && choice != guardDeny) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return wmParseNullTime(at)
}

// QueueGuardCheck queues the call for Watchman. While the same call of the
// session is still being checked its item is returned, inserted false.
// ErrTooManyChecks past the session's limits, and ErrOwnersPassWaits while an
// unused pass of the owner's for the call is valid, with nothing stored: his yes
// is for one run, and a check could give another.
func (db *DB) QueueGuardCheck(c GuardCall, now time.Time) (id int64, inserted bool, err error) {
	if c.Key == "" {
		return 0, false, errors.New("queueing a guard check: the call has no key")
	}
	err = db.WithTx(func(tx *sql.Tx) error {
		var pass int64
		args := []any{c.SessionID, c.Key}
		for _, k := range c.PassKeys {
			args = append(args, k)
		}
		err := tx.QueryRow(guardPassSQL(1+len(c.PassKeys)), append(args, GuardByOwner, wmTime(now))...).Scan(&pass)
		if err == nil {
			return ErrOwnersPassWaits
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		err = tx.QueryRow(`SELECT id FROM watchman_items WHERE session_id = ? AND guard_key = ? AND kind = 'guard' AND state != 'done'`,
			c.SessionID, c.Key).Scan(&id)
		if err == nil || !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var open, recent int
		if err := tx.QueryRow(`SELECT COALESCE(SUM(state != 'done' AND merge_pr = ''), 0), COALESCE(SUM(created_at > ?), 0)
			FROM watchman_items WHERE session_id = ? AND `+guardIsCheckClause, wmTime(now.Add(-time.Hour)), c.SessionID).Scan(&open, &recent); err != nil {
			return err
		}
		// A merge waits as long as its CI, so it neither fills the places of
		// the other checks nor needs one: there is one check a pull request.
		if (c.MergePR == nil && open >= guardChecksOpen) || recent >= guardChecksAnHour {
			return ErrTooManyChecks
		}
		id, err = insertGuardItem(tx, WatchmanItem{State: "queued", GuardText: c.Text}.ofCall(c), now)
		inserted = err == nil
		return err
	})
	if err != nil {
		return 0, false, fmt.Errorf("queueing a guard check of session %d: %w", c.SessionID, err)
	}
	return id, inserted, nil
}

// CloseStaleGuardChecks closes superseded, and empties of its text, every open
// check whose session finished, is being deleted or is gone: nobody waits for
// the answer (daemon upkeep, every cycle). A live lease is left to its worker.
// A check of a living session stays, also of one taken back: it is answered
// when the session is handed over again (WATCHMAN-04).
func (db *DB) CloseStaleGuardChecks(now time.Time) (int64, error) {
	res, err := db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'superseded', error = '', guard_text = '', decided_at = ?1, lease_until = NULL
		WHERE kind = 'guard' AND (state = 'queued' OR (state = 'deciding' AND lease_until < ?1))
		  AND NOT `+watchmanSessionLiveSQL, wmTime(now))
	if err != nil {
		return 0, fmt.Errorf("closing guard checks of ended sessions: %w", err)
	}
	return res.RowsAffected()
}

// RecordGuardRewrite journals a call sent back to the agent to rewrite: done
// at once, without its text.
func (db *DB) RecordGuardRewrite(c GuardCall, now time.Time) error {
	if _, err := insertGuardItem(db, WatchmanItem{State: "done", Outcome: "answered", Choice: GuardRewrite}.ofCall(c), now); err != nil {
		return fmt.Errorf("journalling a guard rewrite of session %d: %w", c.SessionID, err)
	}
	return nil
}

// ParkWatchmanGuard journals one stop of the guard hook that is the owner's
// (kind guard) as a finished parked item, for Waiting for you on the night it
// happened (created_at = decided_at = at). Each denial is its own row.
// it.Question is the denial's line, it.ParkReason names the limit; GuardKey,
// GuardText (redacted; kept until a pass is used), GuardBranch, MergePR and
// PushRefs are stored as given.
func (db *DB) ParkWatchmanGuard(it WatchmanItem, at time.Time) error { return parkGuard(db, it, at) }

// ParkWatchmanGuardTx is ParkWatchmanGuard inside tx.
func (db *DB) ParkWatchmanGuardTx(tx *sql.Tx, it WatchmanItem, at time.Time) error {
	return parkGuard(tx, it, at)
}

func parkGuard(ex sqlExecer, it WatchmanItem, at time.Time) error {
	it.State, it.Outcome, it.Choice = "done", "parked", ""
	if _, err := insertGuardItem(ex, it, at); err != nil {
		return fmt.Errorf("journalling the watchman guard denial of session %d: %w", it.SessionID, err)
	}
	return nil
}

// ofCall is it with the call's ids, key, branch, question and limit.
func (it WatchmanItem) ofCall(c GuardCall) WatchmanItem {
	it.WorkbenchID, it.SessionID, it.TargetID = c.WorkbenchID, c.SessionID, c.TargetID
	it.GuardKey, it.GuardBranch, it.Question, it.ParkReason, it.MergePR = c.Key, c.Branch, c.Question, c.Limit, c.MergePR
	return it
}

// insertGuardItem inserts a guard item as it stands at at: ref_kind 'guard'
// with ref_id the next number after the guard items before it, taken in the
// same statement (00205). It always has a session: a NULL one would escape
// the unique index of open checks.
func insertGuardItem(ex interface {
	Exec(query string, args ...any) (sql.Result, error)
}, it WatchmanItem, at time.Time) (int64, error) {
	if it.SessionID == 0 {
		return 0, errors.New("a guard item needs a session")
	}
	mergePR := ""
	if it.MergePR != nil {
		raw, err := json.Marshal(it.MergePR)
		if err != nil {
			return 0, err
		}
		mergePR = string(raw)
	}
	q := []rune(it.Question)
	// An unsent first prompt stays whole: the owner copies it from here.
	if len(q) > watchmanQuestionMax && it.ParkReason != HeldPromptNotSent {
		q = q[:watchmanQuestionMax]
	}
	var decided any
	if it.State == "done" {
		decided = wmTime(at)
	}
	res, err := ex.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome,
			choice, question, park_reason, guard_key, guard_text, guard_branch, merge_pr, push_refs, created_at, decided_at)
		SELECT ?, ?, ?, 'guard', 'guard', COALESCE(MAX(ref_id), 0) + 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
		FROM watchman_items WHERE ref_kind = 'guard'`,
		it.WorkbenchID, it.SessionID, wmNullID(it.TargetID), it.State, it.Outcome, it.Choice, string(q), it.ParkReason,
		it.GuardKey, it.GuardText, it.GuardBranch, mergePR, it.PushRefs, wmTime(at), decided)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// AnswerGuardCheckTx stores Watchman's answer to check id inside tx, under
// the lease the caller holds (false: the lease is stale or the item is gone,
// nothing written): answered allow with a pass for GuardPassFor from now, or
// deny, with o.Error set when it could not be checked. o's Outcome, Choice
// and DecidedAt are the answer's; the limit stays in park_reason and the
// call's text is emptied.
func (db *DB) AnswerGuardCheckTx(tx *sql.Tx, id int64, lease time.Time, allow bool, o WatchmanOutcome, now time.Time) (bool, error) {
	if allow && o.Error != "" {
		return false, fmt.Errorf("answering guard check %d: a check that failed is never an allow: %s", id, o.Error)
	}
	var kind, limit string
	switch err := tx.QueryRow(`SELECT kind, park_reason FROM watchman_items WHERE id = ?`, id).Scan(&kind, &limit); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("reading guard check %d: %w", id, err)
	case kind != "guard":
		return false, fmt.Errorf("answering guard check %d: the item is of kind %s", id, kind)
	}
	o.Outcome, o.Choice, o.ParkReason, o.DecidedAt = "answered", guardDeny, limit, now
	var until any
	by := ""
	if allow {
		o.Choice, by, until = guardAllow, GuardByWatchman, wmTime(now.Add(GuardPassFor))
	}
	ok, err := db.FinishWatchmanItemTx(tx, id, lease, o)
	if err != nil || !ok {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE watchman_items SET guard_text = '', pass_by = ?, pass_until = ? WHERE id = ?`, by, until, id); err != nil {
		return false, fmt.Errorf("storing the answer of guard check %d: %w", id, err)
	}
	return true, nil
}

// AllowGuardMergeTx is AnswerGuardCheckTx's allow for the check of a merge:
// the pass is for the command named key, the merge pinned to the head of pr,
// and never for the call the agent made. folderID is the workbench folder of
// the pull request's repository (WatchmanMergedPRNumbers).
func (db *DB) AllowGuardMergeTx(tx *sql.Tx, id int64, lease time.Time, key string, pr GuardPR, folderID int64, o WatchmanOutcome, now time.Time) (bool, error) {
	if key == "" || pr.Head == "" || folderID == 0 {
		return false, fmt.Errorf("allowing the merge of check %d: its command, head or folder is not known", id)
	}
	raw, err := json.Marshal(pr)
	if err != nil {
		return false, err
	}
	ok, err := db.AnswerGuardCheckTx(tx, id, lease, true, o, now)
	if err != nil || !ok {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE watchman_items SET guard_key = ?, merge_pr = ?, workbench_folder_id = ? WHERE id = ?`, key, string(raw), folderID, id); err != nil {
		return false, fmt.Errorf("storing the pull request of guard check %d: %w", id, err)
	}
	// The owner is not asked any more about a merge Watchman allowed.
	if err := settleGuardStops(tx, now, false, `id != ?2 AND session_id = (SELECT session_id FROM watchman_items WHERE id = ?2)
		AND CASE WHEN json_valid(merge_pr) THEN json_extract(merge_pr, '$.repo') = ?3 COLLATE NOCASE AND json_extract(merge_pr, '$.number') = ?4
			AND COALESCE(json_extract(merge_pr, '$.host'), '') IN ('', 'github.com') END
		AND `+GuardStopOpenSQL("?5"), id, pr.Repo, pr.Number, wmTime(now)); err != nil {
		return false, fmt.Errorf("settling the owner's stops of the merge of check %d: %w", id, err)
	}
	return true, endGuardMergePasses(tx, id)
}

// RefuseGuardMergeTx is AnswerGuardCheckTx's deny for the check of a merge
// whose pull request was read: a pass an earlier check gave for it ends too.
func (db *DB) RefuseGuardMergeTx(tx *sql.Tx, id int64, lease time.Time, o WatchmanOutcome, now time.Time) (bool, error) {
	ok, err := db.AnswerGuardCheckTx(tx, id, lease, false, o, now)
	if err != nil || !ok {
		return false, err
	}
	return true, endGuardMergePasses(tx, id)
}

// sameGuardMergeSQL picks the guard items, but item ?1 itself, about its
// session's merge of the same pull request.
const sameGuardMergeSQL = `id != ?1 AND kind = 'guard' AND EXISTS (SELECT 1 FROM watchman_items o
	WHERE o.id = ?1 AND o.session_id = watchman_items.session_id
	  AND CASE WHEN json_valid(o.merge_pr) AND json_valid(watchman_items.merge_pr)
		THEN json_extract(o.merge_pr, '$.number') > 0 AND json_extract(o.merge_pr, '$.number') = json_extract(watchman_items.merge_pr, '$.number')
			AND json_extract(o.merge_pr, '$.repo') = json_extract(watchman_items.merge_pr, '$.repo') COLLATE NOCASE END)`

// endGuardMergePasses withdraws Watchman's unused passes for the pull request
// of item id. With no end left they are not announced any more either.
func endGuardMergePasses(tx *sql.Tx, id int64) error {
	if _, err := tx.Exec(`UPDATE watchman_items SET pass_until = NULL
		WHERE pass_by = '`+GuardByWatchman+`' AND pass_used_at IS NULL AND `+sameGuardMergeSQL, id); err != nil {
		return fmt.Errorf("ending the earlier passes of the merge of item %d: %w", id, err)
	}
	return nil
}

// dropGuardMergeChecks is the owner's no to the merge of stop id: Watchman's
// open checks of the same pull request are closed, also one being decided
// (its lease no longer holds), and his unused passes end.
func dropGuardMergeChecks(tx *sql.Tx, id int64, now time.Time) error {
	if _, err := tx.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'superseded', error = '', guard_text = '', decided_at = ?2, lease_until = NULL
		WHERE state IN ('queued', 'deciding') AND `+sameGuardMergeSQL, id, wmTime(now)); err != nil {
		return fmt.Errorf("closing the checks of the merge of stop %d: %w", id, err)
	}
	return endGuardMergePasses(tx, id)
}

// ParkGuardCheckTx makes check id the owner's stop, as the hook would have
// parked it now: its limit, text and pull request stay, and it is as old as
// the stop, not as the check (watchmanblock leaves out old stops). false as
// in AnswerGuardCheckTx.
func (db *DB) ParkGuardCheckTx(tx *sql.Tx, id int64, lease time.Time, o WatchmanOutcome, now time.Time) (bool, error) {
	var limit string
	switch err := tx.QueryRow(`SELECT park_reason FROM watchman_items WHERE id = ? AND kind = 'guard'`, id).Scan(&limit); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("reading guard check %d: %w", id, err)
	}
	o.Outcome, o.Choice, o.ParkReason, o.Error, o.DecidedAt = "parked", "", limit, "", now
	ok, err := db.FinishWatchmanItemTx(tx, id, lease, o)
	if err != nil || !ok {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE watchman_items SET created_at = ? WHERE id = ?`, wmTime(now), id); err != nil {
		return false, fmt.Errorf("dating the stop of guard check %d: %w", id, err)
	}
	return true, endGuardMergePasses(tx, id)
}

// LeaveGuardCheckTx is ParkGuardCheckTx for a check that is the owner's for
// another reason than its limit: o.ParkReason is that reason in words, o.Error
// its kind, and text the call as the hook stores an owner's stop.
func (db *DB) LeaveGuardCheckTx(tx *sql.Tx, id int64, lease time.Time, text string, o WatchmanOutcome, now time.Time) (bool, error) {
	ok, err := db.ParkGuardCheckTx(tx, id, lease, o, now)
	if err != nil || !ok {
		return false, err
	}
	// The question opens with the limit, which is not why he is asked.
	if _, err := tx.Exec(`UPDATE watchman_items SET question = CASE WHEN instr(question, park_reason || ' — ') = 1
			THEN substr(question, length(park_reason || ' — ') + 1) ELSE question END,
		park_reason = ?, error = ?, guard_text = ? WHERE id = ?`, o.ParkReason, o.Error, text, id); err != nil {
		return false, fmt.Errorf("leaving guard check %d to the owner: %w", id, err)
	}
	return true, nil
}

// GuardChecksFailedTx counts sessionID's checks in a row, up to the newest
// answer, that could not be made: refused with an error, since the last check
// that worked. Those whose error is except, and those the owner's typing ended
// (GuardOwnerWriting), are left out.
func (db *DB) GuardChecksFailedTx(tx *sql.Tx, sessionID int64, except string) (int, error) {
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM watchman_items f
		WHERE f.session_id = ?1 AND f.kind = 'guard' AND f.outcome = 'answered' AND f.choice = '`+guardDeny+`' AND f.error NOT IN ('', ?2, '`+GuardOwnerWriting+`')
		  AND NOT EXISTS (SELECT 1 FROM watchman_items w WHERE w.session_id = ?1 AND w.kind = 'guard' AND w.outcome = 'answered'
			AND w.choice IN ('`+guardAllow+`', '`+guardDeny+`') AND w.error = '' AND (w.decided_at, w.id) > (f.decided_at, f.id))`,
		sessionID, except).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting the failed guard checks of session %d: %w", sessionID, err)
	}
	return n, nil
}

// GuardAnswer is Watchman's answer to a check whose line did not reach the
// agent for sure. Question is the item's, "<limit> — <tool>: <call>": the
// call's text went with the answer. PassUntil is zero for a refusal.
type GuardAnswer struct {
	ID               int64
	Allow            bool
	Question, Reason string
	PassUntil        time.Time
	MergePR          *GuardPR // the merge the pass is for; nil for any other call
}

// UntoldGuardAnswers lists, oldest first, sessionID's answers to checks with
// no line known to be typed (NoteWatchmanItemDelivery) that the agent may
// still wait for: not one with a newer item of the same call or the same pull request, a used pass,
// or a pass that ran out after it was given again (MoveGuardPass).
func (db *DB) UntoldGuardAnswers(sessionID int64, now time.Time) ([]GuardAnswer, error) {
	rows, err := db.Query(`SELECT id, choice, question, rationale, pass_until, decided_at, merge_pr FROM watchman_items i
		WHERE session_id = ? AND state = 'done' AND kind = 'guard' AND outcome = 'answered' AND choice IN ('`+guardAllow+`', '`+guardDeny+`')
		  AND delivery NOT IN ('submitted', 'typed') AND pass_used_at IS NULL
		  AND NOT EXISTS (SELECT 1 FROM watchman_items n WHERE n.session_id = i.session_id AND n.kind = 'guard' AND n.id > i.id
			AND (n.guard_key = i.guard_key OR CASE WHEN json_valid(i.merge_pr) AND json_valid(n.merge_pr)
				THEN json_extract(n.merge_pr, '$.repo') = json_extract(i.merge_pr, '$.repo') COLLATE NOCASE
					AND json_extract(n.merge_pr, '$.number') = json_extract(i.merge_pr, '$.number') END))
		ORDER BY id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("reading the untold guard answers of session %d: %w", sessionID, err)
	}
	defer rows.Close()
	var out []GuardAnswer
	for rows.Next() {
		var a GuardAnswer
		var choice, mergePR string
		var until, decided sql.NullString
		if err := rows.Scan(&a.ID, &choice, &a.Question, &a.Reason, &until, &decided, &mergePR); err != nil {
			return nil, fmt.Errorf("reading an untold guard answer of session %d: %w", sessionID, err)
		}
		if mergePR != "" {
			if err := json.Unmarshal([]byte(mergePR), &a.MergePR); err != nil {
				return nil, fmt.Errorf("reading the pull request of guard answer %d: %w", a.ID, err)
			}
		}
		if a.Allow = choice == guardAllow; a.Allow {
			end, err := wmParseNullTime(until)
			if err != nil {
				return nil, err
			}
			at, err := wmParseNullTime(decided)
			if err != nil {
				return nil, err
			}
			if end == nil || at == nil {
				continue // no pass: nothing to announce
			}
			if !end.After(now) && end.After(at.Add(GuardPassFor)) {
				continue // given again once, and ran out again
			}
			a.PassUntil = *end
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// MoveGuardPass changes the end of Watchman's pass on item id to the time to,
// while it is still from; false when it was used or moved meanwhile.
func (db *DB) MoveGuardPass(id int64, from, to time.Time) (bool, error) {
	res, err := db.Exec(`UPDATE watchman_items SET pass_until = ? WHERE id = ? AND kind = 'guard' AND pass_by = '`+GuardByWatchman+`'
		AND pass_used_at IS NULL AND pass_until = ?`, wmTime(to), id, wmTime(from))
	if err != nil {
		return false, fmt.Errorf("moving the end of guard pass %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
