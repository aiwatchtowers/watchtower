package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"watchtower/internal/automations"
	"watchtower/internal/automations/builtin"
	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/ideas"
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"

	"github.com/spf13/cobra"
)

var ideasCmd = &cobra.Command{
	Use:   "ideas",
	Short: "Inspect and mine the ideas & decisions registry",
}

var ideasMineCmd = &cobra.Command{
	Use:   "mine",
	Short: "Run one ideas registry pass (Gmail/Jira pre-digests, then consolidation), or backfill a historical window with --from",
	RunE:  runIdeasMine,
}

var ideasListCmd = &cobra.Command{
	Use:   "list",
	Short: "List ideas in the registry",
	RunE:  runIdeasList,
}

func init() {
	rootCmd.AddCommand(ideasCmd)
	ideasCmd.AddCommand(ideasMineCmd, ideasListCmd)

	ideasListCmd.Flags().String("kind", "", "filter by kind ("+strings.Join(ideaKinds, ", ")+")")
	ideasListCmd.Flags().String("status", "", "filter by status ("+strings.Join(ideaStatuses, ", ")+")")

	ideasMineCmd.Flags().String("from", "", "backfill start date (YYYY-MM-DD); enables range mining over [from, to]")
	ideasMineCmd.Flags().String("to", "", "backfill end date (YYYY-MM-DD, inclusive), defaults to now; requires --from")
}

// ideaKinds and ideaStatuses mirror the ideas table's CHECK constraints
// (migration 00050). An unknown filter value would otherwise be accepted
// silently and return an empty list, which reads as "you have no ideas"
// rather than "you typoed the flag".
var (
	ideaKinds    = []string{"idea", "decision", "note"}
	ideaStatuses = []string{"proposed", "active", "rejected", "not_now", "converted", "dropped", "merged", "superseded", "reversed"}
)

// validateEnumFlag returns an error naming the valid values when value is set
// but not among them. An empty value means "unfiltered" and always passes.
func validateEnumFlag(flag, value string, allowed []string) error {
	if value == "" || slices.Contains(allowed, value) {
		return nil
	}
	return fmt.Errorf("invalid --%s %q (valid: %s)", flag, value, strings.Join(allowed, ", "))
}

// wireIdeasPipeline attaches the ideas registry phase to the daemon
// unconditionally (Task 3 — cheap struct construction; it also keeps
// runSync under the cyclomatic-complexity gate as a separate function). The
// registry's stage-2 consolidator (phaseIdeas, ideas.enabled) and the stage-1
// stream digests (phaseStreamDigests, streams.enabled) each gate their own
// execution at phase time instead of gating whether a pipeline exists to run
// at all — see internal/daemon/daemon.go.
func wireIdeasPipeline(d *daemon.Daemon, database *db.DB, cfg *config.Config, gen digest.Generator, logger *log.Logger) {
	ideasPipe := ideas.New(database, cfg, gen, logger)
	ideasPipe.SetPromptStore(prompts.New(database, nil))
	d.SetIdeasPipeline(ideasPipe)
}

// ideasConfigAndDB loads the config (with the usual workspace/provider flag
// overrides) and opens the workspace database — the memoryConfigAndDB
// pattern.
func ideasConfigAndDB() (*config.Config, *db.DB, error) {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := applyProviderOverride(cfg); err != nil {
		return nil, nil, err
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return nil, nil, fmt.Errorf("invalid config: %w", err)
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil, nil, fmt.Errorf("opening database: %w", err)
	}
	return cfg, database, nil
}

// ideasMineDateLayout is the CLI's --from/--to date format.
const ideasMineDateLayout = "2006-01-02"

// backfillEnvelope is `ideas mine --from`'s final one-line JSON summary
// (spec §3 step 5) — machine-readable so the Desktop "Find ideas" sheet can
// parse it straight off the CLI child's stdout.
type backfillEnvelope struct {
	Proposed        int  `json:"proposed"`
	Cycles          int  `json:"cycles"`
	MentionsDeduped int  `json:"mentions_deduped"`
	Capped          bool `json:"capped"`
	// SlackRefsDropped/RefsRejected surface the run's two IDEA-02 provenance
	// drops (pipe.AccumulatedDrops), which used to be visible only in the log:
	// without them a zero-yield backfill reads as "that window held nothing"
	// even when it actually held candidates whose Slack timestamps resolved to
	// no live message, or ops citing refs the run never rendered.
	SlackRefsDropped int `json:"slack_refs_dropped"`
	RefsRejected     int `json:"refs_rejected"`
	// InputTokens/OutputTokens/APICalls (GB15) mirror the flagless
	// incremental path's own "(input tokens: %d, output tokens: %d, API
	// calls: %d)" reporting — same pipe.AccumulatedUsage() values, just
	// structured for the machine reader instead of prose.
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	APICalls     int `json:"api_calls"`
}

