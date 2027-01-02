package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The owner's own answer to a stop of the guard hook (spec
// 2026-12-25-watchman-fewer-handoffs part 3): his one-time pass for the
// stopped command, the one push it lets through the pre-push hook, and the
// pull request of a stopped merge. Only `watchman guard allow` calls
// AllowGuardStopTx, and it refuses under an agent (WATCHMAN-01).

// GuardPush is what a stopped push would do (push_refs): the worktree by its
// git dir, the remote by its name and URL, and what each ref would get. URLs
// are the remote's push addresses, sorted, each as a hash: an address can hold a
// password. git sends the push to each of them and asks its hook each time: Sent
// are the ones that had their turn, FirstAt is when the first one had it.
type GuardPush struct {
	Remote string     `json:"remote"`
	URLs   []string   `json:"urls"`
	GitDir string     `json:"git_dir"`
	Refs   []GuardRef `json:"refs"`

	Sent    []string   `json:"sent,omitempty"`
	FirstAt *time.Time `json:"first_at,omitempty"`
}

// GuardRef is one ref of a push and the object it gets; an all-zero commit
// deletes it. Forced: the push may replace what the ref has on the server.
type GuardRef struct {
	Ref    string `json:"ref"`
	Commit string `json:"commit"`
	Forced bool   `json:"forced,omitempty"`
}

// Encode is p as push_refs holds it.
func (p GuardPush) Encode() (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("storing a stopped push: %w", err)
	}
	return string(raw), nil
}

// left is how often the push may still go to url: git sends it once for each
// time the remote lists it.
func (p GuardPush) left(url string) (n int) {
	for _, u := range p.URLs {
		if u == url {
			n++
		}
	}
	for _, u := range p.Sent {
		if u == url {
			n--
		}
	}
	return n
}

// covers reports that push, to one address, does nothing p does not: the same
// worktree and remote, an address of p, and only refs of p with their commits, replacing nothing on the
// server unless p says so. Fewer refs are the same push: git names to its hook
// only those the remote does not have yet.
func (p GuardPush) covers(push GuardPush) bool {
	return p.GitDir != "" && p.Remote != "" && len(push.URLs) == 1 && len(push.Refs) > 0 &&
		p.GitDir == push.GitDir && p.Remote == push.Remote && p.left(push.URLs[0]) > 0 &&
		!slices.ContainsFunc(push.Refs, func(r GuardRef) bool {
			return !slices.ContainsFunc(p.Refs, func(a GuardRef) bool { return a.Ref == r.Ref && a.Commit == r.Commit && (a.Forced || !r.Forced) })
		})
}

// PushAddressesFor is how long after a push to its first address the owner's
// pass still covers the others of the same push.
const PushAddressesFor = 5 * time.Minute

// TakePushPass takes the owner's pass that covers push, a push to one address,
// inside its time; of two at once one wins. A remote's other addresses have
// their turn after it, each once and within PushAddressesFor; the pass is used
// up with the last. The owner's yes to the command itself is used with the
// first: the push he allowed ran, however many of the addresses it reached. A
// pass of Watchman never counts.
func (db *DB) TakePushPass(push GuardPush, now time.Time) (bool, error) {
	passes, err := db.pushPasses(push, now)
	if err != nil {
		return false, err
	}
	for _, p := range passes {
		res, err := db.Exec(`UPDATE watchman_items SET push_refs = ?, push_used_at = ?, pass_used_at = COALESCE(pass_used_at, ?),
			prompt_used_at = COALESCE(prompt_used_at, ?), guard_text = ''
			WHERE id = ? AND push_refs = ? AND `+usablePushSQL, p.left, p.used, wmTime(now), wmTime(now), p.id, p.was, wmTime(now))
		if err != nil {
			return false, fmt.Errorf("taking the allowed push %d: %w", p.id, err)
		}
		if n, err := res.RowsAffected(); err != nil || n > 0 {
			return err == nil, err
		}
	}
	return false, nil
}

// HasPushPass reports whether TakePushPass would take a pass for push now.
func (db *DB) HasPushPass(push GuardPush, now time.Time) (bool, error) {
	passes, err := db.pushPasses(push, now)
	return len(passes) > 0, err
}

