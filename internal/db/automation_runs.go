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

// Run statuses (automation_runs.status, migration 00113).
const (
	RunQueued         = "queued"
	RunRunning        = "running"
	RunWaiting        = "waiting"
	RunSucceeded      = "succeeded"
	RunFailed         = "failed"
	RunBudgetExceeded = "budget_exceeded"
	RunTimedOut       = "timed_out"
	RunCancelled      = "cancelled"
	RunExpired        = "expired"
)

// Run triggers (automation_runs.trigger).
const (
	TriggerSchedule = "schedule"
	TriggerCatchUp  = "catch_up"
	TriggerButton   = "button"
	TriggerEvent    = "event"
	TriggerManual   = "manual"
	TriggerDryRun   = "dry_run"
	// TriggerReply is one owner press of an Inbox card's Reply button
	// (00149): never coalesced with another run; event_json is a ReplyPayload.
	TriggerReply = "reply"
	// TriggerSync is one in-cycle run of a built-in at its slot (00150).
	TriggerSync = "sync"
)

// Waiting reasons (automation_runs.waiting_reason).
const (
	WaitNone     = ""
	WaitApproval = "approval"
	WaitAsk      = "ask"
	WaitSession  = "session"
	WaitApp      = "app"
)

// Error kinds (automation_runs.error_kind).
const (
	ErrKindScript      = "script"
	ErrKindPermission  = "permission"
	ErrKindBudget      = "budget"
	ErrKindTimeout     = "timeout"
	ErrKindInterrupted = "interrupted"
	ErrKindNotRunnable = "not_runnable"
	ErrKindExpired     = "expired"
	ErrKindCancelled   = "cancelled"
	ErrKindBackend     = "backend"
	// ErrKindInput ends a run whose start-form values are missing or no
	// longer fit the recipe's form, before its script starts (00250).
	ErrKindInput = "input"
)

var (
	// ErrAutomationRunNotFound is wrapped when no automation_runs row matches.
	ErrAutomationRunNotFound = errors.New("automation run not found")
	// ErrAutomationRunStepNotFound is wrapped when no automation_run_steps row matches.
	ErrAutomationRunStepNotFound = errors.New("automation run step not found")
	// ErrRunNotActive refuses a transition that needs a running/waiting run
	// (or, for ResumeAutomationRun, a waiting one).
	ErrRunNotActive = errors.New("automation run is not active")
	// ErrRunNotQueued refuses a transition that needs a queued run (it was
	// claimed or ended meanwhile).
	ErrRunNotQueued = errors.New("automation run is not queued")
	// ErrCommitOnFailure refuses a state/output commit on a run that did not
	// succeed (AUTO-04).
	ErrCommitOnFailure = errors.New("state and outputs commit only with a succeeded run")
	// ErrStepFinished refuses a write to a step that is already finished.
	ErrStepFinished = errors.New("automation run step is already finished")
	// ErrInvalidRunFinish is wrapped by every FinishAutomationRun refusal
	// made before anything is written (a zero time, a non-terminal status, a
	// commit on failure, invalid state JSON): retrying it cannot help.
	ErrInvalidRunFinish = errors.New("invalid automation run finish")
)

// invalidRunFinishError wraps a validateRunFinish refusal with
// ErrInvalidRunFinish, keeping its own message and wrapped errors.
type invalidRunFinishError struct{ err error }

func (e invalidRunFinishError) Error() string   { return e.err.Error() }
func (e invalidRunFinishError) Unwrap() []error { return []error{e.err, ErrInvalidRunFinish} }

// terminalRunStatuses are the statuses FinishAutomationRun may write.
var terminalRunStatuses = map[string]bool{
	RunSucceeded: true, RunFailed: true, RunBudgetExceeded: true,
	RunTimedOut: true, RunCancelled: true, RunExpired: true,
}

// waitReasons are the reasons SetAutomationRunWaiting accepts (WaitNone is not one).
var waitReasons = map[string]bool{WaitApproval: true, WaitAsk: true, WaitSession: true, WaitApp: true}

// AutomationRun is one row of automation_runs.
type AutomationRun struct {
	ID, AutomationID int64
	Trigger          string
	ScheduledFor     *time.Time
	EventCycle       string // '' = NULL
	EventJSON        string
	RerunOf          int64 // 0 = NULL
	Status           string
	WaitingReason    string
	RecipeHash       string
	RecipeSnapshot   string
	BudgetTokens     int
	BudgetMinutes    int
	InputTokens      int64
	OutputTokens     int64
	TokensEstimated  bool
	ReportedCostUSD  *float64
	ActiveMS         int64
	Error, ErrorKind string
	Summary          string
	QueuedAt         time.Time
	StartedAt        *time.Time
	FinishedAt       *time.Time
	// ResumePending marks a waiting run a daemon start kept for a resume
	// (00146); NotResumable one whose replay log is incomplete; RandomSeed
	// seeds the run's Math.random (set at claim).
	ResumePending bool
	NotResumable  bool
	RandomSeed    int64
	// InputJSON is the start-form values the run was queued with, a JSON
	// object (00250); nil = no values were given.
	InputJSON *string
	// Host and OriginID name the run's origin when the journal shipped it
	// from the peer host (AOH, NaturalKey [host, origin_id]): Host the
	// writer host's id and OriginID the run's id there; '' and 0 for this
	// host's own run.
	Host     string
	OriginID int64
}

// OriginRunID is the run's id on the host that queued it: OriginID for a
// row shipped from the peer, else ID. Both hosts give the same answer for
// one run, so a value a script derives from it (trigger.run_id) replays
// alike on either (AUTO-08 across hosts, Task 21).
func (r *AutomationRun) OriginRunID() int64 {
	if r.Host != "" && r.OriginID != 0 {
		return r.OriginID
	}
	return r.ID
}

// AutomationEventPayload is the event_json shape of a trigger='event' run
// (spec §8): P4's bus and merge write it, the executor decodes it.
type AutomationEventPayload struct {
	Cycles    []string          `json:"cycles"`
	Events    []json.RawMessage `json:"events"`
	Count     int               `json:"count"`
	Truncated bool              `json:"truncated"`
}

// MarshalJSON writes nil slices as [] so the payload always has the pinned shape.
func (p AutomationEventPayload) MarshalJSON() ([]byte, error) {
	type plain AutomationEventPayload
	if p.Cycles == nil {
		p.Cycles = []string{}
	}
	if p.Events == nil {
		p.Events = []json.RawMessage{}
	}
	return json.Marshal(plain(p))
}

const automationRunCols = `id, automation_id, trigger, scheduled_for, event_cycle, event_json, rerun_of, status,
	waiting_reason, recipe_hash, recipe_snapshot, budget_tokens, budget_minutes, input_tokens, output_tokens,
	tokens_estimated, reported_cost_usd, active_ms, error, error_kind, summary, queued_at, started_at, finished_at,
	resume_pending, not_resumable, random_seed, input_json, host, origin_id`

func scanAutomationRun(row interface{ Scan(...any) error }) (*AutomationRun, error) {
	var (
		r                            AutomationRun
		scheduled, started, finished sql.NullString
		cycle                        sql.NullString
		rerun                        sql.NullInt64
		cost                         sql.NullFloat64
		queued                       string
		input                        sql.NullString
		origin                       sql.NullInt64
	)
	if err := row.Scan(&r.ID, &r.AutomationID, &r.Trigger, &scheduled, &cycle, &r.EventJSON, &rerun, &r.Status,
		&r.WaitingReason, &r.RecipeHash, &r.RecipeSnapshot, &r.BudgetTokens, &r.BudgetMinutes, &r.InputTokens,
		&r.OutputTokens, &r.TokensEstimated, &cost, &r.ActiveMS, &r.Error, &r.ErrorKind, &r.Summary, &queued,
		&started, &finished, &r.ResumePending, &r.NotResumable, &r.RandomSeed, &input, &r.Host, &origin); err != nil {
		return nil, err
	}
	r.EventCycle, r.RerunOf, r.OriginID = cycle.String, rerun.Int64, origin.Int64
	if cost.Valid {
		r.ReportedCostUSD = &cost.Float64
	}
	if input.Valid {
		r.InputJSON = &input.String
	}
	var err error
	if r.ScheduledFor, err = parseAutomationTime(scheduled, "scheduled_for"); err != nil {
		return nil, err
	}
	if r.StartedAt, err = parseAutomationTime(started, "started_at"); err != nil {
		return nil, err
	}
	if r.FinishedAt, err = parseAutomationTime(finished, "finished_at"); err != nil {
		return nil, err
	}
	if r.QueuedAt, err = time.Parse(automationTimeLayout, queued); err != nil {
		return nil, fmt.Errorf("automation run %d queued_at %q: %w", r.ID, queued, err)
	}
	return &r, nil
}

// requireRunTime refuses a zero timestamp before a writer stamps it.
func requireRunTime(t time.Time, what string) error {
	if t.IsZero() {
		return fmt.Errorf("%s: time is zero", what)
	}
	return nil
}

// closeOpenStepsSQL ends every still-open step of the runs a run-ending
// update is about to end, in the same transaction: status 'error' (the step
// never completed) and an error naming why. The placeholder ?-list is: error
// text, finished_at, then the run predicate's own arguments.
const closeOpenStepsSQL = `UPDATE automation_run_steps SET status = 'error', error = ?, finished_at = ?
	WHERE finished_at IS NULL AND run_id IN (SELECT id FROM automation_runs WHERE `

func closeOpenStepsTx(tx *sql.Tx, runStatus, stamp, runPredicate string, args ...any) error {
	all := append([]any{"the run ended (" + runStatus + ") before this step finished", stamp}, args...)
	if _, err := tx.Exec(closeOpenStepsSQL+runPredicate+`)`, all...); err != nil {
		return fmt.Errorf("closing open steps of ended automation runs: %w", err)
	}
	return nil
}

