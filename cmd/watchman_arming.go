package cmd

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/harness"
	"watchtower/internal/logredact"
	"watchtower/internal/sessionagent"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// Arming is the delegation (spec 2026-11-16-watchman-design §2, D47): an
// armed session, or every session under an armed target, is decided by the
// twin until the owner takes it back. The Desktop arms only through these
// verbs, so arming, the sidecar and the git hooks have one implementation.

var (
	watchmanArmFlagSession    int64
	watchmanArmFlagTarget     int64
	watchmanArmFlagAllRunning bool
	watchmanArmFlagOnly       []int64
	watchmanArmFlagCheck      bool
	watchmanArmFlagJSON       bool
	// watchmanArmFlagInstructionsFile: "" = keep the stored instruction.
	watchmanArmFlagInstructionsFile string
	watchmanArmFlagHandOverFile     string
	watchmanArmFlagUndoTakeBack     bool
	watchmanArmFlagTakenAt          string

	watchmanDisarmFlagSession int64
	watchmanDisarmFlagTarget  int64
	watchmanDisarmFlagAll     bool
	watchmanDisarmFlagJSON    bool
)

func init() {
	arm := &cobra.Command{
		Use:   "arm",
		Short: "Hand a session, a target's sessions or every running session to Watchman",
		Long: "Hands --session N, --target N (every session under it) or --all-running to Watchman: it decides for them " +
			"until you take them back with `watchman disarm`. What is handed over needs a goal: set with `watchman goal set`, " +
			"or given with --hand-over-file. A new hand-over also needs the project's choice of who approves the design, the spec " +
			"and the plan: made with `watchman settings set`, or given with --hand-over-file. The first time on a workbench it turns Watchman and Agent " +
			"analytics on there and the daemon learns the workbench. --check writes nothing and says whether this is the " +
			"first time, with the learning estimate.",
		Args: cobra.NoArgs,
		RunE: runWatchmanArm,
	}
	arm.Flags().Int64Var(&watchmanArmFlagSession, "session", 0, "terminal session id")
	arm.Flags().Int64Var(&watchmanArmFlagTarget, "target", 0, "target id (every session under it)")
	arm.Flags().BoolVar(&watchmanArmFlagAllRunning, "all-running", false, "every running workbench agent session")
	arm.Flags().Int64SliceVar(&watchmanArmFlagOnly, "only", nil,
		"with --all-running: arm only these sessions (the ones a --check reported); a session started since is left out")
	arm.Flags().BoolVar(&watchmanArmFlagCheck, "check", false, "write nothing; report first_time and the learning estimate")
	arm.Flags().BoolVar(&watchmanArmFlagJSON, "json", false, "print JSON")
	arm.Flags().StringVar(&watchmanArmFlagInstructionsFile, "instructions-file", "",
		"set the instruction of what is handed over from this file (- = stdin; an empty file clears it); without it the stored one is kept")
	arm.Flags().StringVar(&watchmanArmFlagHandOverFile, "hand-over-file", "",
		"with --session: hand it over with the goal in this JSON file (- = stdin): target_id (the session's target, 0 = none), goal, criteria, instruction, auto_merge, reviews (who approves each of design, spec and plan, me or watchman: stored where the project has no choice yet), revision, only_armed (true: refuse a session Watchman does not already have)")
	arm.Flags().BoolVar(&watchmanArmFlagUndoTakeBack, "undo-take-back", false,
		"with --session: put back what `watchman disarm --session` took back a moment ago")
	arm.Flags().StringVar(&watchmanArmFlagTakenAt, "taken-at", "",
		"with --undo-take-back: undo only the Take back with this taken_at (from `watchman disarm --session N --json`); without it the last one")
	disarm := &cobra.Command{
		Use:   "disarm",
		Short: "Take a session, a target or everything back from Watchman",
		Args:  cobra.NoArgs,
		RunE:  runWatchmanDisarm,
	}
	disarm.Flags().Int64Var(&watchmanDisarmFlagSession, "session", 0, "terminal session id")
	disarm.Flags().Int64Var(&watchmanDisarmFlagTarget, "target", 0, "target id")
	disarm.Flags().BoolVar(&watchmanDisarmFlagAll, "all", false, "everything handed to Watchman")
	disarm.Flags().BoolVar(&watchmanDisarmFlagJSON, "json", false, "print JSON")
	watchmanCmd.AddCommand(arm, disarm)
}

