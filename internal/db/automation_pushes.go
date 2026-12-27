package db

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// What an automation push does to its recipe on the default branch.
const (
	PushOpWrite  = "write"
	PushOpDelete = "delete"
)

// The states of an automation push. PushPushed and PushIdle (nothing to push)
// are settled; every other state still has something to send.
const (
	PushPending        = "pending"
	PushWaitingNetwork = "waiting_network"
	PushRefusedHook    = "refused_hook"
	PushConflict       = "conflict"
	PushRefusedRemote  = "refused_remote"
	PushRefusedSetup   = "refused_setup"
	PushPushed         = "pushed"
	PushIdle           = "idle"
)

var (
	// ErrAutomationPushNotFound is wrapped when a recipe path has no push row.
	ErrAutomationPushNotFound = errors.New("no automation push for this recipe")
	// ErrAutomationPushChanged is wrapped when ResolveAutomationPush was given
	// a row that a newer save, confirm or delete has replaced.
	ErrAutomationPushChanged = errors.New("the automation push changed since it was read")
)

// AutomationPush is one recipe's row in the push queue.
type AutomationPush struct {
	Path                     string // absolute recipe path
	WorkbenchID              int64
	Op                       string // PushOpWrite or PushOpDelete
	RecipeText               string // the approved bytes; PushOpDelete: the deleted text
	State                    string // PushPending … PushIdle
	SavedHere                bool   // saved or deleted in the app, not only confirmed
	Synced                   bool   // the folder was brought into step
	Generation               int64  // +1 on every enqueue and owner's choice
	PushedBlob, PushedCommit string // the recipe on main as last seen; an empty blob with a commit = no such file
	Detail                   string
	Attempts                 int
	NextAttemptAt            *time.Time
	NotifiedAt               *time.Time
	QueuedAt, UpdatedAt      time.Time
}

// AutomationPushResult is what an attempt ended with. FinishAutomationPush
// writes every field, so a caller carries over what it wants to keep.
type AutomationPushResult struct {
	State, Detail            string
	Attempts                 int
	NextAttemptAt            *time.Time // with Synced false in PushPushed or PushIdle: the next try of the folder step
	PushedBlob, PushedCommit string
	Synced                   bool
	KeepNotified             bool // the owner already knows; false clears NotifiedAt
}

const automationPushCols = `path, workbench_id, op, recipe_text, state, saved_here, synced, generation,
	pushed_blob, pushed_commit, detail, attempts, next_attempt_at, notified_at, queued_at, updated_at`

// enqueueAutomationPush queues op for automation id inside tx, when it is a
// workbench recipe and matches cond (constant SQL over automations, "" =
// no more conditions). An enqueue always wins: it raises the generation and clears the
// last attempt, but keeps what is known about main. saved_here stays 1 when the
// row already holds the same op and text, so a bare confirm of a saved text
// does not turn it into a text nobody saved.
func enqueueAutomationPush(tx *sql.Tx, id int64, op string, savedHere bool, now time.Time, cond string, condArgs ...any) error {
	if cond != "" {
		cond = ` AND ` + cond
	}
	stamp := formatAutomationTime(now)
	args := append([]any{op, PushPending, savedHere, stamp, stamp, id}, condArgs...)
	//nolint:gosec // G202: cond is a constant of the callers in this package; every value is bound
	_, err := tx.Exec(`INSERT INTO automation_pushes (path, workbench_id, op, recipe_text, state, saved_here, queued_at, updated_at)
		SELECT path, project_id, ?, recipe_text, ?, ?, ?, ? FROM automations
		WHERE id = ? AND scope = 'workbench'`+cond+`
		ON CONFLICT(path) DO UPDATE SET
			saved_here = excluded.saved_here OR (automation_pushes.saved_here
				AND automation_pushes.op = excluded.op AND automation_pushes.recipe_text = excluded.recipe_text),
			workbench_id = excluded.workbench_id, op = excluded.op, recipe_text = excluded.recipe_text,
			state = excluded.state, generation = automation_pushes.generation + 1,
			detail = '', attempts = 0, next_attempt_at = NULL, notified_at = NULL, synced = 0,
			queued_at = excluded.queued_at, updated_at = excluded.updated_at`, args...)
	if err != nil {
		return fmt.Errorf("queueing the push of automation %d: %w", id, err)
	}
	return nil
}

