package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/sessioncleanup"
	"watchtower/internal/sessionhost"
)

var workbenchCleanupCmd = &cobra.Command{
	Use:   "cleanup",
	Short: "Plan or remove what a workbench session left behind: merged or pushed worktrees and branches, orphans",
	Long: "Without --apply it only plans: it lists what it would remove and what it keeps and why,\n" +
		"and writes nothing. --session S (default $" + terminalSessionEnv + ") plans that session's\n" +
		"cleanup: the linked worktrees and local branches it created whose work is merged or\n" +
		"pushed, their orphan processes and LaunchServices entries; never uncommitted, unpushed,\n" +
		"in-use or someone else's work (PROJ-18). --apply evaluates afresh and removes what is\n" +
		"eligible now — only the --item keys named, when any — and saves the result on the\n" +
		"session (result_saved / result_error). --workbench N --sweep lists every worktree and\n" +
		"branch of the workbench repository with an owner hint; a sweep applies only named\n" +
		"--item keys and never signals a process. --automatic (with --session) marks a cleanup no\n" +
		"owner asked for: it keeps what the workbench's worktree cleanup mode keeps; --apply with it needs --item. git is never\n" +
		"fetched: fetch first. It also lists the coach's pull-request scratch folders\n" +
		"(<workspace>/coach-pr/*) older than a day; an --apply without --item, outside a\n" +
		"terminal session, removes them.\n" +
		"--processes (with --session and --json) only lists the processes that keep the session's\n" +
		"worktrees, whose they are and which may be stopped. --stop-process KEY (repeatable, with\n" +
		"--apply, without --item) stops those the owner confirmed (SIGTERM, a shell SIGHUP too,\n" +
		"never SIGKILL) and then applies; the result's stopped list says what became of each. Both\n" +
		"are the owner's: refused inside a terminal session, with --sweep and with --automatic.\n" +
		"Exit codes: 0 done (kept items are not a failure), 1 could not plan, 2 usage.",
	Args: cobra.NoArgs,
	RunE: runWorkbenchCleanup,
}

// cleanupFlags are the command's flags (spec §4).
type cleanupFlags struct {
	session, workbench                 int64
	sweep, apply, noSize, json, stream bool
	automatic                          bool
	items, worktrees, branches         []string
	liveSessions                       []int64
	processes                          bool
	stopProcesses                      []string
}

var workbenchCleanupFlags cleanupFlags

func init() {
	c := workbenchCleanupCmd
	f := &workbenchCleanupFlags
	c.Flags().Int64Var(&f.workbench, workbenchFlag, 0, "workbench id: required with --sweep; the session must belong to it")
	fs := c.Flags()
	fs.Int64Var(&f.session, "session", 0, "terminal session id (default $"+terminalSessionEnv+")")
	fs.BoolVar(&f.sweep, "sweep", false, "list every worktree and branch of the workbench repository")
	fs.BoolVar(&f.apply, "apply", false, "remove what is eligible now (default: plan only, nothing written)")
	fs.StringArrayVar(&f.items, "item", nil, "item key to apply (repeatable; a sweep needs at least one)")
	fs.StringArrayVar(&f.worktrees, "worktree", nil, "a worktree root the session created (repeatable)")
	fs.StringArrayVar(&f.branches, "branch", nil, "a local branch the session created (repeatable)")
	fs.Int64SliceVar(&f.liveSessions, "live-session", nil, "a terminal session that is live in the Desktop (repeatable)")
	fs.BoolVar(&f.noSize, "no-size", false, "do not measure worktree sizes")
	fs.BoolVar(&f.automatic, "automatic", false, "a session cleanup no owner asked for: obey the workbench's worktree cleanup mode")
	fs.BoolVar(&f.json, "json", false, "output JSON")
	fs.BoolVar(&f.stream, "stream", false, "with --json: one JSON line per event, then a done line with the result")
	fs.BoolVar(&f.processes, "processes", false, "with --json: only list the processes that keep the session's worktrees")
	fs.StringArrayVar(&f.stopProcesses, "stop-process", nil, "with --apply: the key of a listed process to stop first (repeatable)")
	workbenchCmd.AddCommand(c)
}