// watchmanArmJSON is `watchman arm --json` (keys pinned by
// TestWatchmanArm_JSONKeysPinned; the Desktop's arm sheet reads it).
// ProtectionWarning is the branch-protection check's warning ("" = none).
type watchmanArmJSON struct {
	OK                bool                  `json:"ok"`
	Armed             []watchman.ArmedEntry `json:"armed"`
	ProtectionWarning string                `json:"protection_warning"`
	// ProtectionRepos are the repositories ProtectionWarning is about, for
	// `watchman accept-unprotected --repo`; empty without a warning.
	ProtectionRepos   []string                 `json:"protection_repos"`
	FirstTime         bool                     `json:"first_time"`
	AnalyticsTurnedOn bool                     `json:"analytics_turned_on"`
	LearningStarted   bool                     `json:"learning_started"`
	Estimate          *watchman.EstimateStatus `json:"estimate"`
	// Sessions are the session ids this arm (or --check) covers by a
	// session row; empty for --target. The Desktop confirms exactly these.
	Sessions []int64 `json:"sessions"`
	// Dropped are the --only ids that were not armed: no longer running, or
	// not a workbench agent session. A partial arm is visible this way.
	Dropped []int64 `json:"dropped"`
	Error   string  `json:"error"`
	// SidecarError: the rows were written (ok stays true) but the sidecar
	// rewrite failed; the daemon's upkeep rewrites it next cycle.
	SidecarError string `json:"sidecar_error"`
	// HooksWarning: one line per repository whose layout (a shared
	// core.worktree or core.bare) the git guard cannot be installed in, and
	// one per folder of a covered session whose Claude settings lack the
	// Watchman guard hook (watchmanGuardHookWarnings).
	HooksWarning string `json:"hooks_warning"`
	// Goal is the goal of the session's target or of the target; null when
	// it has none, and with --all-running.
	Goal *watchmangoal.Goal `json:"goal"`
	// Restored are the sessions the --undo-take-back's session had replaced
	// that are with Watchman again too; absent when there is none.
	Restored []int64 `json:"restored,omitempty"`
	// ArmedUnknown: the arming rows could not be read back (armed is null).
	ArmedUnknown bool `json:"-"`
}

// synced adds what the arming effects reported.
func (out *watchmanArmJSON) synced(res watchmangoal.SyncResult) {
	out.Armed, out.ArmedUnknown, out.SidecarError = res.Armed, res.ArmedUnknown, res.SidecarError
	if res.HooksWarning != "" {
		for _, line := range strings.Split(res.HooksWarning, "\n") {
			addLine(&out.HooksWarning, line)
		}
	}
}

// watchmanDisarmJSON is `watchman disarm --json`.
type watchmanDisarmJSON struct {
	OK           bool                  `json:"ok"`
	Armed        []watchman.ArmedEntry `json:"armed"`
	Error        string                `json:"error"`
	SidecarError string                `json:"sidecar_error"` // as on arm
	// TakenAt names the Take back of --session for `arm --undo-take-back --taken-at`.
	TakenAt string `json:"taken_at,omitempty"`
	// Released are the sessions this one (or the target's sessions) had
	// replaced, taken back with it; absent when there is none.
	Released []int64 `json:"released,omitempty"`
	// For the text form only: as on arm.
	ArmedUnknown bool   `json:"-"`
	HooksWarning string `json:"-"`
	// StillWith is the session that still covers the one taken back (0 = none).
	StillWith int64 `json:"-"`
}

// synced adds what the arming effects reported.
func (out *watchmanDisarmJSON) synced(res watchmangoal.SyncResult) {
	out.Armed, out.ArmedUnknown = res.Armed, res.ArmedUnknown
	out.SidecarError, out.HooksWarning = res.SidecarError, res.HooksWarning
}

// watchmanArmingNudge asks a running daemon for a cycle after an arming
// change, so its upkeep takes or releases the keep-awake hold and rewrites
// the sidecar now rather than at the next poll (accepted cost: a cycle
// already fetching restarts its fetches). No daemon is fine. Tests count it.
var watchmanArmingNudge = func(cmd *cobra.Command, cfg *config.Config) {
	if _, err := signalSyncNow(cfg); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: the daemon was not asked to pick the change up now (it does at its next cycle): %v\n", err)
	}
}

// watchmanProtectionRun runs gh for the branch-protection check: stdout,
// also on a failure (where gh puts an API error's body). cmd tests stub it
// (TestMain); a test that wants a fake gh on PATH puts execCommandOutput back.
var watchmanProtectionRun = execCommandOutput

// execCommandOutput runs name args… in dir and returns its stdout.
func execCommandOutput(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	c := exec.CommandContext(ctx, name, args...) // #nosec G204 -- fixed binary (gh), explicit args
	c.Dir = dir
	return c.Output()
}

// watchmanProtectionBudget bounds the branch-protection check's gh calls.
const watchmanProtectionBudget = 15 * time.Second

// watchmanScopeRepos is every repository the arming rows cover: a session
// row's bench folder (db.SessionFolderPath), and for a target row every live
// folder of its workbench (any of them may hold the ticket's work), each
// once, in order.
func watchmanScopeRepos(ctx context.Context, database *db.DB, rows []db.WatchmanArming, workbenches []int64) ([]string, error) {
	var repos []string
	add := func(path string) {
		if path != "" && !slices.Contains(repos, path) {
			repos = append(repos, path)
		}
	}
	whole := false
	for _, r := range rows {
		if r.Scope != "session" {
			whole = true
			continue
		}
		path, _, err := database.SessionFolderPath(ctx, r.RefID)
		if err != nil {
			return nil, fmt.Errorf("reading the folder of session %d: %w", r.RefID, err)
		}
		add(path)
	}
	if !whole {
		return repos, nil
	}
	for _, id := range workbenches {
		folders, err := database.WorkbenchFolders(ctx, id, false)
		if err != nil {
			return nil, fmt.Errorf("reading the folders of workbench %d: %w", id, err)
		}
		for _, f := range folders {
			add(f.FolderPath)
		}
	}
	return repos, nil
}

