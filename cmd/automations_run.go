package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/automations"
	"watchtower/internal/automations/builtin"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/inboxfeed"
)

// automationsDryRunGenerator is the generator a CLI dry run's llm() calls
// use — the bounded CLI generator (H8 wall-clock cap). Tests swap it.
var automationsDryRunGenerator = func(cfg *config.Config) digest.Generator {
	return cliBoundedGenerator(cfg)
}

// automationsBeforeDryRunClaim runs between a dry run's gate and its claim;
// tests use it to change the recipe in that window.
var automationsBeforeDryRunClaim = func() {}

// dryRunUnconfirmedHint ends the refusal of a dry run of an unconfirmed
// recipe under an AI agent's markers (spec §20.1 D16, ask #271).
const dryRunUnconfirmedHint = "only the owner can dry-run a recipe that is not confirmed yet; use Dry run on its card in Automations"

// runJSON is `run --json` — the pinned key set of plan Task 12.
type runJSON struct {
	RunID         int64 `json:"run_id"`
	Coalesced     bool  `json:"coalesced"`
	DaemonRunning bool  `json:"daemon_running"`
	// AtNextSync: a built-in's run, which the daemon runs at its slot in the
	// next sync cycle (present only then).
	AtNextSync bool `json:"at_next_sync,omitempty"`
}