// cleanupDeps are a cleanup's collaborators over database; tests replace
// it to fake the process scan.
var cleanupDeps = func(database *db.DB) sessioncleanup.Deps {
	return sessioncleanup.Deps{
		Git:     sessioncleanup.SystemGit{},
		DB:      sessioncleanup.DBStore{DB: database},
		Procs:   sessioncleanup.SystemProcs{},
		Sizer:   sessioncleanup.DiskSizer{},
		LS:      sessioncleanup.SystemLaunchServices{},
		Results: database,
		// The projects directory the session feed reads (the Claude module's home + /projects).
		ClaudeProjects: func() string { return sessioncleanup.ClaudeProjectsDir(agentsClaudeDir()) },
		Lock:           workbenchCleanupLock,
	}
}

// cleanupLockWait bounds how long an apply waits for another cleanup of
// the same repository (the daemon's automatic one, #2131) to end: well
// under the Desktop's 10-minute limit on its background apply.
const cleanupLockWait = 5 * time.Minute

// errCleanupBusy is a lock wait that ended with another cleanup of the
// repository still running (its text the CLI's error).
var errCleanupBusy = errors.New("another cleanup of this repository is still running")

// cleanupLockNotice is the stderr line of an apply that has to wait.
const cleanupLockNotice = "watchtower: waiting for another cleanup of this repository to finish…"

// workbenchCleanupLock takes the repository's cross-process cleanup lock
// beside the active workspace's database (sessioncleanup.LockPath). When
// another cleanup holds it, it says so on stderr once and waits at most
// cleanupLockWait.
func workbenchCleanupLock(ctx context.Context, repo string) (func(), error) {
	cfg, err := loadWorkbenchCLIConfig()
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	return waitCleanupLock(ctx, sessioncleanup.LockPath(cfg.DBPath(), repo), os.Stderr, cleanupLockWait)
}

// waitCleanupLock takes the lock at path at once when it is free; else it
// writes cleanupLockNotice to notice and waits up to wait.
func waitCleanupLock(ctx context.Context, path string, notice io.Writer, wait time.Duration) (func(), error) {
	unlock, ok, err := fsutil.TryLockFile(path)
	if err != nil {
		return nil, fmt.Errorf("taking the cleanup lock: %w", err)
	}
	if ok {
		return unlock, nil
	}
	fmt.Fprintln(notice, cleanupLockNotice)
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	unlock, err = fsutil.LockFile(wctx, path)
	if err != nil {
		// Busy only when the wait itself ran out with the caller still
		// waiting; a failed lock call or a caller that gave up is itself.
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, fmt.Errorf("%w: %w", errCleanupBusy, err)
		}
		return nil, fmt.Errorf("waiting for the cleanup lock: %w", err)
	}
	return unlock, nil
}

// cleanupLegacyLive is the rows of this workspace still live in an earlier
// darwin session host (#3134; none off darwin). A var for the tests.
var cleanupLegacyLive = func(ctx context.Context) ([]int64, error) {
	cfg, err := loadWorkbenchCLIConfig()
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	primary, err := sessionhost.DefaultSocket()
	if err != nil {
		// An unusable socket folder: no earlier host to ask.
		return nil, nil
	}
	runs, err := sessionhost.LegacyLive(ctx, sessionhost.LegacySockets(primary), sessionhost.Scope(cfg.DBPath()))
	if err != nil {
		return nil, fmt.Errorf("reading the live sessions: %w", err)
	}
	ids := make([]int64, 0, len(runs))
	for _, r := range runs {
		ids = append(ids, r.Info.Row)
	}
	return ids, nil
}

// addLegacyLive adds the rows live in an earlier darwin session host to the
// request's live sessions (#3134).
func addLegacyLive(ctx context.Context, req *sessioncleanup.Request) error {
	legacy, err := cleanupLegacyLive(ctx)
	if err != nil {
		return err
	}
	req.LiveSessions = append(req.LiveSessions, legacy...)
	return nil
}