// watchmanProtectionWarning checks every covered repository's default
// branch protection (spec §5 item 2) within one budget and returns their
// warnings, one line each; "" when every one needs an approving review to
// merge. With one repository the line is the warning alone; with several
// each line starts with its repository's path. A repository the owner accepted
// without protection is not asked about. warned are the ones with a line.
func watchmanProtectionWarning(ctx context.Context, repos []string, accepted map[string]bool) (text string, warned []string) {
	ctx, cancel := context.WithTimeout(ctx, watchmanProtectionBudget)
	defer cancel()
	warned = []string{}
	for _, repo := range repos {
		if accepted[db.ProtectionPathKey(repo)] {
			continue
		}
		w := watchmanact.CheckProtection(ctx, watchmanProtectionRun, repo).Warning
		if w == "" {
			continue
		}
		if len(repos) > 1 {
			w = repo + ": " + w
		}
		addLine(&text, w)
		warned = append(warned, repo)
	}
	return text, warned
}

// watchmanScopeWarnings sets what the owner arms knowing: the covered
// repositories' unprotected branches and missing guards.
func watchmanScopeWarnings(ctx context.Context, database *db.DB, rows []db.WatchmanArming, workbenches []int64, out *watchmanArmJSON) error {
	repos, err := watchmanScopeRepos(ctx, database, rows, workbenches)
	if err != nil {
		return err
	}
	accepted, err := database.ProtectionAcceptedPaths(ctx)
	if err != nil {
		return err
	}
	out.ProtectionWarning, out.ProtectionRepos = watchmanProtectionWarning(ctx, repos, accepted)
	watchmanGuardWarnings(ctx, repos, &out.HooksWarning)
	return watchmanGuardHookWarnings(ctx, database, rows, &out.HooksWarning)
}

// addLine appends line to the newline-joined text unless it is there.
func addLine(text *string, line string) {
	if slices.Contains(strings.Split(*text, "\n"), line) {
		return
	}
	if *text != "" {
		*text += "\n"
	}
	*text += line
}

// watchmanGuardWarnings adds to text the covered repositories whose layout
// the git guard cannot be installed in; a folder that is no git repository
// has nothing to warn about here.
func watchmanGuardWarnings(ctx context.Context, repos []string, text *string) {
	for _, repo := range repos {
		var unsupported *watchmanact.GuardUnsupportedError
		if err := watchmanact.CheckGuardLayout(ctx, repo); errors.As(err, &unsupported) {
			addLine(text, unsupported.Error())
		}
	}
}

// watchmanGuardHookWarnings adds a line for the folder of every live Claude
// Code session rows cover (a session row, or a session whose ticket sits under a target
// row) whose .claude/settings.local.json lacks the Watchman guard
// PreToolUse hook (WATCHMAN-05): there the agent's tool calls are not
// checked against the hard limits. A settings file that cannot be read
// counts as lacking it. Claude Code loads hooks at session start, so a
// session started before a Repair still runs without the hook — the line
// says to restart it (a file-time check is no proof: Claude Code itself
// rewrites the file when the owner allows a tool for good).
func watchmanGuardHookWarnings(ctx context.Context, database *db.DB, rows []db.WatchmanArming, text *string) error {
	live, err := database.WatchmanLiveSessions()
	if err != nil {
		return err
	}
	seen, said := map[string]bool{}, map[string]bool{}
	homes := map[string]*harness.LaunchHome{} // by agent kind: the login shell is asked once
	for _, s := range live {
		covered := false
		for _, r := range rows {
			switch {
			case r.Scope == "session":
				covered = r.RefID == s.SessionID
			case s.TargetID != 0:
				if covered, err = database.InTicketSubtree(s.WorkbenchID, r.RefID, s.TargetID); err != nil {
					return err
				}
			}
			if covered {
				break
			}
		}
		folder := cmp.Or(s.Folder, s.WorkbenchFolder)
		// An agent whose hooks arrive with its launch flags (Caps.LaunchHooks:
		// Codex's CodexLaunchArgs always carries the hook set, the
		// watchman-guard row included) gets the guard from them, never from
		// a settings file. One whose hooks are a user-level file
		// (harness.UserHooks) has the guard only while that file is
		// Watchtower's in the home that session uses: said once per problem.
		if !covered {
			continue
		}
		if sessionagent.CapsOf(s.Kind).LaunchHooks {
			hooks, name := userHooks(s.Kind)
			if hooks == nil {
				continue
			}
			row, err := database.GetTerminalSession(s.SessionID)
			if errors.Is(err, db.ErrTerminalSessionNotFound) {
				continue // deleted since the list was read
			}
			if err != nil {
				return err
			}
			e := sessionEnv(launchEnv(nil), database, row.AgentSessionID.String)
			if r, ok := hooks.(harness.LaunchHomes); ok {
				if homes[s.Kind] == nil {
					// The login shell is in a group of its own: a signal has
					// to end it here. Nothing is armed yet.
					lookup, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
					home := r.ResolveLaunchHome(lookup, e)
					err := lookup.Err()
					stop()
					if err != nil {
						return fmt.Errorf("finding %s's folder: %w", name, err)
					}
					homes[s.Kind] = &home
				}
				e.LaunchHome = homes[s.Kind]
			}
			if err := hooks.UserHooksInstalled(e); err != nil {
				line := fmt.Sprintf("%s: the Watchman guard hook is not installed (%v) — run `watchtower integrate user-setup --agent %s`, then restart the session",
					name, err, s.Kind)
				if !said[line] {
					said[line] = true
					addLine(text, line)
				}
			}
			continue
		}
		if seen[folder] {
			continue
		}
		seen[folder] = true
		if ok, err := devpack.HasWatchmanGuardHook(folder, s.WorkbenchID); err != nil || !ok {
			addLine(text, folder+": the Watchman guard hook is not installed — Repair the workbench, then restart the session")
		}
	}
	return nil
}

