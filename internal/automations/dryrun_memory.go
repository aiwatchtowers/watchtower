package automations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"watchtower/internal/db"
)

// DryRunOptions tunes DryRunInMemory.
type DryRunOptions struct {
	// Budget bounds the dry run; a zero field takes the recipe's value (and
	// the recipe default when that is zero too).
	Budget Budget
	// Modules builds the SDK; nil = DefaultModules.
	Modules func(Backends) []Module
	// CapturePrompts, when set, is told each primitive call's prompt
	// (track.scan: its instruction); the call then returns {status:
	// "dry_run"} as in any dry run.
	CapturePrompts func(primitive, prompt string)
	// StopAtModelCalls stops the dry run at its first llm, agent, mcp,
	// shell, session or ask call: status DryRunStopped, error ModelCallStop.
	StopAtModelCalls bool
	// ConversationID is the chat conversation the dry run serves; its reads
	// spend that conversation's read budget (Env.ConversationID).
	ConversationID int64
	// Input is the start form's values as JSON (the CLI's --input): checked
	// by ValidateInput against the recipe's form, defaults filled in, a
	// refusal the call's error (values for a recipe without a form
	// included). nil = the form's defaults, with no required check (a
	// draft's dry run is not a run).
	Input json.RawMessage
}

// ModelCallStop is why a StopAtModelCalls dry run stopped: the recipe makes
// a model call before its primitive, so its prompt cannot be captured.
const ModelCallStop = "this recipe calls the model before its primitive"

// modelCallKinds are the step kinds a StopAtModelCalls dry run stops at: a
// model call (llm, not a primitive's llm step) or a call that can lead to
// one (agent, mcp, shell, session, ask).
var modelCallKinds = []string{StepKindLLM, StepKindAgent, StepKindMCP, StepKindShell, StepKindSession, StepKindAsk}

// stopsAtModelCall reports whether a StopAtModelCalls dry run stops at the
// call of kind and name.
func (e *Env) stopsAtModelCall(kind, name string) bool {
	return e.stopAtModelCalls && slices.Contains(modelCallKinds, kind) &&
		(kind != StepKindLLM || !slices.Contains(sdkPrimitiveNames, name))
}

// DryRunStopped is DryRunReport.Status when a draft stopped at a call a
// draft never makes (mcp(), ask #326); Error says why. Not a failure: the
// steps before it ran as usual.
const DryRunStopped = "stopped"

// InMemoryDraft reports whether e is DryRunInMemory's run (draft_automation:
// a chat-written, unconfirmed script with the synthetic run ID 0), where
// agent() and mcp() call nothing.
func (e *Env) InMemoryDraft() bool {
	return e.DryRun && e.Run != nil && e.Run.ID == 0
}

// DryRunReport is what a dry run in memory did.
type DryRunReport struct {
	Steps                     []db.AutomationRunStep
	Outputs                   []db.AutomationOutput // the would-be outputs, never committed
	InputTokens, OutputTokens int64
	Estimated                 bool
	// Status is the terminal status the run would have had (succeeded,
	// failed, budget_exceeded, timed_out, cancelled), or DryRunStopped;
	// Error its message.
	Status, Error string
}

// InputError is DryRunInMemory's refusal of DryRunOptions.Input: Err is
// ValidateInput's error, and the message is its own, worded as `automations
// run` words the same refusal.
type InputError struct{ Err error }

func (e *InputError) Error() string { return e.Err.Error() }

func (e *InputError) Unwrap() error { return e.Err }

// DryRunInMemory dry-runs r without writing any row (P3's draft_automation,
// AGENT-06): a memory journal, a synthetic run with ID 0, no Waiter (a
// wait-capable call answers dry_run before it would wait) and a commit buffer
// that starts empty and is never committed. Backends.DB is touched only by
// AllowTool's read-only lookups. The error is for an unusable request (no
// recipe, a manifest that does not parse, or start-form values the form
// refuses — an *InputError carrying ValidateInput's message as is); how the
// script ended is in the report.
func DryRunInMemory(ctx context.Context, b Backends, r *Recipe, opts DryRunOptions) (*DryRunReport, error) {
	if r == nil {
		return nil, errors.New("dry run in memory: no recipe")
	}
	m, err := ParseManifest(r.Permissions, r.Outputs, r.Scope)
	if err != nil {
		return nil, fmt.Errorf("dry run in memory: %w", err)
	}
	clock := b.Clock
	if clock == nil {
		clock = RealClock{}
	}
	modules := opts.Modules
	if modules == nil {
		modules = DefaultModules
	}
	input := inputDefaults(r.Inputs)
	if opts.Input != nil {
		if input, err = ValidateInput(r.Inputs, opts.Input); err != nil {
			return nil, &InputError{Err: err}
		}
	}
	env := &Env{
		Ctx: ctx, Run: &db.AutomationRun{ID: 0, Trigger: db.TriggerDryRun}, Recipe: r, Manifest: m, DryRun: true,
		Journal:        NewMemoryJournal().UseClock(clock),
		Meter:          NewMeter(dryRunBudget(opts.Budget, r.Budget), clock),
		Buffer:         NewCommitBuffer(nil),
		Trigger:        TriggerInfo{Kind: db.TriggerDryRun, DryRun: true, Input: input},
		ConversationID: opts.ConversationID,
		capturePrompt:  opts.CapturePrompts, stopAtModelCalls: opts.StopAtModelCalls,
	}
	sb, runErr := NewSandbox(env, modules(b))
	if runErr == nil {
		_, runErr = sb.Run()
	}
	totals := env.Journal.Totals()
	rep := &DryRunReport{
		Steps: env.Journal.Steps(), Outputs: env.Buffer.Outputs(),
		InputTokens: totals.InputTokens, OutputTokens: totals.OutputTokens, Estimated: totals.Estimated,
		Status: db.RunSucceeded,
	}
	var ri *RunInterrupted
	switch {
	case errors.As(runErr, &ri) && ri.Reason == InterruptDraftStop:
		rep.Status, rep.Error = DryRunStopped, MCPDraftStop
	case errors.As(runErr, &ri) && ri.Reason == InterruptModelCallStop:
		rep.Status, rep.Error = DryRunStopped, ModelCallStop
	case runErr != nil:
		end := classifyRunError(runErr)
		rep.Status, rep.Error = end.status, end.msg
	}
	return rep, nil
}

// dryRunBudget fills opts' zero fields from the recipe, then the defaults.
func dryRunBudget(opts, recipe Budget) Budget {
	b := opts
	if b.Tokens <= 0 {
		b.Tokens = recipe.Tokens
	}
	if b.Tokens <= 0 {
		b.Tokens = DefaultBudgetTokens
	}
	if b.Minutes <= 0 {
		b.Minutes = recipe.Minutes
	}
	if b.Minutes <= 0 {
		b.Minutes = DefaultBudgetMinutes
	}
	return b
}