func runWorkbenchCleanup(cmd *cobra.Command, _ []string) error {
	f := workbenchCleanupFlags
	req, err := cleanupRequest(f, cmd.Flags().Changed("session"), os.LookupEnv)
	if err != nil {
		return err
	}
	database, dbPath, err := openCleanupDB(f.apply)
	if err != nil {
		return err
	}
	defer database.Close()
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	// The Desktop's --live-session list knows only its own session host: a
	// row still live in an earlier darwin host (#3134) is live too, and one
	// that cannot be asked stops the cleanup rather than read as ended.
	if err := addLegacyLive(ctx, &req); err != nil {
		return err
	}
	deps := cleanupDeps(database)
	// Read only by the listing and the stop of holding processes.
	deps.SessionOf = cleanupSessionReads(dbPath)
	if f.processes {
		return writeCleanupHolders(ctx, cmd.OutOrStdout(), deps, req)
	}
	var stream *streamObserver
	if f.stream {
		stream = newStreamObserver(cmd.OutOrStdout())
		req.Observer = stream
	}
	res, err := runCleanup(ctx, deps, req, f)
	if err != nil {
		if !f.json { // the app's JSON and stream outputs stay the failure only
			printStoppedProcesses(cmd.ErrOrStderr(), res.Stopped)
		}
		return err
	}
	if stream != nil { // the Desktop's stream: its pinned shape, no coach scratch folders or launch files (the daemon's pass removes those)
		return stream.done(res)
	}
	scratch := coachScratchStep(cmd.ErrOrStderr(), f, req.CallerSessionID, time.Now())
	launchFiles := launchFilesStep(cmd.ErrOrStderr(), f, req.CallerSessionID, dbPath, database)
	if f.json {
		return writeJSON(cmd.OutOrStdout(), cleanupJSON{Result: res, CoachScratch: scratch, LaunchFiles: launchFiles})
	}
	printCleanupResult(cmd.OutOrStdout(), res)
	printCoachScratch(cmd.OutOrStdout(), scratch, f.apply)
	for _, p := range launchFiles {
		fmt.Fprintf(cmd.OutOrStdout(), "  %-7s %-8s %s — an ended session's launch file\n", "removed", "launch", p)
	}
	return nil
}

// cleanupBusyTimeout is how long a statement waits out another process's
// write lock.
const cleanupBusyTimeout = 5 * time.Second

// openCleanupDB opens the active workspace's database without creating the
// file or migrating it: read-only for a plan (db.OpenExisting), read-write
// only for --apply, which saves the result (db.OpenExistingRW). A schema
// without the 00111 cleanup columns, or without the worktree cleanup
// settings of 00235 (projects.worktree_cleanup, workbench_cache_folders —
// the cleanup reads them too, #2987), is refused, so an older database
// fails clearly, unchanged, instead of on the first query. The path is the
// opened database's.
func openCleanupDB(apply bool) (*db.DB, string, error) {
	cfg, err := loadWorkbenchCLIConfig()
	if err != nil {
		return nil, "", fmt.Errorf("loading config: %w", err)
	}
	open := db.OpenExisting
	if apply {
		open = db.OpenExistingRW
	}
	database, err := open(cfg.DBPath(), cleanupBusyTimeout)
	if err != nil {
		return nil, "", err
	}
	ok, err := database.HasColumns("terminal_sessions", "cleanup_result", "cleanup_at")
	if err == nil && ok {
		ok, err = database.HasColumns("terminal_session_worktrees", "session_id", "root", "branch", "first_at")
	}
	if err == nil && !ok {
		err = errors.New("the database predates session cleanup (migration 00111): open the Watchtower app to upgrade it")
	}
	if err == nil {
		ok, err = database.HasColumns("projects", "worktree_cleanup")
		if err == nil && ok {
			ok, err = database.HasTable("workbench_cache_folders")
		}
		if err == nil && !ok {
			err = errors.New("the database predates the worktree cleanup settings (migration 00235): open the Watchtower app to upgrade it")
		}
	}
	if err != nil {
		database.Close()
		return nil, "", err
	}
	return database, cfg.DBPath(), nil
}

// cleanupRequest checks the flags and builds the request. The calling
// agent's session comes from the environment; a value there that is not a
// session id (empty and whitespace included) is a usage error, never read as
// "no caller".
func cleanupRequest(f cleanupFlags, sessionGiven bool, lookupEnv func(string) (string, bool)) (sessioncleanup.Request, error) {
	caller, err := envTerminalSession(lookupEnv)
	if err != nil {
		return sessioncleanup.Request{}, err
	}
	if err := checkCleanupFlags(f, sessionGiven); err != nil {
		return sessioncleanup.Request{}, err
	}
	if err := checkCallerScope(f, sessionGiven, caller); err != nil {
		return sessioncleanup.Request{}, err
	}
	req := sessioncleanup.Request{
		WorkbenchID: f.workbench, Sweep: f.sweep, CallerSessionID: caller, LiveSessions: f.liveSessions,
		DeclaredWorktrees: f.worktrees, DeclaredBranches: f.branches, NoSize: f.noSize,
		// The Desktop's cleanup of a placed session whose agent exited
		// (#2987 §3.1). The plan and the apply runs each read the mode
		// afresh, so the apply's read wins over a switch in between.
		Automatic: f.automatic,
		// An apply that names no item, of an ended session, outside a
		// terminal session, also drops the build output of the worktrees
		// it keeps (#2131); sessioncleanup checks the rest.
		PruneBuilds: f.apply && len(f.items) == 0,
		// The only place that sets them: no other cleanup stops a holder.
		StopProcesses: f.stopProcesses,
	}
	if f.sweep {
		return req, nil
	}
	req.SessionID = caller
	if sessionGiven {
		req.SessionID = f.session
	}
	if req.SessionID <= 0 {
		return req, usageError("cleanup needs a session or --workbench with --sweep")
	}
	return req, nil
}