func runIdeasMine(cmd *cobra.Command, _ []string) error {
	cfg, database, err := ideasConfigAndDB()
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()

	fromStr, _ := cmd.Flags().GetString("from")

	// The two `ideas mine` paths gate differently: --from backfill is
	// stage-2-only (runIdeasBackfill has no stage-1 concept at all), so it
	// stays gated on cfg.Ideas.Enabled alone. The flagless path covers both
	// stages (runIdeasMineIncremental runs stage-1 stream digests before the
	// stage-2 consolidator), so it only has nothing to do when BOTH stages
	// are off — a streams-only config (ideas.enabled=false,
	// streams.enabled=true, which is also the default) must still reach
	// runIdeasMineIncremental so stage 1 runs (the same
	// ideas.Enabled || streams.Enabled split the daemon's own phaseIdeas/
	// phaseStreamDigests gates apply independently at phase time).
	if fromStr != "" {
		if !cfg.Ideas.Enabled {
			return reportIdeasDisabled(cmd, fromStr, out)
		}
	} else if !cfg.Ideas.Enabled && !cfg.Streams.Enabled {
		return reportIdeasDisabled(cmd, fromStr, out)
	}

	toStr, _ := cmd.Flags().GetString("to")
	if fromStr == "" && toStr != "" {
		return fmt.Errorf("--to requires --from")
	}

	logger := log.New(cmd.ErrOrStderr(), "[ideas] ", log.LstdFlags)
	gen, closeGen := cliBuiltinGenerator(cfg)
	defer closeGen()
	pipe := ideas.New(database, cfg, gen, logger)
	pipe.SetPromptStore(prompts.New(database, nil))
	// Once the Idea finder has moved to Automations, its consolidation runs
	// through the built-in's current recipe (the shipped text or the owner's
	// confirmed copy); before, the pipeline straight with the prompt store's
	// row, as the daemon's legacy phase does.
	moved, err := builtinMoved(database, ideaFinderID)
	if err != nil {
		return err
	}

	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}

	// A Ctrl-C/SIGTERM mid-run must still hit runIdeasBackfill's deferred
	// lock release and floor raise (internal/ideas/backfill.go's Backfill,
	// `defer p.raiseBackfillFloors(...)`) instead of the process dying with
	// the lock held or the reached floors unwritten (GB8). Backfill never
	// writes a lowered floor, so a kill cannot leave one behind. notifyShutdownContext's second-signal-kills behavior would
	// terminate the process outright — including mid-defer, if the second
	// signal lands while the restore is still running — so the backfill
	// path deliberately stays on plain signal.NotifyContext: the first
	// signal cancels ctx exactly as before, letting the defer run to
	// completion; a second signal is swallowed (the pre-notifyShutdownContext
	// shape) rather than printing a hint that would invite an operator to
	// send the very signal that could cut the restore short.
	if fromStr != "" {
		ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
		opts := ideas.RunOptions{}
		if moved {
			if opts.Prompt, err = ideaFinderPrompt(ctx, cfg, database, gen, logger); err != nil {
				return err
			}
		}
		return runIdeasBackfillWith(ctx, cmd, cfg, pipe, fromStr, toStr, opts)
	}

	// The incremental path has no floor-restore defer to protect (each AI
	// call commits its own floor advance as it completes), so it keeps the
	// standard second-signal-kills helper.
	ctx, cancel := notifyShutdownContext(ctx, logger.Printf)
	defer cancel()
	consolidate := func() (int, error) { return pipe.Run(ctx) }
	if moved && cfg.Ideas.Enabled {
		// Refused before stage 1 spends anything.
		if _, err := builtinReadyForCLI(ctx, cfg, database, ideaFinderID); err != nil {
			return err
		}
		consolidate = func() (int, error) { return runIdeaFinderNow(ctx, cfg, database, gen, logger, pipe, out) }
	}
	return runIdeasMineWith(ctx, cfg, pipe, out, logger, consolidate)
}