// userHooks is agent kind's user-level hooks and the agent's name; nil when
// its hooks do not live in a user-level file, or it has no module.
func userHooks(kind string) (harness.UserHooks, string) {
	h, err := harness.Lookup(harness.ID(kind))
	if err != nil {
		return nil, ""
	}
	hooks, ok := harness.As[harness.UserHooks](h)
	if !ok {
		return nil, ""
	}
	return hooks, h.Info().DisplayName
}

// sidecarWarning is the text form of a failed sidecar rewrite.
func sidecarWarning(cmd *cobra.Command, sidecarErr string) {
	if sidecarErr != "" {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: the arm sidecar was not rewritten (the daemon rewrites it at its next cycle): %s\n", sidecarErr)
	}
}

// exactlyOne is whether exactly one of the choices is set.
func exactlyOne(set ...bool) bool {
	n := 0
	for _, s := range set {
		if s {
			n++
		}
	}
	return n == 1
}

func runWatchmanArm(cmd *cobra.Command, _ []string) error {
	out := watchmanArmJSON{Armed: []watchman.ArmedEntry{}, Sessions: []int64{}, Dropped: []int64{}, ProtectionRepos: []string{}}
	err := watchmanArm(cmd, &out)
	out.OK = err == nil
	if err != nil {
		out.Error = logredact.Full(err)
	}
	if watchmanArmFlagJSON {
		if werr := writeJSON(cmd.OutOrStdout(), out); werr != nil && err == nil {
			err = werr
		}
		return err
	}
	if err != nil {
		return err
	}
	sidecarWarning(cmd, out.SidecarError)
	w := cmd.OutOrStdout()
	for _, warning := range []string{out.ProtectionWarning, out.HooksWarning} {
		if warning != "" {
			defer fmt.Fprintln(w, warning)
		}
	}
	if watchmanArmFlagCheck {
		if watchmanArmFlagAllRunning && len(out.Sessions) == 0 {
			fmt.Fprintln(w, "No running session to hand to Watchman.")
		} else if out.Estimate != nil {
			fmt.Fprintf(w, "The first time on this workbench: Watchman learns ~%d decisions first (~%d tokens on the light model).\n",
				out.Estimate.Decisions, out.Estimate.Tokens)
		} else {
			fmt.Fprintln(w, "Ready to hand to Watchman.")
		}
		return nil
	}
	if out.ArmedUnknown {
		fmt.Fprintln(w, "Handed to Watchman. The list of what it has could not be read.")
	} else {
		fmt.Fprintf(w, "Handed to Watchman: %s.\n", armedText(out.Armed))
	}
	if line := watchmangoal.RestoredLine(out.Restored); line != "" {
		fmt.Fprintln(w, line)
	}
	if out.LearningStarted {
		fmt.Fprintln(w, "Watchman is learning this workbench; the daemon learns it in one go.")
	}
	return nil
}

// armedText is "session 7, target 3".
func armedText(armed []watchman.ArmedEntry) string {
	s := ""
	for i, a := range armed {
		if i > 0 {
			s += ", "
		}
		s += fmt.Sprintf("%s %d", a.Scope, a.ID)
	}
	return s
}

// checkWatchmanArmFlags refuses flags of `watchman arm` that do not go
// together.
func checkWatchmanArmFlags() error {
	if !exactlyOne(watchmanArmFlagSession != 0, watchmanArmFlagTarget != 0, watchmanArmFlagAllRunning) {
		return errors.New("name exactly one of --session N, --target N or --all-running")
	}
	if len(watchmanArmFlagOnly) > 0 && !watchmanArmFlagAllRunning {
		return errors.New("--only goes with --all-running")
	}
	if (watchmanArmFlagHandOverFile != "" || watchmanArmFlagUndoTakeBack) && (watchmanArmFlagSession == 0 || watchmanArmFlagCheck ||
		watchmanArmFlagInstructionsFile != "" || watchmanArmFlagHandOverFile != "" && watchmanArmFlagUndoTakeBack) {
		return errors.New("--hand-over-file or --undo-take-back goes with --session N alone")
	}
	return nil
}