// envTerminalSession is $WATCHTOWER_TERMINAL_SESSION_ID; 0 only when the
// variable is absent. Present but empty, whitespace or not a positive id, it
// fails closed (a usage error): a caller session is set but unreadable, and
// reading it as "no caller" would lift the caller-scope guard (PROJ-18).
func envTerminalSession(lookupEnv func(string) (string, bool)) (int64, error) {
	raw, present := lookupEnv(terminalSessionEnv)
	if !present {
		return 0, nil
	}
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0, usageError("%s=%q is set but is not a terminal session id", terminalSessionEnv, raw)
	}
	return id, nil
}

// checkCallerScope confines a caller inside an agent's terminal session
// ($WATCHTOWER_TERMINAL_SESSION_ID set — where the auto-approved allow rule
// applies, spec §4) to that same session: another --session and a sweep are
// refused; a --workbench other than the session's is refused by the plan
// (sessioncleanup.ErrWrongWorkbench). Sweeps and other sessions are the
// Desktop's, which runs the command without that variable.
func checkCallerScope(f cleanupFlags, sessionGiven bool, caller int64) error {
	switch {
	case caller == 0:
		return nil
	case f.processes || len(f.stopProcesses) > 0:
		return usageError("inside terminal session %d processes are neither listed nor stopped: that is the owner's, from the Watchtower app", caller)
	case f.sweep:
		return usageError("inside terminal session %d a sweep is refused: sweeps run from the Watchtower app", caller)
	case sessionGiven && f.session != caller:
		return usageError("inside terminal session %d only that session can be cleaned up, not session %d", caller, f.session)
	}
	return nil
}

// checkCleanupFlags refuses the flag combinations spec §4 does not have.
func checkCleanupFlags(f cleanupFlags, sessionGiven bool) error {
	if err := checkProcessFlags(f, sessionGiven); err != nil {
		return err
	}
	switch {
	case f.stream && !f.json:
		return usageError("--stream needs --json")
	case f.workbench < 0 || (sessionGiven && f.session <= 0):
		return usageError("--session and --workbench take a positive id")
	case len(f.items) > 0 && !f.apply:
		return usageError("--item names what to apply: it needs --apply")
	case f.automatic && f.apply && len(f.items) == 0:
		// An unnamed apply also prunes builds and the coach's scratch
		// folders: more than a placed session's own worktree and branch.
		return usageError("--automatic --apply applies only named items: pass --item")
	case f.sweep:
		return checkSweepFlags(f, sessionGiven)
	}
	return nil
}

// checkSweepFlags: a sweep is of one workbench, declares nothing and
// applies only named items.
func checkSweepFlags(f cleanupFlags, sessionGiven bool) error {
	switch {
	case f.workbench == 0:
		return usageError("--sweep needs --workbench")
	case sessionGiven:
		return usageError("--sweep covers the whole workbench: drop --session")
	case f.automatic:
		return usageError("--automatic is a session's cleanup: the owner's sweep ignores the cleanup mode")
	case len(f.worktrees)+len(f.branches) > 0:
		return usageError("--worktree and --branch declare a session's work: they do not go with --sweep")
	case f.apply && len(f.items) == 0:
		return usageError("a sweep applies only named items: pass --item")
	}
	return nil
}

// runCleanup plans, or applies with --apply; Apply saves a session's
// result itself (Deps.Results).
func runCleanup(ctx context.Context, deps sessioncleanup.Deps, req sessioncleanup.Request, f cleanupFlags) (sessioncleanup.Result, error) {
	if f.apply {
		res, err := sessioncleanup.Apply(ctx, deps, req, f.items)
		return res, cleanupFailure(err)
	}
	res, err := sessioncleanup.PlanResult(ctx, deps, req)
	return res, cleanupFailure(err)
}