// ideasLockHeldLine is flagless `ideas mine`'s note when the Idea finder's
// consolidation found another ideas run holding the backfill lock.
const ideasLockHeldLine = "consolidation skipped: another ideas run holds the lock"

// runIdeaFinderNow is flagless `ideas mine`'s consolidation once the Idea
// finder has moved to Automations: one manual run of the built-in inline
// (RunNow), its ideas.consolidate over pipe under the backfill lock taken as
// "cli". It returns how many ideas were proposed; with ideas off it runs
// nothing (pipe.Run's no-op), and a lock held by another run skips the
// consolidation with a note and writes no run.
func runIdeaFinderNow(ctx context.Context, cfg *config.Config, database *db.DB, gen digest.Generator, logger *log.Logger, pipe *ideas.Pipeline, out io.Writer) (int, error) {
	if !cfg.Ideas.Enabled {
		return 0, nil
	}
	// A probe, as the daemon's gate: the primitive takes the lock itself and
	// skips when it loses that race.
	if ideas.BackfillLockFresh(cfg.WorkspaceDir()) {
		fmt.Fprintln(out, ideasLockHeldLine)
		return 0, nil
	}
	proposed, ran := 0, false
	r := newCLIBuiltinRunner(cfg, database, gen, logger, cliBuiltinPipes{ideas: pipe, ideaHooks: builtin.IdeaHooks{
		Lock: func() (func(), error) { return ideas.AcquireBackfillLock(cfg.WorkspaceDir(), "cli") },
		Track: func(run func() (int, error)) (int, error) {
			ran = true
			n, err := run()
			proposed = n
			return n, err
		},
	}})
	if err := runBuiltinNow(ctx, r, ideaFinderID, automations.BuiltinInput{}); err != nil {
		return 0, err
	}
	if !ran {
		fmt.Fprintln(out, ideasLockHeldLine)
	}
	return proposed, nil
}

// ideaFinderPrompt is the consolidation prompt of the Idea finder's current
// recipe, captured by a dry run in memory (builtin.CapturePrompts): `ideas
// mine --from` runs today's multi-cycle drain with it and writes no
// automation run, so a long backfill is never cut by a per-run budget. An
// unconfirmed owner copy is refused with C2's text.
func ideaFinderPrompt(ctx context.Context, cfg *config.Config, database *db.DB, gen digest.Generator, logger *log.Logger) (string, error) {
	a, err := builtinReadyForCLI(ctx, cfg, database, ideaFinderID)
	if err != nil {
		return "", err
	}
	name := builtinName(ideaFinderID)
	captured, err := builtin.CapturePrompts(ctx, cliBuiltinBackends(cfg, database, gen, logger, cliBuiltinPipes{}), a)
	if err != nil {
		if !errors.Is(err, automations.ErrNotRunnable) && len(rawHiddenFromAgent(cfg)) > 0 {
			return "", fmt.Errorf("%s: %s", name, runErrorText(err.Error())) // the dry run's error is in it
		}
		return "", builtinNowError(name, err)
	}
	prompt, ok := captured["ideas.consolidate"]
	if !ok {
		return "", fmt.Errorf("%s: your edited copy never calls ideas.consolidate — fix it in Automations → Built in", name)
	}
	return prompt, nil
}

// ideasDisabledEnvelope is the backfill path's machine-readable body when
// ideas.enabled=false (GB9) — the Desktop "Find ideas" sheet parses the
// CLI child's stdout for exactly this shape, so a disabled registry must
// still produce a stable, parseable line rather than prose.
type ideasDisabledEnvelope struct {
	Disabled bool `json:"disabled"`
}