// watchmanArm arms what the flags name, or with --check only reports.
// First the workbenches it is the first time on get Watchman and Agent
// analytics, then the arming rows are written, then the sidecar is
// rewritten from the database.
func watchmanArm(cmd *cobra.Command, out *watchmanArmJSON) error {
	if !watchmanArmFlagCheck {
		if err := refuseUnderAgent("hand a session to Watchman"); err != nil {
			return err
		}
	}
	if err := checkWatchmanArmFlags(); err != nil {
		return err
	}
	if watchmanArmFlagUndoTakeBack {
		return watchmanUndoTakeBack(cmd, out)
	}
	if cmd.Flags().Changed("taken-at") {
		return errors.New("--taken-at goes with --undo-take-back")
	}
	// The hand-over is read and checked before anything is written too.
	var handOver *watchmangoal.HandOverRequest
	if watchmanArmFlagHandOverFile != "" {
		r, err := readWatchmanHandOver(cmd)
		if err != nil {
			return err
		}
		handOver = r
	}
	// The instruction is read before anything is written, so a file that
	// cannot be read arms nothing. --check writes nothing and ignores it.
	var instruction *string
	if watchmanArmFlagInstructionsFile != "" && !watchmanArmFlagCheck {
		text, err := readWatchmanInstruction(cmd, watchmanArmFlagInstructionsFile)
		if err != nil {
			return err
		}
		instruction = &text
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	// --check only reads: it never creates or migrates the database.
	open := db.Open
	if watchmanArmFlagCheck {
		open = func(path string) (*db.DB, error) { return db.OpenExisting(path, watchmanCheckBusy) }
	}
	database, err := open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	rows, targets, workbenches, err := watchmanArmRows(database)
	if err != nil {
		// Every confirmed session stopped: all of them are dropped (not on
		// a lookup error, which says nothing about them).
		if errors.Is(err, errNoConfirmedSession) {
			out.Dropped = append(out.Dropped, watchmanArmFlagOnly...)
		}
		return err
	}
	for _, r := range rows {
		if r.Scope == "session" {
			out.Sessions = append(out.Sessions, r.RefID)
		}
	}
	for _, id := range watchmanArmFlagOnly {
		if !slices.Contains(out.Sessions, id) && !slices.Contains(out.Dropped, id) {
			out.Dropped = append(out.Dropped, id)
		}
	}
	if err := watchmanArmGoal(cmd.Context(), database, rows, targets, handOver, out); err != nil {
		return err
	}
	first, err := watchmangoal.FirstTime(database, workbenches)
	if err != nil {
		return err
	}
	out.FirstTime = len(first) > 0
	if err := watchmanScopeWarnings(cmd.Context(), database, rows, workbenches, out); err != nil {
		return err
	}

	if watchmanArmFlagCheck {
		return watchmanArmCheck(cmd.Context(), database, first, out)
	}

	if handOver != nil {
		res, err := watchmangoal.HandOver(cmd.Context(), watchmanGoalDeps(cmd, cfg, database), *handOver)
		if err != nil {
			return err
		}
		out.Goal = &res.Goal
		out.synced(res.Sync)
		watchmanTurnedOn(cmd, cfg, database, res.TurnedOn, out)
		return nil
	}
	turnOn, err := watchmangoal.PlanTurnOn(cmd.Context(), database, watchmanGit, first)
	if err != nil {
		return err
	}
	armedBefore, err := watchmanact.ArmedRoots(cmd.Context(), database)
	if err != nil {
		return err
	}
	// A row already there keeps its armed_at: re-arming does not move
	// "Sleep since" (one INSERT … DO NOTHING, so no check-then-write race).
	// The whole set and, with --instructions-file, each row's instruction go
	// in one transaction: a failure arms nothing and changes no text.
	// Without the flag the stored instructions are kept.
	now := time.Now()
	for i := range rows {
		rows[i].ArmedAt, rows[i].ArmedBy = now, "cli"
	}
	// The goals and the merge and review choices are checked again there: a session may
	// have moved to another target since watchmanArmGoal, a choice may be gone. Watchman is turned on in the same
	// transaction, so a refused arm leaves it off.
	var changed bool
	var turned watchmangoal.TurnedOn
	var gone, kept []int64
	watchmanArmBeforeWrite()
	err = database.WithTx(func(tx *sql.Tx) (err error) {
		if gone, kept, err = watchmanStillArmable(tx, rows, workbenches); err != nil {
			return err
		}
		if len(gone) > 0 {
			// --all-running arms the confirmed sessions still running and
			// reports the rest as dropped, as the preparation does; any
			// other arm names its sessions, so it refuses.
			if !watchmanArmFlagAllRunning {
				return fmt.Errorf("no longer a running workbench agent session, nothing armed (run it again): %s", idList(gone))
			}
			rows = slices.DeleteFunc(rows, func(r db.WatchmanArming) bool {
				return r.Scope == "session" && slices.Contains(gone, r.RefID)
			})
			if len(rows) == 0 {
				return errNoConfirmedSession
			}
			// A workbench left with no session is not turned on.
			turnOn = turnOn.Only(kept)
		}
		if turned, err = turnOn.WriteTx(tx, now); err != nil {
			return err
		}
		if err := watchmanNeedGoals(tx, rows); err != nil {
			return err
		}
		if err := watchmanNeedMerge(cmd.Context(), tx, rows); err != nil {
			return err
		}
		if err := watchmanNeedReviews(cmd.Context(), tx, rows); err != nil {
			return err
		}
		changed, err = db.ArmWatchmanSetTx(tx, rows, instruction)
		return err
	})
	if len(gone) > 0 && watchmanArmFlagAllRunning {
		out.Sessions = slices.DeleteFunc(out.Sessions, func(id int64) bool { return slices.Contains(gone, id) })
		out.Dropped = append(out.Dropped, gone...)
		if err == nil {
			out.FirstTime = len(turnOn) > 0
		}
	}
	if err != nil {
		return err
	}
	// The daemon's upkeep takes the hold and its learner does the backfill,
	// woken now on the first hand-over; arm never runs either.
	var nudge func()
	if changed || turned.Watchman {
		nudge = func() { watchmanArmingNudge(cmd, cfg) }
	}
	watchmanHoldOnPlans(cmd.Context(), database, rows) // before the sync wakes the daemon
	out.synced(watchmanact.SyncArming(cmd.Context(), cfg.WorkspaceDir(), database, armedBefore, nudge))
	watchmanTurnedOn(cmd, cfg, database, turned, out)
	return nil
}

// watchmanArmCheck is what `watchman arm --check` reports last: what learning
// the workbenches first would take, and what is armed now.
func watchmanArmCheck(ctx context.Context, database *db.DB, first []int64, out *watchmanArmJSON) error {
	if out.FirstTime {
		est := &watchman.EstimateStatus{}
		for _, wb := range first {
			e, err := watchman.Estimate(ctx, database, watchmanGit, wb)
			if err != nil {
				return err
			}
			est.Decisions += e.Decisions
			est.NeedLabels += e.NeedLabels
			est.Tokens += e.Tokens
		}
		out.Estimate = est
	}
	arming, err := database.ListWatchmanArming()
	if err != nil {
		return err
	}
	out.Armed = watchman.ArmedEntries(arming)
	return nil
}

// watchmanHoldOnPlans holds the tasks under each armed target of rows on their
// plan, as a hand-over card does. The arm stands without the holds: the
// daemon's pass sets them, for a target that is a task itself too, and its
// drive starts no task that pass did not check.
func watchmanHoldOnPlans(ctx context.Context, database *db.DB, rows []db.WatchmanArming) {
	for _, r := range rows {
		if r.Scope != "target" {
			continue
		}
		if _, err := watchmanact.SetPlanHolds(context.WithoutCancel(ctx), database, r.RefID); err != nil {
			log.Printf("watchman: holding the tasks under target #%d on their plan: %v", r.RefID, err)
		}
	}
}

// watchmanArmBeforeWrite runs between the arm's preparation and its write
// transaction (a test seam for a session finishing in that window).
var watchmanArmBeforeWrite = func() {}

// watchmanStillArmable reads each session row again inside the arm's write
// transaction and returns the ones that finished, are being deleted or moved
// off the workbenches the arm was prepared for since watchmanArmRows, so the
// CLI never reports a session armed that no longer runs, and the workbenches
// of the ones still there. A target row is refused while a session it would
// cover has a silent plugin: one may have started, restarted or moved under
// the target since watchmanArmRows. What comes after the commit is the
// session host's to watch.
func watchmanStillArmable(tx *sql.Tx, rows []db.WatchmanArming, workbenches []int64) (gone, kept []int64, err error) {
	for _, r := range rows {
		if r.Scope == "target" {
			if err := watchmangoal.TargetEnforced(context.Background(), tx, r.RefID); err != nil {
				return nil, nil, err
			}
			continue
		}
		var workbench sql.NullInt64
		err = tx.QueryRow(`SELECT project_id FROM terminal_sessions
			WHERE id = ? AND finished_at IS NULL AND kind <> 'shell' AND `+db.NotDeletingSQL+agentkind.SQLGuarded("kind"), r.RefID).Scan(&workbench)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			gone = append(gone, r.RefID)
		case err != nil:
			return nil, nil, fmt.Errorf("reading session %d: %w", r.RefID, err)
		case !workbench.Valid || !slices.Contains(workbenches, workbench.Int64):
			gone = append(gone, r.RefID)
		default:
			// Restarted since the preparation, and its plugin is not there yet.
			err := watchmangoal.Enforced(context.Background(), tx, r.RefID)
			if errors.Is(err, watchmangoal.ErrSilentAgent) && watchmanArmFlagAllRunning {
				gone = append(gone, r.RefID)
				continue
			}
			if err != nil {
				return nil, nil, err
			}
			kept = append(kept, workbench.Int64)
		}
	}
	return gone, kept, nil
}

