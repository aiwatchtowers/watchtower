package sessionstart

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"watchtower/internal/agentkind"
	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/harness"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/workbenchcheck"
	"watchtower/internal/workbenchfolders"
	"watchtower/internal/workbenchgit"
)

// Start states (StartResult.State and `workbench session start --json`):
// the row exists and its placement and launch still run (instant start,
// #942), the launch went to session-host, or it did not run (the reason is
// in the row's agent_error).
const (
	StateStarting = "starting"
	StateRunning  = "running"
	StateFailed   = "failed"
)

// PlanFirstSuffix follows a new session's first prompt when the phone asks
// for a plan first (TerminalLaunch.planFirstSuffix).
const PlanFirstSuffix = "Plan first: put the plan on the board, then ask me with ask_owner before you change any code."

// Launch size of a detached session: the Desktop's pane resizes it when it
// attaches.
const (
	launchCols = 80
	launchRows = 24
)

// ErrAlreadyLaunched refuses a Finish of a row the host already runs.
var ErrAlreadyLaunched = errors.New("the session is already running")

// DefaultLaunchWatch is how long the hub's port watches a new launch for an
// exit 127 (the login shell found no agent binary) before it answers the
// phone (SessionStartStopHandlers.defaultLaunchWatch); launchWatchStep is
// its poll.
const (
	DefaultLaunchWatch = 3 * time.Second
	launchWatchStep    = 100 * time.Millisecond
)

// Deps is what a start or stop runs against. DB is the workspace database,
// DBPath its file (the session-host scope is derived from it), Socket the
// host socket ("" = sessionhost.DefaultSocket, which honours
// WATCHTOWER_SESSION_HOST_SOCKET) and CLIPath the watchtower binary
// sessionhost.Ensure starts a host with ("" = this executable). Clock nil is
// time.Now.
type Deps struct {
	DB                      *db.DB
	Socket, CLIPath, DBPath string
	Clock                   func() time.Time
	// LegacySockets are earlier darwin host sockets a live run of a row may
	// still sit in (#3134, legacy.go): asked, never started. nil with Socket
	// "" = sessionhost.LegacySockets of the default socket; nil with Socket
	// set = none.
	LegacySockets []string

	// Env are the NAME=value entries every launch gets besides its own: a
	// config file other than the default one, which the owner's own shell
	// sees too, unless the profile names another.
	Env []string
	// ConfigPath is the config file of the process that starts a session,
	// the default one included: an agent's hooks and MCP server judge by it,
	// whatever the owner's profile exports (Spec.WithConfigFile).
	ConfigPath string
	// Shell is the owner's login shell ("" = $SHELL, else FallbackShell).
	Shell string
	// DefaultAgent is `workbench.default_agent` for a start that names no
	// agent (nil or "" = Claude; an id no agent kind has refuses the start).
	DefaultAgent func() agentkind.Kind
	// LaunchArgs is `workbench launch-args --agent <agent>` for the
	// workbench (harness.CLILauncher); harness.ErrBinaryNotFound or
	// devpack.ErrCodexNotFound when the agent has no binary. nil = an agent
	// launched that way cannot be (not found).
	LaunchArgs func(ctx context.Context, agent agentkind.Kind, workbenchID int64) (devpack.LaunchArgs, error)
	// LaunchHost is what a launch whose flags are made per session needs
	// (harness.PerSessionLaunch, session_args.go); nil = such an agent
	// cannot be launched (not found).
	LaunchHost func() (LaunchHost, error)
	// LoginEnv is the owner's login shell environment for an agent's session
	// files (harness.PrepareInput.LoginEnv); nil reads this process's.
	LoginEnv func() map[string]string
	// Brief builds the workbench brief of a session about to launch, for an
	// agent that takes it from a file of its session and not from a hook
	// (harness.PrepareInput.Brief). It never fails: a brief that cannot be
	// built is a line that says so. The slow parts are done, within their own
	// bound (seconds), when it returns: it is called outside the workbench's
	// placement lock. The function it returns, called once the session has its
	// folder, reads that folder's rules and gives the text. nil = such an
	// agent starts without one.
	Brief func(ctx context.Context, d *db.DB, r BriefRequest) func() string
	// Integrate installs the workbench integration in a worktree a start
	// just made (`workbench worktree create`'s install: the skill, the
	// hooks and its own `claude mcp add`); nil installs nothing.
	Integrate func(ctx context.Context, workbenchID int64, folder string, agent agentkind.Kind) error
	// InstallFiles installs the workbench integration in a claimed spare
	// (#2544): the files and hooks alone — the spare's prep registered the
	// MCP server and trusted codex's hooks, so no claude or codex process
	// runs on the click path. nil installs nothing.
	InstallFiles func(ctx context.Context, workbenchID int64, folder string, agent agentkind.Kind) error
	// PrepareSpare starts the build of the workbench's next spare worktree
	// in the background (`workbench worktree spare`, detached, not waited
	// for); called after an agent start of a git workbench whose launch
	// passed. nil prepares none.
	PrepareSpare func(workbenchID int64)
	// Reinstall puts workbench workbenchID's integration in dir, a place a
	// launch found installed for another workbench (EnsureInstall), after
	// taking out the install of each of stale (ids whose workbench is
	// gone); nil skips the backstop.
	Reinstall func(ctx context.Context, workbenchID int64, dir string, agent agentkind.Kind, stale []int64) error
	// GuardFolder rewrites Watchman's sidecar and puts his git hooks in
	// folder, the one a session of his is about to start in (guardCovered);
	// nil leaves both to the daemon's upkeep. The start logs its error, so
	// Error() names no local path.
	GuardFolder func(ctx context.Context, folder string) error
	// SkillKnowsGroups reports whether the folder's agent skill knows the
	// group work-on prompt (`integrate status`); nil = it does (the shipped
	// skill does, as the Desktop assumes while the status is unknown).
	SkillKnowsGroups func(ctx context.Context, workbenchID int64, agent agentkind.Kind) bool
	// LaunchWatch, when positive, watches a launch that long: an exit 127
	// is *handlers.AgentNotFoundError (the phone's claude_not_found /
	// codex_not_found), a run that ended without marking itself
	// ErrRunNotMarked, any other exit the session's own end.
	LaunchWatch time.Duration
	// Hidden is the session ids waiting in the Desktop's Undo batch
	// (PROJ-17): an open_existing start never reopens one and starts a new
	// session instead. nil = none.
	Hidden func() map[int64]bool

	// host leases a session-host client (the port's own; nil = dial one
	// per call).
	host func(ctx context.Context) (*sessionhost.Client, func(error), error)
	// wake narrows a reopen to the deliverer's wake (Port.Wake); nil for
	// every other open.
	wake *WakeGuard
	// watchLater takes over a reopen's launch watch, so that the reopen
	// answers before it (Port.startEarly); false = not taken, the reopen
	// watches itself. nil = every other open.
	watchLater func(row int64, watch func(ctx context.Context) error) bool
	// unsettled is told that a launch watch ended without its outcome on the
	// row: it was cut by its context, the host could not be read before the
	// run's exit was seen, or its failure could not be written
	// (Port.startEarly). nil = every other start.
	unsettled func()
	// beforeWatchPoll runs before each look of watchLaunch, for tests.
	beforeWatchPoll func(row int64)
	// beforeHost runs right before the host is asked for a launch, for tests.
	beforeHost func(row int64)
	// gitRun runs the placement's git (nil = a real process); the tests'
	// recorder.
	gitRun workbenchcheck.Runner
}

// BriefRequest is the session Deps.Brief is for.
type BriefRequest struct {
	Workbench, Row int64
	Agent          string
}

// brief is Brief for a launch of row; its text is "" for an agent that takes
// none from a file of its session.
func (d Deps) brief(ctx context.Context, wb, row int64, agent agentkind.Kind) func() string {
	if d.Brief == nil || !preparesSession(agent) {
		return func() string { return "" }
	}
	return d.Brief(ctx, d.DB, BriefRequest{Workbench: wb, Row: row, Agent: string(agent)})
}

func (d Deps) now() time.Time {
	if d.Clock != nil {
		return d.Clock()
	}
	return time.Now()
}

// socket is d.Socket, else sessionhost.DefaultSocket (an unusable Linux
// socket folder is its ErrRunDirUnusable error).
func (d Deps) socket() (string, error) {
	if d.Socket != "" {
		return d.Socket, nil
	}
	return sessionhost.DefaultSocket()
}

func (d Deps) scope() string { return sessionhost.Scope(d.DBPath) }

// lease is a client for one call: the port's, or a new connection (the host
// started first when none answers) closed on release.
func (d Deps) lease(ctx context.Context) (*sessionhost.Client, func(error), error) {
	if d.host != nil {
		return d.host(ctx)
	}
	socket, err := d.socket()
	if err != nil {
		return nil, nil, err
	}
	c, err := dialHost(ctx, socket, d.CLIPath)
	if err != nil {
		return nil, nil, err
	}
	return c, func(error) { _ = c.Close() }, nil
}

// probeHost reaches the host (started first when none answers, as a lease
// does) and lets go: a start that must not leave a row behind when the host
// is down asks before it writes one.
func (d Deps) probeHost(ctx context.Context) error {
	_, done, err := d.lease(ctx)
	if err != nil {
		return err
	}
	done(nil)
	return nil
}

// dialHost makes sure a host answers on socket (starting `exe session-host`
// when none does) and connects to it.
func dialHost(ctx context.Context, socket, exe string) (*sessionhost.Client, error) {
	if exe == "" {
		self, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("locating the watchtower binary: %w", err)
		}
		exe = self
	}
	if err := sessionhost.Ensure(ctx, socket, exe); err != nil {
		return nil, fmt.Errorf("the session host is not running: %w", err)
	}
	c, err := sessionhost.Dial(ctx, socket)
	if err != nil {
		return nil, fmt.Errorf("the session host is not running: %w", err)
	}
	return c, nil
}

// unplacedError is an unattended start that got no worktree. GitWords is its
// message with git's words: watchmanact stores it as a park's reason.
type unplacedError struct{ error }

func (e *unplacedError) GitWords() string { return logredact.Full(e.error) }
func (e *unplacedError) Unwrap() error    { return e.error }

// Start refusals of a folder or a parent (spec 2026-11-18 §6.5, §7), as
// *workbenchfolders.Refusal ("<code>: <sentence>", D42) beside its own
// not_found and folder_removed.
const (
	CodeNotInstalled     = "not_installed"
	CodeFolderMissing    = "folder_missing"
	CodeNotSameWorkbench = "not_same_workbench"
)

// workbenchRow is what a start reads of its workbench and of the bench
// folder the session starts for: folder is that folder's path (the home
// folder's is projects.folder_path), home whether it is the home folder.
type workbenchRow struct {
	id     int64
	setup  string
	folder string
	bench  db.WorkbenchFolder
	home   bool
}

// loadWorkbench reads workbench id and its folder folderID (0 = the home
// folder): not_found when the folder is not one of the bench's,
// folder_removed when it left the bench.
func loadWorkbench(ctx context.Context, q *db.DB, id, folderID int64) (workbenchRow, error) {
	w := workbenchRow{id: id}
	var homePath string
	err := q.QueryRowContext(ctx, `SELECT folder_path, worktree_setup FROM projects WHERE id = ?`, id).Scan(&homePath, &w.setup)
	if errors.Is(err, sql.ErrNoRows) {
		return w, fmt.Errorf("workbench %d: %w", id, db.ErrWorkbenchNotFound)
	}
	if err != nil {
		return w, fmt.Errorf("reading workbench %d: %w", id, err)
	}
	ref := ""
	if folderID != 0 {
		ref = strconv.FormatInt(folderID, 10)
	}
	if w.bench, err = workbenchfolders.Resolve(ctx, q, id, ref); err != nil {
		// Finish names the folder by id: a legacy bench's fallback home
		// (removed, no live folder) still starts there, as Resolve("") does.
		var refused *workbenchfolders.Refusal
		if !errors.As(err, &refused) || refused.Code != workbenchfolders.CodeFolderRemoved || !fallbackHome(ctx, q, id, w.bench) {
			return w, err //nolint:wrapcheck // a Refusal or db's message naming the workbench
		}
	}
	w.folder, w.home = w.bench.FolderPath, strings.EqualFold(w.bench.FolderPath, homePath)
	if w.home {
		w.folder = homePath // the row's folder_path exactly as before
	}
	return w, nil
}