func nullRunText(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

func nullRunInt(n int64) sql.NullInt64 { return sql.NullInt64{Int64: n, Valid: n != 0} }

func nullRunCost(f *float64) sql.NullFloat64 {
	if f == nil {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: *f, Valid: true}
}

// EnqueueRequest is one trigger's request for a run (the only way a run is created).
type EnqueueRequest struct {
	AutomationID      int64
	Trigger           string
	ScheduledFor      *time.Time
	EventCycle        string
	EventJSON         string
	RerunOf           int64
	AdvanceScheduleTo *time.Time // set: last_scheduled_for advances in the same tx
	NextRunAt         *time.Time // written with AdvanceScheduleTo (nil stores NULL)
	// ExpectLastScheduledFor is, with AdvanceScheduleTo, the last_scheduled_for
	// the caller read (nil = NULL); a row that no longer has it fails the whole
	// request with ErrScheduleChanged.
	ExpectLastScheduledFor *time.Time
	// InputJSON is the run's start-form values, a JSON object the caller
	// already validated; nil stores NULL. A request with input is never
	// coalesced (D5).
	InputJSON *string
	Now       time.Time
}

// EnqueueAutomationRun queues a run in one transaction. Checks, in order:
// (1) a run of the automation already carrying EventCycle — in event_cycle or
// in event_json's cycles array — is returned with coalesced=true; (2) for a
// request without InputJSON that is not a reply, a queued run of (automation,
// trigger) that has no input either is returned with coalesced=true and
// nothing is inserted (P4 merges the new cycle's events into it) — reply runs
// and runs with InputJSON never coalesce, and a run without input never
// coalesces onto one with input; else a queued row is inserted with
// queued_at = Now. When AdvanceScheduleTo is set,
// last_scheduled_for/next_run_at advance in the same tx whether or not a row
// was inserted — compare-and-set against ExpectLastScheduledFor: when the
// row's last_scheduled_for moved since the caller read it, the transaction
// rolls back (no run inserted) and the error wraps ErrScheduleChanged.
func (db *DB) EnqueueAutomationRun(r EnqueueRequest) (runID int64, coalesced bool, err error) {
	if err := requireRunTime(r.Now, fmt.Sprintf("enqueueing a run of automation %d", r.AutomationID)); err != nil {
		return 0, false, err
	}
	tx, err := db.Begin()
	if err != nil {
		return 0, false, fmt.Errorf("enqueueing a run of automation %d: %w", r.AutomationID, err)
	}
	defer func() { _ = tx.Rollback() }()

	runID, coalesced, err = enqueueRunTx(tx, r)
	if err != nil {
		return 0, false, err
	}
	if r.AdvanceScheduleTo != nil {
		if err := advanceScheduleTx(tx, r); err != nil {
			return 0, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, false, fmt.Errorf("enqueueing a run of automation %d: %w", r.AutomationID, err)
	}
	return runID, coalesced, nil
}

// advanceScheduleTx is EnqueueAutomationRun's compare-and-set schedule write.
func advanceScheduleTx(tx *sql.Tx, r EnqueueRequest) error {
	res, err := tx.Exec(`UPDATE automations SET last_scheduled_for = ?, next_run_at = ?
		WHERE id = ? AND last_scheduled_for IS ?`,
		nullAutomationTime(r.AdvanceScheduleTo), nullAutomationTime(r.NextRunAt), r.AutomationID,
		nullAutomationTime(r.ExpectLastScheduledFor))
	if err != nil {
		return fmt.Errorf("advancing the schedule of automation %d: %w", r.AutomationID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("advancing the schedule of automation %d: %w", r.AutomationID, err)
	}
	if n == 1 {
		return nil
	}
	var exists bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM automations WHERE id = ?)`, r.AutomationID).Scan(&exists); err != nil {
		return fmt.Errorf("advancing the schedule of automation %d: %w", r.AutomationID, err)
	}
	if !exists {
		return fmt.Errorf("automation %d: %w", r.AutomationID, ErrAutomationNotFound)
	}
	return fmt.Errorf("automation %d: %w", r.AutomationID, ErrScheduleChanged)
}

func enqueueRunTx(tx *sql.Tx, r EnqueueRequest) (int64, bool, error) {
	if r.EventCycle != "" {
		id, found, err := runOfEventCycleTx(tx, r.AutomationID, r.EventCycle)
		if err != nil || found {
			return id, found, err
		}
	}
	var id int64
	// One press = one run, and a run with input carries its own values:
	// neither is coalesced, and a run without input coalesces only onto
	// another queued run without input.
	if r.Trigger != TriggerReply && r.InputJSON == nil {
		err := tx.QueryRow(`SELECT id FROM automation_runs WHERE automation_id = ? AND trigger = ? AND status = 'queued'
			AND input_json IS NULL`,
			r.AutomationID, r.Trigger).Scan(&id)
		if err == nil {
			return id, true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, false, fmt.Errorf("looking up a queued %s run of automation %d: %w", r.Trigger, r.AutomationID, err)
		}
	}
	err := tx.QueryRow(`INSERT INTO automation_runs
		(automation_id, trigger, scheduled_for, event_cycle, event_json, rerun_of, status, queued_at, input_json)
		VALUES (?, ?, ?, ?, ?, ?, 'queued', ?, ?) RETURNING id`,
		r.AutomationID, r.Trigger, nullAutomationTime(r.ScheduledFor), nullRunText(r.EventCycle), r.EventJSON,
		nullRunInt(r.RerunOf), formatAutomationTime(r.Now), r.InputJSON).Scan(&id)
	if err != nil {
		return 0, false, fmt.Errorf("inserting a %s run of automation %d: %w", r.Trigger, r.AutomationID, err)
	}
	return id, false, nil
}

// runOfEventCycleTx finds the run of an automation that already carries cycle:
// first by the indexed event_cycle column, then inside the cycles array of an
// event run's event_json (a cycle P4 merged into an earlier queued run). A
// malformed event_json never fails the lookup.
func runOfEventCycleTx(tx *sql.Tx, automationID int64, cycle string) (int64, bool, error) {
	queries := []string{
		`SELECT id FROM automation_runs WHERE automation_id = ? AND event_cycle = ?`,
		`SELECT id FROM automation_runs WHERE automation_id = ? AND trigger = 'event' AND event_json != ''
		   AND EXISTS (SELECT 1 FROM json_each(CASE WHEN json_valid(event_json) THEN event_json ELSE '{}' END,
		       '$.cycles') WHERE value = ?)
		 ORDER BY id LIMIT 1`,
	}
	for _, q := range queries {
		var id int64
		err := tx.QueryRow(q, automationID, cycle).Scan(&id)
		if err == nil {
			return id, true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, false, fmt.Errorf("looking up event cycle %q of automation %d: %w", cycle, automationID, err)
		}
	}
	return 0, false, nil
}

// MergeQueuedAutomationRunEvents merges one cycle's matched events into an
// event run that is still queued (P4's bus, when EnqueueAutomationRun
// coalesced a new cycle onto a queued run of an earlier one), in one
// transaction: the cycle is appended to event_json's cycles (never capped:
// they are the run's delivered-cycle record, read by EnqueueAutomationRun's
// dedupe), events up to
// maxEvents in all (the older ones kept, newer ones beyond the cap dropped),
// total is added to count, and truncated is set once anything was dropped.
// event_cycle is never written, so the run keeps its first cycle there and
// EnqueueAutomationRun finds the merged one in cycles. A cycle the run already
// carries returns (true, nil) with nothing written; a run no longer queued, or
// not an event run, returns (false, nil); a missing run wraps
// ErrAutomationRunNotFound.
func (db *DB) MergeQueuedAutomationRunEvents(runID int64, cycleID string, events []json.RawMessage, total int, maxEvents int) (merged bool, err error) {
	return db.mergeQueuedEvents(runID, cycleID, events, total, maxEvents, false)
}

// MergeQueuedApprovalEvents is MergeQueuedAutomationRunEvents for the
// approval trigger (builtin.Fire), whose cycles carry the approval refs and
// are never read by a cycle dedupe (its runs have no event_cycle): past
// maxEvents cycles a new ref is dropped and the run marked truncated, so a
// burst of distinct refs cannot grow event_json without bound.
func (db *DB) MergeQueuedApprovalEvents(runID int64, ref string, events []json.RawMessage, total int, maxEvents int) (merged bool, err error) {
	return db.mergeQueuedEvents(runID, ref, events, total, maxEvents, true)
}

func (db *DB) mergeQueuedEvents(runID int64, cycleID string, events []json.RawMessage, total, maxEvents int, capCycles bool) (merged bool, err error) {
	tx, err := db.Begin()
	if err != nil {
		return false, fmt.Errorf("merging events into automation run %d: %w", runID, err)
	}
	defer func() { _ = tx.Rollback() }()

	var status, trigger, eventJSON string
	err = tx.QueryRow(`SELECT status, trigger, event_json FROM automation_runs WHERE id = ?`, runID).
		Scan(&status, &trigger, &eventJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("automation run %d: %w", runID, ErrAutomationRunNotFound)
	}
	if err != nil {
		return false, fmt.Errorf("reading automation run %d: %w", runID, err)
	}
	if status != RunQueued || trigger != TriggerEvent {
		return false, nil
	}
	p, err := decodeEventPayload(eventJSON)
	if err != nil {
		return false, fmt.Errorf("automation run %d: %w", runID, err)
	}
	if slices.Contains(p.Cycles, cycleID) {
		return true, nil
	}
	cycleDropped := capCycles && len(p.Cycles) >= maxEvents
	if !cycleDropped {
		p.Cycles = append(p.Cycles, cycleID)
	}
	p.Events = append(p.Events, events[:min(len(events), max(maxEvents-len(p.Events), 0))]...)
	p.Count += total
	p.Truncated = p.Truncated || cycleDropped || len(p.Events) < p.Count
	encoded, err := json.Marshal(p)
	if err != nil {
		return false, fmt.Errorf("encoding the events of automation run %d: %w", runID, err)
	}
	if _, err := tx.Exec(`UPDATE automation_runs SET event_json = ? WHERE id = ?`, string(encoded), runID); err != nil {
		return false, fmt.Errorf("merging events into automation run %d: %w", runID, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("merging events into automation run %d: %w", runID, err)
	}
	return true, nil
}

// decodeEventPayload decodes an event run's event_json; an empty string is
// the empty payload.
func decodeEventPayload(eventJSON string) (AutomationEventPayload, error) {
	var p AutomationEventPayload
	if eventJSON == "" {
		return p, nil
	}
	if err := json.Unmarshal([]byte(eventJSON), &p); err != nil {
		return p, fmt.Errorf("decoding event_json: %w", err)
	}
	return p, nil
}

// NextQueuedAutomationRuns returns up to limit queued runs, oldest queued_at
// first; limit ≤ 0 returns all of them. Dry-run rows are left out: the CLI
// claims and executes its own dry_run row by id (ExecuteInline), so the
// daemon's executor never picks one up.
func (db *DB) NextQueuedAutomationRuns(limit int) ([]AutomationRun, error) {
	return db.listAutomationRuns(`WHERE status = 'queued' AND trigger != 'dry_run' ORDER BY queued_at, id`, limit)
}

// ListAutomationRuns returns up to limit runs of an automation, newest first;
// limit ≤ 0 returns all of them.
func (db *DB) ListAutomationRuns(automationID int64, limit int) ([]AutomationRun, error) {
	return db.listAutomationRuns(`WHERE automation_id = ? ORDER BY id DESC`, limit, automationID)
}

// ListActiveAutomationRuns returns every running or waiting run, oldest first.
func (db *DB) ListActiveAutomationRuns() ([]AutomationRun, error) {
	return db.listAutomationRuns(`WHERE status IN ('running','waiting') ORDER BY id`, 0)
}

func (db *DB) listAutomationRuns(tail string, limit int, args ...any) ([]AutomationRun, error) {
	q := `SELECT ` + automationRunCols + ` FROM automation_runs ` + tail
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("listing automation runs: %w", err)
	}
	defer rows.Close()
	out := []AutomationRun{}
	for rows.Next() {
		r, err := scanAutomationRun(rows)
		if err != nil {
			return nil, fmt.Errorf("listing automation runs: %w", err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing automation runs: %w", err)
	}
	return out, nil
}

// GetAutomationRun returns run id; ErrAutomationRunNotFound when there is none.
func (db *DB) GetAutomationRun(id int64) (*AutomationRun, error) {
	r, err := scanAutomationRun(db.QueryRow(`SELECT `+automationRunCols+` FROM automation_runs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("automation run %d: %w", id, ErrAutomationRunNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("reading automation run %d: %w", id, err)
	}
	return r, nil
}

// runExistsTx distinguishes "no such run" from "the condition did not hold"
// after a conditional write touched no row.
func runExistsTx(q interface {
	QueryRow(string, ...any) *sql.Row
}, id int64) error {
	var one int
	err := q.QueryRow(`SELECT 1 FROM automation_runs WHERE id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("automation run %d: %w", id, ErrAutomationRunNotFound)
	}
	if err != nil {
		return fmt.Errorf("reading automation run %d: %w", id, err)
	}
	return nil
}

// ClaimAutomationRun moves a queued run to running in one conditional UPDATE
// inside a BEGIN IMMEDIATE transaction (AUTO-05): it wins only while the run
// is still queued and the automation's running+waiting count is below its
// concurrency. The claim snapshots the recipe hash and text and the budgets.
// It returns false (no error) when the condition did not hold — another
// executor won, or the automation is at its concurrency — and
// ErrAutomationRunNotFound when the run does not exist.
//
// The claim deliberately does not check that the automation is runnable: the
// executor (Task 10) cancels a queued row of a non-runnable automation with
// CancelQueuedNotRunnable before claiming, and a dry run of an unconfirmed but
// parsable recipe must still be claimable (AUTO-06's dry-run exemption).
func (db *DB) ClaimAutomationRun(runID int64, recipeHash, recipeSnapshot string, budgetTokens, budgetMinutes int, now time.Time) (bool, error) {
	return db.claimAutomationRun(runID, recipeHash, recipeSnapshot, budgetTokens, budgetMinutes, 0, false, now)
}

// ClaimAutomationRunWithin is ClaimAutomationRun with one more condition in
// the same UPDATE: fewer than maxRunning runs (across every automation) are
// running — the daemon executor's maxConcurrentRuns, so a slot count read
// before the claim cannot go stale. maxRunning ≤ 0 means no global bound.
func (db *DB) ClaimAutomationRunWithin(runID int64, recipeHash, recipeSnapshot string, budgetTokens, budgetMinutes, maxRunning int, now time.Time) (bool, error) {
	return db.claimAutomationRun(runID, recipeHash, recipeSnapshot, budgetTokens, budgetMinutes, maxRunning, false, now)
}

// claimAutomationRun is the claim; workbenchCap counts only the workbench
// recipes' running runs against maxRunning (ClaimWorkbenchAutomationRunWithin).
func (db *DB) claimAutomationRun(runID int64, recipeHash, recipeSnapshot string, budgetTokens, budgetMinutes, maxRunning int,
	workbenchCap bool, now time.Time) (bool, error) {
	if err := requireRunTime(now, fmt.Sprintf("claiming automation run %d", runID)); err != nil {
		return false, err
	}
	tx, err := db.Begin()
	if err != nil {
		return false, fmt.Errorf("claiming automation run %d: %w", runID, err)
	}
	defer func() { _ = tx.Rollback() }()
	//nolint:gosec // G202: globalRunningSQL is one of two package constants; nothing is interpolated.
	res, err := tx.Exec(`UPDATE automation_runs SET status = 'running', started_at = ?,
		recipe_hash = ?, recipe_snapshot = ?, budget_tokens = ?, budget_minutes = ?, random_seed = random()
		WHERE id = ? AND status = 'queued'
		  AND (SELECT COUNT(*) FROM automation_runs a WHERE a.automation_id = automation_runs.automation_id
		       AND a.status IN ('running','waiting'))
		    < (SELECT concurrency FROM automations WHERE id = automation_runs.automation_id)
		  AND (? <= 0 OR `+globalRunningSQL(workbenchCap)+` < ?)`,
		formatAutomationTime(now), recipeHash, recipeSnapshot, budgetTokens, budgetMinutes, runID, maxRunning, maxRunning)
	if err != nil {
		return false, fmt.Errorf("claiming automation run %d: %w", runID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claiming automation run %d: %w", runID, err)
	}
	if n == 0 {
		return false, runExistsTx(tx, runID)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("claiming automation run %d: %w", runID, err)
	}
	return true, nil
}

// CancelQueuedNotRunnable ends a queued run of a non-runnable automation:
// cancelled with error_kind='not_runnable'. ErrRunNotQueued when the run was
// claimed or ended meanwhile. A queued run has no steps to close.
func (db *DB) CancelQueuedNotRunnable(runID int64, now time.Time) error {
	if err := requireRunTime(now, fmt.Sprintf("cancelling not-runnable automation run %d", runID)); err != nil {
		return err
	}
	res, err := db.Exec(`UPDATE automation_runs SET status = 'cancelled', error_kind = 'not_runnable',
		error = 'the automation is not runnable', finished_at = ?
		WHERE id = ? AND status = 'queued'`, formatAutomationTime(now), runID)
	if err != nil {
		return fmt.Errorf("cancelling not-runnable automation run %d: %w", runID, err)
	}
	return requireRunTransition(db, res, runID, ErrRunNotQueued)
}

// CancelQueuedBackgroundPaused ends a queued background run of an AI recipe
// that the executor holds while background AI is paused: cancelled with
// error_kind='cancelled' and the exact text "Background AI is paused".
// ErrRunNotQueued when the run was claimed or ended meanwhile.
func (db *DB) CancelQueuedBackgroundPaused(runID int64, now time.Time) error {
	if err := requireRunTime(now, fmt.Sprintf("cancelling paused automation run %d", runID)); err != nil {
		return err
	}
	res, err := db.Exec(`UPDATE automation_runs SET status = 'cancelled', error_kind = 'cancelled',
		error = 'Background AI is paused', finished_at = ?
		WHERE id = ? AND status = 'queued'`, formatAutomationTime(now), runID)
	if err != nil {
		return fmt.Errorf("cancelling paused automation run %d: %w", runID, err)
	}
	return requireRunTransition(db, res, runID, ErrRunNotQueued)
}

// requireRunTransition maps a conditional update that touched no row to
// ErrAutomationRunNotFound or to notMatched.
func requireRunTransition(q interface {
	QueryRow(string, ...any) *sql.Row
}, res sql.Result, runID int64, notMatched error) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("automation run %d: %w", runID, err)
	}
	if n == 1 {
		return nil
	}
	if err := runExistsTx(q, runID); err != nil {
		return err
	}
	return fmt.Errorf("automation run %d: %w", runID, notMatched)
}

// CancelQueuedAutomationRun cancels run runID (error_kind='cancelled') only
// while it is still queued; it returns false when the run has moved on
// (claimed, or already ended) and leaves it alone. A queued run has no steps.
func (db *DB) CancelQueuedAutomationRun(runID int64, now time.Time) (bool, error) {
	if err := requireRunTime(now, fmt.Sprintf("cancelling queued automation run %d", runID)); err != nil {
		return false, err
	}
	res, err := db.Exec(`UPDATE automation_runs SET status = 'cancelled', error_kind = 'cancelled', finished_at = ?
		WHERE id = ? AND status = 'queued'`, formatAutomationTime(now), runID)
	if err != nil {
		return false, fmt.Errorf("cancelling queued automation run %d: %w", runID, err)
	}
	err = requireRunTransition(db, res, runID, ErrRunNotQueued)
	if errors.Is(err, ErrRunNotQueued) {
		return false, nil
	}
	return err == nil, err
}

// CancelAutomationRun ends a queued, running or waiting run as cancelled with
// error_kind='cancelled' and closes its open steps in the same transaction.
// It returns false when the run is already terminal.
func (db *DB) CancelAutomationRun(runID int64, now time.Time) (bool, error) {
	return db.CancelAutomationRunFenced(runID, now, nil)
}

// CancelAutomationRunFenced is CancelAutomationRun with a fence: when set,
// it is asked once inside the transaction, with the write lock held and
// before any write, and its error ends the cancel with nothing written,
// returned wrapped (the CLI's writer-lease recheck on an always-on hub
// link, AOH spec §6.1, Task 21). It must not touch the database.
func (db *DB) CancelAutomationRunFenced(runID int64, now time.Time, fence func() error) (bool, error) {
	what := fmt.Sprintf("cancelling automation run %d", runID)
	if err := requireRunTime(now, what); err != nil {
		return false, err
	}
	tx, err := db.Begin()
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	if fence != nil {
		if err := fence(); err != nil {
			return false, fmt.Errorf("%s: %w", what, err)
		}
	}
	stamp := formatAutomationTime(now)
	const active = `id = ? AND status IN ('queued','running','waiting')`
	if err := closeOpenStepsTx(tx, RunCancelled, stamp, active, runID); err != nil {
		return false, err
	}
	res, err := tx.Exec(`UPDATE automation_runs SET status = 'cancelled', error_kind = 'cancelled',
		waiting_reason = '', finished_at = ? WHERE `+active, stamp, runID)
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	err = requireRunTransition(tx, res, runID, ErrRunNotActive)
	if errors.Is(err, ErrRunNotActive) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	return true, nil
}

// SetAutomationRunWaiting moves a running run to waiting with reason, or
// changes the reason of a waiting run (status and active_ms untouched).
// Any other status → ErrRunNotActive; an empty or unknown reason is refused.
func (db *DB) SetAutomationRunWaiting(runID int64, reason string) error {
	if !waitReasons[reason] {
		return fmt.Errorf("automation run %d: unknown waiting reason %q", runID, reason)
	}
	res, err := db.Exec(`UPDATE automation_runs SET status = 'waiting', waiting_reason = ?
		WHERE id = ? AND status IN ('running','waiting')`, reason, runID)
	if err != nil {
		return fmt.Errorf("setting automation run %d waiting: %w", runID, err)
	}
	return requireRunTransition(db, res, runID, ErrRunNotActive)
}

// ResumeAutomationRun moves a waiting run back to running and clears its
// reason; any other status → ErrRunNotActive.
func (db *DB) ResumeAutomationRun(runID int64) error {
	res, err := db.Exec(`UPDATE automation_runs SET status = 'running', waiting_reason = ''
		WHERE id = ? AND status = 'waiting'`, runID)
	if err != nil {
		return fmt.Errorf("resuming automation run %d: %w", runID, err)
	}
	return requireRunTransition(db, res, runID, ErrRunNotActive)
}

// ResumeAutomationRunIfSlot moves a waiting run back to running only while
// fewer than maxRunning runs (across every automation) are running, in one
// conditional UPDATE: false (no error) when no slot is free;
// ErrRunNotActive when the run is not waiting.
func (db *DB) ResumeAutomationRunIfSlot(runID int64, maxRunning int) (bool, error) {
	return db.resumeAutomationRunIfSlot(runID, maxRunning, false)
}

// ResumeWorkbenchAutomationRunIfSlot is ResumeAutomationRunIfSlot whose
// bound counts only the workbench recipes' running runs: the resume of an
// executor without the writer lease, as its claims
// (ClaimWorkbenchAutomationRunWithin).
func (db *DB) ResumeWorkbenchAutomationRunIfSlot(runID int64, maxRunning int) (bool, error) {
	return db.resumeAutomationRunIfSlot(runID, maxRunning, true)
}

func (db *DB) resumeAutomationRunIfSlot(runID int64, maxRunning int, workbenchCap bool) (bool, error) {
	res, err := db.Exec(`UPDATE automation_runs SET status = 'running', waiting_reason = ''
		WHERE id = ? AND status = 'waiting'
		  AND `+globalRunningSQL(workbenchCap)+` < ?`, runID, maxRunning)
	if err != nil {
		return false, fmt.Errorf("resuming automation run %d: %w", runID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("resuming automation run %d: %w", runID, err)
	}
	if n == 1 {
		return true, nil
	}
	r, err := db.GetAutomationRun(runID)
	if err != nil {
		return false, err
	}
	if r.Status != RunWaiting {
		return false, fmt.Errorf("automation run %d: %w", runID, ErrRunNotActive)
	}
	return false, nil
}

// RunUsage is what a run spent since the last debit; AddAutomationRunUsage adds it.
type RunUsage struct {
	InputTokens, OutputTokens int64
	Estimated                 bool
	ReportedCostUSD           *float64 // nil = the provider reported none
	ActiveMS                  int64
}

// AddAutomationRunUsage adds u to the run's counters (whatever its status:
// tokens spent before a cancel still count on the run).
// tokens_estimated sticks once set; reported_cost_usd stays NULL until a
// provider reports a cost.
func (db *DB) AddAutomationRunUsage(runID int64, u RunUsage) error {
	res, err := db.Exec(`UPDATE automation_runs SET
		input_tokens = input_tokens + ?, output_tokens = output_tokens + ?,
		tokens_estimated = MAX(tokens_estimated, ?),
		reported_cost_usd = CASE WHEN ? IS NULL THEN reported_cost_usd ELSE COALESCE(reported_cost_usd, 0) + ? END,
		active_ms = active_ms + ?
		WHERE id = ?`,
		u.InputTokens, u.OutputTokens, u.Estimated, nullRunCost(u.ReportedCostUSD), nullRunCost(u.ReportedCostUSD),
		u.ActiveMS, runID)
	if err != nil {
		return fmt.Errorf("adding usage to automation run %d: %w", runID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("adding usage to automation run %d: %w", runID, err)
	}
	if n == 0 {
		return fmt.Errorf("automation run %d: %w", runID, ErrAutomationRunNotFound)
	}
	return nil
}

// RunFinish is a run's terminal status.
type RunFinish struct {
	Status, ErrorKind, Error, Summary string
	// ActiveMS is added to the run's active_ms in the same transaction (the
	// active time the executor measured; pauses excluded).
	ActiveMS int64
	Now      time.Time
	// Card, on a finish that is not succeeded, is one system Inbox card
	// written in the finish's transaction, so it lands once with the end
	// or not at all (the connection_unavailable card, ask #2590). nil =
	// none. Without a key it is a feed output of the run; with one it must
	// lie in the reserved system namespace (SystemOutputKeyPrefix) and is a
	// living card, upserted on (automation, key) as a recipe's living card
	// is (insertAutomationOutputSQL), so a repeat of the same end keeps one
	// card.
	Card *AutomationOutput
	// Fence, when set, is asked once inside the finish's transaction, with
	// the write lock held and before any write: an error ends the finish
	// with nothing written and is returned wrapped (the always-on hub's
	// writer-lease fence, AOH spec §6.1). It must not touch the database.
	Fence func() error
}

// SystemOutputKeyPrefix starts the key of a system living card
// (RunFinish.Card). It is a control character, which a recipe's living key
// never holds (output.inbox and output.remove refuse one: checkOutputKey),
// so a recipe can neither collide with, overwrite nor remove such a card.
const SystemOutputKeyPrefix = "\x1f"

// RunCommit is what a succeeded run commits: the new state (nil = unchanged),
// its outputs in buffer order and the living keys output.remove deleted. A
// key is either written or removed in one commit, never both (the buffer
// already collapsed repeats of one key).
type RunCommit struct {
	StateJSON json.RawMessage
	Outputs   []AutomationOutput
	Removals  []string
}

// FinishAutomationRun ends a running or waiting run with f (else
// ErrRunNotActive) and, in the same transaction, closes its open steps,
// writes f.Card and commits c (f.Fence first refuses or lets it). A non-nil c is accepted only with Status == RunSucceeded (else
// ErrCommitOnFailure, nothing written). A run that started before the fresh
// start commits without its Inbox cards (dropClearedCardsTx). Outputs take the run's automation and
// run ids; a non-zero id that differs is refused, and any failed write rolls
// the whole finish back (the run stays active, state and outputs unchanged).
func (db *DB) FinishAutomationRun(runID int64, f RunFinish, c *RunCommit) error {
	if err := validateRunFinish(runID, f, c); err != nil {
		return invalidRunFinishError{err}
	}
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("finishing automation run %d: %w", runID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if f.Fence != nil {
		if err := f.Fence(); err != nil {
			return fmt.Errorf("finishing automation run %d: %w", runID, err)
		}
	}
	stamp := formatAutomationTime(f.Now)
	const active = `id = ? AND status IN ('running','waiting')`
	if err := closeOpenStepsTx(tx, f.Status, stamp, active, runID); err != nil {
		return err
	}
	var automationID int64
	var startedAt sql.NullString
	err = tx.QueryRow(`UPDATE automation_runs SET status = ?, error_kind = ?, error = ?, summary = ?,
		active_ms = active_ms + ?, waiting_reason = '', finished_at = ? WHERE `+active+` RETURNING automation_id, started_at`,
		f.Status, f.ErrorKind, f.Error, f.Summary, max(f.ActiveMS, 0), stamp, runID).Scan(&automationID, &startedAt)
	if errors.Is(err, sql.ErrNoRows) {
		if err := runExistsTx(tx, runID); err != nil {
			return err
		}
		return fmt.Errorf("automation run %d: %w", runID, ErrRunNotActive)
	}
	if err != nil {
		return fmt.Errorf("finishing automation run %d: %w", runID, err)
	}
	if f.Card != nil {
		c = &RunCommit{Outputs: []AutomationOutput{*f.Card}} // validateRunFinish: never with a commit
	} else if c, err = dropClearedCardsTx(tx, runID, startedAt, stamp, c); err != nil {
		return err
	}
	if c != nil {
		if err := commitRunTx(tx, automationID, runID, stamp, c); err != nil {
			return err
		}
	}
	if f.Card != nil && f.Card.OutputKey != "" {
		if err := reopenSystemCardTx(tx, automationID, runID, f.Card.OutputKey, startedAt, stamp); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("finishing automation run %d: %w", runID, err)
	}
	return nil
}

// clearedCardLine is the journal line of a run whose Inbox card the fresh
// start took.
const clearedCardLine = "The Inbox was cleared while this ran, so its card was not added"

// dropClearedCardsTx is c without its Inbox cards when the run started
// before the second the Inbox was cleared in (the fresh start,
// FreshStartMoment): such a card tells of the time before it. The
// journal gets one line. State, removals, reports and briefs stay, and c
// itself is not changed (the executor retries a refused finish with it). A
// run that started in that same second keeps its cards: the daemon starts
// automations right after the clearing (C140). It is read here, under the
// finish's write lock, so a clearing is wholly before it (the card is
// dropped) or wholly after it (the clearing deletes the card). The cards
// Watchtower itself writes about a run never pass here (C141).
func dropClearedCardsTx(tx *sql.Tx, runID int64, startedAt sql.NullString, stamp string, c *RunCommit) (*RunCommit, error) {
	isCard := func(o AutomationOutput) bool { return o.Kind == "inbox" }
	if c == nil || !slices.ContainsFunc(c.Outputs, isCard) {
		return c, nil
	}
	cleared, err := FreshStartMoment(context.Background(), tx)
	if err != nil {
		return nil, fmt.Errorf("finishing automation run %d: %w", runID, err)
	}
	var before bool
	if err := tx.QueryRow(`SELECT COALESCE(unixepoch(?) < ?, 0)`, startedAt, cleared).Scan(&before); err != nil {
		return nil, fmt.Errorf("finishing automation run %d: comparing its start with the fresh start: %w", runID, err)
	}
	if !before {
		return c, nil
	}
	if err := logRunLineTx(tx, runID, stamp, clearedCardLine); err != nil {
		return nil, fmt.Errorf("finishing automation run %d: journaling the cards not added: %w", runID, err)
	}
	kept := *c
	kept.Outputs = slices.DeleteFunc(slices.Clone(c.Outputs), isCard)
	return &kept, nil
}

// logRunLineTx appends a finished log step with line to run runID's journal.
func logRunLineTx(tx *sql.Tx, runID int64, stamp, line string) error {
	_, err := tx.Exec(`INSERT INTO automation_run_steps (run_id, seq, kind, name, args_json, status, started_at, finished_at)
		VALUES (?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM automation_run_steps WHERE run_id = ?), 'log', 'log', ?, 'ok', ?, ?)`,
		runID, runID, clipStepText(line), stamp, stamp)
	return err
}

// reopenSystemCardTx reopens the system living card key (RunFinish.Card,
// SystemOutputKeyPrefix) that the owner closed — Done or Dismiss — before
// the run started: done_at, dismissed_at and read_at are cleared and
// changed_at moves to the end (the feeds sort open cards by changed_at, so
// it comes back at the top), so a failure that comes back after the owner
// closed its card shows again, unread (Task 21 fix round 4; plan's "an Inbox item that offers the
// sign-in"). A card still open keeps its state (a repeat rewrites it in
// place: no flood), and one closed while the run was going stays closed:
// that close answered this failure. Only the system key path does this; a
// recipe's living card keeps insertAutomationOutputSQL's rule (a same-hash
// rewrite keeps done and dismissed). A run with no started_at (never the
// case for a running or waiting run) reopens nothing.
func reopenSystemCardTx(tx *sql.Tx, automationID, runID int64, key string, startedAt sql.NullString, now string) error {
	if !startedAt.Valid {
		return nil
	}
	if _, err := tx.Exec(`UPDATE automation_outputs SET done_at = NULL, dismissed_at = NULL, read_at = NULL, changed_at = ?
		WHERE automation_id = ? AND output_key = ?
		  AND (julianday(done_at) < julianday(?) OR julianday(dismissed_at) < julianday(?))`,
		now, automationID, key, startedAt.String, startedAt.String); err != nil {
		return fmt.Errorf("reopening system card %q of automation run %d: %w", key, runID, err)
	}
	return nil
}

// validateRunFinish refuses a finish before anything is written.
func validateRunFinish(runID int64, f RunFinish, c *RunCommit) error {
	if err := requireRunTime(f.Now, fmt.Sprintf("finishing automation run %d", runID)); err != nil {
		return err
	}
	if !terminalRunStatuses[f.Status] {
		return fmt.Errorf("finishing automation run %d: %q is not a terminal status", runID, f.Status)
	}
	if f.Card != nil {
		if f.Status == RunSucceeded || c != nil || (f.Card.OutputKey != "" && !strings.HasPrefix(f.Card.OutputKey, SystemOutputKeyPrefix)) {
			return fmt.Errorf("finishing automation run %d as %s: a card goes only with an unsuccessful end, as a feed output or under a system key", runID, f.Status)
		}
		if err := validateLivingCommit(runID, &RunCommit{Outputs: []AutomationOutput{*f.Card}}); err != nil {
			return err
		}
	}
	if c == nil {
		return nil
	}
	if f.Status != RunSucceeded {
		return fmt.Errorf("finishing automation run %d as %s: %w", runID, f.Status, ErrCommitOnFailure)
	}
	if c.StateJSON != nil && !json.Valid(c.StateJSON) {
		return fmt.Errorf("finishing automation run %d: state is not valid JSON", runID)
	}
	return validateLivingCommit(runID, c)
}

// validateLivingCommit refuses a malformed living part of a commit: a keyed
// output that is not an inbox card or has no content hash (its read state
// could never follow a change), an empty removal key, or a key both written
// and removed.
func validateLivingCommit(runID int64, c *RunCommit) error {
	removed := make(map[string]bool, len(c.Removals))
	for _, k := range c.Removals {
		if k == "" {
			return fmt.Errorf("finishing automation run %d: a removal has no key", runID)
		}
		removed[k] = true
	}
	for i, o := range c.Outputs {
		if o.OutputKey == "" {
			continue
		}
		switch {
		case o.Kind != "inbox":
			return fmt.Errorf("finishing automation run %d: output %d is a living %s; only inbox cards are living", runID, i, o.Kind)
		case o.ContentHash == "":
			return fmt.Errorf("finishing automation run %d: living output %d has no content hash", runID, i)
		case removed[o.OutputKey]:
			return fmt.Errorf("finishing automation run %d: living key %q is both written and removed", runID, o.OutputKey)
		}
	}
	return nil
}

func commitRunTx(tx *sql.Tx, automationID, runID int64, stamp string, c *RunCommit) error {
	if c.StateJSON != nil {
		if _, err := tx.Exec(`INSERT INTO automation_state (automation_id, state_json, run_id, updated_at)
			VALUES (?, ?, ?, ?) ON CONFLICT(automation_id) DO UPDATE SET
			state_json = excluded.state_json, run_id = excluded.run_id, updated_at = excluded.updated_at`,
			automationID, string(c.StateJSON), runID, stamp); err != nil {
			return fmt.Errorf("committing state of automation run %d: %w", runID, err)
		}
	}
	// Removals first: a key is never both removed and written in one commit
	// (validateLivingCommit), so the order between the two lists is free.
	for _, key := range c.Removals {
		if _, err := tx.Exec(`DELETE FROM automation_outputs WHERE automation_id = ? AND output_key = ?`,
			automationID, key); err != nil {
			return fmt.Errorf("removing living output %q of automation run %d: %w", key, runID, err)
		}
	}
	for i, o := range c.Outputs {
		if (o.AutomationID != 0 && o.AutomationID != automationID) || (o.RunID != 0 && o.RunID != runID) {
			return fmt.Errorf("committing output %d of automation run %d: belongs to automation %d run %d",
				i, runID, o.AutomationID, o.RunID)
		}
		priority := o.Priority
		if priority == "" {
			priority = "medium" // mirrors blocks.DefaultPriority (db cannot import blocks)
		}
		actions := o.Actions
		if actions == nil {
			actions = []InboxAction{}
		}
		actionsJSON, err := json.Marshal(actions)
		if err != nil {
			return fmt.Errorf("committing output %d of automation run %d: encoding actions: %w", i, runID, err)
		}
		folderID, err := resolveOutputFolderTx(tx, automationID, runID, stamp, o)
		if err != nil {
			return fmt.Errorf("committing output %d of automation run %d: %w", i, runID, err)
		}
		if _, err := tx.Exec(insertAutomationOutputSQL, automationID, runID, o.Kind, o.Title, o.Body, priority, stamp,
			o.Link, string(actionsJSON), o.BlocksJSON, nullRunText(o.OutputKey), o.ContentHash, stamp, stamp,
			folderID); err != nil {
			return fmt.Errorf("committing output %d of automation run %d: %w", i, runID, err)
		}
	}
	return nil
}

// insertAutomationOutputSQL writes one output. A feed output (NULL key)
// always inserts. A living output upserts on (automation_id, output_key): a
// new key inserts; an existing one keeps its id and created_at and takes the
// run, the content and written_at. Only a changed content_hash also moves
// changed_at and clears the read, done, dismissed and press state: a changed
// artifact is new to the owner, a same-hash rewrite is not (SET expressions
// read the row before the update). folder_id is always the new run's: the
// last run's choice wins, and NULL puts the artifact back on its route.
const insertAutomationOutputSQL = `INSERT INTO automation_outputs
	(automation_id, run_id, kind, title, body, priority, created_at, link, actions_json,
	 blocks_json, output_key, content_hash, written_at, changed_at, folder_id)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(automation_id, output_key) WHERE output_key IS NOT NULL DO UPDATE SET
	run_id = excluded.run_id, title = excluded.title, body = excluded.body, priority = excluded.priority,
	link = excluded.link, actions_json = excluded.actions_json, blocks_json = excluded.blocks_json,
	written_at = excluded.written_at, folder_id = excluded.folder_id,
	changed_at     = CASE WHEN content_hash = excluded.content_hash THEN changed_at ELSE excluded.changed_at END,
	read_at        = CASE WHEN content_hash = excluded.content_hash THEN read_at ELSE NULL END,
	done_at        = CASE WHEN content_hash = excluded.content_hash THEN done_at ELSE NULL END,
	dismissed_at   = CASE WHEN content_hash = excluded.content_hash THEN dismissed_at ELSE NULL END,
	pressed_action = CASE WHEN content_hash = excluded.content_hash THEN pressed_action ELSE NULL END,
	pressed_run_id = CASE WHEN content_hash = excluded.content_hash THEN pressed_run_id ELSE NULL END,
	pressed_at     = CASE WHEN content_hash = excluded.content_hash THEN pressed_at ELSE NULL END,
	content_hash = excluded.content_hash`

// liveDryRunSQL matches a dry run still inside its deadline: started_at +
// budget minutes (the run's snapshot, else the automation's) + a 1-minute
// grace is after now. Such a dry run belongs to a live CLI process
// (ExecuteInline), not to a previous daemon. The one argument is now.
const liveDryRunSQL = `trigger = 'dry_run' AND ` + inDeadlineSQL

// inDeadlineSQL matches a run whose started_at + budget minutes (the run's
// snapshot, else the automation's) + a 1-minute grace is after now. The one
// argument is now.
const inDeadlineSQL = `started_at IS NOT NULL
	AND julianday(started_at) + (COALESCE(NULLIF(budget_minutes, 0),
		(SELECT a.budget_minutes FROM automations a WHERE a.id = automation_runs.automation_id)) + 1) / 1440.0
	    > julianday(?)`

// interruptedRunSQL selects the runs a daemon start ends as interrupted:
// every running/waiting run except a live dry run (liveDryRunSQL). The one
// argument is now.
const interruptedRunSQL = `status IN ('running','waiting') AND NOT (` + liveDryRunSQL + `)`

// staleDryRunSQL selects the running/waiting dry runs past their deadline: the
// CLI process that claimed one was killed before it could finish the row. The
// one argument is now.
const staleDryRunSQL = `status IN ('running','waiting') AND trigger = 'dry_run' AND NOT (` + liveDryRunSQL + `)`

// slotAutomationSQL is Automation.RunsAtSlot() over automations a: its
// trigger is sync (a built-in at its slot, or a custom_tracks watch recipe).
// The two must agree (TestAutomation_RunsAtSlotMatchesSlotSQL).
const slotAutomationSQL = `a.trigger_kind = 'sync'`

// slotRunAutomationSQL is the automations whose runs the run sweeps treat
// as slot runs: every slot automation (slotAutomationSQL), plus a built-in
// whose row has no trigger. A reindex turns an owner copy that does not
// parse into such a row (an empty trigger_kind), possibly while a run it started
// at its slot or inline in a CLI (`briefing generate`) is still live; that
// run keeps the slot sweeps' rules (a live inline run is ended only past its
// deadline), never the executor start sweep's. The claim side is the trigger
// alone (RunsAtSlot): nothing runs a row with no trigger.
const slotRunAutomationSQL = slotAutomationSQL + ` OR (a.origin = 'builtin' AND a.trigger_kind = '')`

// slotRunSQL matches the runs of a slot automation (they run only at their
// slot, inline in the daemon's sync cycle or a CLI), slotRunAutomationSQL.
const slotRunSQL = `automation_id IN (SELECT a.id FROM automations a WHERE ` + slotRunAutomationSQL + `)`

// MarkInterruptedAutomationRuns is the owner-recipe executor's start sweep
// (AUTO-08): in one transaction it keeps every resumable waiting run
// (resumableRunSQL) for a resume — resume_pending = 1, status still waiting —
// and ends every other running/waiting run as failed with
// error_kind='interrupted', closing their open steps. It returns how many runs
// it ended. Queued runs are untouched, and so is a dry run still within its
// deadline (see liveDryRunSQL). A slot automation's runs (a built-in's or a
// watch recipe's, slotRunSQL) are never touched: the daemon sweeps them
// itself before its first slot (MarkInterruptedBuiltinRuns), so a retried
// executor sweep cannot end a slot run that is live.
func (db *DB) MarkInterruptedAutomationRuns(now time.Time) (int, error) {
	return db.endRunsInterruptedTx(now, interruptedRunSQL+` AND NOT (`+slotRunSQL+`) AND NOT (`+resumableRunSQL+`)`,
		"interrupted by a daemon restart", "marking interrupted automation runs", markResumableTx)
}

// interruptedBuiltinRunSQL selects the slot runs (a built-in's or a watch
// recipe's, slotRunSQL) a daemon start ends: every running/waiting slot run
// except one an inline CLI process may still hold — a dry run, or a running
// manual run (`briefing generate`), inside its deadline (inDeadlineSQL). A waiting run and a sync run are
// always ended. The one argument is now.
const interruptedBuiltinRunSQL = `status IN ('running','waiting') AND ` + slotRunSQL + `
	AND NOT ((trigger = 'dry_run' OR (trigger = 'manual' AND status = 'running')) AND ` + inDeadlineSQL + `)`

// MarkInterruptedBuiltinRuns is the daemon's start sweep of the slot
// automations' runs (the built-ins' and the watch recipes', slotRunSQL):
// every running/waiting slot run (a previous daemon's, or a CLI's that
// died) ends as failed with error_kind='interrupted' and its open steps
// closed. A dry run, and a running manual run (a CLI's inline run), still
// within its deadline are untouched (interruptedBuiltinRunSQL); the stale-run
// guard ends one past it (MarkStaleBuiltinRuns). It returns how many runs it
// ended.
func (db *DB) MarkInterruptedBuiltinRuns(now time.Time) (int, error) {
	return db.endRunsInterrupted(now, interruptedBuiltinRunSQL,
		"interrupted by a daemon restart", "marking interrupted built-in runs")
}

// staleBuiltinRunSQL selects the running slot runs (slotRunSQL) past their
// deadline (started_at + budget minutes + the 1-minute grace, as
// liveDryRunSQL) that never waited: the CLI process that ran one inline (`briefing generate`)
// was killed before it could finish the row. The deadline holds only for a
// run that never paused — a wait moves the meter's deadline by the pause —
// so a waiting run, one kept for a resume, one with a replay call pending,
// and one with any step that waited (an ask or session step, or a
// non-auto write step that went past proposed: a {wait} write) are never
// selected. The one argument is now.
const staleBuiltinRunSQL = `status = 'running' AND resume_pending = 0 AND ` + slotRunSQL + `
	AND started_at IS NOT NULL
	AND NOT EXISTS (SELECT 1 FROM automation_run_steps s WHERE s.run_id = automation_runs.id
		AND (s.kind IN ('ask','session') OR s.status = 'waiting' OR s.ask_id IS NOT NULL OR s.session_id IS NOT NULL
		     OR (s.action_id IS NOT NULL AND s.auto = 0 AND s.status != 'proposed')))
	AND NOT EXISTS (SELECT 1 FROM automation_run_replay r WHERE r.run_id = automation_runs.id AND r.pending = 1)
	AND julianday(started_at) + (COALESCE(NULLIF(budget_minutes, 0),
		(SELECT a.budget_minutes FROM automations a WHERE a.id = automation_runs.automation_id)) + 1) / 1440.0
	    <= julianday(?)`

// MarkStaleBuiltinRuns ends every running slot run (a built-in's or a watch
// recipe's, slotRunSQL) that never waited and is past its deadline
// (staleBuiltinRunSQL) as failed with error_kind='interrupted' and closes
// its open steps; it returns how many it ended. The slot runner calls it
// before each slot and Run Now: a run a killed CLI left running would
// otherwise hold its automation's one concurrency slot until the next daemon
// start.
func (db *DB) MarkStaleBuiltinRuns(now time.Time) (int, error) {
	if err := requireRunTime(now, "ending stale built-in runs"); err != nil {
		return 0, err
	}
	var found bool
	err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM automation_runs WHERE `+staleBuiltinRunSQL+`)`,
		formatAutomationTime(now)).Scan(&found)
	if err != nil {
		return 0, fmt.Errorf("ending stale built-in runs: %w", err)
	}
	if !found {
		return 0, nil
	}
	return db.endRunsInterrupted(now, staleBuiltinRunSQL, "the process running it stopped before it finished the run",
		"ending stale built-in runs")
}

// MarkStaleDryRuns ends every running/waiting dry run past its deadline as
// failed with error_kind='interrupted' and closes its open steps in the same
// transaction; it returns how many it ended. The daemon's executor calls it on
// every poll: a dry run's CLI process that was killed leaves its row running,
// where it would hold a concurrency slot until the next daemon start. A dry
// run still inside its deadline is untouched.
func (db *DB) MarkStaleDryRuns(now time.Time) (int, error) {
	// A read-only check first: this runs on every poll, and almost always
	// finds nothing, so no write transaction is opened for nothing.
	if err := requireRunTime(now, "ending stale automation dry runs"); err != nil {
		return 0, err
	}
	var found bool
	err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM automation_runs WHERE `+staleDryRunSQL+`)`,
		formatAutomationTime(now)).Scan(&found)
	if err != nil {
		return 0, fmt.Errorf("ending stale automation dry runs: %w", err)
	}
	if !found {
		return 0, nil
	}
	return db.endRunsInterrupted(now, staleDryRunSQL, "the dry run's process stopped before it finished the run",
		"ending stale automation dry runs")
}

// endRunsInterrupted ends the runs matching predicate (whose one argument is
// now) as failed/interrupted with errText.
func (db *DB) endRunsInterrupted(now time.Time, predicate, errText, what string) (int, error) {
	return db.endRunsInterruptedTx(now, predicate, errText, what, nil)
}

// endRunsInterruptedTx is endRunsInterrupted with first, when set, run first
// in the same transaction.
func (db *DB) endRunsInterruptedTx(now time.Time, predicate, errText, what string, first func(*sql.Tx) error) (int, error) {
	if err := requireRunTime(now, what); err != nil {
		return 0, err
	}
	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	if first != nil {
		if err := first(tx); err != nil {
			return 0, fmt.Errorf("%s: %w", what, err)
		}
	}
	stamp := formatAutomationTime(now)
	if err := closeOpenStepsTx(tx, RunFailed, stamp, predicate, stamp); err != nil {
		return 0, err
	}
	//nolint:gosec // G202: predicate is one of the package's constant run predicates; every value is a bound arg.
	res, err := tx.Exec(`UPDATE automation_runs SET status = 'failed', error_kind = 'interrupted',
		error = ?, waiting_reason = '', finished_at = ?
		WHERE `+predicate, errText, stamp, stamp)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	return int(n), nil
}

// AutomationRunStep is one row of automation_run_steps (one SDK call).
type AutomationRunStep struct {
	ID, RunID                  int64
	Seq                        int
	Kind, Name                 string
	ArgsJSON, ResultSummary    string
	Status                     string
	Auto                       bool
	Permission                 string
	ActionID, AskID, SessionID int64 // 0 = NULL
	InputTokens, OutputTokens  int64
	TokensEstimated            bool
	ReportedCostUSD            *float64
	DurationMS                 int64
	Error                      string
	StartedAt                  time.Time
	FinishedAt                 *time.Time
}

// StepFinish is a step's outcome (FinishAutomationRunStep) or, for
// MarkAutomationRunStep, only its non-zero ActionID/AskID/SessionID links and
// a non-empty ResultSummary.
// Permission (the entry that admitted the call, or the one it lacked) is
// written by FinishAutomationRunStep only when non-empty.
type StepFinish struct {
	Status, ResultSummary, Error string
	Permission                   string
	Auto                         bool
	ActionID, AskID, SessionID   int64
	InputTokens, OutputTokens    int64
	TokensEstimated              bool
	ReportedCostUSD              *float64
	DurationMS                   int64
	Now                          time.Time
	// Replay, when set, is the step's replay row (00146), written in the
	// same transaction as the step's mark or finish.
	Replay *AutomationRunReplay
}

// AppendAutomationRunStep inserts s with seq = the run's max seq + 1 (in one
// transaction) and returns its id. StartedAt must be set; clipping args and
// summaries is the journal's job.
func (db *DB) AppendAutomationRunStep(s AutomationRunStep) (int64, error) {
	if err := requireRunTime(s.StartedAt, fmt.Sprintf("appending a step to automation run %d", s.RunID)); err != nil {
		return 0, err
	}
	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("appending a step to automation run %d: %w", s.RunID, err)
	}
	defer func() { _ = tx.Rollback() }()
	var id int64
	err = tx.QueryRow(`INSERT INTO automation_run_steps
		(run_id, seq, kind, name, args_json, result_summary, status, auto, permission, action_id, ask_id, session_id,
		 input_tokens, output_tokens, tokens_estimated, reported_cost_usd, duration_ms, error, started_at, finished_at)
		VALUES (?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM automation_run_steps WHERE run_id = ?),
		        ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		s.RunID, s.RunID, s.Kind, s.Name, s.ArgsJSON, s.ResultSummary, s.Status, s.Auto, s.Permission,
		nullRunInt(s.ActionID), nullRunInt(s.AskID), nullRunInt(s.SessionID), s.InputTokens, s.OutputTokens,
		s.TokensEstimated, nullRunCost(s.ReportedCostUSD), s.DurationMS, s.Error, formatAutomationTime(s.StartedAt),
		nullAutomationTime(s.FinishedAt)).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("appending a %s step to automation run %d: %w", s.Kind, s.RunID, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("appending a step to automation run %d: %w", s.RunID, err)
	}
	return id, nil
}