// dryRunJSON is `dry-run --json` — the pinned key set of plan Task 12; the
// Desktop reads the steps from the database by run_id.
type dryRunJSON struct {
	RunID        int64  `json:"run_id"`
	Status       string `json:"status"`
	Error        string `json:"error"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
}

// notRunnableReason says why a is not runnable ("" when it is).
func notRunnableReason(a *db.Automation) string {
	switch {
	case a.ParseError != "":
		return "its recipe does not parse: " + a.ParseError
	case a.RemovedAt != nil:
		return "its recipe file is gone"
	case !automationConfirmed(a):
		return "it needs your confirmation (Automations, or `watchtower automations confirm`)"
	case !a.Enabled:
		return "it is disabled (the owner enables it with `watchtower automations enable` outside an agent)"
	}
	return ""
}

// runAutomationsRun only queues a run (AUTO-09) and wakes the daemon; the
// daemon's executor runs it. A button automation's run is trigger='button',
// any other (and every --rerun-of) trigger='manual' (spec §7.1).
func runAutomationsRun(cmd *cobra.Command, args []string) error {
	id, err := parseAutomationID("automation id", args[0])
	if err != nil {
		return err
	}
	cfg, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	a, err := database.GetAutomation(id)
	if err != nil {
		return err
	}
	q, err := queueRun(cfg, database, a, autoFlags.Since, autoFlags.RerunOf, inputFlag(cmd))
	if err != nil {
		return err
	}
	if q.slot {
		return reportQueuedSlotRun(cmd, cfg, q.runID, q.coalesced)
	}
	return reportQueuedPollRun(cmd, cfg, q.runID, q.coalesced)
}

// queuedRun is what one `automations run` queued: its run, whether a run
// already queued took it, and whether it runs at a slot of the daemon's next
// sync (a built-in's with a slot, a watch's) rather than at the executor's
// poll.
type queuedRun struct {
	runID     int64
	coalesced bool
	slot      bool
}

// queueRun queues a run of a now (AUTO-09: it only queues), as `automations
// run` does, without reporting it: a built-in through queueBuiltinRun's
// checks, a watch recipe through queueWatchRun's, any other recipe while it
// is runnable. A refusal before anything is queued is a
// *inboxfeed.CannotRunError, whose text is the CLI's message (inbox.act's
// Run Now refuses with it). input is the start form's values as JSON (nil =
// not given): checked by automations.ValidateInput and stored normalised —
// defaults filled — on every run of a recipe with a form (such a run is
// never coalesced, D5); a rerun without input copies the rerun run's values
// (D8). A required field nothing fills is refused with a CannotRunError
// that wraps the *automations.MissingInputError (D12).
func queueRun(cfg *config.Config, database *db.DB, a *db.Automation, since string, rerunOf int64, input json.RawMessage) (queuedRun, error) {
	if err := aohRecipeRefusal(a); err != nil {
		return queuedRun{}, cannotRun(err)
	}
	if a.IsBuiltin() {
		if since != "" {
			return queuedRun{}, cannotRun(errors.New(msgSinceOnlyForWatch))
		}
		if input != nil {
			return queuedRun{}, cannotRun(noStartForm(a))
		}
		return queueBuiltinRun(cfg, database, a, rerunOf)
	}
	if isWatchRecipe(a) {
		if input != nil {
			return queuedRun{}, cannotRun(errors.New(automations.MsgWatchTakesNoInput))
		}
		return queueWatchRun(cfg, database, a, since, rerunOf)
	}
	if since != "" {
		return queuedRun{}, cannotRun(errors.New(msgSinceOnlyForWatch))
	}
	if reason := notRunnableReason(a); reason != "" {
		return queuedRun{}, cannotRun(fmt.Errorf("automation %d cannot run: %s", a.ID, reason))
	}
	trigger, prev, err := runTrigger(database, a, rerunOf)
	if err != nil {
		return queuedRun{}, cannotRun(err)
	}
	inputJSON, err := runInput(a, input, prev)
	if err != nil {
		return queuedRun{}, cannotRun(err)
	}
	runID, coalesced, err := database.EnqueueAutomationRun(db.EnqueueRequest{
		AutomationID: a.ID, Trigger: trigger, RerunOf: rerunOf, Now: time.Now(), InputJSON: inputJSON,
	})
	if err != nil {
		return queuedRun{}, err
	}
	return queuedRun{runID: runID, coalesced: coalesced}, nil
}

// cannotRun marks err as queueRun's refusal: nothing was queued.
func cannotRun(err error) error { return &inboxfeed.CannotRunError{Reason: err.Error(), Err: err} }

// noStartForm refuses start-form values for a, which has no form.
func noStartForm(a *db.Automation) error { return fmt.Errorf("%s has no start form", a.Name) }

// inputFlag is cmd's --input: nil when the flag was not given (an empty
// value is given, and refused as not a JSON object).
func inputFlag(cmd *cobra.Command) json.RawMessage {
	if !cmd.Flags().Changed(inputFlagName) {
		return nil
	}
	return json.RawMessage(autoFlags.Input)
}

// runInput is the input_json a run of a is queued with: nil for a recipe
// without a form (a rerun of a run that had values included — the form was
// dropped since); otherwise input, or without it the values of prev (the
// run reruns, nil for none), validated and normalised. Copied values the
// form no longer takes are refused with "the start form changed since run
// <R>; pass --input" (D15); a required field nothing fills with
// "<name> needs its start form: <label>", wrapping the
// *automations.MissingInputError.
func runInput(a *db.Automation, input json.RawMessage, prev *db.AutomationRun) (*string, error) {
	schema, err := automations.ParseInputsJSON(a.InputsJSON)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", a.Name, err)
	}
	if len(schema) == 0 {
		if input != nil {
			return nil, noStartForm(a)
		}
		return nil, nil
	}
	copied := input == nil && prev != nil && prev.InputJSON != nil
	if copied {
		input = json.RawMessage(*prev.InputJSON)
	}
	values, err := automations.ValidateInput(schema, input)
	var missing *automations.MissingInputError
	switch {
	case err != nil && copied:
		return nil, fmt.Errorf("the start form changed since run %d; pass --input", prev.ID)
	case errors.As(err, &missing):
		return nil, fmt.Errorf("%s %w", a.Name, err)
	case err != nil:
		return nil, err
	}
	s := automations.InputValuesJSON(values)
	return &s, nil
}

// reportQueuedPollRun wakes the executor (wakeAutomations, SIGUSR2) for a
// run its poll takes — an owner recipe's, or a built-in's with no slot
// (Needs approval) — and reports it. The run is queued whatever the wake
// did; a failed wake is a note.
func reportQueuedPollRun(cmd *cobra.Command, cfg *config.Config, runID int64, coalesced bool) error {
	out := runJSON{RunID: runID, Coalesced: coalesced}
	var wakeErr error
	out.DaemonRunning, wakeErr = wakeAutomations(cfg)
	note, _ := wakeNote(out.DaemonRunning, wakeErr, daemonNotRunningNote)
	w := cmd.OutOrStdout()
	if autoFlags.JSON {
		if note != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), note)
		}
		return writeJSON(w, out)
	}
	if coalesced {
		fmt.Fprintf(w, "Run #%d was already queued.\n", runID)
	} else {
		fmt.Fprintf(w, "Queued run #%d.\n", runID)
	}
	if note != "" {
		fmt.Fprintln(w, note)
	}
	return nil
}