// RetakePushPass lets the call named by keys run again on the owner's pass it
// took before, when its push, the encoded one he allowed, reached no address
// yet: it ended before git sent anything. Only for a push that adds to what the
// server has, so a repeat of one that did go out past the pre-push hook changes
// nothing. The time of the pass stays. The caller asks only for a call that does
// nothing else worth a word to the owner: the rest of it runs again too.
func (db *DB) RetakePushPass(sessionID int64, keys []string, push string, now time.Time) (bool, error) {
	var p GuardPush
	if err := json.Unmarshal([]byte(push), &p); err != nil {
		return false, fmt.Errorf("reading the push of session %d: %w", sessionID, err)
	}
	if len(keys) == 0 || len(p.Refs) == 0 ||
		slices.ContainsFunc(p.Refs, func(r GuardRef) bool { return r.Forced || r.Commit == NoCommit }) {
		return false, nil
	}
	args := []any{sessionID}
	for _, k := range keys {
		args = append(args, k)
	}
	args = append(args, push, wmTime(now))
	where := guardCallSQL(len(keys)) + ` AND pass_used_at IS NOT NULL AND push_refs = ? AND ` + usablePushSQL
	var id int64
	switch err := db.QueryRow(`SELECT id FROM watchman_items WHERE `+where+` ORDER BY pass_until, id LIMIT 1`, args...).Scan(&id); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("reading the allowed push of session %d: %w", sessionID, err)
	}
	res, err := db.Exec(`UPDATE watchman_items SET pass_used_at = ?, prompt_used_at = NULL WHERE id = ? AND `+where, append([]any{wmTime(now), id}, args...)...)
	if err != nil {
		return false, fmt.Errorf("taking the allowed push %d again: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// usablePushSQL is an owner's pass for a push that has addresses left at the
// time bound last.
const usablePushSQL = `kind = 'guard' AND pass_by = '` + GuardByOwner + `' AND push_refs != '' AND push_used_at IS NULL AND pass_until > ?`

// pushPass is a pass that covers a push: push_refs as it was and as it is once
// the push took it.
type pushPass struct {
	id        int64
	was, left string
	used      any // push_used_at
}

func (db *DB) pushPasses(push GuardPush, now time.Time) (passes []pushPass, err error) {
	rows, err := db.Query(`SELECT id, push_refs FROM watchman_items WHERE `+usablePushSQL+` ORDER BY pass_until, id`, wmTime(now))
	if err != nil {
		return nil, fmt.Errorf("reading the allowed pushes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var p pushPass
		if err := rows.Scan(&p.id, &p.was); err != nil {
			return nil, fmt.Errorf("reading an allowed push: %w", err)
		}
		var allowed GuardPush
		if json.Unmarshal([]byte(p.was), &allowed) != nil || !allowed.covers(push) || // an unreadable one allows nothing
			allowed.FirstAt != nil && now.After(allowed.FirstAt.Add(PushAddressesFor)) {
			continue
		}
		allowed.Sent = append(allowed.Sent, push.URLs[0])
		if allowed.FirstAt == nil {
			first := now.UTC()
			allowed.FirstAt = &first
		}
		if len(allowed.Sent) >= len(allowed.URLs) {
			p.used = wmTime(now)
		}
		if p.left, err = allowed.Encode(); err != nil {
			return nil, err
		}
		passes = append(passes, p)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("reading the allowed pushes: %w", err)
	}
	return passes, nil
}

// PromptPassFor is how long after the guard hook let the owner's call run his
// yes still answers the agent's own permission prompt for it.
const PromptPassFor = 2 * time.Minute

// GuardPassJustUsed reports that the guard hook let a call of the session run
// by a yes, the owner's or Watchman's, no longer than PromptPassFor before now.
func (db *DB) GuardPassJustUsed(sessionID int64, now time.Time) (bool, error) {
	var used bool
	err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM watchman_items WHERE session_id = ? AND kind = 'guard'
		AND pass_used_at IS NOT NULL AND datetime(pass_used_at) >= datetime(?))`, sessionID, wmTime(now.Add(-PromptPassFor))).Scan(&used)
	if err != nil {
		return false, fmt.Errorf("reading the passes used by session %d: %w", sessionID, err)
	}
	return used, nil
}

// AnswerPromptByOwnersPass answers the permission prompt req of a session with
// the owner's pass for one of keys, the full call's (answerPromptByPass). A pass
// of Watchman never counts.
func (db *DB) AnswerPromptByOwnersPass(req PermissionRequest, keys []string, now time.Time) (bool, error) {
	return db.answerPromptByPass(req, keys, GuardByOwner, PermissionByOwnersPass, nil, nil, now)
}

// AnswerPromptByWatchmansPass is AnswerPromptByOwnersPass for the pass of
// Watchman's own yes to the call named key; the prompt is decided by Watchman.
// still is asked once such a pass is found: false leaves it, for a call that is
// not Watchman's to judge any more.
func (db *DB) AnswerPromptByWatchmansPass(req PermissionRequest, key string, still func() (bool, error), now time.Time) (bool, error) {
	return db.answerPromptByPass(req, []string{key}, GuardByWatchman, "watchman", still, nil, now)
}

// AnswerPromptByWatchmansMergePass is AnswerPromptByWatchmansPass for a merge
// into the default branch. The merge rule and the session's own right are read
// again in the transaction that uses the pass, after still: a rule narrowed
// since, a right that is gone, or one that cannot be read, leaves the pass and
// the prompt to the owner.
func (db *DB) AnswerPromptByWatchmansMergePass(ctx context.Context, req PermissionRequest, key string, still func() (bool, error), now time.Time) (bool, error) {
	return db.answerPromptByPass(req, []string{key}, GuardByWatchman, "watchman", still,
		watchmanMergesOn(ctx, req.WorkbenchID, req.TerminalSessionID, 0), now)
}

// answerPromptByPass answers req with a pass by gave that the guard hook took
// no longer than PromptPassFor before now and that answered no prompt yet,
// while the session is handed to Watchman: after a take-back its prompts are
// the owner's own. Of two prompts at once one wins. The prompt is stored as allowed, decided by
// decidedBy. still is asked before the write, allowed (nil = always) in its
// transaction. Without such a pass nothing is written and no write lock taken.
func (db *DB) answerPromptByPass(req PermissionRequest, keys []string, gave, decidedBy string, still func() (bool, error),
	allowed func(*sql.Tx) (bool, error), now time.Time) (bool, error) {
	args := []any{req.TerminalSessionID}
	for _, k := range keys {
		if k != "" {
			args = append(args, k)
		}
	}
	if req.TerminalSessionID == 0 || len(args) == 1 {
		return false, nil
	}
	pass := `SELECT id FROM watchman_items WHERE ` + guardCallSQL(len(args)-1) + ` AND pass_by = ?
		AND pass_used_at IS NOT NULL AND datetime(pass_used_at) >= datetime(?) AND prompt_used_at IS NULL
		AND EXISTS (SELECT 1 FROM (` + armedSessionsFrom() + ` AND ts.id = ?)) ORDER BY pass_used_at, id LIMIT 1`
	args = append(args, gave, wmTime(now.Add(-PromptPassFor)), req.TerminalSessionID)
	var id int64
	switch err := db.QueryRow(pass, args...).Scan(&id); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("reading a pass for the prompt of session %d: %w", req.TerminalSessionID, err)
	}
	if still != nil {
		if ok, err := still(); err != nil || !ok {
			return false, err
		}
	}
	taken := false
	err := db.WithTx(func(tx *sql.Tx) error {
		if allowed != nil {
			if ok, err := allowed(tx); err != nil || !ok {
				return err
			}
		}
		// Chosen again inside the write: another prompt may have taken it.
		switch err := tx.QueryRow(`UPDATE watchman_items SET prompt_used_at = ? WHERE id = (`+pass+`) RETURNING id`,
			append([]any{wmTime(now)}, args...)...).Scan(&id); {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil:
			return err
		}
		stamp := AgentStateStamp(now)
		if err := closeOlderPrompts(tx, req.TerminalSessionID, stamp); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO permission_requests
			(terminal_session_id, workbench_id, tool_name, summary, summary_clipped, status, created_at, decided_at, decided_by)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, req.TerminalSessionID, req.WorkbenchID, req.ToolName, req.Summary, req.SummaryClipped,
			PermissionAllowed, stamp, stamp, decidedBy); err != nil {
			return err
		}
		taken = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("answering a prompt of session %d with a pass: %w", req.TerminalSessionID, err)
	}
	return taken, nil
}

// GuardStopOpenSQL is the WHERE clause (alias-free columns) of an owner's stop
// he has still to answer at the time the SQL expression at gives: never
// allowed, or allowed by a pass that ran out unused and not settled since. One
// without its key or its text cannot be allowed; the journal keeps it.
func GuardStopOpenSQL(at string) string {
	return `kind = 'guard' AND guard_key != '' AND guard_text != '' AND pass_used_at IS NULL AND (
	(` + WatchmanWaitingClause + ` AND (pass_until IS NULL OR datetime(pass_until) <= datetime(` + at + `)))
	OR (pass_by = '` + GuardByOwner + `' AND datetime(pass_until) <= datetime(` + at + `) AND (owner_done_at IS NULL OR datetime(owner_done_at) < datetime(pass_until))))`
}

// AllowGuardStopTx gives the owner's pass for the call named key, for
// GuardPassFor from now, on his stop itemID. key is the stop's own guard_key,
// or for a merge the key of the pinned command, which then takes the stop's
// place: the stopped merge never passes as it stood. The session's other open
// stops of the same call, or of the same pull request, are settled with it, and
// Watchman's open checks and unused passes of the call are closed: a yes is for
// one run.
// settled: somebody answered the stop before, and nothing is written.
func (db *DB) AllowGuardStopTx(tx *sql.Tx, itemID int64, key string, now time.Time) (settled bool, err error) {
	if key == "" {
		return false, errors.New("the owner's pass needs a key")
	}
	return answerGuardStop(tx, itemID, now, true, func(it *WatchmanItem) error {
		if it.MergePR != nil && it.MergePR.Head == "" {
			return fmt.Errorf("the pull request of stop %d was not read", itemID)
		}
		push := it.PushRefs
		if push != "" { // a yes is for the whole push, whatever an earlier one let through
			var p GuardPush
			if err := json.Unmarshal([]byte(push), &p); err != nil || len(p.URLs) == 0 {
				return fmt.Errorf("the push of stop %d was not read", itemID)
			}
			p.Sent, p.FirstAt = nil, nil
			var err error
			if push, err = p.Encode(); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`UPDATE watchman_items SET guard_key = ?, push_refs = ?, pass_by = '`+GuardByOwner+`', pass_until = ?, pass_used_at = NULL,
			push_used_at = NULL, prompt_used_at = NULL, delivery = '', owner_done_at = ? WHERE id = ?`, key, push, wmTime(now.Add(GuardPassFor)), wmTime(now), itemID)
		return err
	})
}

// DenyGuardStopTx settles the owner's stop itemID and the session's same ones
// with no pass, and drops their text. Watchman's checks and unused passes of
// the same call or pull request end with it, and the no stands for the call
// (OwnerRefusedGuardCall), kept as the stop's choice. settled as in AllowGuardStopTx; a stop
// whose pass is running is settled too.
func (db *DB) DenyGuardStopTx(tx *sql.Tx, itemID int64, now time.Time) (settled bool, err error) {
	return answerGuardStop(tx, itemID, now, true, func(*WatchmanItem) error {
		if _, err := tx.Exec(`UPDATE watchman_items SET choice = '`+guardDeny+`' WHERE id = ?`, itemID); err != nil {
			return err
		}
		if err := dropGuardMergeChecks(tx, itemID, now); err != nil {
			return err
		}
		return settleGuardStops(tx, now, true, `id = ?`, itemID)
	})
}

// SettleGuardStopTx settles a stop the agent went on without, and the
// session's same ones: nobody said no, so Watchman's own check or pass of the
// pull request stays. settled as in AllowGuardStopTx.
func (db *DB) SettleGuardStopTx(tx *sql.Tx, itemID int64, now time.Time) (settled bool, err error) {
	return answerGuardStop(tx, itemID, now, false, func(*WatchmanItem) error { return settleGuardStops(tx, now, false, `id = ?`, itemID) })
}

// answerGuardStop runs answer on the open stop itemID and settles the same
// ones of its session. byOwner as in settleGuardStops; the owner's answer also
// ends Watchman's checks and unused passes of the call as it was stopped.
func answerGuardStop(tx *sql.Tx, itemID int64, now time.Time, byOwner bool, answer func(*WatchmanItem) error) (settled bool, err error) {
	it, err := scanWatchmanItem(tx.QueryRow(`SELECT `+watchmanItemCols+` FROM watchman_items WHERE id = ?`, itemID))
	if err != nil {
		return false, fmt.Errorf("reading the stop %d: %w", itemID, err)
	}
	if it.Kind != "guard" || it.Outcome != "parked" || it.GuardKey == "" {
		return false, fmt.Errorf("item %d is no stopped command the owner can answer", itemID)
	}
	var open bool
	if err := tx.QueryRow(`SELECT `+GuardStopOpenSQL("?1")+` FROM watchman_items WHERE id = ?2`, wmTime(now), itemID).Scan(&open); err != nil {
		return false, fmt.Errorf("reading the stop %d: %w", itemID, err)
	}
	if !open {
		return true, nil
	}
	if err := answer(it); err != nil {
		return false, fmt.Errorf("answering the stop %d: %w", itemID, err)
	}
	if byOwner { // also one being decided: its lease no longer holds
		if _, err := tx.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'superseded', error = '', guard_text = '', decided_at = ?, lease_until = NULL
			WHERE session_id = ? AND guard_key = ? AND kind = 'guard' AND state IN ('queued', 'deciding')`, wmTime(now), it.SessionID, it.GuardKey); err != nil {
			return false, fmt.Errorf("closing the checks of the call of stop %d: %w", itemID, err)
		}
		if _, err := tx.Exec(`UPDATE watchman_items SET pass_until = NULL WHERE session_id = ? AND guard_key = ? AND kind = 'guard'
			AND pass_by = '`+GuardByWatchman+`' AND pass_used_at IS NULL`, it.SessionID, it.GuardKey); err != nil {
			return false, fmt.Errorf("ending Watchman's passes of the call of stop %d: %w", itemID, err)
		}
	}
	same, args := `guard_key = ?`, []any{it.GuardKey}
	if it.MergePR != nil && it.MergePR.Number > 0 {
		same = `(guard_key = ? OR CASE WHEN json_valid(merge_pr) THEN json_extract(merge_pr, '$.repo') = ? AND json_extract(merge_pr, '$.number') = ? END)`
		args = append(args, it.MergePR.Repo, it.MergePR.Number)
	}
	args = append(args, it.SessionID, itemID, wmTime(now))
	if err := settleGuardStops(tx, now, byOwner, same+` AND session_id = ? AND id != ? AND `+GuardStopOpenSQL("?"+fmt.Sprint(len(args)+1)), args...); err != nil {
		return false, fmt.Errorf("settling the stops like %d: %w", itemID, err)
	}
	return false, nil
}