// stepLinkSQL keeps a link column unless the new value is non-zero.
const stepLinkSQL = `action_id = CASE WHEN ? != 0 THEN ? ELSE action_id END,
	ask_id = CASE WHEN ? != 0 THEN ? ELSE ask_id END,
	session_id = CASE WHEN ? != 0 THEN ? ELSE session_id END`

// MarkAutomationRunStep is the one non-final step update (a step that waits):
// it writes status and only the non-zero link.ActionID/AskID/SessionID and a
// non-empty ResultSummary; finished_at stays NULL. A finished step →
// ErrStepFinished.
func (db *DB) MarkAutomationRunStep(id int64, status string, link StepFinish) error {
	return db.stepWriteTx(id, link.Replay, func(q stepExecer) (sql.Result, error) {
		res, err := q.Exec(`UPDATE automation_run_steps SET status = ?,
			result_summary = CASE WHEN ? != '' THEN ? ELSE result_summary END, `+stepLinkSQL+`
			WHERE id = ? AND finished_at IS NULL`, status, link.ResultSummary, link.ResultSummary,
			link.ActionID, link.ActionID, link.AskID, link.AskID, link.SessionID, link.SessionID, id)
		if err != nil {
			return nil, fmt.Errorf("marking automation run step %d: %w", id, err)
		}
		return res, nil
	})
}