// fallbackHome reports whether f, removed, is still workbench wb's home
// (workbenchfolders.IsFallbackHome and db.HomeFolder's pick); a read error is
// logged by class and counts as no.
func fallbackHome(ctx context.Context, q *db.DB, wb int64, f db.WorkbenchFolder) bool {
	if f.WorkbenchID != wb {
		return false
	}
	fallback, err := workbenchfolders.IsFallbackHome(ctx, q, f)
	if err != nil {
		log.Printf("sessionstart: workbench %d: the fallback home could not be read (%s)", wb, errClass(err))
		return false
	}
	if !fallback {
		return false
	}
	home, err := q.HomeFolderID(ctx, wb)
	return err == nil && home == f.ID
}

// onDisk refuses a folder that is not on disk any more, or is no folder
// (folder_missing). One that could not be read (permissions, I/O) is an
// ordinary error: it may well be there.
func (w workbenchRow) onDisk() error {
	info, err := os.Stat(w.folder)
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
		return fmt.Errorf("reading the folder of %s: %w", w.bench.Name, err)
	}
	if err != nil || !info.IsDir() {
		return &workbenchfolders.Refusal{Code: CodeFolderMissing, Folder: &w.bench,
			Detail: fmt.Sprintf("%s is not at %s any more. Locate it or remove it from the bench.", w.bench.Name, w.folder)}
	}
	return nil
}

// CheckFolder is the start's folder check (loadWorkbench, then
// checkFolder) for workbench wb's folder folderID (0 = home), run by a
// caller that must refuse before an effect a start would not undo (the
// Watchman chat's restart_session checks it before its stop). sub is a
// start with a parent session.
func CheckFolder(ctx context.Context, q *db.DB, wb, folderID int64, sub bool) error {
	w, err := loadWorkbench(ctx, q, wb, folderID)
	if err != nil {
		return err
	}
	return w.checkFolder(sub)
}

// checkFolder refuses a start in a folder that is not on disk
// (folder_missing) or has no Watchtower install for the workbench
// (not_installed). An ordinary start in the home folder starts as it always
// did; a sub-session (sub) needs the install in every folder, home included:
// its parent relies on the hooks for its finish line and messages (spec §6.5).
func (w workbenchRow) checkFolder(sub bool) error {
	if err := w.onDisk(); err != nil {
		return err
	}
	if w.home && !sub {
		return nil
	}
	ok, err := devpack.HasCoreStateHooks(w.folder, w.id)
	if err != nil {
		return fmt.Errorf("reading Watchtower's install in %s: %w", w.bench.Name, err)
	}
	if !ok {
		return &workbenchfolders.Refusal{Code: CodeNotInstalled, Folder: &w.bench,
			Detail: "Install Watchtower in " + w.bench.Name + " first"}
	}
	return nil
}

// targetRow is a start's target: its text and whether it is a group (it has
// sub-targets on its workbench).
type targetRow struct {
	id      int64
	text    string
	isGroup bool
}

// loadTarget reads a target on workbench wb's board; handlers.ErrStartNotOnBoard
// when it is gone or on another board (or none).
func loadTarget(ctx context.Context, q db.Querier, id, wb int64) (targetRow, error) {
	t := targetRow{id: id}
	var project sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT text, project_id FROM targets WHERE id = ?`, id).Scan(&t.text, &project)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (!project.Valid || project.Int64 != wb)) {
		return t, handlers.ErrStartNotOnBoard
	}
	if err != nil {
		return t, fmt.Errorf("reading target %d: %w", id, err)
	}
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM targets WHERE parent_id = ? AND project_id = ?)`, id, wb).
		Scan(&t.isGroup)
	if err != nil {
		return t, fmt.Errorf("reading target %d: %w", id, err)
	}
	return t, nil
}

// One process's starts in flight: the targets being started (a second start
// of one is refused, ErrStartInProgress), the rows still being placed and
// launched (they count as agents in the folder for a later start, by id), and
// one placement turn per workbench.
var inFlight = struct {
	sync.Mutex
	targets map[int64]bool
	rows    map[int64]startingRow
	turns   map[int64]*sync.Mutex
}{targets: map[int64]bool{}, rows: map[int64]startingRow{}, turns: map[int64]*sync.Mutex{}}

type startingRow struct {
	workbench, benchFolder int64
	folder, branch         string
}

func beginTarget(id int64) bool {
	inFlight.Lock()
	defer inFlight.Unlock()
	if inFlight.targets[id] {
		return false
	}
	inFlight.targets[id] = true
	return true
}

func endTarget(id int64) {
	inFlight.Lock()
	defer inFlight.Unlock()
	delete(inFlight.targets, id)
}

func setStarting(id int64, r *startingRow) {
	inFlight.Lock()
	defer inFlight.Unlock()
	if r == nil {
		delete(inFlight.rows, id)
		return
	}
	inFlight.rows[id] = *r
}

// startingBefore lists the rows of the workbench folder benchFolder other
// starts of this process are still placing or launching, with an id below
// id: a start begun later never pushes an earlier one into a worktree.
func startingBefore(wb, benchFolder, id int64) map[int64]startingRow {
	inFlight.Lock()
	defer inFlight.Unlock()
	out := map[int64]startingRow{}
	for rid, r := range inFlight.rows {
		if r.workbench == wb && r.benchFolder == benchFolder && rid < id {
			out[rid] = r
		}
	}
	return out
}

// placementTurn runs fn after every earlier start's placement of the
// workbench in this process ended (WorkbenchesViewModel.inPlacementTurn).
func placementTurn(wb int64, fn func()) {
	inFlight.Lock()
	m := inFlight.turns[wb]
	if m == nil {
		m = &sync.Mutex{}
		inFlight.turns[wb] = m
	}
	inFlight.Unlock()
	m.Lock()
	defer m.Unlock()
	fn()
}

// Start starts an agent session on a workbench, as the Desktop's New Session
// and Work on It do (spec 2026-10-31 §11):
//
//  1. the row first, in **Starting…**, in its bench folder (r.FolderID, 0 =
//     the home folder) with r.ParentSessionID;
//  2. its place (Place, Prepare): its own worktree of that folder's
//     repository when a live agent already works in that folder (another
//     folder's agents never count) or as r.Place asks, with the .worktreeinclude
//     paths, the workbench's setup command before the agent's first start,
//     and the integration (`claude mcp add`) installed in every new worktree;
//  3. the launch argv (Launch, with `launch-args` for Codex);
//  4. the session-host Launch under the workspace's scope and the agent;
//  5. the launch checked (launchCheck): a refused launch, an unreachable
//     host or a failed placement is an error, never a started session; with
//     d.LaunchWatch an exit 127 is *handlers.AgentNotFoundError and a run that
//     is over without having marked itself ErrRunNotMarked.
//
// Begin is steps 1 alone (the CLI's instant start, #942) and Finish steps
// 2–5 for its row, in another process.
//
// r.Target: the target's session is reopened (resumed) when r.OpenExisting
// and it has one; a new one is named after the target and gets r.Brief or the
// work-on prompt. No target: a new session with r.Brief. r.PlanFirst follows
// the prompt with PlanFirstSuffix. r.Agent "" is d.DefaultAgent; r.Place ""
// is auto.
//
// A launch the host refused leaves the row out of Starting… with the reason
// in agent_error; a worktree made for it stays (nothing is removed on a
// failure; `workbench cleanup` lists it). Refusals before any row:
// handlers.ErrStartNotOnBoard, handlers.ErrStartInProgress,
// *handlers.AgentNotFoundError (Codex without a codex binary), a policy
// refusal of the agent, a bad agent or place, and *workbenchfolders.Refusal:
// a folder not on the bench (not_found), removed (folder_removed, also when
// the remove commits just before the row), not on disk (folder_missing) or,
// other than the home folder, without Watchtower's install (not_installed);
// a parent that is gone (not_found) or another workbench's
// (not_same_workbench). A sub-session's start (r.ParentSessionID) reaches the
// host before its row: with the host down it returns the error and leaves
// no row.
func Start(ctx context.Context, d Deps, r handlers.StartRequest) (handlers.StartResult, error) {
	st, done, res, err := begin(ctx, d, r)
	if st == nil {
		return res, err
	}
	return st.finishNow(ctx, done)
}

// finishNow is the rest of a start answered after its launch was checked; done
// is begin's.
func (s *newStart) finishNow(ctx context.Context, done func()) (handlers.StartResult, error) {
	defer done()
	if err := s.finish(ctx); err != nil {
		tellParentOfFailedStart(ctx, s.d, s.id, err)
		return handlers.StartResult{SessionID: s.id, State: StateFailed}, err
	}
	return handlers.StartResult{SessionID: s.id, State: StateRunning}, nil
}

// tellParentOfFailedStart queues a failure line to the parent of
// sub-session id when its start failed with a reason on the row (spec §7
// "launch fails after the host answered"): the parent asked for it and
// would otherwise wait on a child that never ran. A start refused because the
// row runs already tells nothing. Best effort, logged.
func tellParentOfFailedStart(ctx context.Context, d Deps, id int64, startErr error) {
	if startErr == nil || errors.Is(startErr, ErrAlreadyLaunched) {
		return
	}
	ctx = context.WithoutCancel(ctx)
	var reason string
	err := d.DB.QueryRowContext(ctx, `SELECT COALESCE(agent_error, '') FROM terminal_sessions
		WHERE id = ? AND parent_session_id IS NOT NULL AND `+db.NotDeletingSQL, id).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && reason == "") {
		return // no parent, the row is gone, or no failure recorded
	}
	if err != nil {
		log.Printf("sessionstart: session %d: its failed start could not be read for its parent (%s)", id, errClass(err))
		return
	}
	if _, err := sessionmsg.QueueStartFailure(ctx, d.DB, id, reason); err != nil {
		log.Printf("sessionstart: session %d: its parent was not told of the failed start (%s)", id, errClass(err))
	}
}

// Begin writes a new session's row (Starting…, in its bench folder) and
// answers {id, starting} at once, with Start's refusals; Finish places and
// launches it. An OpenExisting start that finds the target's session is
// answered as Start answers it.
func Begin(ctx context.Context, d Deps, r handlers.StartRequest) (handlers.StartResult, error) {
	st, done, res, err := begin(ctx, d, r)
	if st == nil {
		return res, err
	}
	done()
	return handlers.StartResult{SessionID: st.id, State: StateStarting}, nil
}

