package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/automations"
	"watchtower/internal/db"
)

// automationsTokenWindow is the "7-day tokens" window of `automations list`.
const automationsTokenWindow = 7 * 24 * time.Hour

// automationListItem is one row of `automations list --json`.
type automationListItem struct {
	ID                int64      `json:"id"`
	Slug              string     `json:"slug"`
	Scope             string     `json:"scope"`
	ProjectID         int64      `json:"project_id"`
	Name              string     `json:"name"`
	TriggerKind       string     `json:"trigger_kind"`
	TriggerSpec       string     `json:"trigger_spec"`
	Enabled           bool       `json:"enabled"`
	Runnable          bool       `json:"runnable"`
	NeedsConfirmation bool       `json:"needs_confirmation"`
	ParseError        string     `json:"parse_error"`
	NextRunAt         *time.Time `json:"next_run_at"`
	// DisabledReason / DisabledAt: the daemon turned it off by itself (#584).
	DisabledReason string     `json:"disabled_reason"`
	DisabledAt     *time.Time `json:"disabled_at"`
	LastStatus     string     `json:"last_status"`
	Tokens7d       int64      `json:"tokens_7d"`
	// Grants are the auto grants (P2); AutoPaused is true when any of them
	// is inactive because the recipe changed since it was granted.
	Grants     []automationGrantJSON `json:"grants"`
	AutoPaused bool                  `json:"auto_paused"`
	// Origin is "owner" or "builtin"; BuiltinID ("" for an owner row) and
	// Overridden (the built-in runs from the owner's edited copy) are a
	// built-in's.
	Origin     string `json:"origin"`
	BuiltinID  string `json:"builtin_id"`
	Overridden bool   `json:"overridden"`
	// TrackID is the track a watch recipe is bound to (0 when none).
	TrackID int `json:"track_id"`
	// PolicyBlocked is automationPolicyBlocked: "", "shell" or "mcp" (#608).
	PolicyBlocked string `json:"policy_blocked"`
}

func runAutomationsList(cmd *cobra.Command, _ []string) error {
	_, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	filter := db.AutomationFilter{}
	if autoFlags.Workbench != 0 {
		scope, _, err := workbenchScope(database, autoFlags.Workbench)
		if err != nil {
			return err
		}
		filter.Scope, filter.ProjectID = string(scope.Kind), scope.WorkbenchID
	}
	rows, err := database.ListAutomations(filter)
	if err != nil {
		return err
	}
	stats, err := database.AutomationRunStatsSince(time.Now().Add(-automationsTokenWindow))
	if err != nil {
		return err
	}
	ids := make([]int64, len(rows))
	for i := range rows {
		ids[i] = rows[i].ID
	}
	grants, err := database.ListAutomationToolGrantsFor(ids)
	if err != nil {
		return err
	}
	watchTracks, err := database.WatchTrackIDs()
	if err != nil {
		return err
	}
	lookup, err := automations.ConnectionLookup(database)
	if err != nil {
		return err
	}
	items := make([]automationListItem, 0, len(rows))
	for i := range rows {
		a := &rows[i]
		s := stats[a.ID]
		gj := newAutomationGrantsJSON(grants[a.ID])
		items = append(items, automationListItem{
			ID: a.ID, Slug: a.Slug, Scope: a.Scope, ProjectID: a.ProjectID, Name: a.Name,
			TriggerKind: a.TriggerKind, TriggerSpec: a.TriggerSpec, Enabled: a.Enabled, Runnable: a.Runnable(),
			NeedsConfirmation: automationNeedsConfirmation(a), ParseError: a.ParseError, NextRunAt: a.NextRunAt,
			DisabledReason: a.DisabledReason, DisabledAt: a.DisabledAt,
			LastStatus: s.LastStatus, Tokens7d: s.TokensSince, Grants: gj, AutoPaused: anyGrantPaused(gj),
			Origin: a.Origin, BuiltinID: a.BuiltinID, Overridden: a.Overridden, TrackID: watchTracks[a.ID],
			PolicyBlocked: automationPolicyBlocked(a, lookup),
		})
	}
	w := cmd.OutOrStdout()
	if autoFlags.JSON {
		return writeJSON(w, items)
	}
	printAutomationList(w, items)
	return nil
}