// FinishAutomationRunStep closes step id with f (finished_at = f.Now); links
// are written only when non-zero. A finished step → ErrStepFinished.
func (db *DB) FinishAutomationRunStep(id int64, f StepFinish) error {
	if err := requireRunTime(f.Now, fmt.Sprintf("finishing automation run step %d", id)); err != nil {
		return err
	}
	return db.stepWriteTx(id, f.Replay, func(q stepExecer) (sql.Result, error) {
		res, err := q.Exec(`UPDATE automation_run_steps SET status = ?, result_summary = ?, error = ?, auto = ?,
			permission = CASE WHEN ? != '' THEN ? ELSE permission END,
			`+stepLinkSQL+`, input_tokens = ?, output_tokens = ?, tokens_estimated = ?, reported_cost_usd = ?,
			duration_ms = ?, finished_at = ?
			WHERE id = ? AND finished_at IS NULL`,
			f.Status, f.ResultSummary, f.Error, f.Auto, f.Permission, f.Permission,
			f.ActionID, f.ActionID, f.AskID, f.AskID, f.SessionID, f.SessionID,
			f.InputTokens, f.OutputTokens, f.TokensEstimated, nullRunCost(f.ReportedCostUSD), f.DurationMS,
			formatAutomationTime(f.Now), id)
		if err != nil {
			return nil, fmt.Errorf("finishing automation run step %d: %w", id, err)
		}
		return res, nil
	})
}