// Finish places and launches a row Begin wrote, rebuilt from the row:
// its agent, target, bench folder (NULL = the home folder; one that left the
// bench fails the row with its refusal) and Claude session id; brief (else the target's
// work-on prompt) and planFirst make the first prompt. A row the host
// already runs is refused. Failures are recorded on the row as Start's are.
func Finish(ctx context.Context, d Deps, sessionID int64, place, brief string, planFirst bool) (err error) {
	defer func() {
		tellParentOfFailedStart(ctx, d, sessionID, err)
	}()
	choice, err := parseChoice(place)
	if err != nil {
		return err
	}
	var wbID, targetID, runID, folderID, parentID sql.NullInt64
	var kind, claudeID, rowFolder string
	err = d.DB.QueryRowContext(ctx, `SELECT project_id, kind, target_id, COALESCE(agent_session_id, ''), automation_run_id,
		workbench_folder_id, folder_path, parent_session_id FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, sessionID).
		Scan(&wbID, &kind, &targetID, &claudeID, &runID, &folderID, &rowFolder, &parentID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("terminal session %d: %w", sessionID, db.ErrTerminalSessionNotFound)
	}
	if err != nil {
		return fmt.Errorf("reading terminal session %d: %w", sessionID, err)
	}
	agent, ok := agentkind.Parse(kind)
	if !wbID.Valid || !ok {
		return fmt.Errorf("terminal session %d is not a workbench agent session", sessionID)
	}
	if err := agent.LaunchError(); err != nil {
		return fmt.Errorf("terminal session %d: %w", sessionID, err)
	}
	st := &newStart{d: d, agent: agent, choice: choice, claudeID: claudeID, id: sessionID, automationRun: runID.Int64,
		parent: parentID.Int64}
	// A row the host already runs is refused before anything below writes
	// to it: its failure and its folder_path belong to the live run.
	if err := st.refuseIfRunning(ctx); err != nil {
		return err
	}
	if st.wb, err = loadWorkbench(ctx, d.DB, wbID.Int64, folderID.Int64); err != nil {
		var refused *workbenchfolders.Refusal
		if errors.As(err, &refused) {
			st.markFailed(ctx, refused.Error())
		}
		return err
	}
	// The folder may have moved since Begin: gone from disk, the row fails
	// with folder_missing; re-pointed by Locate, the row follows it before
	// its place is decided (one short autocommit UPDATE).
	if err := st.wb.onDisk(); err != nil {
		reason := "the session's folder could not be read"
		var refused *workbenchfolders.Refusal
		if errors.As(err, &refused) {
			reason = refused.Error()
		}
		st.markFailed(ctx, reason)
		return err
	}
	if rowFolder != st.wb.folder {
		if _, err := d.DB.ExecContext(ctx, `UPDATE terminal_sessions SET folder_path = ? WHERE id = ? AND worktree_branch IS NULL`,
			st.wb.folder, sessionID); err != nil {
			st.markFailed(ctx, "the session's folder could not be recorded")
			return fmt.Errorf("moving session %d to its folder: %w", sessionID, err)
		}
	}
	if targetID.Valid {
		if t, err := loadTarget(ctx, d.DB, targetID.Int64, st.wb.id); err == nil {
			st.target = &t
		}
	}
	if st.launch, err = planLaunch(ctx, d, agent, st.wb.id); err != nil {
		reason := err.Error()
		var nf *handlers.AgentNotFoundError
		if errors.As(err, &nf) {
			reason = notFoundReason(agent)
		}
		st.markFailed(ctx, reason)
		return err
	}
	st.prompt = st.firstPrompt(ctx, brief, planFirst)
	setStarting(sessionID, &startingRow{workbench: st.wb.id, benchFolder: st.wb.bench.ID, folder: st.wb.folder})
	defer setStarting(sessionID, nil)
	return st.finish(ctx)
}

// refuseIfRunning is ErrAlreadyLaunched when the host runs the row already,
// read before Finish writes anything to it. A host that is absent runs
// nothing (every agent runs in the host): Finish goes on and finish's own
// lease fails the row as it always did ("the session host is not running").
// Any other failure — a handshake or version refusal after connecting
// (ErrHostV1, a hello timeout) or a list read that fails — is only an error,
// never a row write: a host that exists may own the run (PROJ-20). finish
// checks again under the placement lock.
func (s *newStart) refuseIfRunning(ctx context.Context) error {
	c, done, err := s.d.lease(ctx)
	if err != nil {
		if hostAbsent(err) {
			return s.refuseIfLegacy(ctx)
		}
		return err
	}
	list, err := c.List(ctx)
	done(err)
	if err != nil {
		return fmt.Errorf("listing the session host: %w", err)
	}
	if info, ok := findRun(list, s.d.scope(), s.id); ok && !info.Exited {
		return ErrAlreadyLaunched
	}
	return s.refuseIfLegacy(ctx)
}

// refuseIfLegacy is ErrAlreadyLaunched (with the LegacyRunError) when the
// row runs in an earlier session host (#3134); an earlier host that cannot
// be asked is an error, never a launch beside its run.
func (s *newStart) refuseIfLegacy(ctx context.Context) error {
	err := s.d.refuseLegacy(ctx, s.id)
	var lr *LegacyRunError
	if errors.As(err, &lr) {
		return fmt.Errorf("%w: %w", ErrAlreadyLaunched, err)
	}
	return err
}

// hostAbsent reports a lease error that shows no host serves the socket:
// the dial found no socket file (ENOENT) or nothing listening on it
// (ECONNREFUSED), also after Ensure's start attempt timed out on them, or
// Linux's systemd-run refused to start one (*sessionhost.UserManagerError,
// which Ensure returns only after nothing answered).
func hostAbsent(err error) bool {
	var um *sessionhost.UserManagerError
	return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) || errors.As(err, &um)
}

func parseChoice(place string) (Choice, error) {
	switch c := Choice(place); c {
	case "":
		return ChoiceAuto, nil
	case ChoiceAuto, ChoiceFolder, ChoiceWorktree:
		return c, nil
	}
	return "", fmt.Errorf("place must be folder, worktree or auto, got %q", place)
}

// begin is Start up to the row: nil st when it answered without one (a
// refusal, or an existing session reopened). done releases the target and
// the in-flight row.
func begin(ctx context.Context, d Deps, r handlers.StartRequest) (st *newStart, done func(), res handlers.StartResult, err error) {
	if r.ForWatchman {
		ctx = WithWatchmanStart(ctx)
	}
	choice, err := parseChoice(r.Place)
	if err != nil {
		return nil, nil, res, err
	}
	if r.Dir != "" {
		if info, serr := os.Stat(r.Dir); !filepath.IsAbs(r.Dir) || serr != nil || !info.IsDir() {
			return nil, nil, res, fmt.Errorf("the start directory %q is not an existing absolute directory", r.Dir)
		}
	}
	// A named agent is checked at once; the configured default only when a
	// new session starts — open_existing reopens the stored agent, which
	// reopen checks itself.
	var agent agentkind.Kind
	if r.Agent != "" {
		if agent, err = startAgent(d, r.Agent); err != nil {
			return nil, nil, res, err
		}
		if err = checkGuarded(ctx, agent); err != nil {
			return nil, nil, res, err
		}
	}
	wb, err := loadWorkbench(ctx, d.DB, r.Workbench, r.FolderID)
	if err != nil {
		return nil, nil, res, err
	}
	var target *targetRow
	if r.Target != nil {
		t, err := loadTarget(ctx, d.DB, *r.Target, wb.id)
		if err != nil {
			return nil, nil, res, err
		}
		if !beginTarget(t.id) {
			return nil, nil, res, handlers.ErrStartInProgress
		}
		target = &t
	}
	release := func() {
		if target != nil {
			endTarget(target.id)
		}
	}
	if target != nil && r.OpenExisting {
		var hidden map[int64]bool
		if d.Hidden != nil {
			hidden = d.Hidden()
		}
		existing, found, err := latestTargetSession(ctx, d.DB, target.id, wb.id, r.Agent, hidden)
		if err != nil {
			release()
			return nil, nil, res, err
		}
		if found {
			defer release()
			res, err = reopen(ctx, d, existing)
			return nil, nil, res, err
		}
	}
	if agent == "" {
		if agent, err = startAgent(d, ""); err == nil {
			err = checkGuarded(ctx, agent)
		}
		if err != nil {
			release()
			return nil, nil, res, err
		}
	}
	if err := wb.checkFolder(r.ParentSessionID != 0); err != nil {
		release()
		return nil, nil, res, err
	}
	if r.ParentSessionID != 0 {
		// The parent is checked first (and again inside the insert's
		// transaction): a bad parent is its refusal, never a host error.
		if err := checkParent(ctx, d.DB, r.ParentSessionID, wb.id); err != nil {
			release()
			return nil, nil, res, err
		}
		// A sub-session's start that cannot reach the host leaves no row
		// behind: the parent's tool call carries the error (spec §7).
		if err := d.probeHost(ctx); err != nil {
			release()
			return nil, nil, res, err
		}
	}
	st = &newStart{d: d, wb: wb, target: target, agent: agent, choice: choice, title: strings.TrimSpace(r.Title),
		automationRun: r.AutomationRunID, parent: r.ParentSessionID, targetInherited: r.TargetInherited, restart: r.Restart, dir: r.Dir,
		promptByOthers: r.BriefByOthers}
	if st.launch, err = planLaunch(ctx, d, agent, wb.id); err != nil {
		release()
		return nil, nil, res, err
	}
	st.prompt, st.images = st.firstPrompt(ctx, r.Brief, r.PlanFirst), r.Images
	if err := st.insert(ctx); err != nil {
		release()
		return nil, nil, res, err
	}
	return st, func() {
		setStarting(st.id, nil)
		release()
	}, res, nil
}

// startAgent is the agent a start runs, refused when unknown or when the
// organization's policy forbids it (#608).
func startAgent(d Deps, name string) (agentkind.Kind, error) {
	agent := agentkind.Claude
	if name != "" {
		k, err := agentkind.ParseLaunchable(name)
		if err != nil {
			return "", agentkind.LaunchRefusal("agent", name, err)
		}
		agent = k
	} else if d.DefaultAgent != nil {
		if def := string(d.DefaultAgent()); def != "" {
			k, ok := agentkind.Parse(def)
			if !ok {
				// harness.Resolve's lookup error: an unknown configured
				// default is refused, never run as Claude Code (spec P1).
				return "", harness.Unknown(harness.ID(def))
			}
			if err := k.LaunchError(); err != nil {
				return "", err //nolint:wrapcheck // the kind's own sentence is the message
			}
			agent = k
		}
	}
	if err := providers.Allowed(string(agent)); err != nil {
		return "", err //nolint:wrapcheck // the policy's own sentence is the message
	}
	return agent, nil
}

// CodeAgentUnguarded refuses a start Watchman makes of an agent whose tool
// calls nothing checks against Watchman's limits (harness.Caps.Unguarded).
const CodeAgentUnguarded = workbenchfolders.CodeAgentUnguarded

type watchmanStartKey struct{}

// WithWatchmanStart marks ctx as a start Watchman makes, or one the owner
// makes to hand to it (StartRequest.ForWatchman): one of an Unguarded agent
// is refused (checkGuarded).
func WithWatchmanStart(ctx context.Context) context.Context {
	return context.WithValue(ctx, watchmanStartKey{}, true)
}

// IsWatchmanStart reports whether ctx carries WithWatchmanStart.
func IsWatchmanStart(ctx context.Context) bool {
	v, _ := ctx.Value(watchmanStartKey{}).(bool)
	return v
}

type handOverKey struct{}

// WithHandOver gives the start under ctx a hand-over of its new session: fn
// is asked with the session's id once its row has its folder and before its
// agent is launched (newStart.finish), so a session handed to Watchman there
// is covered when the launch looks (holdPrompt). fn's error starts no agent:
// the row is left failed and holds no prompt.
func WithHandOver(ctx context.Context, fn func(ctx context.Context, sessionID int64) error) context.Context {
	return context.WithValue(ctx, handOverKey{}, fn)
}

// HandOverOf is ctx's WithHandOver; nil without one.
func HandOverOf(ctx context.Context) func(ctx context.Context, sessionID int64) error {
	fn, _ := ctx.Value(handOverKey{}).(func(ctx context.Context, sessionID int64) error)
	return fn
}

type briefTailKey struct{}

// WithBriefTail gives the start under ctx the end of its first message, for a
// brief that depends on the hand-over: fn is asked once after WithHandOver's
// let the start go on, and its text is added as it is.
func WithBriefTail(ctx context.Context, fn func() string) context.Context {
	return context.WithValue(ctx, briefTailKey{}, fn)
}

// BriefTailOf is ctx's WithBriefTail; nil without one.
func BriefTailOf(ctx context.Context) func() string {
	fn, _ := ctx.Value(briefTailKey{}).(func() string)
	return fn
}

type launchCheckKey struct{}

// WithLaunchCheck gives the start under ctx a last look at its new session: fn
// is asked with the session's id right before the host launches its agent, after
// WithHandOver's fn and everything slow. fn's error starts no agent: the row is
// left failed and holds no prompt.
func WithLaunchCheck(ctx context.Context, fn func(ctx context.Context, sessionID int64) error) context.Context {
	return context.WithValue(ctx, launchCheckKey{}, fn)
}

// LaunchCheckOf is ctx's WithLaunchCheck; nil without one.
func LaunchCheckOf(ctx context.Context) func(ctx context.Context, sessionID int64) error {
	fn, _ := ctx.Value(launchCheckKey{}).(func(ctx context.Context, sessionID int64) error)
	return fn
}

// checkGuarded refuses Watchman's start of an Unguarded agent, the agent
// named; it never picks another one. The owner's starts are not checked.
func checkGuarded(ctx context.Context, agent agentkind.Kind) error {
	if !IsWatchmanStart(ctx) || !agent.Unguarded() {
		return nil
	}
	name := agent.DisplayName()
	if name == "" {
		name = string(agent)
	}
	return &workbenchfolders.Refusal{Code: CodeAgentUnguarded, Agent: string(agent), Detail: fmt.Sprintf(
		"Watchman can't start sessions of %s: nothing checks %s's tool calls against Watchman's limits. Start it yourself.",
		name, name)}
}

// sharedLaunchArgs is `launch-args` for the launch of an agent whose flags
// are the same for every session of a workbench (harness.Caps.LaunchViaCLI;
// nil for the others; planLaunch sends a harness.PerSessionLaunch agent
// elsewhere); a missing binary is *handlers.AgentNotFoundError.
func sharedLaunchArgs(ctx context.Context, d Deps, agent agentkind.Kind, wb int64) (*devpack.LaunchArgs, error) {
	if h, err := harness.Lookup(harness.ID(agent)); err != nil || !h.Caps().LaunchViaCLI {
		return nil, nil //nolint:nilerr // no module: Launch refuses the kind
	}
	if d.LaunchArgs == nil {
		return nil, &handlers.AgentNotFoundError{Agent: string(agent)}
	}
	la, err := d.LaunchArgs(ctx, agent, wb)
	if errors.Is(err, harness.ErrBinaryNotFound) || errors.Is(err, devpack.ErrCodexNotFound) {
		return nil, &handlers.AgentNotFoundError{Agent: string(agent)}
	}
	if err != nil {
		return nil, fmt.Errorf("%s launch arguments: %w", agent, err)
	}
	return &la, nil
}

// newStart is one new session being started.
type newStart struct {
	d        Deps
	wb       workbenchRow
	target   *targetRow
	agent    agentkind.Kind
	choice   Choice
	launch   launchPlan
	prompt   string
	images   []string // the phone's, by path
	claudeID string
	id       int64
	// title "" = the default (Begin only); automationRun and parent 0 = none.
	title         string
	automationRun int64
	parent        int64
	// targetInherited: target is the parent's (StartRequest.TargetInherited).
	targetInherited bool
	promptByOthers  bool // StartRequest.BriefByOthers
	restart         bool // StartRequest.Restart
	// dir, when set, is where the session starts as it is (StartRequest.Dir).
	dir string
	// launched: finish put a run of the row into the session host.
	launched bool
	// early: finish runs in the background of a port, whose close cancels it,
	// and recordUnfinished follows it (Port.startEarly).
	early bool
}

// firstPrompt is the brief, else the work-on prompt (the group wording for a
// group whose skill knows it), followed by PlanFirstSuffix when asked;
// openingText adds the rest.
func (s *newStart) firstPrompt(ctx context.Context, brief string, planFirst bool) string {
	p := strings.TrimSpace(brief)
	if p == "" && s.target != nil {
		knows := s.d.SkillKnowsGroups == nil || s.d.SkillKnowsGroups(ctx, s.wb.id, s.agent)
		p = WorkOnPrompt(s.target.id, s.target.isGroup, knows)
	}
	if planFirst {
		p = strings.TrimSpace(p + " " + PlanFirstSuffix)
	}
	return p
}

// beforeInsert runs between a start's folder resolution and its row's
// transaction (a test seam for the remove-vs-start race). It is package
// state read by every start: a test that sets it must not run in parallel
// (no t.Parallel) and resets it in t.Cleanup.
var beforeInsert func()

// insert writes the row in its bench folder (Starting…), in one short
// BEGIN IMMEDIATE transaction that re-reads the folder row first (a remove
// that committed since the start resolved it is folder_removed, spec §7)
// and the parent (gone: not_found; another workbench's: not_same_workbench).
func (s *newStart) insert(ctx context.Context) error {
	n := db.NewTerminalSession{WorkbenchID: s.wb.id, Kind: string(s.agent), FolderPath: s.wb.folder,
		Title: ProvisionalTitle(s.d.now()), WorkbenchFolderID: s.wb.bench.ID, ParentSessionID: s.parent}
	n.AutomationRunID = s.automationRun
	if s.promptByOthers {
		// Without the owner's lines the launch may add: a message that holds some
		// is his in part and has another hash.
		n.StartPromptHash = sessionfeed.PromptHash(s.openingText(nil))
	}
	if a, ok := sessionagent.For(s.agent); ok && a.Caps().AppSessionID {
		id := NewSessionID()
		if f := harness.SessionIDFormatOf(harness.ID(s.agent)); f != nil {
			id = f.New()
		}
		s.claudeID, n.AgentSessionID = id, id
	}
	if beforeInsert != nil {
		beforeInsert()
	}
	tx, err := s.d.DB.BeginTx(ctx, nil) // BEGIN IMMEDIATE (db.Open's _txlock)
	if err != nil {
		return fmt.Errorf("beginning the start of a session: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.recheck(ctx, tx); err != nil {
		return err
	}
	if err := s.recheckInherited(ctx, tx); err != nil {
		return err
	}
	if s.target != nil {
		n.TargetID, n.TargetInherited = s.target.id, s.targetInherited
		n.Title = strings.TrimSpace(s.target.text)
		if n.Title == "" {
			n.Title = "Target #" + strconv.FormatInt(s.target.id, 10)
		}
	}
	if s.title != "" {
		n.Title = s.title
	}
	id, err := db.CreateTerminalSessionTx(ctx, tx, n)
	if err != nil {
		return err //nolint:wrapcheck // CreateTerminalSession wraps
	}
	// A Watchman start's claim names the row from the moment it exists.
	if err := db.LinkWatchmanStartTx(ctx, tx, id); err != nil {
		return err //nolint:wrapcheck // LinkWatchmanStartTx wraps
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing the start of a session: %w", err)
	}
	s.id = id
	setStarting(id, &startingRow{workbench: s.wb.id, benchFolder: s.wb.bench.ID, folder: s.wb.folder})
	return nil
}

// ErrInheritedTargetMoved refuses a start Watchman claimed for the parent's
// target when the parent works on another one by the time the row is written:
// the claim, its daily cap and its armed check are the old target's.
var ErrInheritedTargetMoved = errors.New("the parent session moved to another target since the start was claimed")

// recheckInherited settles, in insert's transaction, a target the caller says
// is the parent's: the row takes the one the parent has now. When the parent
// has none to pass on, the session starts without a target, as it would have
// had the caller read it later (BindArmedChildren gives it one if the parent
// gets one again) — but a restart (StartRequest.Restart) goes on with the task
// of the session it replaces: it keeps the task as its own, for its parent
// left it. IsWatchmanStart says nothing of this: it also marks the first start
// of a helper by an armed parent.
//
// A parent on another target is followed, except by a start Watchman claimed
// (ErrInheritedTargetMoved).
func (s *newStart) recheckInherited(ctx context.Context, tx *sql.Tx) error {
	if !s.targetInherited || s.target == nil || s.parent == 0 {
		s.targetInherited = false
		return nil
	}
	now, err := db.InheritedTargetAtStart(ctx, tx, s.parent, s.target.id)
	switch {
	case err != nil:
		return err //nolint:wrapcheck // names the session
	case now == s.target.id:
		return nil
	case now == 0:
		s.targetInherited = false
		if !s.restart {
			s.target = nil
		}
		return nil
	case db.WatchmanStartClaim(ctx) != 0:
		return ErrInheritedTargetMoved
	}
	t, err := loadTarget(ctx, tx, now, s.wb.id)
	if err != nil {
		return err
	}
	s.target = &t // a new row: begin's release still holds the one it took
	return nil
}

// recheck is insert's in-transaction check of the folder and the parent.
func (s *newStart) recheck(ctx context.Context, tx *sql.Tx) error {
	var removed sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT removed_at FROM workbench_folders WHERE id = ? AND workbench_id = ?`,
		s.wb.bench.ID, s.wb.id).Scan(&removed)
	if errors.Is(err, sql.ErrNoRows) {
		return &workbenchfolders.Refusal{Code: workbenchfolders.CodeNotFound,
			Detail: fmt.Sprintf("%s is not a folder of workbench %d.", s.wb.bench.Name, s.wb.id)}
	}
	if err != nil {
		return fmt.Errorf("reading workbench folder %d: %w", s.wb.bench.ID, err)
	}
	if removed.Valid {
		// A legacy bench's fallback home (resolved removed, and the bench
		// still has no live folder) starts there; any other removed folder
		// left the bench since the start resolved it.
		fallback := false
		if s.wb.bench.RemovedAt.Valid {
			if fallback, err = workbenchfolders.IsFallbackHome(ctx, tx, s.wb.bench); err != nil {
				return err //nolint:wrapcheck // names the workbench
			}
		}
		if !fallback {
			return &workbenchfolders.Refusal{Code: workbenchfolders.CodeFolderRemoved, Folder: &s.wb.bench,
				Detail: s.wb.bench.Name + " was removed from the bench."}
		}
	}
	if s.parent == 0 {
		return nil
	}
	return checkParent(ctx, tx, s.parent, s.wb.id)
}

