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
	// ErrAutomationPushChanged is wrapped when the row ResolveAutomationPush was
	// given is no longer the stored one: a newer save, confirm or delete replaced
	// it, or a push ended.
	ErrAutomationPushChanged = errors.New("the automation push changed since it was read")
)

// PushBase is the commit a workbench folder's HEAD named when the owner
// approved a recipe's text: the push replaces main's recipe only while main
// holds what the folder was built on then (spec 2026-12-27 D17).
type PushBase string

// NoPushBase is an unknown base, and the one of a recipe outside a workbench.
const NoPushBase PushBase = ""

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
	BaseCommit               PushBase
	MainExact                bool // Keep Mine: the push may replace only PushedBlob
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
	pushed_blob, pushed_commit, base_commit, main_exact, detail, attempts, next_attempt_at, notified_at, queued_at, updated_at`

// enqueueAutomationPush queues op for automation id inside tx, when it is a
// workbench recipe and matches cond (constant SQL over automations, "" = no
// more conditions). An enqueue always wins: it raises the generation and clears
// the last attempt, but keeps what is known about main. saved_here stays 1 when
// the row already holds the same op and text, so a bare confirm of a saved text
// does not turn it into a text nobody saved. base replaces the last one. False = the recipe did not match
// and nothing was written.
func enqueueAutomationPush(tx *sql.Tx, id int64, op string, savedHere bool, base PushBase, now time.Time, cond string, condArgs ...any) (bool, error) {
	if cond != "" {
		cond = ` AND ` + cond
	}
	stamp := formatAutomationTime(now)
	args := append([]any{op, PushPending, savedHere, base, stamp, stamp, id}, condArgs...)
	//nolint:gosec // G202: cond is a constant of the callers in this package; every value is bound
	res, err := tx.Exec(`INSERT INTO automation_pushes (path, workbench_id, op, recipe_text, state, saved_here, base_commit, queued_at, updated_at)
		SELECT path, project_id, ?, recipe_text, ?, ?, ?, ?, ? FROM automations
		WHERE id = ? AND scope = 'workbench'`+cond+`
		ON CONFLICT(path) DO UPDATE SET
			saved_here = excluded.saved_here OR (automation_pushes.saved_here
				AND automation_pushes.op = excluded.op AND automation_pushes.recipe_text = excluded.recipe_text),
			workbench_id = excluded.workbench_id, op = excluded.op, recipe_text = excluded.recipe_text,
			state = excluded.state, base_commit = excluded.base_commit, generation = automation_pushes.generation + 1,
			detail = '', attempts = 0, next_attempt_at = NULL, notified_at = NULL, synced = 0, main_exact = 0,
			queued_at = excluded.queued_at, updated_at = excluded.updated_at`, args...)
	if err != nil {
		return false, fmt.Errorf("queueing the push of automation %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("queueing the push of automation %d: %w", id, err)
	}
	return n == 1, nil
}

// EnqueueAutomationPushes queues the recipes of ids as saved here, all or
// none: the owner named them when they chose In Git. Only the text the owner
// confirmed goes out, so an id whose recipe is unconfirmed, broken, removed,
// personal or gone queues nothing. Neither does one whose row holds another
// text to write: every approval in the app puts its text there, and an edit of
// a field the approval hash leaves out keeps the recipe confirmed. It returns
// the ids it queued; with no ids it starts no transaction. base is the one of
// every id: the recipes of one folder.
func (db *DB) EnqueueAutomationPushes(ids []int64, base PushBase, now time.Time) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var queued []int64
	err := db.WithTx(func(tx *sql.Tx) error {
		for _, id := range ids {
			ok, err := enqueueAutomationPush(tx, id, PushOpWrite, true, base, now,
				`parse_error = '' AND removed_at IS NULL AND confirmed_hash != '' AND confirmed_hash = approval_hash
				AND NOT EXISTS (SELECT 1 FROM automation_pushes p
					WHERE p.path = automations.path AND p.op = ? AND p.recipe_text != automations.recipe_text)`, PushOpWrite)
			if err != nil {
				return err
			}
			if ok {
				queued = append(queued, id)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return queued, nil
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

// FinishAutomationPush writes the result of an attempt that started from read,
// the row as GetAutomationPush or ListAutomationPushes returned it. False = a
// newer save, confirm, delete or owner's choice won, or the row is gone or
// belongs to another workbench now, and nothing was written.
func (db *DB) FinishAutomationPush(read AutomationPush, r AutomationPushResult, now time.Time) (bool, error) {
	res, err := db.Exec(`UPDATE automation_pushes SET
		state = ?, detail = ?, attempts = ?, next_attempt_at = ?, pushed_blob = ?, pushed_commit = ?, synced = ?,
		notified_at = CASE WHEN ? THEN notified_at END, updated_at = ?,
		main_exact = CASE WHEN ? THEN 0 ELSE main_exact END
		WHERE path = ? AND workbench_id = ? AND generation = ?`,
		r.State, r.Detail, r.Attempts, nullAutomationTime(r.NextAttemptAt), r.PushedBlob, r.PushedCommit, r.Synced,
		r.KeepNotified, formatAutomationTime(now), r.State == PushPushed, read.Path, read.WorkbenchID, read.Generation)
	if err != nil {
		return false, fmt.Errorf("finishing the push of %s: %w", read.Path, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("finishing the push of %s: %w", read.Path, err)
	}
	return n == 1, nil
}

// RecordPushedBlob records what main now holds for read's recipe, whatever the
// row's generation: a push that main took stays true after a newer save. A row
// that is gone or belongs to another workbench now is ErrAutomationPushNotFound.
func (db *DB) RecordPushedBlob(read AutomationPush, blob, commit string) error {
	res, err := db.Exec(`UPDATE automation_pushes SET pushed_blob = ?, pushed_commit = ?
		WHERE path = ? AND workbench_id = ?`, blob, commit, read.Path, read.WorkbenchID)
	if err != nil {
		return fmt.Errorf("recording the pushed blob of %s: %w", read.Path, err)
	}
	return requireAutomationPushRow(res, read.Path)
}

// MarkAutomationPushNotified records that the owner was told about the row's
// state in read. A newer generation, or the same path in another workbench, has
// its own state to tell, so then nothing is written and it is not an error.
func (db *DB) MarkAutomationPushNotified(read AutomationPush, now time.Time) error {
	_, err := db.Exec(`UPDATE automation_pushes SET notified_at = ?
		WHERE path = ? AND workbench_id = ? AND generation = ?`,
		formatAutomationTime(now), read.Path, read.WorkbenchID, read.Generation)
	if err != nil {
		return fmt.Errorf("marking the push of %s notified: %w", read.Path, err)
	}
	return nil
}

// ResolveAutomationPush writes the owner's choice over read, the row the choice
// was made on: every field of p but the key, the workbench and updated_at,
// under the next generation, so a running push cannot settle over it. When the
// row has moved on since the read (a newer save, or a push that ended, which
// keeps the generation), nothing is written and ErrAutomationPushChanged is
// returned.
func (db *DB) ResolveAutomationPush(read, p AutomationPush, now time.Time) error {
	res, err := db.Exec(`UPDATE automation_pushes SET
		op = ?, recipe_text = ?, state = ?, saved_here = ?, synced = ?, generation = generation + 1,
		pushed_blob = ?, pushed_commit = ?, main_exact = ?, detail = ?, attempts = ?, next_attempt_at = ?, notified_at = ?,
		queued_at = ?, updated_at = ?
		WHERE path = ? AND workbench_id = ? AND generation = ? AND state = ? AND pushed_blob = ? AND pushed_commit = ?`,
		p.Op, p.RecipeText, p.State, p.SavedHere, p.Synced,
		p.PushedBlob, p.PushedCommit, p.MainExact, p.Detail, p.Attempts, nullAutomationTime(p.NextAttemptAt), nullAutomationTime(p.NotifiedAt),
		formatAutomationTime(p.QueuedAt), formatAutomationTime(now),
		read.Path, read.WorkbenchID, read.Generation, read.State, read.PushedBlob, read.PushedCommit)
	if err != nil {
		return fmt.Errorf("resolving the push of %s: %w", read.Path, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("resolving the push of %s: %w", read.Path, err)
	}
	if n == 1 {
		return nil
	}
	if _, err := db.GetAutomationPush(read.Path); err != nil {
		return err
	}
	return fmt.Errorf("%s: %w", read.Path, ErrAutomationPushChanged)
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
		&p.PushedBlob, &p.PushedCommit, &p.BaseCommit, &p.MainExact, &p.Detail, &p.Attempts, &next, &notified, &queued, &updated)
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