// reportIdeasDisabled reports "nothing to do" for `ideas mine` (GB9),
// exiting 0 either way. Callers gate differently per path (see runIdeasMine):
// the backfill path (--from set) is stage-2-only and calls this whenever
// cfg.Ideas.Enabled is false, regardless of streams; the flagless path calls
// this only when BOTH cfg.Ideas.Enabled and cfg.Streams.Enabled are false,
// since a streams-only config still has stage-1 work to do via
// runIdeasMineIncremental. The backfill path is machine-driven, so it emits
// {"disabled":true} on stdout — the ONLY line on stdout, matching
// runIdeasBackfill's own envelope-is-the-only-stdout-line contract — plus a
// human-readable line on stderr for a terminal watcher. The flagless
// incremental path has no machine reader and keeps its existing prose line
// on stdout.
func reportIdeasDisabled(cmd *cobra.Command, fromStr string, out io.Writer) error {
	const humanLine = "Ideas registry is disabled (ideas.enabled = false in config); nothing to do."
	if fromStr == "" {
		fmt.Fprintln(out, humanLine)
		return nil
	}
	fmt.Fprintln(cmd.ErrOrStderr(), humanLine)
	envelope, err := json.Marshal(ideasDisabledEnvelope{Disabled: true})
	if err != nil {
		return fmt.Errorf("marshaling disabled envelope: %w", err)
	}
	fmt.Fprintln(out, string(envelope))
	return nil
}

// runIdeasMineIncremental is flagless `ideas mine`'s body: one ordinary
// (unbounded) pipeline pass. When cfg.Streams.Enabled, it first runs the
// stage-1 Gmail/Jira pre-digests (pipe.RunStreamDigests) so a single `ideas
// mine` invocation covers both stages, the way the daemon's phaseStreamDigests
// + phaseIdeas pair does on their own schedules. RunStreamDigests is never
// gated internally on cfg.Streams.Enabled — the caller must skip the call
// outright when the flag is off, matching phaseStreamDigests' own gate.
// A stream-digests error follows the daemon's log-and-continue precedent
// (phaseStreamDigests in internal/daemon/daemon.go): per-account failures are
// already logged by the pipeline itself, so this only logs the aggregate
// error and falls through to the stage-2 consolidator pass rather than
// aborting the whole command. This function is safe to call unconditionally
// on cfg.Ideas.Enabled: pipe.Run internally short-circuits to (0, nil) when
// the registry is off (see internal/ideas.Pipeline.Run), so a streams-only
// caller (runIdeasMine's flagless path with ideas.enabled=false,
// streams.enabled=true) still gets stage 1 with a safe no-op stage 2 — the
// note appended below just makes that visible in the printed summary instead
// of reading as an unexplained "proposed=0".
func runIdeasMineIncremental(ctx context.Context, cfg *config.Config, pipe *ideas.Pipeline, out io.Writer, logger *log.Logger) error {
	return runIdeasMineWith(ctx, cfg, pipe, out, logger, func() (int, error) { return pipe.Run(ctx) })
}

// runIdeasMineWith is runIdeasMineIncremental with its stage-2
// consolidation given: pipe.Run, or the Idea finder's run (runIdeaFinderNow).
func runIdeasMineWith(ctx context.Context, cfg *config.Config, pipe *ideas.Pipeline, out io.Writer, logger *log.Logger, consolidate func() (int, error)) error {
	var digestWait *localonly.Waiting
	if cfg.Streams.Enabled {
		if err := pipe.RunStreamDigests(ctx); err != nil {
			errors.As(err, &digestWait) // also beside another pass's own failure, which is logged
			logger.Printf("stream-digests error: %v", err)
		}
	}

	proposed, err := consolidate()
	if err != nil {
		return fmt.Errorf("mining ideas: %w", err)
	}
	inTok, outTok, _, totalAPI := pipe.AccumulatedUsage()
	slackDropped, refsRejected := pipe.AccumulatedDrops()
	fmt.Fprintf(out, "proposed=%d slack_refs_dropped=%d refs_rejected=%d (input tokens: %d, output tokens: %d, API calls: %d)\n",
		proposed, slackDropped, refsRejected, inTok, outTok, totalAPI)
	if !cfg.Ideas.Enabled {
		fmt.Fprintln(out, "ideas registry disabled (ideas.enabled = false); consolidation skipped, ran stream digests only")
	}
	if digestWait != nil {
		return digestWait // the ideas proposed from the rest stay
	}
	return nil
}