// automationListState is the one-word state `automations list` prints.
func automationListState(it automationListItem) string {
	switch {
	case it.ParseError != "":
		return "parse error"
	case it.NeedsConfirmation:
		return "needs your confirmation"
	case !it.Enabled:
		return "disabled"
	}
	return "runnable"
}

func printAutomationList(w io.Writer, items []automationListItem) {
	if len(items) == 0 {
		fmt.Fprintln(w, "No automations.")
		return
	}
	for _, it := range items {
		next := "-"
		if it.NextRunAt != nil {
			next = it.NextRunAt.Local().Format(time.DateTime)
		}
		paused := ""
		if it.AutoPaused {
			paused = ", auto paused"
		}
		fmt.Fprintf(w, "#%d %-24s %-9s %-24s next %s, last %s, %d tokens (7 days)%s\n",
			it.ID, it.Slug, it.TriggerKind, automationListState(it), next, orNone(it.LastStatus), it.Tokens7d, paused)
	}
}

func runAutomationsRuns(cmd *cobra.Command, args []string) error {
	id, err := parseAutomationID("automation id", args[0])
	if err != nil {
		return err
	}
	cfg, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	if _, err := database.GetAutomation(id); err != nil {
		return err
	}
	limit := autoFlags.Limit
	if limit <= 0 {
		limit = defaultAutomationsListLimit
	}
	runs, err := database.ListAutomationRuns(id, limit)
	if err != nil {
		return err
	}
	if hidden := rawHiddenFromAgent(cfg); len(hidden) > 0 {
		noteRawHidden(cmd, hideRunText(runs), hidden)
	}
	w := cmd.OutOrStdout()
	if autoFlags.JSON {
		return writeJSON(w, newAutomationRunsJSON(runs))
	}
	if len(runs) == 0 {
		fmt.Fprintln(w, "No runs.")
		return nil
	}
	for _, r := range runs {
		fmt.Fprintf(w, "run #%d %-9s %-16s %d tokens queued %s", r.ID, r.Trigger, r.Status,
			r.InputTokens+r.OutputTokens, r.QueuedAt.Local().Format(time.DateTime))
		if r.Error != "" {
			fmt.Fprintf(w, " — %s: %s", r.ErrorKind, r.Error)
		} else if r.Summary != "" {
			fmt.Fprintf(w, " — %s", r.Summary)
		}
		fmt.Fprintln(w)
	}
	return nil
}

func runAutomationsSteps(cmd *cobra.Command, args []string) error {
	runID, err := parseAutomationID("run id", args[0])
	if err != nil {
		return err
	}
	cfg, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	if _, err := database.GetAutomationRun(runID); err != nil {
		return err
	}
	steps, err := database.ListAutomationRunSteps(runID)
	if err != nil {
		return err
	}
	if hidden := rawHiddenFromAgent(cfg); len(hidden) > 0 {
		noteRawHidden(cmd, hideStepText(steps, buildAutomationRegistry(cfg, database)), hidden)
	}
	if autoFlags.JSON {
		return writeJSON(cmd.OutOrStdout(), newAutomationStepsJSON(steps))
	}
	printAutomationSteps(cmd, steps)
	return nil
}

func printAutomationSteps(cmd *cobra.Command, steps []db.AutomationRunStep) {
	w := cmd.OutOrStdout()
	if len(steps) == 0 {
		fmt.Fprintln(w, "No steps.")
		return
	}
	for _, s := range steps {
		fmt.Fprintf(w, "%3d. %s %s [%s]", s.Seq, s.Kind, s.Name, s.Status)
		if s.Error != "" {
			fmt.Fprintf(w, " — %s", s.Error)
		} else if s.ResultSummary != "" {
			fmt.Fprintf(w, " — %s", automations.ShownStepResult(s))
		}
		fmt.Fprintln(w)
	}
}