// checkParent refuses a parent that is gone, being deleted or not an agent
// session (not_found), or that is not a session of workbench wb
// (not_same_workbench). q may be the insert's transaction.
func checkParent(ctx context.Context, q db.Querier, parent, wb int64) error {
	var project sql.NullInt64
	var kind string
	err := q.QueryRowContext(ctx, `SELECT project_id, kind FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL,
		parent).Scan(&project, &kind)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && kind == "shell") {
		return &workbenchfolders.Refusal{Code: workbenchfolders.CodeNotFound, Detail: fmt.Sprintf("there is no agent session #%d.", parent)}
	}
	if err != nil {
		return fmt.Errorf("reading session %d: %w", parent, err)
	}
	if !project.Valid || project.Int64 != wb {
		return &workbenchfolders.Refusal{Code: CodeNotSameWorkbench,
			Detail: fmt.Sprintf("session #%d is not a session of workbench %d.", parent, wb)}
	}
	return nil
}

// finish places the row and launches it. A failure after the row exists
// leaves it out of Starting… with the reason in agent_error.
func (s *newStart) finish(ctx context.Context) error {
	c, done, err := s.d.lease(ctx)
	if err != nil {
		s.markFailedUncut(ctx, hostDownReason(err))
		return err
	}
	var hostErr error
	defer func() { done(hostErr) }()
	list, err := c.List(ctx)
	if err != nil {
		s.markFailedUncut(ctx, "the session host could not be read")
		return fmt.Errorf("listing the session host: %w", err)
	}
	if info, ok := findRun(list, s.d.scope(), s.id); ok && !info.Exited {
		return ErrAlreadyLaunched
	}
	// Built before the placement lock, which every start of the workbench
	// waits for; brief() below reads the rules of the folder it gets.
	brief := s.d.brief(ctx, s.wb.id, s.id, s.agent)
	// The workbench's placement lock, from the place decision until the run
	// is in the host: another process's start then sees this one's run.
	unlock, err := s.lockPlacement(ctx)
	if err != nil {
		s.markFailedUncut(ctx, LockTimeoutReason)
		return fmt.Errorf("session %d: %w", s.id, err)
	}
	locked := true
	release := func() {
		if locked {
			locked = false
			unlock()
		}
	}
	defer release()
	// A start that waited on the lock while a workbench delete held it gets
	// it after the row went: it must not make or claim a worktree nobody
	// would clean up (PROJ-02).
	var one int
	err = s.d.DB.QueryRowContext(context.WithoutCancel(ctx), `SELECT 1 FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL,
		s.id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("Session #%d was deleted before it started.", s.id) //nolint:staticcheck // Swift's sentence, verbatim
	}
	if err != nil {
		s.markFailed(ctx, "the session could not be read before its launch")
		return fmt.Errorf("reading session %d: %w", s.id, err)
	}
	dir, placed, notice, err := s.place(ctx, c)
	if err != nil {
		hostErr = err
		return err
	}
	s.setNotice(ctx, notice)
	setup, setupNotice := "", ""
	// The bench's worktree_setup is written for its home folder's
	// repository: in v1 it runs only in worktrees of the home folder, and a
	// worktree of any other bench folder runs no setup (multi-folder ruling).
	if placed && s.wb.home && strings.TrimSpace(s.wb.setup) != "" {
		setup = s.wb.setup
		setupNotice = strings.TrimSpace(notice + " " + SetupNotRunPrefix + strings.TrimSpace(setup))
	}
	// Deleted (or its delete requested, #1716) while its place was decided:
	// it never launches.
	// Read past a cancelled ctx: the launch below then fails and is recorded.
	err = s.d.DB.QueryRowContext(context.WithoutCancel(ctx), `SELECT 1 FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL,
		s.id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("Session #%d was deleted before it started.", s.id) //nolint:staticcheck // Swift's sentence, verbatim
	}
	if err != nil {
		s.markFailed(ctx, "the session could not be read before its launch")
		return fmt.Errorf("reading session %d: %w", s.id, err)
	}
	if beforeLaunch != nil {
		beforeLaunch(s.id)
	}
	// Before the owner's lines are taken and any agent runs: a hand-over that
	// fails leaves a row that never ran.
	if handOver := HandOverOf(ctx); handOver != nil {
		if err := handOver(ctx, s.id); err != nil {
			s.markFailed(ctx, HandOverFailedReason)
			return fmt.Errorf("handing over session %d: %w", s.id, err)
		}
	}
	if tail := BriefTailOf(ctx); tail != nil {
		s.prompt += tail()
	}
	s.guardCovered(ctx, dir)
	_, _ = EnsureInstall(ctx, s.d, s.id, s.wb.id, dir, s.agent) // logged; the launch goes on
	m := Mode{Agent: string(s.agent), SessionID: s.claudeID, AutomationRunID: s.automationRun,
		OriginEnv: originEnv(ctx, s.d.DB, s.automationRun)}
	lines, giveBack := s.takeOwnerLines(ctx, list)
	started, held, running := false, false, false
	defer func() {
		switch {
		case started:
		case held && s.rowKept(ctx): // the live run or the row's next one sends them
			s.endHeldLines(*m.Prompt, running, lines)
		default:
			giveBack()
		}
	}()
	if p := s.openingText(lines); p != "" {
		m.Prompt = &p
	}
	flags, setupNotice, err := s.launch.forSession(ctx, s.d, s.wb.id, s.id, newRowGen, m, setupNotice)
	if err != nil {
		return err
	}
	run, err := launch(ctx, s.d, c, s.wb.id, s.id, newRowGen, dir, m, flags, brief(), setup, setupNotice)
	held = run.held
	release()
	if errors.Is(err, sessionhost.ErrRowRunning) {
		running = true
		// Another client (the Desktop) launched the row between the list
		// above and this launch: the same outcome as the listed collision,
		// but this start was placed (a worktree start used a spare up), so
		// it asks for the next one as a launch that passed does.
		s.prepareSpare(placed)
		return ErrAlreadyLaunched
	}
	if err != nil {
		return err
	}
	s.launched = true
	// Only now: a process that died since the lines were taken leaves them for
	// the next start (db.WatchmanOpeningLostAfter), so what the row or the run
	// already has is said once more, never lost.
	if held {
		s.endHeldLines(*m.Prompt, true, lines)
	} else {
		s.endOwnerLines(lines)
	}
	// The owner's delete (the Desktop's Undo batch committing) can land
	// between the check above and the launch: a run whose row is gone is
	// stopped at once, never left running; so is a row whose delete was
	// requested meanwhile (#1716).
	if err := s.d.DB.QueryRowContext(context.WithoutCancel(ctx), `SELECT 1 FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL,
		s.id).Scan(&one); errors.Is(err, sql.ErrNoRows) {
		if serr := stopOn(context.WithoutCancel(ctx), c, s.d.scope(), s.id); serr != nil {
			log.Printf("sessionstart: session %d: the run of a deleted row could not be stopped (%s)", s.id, errClass(serr))
		}
		return fmt.Errorf("Session #%d was deleted before it started.", s.id) //nolint:staticcheck // Swift's sentence, verbatim
	}
	if err := watchLaunch(ctx, s.d, c, run, s.agent); err != nil {
		return err
	}
	started = true
	s.prepareSpare(placed)
	return nil
}