// watchmanArmGoal puts the goal of a single row's target in out, and unless
// it is a --check refuses, before anything is written: a hand-over whose
// session is on another target than the file names, or whose goal was
// written since its revision, an arm of anything without a goal (spec
// 2026-12-09-watchman-mode-design §4), and a new one on a project without
// the merge and review choices (HandOver checks those of a hand-over). targets are the rows' targets.
func watchmanArmGoal(ctx context.Context, database *db.DB, rows []db.WatchmanArming, targets []int64, handOver *watchmangoal.HandOverRequest,
	out *watchmanArmJSON) error {
	if !watchmanArmFlagAllRunning {
		goal, err := watchmanTargetGoal(ctx, database, targets[0])
		if err != nil {
			return err
		}
		out.Goal = goal
	}
	if handOver != nil {
		revision := 0
		if out.Goal != nil {
			revision = out.Goal.Revision
		}
		if targets[0] != handOver.TargetID || revision != handOver.Revision {
			return watchmangoal.ErrStale
		}
		return nil
	}
	if watchmanArmFlagCheck {
		return nil
	}
	if err := watchmanNeedGoals(database, rows); err != nil {
		return err
	}
	if err := watchmanNeedMerge(ctx, database, rows); err != nil {
		return err
	}
	return watchmanNeedReviews(ctx, database, rows)
}

