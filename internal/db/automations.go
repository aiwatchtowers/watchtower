package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrAutomationNotFound is what the automation getters and setters wrap when no row
// matches, so a caller can tell a missing automation from a failed lookup.
var ErrAutomationNotFound = errors.New("automation not found")

// ErrHashMismatch refuses a confirmation whose hash is not the row's current
// approval_hash: the recipe changed after the owner looked at it.
var ErrHashMismatch = errors.New("approval hash does not match the recipe")

// ErrScheduleChanged refuses a scheduler write whose expected
// last_scheduled_for is no longer the row's: another writer (a confirm, an
// enable, the indexer) moved the schedule point since the scheduler read it.
var ErrScheduleChanged = errors.New("automation schedule changed since it was read")

// automationTimeLayout is the form of every automation timestamp (UTC RFC 3339
// seconds, the house created_at default).
const automationTimeLayout = "2006-01-02T15:04:05Z"

// Column defaults of automations (migration 00113). UpsertAutomationIndex
// stores them for a zero field — a recipe with a parse error carries no values.
const (
	automationDefaultTriggerSpec  = "{}"
	automationDefaultMissed       = "run_once"
	automationDefaultConcurrency  = 1
	automationDefaultBudgetTokens = 50000
	automationDefaultBudgetMins   = 5
	automationDefaultPauseHours   = 72
	automationDefaultJSONList     = "[]"
)

// Automation is one indexed recipe (automations, migration 00113).
type Automation struct {
	ID                int64
	Slug              string
	Scope             string // personal | workbench
	ProjectID         int64  // workbench id; 0 = personal
	Path              string
	Name              string
	TriggerKind       string
	TriggerSpec       string
	MissedPolicy      string
	Concurrency       int
	BudgetTokens      int
	BudgetMinutes     int
	PauseTimeoutHours int
	PermissionsJSON   string
	OutputsJSON       string
	// InputsJSON is the recipe's parsed start form, a JSON array of fields
	// ("[]" when it has none; 00251).
	InputsJSON       string
	RecipeText       string
	ContentHash      string
	ApprovalHash     string
	ConfirmedHash    string
	ParseError       string
	Enabled          bool
	LastScheduledFor *time.Time
	NextRunAt        *time.Time
	RemovedAt        *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
	// DisabledReason and DisabledAt say the daemon turned the automation off
	// by itself (DisableRunawayAutomation); "" / nil otherwise.
	DisabledReason string
	DisabledAt     *time.Time
	// Origin is OriginOwner for a recipe file the owner keeps and
	// OriginBuiltin for a recipe the app ships (00150); BuiltinID is set
	// exactly for a built-in. Overridden marks the owner's copy of a
	// built-in, BuiltinBaseHash the content hash of the shipped text that
	// copy was made from ("" otherwise).
	Origin          string
	BuiltinID       string
	Overridden      bool
	BuiltinBaseHash string
}

// Confirmed reports whether a is parsed, present, and the owner (or the
// shipped-text confirmation of a built-in) confirmed exactly the current
// approval hash.
func (a Automation) Confirmed() bool {
	return a.ParseError == "" && a.RemovedAt == nil &&
		a.ConfirmedHash != "" && a.ConfirmedHash == a.ApprovalHash
}

// Runnable reports whether the executor may run a: confirmed and enabled.
func (a Automation) Runnable() bool {
	return a.Confirmed() && a.Enabled
}

// IsBuiltin reports whether a is a recipe the app ships (or the owner's
// copy of one).
func (a Automation) IsBuiltin() bool { return a.Origin == OriginBuiltin }

// RunsAtSlot reports whether a's runs are executed only at a sync-cycle slot
// by the slot executor, never by the executor's poll: an automation whose
// trigger is sync — a built-in at its slot, or a Personal custom_tracks
// watch recipe (only those two parse with a sync trigger). A built-in with
// another trigger (an event built-in such as Needs approval) runs on the
// executor's poll right after its wake, like an owner recipe. Every
// slot-run check uses this predicate, not IsBuiltin.
func (a Automation) RunsAtSlot() bool {
	return a.TriggerKind == TriggerKindSync
}