// runTrigger is the trigger of a CLI run of a (spec §7.1) and the run it
// reruns (nil for none): a rerun of one of its own runs is 'manual';
// otherwise a button automation's run is 'button' and any other's 'manual'.
func runTrigger(database *db.DB, a *db.Automation, rerunOf int64) (string, *db.AutomationRun, error) {
	if rerunOf == 0 {
		if a.TriggerKind == string(automations.TriggerButton) {
			return db.TriggerButton, nil, nil
		}
		return db.TriggerManual, nil, nil
	}
	prev, err := database.GetAutomationRun(rerunOf)
	if err != nil {
		return "", nil, fmt.Errorf("--rerun-of: %w", err)
	}
	if prev.AutomationID != a.ID {
		return "", nil, fmt.Errorf("--rerun-of: run %d belongs to automation %d, not %d", rerunOf, prev.AutomationID, a.ID)
	}
	return db.TriggerManual, prev, nil
}

// runAutomationsDryRun executes a dry run in this process (spec §10): the run
// row is trigger='dry_run', writes are journalled as dry_run, state and
// outputs are never committed, real llm tokens count. A dry run is exempt
// from the confirmation gate because it writes nothing (AUTO-12), but a dry
// run of an unconfirmed recipe is the owner's alone (D16, ask #271): under
// any AGENT-07 marker it is refused before a run row exists, so an agent
// cannot read data through a manifest the owner never confirmed.
func runAutomationsDryRun(cmd *cobra.Command, args []string) error {
	if (len(args) == 1) == (autoFlags.File != "") {
		return errors.New("pass an automation id or --file F (one of them)")
	}
	cfg, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	a, err := dryRunTarget(cmd.Context(), cfg, database, args)
	if err != nil {
		return err
	}
	if err := aohRecipeRefusal(a); err != nil {
		return err
	}
	// Under an agent marker an unconfirmed recipe is refused first (D16);
	// then the values are checked (a pure check), so bad input never
	// costs the owner a confirmation.
	unconfirmed := !automationConfirmed(a)
	if unconfirmed {
		if err := refuseUnderAgent("dry-run a recipe that is not confirmed yet"); err != nil {
			return fmt.Errorf("%w; %s", err, dryRunUnconfirmedHint)
		}
	}
	input := inputFlag(cmd)
	if input != nil && isWatchRecipe(a) {
		return errors.New(automations.MsgWatchTakesNoInput)
	}
	inputJSON, err := runInput(a, input, nil)
	if err != nil {
		return err
	}
	if unconfirmed {
		if err := confirmWithOwner("dry-run a recipe that is not confirmed yet", recipeConfirmDetail(a)); err != nil {
			return fmt.Errorf("%w; %s", err, dryRunUnconfirmedHint)
		}
	}
	runID, _, err := database.EnqueueAutomationRun(db.EnqueueRequest{
		AutomationID: a.ID, Trigger: db.TriggerDryRun, Now: time.Now(), InputJSON: inputJSON,
	})
	if err != nil {
		return err
	}
	automationsBeforeDryRunClaim()
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The host's role, read once: on the always-on host the executor ends
	// an mcp() call to a connection not signed in there
	// connection_unavailable, as the daemon's runs do (Task 21). The lease
	// is asked afresh on each check (aohCLILeaseProbe, pinned to this
	// command's hub dir and workspace): a dry run's row and steps are
	// journalled like any personal run's, so a lease that moves after
	// aohRecipeRefusal's check fences the run's end here too.
	lease := aohCLILeaseProbe(aohOnAlwaysOnHost())
	started := lease()
	exec := automations.NewExecutor(database, automationBackends(cfg, database, automationsDryRunGenerator(cfg)),
		automations.ExecutorOptions{Lease: lease})
	// Pinned to the hash the gate above checked: a rescan in between that
	// changed the recipe cancels the run instead of running what nobody
	// checked (D16).
	run, err := exec.ExecuteInlinePinned(ctx, runID, a.ApprovalHash)
	if err != nil {
		return err
	}
	if err := dryRunLeftActive(run, started, lease()); err != nil {
		return err
	}
	out := dryRunJSON{RunID: run.ID, Status: run.Status, Error: run.Error, InputTokens: run.InputTokens, OutputTokens: run.OutputTokens}
	hidden := rawHiddenFromAgent(cfg)
	hiddenCount := 0
	if len(hidden) > 0 && hideText(&out.Error) {
		hiddenCount++
	}
	if autoFlags.JSON {
		noteRawHidden(cmd, hiddenCount, hidden)
		return writeJSON(cmd.OutOrStdout(), out)
	}
	steps, err := database.ListAutomationRunSteps(out.RunID)
	if err != nil {
		return err
	}
	if len(hidden) > 0 {
		noteRawHidden(cmd, hiddenCount+hideStepText(steps, buildAutomationRegistry(cfg, database)), hidden)
	}
	printDryRun(cmd, a, out, steps)
	return nil
}