// guardTimeout bounds guardCovered: it runs under the workbench's placement
// lock, and the daemon's upkeep does the same work again.
const guardTimeout = 15 * time.Second

// guardCovered puts Watchman's guard (Deps.GuardFolder) in the folder of a
// session that is Watchman's before its agent's first turn: through its parent,
// its target, or the arming a hand-over just gave it. The start goes on
// whatever fails here: the log names it, and the daemon's next upkeep repairs
// it. Until then the agent's guard hook works all the same, for it reads the
// database.
func (s *newStart) guardCovered(ctx context.Context, dir string) {
	if s.d.GuardFolder == nil {
		return
	}
	covered, err := s.d.DB.WatchmanSessionArmed(s.id)
	if err == nil && !covered {
		return
	}
	if err == nil {
		gctx, cancel := context.WithTimeout(ctx, guardTimeout)
		defer cancel()
		err = s.d.GuardFolder(gctx, dir)
	}
	if err != nil { // GuardFolder's errors name paths only in logredact.Full (FILES-01)
		log.Printf("sessionstart: session %d: Watchman's guard was not put in its folder (the daemon does it at its next cycle): %v", s.id, err)
	}
}

// rowKept: the row is there and nobody asked for its delete. An unreadable one
// is not: lines said twice are better than lines lost.
func (s *newStart) rowKept(ctx context.Context) bool {
	var one int
	return s.d.DB.QueryRowContext(context.WithoutCancel(ctx), `SELECT 1 FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL,
		s.id).Scan(&one) == nil
}

// prepareSpare asks for the workbench's next spare once a start's launch
// passed (#2544): a start in a worktree used one up, and a start in the
// folder prepares it for the next start that needs a worktree. The spare is
// the home folder's, so only a start there asks, and only when the folder
// is in a git repository (no git runs here: a placed start, or a .git entry
// in the folder or above it); the command finds a ready spare and does
// nothing.
func (s *newStart) prepareSpare(placed bool) {
	if s.d.PrepareSpare == nil || !s.wb.home || (!placed && !inGitCheckout(s.wb.folder)) {
		return
	}
	s.d.PrepareSpare(s.wb.id)
}

// inGitCheckout reports a .git entry in folder or one of its parents.
func inGitCheckout(folder string) bool {
	for dir := filepath.Clean(folder); ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		if filepath.Dir(dir) == dir {
			return false
		}
	}
}

// setNotice records the start's line for the owner on the row (the
// Desktop's startNotice); best effort — a start never fails over it.
func (s *newStart) setNotice(ctx context.Context, notice string) {
	if err := s.d.DB.SetTerminalSessionStartNotice(context.WithoutCancel(ctx), s.id, notice); err != nil {
		log.Printf("sessionstart: session %d: the start notice was not recorded (%s)", s.id, errClass(err))
	}
}

// newRowGen is the launch_gen a new row is born with (the column's default):
// the generation of its first launch, which Begin and Finish share.
const newRowGen = 0

// launchedRun is a run launch put in the session host.
type launchedRun struct {
	row  int64
	id   string // the host's run token
	of   db.SessionLaunch
	mark string // the run mark on the row right before (db.SessionRunMark)
	// held: the first message is the row's to send, whether this launch passed
	// or not (terminal_sessions.held_prompt).
	held bool
}

// watchLaunch is SessionStartStopHandlers.exitedNotFound: for d.LaunchWatch
// the launched run is watched while it runs; an exit 127 within it is the
// agent not found, any other exit the session's own end.
//
// The run of an agent with a hook plugin first records itself on the row, and
// only that record says that the agent started: a run that is over without it
// is ErrRunNotMarked, whatever its exit code and whoever forgot it in the host
// (an attached Desktop does, before the next look here). So is a run whose
// host stopped answering and that did not record itself within the watch. One
// still going at the end of the watch counts as started: a login profile may
// be slower than the watch. A record that cannot be read is asked for until
// the watch ends; then harness.RunNotMarkedExit alone is ErrRunNotMarked.
// From the record on it is watched as any other run.
// Both failures are recorded on the row too, unless it was launched again since.
func watchLaunch(ctx context.Context, d Deps, c *sessionhost.Client, run launchedRun, agent agentkind.Kind) error {
	if d.LaunchWatch <= 0 {
		return nil
	}
	awaitsMark := marksRun(agent)
	deadline := time.Now().Add(d.LaunchWatch)
	var code *int // the run's exit, kept past its forget
	for {
		if d.beforeWatchPoll != nil {
			d.beforeWatchPoll(run.row)
		}
		list, listErr := c.List(ctx)
		var info *sessionhost.SessionInfo
		for i := range list {
			if list[i].Row == run.row && list[i].Run == run.id {
				info = &list[i]
			}
		}
		live := info != nil && !info.Exited
		if info != nil && info.Exited {
			code = info.Code
		}
		last := !time.Now().Before(deadline)
		// After the list: a run that is over there has written its mark by now.
		if awaitsMark && ctx.Err() == nil {
			notMarked := false
			switch d.runMark(ctx, run) {
			case marked:
				awaitsMark = false
			case unmarked:
				notMarked = !live && (listErr == nil || last)
			case unreadable:
				notMarked = last && code != nil && *code == harness.RunNotMarkedExit
			}
			if notMarked {
				d.recordFailure(ctx, run, RunNotMarkedReason)
				return ErrRunNotMarked
			}
		}
		switch {
		case ctx.Err() != nil:
			d.notSettled()
			return nil //nolint:nilerr // the caller gave up; the launch itself ran
		case awaitsMark && !last: // still going, or the host or the row does not say
		case code != nil && *code == 127:
			d.recordFailure(ctx, run, notFoundReason(agent))
			return &handlers.AgentNotFoundError{Agent: string(agent)}
		case last || listErr != nil || !live:
			if listErr != nil && code == nil { // an exit 127 may have gone unseen
				d.notSettled()
			}
			return nil // the launch ran; a failed watch read is no refusal
		}
		select {
		case <-ctx.Done():
			d.notSettled()
			return nil
		case <-time.After(launchWatchStep):
		}
	}
}

func (d Deps) notSettled() {
	if d.unsettled != nil {
		d.unsettled()
	}
}

// markState is what a launched run's row says about its start.
type markState int

const (
	unmarked markState = iota
	marked
	unreadable
)

// runMark says whether run recorded itself on its row: the mark is not the one
// read right before the launch. The row's launch generation says nothing here:
// a Desktop that only attaches to the run raises it too. A row that is gone
// has no mark.
func (d Deps) runMark(ctx context.Context, run launchedRun) markState {
	mark, err := d.DB.SessionRunMark(ctx, run.row)
	switch {
	case errors.Is(err, db.ErrTerminalSessionNotFound):
		return unmarked
	case err != nil:
		log.Printf("sessionstart: session %d: the run mark could not be read (%s)", run.row, errClass(err))
		return unreadable
	case mark == "" || mark == run.mark:
		return unmarked
	}
	return marked
}

// recordFailure is launchError for a run already launched: the caller has its
// answer, so a write that fails is only logged (and told to d.unsettled).
func (d Deps) recordFailure(ctx context.Context, run launchedRun, reason string) {
	if err := d.launchError(context.WithoutCancel(ctx), run.row, run.of, reason); err != nil {
		log.Printf("sessionstart: session %d: the failed launch was not recorded (%s)", run.row, errClass(err))
		d.notSettled()
	}
}

// marksRun reports an agent whose run records itself on the row before the
// agent starts, in its harness.LaunchExportsEnv (harness.Caps.HookPlugin); the
// first hook of any other agent does.
func marksRun(agent agentkind.Kind) bool {
	h, err := harness.Lookup(harness.ID(agent))
	return err == nil && h.Caps().HookPlugin
}

// preparesSession reports an agent whose module prepares files before a
// session starts (harness.SessionPreparer).
func preparesSession(agent agentkind.Kind) bool {
	h, err := harness.Lookup(harness.ID(agent))
	if err != nil {
		return false
	}
	_, ok := harness.As[harness.SessionPreparer](h)
	return ok
}

// notFoundReason is agent_error's reason for a missing agent binary.
func notFoundReason(agent agentkind.Kind) string { return AgentNotFoundReason(string(agent)) }

// place moves the row where Place decides, in the workbench's placement
// turn: dir is where it starts, placed whether it went into a worktree made
// for it, notice the owner's line about it ("" = nothing to say). A row that
// could not be moved into its new worktree is failed with MoveFailedPrefix
// and the worktree named (the Desktop then reports it and deletes the
// never-run row); only when even that write fails is the row deleted here.
// The worktree stays on disk either way.
func (s *newStart) place(ctx context.Context, c *sessionhost.Client) (dir string, placed bool, notice string, err error) {
	if s.dir != "" { // an existing directory as it is: no worktree, the row follows it
		if _, err := s.d.DB.ExecContext(ctx, `UPDATE terminal_sessions SET folder_path = ? WHERE id = ? AND worktree_branch IS NULL`,
			s.dir, s.id); err != nil {
			s.markFailed(ctx, "the session's folder could not be recorded")
			return "", false, "", fmt.Errorf("moving session %d to %s: %w", s.id, s.dir, err)
		}
		return s.dir, false, "", nil
	}
	placementTurn(s.wb.id, func() {
		occupied, working, oerr := s.occupied(ctx, c)
		if oerr != nil {
			err = oerr
			s.markFailed(ctx, "the session host could not be read")
			return
		}
		o := workbenchgit.Options{Folder: s.wb.folder, Run: s.d.gitRun}
		var st *workbenchgit.Status
		if WantsWorktree(occupied, s.choice) {
			read := workbenchgit.ReadStatus(ctx, o)
			st = &read
		}
		var targetID *int64
		var targetText string
		if s.target != nil {
			targetID, targetText = &s.target.id, s.target.text
		}
		// Only the home folder's starts claim the workbench's spare: it is a
		// worktree of the home folder's repository.
		var spareOf int64
		if s.wb.home {
			spareOf = s.wb.id
		}
		began := time.Now()
		prep := Prepare(ctx, o, Place(occupied, s.choice, st), Slug(targetID, targetText, working+1), "",
			s.d.DB.HeldWorktreeBranches, spareOf)
		dir, notice = prep.Dir, prep.Notice
		if prep.Worktree == nil && prep.Unplaced != "" && workbenchgit.IsUnattendedCheckout(ctx) {
			// Watchman's start never runs in a folder another agent works
			// in: it fails with the reason, and Watchman's start-failure
			// path cards it (#2568 X1). The reason may carry git's words
			// (paths, file names): whole on the row (start_notice; agent_error
			// is clipped) and in logredact.Full for the card, fingerprinted
			// in Error() for a log line (FILES-01).
			err = &unplacedError{logredact.Errorf("the session's worktree could not be made: %s", logredact.Text(prep.Unplaced))}
			bg := context.WithoutCancel(ctx)
			_ = s.d.DB.SetTerminalSessionStartNotice(bg, s.id, logredact.Full(err))
			s.markFailed(ctx, logredact.Full(err))
			return
		}
		if prep.Worktree == nil {
			return
		}
		install := s.d.Integrate
		if prep.Claimed {
			log.Printf("sessionstart: session %d: spare claimed in %d ms", s.id, time.Since(began).Milliseconds())
			install = s.d.InstallFiles
		}
		if install != nil {
			// The session runs without it (no hooks or board tools); logged
			// by id and class only (FILES-01), named to the owner in the notice.
			if ierr := install(ctx, s.wb.id, prep.Dir, s.agent); ierr != nil {
				log.Printf("sessionstart: session %d: worktree integration failed (%s)", s.id, errClass(ierr))
				notice = WorktreeNotice(*prep.Worktree, logredact.Full(ierr))
			}
		}
		// The worktree exists: its row is moved even when the caller gave up.
		bg := context.WithoutCancel(ctx)
		if perr := s.d.DB.PlaceTerminalSession(bg, s.id, prep.Dir, prep.Worktree.Branch, prep.Worktree.Base); perr != nil {
			reason := MoveFailedPrefix + logredact.Full(perr) + " — the worktree " + prep.Dir + " on " +
				prep.Worktree.Branch + " was kept."
			// agent_error is clipped (launchErrorRunes): the whole sentence
			// goes in start_notice, which the Desktop reports.
			nerr := s.d.DB.SetTerminalSessionStartNotice(bg, s.id, reason)
			if ferr := s.d.DB.SetTerminalSessionLaunchError(bg, s.id, reason, s.d.now()); ferr != nil || nerr != nil {
				_, _ = s.d.DB.ExecContext(bg, `DELETE FROM terminal_sessions WHERE id = ?`, s.id)
			}
			err = fmt.Errorf("could not move session %d into its worktree (the worktree was kept): %w", s.id, perr)
			return
		}
		placed = true
		setStarting(s.id, &startingRow{workbench: s.wb.id, benchFolder: s.wb.bench.ID, folder: prep.Dir, branch: prep.Worktree.Branch})
	})
	return dir, placed, notice, err
}

// agentRow is a workbench agent row as the folder check reads it.
type agentRow struct {
	id                  int64
	folder, branch, cwd string
	cwdAt               string
}

// occupied reports whether a live agent already works in the start's bench
// folder (SessionStartPlacement.occupies over the live agent rows of that
// folder and its earlier starts still launching; another folder's agents
// never count, spec 2026-11-18 §6.4) and how many such rows work in it (the
// worktree's session number is one more). A live run
// of a kind this version does not know (a newer version's, adopted from the
// host) may be an agent and counts too (A7b, TerminalCenter.liveAgentIDs'
// mayRunAgent).
func (s *newStart) occupied(ctx context.Context, c *sessionhost.Client) (occupied bool, working int, err error) {
	list, err := c.List(ctx)
	if err != nil {
		return false, 0, fmt.Errorf("listing the session host: %w", err)
	}
	scope := s.d.scope()
	live := map[int64]sessionhost.SessionInfo{}
	for _, info := range list {
		if info.Scope == scope && !info.Exited {
			live[info.Row] = info
		}
	}
	// Runs still live in an earlier session host (#3134) work in their
	// folders too; when such a host cannot be asked, the folder counts as
	// taken (the start goes to a worktree rather than beside an agent).
	legacy, lerr := s.d.legacyLive(ctx)
	if lerr != nil {
		log.Printf("sessionstart: session %d: %v; the folder counts as taken", s.id, lerr)
		occupied = true
	}
	for _, r := range legacy {
		if _, ok := live[r.Info.Row]; !ok {
			live[r.Info.Row] = r.Info
		}
	}
	args := append(workbenchfolders.SessionRowsArgs(s.wb.bench, s.wb.home), s.id)
	rows, err := s.d.DB.QueryContext(ctx, `SELECT id, folder_path, COALESCE(worktree_branch, ''),
		COALESCE(agent_cwd, ''), COALESCE(agent_cwd_at, '')
		FROM terminal_sessions WHERE `+workbenchfolders.SessionRowsSQL+` AND id <> ? AND `+db.NotDeletingSQL, args...)
	if err != nil {
		return false, 0, fmt.Errorf("reading the workbench's sessions: %w", err)
	}
	defer rows.Close()
	starting := startingBefore(s.wb.id, s.wb.bench.ID, s.id)
	for rows.Next() {
		var r agentRow
		if err := rows.Scan(&r.id, &r.folder, &r.branch, &r.cwd, &r.cwdAt); err != nil {
			return false, 0, fmt.Errorf("reading the workbench's sessions: %w", err)
		}
		info, isLive := live[r.id]
		if st, ok := starting[r.id]; ok && !isLive {
			working++
			occupied = occupied || occupies(st.branch, st.folder, "", s.wb.folder)
			continue
		}
		if !isLive {
			continue
		}
		working++
		occupied = occupied || occupies(r.branch, r.folder, trustedCwd(r, info), s.wb.folder)
	}
	if err := rows.Err(); err != nil {
		return false, 0, fmt.Errorf("reading the workbench's sessions: %w", err)
	}
	return occupied, working, nil
}

// trustedCwd is the row's reported working directory when it was reported
// in the live run (stamped at or after the run's start), else "" (D10).
func trustedCwd(r agentRow, info sessionhost.SessionInfo) string {
	if r.cwd == "" || info.StartedAtMs == 0 {
		return ""
	}
	at, ok := db.ParseAgentStateStamp(r.cwdAt)
	if !ok || at.Before(time.UnixMilli(info.StartedAtMs)) {
		return ""
	}
	return r.cwd
}

// occupies is SessionStartPlacement.occupies without git: a trusted cwd
// outside every session worktree is the folder; with none, a row not placed
// in a worktree whose folder is sessionFolder (the start's bench folder) is.
func occupies(branch, folder, cwd, sessionFolder string) bool {
	if cwd != "" {
		return WorktreeTop(cwd) == ""
	}
	return branch == "" && filepath.Clean(folder) == filepath.Clean(sessionFolder)
}

// hostDownReason is the row's reason when no host answers: a Linux start
// that systemd-run refused names its class (no detached spawn follows).
func hostDownReason(err error) string {
	const down = "the session host is not running"
	var um *sessionhost.UserManagerError
	if errors.As(err, &um) {
		return down + ": no systemd user manager (" + um.Class + ")"
	}
	return down
}

func (s *newStart) markFailed(ctx context.Context, reason string) {
	_ = s.d.DB.SetTerminalSessionLaunchError(context.WithoutCancel(ctx), s.id, reason, s.d.now())
}

// markFailedUncut is markFailed, but not of an early start its own context cut
// (the port's close, the finish's budget): then neither the host nor another
// start is at fault, and recordUnfinished writes StartNotFinishedReason.
func (s *newStart) markFailedUncut(ctx context.Context, reason string) {
	if !s.early || ctx.Err() == nil {
		s.markFailed(ctx, reason)
	}
}

// launch builds the argv (Launch) and hands it to session-host. A refused
// launch is recorded on the row (agent_error) and returned — except the
// host's row_running refusal (sessionhost.ErrRowRunning: another client's
// run of the row is live), returned unrecorded for the caller to answer; failNotice, when
// set, replaces the row's start_notice first (the setup command that never
// ran), so a reader that sees the failure sees the notice too. The files an
// agent's session needs (PrepareSession) are written right before the host
// is asked; when they cannot be, nothing launches and the next open writes
// them again. brief goes into those files; a row another client launched
// meanwhile keeps the files its run reads. gen is the row's launch_gen as this launch wrote it: a failure is
// recorded only while the row still holds it, never on a newer launch.
func launch(ctx context.Context, d Deps, c *sessionhost.Client, wb, row, gen int64, dir string, m Mode,
	codex *devpack.LaunchArgs, brief, setup, failNotice string,
) (run launchedRun, err error) {
	run = launchedRun{row: row, id: NewSessionID(), of: db.SessionLaunch{Gen: gen, Conversation: m.SessionID}}
	failed := func(reason string) { d.failLaunch(ctx, row, run.of, failNotice, reason) }
	shell := d.Shell
	if shell == "" {
		shell = os.Getenv("SHELL")
	}
	// Built before anything is stored: a launch that cannot be leaves the row
	// as it was. Built again below when the prompt is held.
	build := func() (Spec, error) { return Launch(m, row, dir, shell, codex, setup) }
	spec, err := build()
	if err != nil {
		failed("the launch could not be built")
		return run, err
	}
	if preparesSession(agentkind.Kind(m.Agent)) {
		// Before the look at the host, so a run that begins after it shows as
		// another mark. A row gone meanwhile launches and is stopped by the
		// caller.
		run.mark, err = d.DB.SessionRunMark(context.WithoutCancel(ctx), row)
		if err != nil && !errors.Is(err, db.ErrTerminalSessionNotFound) {
			failed("the session could not be read before its launch")
			return run, err //nolint:wrapcheck // the db names the row
		}
		// Asked again right before the files are written: the caller's look is
		// as old as the place and the brief took. A run that comes up after
		// this one is refused by the host below, its files already ours.
		list, err := c.List(ctx)
		if err != nil {
			failed("the session host could not be read")
			return run, fmt.Errorf("session %d did not launch: %w", row, err)
		}
		if info, ok := findRun(list, d.scope(), row); ok && !info.Exited {
			return run, fmt.Errorf("session %d is already running: %w", row, sessionhost.ErrRowRunning)
		}
	}
	in := harness.PrepareInput{Workspace: filepath.Dir(d.DBPath), DBPath: d.DBPath, Row: row,
		SessionID: m.SessionID, HookBinary: d.CLIPath, LoginEnv: d.LoginEnv, Brief: brief}
	env, err := PrepareSession(ctx, m.Agent, dir, in, wb)
	if err != nil {
		failed("the session's files could not be prepared: " + err.Error())
		return run, fmt.Errorf("session %d did not launch: %w", row, err)
	}
	// Nothing of the run is written here, neither before the host answers (a
	// launch it refuses as row_running would wipe the state of the live run)
	// nor after (the run's first hooks may already have written): the run
	// marks itself, in env's LaunchExportsEnv, or its first hook marks it.
	//
	// Last, so an arming of this moment counts; a launch that failed above
	// left no prompt on the row.
	var before string
	run.held, before, err = holdPrompt(ctx, d, c, row, run.mark, m)
	if errors.Is(err, db.ErrHeldPromptOtherRun) { // begun since the look at the host
		return run, fmt.Errorf("session %d is already running: %w", row, sessionhost.ErrRowRunning)
	}
	if err != nil {
		reason := err.Error()
		if refusal := (*workbenchfolders.Refusal)(nil); errors.As(err, &refusal) {
			reason = refusal.Detail
		}
		failed(reason)
		return run, fmt.Errorf("session %d did not launch: %w", row, err)
	}
	text := m.Prompt
	if run.held {
		m.Prompt = nil
		if spec, err = build(); err != nil {
			failed("the launch could not be built")
			return run, err
		}
	}
	spec.Env = append(spec.Env, env...)
	if d.beforeHost != nil {
		d.beforeHost(row)
	}
	spec = spec.WithConfigFile(d.ConfigPath)
	if check := LaunchCheckOf(ctx); check != nil {
		if err := check(ctx, row); err != nil {
			if run.held {
				run.held = d.keepsPrompt(ctx, row, *text, before)
			}
			failed(LaunchCheckFailedReason)
			return run, fmt.Errorf("session %d did not launch: %w", row, err)
		}
	}
	_, err = c.Launch(ctx, sessionhost.LaunchReq{
		Row: row, Run: run.id, Executable: spec.Executable, Args: spec.Args,
		Env: slices.Concat(baseEnv(spec.Executable), d.Env, spec.Env), Cwd: spec.Dir, Cols: launchCols, Rows: launchRows,
		Scope: d.scope(), Agent: m.Agent, Watch: watchSpec(d, m.Agent),
	})
	if errors.Is(err, sessionhost.ErrRowRunning) {
		// Another client launched the row first (the host keeps one live
		// run per row): no failure of the row; the caller answers its run.
		if run.held {
			run.held = d.keepsPrompt(ctx, row, *text, before)
		}
		return run, fmt.Errorf("session %d is already running: %w", row, err)
	}
	if err != nil {
		failed(launchFailure(err))
		return run, fmt.Errorf("session %d did not launch: %w", row, err)
	}
	return run, nil
}

// HoldsPrompt reports whether a launch of row, a session of agent, keeps its
// first prompt on the row and so needs a host with the plugin watch: an arming
// covers it, or it still holds a prompt. False for an agent with no plugin of
// ours and a row that is gone meanwhile.
func HoldsPrompt(d *db.DB, agent string, row int64) (bool, error) {
	if !agentkind.Kind(agent).HookPlugin() {
		return false, nil
	}
	now, err := d.PluginRunOf(row)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return false, nil
	}
	return now.Covered || now.HeldPrompt != "", err //nolint:wrapcheck // the db names the row
}

// holdPrompt takes m's first prompt out of the launch of a session an arming
// covers and stores it on the row: the session host types it once the agent's
// plugin has answered (spec 2026-12-26-opencode-watchman-design §3, P7).
// held: stored, so the launch must leave it out; before is what the row held
// until then. A prompt that cannot be stored refuses the launch. A launch only
// a host with the plugin watch can serve (a covered one, Watchman's own, one of
// a row that still holds a prompt) is refused on an older host. The prompt is
// stored before that refusal: the next launch of the row sends it. Nothing for
// an agent with no plugin of ours. db.ErrHeldPromptOtherRun: a run other than the
// one that wrote mark has begun on the row; nothing is stored.
//
// The writers of held_prompt besides this one are named in db/held_prompt.go.
func holdPrompt(ctx context.Context, d Deps, c *sessionhost.Client, row int64, mark string, m Mode) (held bool, before string, err error) {
	if !agentkind.Kind(m.Agent).HookPlugin() {
		return false, "", nil
	}
	needsWatch, err := HoldsPrompt(d.DB, m.Agent, row)
	if err != nil {
		return false, "", err
	}
	if m.Prompt != nil && needsWatch {
		if before, err = d.DB.HoldPrompt(context.WithoutCancel(ctx), row, mark, *m.Prompt); err != nil {
			return false, "", err //nolint:wrapcheck // the db names the row
		}
		held = true
	}
	if (needsWatch || IsWatchmanStart(ctx)) && !c.Supports(sessionhost.FeaturePluginWatch) {
		return held, before, &workbenchfolders.Refusal{Code: workbenchfolders.CodeHostOutdated, Agent: m.Agent,
			Detail: "Restart Watchtower's terminal host, then start the session."}
	}
	return held, before, nil
}

// keepsPrompt takes text back from a row whose live run belongs to another
// launch, and gives that run what the row held before. true: too late, text is
// the live run's: it was sent or dropped there, or could not be taken back.
func (d Deps) keepsPrompt(ctx context.Context, row int64, text, before string) bool {
	taken, left, err := d.DB.TakeBackHeldPrompt(context.WithoutCancel(ctx), row, text, before)
	if err != nil {
		log.Printf("sessionstart: session %d: %v", row, err)
		return !errors.Is(err, db.ErrTerminalSessionNotFound)
	}
	return !taken && left == ""
}

// watchSpec is the host's watch request for a launch of agent
// (TerminalCenter.watchSpec's twin, spec 2026-11-05 §3.5): an agent whose
// failed and interrupted turns are read from its rollout, or whose hooks a
// plugin of ours runs, with the workspace database; nil otherwise (a shell,
// Claude Code, no database).
func watchSpec(d Deps, agent string) *sessionhost.WatchSpec {
	if d.DBPath == "" || (!sessionagent.CapsOf(agent).RolloutWatch() && !agentkind.Kind(agent).HookPlugin()) {
		return nil
	}
	return &sessionhost.WatchSpec{Agent: agent, Database: d.DBPath}
}

// errClass is an error's class for a log line: its type, never its text.
func errClass(err error) string {
	var he *sessionhost.HostError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.As(err, &he):
		return "host"
	}
	return fmt.Sprintf("%T", err)
}

// launchFailure is agent_error's reason for a refused launch: the host's own
// message when it answered one.
func launchFailure(err error) string {
	var he *sessionhost.HostError
	if errors.As(err, &he) && he.Message != "" {
		return "launch refused: " + he.Message
	}
	return "the session host did not launch the session"
}

// originEnv is the background AI origin of a new session's agent (spec
// §4.3). A session an automation run started is that run's: a background
// trigger's run was claimed under consent, so its session is admitted as
// unit "run:<id>" and finishes even when the owner pauses meanwhile (D12),
// once it was claimed (runClaimed; an unclaimed one is background, not
// admitted);
// an owner-triggered run's session carries nothing (the run marker reads
// owner). A run that cannot be read falls back to the starting process's
// own origin, as does a session no run started.
func originEnv(ctx context.Context, q *db.DB, runID int64) []string {
	if runID != 0 {
		env, err := RunOriginEnv(ctx, q, runID)
		if err == nil {
			return env
		}
		log.Printf("sessionstart: automation run %d could not be read for its origin (%s)", runID, errClass(err))
	}
	return aiconsent.ChildEnv(ctx)
}

// RunOriginEnv is originEnv for the session of automation run runID, as its
// row says; the error when the run cannot be read.
func RunOriginEnv(ctx context.Context, q *db.DB, runID int64) ([]string, error) {
	run, err := q.GetAutomationRun(runID)
	if err != nil {
		return nil, err //nolint:wrapcheck // the callers fall back and log its class
	}
	if !aiconsent.BackgroundTrigger(run.Trigger) {
		return nil, nil
	}
	if !runClaimed(run) {
		// Never claimed under consent (still queued, or ended before it
		// started, the paused hold included): background, not admitted, so
		// its calls are refused while paused.
		return BackgroundOriginEnv(), nil
	}
	return aiconsent.ChildEnv(aiconsent.WithAdmitted(ctx, "run:"+strconv.FormatInt(runID, 10))), nil
}

// BackgroundOriginEnv marks an agent's calls as background, admitted by
// nothing: they are refused while background AI is paused.
func BackgroundOriginEnv() []string { return []string{aiconsent.EnvOrigin + "=background"} }

// runClaimed reports whether run was claimed, which for a background
// trigger happens only under consent: it left the queue with a start time,
// and it is not the paused hold's cancel (CancelQueuedBackgroundPaused).
// The Desktop's twin is TerminalSessionQueries' automation_run_claimed
// (shared fixture internal/aiconsent/testdata/run_session_origin.json).
func runClaimed(run *db.AutomationRun) bool {
	if run.Status == "queued" || run.StartedAt == nil {
		return false
	}
	return run.Status != "cancelled" || run.Error != aiconsent.ErrPaused.Error()
}

// baseEnv is a hosted launch's environment before its own entries, as the
// Desktop's processEnvironment gives it: SwiftTerm's terminal basics, the
// owner's identity and home, then SHELL.
func baseEnv(shell string) []string {
	env := []string{"TERM=xterm-256color", "COLORTERM=truecolor", "LANG=en_US.UTF-8"}
	for _, name := range []string{"LOGNAME", "USER", "DISPLAY", "LC_TYPE", "HOME"} {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return append(env, "SHELL="+shell)
}

// existingRow is a target's session as reopen reads it.
type existingRow struct {
	id, workbench  int64
	kind, folder   string
	agentSessionID string
}

// latestTargetSession is the target's most recently active session on the
// workbench (TerminalSessionPolicy.sessionForTarget), of agent when one is
// named, never one of hidden (the Desktop's Undo batch, PROJ-17) nor one
// being deleted (delete_requested_at, #1716). A helper that inherited the
// target (target_inherited 1) is picked only when nothing else is on it. With no
// agent named, a row of a kind this version does not know (a newer
// version's) counts too, so reopen refuses it rather than a new session
// starting beside it (A7b).
func latestTargetSession(ctx context.Context, q *db.DB, target, wb int64, agent string, hidden map[int64]bool) (existingRow, bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, kind, folder_path, COALESCE(agent_session_id, '')
		FROM terminal_sessions WHERE target_id = ? AND project_id = ? AND kind <> 'shell'
		  AND (? = '' OR kind = ?) AND `+db.NotDeletingSQL+`
		ORDER BY target_inherited = 1, last_active_at DESC, id DESC`, target, wb, agent, agent)
	if err != nil {
		return existingRow{}, false, fmt.Errorf("reading target %d's sessions: %w", target, err)
	}
	defer rows.Close()
	for rows.Next() {
		r := existingRow{workbench: wb}
		if err := rows.Scan(&r.id, &r.kind, &r.folder, &r.agentSessionID); err != nil {
			return existingRow{}, false, fmt.Errorf("reading target %d's sessions: %w", target, err)
		}
		if !hidden[r.id] {
			return r, true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return existingRow{}, false, fmt.Errorf("reading target %d's sessions: %w", target, err)
	}
	return existingRow{}, false, nil
}

// reopen answers a target's existing session: running in the host already,
// it is answered as is; else it resumes (a row whose agent has no id of its
// own yet, or whose conversation is gone, starts again with no prompt:
// conversationToResume). A row of a kind this version does not
// know is never launched — no shell and no Claude Code in its place (A7b):
// it is *handlers.AgentNotFoundError with that kind, which the hub refuses
// not_supported.
func reopen(ctx context.Context, d Deps, r existingRow) (handlers.StartResult, error) {
	agent := agentkind.Kind(r.kind)
	_, known := agentkind.Parse(r.kind)
	var plan launchPlan
	if known {
		if err := agent.LaunchError(); err != nil {
			return handlers.StartResult{}, fmt.Errorf("reopening terminal session %d: %w", r.id, err)
		}
		if err := providers.Allowed(r.kind); err != nil {
			return handlers.StartResult{}, err //nolint:wrapcheck // the policy's own sentence is the message
		}
		var err error
		if plan, err = planLaunch(ctx, d, agent, r.workbench); err != nil {
			return handlers.StartResult{}, err
		}
	}
	// One reopen of a row at a time, across processes (lockReopen): the
	// second lists the host after the first launched and answers its run.
	// The lock is let go once the host holds the launch, not after the
	// launch watch, so a later open answers at once.
	unlock, err := lockReopen(ctx, d.DBPath, r.id, d.wake.lockWait())
	if err != nil {
		return handlers.StartResult{}, err
	}
	var unlockOnce sync.Once
	release := func() { unlockOnce.Do(unlock) }
	defer release()
	c, done, err := d.lease(ctx)
	if err != nil {
		return handlers.StartResult{}, err
	}
	var hostErr error
	handedOver := false // the watch in the background lets c go
	defer func() {
		if !handedOver {
			done(hostErr)
		}
	}()
	list, err := c.List(ctx)
	if err != nil {
		hostErr = err
		return handlers.StartResult{}, fmt.Errorf("listing the session host: %w", err)
	}
	if info, ok := findRun(list, d.scope(), r.id); ok && !info.Exited {
		if d.wake != nil {
			// A run came up while the wake waited: nothing to wake.
			return handlers.StartResult{}, ErrWakeLive
		}
		return handlers.StartResult{SessionID: r.id, State: StateRunning}, nil
	}
	// A live run in an earlier session host (#3134) is never relaunched
	// beside: refused with the reason (not adopted). To a wake it is a live
	// run like the host's own (ErrWakeLive: no failed wake row).
	if err := d.refuseLegacy(ctx, r.id); err != nil {
		if lr := (*LegacyRunError)(nil); d.wake != nil && errors.As(err, &lr) {
			err = fmt.Errorf("%w: %w", ErrWakeLive, err)
		}
		return handlers.StartResult{}, err
	}
	if d.wake != nil && !slices.Contains(c.Features(), sessionhost.FeatureRowGuard) {
		// An older host launches a second run beside a racing open: the
		// wake waits for a host that refuses it. Before Admit: no row.
		return handlers.StartResult{}, &NoRowGuardError{HostPid: c.Pid()}
	}
	// judged is the conversation a wake's Admit judges (read just before
	// it, under the reopen lock): the launch below must resume that one. A
	// row marked deleting (or gone) since is not woken: nothing is charged
	// and the message stays queued until the cascade removes it.
	judged, bindWake := "", false
	if d.wake != nil && d.wake.Admit != nil {
		err := d.DB.QueryRowContext(ctx, `SELECT COALESCE(agent_session_id, '') FROM terminal_sessions
			WHERE id = ? AND `+db.NotDeletingSQL, r.id).Scan(&judged)
		if errors.Is(err, sql.ErrNoRows) {
			return handlers.StartResult{}, ErrWakeReplaced
		}
		if err != nil {
			return handlers.StartResult{}, fmt.Errorf("waking session %d: %w", r.id, err)
		}
		bindWake = true
		live, _ := liveRunSnapshot(list, d.scope())
		running := make(map[int64]bool, len(live))
		for row := range live {
			running[row] = true
		}
		ok, err := d.wake.Admit(ctx, running)
		if err != nil {
			return handlers.StartResult{}, fmt.Errorf("waking session %d: %w", r.id, err)
		}
		if !ok {
			return handlers.StartResult{}, ErrWakeSkipped
		}
	}
	if !known {
		return handlers.StartResult{}, &handlers.AgentNotFoundError{Agent: r.kind}
	}
	// Built once the row is known not to run, under its reopen lock alone:
	// no other session waits for it.
	brief := d.brief(ctx, r.workbench, r.id, agent)
	// The launch's touch bumps launch_gen and reads the conversation id in
	// one statement (#2965). Writers of the id meanwhile: the Desktop's
	// Start fresh (a new id, its own launch_gen bump), its undo (writes
	// only while launch_gen is still Start fresh's, so after this bump it
	// is refused; an undo that committed first is read here), the agent's
	// SessionStart hooks, and another reopen (serialised by the reopen
	// lock). Whatever committed before this statement is the id launched.
	// A wake is bound to the conversation its Admit judged: its touch
	// matches only while the row still holds that id and is not marked
	// deleting. No row matched means Start fresh (or its undo) replaced
	// the id, or a delete marked the row, after the judgement: the wake
	// stops before the launch with no launch_gen bump and no
	// last_active_at touch (ErrWakeReplaced), so a pending Start fresh undo
	// still holds its generation, and the deliverer drops its row
	// uncharged and keeps the message queued.
	// The install goes before the touch, so a wake that StillOn refuses
	// after it leaves launch_gen (a pending Start fresh undo's generation)
	// as it was. StillOn must follow the install (the slow step the switch
	// can change during) and precede the touch, so a wake refused there
	// (or by the touch) has still installed its files: they are the same
	// files every launch writes, harmless in a folder that does not launch.
	_, _ = EnsureInstall(ctx, d, r.id, r.workbench, r.folder, agent) // logged; the launch goes on
	if d.wake != nil && d.wake.StillOn != nil {
		on, err := d.wake.StillOn(ctx)
		if err != nil || !on {
			return handlers.StartResult{}, errors.Join(ErrWakeOff, err)
		}
	}
	var stored, transcript string
	var gen int64
	var decided resumeDecision
	touch, args := `UPDATE terminal_sessions SET last_active_at = strftime('%Y-%m-%dT%H:%M:%SZ','now'),
		launch_gen = launch_gen + 1
		WHERE id = ?`, []any{r.id}
	if bindWake {
		touch += ` AND COALESCE(agent_session_id, '') = ? AND ` + db.NotDeletingSQL
		args = append(args, judged)
	}
	err = d.DB.QueryRowContext(ctx, touch+` RETURNING COALESCE(agent_session_id, ''), COALESCE(agent_transcript_path, ''), launch_gen`,
		args...).Scan(&stored, &transcript, &gen)
	switch {
	case err == nil:
		decided, err = d.conversationToResume(ctx, r.id, agent, db.SessionLaunch{Gen: gen, Conversation: stored}, transcript)
		if err != nil {
			return handlers.StartResult{}, err
		}
		r.agentSessionID = decided.conversation
	case bindWake && errors.Is(err, sql.ErrNoRows):
		return handlers.StartResult{}, ErrWakeReplaced
	case !errors.Is(err, sql.ErrNoRows): // a row gone meanwhile launches as read, as before
		return handlers.StartResult{}, fmt.Errorf("opening session %d: %w", r.id, err)
	}
	m := Mode{Agent: r.kind, SessionID: r.agentSessionID, Resume: r.agentSessionID != ""}
	if d.wake != nil && d.wake.Unit != nil {
		// A wake is background work admitted under consent (BGAI-01): the
		// agent's own watchtower calls carry that admission.
		m.OriginEnv = aiconsent.ChildEnv(aiconsent.WithAdmitted(ctx, d.wake.Unit()))
	}
	if beforeReopenLaunch != nil {
		beforeReopenLaunch(r.id)
	}
	flags, _, err := plan.forSession(ctx, d, r.workbench, r.id, gen, m, "")
	if err != nil {
		return handlers.StartResult{}, err
	}
	m.Resume = m.Resume && resumes(flags)
	run, err := launch(ctx, d, c, r.workbench, r.id, gen, r.folder, m, flags, brief(), "", "")
	release()
	if errors.Is(err, sessionhost.ErrRowRunning) {
		// A launch path outside the reopen lock (the Desktop's click or
		// Restart, a new session's first launch) won the row: the host
		// refused a second live run. An open answers that run; a wake did
		// not bring it up, and says so.
		if d.wake != nil {
			return handlers.StartResult{}, ErrWakeRaced
		}
		return handlers.StartResult{SessionID: r.id, State: StateRunning}, nil
	}
	if err == nil && d.wake != nil {
		// A delete can mark the row between the touch and the launch (agent
		// bus #2965): the Desktop's commit writes the mark, then lists the
		// host's runs to stop them, and this launch can land after that list.
		// Read again now the run is up: a marked (or gone) row's run is
		// stopped at once, so no automatic run outlives a delete. Writers:
		// the Desktop's commit and the hub's session_close mark the row; the
		// touch refuses a row marked first; a mark after the touch is seen
		// here, after the launch, or by the Desktop's stop. A read that
		// fails stops the run too (fail closed). Only the run this wake
		// launched is stopped (a click's relaunch since stays), within
		// wakeRollbackWait. A stop whose exit is not confirmed is its own
		// error, not ErrWakeReplaced: the wake row settles failed, so the
		// cool-down holds instead of an uncharged retry next tick.
		if gone, rerr := deletingSince(ctx, d, r.id); gone || rerr != nil {
			if serr := stopWakeRun(ctx, c, d.scope(), r.id, run.id); serr != nil {
				hostErr = serr
				log.Printf("sessionstart: session %d: the wake's run of a deleting row could not be stopped (%s)", r.id, errClass(serr))
				return handlers.StartResult{}, fmt.Errorf("waking session %d: the row was marked deleting after the launch, and its run's exit is not confirmed: %w", r.id, serr)
			}
			if rerr != nil {
				return handlers.StartResult{}, fmt.Errorf("waking session %d: reading the row after the launch: %w", r.id, rerr)
			}
			return handlers.StartResult{}, ErrWakeReplaced
		}
	}
	if err == nil {
		handedOver, err = watchReopened(ctx, d, c, done, run, agent, r.id, gen, decided)
	}
	if err != nil {
		hostErr = err
		return handlers.StartResult{SessionID: r.id, State: StateFailed}, err
	}
	return handlers.StartResult{SessionID: r.id, State: StateRunning}, nil
}

// watchReopened watches a reopen's launch and says how it started.
// Deps.watchLater may take the watch over: handedOver is then true, err is nil,
// and the watch in the background lets the host client go (done).
func watchReopened(ctx context.Context, d Deps, c *sessionhost.Client, done func(error),
	run launchedRun, agent agentkind.Kind, row, gen int64, decided resumeDecision) (handedOver bool, err error) {
	watch := func(ctx context.Context) error {
		err := watchLaunch(ctx, d, c, run, agent)
		if err == nil {
			d.sayHowItStarted(ctx, row, gen, decided)
		}
		return err
	}
	if d.watchLater != nil && d.watchLater(row, func(ctx context.Context) (err error) {
		defer func() { done(err) }()
		return watch(ctx)
	}) {
		return true, nil
	}
	return false, watch(ctx)
}

// wakeRollbackWait bounds stopWakeRun as a whole (list, stop, the exit
// wait, forget): the stop's own exit wait with room for the host's answers.
// A var so a test can shorten it.
var wakeRollbackWait = stopExitWait + sessionhost.CheckTimeout

// stopWakeRun stops the run a wake just launched (run, from launch) and only
// it, past a cancelled ctx but within wakeRollbackWait. A run of the row
// that is not this one (a relaunch since), or this one already exited, is
// left alone and counts as gone (nil). Any other error means its exit is
// not confirmed.
func stopWakeRun(ctx context.Context, c hostStopper, scope string, row int64, run string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wakeRollbackWait)
	defer cancel()
	list, err := c.List(ctx)
	if err != nil {
		return fmt.Errorf("listing the session host: %w", err)
	}
	info, ok := findRun(list, scope, row)
	if !ok || info.Exited || info.Run != run {
		return nil
	}
	err = stopLaunchOn(ctx, c, scope, row, info.Launch)
	if errors.Is(err, ErrRunChanged) {
		return nil
	}
	return err
}