// runnableAutomationSQL is Runnable() as a predicate over automations.
const runnableAutomationSQL = `parse_error = '' AND enabled = 1 AND removed_at IS NULL
	AND confirmed_hash != '' AND confirmed_hash = approval_hash`

const automationCols = `id, slug, scope, project_id, path, name, trigger_kind, trigger_spec, missed_policy,
	concurrency, budget_tokens, budget_minutes, pause_timeout_hours, permissions_json, outputs_json,
	recipe_text, content_hash, approval_hash, confirmed_hash, parse_error, enabled,
	last_scheduled_for, next_run_at, removed_at, created_at, updated_at, disabled_reason, disabled_at,
	origin, builtin_id, overridden, builtin_base_hash, inputs_json`

func scanAutomation(row interface{ Scan(...any) error }) (*Automation, error) {
	var (
		a                    Automation
		projectID            sql.NullInt64
		last, next, removed  sql.NullString
		createdAt, updatedAt string
		disabledAt           sql.NullString
		builtinID            sql.NullString
	)
	if err := row.Scan(&a.ID, &a.Slug, &a.Scope, &projectID, &a.Path, &a.Name, &a.TriggerKind, &a.TriggerSpec,
		&a.MissedPolicy, &a.Concurrency, &a.BudgetTokens, &a.BudgetMinutes, &a.PauseTimeoutHours,
		&a.PermissionsJSON, &a.OutputsJSON, &a.RecipeText, &a.ContentHash, &a.ApprovalHash, &a.ConfirmedHash,
		&a.ParseError, &a.Enabled, &last, &next, &removed, &createdAt, &updatedAt,
		&a.DisabledReason, &disabledAt, &a.Origin, &builtinID, &a.Overridden, &a.BuiltinBaseHash, &a.InputsJSON); err != nil {
		return nil, err
	}
	a.ProjectID, a.BuiltinID = projectID.Int64, builtinID.String
	var err error
	if a.LastScheduledFor, err = parseAutomationTime(last, "last_scheduled_for"); err != nil {
		return nil, err
	}
	if a.NextRunAt, err = parseAutomationTime(next, "next_run_at"); err != nil {
		return nil, err
	}
	if a.RemovedAt, err = parseAutomationTime(removed, "removed_at"); err != nil {
		return nil, err
	}
	if a.DisabledAt, err = parseAutomationTime(disabledAt, "disabled_at"); err != nil {
		return nil, err
	}
	if a.CreatedAt, err = time.Parse(automationTimeLayout, createdAt); err != nil {
		return nil, fmt.Errorf("automation %d created_at %q: %w", a.ID, createdAt, err)
	}
	if a.UpdatedAt, err = time.Parse(automationTimeLayout, updatedAt); err != nil {
		return nil, fmt.Errorf("automation %d updated_at %q: %w", a.ID, updatedAt, err)
	}
	return &a, nil
}

func parseAutomationTime(s sql.NullString, column string) (*time.Time, error) {
	if !s.Valid {
		return nil, nil
	}
	t, err := time.Parse(automationTimeLayout, s.String)
	if err != nil {
		return nil, fmt.Errorf("%s %q: %w", column, s.String, err)
	}
	return &t, nil
}

func formatAutomationTime(t time.Time) string { return t.UTC().Format(automationTimeLayout) }

func nullAutomationTime(t *time.Time) sql.NullString {
	if t == nil {
		return sql.NullString{}
	}
	return sql.NullString{Valid: true, String: formatAutomationTime(*t)}
}

func nullProjectID(id int64) sql.NullInt64 {
	return sql.NullInt64{Int64: id, Valid: id != 0}
}