// dryRunLeftActive is the dry run's failure when the executor returned
// with run still active: its end was not written. When the lease moved
// between before and after (lost, or another epoch), the fence left the
// end to the holder (errAOHLeaseMoved); the row stays active until the
// holder's stale dry-run sweep ends it past its budget (a limit: the
// holder cannot tell an exited CLI's dry run from a live one sooner).
// Otherwise the end failed to write for another reason, which the
// executor logged.
func dryRunLeftActive(run *db.AutomationRun, before, after automations.HostLease) error {
	if run.Status != db.RunRunning && run.Status != db.RunWaiting && run.Status != db.RunQueued {
		return nil
	}
	if !after.Held || after.Epoch != before.Epoch {
		return fmt.Errorf("dry run #%d is still %s: %w", run.ID, run.Status, errAOHLeaseMoved)
	}
	return fmt.Errorf("dry run #%d is still %s: its end could not be written; the daemon ends it once its budget has passed",
		run.ID, run.Status)
}

func printDryRun(cmd *cobra.Command, a *db.Automation, out dryRunJSON, steps []db.AutomationRunStep) {
	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "Dry run #%d of %s (#%d): %s, %d+%d tokens\n", out.RunID, a.Slug, a.ID, out.Status,
		out.InputTokens, out.OutputTokens)
	if out.Error != "" {
		fmt.Fprintf(w, "  error: %s\n", out.Error)
	}
	printAutomationSteps(cmd, steps)
}

// dryRunTarget is the automation a dry run executes: <id>, or the index row
// of --file, which must lie in the personal folder or a workbench's
// .watchtower/automations folder (that folder is rescanned first, so the run
// uses the file as it is now).
func dryRunTarget(ctx context.Context, cfg *config.Config, database *db.DB, args []string) (*db.Automation, error) {
	if len(args) == 1 {
		id, err := parseAutomationID("automation id", args[0])
		if err != nil {
			return nil, err
		}
		return database.GetAutomation(id)
	}
	scope, dir, path, ok, err := recipeFolderOf(cfg, database, autoFlags.File)
	if err != nil {
		return nil, err
	}
	if !ok || filepath.Ext(path) != ".md" {
		return nil, fmt.Errorf("%s is not a recipe in a recipe folder — save it first (`watchtower automations save --file %s`)",
			autoFlags.File, autoFlags.File)
	}
	// Refused before the rescan below writes the index (a personal
	// recipe's row is replicated; aohRecipeRefusal).
	if scope.Kind != automations.ScopeWorkbench {
		if err := aohWriterRefusal(); err != nil {
			return nil, err
		}
	}
	return indexedRecipeAt(ctx, cfg, database, scope, dir, path)
}