// watchmanNeedGoals is ErrEmpty when any of the rows has no goal; with
// --all-running it names the sessions.
func watchmanNeedGoals(q watchmangoal.Querier, rows []db.WatchmanArming) error {
	without, err := watchmangoal.WithoutGoal(q, rows)
	if err != nil || len(without) == 0 {
		return err
	}
	if !watchmanArmFlagAllRunning {
		return watchmangoal.ErrEmpty
	}
	return fmt.Errorf("%w; sessions without one: %s", watchmangoal.ErrEmpty, idList(without))
}

// watchmanNeedMerge is ErrAutoMergeUnset when any of the rows is a new
// hand-over on a project whose owner did not choose who merges; with
// --all-running it names the sessions. It is checked before the review
// choices, as the hand-over sheet asks who merges first.
func watchmanNeedMerge(ctx context.Context, q db.Querier, rows []db.WatchmanArming) error {
	without, err := watchmangoal.WithoutMergeChoice(ctx, q, rows)
	if err != nil || len(without) == 0 {
		return err
	}
	if !watchmanArmFlagAllRunning {
		return watchmangoal.ErrAutoMergeUnset
	}
	return fmt.Errorf("%w; sessions of projects without a choice: %s", watchmangoal.ErrAutoMergeUnset, idList(without))
}

// watchmanNeedReviews is ErrReviewsUnset when any of the rows is a new
// hand-over on a project whose owner did not choose who approves the design,
// the spec and the plan; with --all-running it names the sessions.
func watchmanNeedReviews(ctx context.Context, q db.Querier, rows []db.WatchmanArming) error {
	without, err := watchmangoal.WithoutReviews(ctx, q, rows)
	if err != nil || len(without) == 0 {
		return err
	}
	if !watchmanArmFlagAllRunning {
		return watchmangoal.ErrReviewsUnset
	}
	return fmt.Errorf("%w; sessions of projects without a choice: %s", watchmangoal.ErrReviewsUnset, idList(without))
}

// idList is "12, 14".
func idList(ids []int64) string {
	texts := make([]string, len(ids))
	for i, id := range ids {
		texts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(texts, ", ")
}

// errNoConfirmedSession: `--only` named sessions none of which runs now.
var errNoConfirmedSession = errors.New("none of the confirmed sessions is still running")

// watchmanCheckBusy bounds how long `arm --check` waits for another
// process's lock on the read-only database.
const watchmanCheckBusy = 2 * time.Second

// watchmanArmRows resolves the flags to the arming rows to write, each
// row's target (0 = a session on none) and the workbenches they cover. Only
// a running workbench agent session (not a shell) or a workbench target can
// be armed.
func watchmanArmRows(database *db.DB) (rows []db.WatchmanArming, targets, workbenches []int64, err error) {
	if watchmanArmFlagTarget != 0 {
		wb, err := database.WatchmanTargetWorkbench(watchmanArmFlagTarget)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, nil, fmt.Errorf("there is no target %d", watchmanArmFlagTarget)
		}
		if err != nil {
			return nil, nil, nil, err
		}
		if wb == 0 {
			return nil, nil, nil, fmt.Errorf("target %d is not on a workbench", watchmanArmFlagTarget)
		}
		if err := watchmangoal.TargetEnforced(context.Background(), database, watchmanArmFlagTarget); err != nil {
			return nil, nil, nil, err
		}
		return []db.WatchmanArming{{Scope: "target", RefID: watchmanArmFlagTarget}}, []int64{watchmanArmFlagTarget}, []int64{wb}, nil
	}
	live, err := database.WatchmanLiveSessions()
	if err != nil {
		return nil, nil, nil, err
	}
	var silent error
	for _, s := range live {
		if !watchmanArmFlagAllRunning && s.SessionID != watchmanArmFlagSession {
			continue
		}
		if len(watchmanArmFlagOnly) > 0 && !slices.Contains(watchmanArmFlagOnly, s.SessionID) {
			continue
		}
		// --all-running takes the sessions it can, as with a kind Watchman
		// cannot take; a named one is refused with the reason.
		if err := watchmangoal.Enforced(context.Background(), database, s.SessionID); err != nil {
			if watchmanArmFlagAllRunning && errors.Is(err, watchmangoal.ErrSilentAgent) {
				silent = err
				continue
			}
			return nil, nil, nil, err
		}
		rows = append(rows, db.WatchmanArming{Scope: "session", RefID: s.SessionID})
		targets = append(targets, s.TargetID)
		if !slices.Contains(workbenches, s.WorkbenchID) {
			workbenches = append(workbenches, s.WorkbenchID)
		}
	}
	switch {
	case len(rows) > 0:
		return rows, targets, workbenches, nil
	case watchmanArmFlagAllRunning && len(watchmanArmFlagOnly) > 0:
		return nil, nil, nil, errNoConfirmedSession
	case watchmanArmFlagAllRunning && watchmanArmFlagCheck:
		// --check only reads: no running session is an answer (sessions: []).
		return nil, nil, nil, nil
	case watchmanArmFlagAllRunning && silent != nil:
		return nil, nil, nil, silent
	case watchmanArmFlagAllRunning:
		return nil, nil, nil, errors.New("no running workbench agent session to hand to Watchman")
	default:
		if row, err := database.GetTerminalSession(watchmanArmFlagSession); err == nil && agentkind.Kind(row.Kind).Unguarded() {
			return nil, nil, nil, watchmangoal.ErrUnguarded
		}
		return nil, nil, nil, fmt.Errorf("session %d is not a running workbench agent session", watchmanArmFlagSession)
	}
}