func withAutomationDefaults(a Automation) Automation {
	if a.TriggerSpec == "" {
		a.TriggerSpec = automationDefaultTriggerSpec
	}
	if a.MissedPolicy == "" {
		a.MissedPolicy = automationDefaultMissed
	}
	if a.Concurrency == 0 {
		a.Concurrency = automationDefaultConcurrency
	}
	if a.BudgetTokens == 0 {
		a.BudgetTokens = automationDefaultBudgetTokens
	}
	if a.BudgetMinutes == 0 {
		a.BudgetMinutes = automationDefaultBudgetMins
	}
	if a.PauseTimeoutHours == 0 {
		a.PauseTimeoutHours = automationDefaultPauseHours
	}
	if a.PermissionsJSON == "" {
		a.PermissionsJSON = automationDefaultJSONList
	}
	if a.OutputsJSON == "" {
		a.OutputsJSON = automationDefaultJSONList
	}
	if a.InputsJSON == "" {
		a.InputsJSON = automationDefaultJSONList
	}
	return a
}

// UpsertAutomationIndex writes a's parsed recipe into its index row, keyed by
// path, and returns the row id. It never writes the owner's columns —
// confirmed_hash, enabled, last_scheduled_for — nor the scheduler's
// next_run_at: a new row starts unconfirmed and disabled, and an existing one
// keeps them, so a changed approval_hash leaves it not runnable until the
// owner confirms again. It clears removed_at (the file is back). A zero
// numeric/JSON field stores the column default. An empty Slug or Path is
// refused before anything is written.
func (db *DB) UpsertAutomationIndex(a Automation) (int64, error) {
	if a.Slug == "" || a.Path == "" {
		return 0, fmt.Errorf("indexing automation: slug %q and path %q must both be set", a.Slug, a.Path)
	}
	a = withAutomationDefaults(a)
	var id int64
	err := db.QueryRow(`INSERT INTO automations
		(slug, scope, project_id, path, name, trigger_kind, trigger_spec, missed_policy, concurrency,
		 budget_tokens, budget_minutes, pause_timeout_hours, permissions_json, outputs_json,
		 recipe_text, content_hash, approval_hash, parse_error, inputs_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET
		 slug = excluded.slug, scope = excluded.scope, project_id = excluded.project_id,
		 name = excluded.name, trigger_kind = excluded.trigger_kind, trigger_spec = excluded.trigger_spec,
		 missed_policy = excluded.missed_policy, concurrency = excluded.concurrency,
		 budget_tokens = excluded.budget_tokens, budget_minutes = excluded.budget_minutes,
		 pause_timeout_hours = excluded.pause_timeout_hours, permissions_json = excluded.permissions_json,
		 outputs_json = excluded.outputs_json, recipe_text = excluded.recipe_text,
		 content_hash = excluded.content_hash, approval_hash = excluded.approval_hash,
		 parse_error = excluded.parse_error, inputs_json = excluded.inputs_json, removed_at = NULL,
		 updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
		RETURNING id`,
		a.Slug, a.Scope, nullProjectID(a.ProjectID), a.Path, a.Name, a.TriggerKind, a.TriggerSpec,
		a.MissedPolicy, a.Concurrency, a.BudgetTokens, a.BudgetMinutes, a.PauseTimeoutHours,
		a.PermissionsJSON, a.OutputsJSON, a.RecipeText, a.ContentHash, a.ApprovalHash, a.ParseError,
		a.InputsJSON,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("indexing automation %s: %w", a.Path, err)
	}
	return id, nil
}