// settleGuardStops ends the stops of where. Without an act of the owner
// (byOwner) one that was left to him for a lost conversation, and that he never
// allowed, is no such stop any more: the loss stays open (OwnerLinesGoneSettled).
func settleGuardStops(tx *sql.Tx, now time.Time, byOwner bool, where string, args ...any) error {
	set := `owner_done_at = ?, guard_text = ''`
	if !byOwner {
		set += `, error = CASE WHEN error = '` + OwnerLinesGone + `' AND pass_by != '` + GuardByOwner + `' THEN '' ELSE error END`
	}
	// #nosec G202 -- where is a constant of this file
	_, err := tx.Exec(`UPDATE watchman_items SET `+set+` WHERE `+where, append([]any{wmTime(now)}, args...)...)
	return err
}

// GuardStopOpen reports whether the owner has still to answer the stop.
func (db *DB) GuardStopOpen(ctx context.Context, itemID int64, now time.Time) (open bool, err error) {
	err = db.QueryRowContext(ctx, `SELECT `+GuardStopOpenSQL("?1")+` FROM watchman_items WHERE id = ?2`, wmTime(now), itemID).Scan(&open)
	if err != nil {
		return false, fmt.Errorf("reading the stop %d: %w", itemID, err)
	}
	return open, nil
}