func requireOpenStep(db *DB, res sql.Result, id int64) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("automation run step %d: %w", id, err)
	}
	if n == 1 {
		return nil
	}
	var one int
	err = db.QueryRow(`SELECT 1 FROM automation_run_steps WHERE id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("automation run step %d: %w", id, ErrAutomationRunStepNotFound)
	}
	if err != nil {
		return fmt.Errorf("reading automation run step %d: %w", id, err)
	}
	return fmt.Errorf("automation run step %d: %w", id, ErrStepFinished)
}

// ListAutomationRunSteps returns the run's steps in seq order (never nil).
func (db *DB) ListAutomationRunSteps(runID int64) ([]AutomationRunStep, error) {
	return db.ListAutomationRunStepsLimit(runID, 0)
}

// ListAutomationRunStepsLimit is ListAutomationRunSteps cut in SQL to the
// first limit steps; limit ≤ 0 returns all of them.
func (db *DB) ListAutomationRunStepsLimit(runID int64, limit int) ([]AutomationRunStep, error) {
	q := `SELECT id, run_id, seq, kind, name, args_json, result_summary, status, auto, permission,
		action_id, ask_id, session_id, input_tokens, output_tokens, tokens_estimated, reported_cost_usd,
		duration_ms, error, started_at, finished_at
		FROM automation_run_steps WHERE run_id = ? ORDER BY seq`
	args := []any{runID}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("listing steps of automation run %d: %w", runID, err)
	}
	defer rows.Close()
	out := []AutomationRunStep{}
	for rows.Next() {
		var (
			s                    AutomationRunStep
			action, ask, session sql.NullInt64
			cost                 sql.NullFloat64
			started              string
			finished             sql.NullString
		)
		if err := rows.Scan(&s.ID, &s.RunID, &s.Seq, &s.Kind, &s.Name, &s.ArgsJSON, &s.ResultSummary, &s.Status,
			&s.Auto, &s.Permission, &action, &ask, &session, &s.InputTokens, &s.OutputTokens, &s.TokensEstimated,
			&cost, &s.DurationMS, &s.Error, &started, &finished); err != nil {
			return nil, fmt.Errorf("listing steps of automation run %d: %w", runID, err)
		}
		s.ActionID, s.AskID, s.SessionID = action.Int64, ask.Int64, session.Int64
		if cost.Valid {
			s.ReportedCostUSD = &cost.Float64
		}
		if s.StartedAt, err = time.Parse(automationTimeLayout, started); err != nil {
			return nil, fmt.Errorf("automation run step %d started_at %q: %w", s.ID, started, err)
		}
		if s.FinishedAt, err = parseAutomationTime(finished, "finished_at"); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing steps of automation run %d: %w", runID, err)
	}
	return out, nil
}

// GetAutomationState returns the automation's committed state, `{}` when none.
func (db *DB) GetAutomationState(automationID int64) (json.RawMessage, error) {
	var s string
	err := db.QueryRow(`SELECT state_json FROM automation_state WHERE automation_id = ?`, automationID).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return json.RawMessage(`{}`), nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading state of automation %d: %w", automationID, err)
	}
	return json.RawMessage(s), nil
}

// AutomationOutput is one row of automation_outputs.
type AutomationOutput struct {
	ID, AutomationID, RunID int64
	Kind, Title, Body       string
	Priority                string // '' stores medium
	CreatedAt               time.Time
	ReadAt, DismissedAt     *time.Time
	// Link is the card's source link ('' = none) and Actions its buttons
	// (00149); never nil when read back.
	Link    string
	Actions []InboxAction
	// DoneAt is the Desktop's Done; PressedAction/PressedRunID/PressedAt
	// record the one Reply press (`automations reply`): nil/0 until then.
	DoneAt        *time.Time
	PressedAction *int
	PressedRunID  int64
	PressedAt     *time.Time
	// BlocksJSON is the canonical block document ('' = none, the body is
	// markdown); OutputKey a living artifact's key ('' = feed); ContentHash
	// the card's content hash ('' on rows from before 00182). WrittenAt is
	// the last write, ChangedAt the last write that changed ContentHash (the
	// Inbox order); both read as CreatedAt when a writer left them NULL. On a
	// commit the run's finish time is used for both, whatever they hold.
	BlocksJSON, OutputKey, ContentHash string
	WrittenAt, ChangedAt               time.Time
	// FolderID is the recipe's explicit Inbox folder (00183); nil = the card
	// follows its automation's route, else the root (inbox_artifact_folders).
	// A commit writes it on insert and on a living upsert (the last run's
	// choice wins).
	FolderID *int64
	// FolderSlug is the folder output.inbox({folder}) named, buffered by the
	// run and resolved to FolderID inside the commit transaction (a slug no
	// folder takes leaves FolderID nil and journals a line). Never read back.
	FolderSlug string
}

// Inbox card action kinds (automation_outputs.actions_json).
const (
	InboxActionLink  = "link"
	InboxActionChat  = "chat"
	InboxActionAgent = "agent"
	InboxActionReply = "reply"
	// InboxActionTarget's press proposes create_target (Inbox builder A).
	InboxActionTarget = "target"
)

// InboxAction is one button of an Inbox card. Kind names the one payload
// field set: Open (link), Chat (chat), Agent (agent), Reply + Data (reply)
// or Target (target). The field order is the canonical JSON order that
// blocks.ActionHash hashes.
type InboxAction struct {
	Label   string             `json:"label"`
	Kind    string             `json:"kind"`
	Open    string             `json:"open,omitempty"`
	Chat    string             `json:"chat,omitempty"`
	Agent   *InboxAgentAction  `json:"agent,omitempty"`
	Reply   string             `json:"reply,omitempty"`
	Target  *InboxTargetAction `json:"target,omitempty"`
	Data    json.RawMessage    `json:"data,omitempty"`
	Primary bool               `json:"primary,omitempty"`
}

// InboxTargetAction is a target action's proposed task: its title, an
// optional intent and an optional parent target id (0 = top level).
type InboxTargetAction struct {
	Title  string `json:"title"`
	Intent string `json:"intent,omitempty"`
	Parent int64  `json:"parent,omitempty"`
}

// InboxAgentAction is an agent action's task and its optional workbench.
type InboxAgentAction struct {
	Task      string          `json:"task"`
	Workbench json.RawMessage `json:"workbench,omitempty"`
}

// ListAutomationOutputs returns up to limit outputs of kind (” = every
// kind), most recently changed first (a same-hash living rewrite does not
// move a card); limit ≤ 0 returns all of them. changed_at is set on every
// commit and backfilled by 00182, so it is ordered on directly (the
// (kind, changed_at) index applies).
func (db *DB) ListAutomationOutputs(kind string, limit int) ([]AutomationOutput, error) {
	q := `SELECT ` + automationOutputCols + `
		FROM automation_outputs WHERE (? = '' OR kind = ?) ORDER BY changed_at DESC, id DESC`
	args := []any{kind, kind}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("listing automation outputs: %w", err)
	}
	defer rows.Close()
	out := []AutomationOutput{}
	for rows.Next() {
		o, err := scanAutomationOutput(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing automation outputs: %w", err)
	}
	return out, nil
}

// ListAutomationOutputsForRun returns the first limit outputs a run wrote,
// oldest first (never nil); limit ≤ 0 returns all of them.
func (db *DB) ListAutomationOutputsForRun(runID int64, limit int) ([]AutomationOutput, error) {
	q := `SELECT ` + automationOutputCols + `
		FROM automation_outputs WHERE run_id = ? ORDER BY id`
	args := []any{runID}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("listing outputs of automation run %d: %w", runID, err)
	}
	defer rows.Close()
	out := []AutomationOutput{}
	for rows.Next() {
		o, err := scanAutomationOutput(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing outputs of automation run %d: %w", runID, err)
	}
	return out, nil
}

// GetAutomationOutput returns one output by id; a miss wraps
// ErrOutputNotFound.
func (db *DB) GetAutomationOutput(id int64) (*AutomationOutput, error) {
	rows, err := db.Query(`SELECT `+automationOutputCols+` FROM automation_outputs WHERE id = ?`, id)
	if err != nil {
		return nil, fmt.Errorf("reading automation output %d: %w", id, err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("reading automation output %d: %w", id, err)
		}
		return nil, fmt.Errorf("automation output %d: %w", id, ErrOutputNotFound)
	}
	o, err := scanAutomationOutput(rows)
	if err != nil {
		return nil, err
	}
	return &o, nil
}

// NamedAutomationOutput is an automation output with the name of the
// automation that wrote it (its slug when the recipe has no name).
type NamedAutomationOutput struct {
	AutomationOutput
	AutomationName string
}

// ListAutomationOutputsSince returns the newest limit outputs of kind created
// at or after since, newest first, each with its automation's name and its
// body cut to maxBodyChars characters, plus the count of every matching row
// (so a caller can say how many it left out). Outputs of a run that used Live
// Slack (live_slack = 1) are left out: they are that run's transcript and
// nothing reads them further (#1709 D14). Never nil.
func (db *DB) ListAutomationOutputsSince(kind string, since time.Time, limit, maxBodyChars int) ([]NamedAutomationOutput, int, error) {
	rows, err := db.Query(`SELECT o.id, o.automation_id, o.run_id, o.kind, o.title, substr(o.body, 1, ?), o.priority,
			o.created_at, o.read_at, o.dismissed_at, o.link, o.actions_json, o.done_at, o.pressed_action,
			o.pressed_run_id, o.pressed_at, o.blocks_json, o.output_key, o.content_hash,
			COALESCE(o.written_at, o.created_at), COALESCE(o.changed_at, o.created_at), o.folder_id,
			COALESCE(NULLIF(a.name, ''), a.slug), COUNT(*) OVER ()
		FROM automation_outputs o JOIN automations a ON a.id = o.automation_id
		WHERE o.kind = ? AND o.created_at >= ?
			AND NOT EXISTS (SELECT 1 FROM automation_runs r WHERE r.id = o.run_id AND r.live_slack = 1)
		ORDER BY o.created_at DESC, o.id DESC LIMIT ?`,
		maxBodyChars, kind, formatAutomationTime(since), limit)
	if err != nil {
		return nil, 0, fmt.Errorf("listing %s automation outputs since %s: %w", kind, formatAutomationTime(since), err)
	}
	defer rows.Close()
	out := []NamedAutomationOutput{}
	total := 0
	for rows.Next() {
		var n NamedAutomationOutput
		if n.AutomationOutput, err = scanAutomationOutput(rows, &n.AutomationName, &total); err != nil {
			return nil, 0, err
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("listing %s automation outputs: %w", kind, err)
	}
	return out, total, nil
}

const automationOutputCols = `id, automation_id, run_id, kind, title, body, priority, created_at, read_at, dismissed_at,
	link, actions_json, done_at, pressed_action, pressed_run_id, pressed_at, blocks_json, output_key, content_hash,
	COALESCE(written_at, created_at), COALESCE(changed_at, created_at), folder_id`

// scanAutomationOutput scans one automationOutputCols row; extra receives any
// columns the query selects after them.
func scanAutomationOutput(rows *sql.Rows, extra ...any) (AutomationOutput, error) {
	var (
		o                                AutomationOutput
		created, actions, written, chged string
		read, dismissed, done, prAt      sql.NullString
		key                              sql.NullString
		prAction, prRun, folder          sql.NullInt64
	)
	dest := append([]any{&o.ID, &o.AutomationID, &o.RunID, &o.Kind, &o.Title, &o.Body, &o.Priority, &created,
		&read, &dismissed, &o.Link, &actions, &done, &prAction, &prRun, &prAt, &o.BlocksJSON, &key, &o.ContentHash,
		&written, &chged, &folder}, extra...)
	if err := rows.Scan(dest...); err != nil {
		return o, fmt.Errorf("scanning automation output: %w", err)
	}
	o.OutputKey = key.String
	if folder.Valid {
		f := folder.Int64
		o.FolderID = &f
	}
	var err error
	if o.CreatedAt, err = time.Parse(automationTimeLayout, created); err != nil {
		return o, fmt.Errorf("automation output %d created_at %q: %w", o.ID, created, err)
	}
	if o.WrittenAt, err = time.Parse(automationTimeLayout, written); err != nil {
		return o, fmt.Errorf("automation output %d written_at %q: %w", o.ID, written, err)
	}
	if o.ChangedAt, err = time.Parse(automationTimeLayout, chged); err != nil {
		return o, fmt.Errorf("automation output %d changed_at %q: %w", o.ID, chged, err)
	}
	if o.ReadAt, err = parseAutomationTime(read, "read_at"); err != nil {
		return o, err
	}
	if o.DismissedAt, err = parseAutomationTime(dismissed, "dismissed_at"); err != nil {
		return o, err
	}
	if o.DoneAt, err = parseAutomationTime(done, "done_at"); err != nil {
		return o, err
	}
	if o.PressedAt, err = parseAutomationTime(prAt, "pressed_at"); err != nil {
		return o, err
	}
	if prAction.Valid {
		n := int(prAction.Int64)
		o.PressedAction = &n
	}
	o.PressedRunID = prRun.Int64
	if o.Actions, err = decodeInboxActions(actions); err != nil {
		return o, fmt.Errorf("automation output %d: %w", o.ID, err)
	}
	return o, nil
}