func runAutomationsOutputs(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	if err := refuseRawForAgent(cfg); err != nil {
		return err
	}
	limit := autoFlags.Limit
	if limit <= 0 {
		limit = defaultAutomationsListLimit
	}
	outs, err := database.ListAutomationOutputs(autoFlags.Kind, limit)
	if err != nil {
		return err
	}
	w := cmd.OutOrStdout()
	if autoFlags.JSON {
		return writeJSON(w, newAutomationOutputsJSON(outs))
	}
	if len(outs) == 0 {
		fmt.Fprintln(w, "No outputs.")
		return nil
	}
	for _, o := range outs {
		fmt.Fprintf(w, "#%d [%s] automation %d run %d %s: %s\n", o.ID, o.Kind, o.AutomationID, o.RunID,
			o.ChangedAt.Local().Format(time.DateTime), o.Title)
	}
	return nil
}

// automationRunJSON is one row of `runs --json`. recipe_snapshot and
// event_json are left out (recipe_hash names the snapshot); the Desktop
// reads those from the database.
type automationRunJSON struct {
	ID              int64      `json:"id"`
	AutomationID    int64      `json:"automation_id"`
	Trigger         string     `json:"trigger"`
	ScheduledFor    *time.Time `json:"scheduled_for"`
	EventCycle      string     `json:"event_cycle"`
	RerunOf         int64      `json:"rerun_of"`
	Status          string     `json:"status"`
	WaitingReason   string     `json:"waiting_reason"`
	RecipeHash      string     `json:"recipe_hash"`
	BudgetTokens    int        `json:"budget_tokens"`
	BudgetMinutes   int        `json:"budget_minutes"`
	InputTokens     int64      `json:"input_tokens"`
	OutputTokens    int64      `json:"output_tokens"`
	TokensEstimated bool       `json:"tokens_estimated"`
	ReportedCostUSD *float64   `json:"reported_cost_usd"`
	ActiveMS        int64      `json:"active_ms"`
	Error           string     `json:"error"`
	ErrorKind       string     `json:"error_kind"`
	Summary         string     `json:"summary"`
	QueuedAt        time.Time  `json:"queued_at"`
	StartedAt       *time.Time `json:"started_at"`
	FinishedAt      *time.Time `json:"finished_at"`
	// Input is the start form's values the run was queued with
	// (input_json), null when none were given.
	Input json.RawMessage `json:"input"`
}

func newAutomationRunsJSON(runs []db.AutomationRun) []automationRunJSON {
	out := make([]automationRunJSON, 0, len(runs))
	for _, r := range runs {
		var input json.RawMessage
		if r.InputJSON != nil {
			input = json.RawMessage(*r.InputJSON)
		}
		out = append(out, automationRunJSON{
			ID: r.ID, AutomationID: r.AutomationID, Trigger: r.Trigger, ScheduledFor: r.ScheduledFor,
			EventCycle: r.EventCycle, RerunOf: r.RerunOf, Status: r.Status, WaitingReason: r.WaitingReason,
			RecipeHash: r.RecipeHash, BudgetTokens: r.BudgetTokens, BudgetMinutes: r.BudgetMinutes,
			InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, TokensEstimated: r.TokensEstimated,
			ReportedCostUSD: r.ReportedCostUSD, ActiveMS: r.ActiveMS, Error: r.Error, ErrorKind: r.ErrorKind,
			Summary: r.Summary, QueuedAt: r.QueuedAt, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
			Input: input,
		})
	}
	return out
}