// StoreGuardPR replaces what is known about the pull request of stop itemID,
// while it is still from.
func (db *DB) StoreGuardPR(itemID int64, from, to GuardPR) (bool, error) {
	return storeGuardPR(db, itemID, from, to)
}

// StoreGuardPRTx is StoreGuardPR inside tx.
func (db *DB) StoreGuardPRTx(tx *sql.Tx, itemID int64, from, to GuardPR) (bool, error) {
	return storeGuardPR(tx, itemID, from, to)
}

func storeGuardPR(ex interface {
	Exec(query string, args ...any) (sql.Result, error)
}, itemID int64, from, to GuardPR) (bool, error) {
	was, err := json.Marshal(from)
	if err != nil {
		return false, err
	}
	is, err := json.Marshal(to)
	if err != nil {
		return false, err
	}
	res, err := ex.Exec(`UPDATE watchman_items SET merge_pr = ? WHERE id = ? AND kind = 'guard' AND merge_pr = ?`, string(is), itemID, string(was))
	if err != nil {
		return false, fmt.Errorf("storing the pull request of stop %d: %w", itemID, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// GuardPRsToRead lists the owner's unanswered stops of a merge whose pull
// request has no head yet, oldest first.
func (db *DB) GuardPRsToRead() ([]WatchmanItem, error) {
	rows, err := db.Query(`SELECT ` + watchmanItemCols + ` FROM watchman_items
		WHERE kind = 'guard' AND guard_text != '' AND ` + WatchmanWaitingClause + `
		  AND CASE WHEN json_valid(merge_pr) THEN json_extract(merge_pr, '$.head') = '' AND json_extract(merge_pr, '$.number') > 0 END
		ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("reading the stopped merges: %w", err)
	}
	defer rows.Close()
	var out []WatchmanItem
	for rows.Next() {
		it, err := scanWatchmanItem(rows)
		if err != nil {
			return nil, fmt.Errorf("reading a stopped merge: %w", err)
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

// NoCommit is GuardRef's commit of a deletion.
var NoCommit = strings.Repeat("0", 40)