// runIdeasBackfill implements `ideas mine --from [--to]` (spec §3): parses
// and validates the window, acquires the cross-process backfill lock (spec
// §5 — released via defer even on error), runs Pipeline.Backfill with a
// per-cycle progress line, and prints the final envelope. GB14 (verified):
// the envelope is the ONLY line this ever writes to stdout — the per-cycle
// "cycle=N" progress lines go to stderr — so the Desktop "Find ideas" sheet
// can parse stdout as exactly one JSON object with no interleaved noise.
func runIdeasBackfill(ctx context.Context, cmd *cobra.Command, cfg *config.Config, pipe *ideas.Pipeline, fromStr, toStr string) error {
	return runIdeasBackfillWith(ctx, cmd, cfg, pipe, fromStr, toStr, ideas.RunOptions{})
}

// runIdeasBackfillWith is runIdeasBackfill with the drain's run options (the
// Idea finder recipe's prompt).
func runIdeasBackfillWith(ctx context.Context, cmd *cobra.Command, cfg *config.Config, pipe *ideas.Pipeline, fromStr, toStr string, opts ideas.RunOptions) error {
	from, to, err := parseBackfillWindow(fromStr, toStr)
	if err != nil {
		return err
	}

	release, err := ideas.AcquireBackfillLock(cfg.WorkspaceDir(), "CLI backfill")
	if err != nil {
		return err
	}
	defer release()

	errOut := cmd.ErrOrStderr()
	result, err := pipe.BackfillWith(ctx, from, to, func(cycle int) {
		fmt.Fprintf(errOut, "cycle=%d\n", cycle)
	}, opts)
	if err != nil {
		return fmt.Errorf("backfilling ideas: %w", err)
	}

	inTok, outTok, _, totalAPI := pipe.AccumulatedUsage()
	slackDropped, refsRejected := pipe.AccumulatedDrops()
	envelope, err := json.Marshal(backfillEnvelope{
		Proposed:         result.Proposed,
		Cycles:           result.Cycles,
		MentionsDeduped:  result.MentionsDeduped,
		Capped:           result.Capped,
		SlackRefsDropped: slackDropped,
		RefsRejected:     refsRejected,
		InputTokens:      inTok,
		OutputTokens:     outTok,
		APICalls:         totalAPI,
	})
	if err != nil {
		return fmt.Errorf("marshaling backfill envelope: %w", err)
	}
	fmt.Fprintln(cmd.OutOrStdout(), string(envelope))
	return nil
}

// parseBackfillWindow parses and validates ideas mine --from/--to (spec §3):
// --to defaults to now when empty, and --from must be strictly before the
// effective --to. --to is inclusive of its whole calendar day (SB1): the
// returned to, when set, is midnight of the day AFTER the named date, so a
// window like --from 2026-08-01 --to 2026-08-01 covers all of August 1st
// rather than excluding it entirely.
func parseBackfillWindow(fromStr, toStr string) (from, to time.Time, err error) {
	from, err = time.Parse(ideasMineDateLayout, fromStr)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("invalid --from date: %w", err)
	}
	if toStr != "" {
		toDate, perr := time.Parse(ideasMineDateLayout, toStr)
		if perr != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid --to date: %w", perr)
		}
		to = toDate.AddDate(0, 0, 1)
	}
	effectiveTo := to
	if effectiveTo.IsZero() {
		effectiveTo = time.Now()
	}
	if !from.Before(effectiveTo) {
		return time.Time{}, time.Time{}, fmt.Errorf("--from must be before --to (or now)")
	}
	return from, to, nil
}

func runIdeasList(cmd *cobra.Command, _ []string) error {
	kind, _ := cmd.Flags().GetString("kind")
	status, _ := cmd.Flags().GetString("status")
	if err := validateEnumFlag("kind", kind, ideaKinds); err != nil {
		return err
	}
	if err := validateEnumFlag("status", status, ideaStatuses); err != nil {
		return err
	}

	_, database, err := ideasConfigAndDB()
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()

	rows, err := database.ListIdeas(db.IdeaFilter{Kind: kind, Status: status})
	if err != nil {
		return fmt.Errorf("listing ideas: %w", err)
	}
	if len(rows) == 0 {
		fmt.Fprintln(out, "No ideas found.")
		return nil
	}

	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tKIND\tSTATUS\tTITLE\tLAST MENTION")
	for _, idea := range rows {
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\n", idea.ID, idea.Kind, idea.Status, idea.Title, idea.LastMentionAt)
	}
	return w.Flush()
}