// automationStepJSON is one row of `steps --json`.
type automationStepJSON struct {
	ID              int64      `json:"id"`
	RunID           int64      `json:"run_id"`
	Seq             int        `json:"seq"`
	Kind            string     `json:"kind"`
	Name            string     `json:"name"`
	ArgsJSON        string     `json:"args_json"`
	ResultSummary   string     `json:"result_summary"`
	Status          string     `json:"status"`
	Auto            bool       `json:"auto"`
	Permission      string     `json:"permission"`
	ActionID        int64      `json:"action_id"`
	AskID           int64      `json:"ask_id"`
	SessionID       int64      `json:"session_id"`
	InputTokens     int64      `json:"input_tokens"`
	OutputTokens    int64      `json:"output_tokens"`
	TokensEstimated bool       `json:"tokens_estimated"`
	ReportedCostUSD *float64   `json:"reported_cost_usd"`
	DurationMS      int64      `json:"duration_ms"`
	Error           string     `json:"error"`
	StartedAt       time.Time  `json:"started_at"`
	FinishedAt      *time.Time `json:"finished_at"`
}

func newAutomationStepsJSON(steps []db.AutomationRunStep) []automationStepJSON {
	out := make([]automationStepJSON, 0, len(steps))
	for _, s := range steps {
		out = append(out, automationStepJSON{
			ID: s.ID, RunID: s.RunID, Seq: s.Seq, Kind: s.Kind, Name: s.Name, ArgsJSON: s.ArgsJSON,
			ResultSummary: automations.ShownStepResult(s), Status: s.Status, Auto: s.Auto, Permission: s.Permission,
			ActionID: s.ActionID, AskID: s.AskID, SessionID: s.SessionID, InputTokens: s.InputTokens,
			OutputTokens: s.OutputTokens, TokensEstimated: s.TokensEstimated, ReportedCostUSD: s.ReportedCostUSD,
			DurationMS: s.DurationMS, Error: s.Error, StartedAt: s.StartedAt, FinishedAt: s.FinishedAt,
		})
	}
	return out
}

// automationOutputJSON is one row of `outputs --json`. Actions is never
// null; Press is null until the card's one Reply press.
type automationOutputJSON struct {
	ID           int64                `json:"id"`
	AutomationID int64                `json:"automation_id"`
	RunID        int64                `json:"run_id"`
	Kind         string               `json:"kind"`
	Title        string               `json:"title"`
	Body         string               `json:"body"`
	Priority     string               `json:"priority"`
	CreatedAt    time.Time            `json:"created_at"`
	ReadAt       *time.Time           `json:"read_at"`
	DismissedAt  *time.Time           `json:"dismissed_at"`
	Link         string               `json:"link"`
	Actions      []db.InboxAction     `json:"actions"`
	DoneAt       *time.Time           `json:"done_at"`
	Press        *automationPressJSON `json:"press"`
}

// automationPressJSON is a card's Reply press; RunID is null once the run it
// queued was deleted.
type automationPressJSON struct {
	Action    int       `json:"action"`
	RunID     *int64    `json:"run_id"`
	PressedAt time.Time `json:"pressed_at"`
}

func newAutomationOutputsJSON(outs []db.AutomationOutput) []automationOutputJSON {
	out := make([]automationOutputJSON, 0, len(outs))
	for _, o := range outs {
		actions := o.Actions
		if actions == nil {
			actions = []db.InboxAction{}
		}
		out = append(out, automationOutputJSON{
			ID: o.ID, AutomationID: o.AutomationID, RunID: o.RunID, Kind: o.Kind, Title: o.Title, Body: o.Body,
			Priority: o.Priority, CreatedAt: o.CreatedAt, ReadAt: o.ReadAt, DismissedAt: o.DismissedAt,
			Link: o.Link, Actions: actions, DoneAt: o.DoneAt, Press: newAutomationPressJSON(o),
		})
	}
	return out
}

func newAutomationPressJSON(o db.AutomationOutput) *automationPressJSON {
	if o.PressedAt == nil || o.PressedAction == nil {
		return nil
	}
	p := &automationPressJSON{Action: *o.PressedAction, PressedAt: *o.PressedAt}
	if o.PressedRunID != 0 {
		runID := o.PressedRunID
		p.RunID = &runID
	}
	return p
}