func runAutomationsCancel(cmd *cobra.Command, args []string) error {
	runID, err := parseAutomationID("run id", args[0])
	if err != nil {
		return err
	}
	cfg, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	fence, err := aohCancelFence(database, runID)
	if err != nil {
		return err
	}
	if err := fence(); err != nil {
		return err
	}
	// Asked again inside the cancel's transaction: the lease can move
	// between the check above and the write lock.
	cancelled, err := database.CancelAutomationRunFenced(runID, time.Now(), fence)
	if err != nil {
		return err
	}
	w := cmd.OutOrStdout()
	if !cancelled {
		fmt.Fprintf(w, "Run #%d had already finished.\n", runID)
		return nil
	}
	fmt.Fprintf(w, "Run #%d cancelled.\n", runID)
	// The executor notices a cancelled running run on its next status poll;
	// a wake makes that now. Not woken is fine: the run is cancelled.
	if running, err := wakeAutomations(cfg); err != nil {
		if note, _ := wakeNote(running, err, ""); note != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), note)
		}
	}
	return nil
}

// aohCancelFence is the writer-lease fence of the cancel of runID: on a
// linked host without the writer lease (aohWriterRefusal) it refuses the
// cancel of a run that is not a workbench recipe's, since that run's row
// is replicated and only the holder writes it (Task 21). A workbench
// recipe's run is local and stays cancellable on either host (a fence that
// always passes). A run id that does not exist is left to the cancel,
// which says so. The cancel asks the fence before it starts and again
// inside its transaction (CancelAutomationRunFenced); the fence reads only
// the hub dir, never the database.
func aohCancelFence(database *db.DB, runID int64) (func() error, error) {
	pass := func() error { return nil }
	r, err := database.GetAutomationRun(runID)
	if errors.Is(err, db.ErrAutomationRunNotFound) {
		return pass, nil
	}
	if err != nil {
		return nil, err
	}
	a, err := database.GetAutomation(r.AutomationID)
	if err != nil && !errors.Is(err, db.ErrAutomationNotFound) {
		return nil, err
	}
	if a != nil && a.Scope == string(automations.ScopeWorkbench) {
		return pass, nil
	}
	return aohWriterRefusal, nil
}

// builtinDaemonNotRunningNote is run's note for a built-in when no daemon
// runs: its run waits for the daemon's next sync.
const builtinDaemonNotRunningNote = "daemon not running; the run starts at its next sync"

// queueBuiltinRun is `automations run` of a built-in (AUTO-09: it only
// queues): refused with the entry's NoRunNowNote when it offers no Run Now,
// while it has not moved to Automations yet (its legacy phases would never
// take the run: before the daemon's first start on this version, or after a
// failed move), while its features are off, while the daemon has it
// stopped after a run that would not end (AUTO-08), or while its text is not
// confirmed; else a
// manual run is queued and the daemon asked for a sync now — the daemon runs
// it at the built-in's slot of that cycle, never this process. A built-in
// with no slot (Needs approval) is woken instead, as an owner recipe is:
// the executor's poll takes its run.
func queueBuiltinRun(cfg *config.Config, database *db.DB, a *db.Automation, rerunOf int64) (queuedRun, error) {
	e, ok := builtinLookup(a.BuiltinID)
	if !ok {
		return queuedRun{}, cannotRun(fmt.Errorf("automation %d is the unknown built-in %q", a.ID, a.BuiltinID))
	}
	move, err := database.GetBuiltinMigration(e.ID)
	if err != nil {
		return queuedRun{}, err
	}
	if err := builtinRunRefusal(cfg, e, move, a, rerunOf); err != nil {
		return queuedRun{}, cannotRun(err)
	}
	runID, coalesced, err := database.EnqueueAutomationRun(db.EnqueueRequest{
		AutomationID: a.ID, Trigger: db.TriggerManual, Now: time.Now(),
	})
	if err != nil {
		return queuedRun{}, err
	}
	// No slot (Needs approval): the executor's poll takes the run, so wake
	// it — never a full sync — and promise no sync.
	return queuedRun{runID: runID, coalesced: coalesced, slot: e.Slot != ""}, nil
}