// deletingSince says row is marked deleting or gone, read past a cancelled
// ctx (the wake's post-launch check must not skip on a cancel).
func deletingSince(ctx context.Context, d Deps, row int64) (bool, error) {
	var one int
	err := d.DB.QueryRowContext(context.WithoutCancel(ctx), `SELECT 1 FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL,
		row).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading session %d: %w", row, err)
	}
	return false, nil
}

// launchError records on row that its launch l never ran, unless the row was
// launched again since. A wake's launch keeps finished_at: a failed
// automatic launch must not turn a finished sub-session into one any peer
// may wake.
func (d Deps) launchError(ctx context.Context, row int64, l db.SessionLaunch, reason string) error {
	return d.DB.SetSessionLaunchError(ctx, row, l, reason, d.now(), d.wake != nil) //nolint:wrapcheck // the db names the row
}

// findRun is the row's run in this scope: the running one, else the latest
// launch that exited and was not forgotten.
func findRun(list []sessionhost.SessionInfo, scope string, row int64) (sessionhost.SessionInfo, bool) {
	var best sessionhost.SessionInfo
	found := false
	for _, info := range list {
		if info.Row != row || info.Scope != scope {
			continue
		}
		better := !found || (best.Exited && !info.Exited) || (best.Exited == info.Exited && info.Launch > best.Launch)
		if better {
			best, found = info, true
		}
	}
	return best, found
}

// WorkOnPrompt is TerminalLaunch.workOnPrompt: the group wording when the
// target has sub-targets and the skill knows that wording, else the target
// wording.
func WorkOnPrompt(targetID int64, isGroup, skillKnowsGroups bool) string {
	noun := "target"
	if isGroup && skillKnowsGroups {
		noun = "group"
	}
	return "Work on " + noun + " #" + strconv.FormatInt(targetID, 10) + " using the " + devpack.WorkbenchSkillName + " skill."
}

// ProvisionalTitle is TerminalSessionNaming.provisional: "New session ·
// HH:MM" in local time, until the AI title replaces it.
func ProvisionalTitle(now time.Time) string {
	return "New session · " + now.Local().Format("15:04")
}

// Slug is SessionStartPlacement.slug: `<target id>-<words>` (the target's
// text folded to lowercase ASCII words, each added while the whole stays
// within 40 characters) or `session-<n>` without a target.
func Slug(targetID *int64, targetText string, sessionNumber int) string {
	if targetID == nil {
		return "session-" + strconv.Itoa(sessionNumber)
	}
	var folded strings.Builder
	for _, r := range norm.NFD.String(targetText) {
		if !unicode.Is(unicode.Mn, r) {
			folded.WriteRune(unicode.ToLower(r))
		}
	}
	words := strings.FieldsFunc(folded.String(), func(r rune) bool {
		return r > unicode.MaxASCII || !(unicode.IsLetter(r) || unicode.IsDigit(r))
	})
	out := strconv.FormatInt(*targetID, 10)
	for _, w := range words {
		if len(out)+1+len(w) <= 40 {
			out += "-" + w
		}
	}
	return out
}

// WorktreeTop is SessionStartPlacement.worktreeTop: the ancestor of cwd
// whose parent's last two components are `.claude/worktrees`, "" outside
// one. A string walk: the path is not resolved.
func WorktreeTop(cwd string) string {
	var parts []string
	for _, p := range strings.Split(cwd, "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	for i := 2; i < len(parts); i++ {
		if parts[i-2] == ".claude" && parts[i-1] == "worktrees" {
			top := strings.Join(parts[:i+1], "/")
			if strings.HasPrefix(cwd, "/") {
				top = "/" + top
			}
			return top
		}
	}
	return ""
}

// NewSessionID is a new lowercase canonical UUID (version 4): a new Claude
// session's id, and a launch's run token.
func NewSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