// EnqueueAutomationPushes queues the recipes of ids as saved here, all or
// none: the owner named them when they chose In Git. Only the text the owner
// confirmed goes out, so an id whose recipe is unconfirmed, broken, removed,
// personal or gone queues nothing.
func (db *DB) EnqueueAutomationPushes(ids []int64, now time.Time) error {
	return db.WithTx(func(tx *sql.Tx) error {
		for _, id := range ids {
			if err := enqueueAutomationPush(tx, id, PushOpWrite, true, now,
				`parse_error = '' AND removed_at IS NULL AND confirmed_hash != '' AND confirmed_hash = approval_hash`); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetAutomationPush returns the push row of the recipe at path, or
// ErrAutomationPushNotFound.
func (db *DB) GetAutomationPush(path string) (*AutomationPush, error) {
	p, err := scanAutomationPush(db.QueryRow(`SELECT `+automationPushCols+` FROM automation_pushes WHERE path = ?`, path))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%s: %w", path, ErrAutomationPushNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("reading the push of %s: %w", path, err)
	}
	return p, nil
}

// ListAutomationPushes returns every push row, settled ones included, oldest
// queued first.
func (db *DB) ListAutomationPushes() ([]AutomationPush, error) {
	rows, err := db.Query(`SELECT ` + automationPushCols + ` FROM automation_pushes ORDER BY queued_at, path`)
	if err != nil {
		return nil, fmt.Errorf("listing automation pushes: %w", err)
	}
	defer rows.Close()
	var out []AutomationPush
	for rows.Next() {
		p, err := scanAutomationPush(rows)
		if err != nil {
			return nil, fmt.Errorf("listing automation pushes: %w", err)
		}
		out = append(out, *p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing automation pushes: %w", err)
	}
	return out, nil
}

// FinishAutomationPush writes the result of an attempt that read the row at
// generation. False = a newer save, confirm, delete or owner's choice won (or
// the row is gone), and nothing was written.
func (db *DB) FinishAutomationPush(path string, generation int64, r AutomationPushResult, now time.Time) (bool, error) {
	res, err := db.Exec(`UPDATE automation_pushes SET
		state = ?, detail = ?, attempts = ?, next_attempt_at = ?, pushed_blob = ?, pushed_commit = ?, synced = ?,
		notified_at = CASE WHEN ? THEN notified_at END, updated_at = ?
		WHERE path = ? AND generation = ?`,
		r.State, r.Detail, r.Attempts, nullAutomationTime(r.NextAttemptAt), r.PushedBlob, r.PushedCommit, r.Synced,
		r.KeepNotified, formatAutomationTime(now), path, generation)
	if err != nil {
		return false, fmt.Errorf("finishing the push of %s: %w", path, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("finishing the push of %s: %w", path, err)
	}
	return n == 1, nil
}

// RecordPushedBlob records what main now holds for path, whatever the row's
// generation: a push that main took stays true after a newer save.
func (db *DB) RecordPushedBlob(path, blob, commit string) error {
	res, err := db.Exec(`UPDATE automation_pushes SET pushed_blob = ?, pushed_commit = ? WHERE path = ?`, blob, commit, path)
	if err != nil {
		return fmt.Errorf("recording the pushed blob of %s: %w", path, err)
	}
	return requireAutomationPushRow(res, path)
}

// MarkAutomationPushNotified records that the owner was told about the row's
// state at generation. A newer generation has its own state to tell, so then
// nothing is written and it is not an error.
func (db *DB) MarkAutomationPushNotified(path string, generation int64, now time.Time) error {
	_, err := db.Exec(`UPDATE automation_pushes SET notified_at = ? WHERE path = ? AND generation = ?`,
		formatAutomationTime(now), path, generation)
	if err != nil {
		return fmt.Errorf("marking the push of %s notified: %w", path, err)
	}
	return nil
}

// ResolveAutomationPush writes the owner's choice: every field of p but the
// workbench and updated_at, under the next generation, so a running push cannot
// settle over it. p.Generation is the one the caller read; when the row has
// moved on since, nothing is written and ErrAutomationPushChanged is returned.
func (db *DB) ResolveAutomationPush(p AutomationPush, now time.Time) error {
	res, err := db.Exec(`UPDATE automation_pushes SET
		op = ?, recipe_text = ?, state = ?, saved_here = ?, synced = ?, generation = generation + 1,
		pushed_blob = ?, pushed_commit = ?, detail = ?, attempts = ?, next_attempt_at = ?, notified_at = ?,
		queued_at = ?, updated_at = ?
		WHERE path = ? AND generation = ?`,
		p.Op, p.RecipeText, p.State, p.SavedHere, p.Synced,
		p.PushedBlob, p.PushedCommit, p.Detail, p.Attempts, nullAutomationTime(p.NextAttemptAt), nullAutomationTime(p.NotifiedAt),
		formatAutomationTime(p.QueuedAt), formatAutomationTime(now), p.Path, p.Generation)
	if err != nil {
		return fmt.Errorf("resolving the push of %s: %w", p.Path, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("resolving the push of %s: %w", p.Path, err)
	}
	if n == 1 {
		return nil
	}
	if _, err := db.GetAutomationPush(p.Path); err != nil {
		return err
	}
	return fmt.Errorf("%s: %w", p.Path, ErrAutomationPushChanged)
}

func requireAutomationPushRow(res sql.Result, path string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("the push of %s: %w", path, err)
	}
	if n == 0 {
		return fmt.Errorf("%s: %w", path, ErrAutomationPushNotFound)
	}
	return nil
}

func scanAutomationPush(row interface{ Scan(...any) error }) (*AutomationPush, error) {
	var p AutomationPush
	var next, notified, queued, updated sql.NullString
	err := row.Scan(&p.Path, &p.WorkbenchID, &p.Op, &p.RecipeText, &p.State, &p.SavedHere, &p.Synced, &p.Generation,
		&p.PushedBlob, &p.PushedCommit, &p.Detail, &p.Attempts, &next, &notified, &queued, &updated)
	if err != nil {
		return nil, err
	}
	if p.NextAttemptAt, err = parseAutomationTime(next, "next_attempt_at"); err != nil {
		return nil, err
	}
	if p.NotifiedAt, err = parseAutomationTime(notified, "notified_at"); err != nil {
		return nil, err
	}
	for _, c := range []struct {
		dst  *time.Time
		src  sql.NullString
		name string
	}{{&p.QueuedAt, queued, "queued_at"}, {&p.UpdatedAt, updated, "updated_at"}} {
		at, err := parseAutomationTime(c.src, c.name)
		if err != nil {
			return nil, err
		}
		*c.dst = *at
	}
	return &p, nil
}