// GetAutomation returns automation id; ErrAutomationNotFound when there is none.
func (db *DB) GetAutomation(id int64) (*Automation, error) {
	a, err := scanAutomation(db.QueryRow(`SELECT `+automationCols+` FROM automations WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("automation %d: %w", id, ErrAutomationNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("reading automation %d: %w", id, err)
	}
	return a, nil
}

// GetAutomationBySlug returns the owner automation of slug in a scope
// (projectID 0 for personal), removed rows included; a built-in row sharing
// the slug is never returned. ErrAutomationNotFound when there is none.
func (db *DB) GetAutomationBySlug(scope string, projectID int64, slug string) (*Automation, error) {
	a, err := scanAutomation(db.QueryRow(`SELECT `+automationCols+` FROM automations
		WHERE scope = ? AND COALESCE(project_id, 0) = ? AND slug = ? AND origin = 'owner'`, scope, projectID, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("automation %s/%d/%s: %w", scope, projectID, slug, ErrAutomationNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("reading automation %s/%d/%s: %w", scope, projectID, slug, err)
	}
	return a, nil
}

// GetAutomationByPath returns the owner automation of the recipe file at path,
// a removed row included. ErrAutomationNotFound when there is none.
func (db *DB) GetAutomationByPath(path string) (*Automation, error) {
	a, err := scanAutomation(db.QueryRow(`SELECT `+automationCols+` FROM automations
		WHERE path = ? AND origin = 'owner'`, path))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("automation at %s: %w", path, ErrAutomationNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("reading the automation at %s: %w", path, err)
	}
	return a, nil
}

// AutomationFilter narrows ListAutomations; a zero field does not filter.
// Removed rows are left out unless IncludeRemoved (RunnableOnly never lists one).
type AutomationFilter struct {
	Scope          string
	ProjectID      int64
	TriggerKind    string
	RunnableOnly   bool
	IncludeRemoved bool
}

// ListAutomations returns the automations matching f in slug order.
func (db *DB) ListAutomations(f AutomationFilter) ([]Automation, error) {
	var (
		where []string
		args  []any
	)
	if f.Scope != "" {
		where, args = append(where, "scope = ?"), append(args, f.Scope)
	}
	if f.ProjectID != 0 {
		where, args = append(where, "project_id = ?"), append(args, f.ProjectID)
	}
	if f.TriggerKind != "" {
		where, args = append(where, "trigger_kind = ?"), append(args, f.TriggerKind)
	}
	if f.RunnableOnly {
		where = append(where, runnableAutomationSQL)
	}
	if !f.IncludeRemoved {
		where = append(where, "removed_at IS NULL")
	}
	q := `SELECT ` + automationCols + ` FROM automations`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, " AND ")
	}
	rows, err := db.Query(q+` ORDER BY slug, id`, args...)
	if err != nil {
		return nil, fmt.Errorf("listing automations: %w", err)
	}
	defer rows.Close()
	out := []Automation{}
	for rows.Next() {
		a, err := scanAutomation(rows)
		if err != nil {
			return nil, fmt.Errorf("listing automations: %w", err)
		}
		out = append(out, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing automations: %w", err)
	}
	return out, nil
}

// MarkAutomationsRemovedExcept stamps removed_at = now on every row of the
// scope (projectID 0 for personal) whose path is not in keepPaths and that is
// not removed already, and returns how many it stamped. An empty keepPaths
// removes the whole scope (the folder is empty or gone). Only owner rows are
// considered: a built-in row has no file in the folder.
func (db *DB) MarkAutomationsRemovedExcept(scope string, projectID int64, keepPaths []string, now time.Time) (int, error) {
	if keepPaths == nil {
		keepPaths = []string{}
	}
	keep, err := json.Marshal(keepPaths)
	if err != nil {
		return 0, fmt.Errorf("encoding kept paths: %w", err)
	}
	stamp := formatAutomationTime(now)
	res, err := db.Exec(`UPDATE automations SET removed_at = ?, updated_at = ?
		WHERE scope = ? AND COALESCE(project_id, 0) = ? AND removed_at IS NULL AND origin = 'owner'
		  AND path NOT IN (SELECT value FROM json_each(?))`,
		stamp, stamp, scope, projectID, string(keep))
	if err != nil {
		return 0, fmt.Errorf("marking removed automations of %s/%d: %w", scope, projectID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("marking removed automations of %s/%d: %w", scope, projectID, err)
	}
	return int(n), nil
}

// MarkAutomationsRemovedIn stamps removed_at on every live owner row of the
// scope whose recipe file lies directly in one of dirs (as stored, compared
// lexically — no filesystem call), returning how many it stamped. The
// scheduler retires the recipes of a folder that left its workbench with it
// (multi-folder workbench, spec §6.3), whatever folders it can read.
func (db *DB) MarkAutomationsRemovedIn(scope string, projectID int64, dirs []string, now time.Time) (int, error) {
	if len(dirs) == 0 {
		return 0, nil
	}
	in, err := json.Marshal(dirs)
	if err != nil {
		return 0, fmt.Errorf("encoding recipe folders: %w", err)
	}
	stamp := formatAutomationTime(now)
	res, err := db.Exec(`UPDATE automations SET removed_at = ?, updated_at = ?
		WHERE scope = ? AND COALESCE(project_id, 0) = ? AND removed_at IS NULL AND origin = 'owner'
		  AND EXISTS (SELECT 1 FROM json_each(?) j
		              WHERE substr(automations.path, 1, length(j.value) + 1) = j.value || '/'
		                AND instr(substr(automations.path, length(j.value) + 2), '/') = 0)`,
		stamp, stamp, scope, projectID, string(in))
	if err != nil {
		return 0, fmt.Errorf("retiring automations of %s/%d: %w", scope, projectID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("retiring automations of %s/%d: %w", scope, projectID, err)
	}
	return int(n), nil
}

// SetAutomationEnabled turns automation id on or off. Turning a disabled row
// on sets last_scheduled_for = now, so the scheduler never back-fills the
// ticks it missed while off; enabling an enabled row keeps its schedule point.
func (db *DB) SetAutomationEnabled(id int64, enabled bool, now time.Time) error {
	return db.WithTx(func(tx *sql.Tx) error { return SetAutomationEnabledTx(tx, id, enabled, now) })
}

// SetAutomationEnabledTx is SetAutomationEnabled in the caller's transaction
// (inbox.act's Stop watching and Restore of a track bound to a watch recipe;
// trg_automations_enabled_watch_track mirrors tracks.enabled).
func SetAutomationEnabledTx(tx *sql.Tx, id int64, enabled bool, now time.Time) error {
	stamp := formatAutomationTime(now)
	res, err := tx.Exec(`UPDATE automations SET
		last_scheduled_for = CASE WHEN ? AND enabled = 0 THEN ? ELSE last_scheduled_for END,
		enabled = ?, disabled_reason = '', disabled_at = NULL, updated_at = ?
		WHERE id = ?`, enabled, stamp, enabled, stamp, id)
	if err != nil {
		return fmt.Errorf("setting automation %d enabled=%v: %w", id, enabled, err)
	}
	return requireAutomationRow(res, id)
}

// DisableRunawayAutomation turns automation id off by the daemon's own
// decision and records why and when (#584): Desktop notifies the owner once
// per disabled_at. The owner's next enable or disable clears both.
func (db *DB) DisableRunawayAutomation(id int64, reason string, now time.Time) error {
	stamp := formatAutomationTime(now)
	res, err := db.Exec(`UPDATE automations SET enabled = 0, disabled_reason = ?, disabled_at = ?, updated_at = ?
		WHERE id = ?`, reason, stamp, stamp, id)
	if err != nil {
		return fmt.Errorf("disabling runaway automation %d: %w", id, err)
	}
	return requireAutomationRow(res, id)
}

// AutomationSeen is what the owner saw when they confirmed.
type AutomationSeen struct {
	ApprovalHash, ContentHash string
	SavedHere                 bool // the text was saved in the app, not only confirmed
}

// ConfirmAutomation records the owner's confirmation of the recipe in seen
// and, in the same transaction, queues a workbench recipe's push from base. A hash that
// is empty or not the row's current one fails with ErrHashMismatch and leaves
// everything unchanged; a missing row fails with ErrAutomationNotFound.
// A confirmation that changes confirmed_hash also sets last_scheduled_for =
// now, so the scheduler never catches up on the ticks
// the recipe spent unconfirmed (the same rule as enabling); confirming the
// already confirmed hash again keeps the schedule point.
func (db *DB) ConfirmAutomation(id int64, seen AutomationSeen, base PushBase, now time.Time) error {
	if seen.ApprovalHash == "" || seen.ContentHash == "" {
		return fmt.Errorf("automation %d: empty hash: %w", id, ErrHashMismatch)
	}
	stamp := formatAutomationTime(now)
	var n int64
	err := db.WithTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE automations SET
			last_scheduled_for = CASE WHEN confirmed_hash != ? THEN ? ELSE last_scheduled_for END,
			confirmed_hash = ?, updated_at = ?
			WHERE id = ? AND approval_hash = ? AND content_hash = ?`,
			seen.ApprovalHash, stamp, seen.ApprovalHash, stamp, id, seen.ApprovalHash, seen.ContentHash)
		if err != nil {
			return fmt.Errorf("confirming automation %d: %w", id, err)
		}
		if n, err = res.RowsAffected(); err != nil {
			return fmt.Errorf("confirming automation %d: %w", id, err)
		}
		if n == 0 {
			return nil
		}
		_, err = enqueueAutomationPush(tx, id, PushOpWrite, seen.SavedHere, base, now, "")
		return err
	})
	if err != nil {
		return err
	}
	if n == 1 {
		return nil
	}
	if _, err := db.GetAutomation(id); err != nil {
		return err
	}
	return fmt.Errorf("automation %d: %w", id, ErrHashMismatch)
}