// builtinRunRefusal is why built-in e cannot run now (nil when it can).
func builtinRunRefusal(cfg *config.Config, e builtin.Entry, move *db.BuiltinMigration, a *db.Automation, rerunOf int64) error {
	switch {
	case !e.RunNow:
		return errors.New(e.NoRunNowNote)
	case move == nil: // the daemon never started on this version
		return fmt.Errorf("%s moves to Automations at the next daemon start — try again after it", e.Name)
	case move.Status != db.BuiltinMigrationDone:
		return fmt.Errorf("%s hasn't moved to Automations yet — use Retry in the Inbox", e.Name)
	case !e.Enabled(cfg):
		return fmt.Errorf("%s is off — turn it on first", e.Name)
	case e.ID == trackMyThreadsID && !cfg.Digest.Enabled:
		return errors.New(msgTrackMyThreadsNeedsDigests) //nolint:staticcheck // ST1005: the built-in's name
	case a.DisabledReason != "":
		return fmt.Errorf("%s was stopped after a run that would not end — turn it on again in Automations → Built in", e.Name)
	case !a.Confirmed():
		return fmt.Errorf("%s cannot run: its edited copy is not confirmed yet — confirm it in Automations → Built in", e.Name)
	}
	if rerunOf != 0 {
		return fmt.Errorf("%s has no reruns: run it again without --rerun-of", e.Name)
	}
	return nil
}

// msgSinceOnlyForWatch refuses `run --since` of an automation that is not a
// watch recipe.
const msgSinceOnlyForWatch = "--since is only for a watch"

// queueWatchRun is `automations run` of a watch recipe (AUTO-09: it only
// queues): a manual run with {"builtin": {"since": --since}} for the watch
// slot of the daemon's next sync, which is asked for now. A manual run with
// other input already queued is refused, so no run executes with a Scan
// from it was not given. Refused while the watch slot does not run
// (tracks.enabled or digest.enabled off).
func queueWatchRun(cfg *config.Config, database *db.DB, a *db.Automation, sinceArg string, rerunOf int64) (queuedRun, error) {
	if reason := notRunnableReason(a); reason != "" {
		return queuedRun{}, cannotRun(fmt.Errorf("automation %d cannot run: %s", a.ID, reason))
	}
	if !cfg.Tracks.Enabled || !cfg.Digest.Enabled {
		return queuedRun{}, cannotRun(errors.New(msgWatchesNeedTracksAndDigests)) //nolint:staticcheck // ST1005: the feature's name
	}
	if rerunOf != 0 {
		return queuedRun{}, cannotRun(fmt.Errorf("%s has no reruns: run it again without --rerun-of", a.Name))
	}
	in := automations.BuiltinInput{}
	if sinceArg != "" {
		since, err := time.Parse(time.RFC3339, sinceArg)
		if err != nil {
			return queuedRun{}, cannotRun(fmt.Errorf("invalid --since %q: want an RFC 3339 instant", sinceArg))
		}
		in.Since = since.UTC().Format(time.RFC3339)
	}
	runID, coalesced, err := builtin.EnqueueManual(database, a.ID, in, time.Now())
	if errors.Is(err, builtin.ErrRunNowQueued) {
		return queuedRun{}, cannotRun(fmt.Errorf("a scan of %s with another Scan from is already queued for the next sync (run #%d)", a.Name, runID))
	}
	if err != nil {
		return queuedRun{}, err
	}
	return queuedRun{runID: runID, coalesced: coalesced, slot: true}, nil
}

// reportQueuedSlotRun wakes the daemon for a run queued for a slot of its
// next sync (a built-in's or a watch's) and reports it: the JSON adds
// "at_next_sync": true.
func reportQueuedSlotRun(cmd *cobra.Command, cfg *config.Config, runID int64, coalesced bool) error {
	out := runJSON{RunID: runID, Coalesced: coalesced, AtNextSync: true}
	pid, sigErr := builtinRunSignal(cfg)
	out.DaemonRunning = pid != 0
	note, _ := wakeNote(out.DaemonRunning, sigErr, builtinDaemonNotRunningNote)
	w := cmd.OutOrStdout()
	if autoFlags.JSON {
		if note != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), note)
		}
		return writeJSON(w, out)
	}
	if coalesced {
		fmt.Fprintf(w, "Run #%d was already queued for the next sync.\n", runID)
	} else {
		fmt.Fprintf(w, "Queued run #%d; it runs at the next sync.\n", runID)
	}
	if note != "" {
		fmt.Fprintln(w, note)
	}
	return nil
}