// watchmanTurnedOn follows a committed arm that turned Watchman or Agent
// analytics on: the D21 line, the one-time move of the analytics rows (the
// arm stands when it fails, and the daemon retries it) and the learner's
// wake-up.
func watchmanTurnedOn(cmd *cobra.Command, cfg *config.Config, database *db.DB, turned watchmangoal.TurnedOn, out *watchmanArmJSON) {
	out.AnalyticsTurnedOn, out.LearningStarted = turned.Analytics, turned.Watchman
	if turned.Analytics {
		if !watchmanArmFlagJSON {
			fmt.Fprintln(cmd.OutOrStdout(), watchmanAnalyticsLine)
		}
		path := agentlogdb.PathFor(cfg.DBPath())
		al, err := agentlogdb.Open(path)
		if err == nil {
			err = moveAgentLogRows(cmd, database, al, path)
			al.Close()
		}
		if err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s; the daemon tries again at its next cycle\n", logredact.Full(err))
		}
	}
	if turned.Watchman {
		watchmanLearnerWake(cmd, cfg)
	}
}

func runWatchmanDisarm(cmd *cobra.Command, _ []string) error {
	out := watchmanDisarmJSON{Armed: []watchman.ArmedEntry{}}
	err := watchmanDisarm(cmd, &out)
	out.OK = err == nil
	if err != nil {
		out.Error = logredact.Full(err)
	}
	if watchmanDisarmFlagJSON {
		if werr := writeJSON(cmd.OutOrStdout(), out); werr != nil && err == nil {
			err = werr
		}
		return err
	}
	if err != nil {
		return err
	}
	sidecarWarning(cmd, out.SidecarError)
	w := cmd.OutOrStdout()
	switch {
	case out.ArmedUnknown:
		fmt.Fprintln(w, "Taken back. What Watchman still has could not be read.")
	case len(out.Armed) == 0:
		fmt.Fprintln(w, "Taken back: Watchman has nothing now.")
	default:
		fmt.Fprintf(w, "Taken back. Watchman still has: %s.\n", armedText(out.Armed))
	}
	if line := watchmangoal.ReleasedLine(out.Released); line != "" {
		fmt.Fprintln(w, line)
	}
	if out.StillWith != 0 {
		fmt.Fprintf(w, "Watchman still decides in session %d: session %d covers it.\n", watchmanDisarmFlagSession, out.StillWith)
	}
	if out.HooksWarning != "" {
		fmt.Fprintln(w, out.HooksWarning)
	}
	return nil
}

// watchmanDisarm removes the named arming row (or every row with --all) and
// runs the arming effects; a session's row leaves a copy for
// `arm --undo-take-back`.
func watchmanDisarm(cmd *cobra.Command, out *watchmanDisarmJSON) error {
	if err := refuseUnderAgent("take a session back from Watchman"); err != nil {
		return err
	}
	if !exactlyOne(watchmanDisarmFlagSession != 0, watchmanDisarmFlagTarget != 0, watchmanDisarmFlagAll) {
		return errors.New("name exactly one of --session N, --target N or --all")
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	if watchmanDisarmFlagSession != 0 {
		res, err := watchmangoal.TakeBack(cmd.Context(), watchmanGoalDeps(cmd, cfg, database), watchmanDisarmFlagSession, "cli")
		if err != nil {
			return err
		}
		out.TakenAt = res.TakenAt.UTC().Format(time.RFC3339Nano)
		out.Released, out.StillWith = res.Released, res.CoveredBySession
		out.synced(res.Sync)
		return nil
	}
	armedBefore, err := watchmanact.ArmedRoots(cmd.Context(), database)
	if err != nil {
		return err
	}
	nudge := func() { watchmanArmingNudge(cmd, cfg) }
	if watchmanDisarmFlagAll {
		changed, err := database.ClearWatchmanArming()
		if err != nil {
			return err
		}
		if changed == 0 {
			nudge = nil
		}
	} else {
		ok, released, err := database.DisarmWatchmanTarget(watchmanDisarmFlagTarget)
		if err != nil {
			return err
		}
		out.Released = released
		if !ok {
			return fmt.Errorf("target %d was not handed to Watchman", watchmanDisarmFlagTarget)
		}
	}
	out.synced(watchmanact.SyncArming(cmd.Context(), cfg.WorkspaceDir(), database, armedBefore, nudge))
	return nil
}