// SetAutomationSchedule writes last_scheduled_for and next_run_at
// unconditionally; nil stores NULL. The scheduler uses
// CompareAndSetAutomationSchedule instead.
func (db *DB) SetAutomationSchedule(id int64, lastScheduledFor, nextRunAt *time.Time) error {
	res, err := db.Exec(`UPDATE automations SET last_scheduled_for = ?, next_run_at = ? WHERE id = ?`,
		nullAutomationTime(lastScheduledFor), nullAutomationTime(nextRunAt), id)
	if err != nil {
		return fmt.Errorf("setting automation %d schedule: %w", id, err)
	}
	return requireAutomationRow(res, id)
}

// CompareAndSetAutomationSchedule writes last_scheduled_for and next_run_at
// only while last_scheduled_for still equals prev (nil = NULL), the value the
// scheduler read; otherwise it fails with ErrScheduleChanged and writes
// nothing. ErrAutomationNotFound when there is no row.
func (db *DB) CompareAndSetAutomationSchedule(id int64, prev, lastScheduledFor, nextRunAt *time.Time) error {
	res, err := db.Exec(`UPDATE automations SET last_scheduled_for = ?, next_run_at = ?
		WHERE id = ? AND last_scheduled_for IS ?`,
		nullAutomationTime(lastScheduledFor), nullAutomationTime(nextRunAt), id, nullAutomationTime(prev))
	if err != nil {
		return fmt.Errorf("setting automation %d schedule: %w", id, err)
	}
	return db.requireScheduleRow(res, id)
}