// cleanupFailure is exit 1 (could not plan), or 2 for a wrong id — an
// unknown or standalone session, an unknown workbench, a session of another
// workbench — or a sweep without items. The plan checks the ids itself
// before anything is done.
func cleanupFailure(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, sessioncleanup.ErrSweepNeedsItems), errors.Is(err, sessioncleanup.ErrWrongWorkbench),
		errors.Is(err, sessioncleanup.ErrStandaloneSession), errors.Is(err, db.ErrTerminalSessionNotFound),
		errors.Is(err, db.ErrWorkbenchNotFound):
		return usageError("%v", err)
	case errors.Is(err, sessioncleanup.ErrNoGit):
		return fmt.Errorf("cleanup: no git found, nothing was planned: %w", err)
	}
	return fmt.Errorf("cleanup: %w", err)
}

// printCleanupResult prints the result as lines: a header, one line per
// item with its reason, the summary and, after a session apply, whether
// the result was saved.
func printCleanupResult(w io.Writer, r sessioncleanup.Result) {
	fmt.Fprintln(w, cleanupHeader(r))
	for _, it := range r.Items {
		fmt.Fprintln(w, "  "+cleanupItemLine(it))
	}
	printStoppedProcesses(w, r.Stopped)
	fmt.Fprintln(w, r.Summary)
	if r.Mode != sessioncleanup.ModeApply || r.Sweep {
		return
	}
	if r.ResultSaved {
		fmt.Fprintln(w, "result saved on the session")
	} else {
		fmt.Fprintln(w, "result not saved: "+r.ResultError)
	}
}

func cleanupHeader(r sessioncleanup.Result) string {
	what := "Cleanup plan"
	if r.Mode == sessioncleanup.ModeApply {
		what = "Cleanup"
	}
	if r.Sweep {
		return fmt.Sprintf("%s: sweep of workbench %d", what, r.WorkbenchID)
	}
	return fmt.Sprintf("%s: session %d, workbench %d", what, r.SessionID, r.WorkbenchID)
}

// cleanupItemLine is "remove  worktree  x [feat/x] ~12 GB — reason: detail".
func cleanupItemLine(it sessioncleanup.Item) string {
	status := it.Action
	switch {
	case it.Done:
		status = "removed"
	case it.Error != "":
		status = "failed"
	}
	line := fmt.Sprintf("%-7s %-8s %s", status, it.Kind, it.Name)
	detail := it.Detail
	switch it.Kind {
	case sessioncleanup.KindWorktree:
		line += cleanupWorktreeExtras(it)
	case sessioncleanup.KindLeftover:
		if tag, ok := leftoverTags[detail]; ok {
			line += " (" + tag + ")"
			detail = ""
		}
		if it.Action == sessioncleanup.ActionRemove {
			line += cleanupSizeText(it) // a kept leftover is not measured
		}
		if it.ModifiedAt != "" {
			line += " changed " + it.ModifiedAt
		}
	case sessioncleanup.KindBranch, sessioncleanup.KindProcess, sessioncleanup.KindLsreg: // no extras
	}
	if it.Reason != "" {
		line += " — " + sessioncleanup.ReasonPhrase(it.Reason)
	}
	if detail != "" {
		line += ": " + detail
	}
	if it.Error != "" {
		line += " (error: " + it.Error + ")"
	}
	return line + cleanupOwnerText(it.Owner)
}

// leftoverTags are a leftover's Detail tags in words; any other detail (an
// apply's re-check) is printed as the reason's detail.
var leftoverTags = map[string]string{
	"dir": "folder", "file": "file", "link": "link",
	"former_worktree": "former worktree", "interrupted_removal": "interrupted removal",
}

func cleanupWorktreeExtras(it sessioncleanup.Item) string {
	s := ""
	if it.Branch != "" {
		s += " [" + it.Branch + "]"
	}
	return s + cleanupSizeText(it)
}

// cleanupSizeText is " ~12 GB", or " (size unknown)" for an item that was
// not measured.
func cleanupSizeText(it sessioncleanup.Item) string {
	if it.BytesKnown {
		return " ~" + sessioncleanup.SizeText(it.Bytes)
	}
	return " (size unknown)"
}

func cleanupOwnerText(o *sessioncleanup.OwnerHint) string {
	switch {
	case o == nil:
		return ""
	case o.Unknown:
		return " (owner unknown)"
	case o.Title != "":
		return fmt.Sprintf(" (owner: session %d %q)", o.SessionID, o.Title)
	}
	return fmt.Sprintf(" (owner: session %d)", o.SessionID)
}