// requireScheduleRow maps a compare-and-set schedule update that touched no
// row to ErrScheduleChanged, or to ErrAutomationNotFound when the row is gone.
func (db *DB) requireScheduleRow(res sql.Result, id int64) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("automation %d: %w", id, err)
	}
	if n == 1 {
		return nil
	}
	if _, err := db.GetAutomation(id); err != nil {
		return err
	}
	return fmt.Errorf("automation %d: %w", id, ErrScheduleChanged)
}

// PrimeAutomationSchedule sets last_scheduled_for = now on automation id
// only while the row is not a runnable schedule automation, and reports
// whether it did. The indexer calls it just before an upsert that makes the
// row runnable, so the scheduler never catches up on the window the row was
// not runnable; the condition keeps a second indexer working from a stale
// snapshot from rewinding a schedule point the scheduler already advanced.
// ErrAutomationNotFound when there is no row.
func (db *DB) PrimeAutomationSchedule(id int64, now time.Time) (bool, error) {
	res, err := db.Exec(`UPDATE automations SET last_scheduled_for = ?
		WHERE id = ? AND NOT (trigger_kind = 'schedule' AND `+runnableAutomationSQL+`)`,
		formatAutomationTime(now), id)
	if err != nil {
		return false, fmt.Errorf("priming automation %d schedule: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("priming automation %d schedule: %w", id, err)
	}
	if n == 1 {
		return true, nil
	}
	if _, err := db.GetAutomation(id); err != nil {
		return false, err
	}
	return false, nil
}

// AutomationScopeGeneration is a cheap fingerprint of a scope's rows
// (projectID 0 for personal): row count, highest id and latest updated_at.
// It changes when a row is inserted, deleted, re-indexed, confirmed or
// toggled, so the indexer's Changed check notices a delete that frees a slug.
func (db *DB) AutomationScopeGeneration(scope string, projectID int64) (string, error) {
	var (
		count, maxID int64
		maxUpdated   string
	)
	err := db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(id), 0), COALESCE(MAX(updated_at), '')
		FROM automations WHERE scope = ? AND COALESCE(project_id, 0) = ?`, scope, projectID).
		Scan(&count, &maxID, &maxUpdated)
	if err != nil {
		return "", fmt.Errorf("reading automation generation of %s/%d: %w", scope, projectID, err)
	}
	return fmt.Sprintf("%d/%d/%s", count, maxID, maxUpdated), nil
}

// deleteRunAsksSQL deletes the asks of automation ?'s runs. Every path that
// deletes runs executes it first, in the same transaction: the run's FK would
// otherwise null automation_run_id and leave the ask looking like an
// external terminal's, which session-side readers then see.
const deleteRunAsksSQL = `DELETE FROM owner_asks WHERE automation_run_id IN (
	SELECT id FROM automation_runs WHERE automation_id = ?)`

// DeleteAutomation deletes automation id with its runs' asks and, by FK
// cascade, its runs, steps, state and outputs; ErrAutomationNotFound when
// there is none.
func (db *DB) DeleteAutomation(id int64) error {
	return db.WithTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(deleteRunAsksSQL, id); err != nil {
			return fmt.Errorf("deleting the asks of automation %d: %w", id, err)
		}
		res, err := tx.Exec(`DELETE FROM automations WHERE id = ?`, id)
		if err != nil {
			return fmt.Errorf("deleting automation %d: %w", id, err)
		}
		return requireAutomationRow(res, id)
	})
}

func requireAutomationRow(res sql.Result, id int64) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("automation %d: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("automation %d: %w", id, ErrAutomationNotFound)
	}
	return nil
}

// PauseAutomationsForUpgrade is the one-time upgrade step of board #671
// (ask #372) for an install whose automations feature was off: the switch is
// gone, so the recipes it kept from running are paused instead. In one
// transaction it turns every enabled automation off with disabled_reason =
// reason and disabled_at = now (Desktop's failure watch notifies the owner;
// the owner's next enable clears both and restarts the schedule from now),
// and cancels every queued run except dry runs (those belong to a live CLI):
// error_kind 'cancelled', error reason. A queued run has no steps to close.
// It returns how many automations it paused and how many runs it cancelled.
func (db *DB) PauseAutomationsForUpgrade(reason string, now time.Time) (paused, cancelled int, err error) {
	const what = "pausing automations for the update"
	if err := requireRunTime(now, what); err != nil {
		return 0, 0, err
	}
	tx, err := db.Begin()
	if err != nil {
		return 0, 0, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	stamp := formatAutomationTime(now)
	res, err := tx.Exec(`UPDATE automations SET enabled = 0, disabled_reason = ?, disabled_at = ?, updated_at = ?
		WHERE enabled = 1`, reason, stamp, stamp)
	if err != nil {
		return 0, 0, fmt.Errorf("%s: disabling automations: %w", what, err)
	}
	p, err := res.RowsAffected()
	if err != nil {
		return 0, 0, fmt.Errorf("%s: disabling automations: %w", what, err)
	}
	res, err = tx.Exec(`UPDATE automation_runs SET status = 'cancelled', error_kind = 'cancelled', error = ?,
		finished_at = ? WHERE status = 'queued' AND trigger <> 'dry_run'`, reason, stamp)
	if err != nil {
		return 0, 0, fmt.Errorf("%s: cancelling queued runs: %w", what, err)
	}
	c, err := res.RowsAffected()
	if err != nil {
		return 0, 0, fmt.Errorf("%s: cancelling queued runs: %w", what, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("%s: %w", what, err)
	}
	return int(p), int(c), nil
}

// AutomationRunSnapshotAt is the recipe_snapshot of automationID's newest
// run claimed at recipeHash ("" when there is none). The confirmation sheet
// reads it as a candidate for the text the owner confirmed (spec §12.2).
func (db *DB) AutomationRunSnapshotAt(automationID int64, recipeHash string) (string, error) {
	var snapshot string
	err := db.QueryRow(`SELECT recipe_snapshot FROM automation_runs
		WHERE automation_id = ? AND recipe_hash = ? AND recipe_snapshot != ''
		ORDER BY id DESC LIMIT 1`, automationID, recipeHash).Scan(&snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the run snapshot of automation %d: %w", automationID, err)
	}
	return snapshot, nil
}

const automationRunSnapshotsSQL = `SELECT recipe_snapshot FROM automation_runs WHERE id IN (
	SELECT MAX(id) FROM automation_runs
	WHERE automation_id = ? AND id != ? AND trigger != 'dry_run' AND recipe_hash != ''
	GROUP BY recipe_hash)`

// AutomationRunSnapshots are the recipes automationID ever ran with, one per
// recipe_hash, exceptRun and dry runs left out: a dry run keeps nothing it read.
// A claim writes the snapshot and its hash, and no run is deleted before its
// automation, so none means that it never ran.
func (db *DB) AutomationRunSnapshots(automationID, exceptRun int64) ([]string, error) {
	rows, err := db.Query(automationRunSnapshotsSQL, automationID, exceptRun)
	if err != nil {
		return nil, fmt.Errorf("reading the run snapshots of automation %d: %w", automationID, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var snapshot string
		if err := rows.Scan(&snapshot); err != nil {
			return nil, fmt.Errorf("scanning a run snapshot of automation %d: %w", automationID, err)
		}
		out = append(out, snapshot)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the run snapshots of automation %d: %w", automationID, err)
	}
	return out, nil
}

// AutomationSave is what the confirmation sheet reads from an applied
// save_automation proposal: the recipe text it saved (and confirmed) and when
// it applied.
type AutomationSave struct {
	RecipeText string
	AppliedAt  string
}

// LatestAppliedAutomationSave is the newest applied save_automation whose
// pinned args name path and scope ("personal" | "workbench:<id>") and, when
// approvalHash is not "", pinned that approval hash; nil when there is none.
// A proposal the owner settled by saving an edited draft (`actions
// settle-draft`, result `edited: true`) never counts: its pinned text is not
// what was saved.
func (db *DB) LatestAppliedAutomationSave(path, scope, approvalHash string) (*AutomationSave, error) {
	var s AutomationSave
	err := db.QueryRow(`SELECT COALESCE(json_extract(args_json, '$.recipe_text'), ''), applied_at
		FROM agent_actions
		WHERE tool = 'save_automation' AND status = 'applied' AND json_valid(args_json)
		  AND json_extract(args_json, '$.path') = ? AND json_extract(args_json, '$.scope') = ?
		  AND (? = '' OR json_extract(args_json, '$.approval_hash') = ?)
		  AND NOT (json_valid(result_json) AND COALESCE(json_extract(result_json, '$.edited'), 0) = 1)
		ORDER BY applied_at DESC, id DESC LIMIT 1`, path, scope, approvalHash, approvalHash).
		Scan(&s.RecipeText, &s.AppliedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the save_automation actions for %s: %w", path, err)
	}
	return &s, nil
}
