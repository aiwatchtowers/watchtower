package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/logredact"
	"watchtower/internal/ownerlines"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
)

// The guard hook's budgets (spec 2026-11-16-watchman-design §5 item 3): the
// database reads together (the arm read and, armed, the session's worktrees
// and the owner's limits) — past it the database counts as unreadable and
// the arm sidecar decides; each statement's wait for a lock; the live
// branch read. With the input wait the hook ends well inside its 5 s.
const (
	watchmanGuardReadBudget = 500 * time.Millisecond
	watchmanGuardBusy       = 500 * time.Millisecond
	watchmanGuardGitWait    = 500 * time.Millisecond
	// watchmanGuardRefsWait bounds the read of what an owner's stopped push
	// or merge would do; past it a push goes back to the agent.
	watchmanGuardRefsWait = time.Second
	// watchmanGuardLinesWait bounds the read of what the owner wrote before a
	// merge takes its pass, all its sessions together.
	watchmanGuardLinesWait = time.Second
	// watchmanGuardLineRunes caps one denial's line in the journal, so a
	// few fit the item's question.
	watchmanGuardLineRunes = 400
	// watchmanGuardCheckBytes caps a call Watchman checks. A call that
	// passes has no such limit.
	watchmanGuardCheckBytes = 64 << 10
)

// watchmanGuardMergeLimit is the time from the hook's start to its answer on a
// merge, all its steps together: an agent gives the hook 5 s, and one it kills
// refuses nothing. A var for tests.
var watchmanGuardMergeLimit = 3500 * time.Millisecond

// watchmanGuardTakeTime is what must be left of watchmanGuardMergeLimit for a
// pass to be taken: the wait for a lock on the database. A var for tests.
var watchmanGuardTakeTime = watchmanGuardBusy

// watchmanGuardCardLimit is the time from the hook's start by which what follows a
// merge's refusal, the owner's card above all, is given up. A var for tests.
var watchmanGuardCardLimit = 4500 * time.Millisecond

// What the agent reads instead of a call of class review (spec
// 2026-12-25-watchman-fewer-handoffs "What the agent reads", "When something
// fails"; the rewrite texts are watchman.RewriteText).
const (
	guardChecking      = "Watchman is checking this call (#%d). Continue with other work; the answer comes as a line. Do not ask the owner to run it."
	guardMergeChecking = "Watchman is checking pull request #%d and its CI (#%d). Continue with other work; the command to run comes as a line. Do not ask the owner to merge it."
	guardRefused       = "Watchman: do not run this. %s"
	guardCannotCheck   = "Watchman cannot check this now. Try again in a minute, or do it another way."
	guardPassUnread    = "Watchman could not read whether the owner allowed this. Run the same command again in a moment."
	guardTooLarge      = "This call is too large to check. Split it."
	guardTooManyChecks = "Too many checks are waiting. Do it another way."
)

var (
	workbenchWatchmanGuardFlagWorkbench string
	workbenchWatchmanGuardFlagAgent     string
)

var workbenchWatchmanGuardCmd = &cobra.Command{
	Use:   "watchman-guard",
	Short: "The Watchman guard: a PreToolUse hook denying hard-limit actions in a session handed to Watchman",
	Long: "Installed by `integrate claude-code|codex` with the other workbench hooks (PreToolUse, every tool); it\n" +
		"always exits 0. In the Desktop session named by " + terminalSessionEnv + ", while that session is\n" +
		"handed to Watchman, a tool call that hits a hard limit (a push to main, a force push, a release, a\n" +
		"tag, a message others see, a delete outside the worktree, ... or a limit the owner added with\n" +
		"`watchman limits add`) is denied: the agent is told it is parked for the owner and to continue with\n" +
		"other work, and the denial waits for the owner in Watchman's journal. A command that may hide such an\n" +
		"action is sent back to the agent to split; any other call the guard cannot judge is queued for\n" +
		"Watchman, whose yes lets the identical call run once within 30 minutes. With auto_merge = all the\n" +
		"merge of a pull request is queued for him too, unless the goal's own merge rule (merge_cap) leaves\n" +
		"it to the owner. A session not handed to Watchman costs one row read. When the database cannot be read in time, the arm sidecar decides.",
	PersistentPreRunE:  func(*cobra.Command, []string) error { return nil },
	Args:               cobra.ArbitraryArgs,
	FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlags: true},
	RunE: func(cmd *cobra.Command, _ []string) error {
		runLegacyHook(cmd, "watchman-guard", workbenchWatchmanGuardFlagAgent, workbenchWatchmanGuardFlagWorkbench,
			harness.HookWatchmanGuard, "watchman guard skipped")
		return nil
	},
}

func init() {
	workbenchWatchmanGuardCmd.Flags().StringVar(&workbenchWatchmanGuardFlagWorkbench, workbenchFlag, "", "workbench id")
	addHookAgentFlag(workbenchWatchmanGuardCmd, &workbenchWatchmanGuardFlagAgent)
	workbenchCmd.AddCommand(workbenchWatchmanGuardCmd)
}

// watchmanGuardStore is what the guard reads and writes; *db.DB in the hook.
type watchmanGuardStore interface {
	WatchmanArmedSession(sessionID int64) (db.ArmedSession, bool, error)
	SessionWorktrees(ctx context.Context, sessionID int64) ([]db.SessionWorktree, error)
	WatchmanExtraLimits() ([]db.WatchmanExtraLimit, error)
	WatchmanMergeRuleFor(ctx context.Context, workbenchID, sessionID, targetID int64) (db.WatchmanMergeRule, error)
	TakeGuardPass(sessionID int64, keys []string, by string, now time.Time) (db.GuardState, error)
	TakeMergeGuardPass(ctx context.Context, workbenchID, sessionID, targetID int64, key string, now time.Time) (db.GuardState, error)
	MergeGuardPass(ctx context.Context, sessionID int64, key string, now time.Time) (id int64, pr db.GuardPR, err error)
	WithdrawMergePass(itemID int64, reason string, now time.Time) (bool, error)
	RetakePushPass(sessionID int64, keys []string, push string, now time.Time) (bool, error)
	QueueGuardCheck(c db.GuardCall, now time.Time) (id int64, inserted bool, err error)
	RecordGuardRewrite(c db.GuardCall, now time.Time) error
	GuardPassJustUsed(sessionID int64, now time.Time) (bool, error)
	ParkWatchmanGuard(it db.WatchmanItem, at time.Time) error
	EndTerminalDialog(d db.TerminalDialog) error
	Close() error
}

// watchmanGuardDeps are the guard's outside world; tests replace them.
type watchmanGuardDeps struct {
	open    func() (watchmanGuardStore, error)
	sidecar func() (watchmanact.Sidecar, error)
	// branch is the checked-out branch in dir, "" when it cannot be read.
	branch func(ctx context.Context, dir string) string
	after  func(time.Duration) <-chan time.Time
	now    func() time.Time
	// push and merge read what the owner's stopped call would do, from its
	// text and the local repository of the folder it starts in.
	push func(ctx context.Context, dir string, r watchman.PermissionAsk) (*db.GuardPush, error)
	// plainPush is push for a call whose text shows no owner's action.
	plainPush func(ctx context.Context, dir string, r watchman.PermissionAsk) (*db.GuardPush, error)
	merge     func(ctx context.Context, dir string, r watchman.PermissionAsk) (*db.GuardPR, error)
	// ownerWrote reports whether the owner wrote, in a session whose work the
	// merge of pr lands or in sessionID that runs it, since the last moment that
	// settled it (watchmanact.OwnerWroteBeforeMerge). Asked after open.
	ownerWrote func(ctx context.Context, sessionID int64, pr db.GuardPR) (bool, error)
	// wake tells the daemon about a new check, wakeMerge about a stopped
	// merge whose pull request it has to read.
	wake, wakeMerge func()
}

func defaultWatchmanGuardDeps() watchmanGuardDeps {
	var ownerWrote func(ctx context.Context, sessionID int64, pr db.GuardPR) (bool, error) // on the database open opened
	return watchmanGuardDeps{
		open: func() (watchmanGuardStore, error) {
			cfg, err := loadWorkbenchCLIConfig()
			if err != nil {
				return nil, err
			}
			d, err := db.OpenExistingRW(cfg.DBPath(), watchmanGuardBusy)
			if err != nil {
				return nil, err
			}
			ownerWrote = func(ctx context.Context, sessionID int64, pr db.GuardPR) (bool, error) {
				lines := ownerLinesReader(d, func(ctx context.Context) (map[int64]time.Time, error) { return checkinRunStarts(ctx, cfg) },
					ownerlines.NoPrograms())
				return watchmanact.OwnerWroteBeforeMerge(ctx, d, lines, sessionID, pr)
			}
			return d, nil
		},
		ownerWrote: func(ctx context.Context, sessionID int64, pr db.GuardPR) (bool, error) {
			if ownerWrote == nil {
				return false, errors.New("the database is not open")
			}
			return ownerWrote(ctx, sessionID, pr)
		},
		sidecar: func() (watchmanact.Sidecar, error) {
			cfg, err := loadWorkbenchCLIConfig()
			if err != nil {
				return watchmanact.Sidecar{}, err
			}
			return watchmanact.ReadSidecar(watchmanact.SidecarPath(cfg.WorkspaceDir()))
		},
		branch: gitCurrentBranch,
		after:  time.After,
		now:    time.Now,
		push: func(ctx context.Context, dir string, r watchman.PermissionAsk) (*db.GuardPush, error) {
			return watchmanact.ReadGuardPush(ctx, watchmanact.GitRead, dir, r)
		},
		plainPush: func(ctx context.Context, dir string, r watchman.PermissionAsk) (*db.GuardPush, error) {
			return watchmanact.ReadPlainPush(ctx, watchmanact.GitRead, dir, r)
		},
		merge: func(ctx context.Context, dir string, r watchman.PermissionAsk) (*db.GuardPR, error) {
			return watchmanact.StoppedMerge(ctx, watchmanact.GitRead, dir, r)
		},
		wake: wakeWatchmanFromGuard, wakeMerge: wakeWatchmanFromGuard,
	}
}

func wakeWatchmanFromGuard() {
	cfg, err := loadWorkbenchCLIConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "watchtower: watchman guard: the daemon was not woken: %v\n", err)
		return
	}
	permissionWatchmanWake(cfg)
}

// gitCurrentBranch is `git rev-parse --abbrev-ref HEAD` in dir, "" on any
// failure (the hard-limit table then treats the branch as shared).
func gitCurrentBranch(ctx context.Context, dir string) string {
	if dir == "" {
		return ""
	}
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// watchmanGuardRead is the guard's database read: whether the session is
// armed and, armed, the places it may touch and the owner's limits. err is
// an open or arm-read failure (the sidecar then decides); extraErr a failed
// read of the owner's limits (an armed session then denies every call);
// warn collects the other failures.
type watchmanGuardRead struct {
	store     watchmanGuardStore
	armed     bool
	session   db.ArmedSession
	worktrees []string
	extra     []db.WatchmanExtraLimit
	err       error
	extraErr  error
	warn      []string
}

// readWatchmanGuard reads session rowID's arming on the store, and only
// when it is armed anything more.
func readWatchmanGuard(deps watchmanGuardDeps, rowID int64) (r watchmanGuardRead) {
	defer func() {
		if p := recover(); p != nil {
			r.err = fmt.Errorf("panic: %v", p)
		}
	}()
	store, err := deps.open()
	if err != nil {
		return watchmanGuardRead{err: err}
	}
	return readGuardStore(store, rowID)
}

// readGuardStore is readWatchmanGuard on an open store.
func readGuardStore(store watchmanGuardStore, rowID int64) (r watchmanGuardRead) {
	r.store = store
	if r.session, r.armed, r.err = store.WatchmanArmedSession(rowID); r.err != nil || !r.armed {
		return r
	}
	wts, err := store.SessionWorktrees(context.Background(), rowID)
	if err != nil {
		r.warn = append(r.warn, err.Error())
	}
	for _, w := range wts {
		r.worktrees = append(r.worktrees, w.Root)
	}
	r.extra, r.extraErr = store.WatchmanExtraLimits()
	return r
}

// watchmanGuardRun is one run's output state: whether the session is known
// armed and whether the denial was printed, for the panic path.
type watchmanGuardRun struct {
	stdout, stderr io.Writer
	h              harness.Harness
	start          time.Time
	armed          bool

	mu     sync.Mutex // a merge is answered beside the run (answerMerge)
	denied bool
	over   bool // the run was answered without that one: it prints nothing more
}

func (g *watchmanGuardRun) deny(reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.denied && !g.over {
		g.denied = true
		writeToolDenial(g.stdout, g.h, reason)
	}
}

// denyOver is deny with the run's last word.
func (g *watchmanGuardRun) denyOver(reason string) {
	g.deny(reason)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.over = true
}

func (g *watchmanGuardRun) isDenied() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.denied
}

func (g *watchmanGuardRun) warn(format string, args ...any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.over {
		fmt.Fprintf(g.stderr, "watchtower: watchman guard: "+format+"\n", args...)
	}
}

// left is what is left of watchmanGuardMergeLimit.
func (g *watchmanGuardRun) left() time.Duration {
	return watchmanGuardMergeLimit - time.Since(g.start)
}

// runWatchmanGuard is the PreToolUse hook. Its stdout is the agent's
// decision: nothing lets the tool run, the denial JSON stops it. No Desktop
// session (no terminal row) or a session not armed prints nothing, after one
// row read. Armed, the call's class (watchman.Classify) decides first, and a
// call that passes costs nothing more; a stopped one goes to guardStop.
// Armed, it fails closed with `unreadable`, for the owner:
// a hook input it cannot read, owner's limits it cannot read (from the
// database, or a sidecar marked limits-unavailable), a sidecar that exists
// but cannot be read, a panic. The database not read within
// watchmanGuardReadBudget → the arm sidecar decides (with the owner's
// limits it carries), nothing is journalled and no pass is looked up. There an
// armed target or an unreadable sidecar means armed, except for a kind Watchman
// takes no session of (agentkind.Kind.Unguarded): that one is armed only when
// it is listed.
func runWatchmanGuard(stdin io.Reader, stdout, stderr io.Writer, h harness.Harness, deps watchmanGuardDeps) {
	rowID, ok, err := terminalSessionRowID()
	if !ok || err != nil {
		return
	}
	g := &watchmanGuardRun{stdout: stdout, stderr: stderr, h: h, start: time.Now()}
	defer func() {
		if p := recover(); p != nil && g.armed {
			g.deny(watchmanGuardReason(watchman.LimitUnreadable))
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), askGuardInputWait)
	in, inErr := readHookEvent(ctx, stdin, hookStdinLimit, h)
	cancel()
	inputOK := inErr == nil && in.ToolName != ""

	reads := make(chan watchmanGuardRead, 1)
	go func() { reads <- readWatchmanGuard(deps, rowID) }()
	var read watchmanGuardRead
	select {
	case read = <-reads:
	case <-deps.after(watchmanGuardReadBudget):
		read.err = fmt.Errorf("the database was not read within %s", watchmanGuardReadBudget)
		go func() { // close the late handle, should the read still end
			if late := <-reads; late.store != nil {
				_ = late.store.Close()
			}
		}()
	}
	if read.store != nil {
		defer func() { _ = read.store.Close() }()
	}
	for _, w := range read.warn {
		g.warn("%s", w)
	}

	// The guard sees every tool call of an armed session: a shape the table
	// cannot see into denies only with a hard-limit word in sight.
	ask, dir := read.ask(in)
	extra, unreadable := read.extra, read.extraErr != nil
	if read.extraErr != nil {
		g.warn("the owner's limits: %v", read.extraErr)
	}
	if read.err != nil {
		g.warn("%s; the arm sidecar decides", hookErrorText(read.err))
		// Watchman takes no session of an unguarded kind, so only a session the
		// sidecar names (another agent's, this one run inside it) is armed.
		neverArmed := agentkind.Kind(h.ID()).Unguarded()
		sc, err := deps.sidecar()
		if err != nil && neverArmed {
			g.warn("%s", hookErrorText(err))
		} else if err != nil { // a sidecar that is there but cannot be read: armed, unreadable
			g.warn("%s", hookErrorText(err))
			g.armed, unreadable = true, true
		} else {
			g.armed = slices.Contains(sc.Sessions, rowID) || (sc.TargetsArmed && !neverArmed)
			unreadable = unreadable || sc.LimitsUnavailable // not all the owner's limits are in it
		}
		ask.Worktrees, extra = sidecarWorktreesOf(sc, in.Cwd), sc.Limits
	} else {
		g.armed = read.armed
	}
	if !g.armed {
		return
	}
	stop := guardStop{run: g, deps: deps, read: read, in: in, session: rowID, dir: dir}
	defer stop.endDialog()
	unreadRun := runsUnread(in)
	inputOK = inputOK && !unreadRun
	if !inputOK || unreadable {
		if inErr != nil {
			g.warn("the hook input: %v", inErr)
		}
		reason := watchmanGuardReason(watchman.LimitUnreadable)
		if !inputOK && in.UnreadHint != "" {
			reason += " (" + in.UnreadHint + ")"
		}
		why := "the hook input or the owner's limits could not be read"
		if unreadRun && !unreadable {
			why = "the files this command changes could not be read"
		}
		if in.OwnTool && inErr == nil && !unreadable {
			why = agentkind.Kind(h.ID()).DisplayName() + "'s own tool, not allowed while Watchman has the session"
		}
		g.deny(reason)
		stop.park(db.WatchmanItem{ParkReason: string(watchman.LimitUnreadable), Question: watchmanGuardLine(watchman.LimitUnreadable,
			cmp.Or(in.ToolName, in.UnreadTool, "(unknown tool)"), why)})
		return
	}
	stop.guardedCall = judgeCall(ask, in, dir, deps.branchIn, extra)
	if stop.verdict.Class == watchman.ClassPass {
		stop.readPlainPush()
	}
	switch {
	case stop.verdict.Class == watchman.ClassPass:
	case stop.verdict.Class == watchman.ClassOwner && slices.Contains(stop.verdict.Limits, watchman.LimitMainRef):
		stop.answerMerge()
	default:
		stop.answer()
	}
}

// answerMerge is answer within watchmanGuardMergeLimit: past it the call is
// refused for the moment, whatever step of it hangs. The process then ends with
// that step. A call refused by then gets until watchmanGuardCardLimit to write
// what goes with the refusal: an agent told that the merge waits for the owner
// must not be the only one who knows. Past that limit there may be no card,
// and a line on stderr says so. It is for every call that main_ref stops, as
// only the steps tell a merge from a push.
func (s guardStop) answerMerge() {
	type end struct{ panicked any }
	ended := make(chan end, 1)
	go func() {
		defer func() { ended <- end{recover()} }()
		s.answer()
	}()
	endsBy := func(limit time.Duration) bool {
		over := time.NewTimer(limit - time.Since(s.run.start))
		defer over.Stop()
		select {
		case e := <-ended:
			if e.panicked != nil {
				panic(e.panicked) // the run's own recover refuses the call
			}
			return true
		case <-over.C:
			return false
		}
	}
	if endsBy(watchmanGuardMergeLimit) {
		return
	}
	if s.run.isDenied() {
		if endsBy(watchmanGuardCardLimit) {
			return
		}
		s.run.warn("the work on the owner's card for this merge did not end in time; there may be no card") // before denyOver, which ends the warnings
	}
	s.run.denyOver(guardCannotCheck)
}

// lateToTake refuses a call that has no time left to take a pass: taken after
// the refusal it would be spent for nothing. Only a merge's run has an end.
func (s guardStop) lateToTake() bool {
	if s.verdict.Class != watchman.ClassOwner || !slices.Contains(s.verdict.Limits, watchman.LimitMainRef) || s.run.left() > watchmanGuardTakeTime {
		return false
	}
	s.run.deny(guardCannotCheck)
	return true
}

// endDialog ends the terminal dialog (#3700) of a call the guard denied: the
// call never runs, so no result of it comes, and the state hook of the same
// call may already have opened one. Without the database the turn's end does.
func (s guardStop) endDialog() {
	if !s.run.isDenied() || s.read.err != nil || !s.in.OpensTerminalDialog() {
		return
	}
	if err := s.read.store.EndTerminalDialog(terminalDialogOf(s.session, s.read.session.WorkbenchID, s.in, s.deps.now())); err != nil {
		s.run.warn("the denied call's dialog was not closed: %v", err)
	}
}

// ask is a call of in as the guard reads it, with the session's places but not
// what the call does yet (describeCall); dir is where it starts.
func (r watchmanGuardRead) ask(in hookEvent) (ask watchman.PermissionAsk, dir string) {
	ask.Lenient = true
	ask.UID, ask.TempDir = watchman.UserPlaces()
	if r.err != nil {
		return ask, in.Cwd
	}
	ask.WorkbenchFolder = r.session.WorkbenchFolder
	ask.Worktrees = append([]string{r.session.Folder}, r.worktrees...)
	return ask, cmp.Or(in.Cwd, r.session.Folder)
}

// describeCall fills in what the call does and returns the command of a Bash
// one.
func describeCall(ask *watchman.PermissionAsk, in hookEvent, dir string, branchIn func(dir string) string) string {
	ask.Tool, ask.Summary = in.ToolName, watchmanGuardSummary(in)
	ask.FlatTool = in.FlatTool
	ask.Input = in.WholeInput() // the owner is shown all of it
	command, isCommand := bashCommand(in.ToolName, in.ToolInput)
	if isCommand { // without the description, which nothing runs
		ask.Summary = command
	}
	if filepath.IsAbs(in.Cwd) {
		ask.Cwd = filepath.Clean(in.Cwd)
	}
	if ask.Tool == "Bash" { // only shell commands read the branch
		ask.Branch = &watchman.BranchInfo{Current: branchIn(dir)}
	}
	return command
}

// guardedCall is a call as the guard judged it.
type guardedCall struct {
	ask     watchman.PermissionAsk
	command string // a Bash call's command; "" for anything else
	verdict watchman.Verdict
	refused []string // the files that verdict's limit stops, of a call that names several
}

// guardClasses are the classes a call can get, the strictest last: no pass, the
// owner's either, lets a rewrite run (WATCHMAN-01).
var guardClasses = []watchman.Class{watchman.ClassPass, watchman.ClassReview, watchman.ClassOwner, watchman.ClassRewrite}

// runsUnread reports a command that runs a program whose files the harness
// module cannot read out of it. Without such programs nothing is read.
func runsUnread(in hookEvent) bool {
	if len(in.UnreadRuns) == 0 {
		return false
	}
	command, ok := bashCommand(in.ToolName, in.ToolInput)
	return ok && watchman.RunsProgram(command, in.UnreadRuns)
}

// judgeCall describes and judges the call in of an armed session. A call that
// changes several files is judged once for each of them, and the strictest
// answer is the whole call's. A command that changes them is judged as itself
// first, and each file as an Edit.
func judgeCall(ask watchman.PermissionAsk, in hookEvent, dir string, branchIn func(dir string) string, extra []db.WatchmanExtraLimit) guardedCall {
	call := guardedCall{ask: ask}
	call.command = describeCall(&call.ask, in, dir, branchIn) // the owner is shown the whole call
	if len(in.Files) == 0 {
		call.verdict = watchmanGuardDecision(in, true, call.ask, extra)
		return call
	}
	fileCall, isCommand := call, in.ToolName == "Bash"
	var worst guardedCall
	if isCommand {
		call.verdict = watchmanGuardDecision(in, true, call.ask, extra)
		worst = call
		fileCall.ask.Tool, fileCall.ask.Branch, fileCall.command = "Edit", nil, ""
	}
	verdicts := make([]watchman.Verdict, len(in.Files))
	for i, file := range in.Files {
		c := fileCall
		c.ask.Summary, c.ask.Deletes = file.Path, file.Delete
		c.verdict = watchmanGuardDecision(in, true, c.ask, extra)
		verdicts[i] = c.verdict
		if i == 0 && !isCommand || slices.Index(guardClasses, c.verdict.Class) > slices.Index(guardClasses, worst.verdict.Class) {
			worst = c
		}
	}
	if worst.ask.Tool == "Bash" {
		return worst // the command's own answer, which the owner sees whole
	}
	for i, v := range verdicts {
		if v.Class != watchman.ClassPass && (v.Limit == worst.verdict.Limit || slices.Contains(v.Limits, worst.verdict.Limit)) {
			worst.refused = append(worst.refused, in.Files[i].Path)
		}
	}
	return worst
}

// stillWatchmans reports whether the call in of session rowID is Watchman's to
// judge now, as the guard hook reads it; merge: whether it is a merge that
// the merge rule leaves to him.
func stillWatchmans(store watchmanGuardStore, rowID int64, in hookEvent, merge bool) (bool, error) {
	read := readGuardStore(store, rowID)
	if err := errors.Join(read.err, read.extraErr); err != nil || !read.armed {
		return false, err
	}
	ask, dir := read.ask(in)
	v := judgeCall(ask, in, dir, defaultWatchmanGuardDeps().branchIn, read.extra).verdict
	if !merge {
		return v.Class == watchman.ClassReview, nil
	}
	if !onlyMainRef(v) {
		return false, nil
	}
	return read.watchmanMerges()
}

// watchmanMerges reports whether the merge rule over the session leaves a merge
// into the default branch to Watchman: the project's auto_merge is all and no
// goal over the session narrows it, that of a session it is covered through
// included. What cannot be read does not.
func (r watchmanGuardRead) watchmanMerges() (bool, error) {
	rule, err := r.store.WatchmanMergeRuleFor(context.Background(), r.session.WorkbenchID, r.session.SessionID, r.session.TargetID)
	return err == nil && rule.Mode == "all", err
}

// readPlainPush makes a passing call the owner's when its push sends a tag by a
// bare name or deletes a branch or a tag, which only git can tell. When git
// cannot say in time the call goes on: the pre-push hook refuses such a push
// and names the form to run.
func (s *guardStop) readPlainPush() {
	if s.read.err != nil || !strings.Contains(s.command, "push") {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), watchmanGuardRefsWait)
	defer cancel()
	push, err := s.deps.plainPush(ctx, s.dir, s.ask)
	if err != nil || push == nil {
		return
	}
	if limit := watchmanact.OwnersPushLimit(push); limit != "" {
		s.verdict, s.plain = watchman.OwnersCall(s.ask, limit), push
	}
}

// branchIn is the branch checked out in dir, read within its budget.
func (d watchmanGuardDeps) branchIn(dir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), watchmanGuardGitWait)
	defer cancel()
	return d.branch(ctx, dir)
}

// guardStop is a stopped call and what the run knows about it.
type guardStop struct {
	run     *watchmanGuardRun
	deps    watchmanGuardDeps
	read    watchmanGuardRead
	in      hookEvent
	session int64
	dir     string // where the call starts
	guardedCall
	plain *db.GuardPush // set by readPlainPush
}

// answer denies the call by its class, unless a pass of that class lets it
// run. The class came first: Watchman's pass is looked up only for a call
// that is review now, the owner's for one that is his or is review, and a
// rewrite never has one. The one exception is a merge the merge rule leaves to Watchman
// (mergeByWatchman). The owner's stop and a rewrite are denied before their item
// is written, so a slow or failed write changes nothing for the agent; a
// check is queued first, its number is in the text.
func (s guardStop) answer() {
	switch s.verdict.Class {
	case watchman.ClassOwner:
		if s.read.err != nil {
			s.run.deny(watchmanGuardReason(s.verdict.Limit))
			return
		}
		// He may have said yes: a pass nobody can read is no new question.
		unread := func(err error) {
			s.run.warn("the owner's pass was not read: %v", err)
			s.run.deny(guardPassUnread)
		}
		keys := s.ownersKeys()
		if s.lateToTake() {
			return
		}
		state, err := s.read.store.TakeGuardPass(s.session, keys, db.GuardByOwner, s.deps.now())
		if err != nil {
			unread(err)
			return
		} else if state.Passed {
			return
		}
		push, merge, why, slow := s.ownerDetails()
		if slow {
			s.run.deny(guardCannotCheck)
			return
		}
		if why != "" { // the owner cannot be asked about what is not known
			s.verdict = watchman.Verdict{Class: watchman.ClassRewrite, Limit: s.verdict.Limit, Why: why}
			s.sendBack()
			return
		}
		if push != "" && watchmanact.PushStandsAlone(s.ask, s.read.extra) {
			if s.lateToTake() {
				return
			}
			if again, err := s.read.store.RetakePushPass(s.session, keys, push, s.deps.now()); err != nil {
				unread(err)
				return
			} else if again {
				return
			}
		}
		if merge != nil && push == "" && s.watchmansMerge() && s.mergeByWatchman(merge) {
			return
		}
		s.run.deny(watchmanGuardReason(s.verdict.Limit))
		c := s.item()
		text, err := s.stopText()
		if err != nil {
			s.run.warn("the call is not in the journal: %v", err)
		}
		s.park(db.WatchmanItem{Question: c.Question, ParkReason: c.Limit, GuardKey: c.Key, GuardBranch: c.Branch, GuardText: text,
			PushRefs: push, MergePR: merge})
		if merge != nil {
			s.deps.wakeMerge()
		}
	case watchman.ClassRewrite:
		if len(s.command) > watchmanGuardCheckBytes { // sent back unread, as a check of that size is
			s.run.deny(guardTooLarge)
			return
		}
		s.sendBack()
	default:
		reason, queued := s.review()
		if reason == "" {
			return
		}
		s.run.deny(reason)
		if queued {
			s.deps.wake()
		}
	}
}

// stopText is the text an owner's stop keeps of its call.
func (s guardStop) stopText() (string, error) {
	if s.command == "" {
		return s.checked().StoredText()
	}
	return watchman.Redact(s.command), nil
}

// watchmansMerge reports whether the merge rule leaves the stopped merge to
// Watchman, and the call hits no limit but main_ref.
func (s guardStop) watchmansMerge() bool {
	if !onlyMainRef(s.verdict) {
		return false
	}
	his, err := s.read.watchmanMerges()
	if err != nil {
		s.run.warn("%v", err)
	}
	return his
}

func onlyMainRef(v watchman.Verdict) bool {
	return v.Class == watchman.ClassOwner && len(v.Limits) == 1 && v.Limits[0] == watchman.LimitMainRef
}

// mergeByWatchman lets a merge run on Watchman's pass for this very command,
// which only his check of the pull request gives (watchmanact, no model), else
// queues that check. An earlier refusal does not stand: the pull request may
// have been fixed since. False: the merge rule was narrowed after
// watchmansMerge read it, the pass is left unused and the call is the owner's.
func (s guardStop) mergeByWatchman(pr *db.GuardPR) bool {
	pass, his, err := s.watchmansPass()
	if err != nil {
		s.run.warn("Watchman's pass was not read: %v", err)
		s.run.deny(guardCannotCheck)
		return true
	}
	if pass != 0 {
		var denied bool
		if pass, denied = s.withdrawForOwnersLine(pass, his); denied {
			return true
		}
	}
	if pass != 0 {
		if s.lateToTake() {
			return true
		}
		state, err := s.read.store.TakeMergeGuardPass(context.Background(), s.read.session.WorkbenchID, s.session, s.read.session.TargetID,
			mergeGuardKey(s.command), s.deps.now())
		switch {
		case err != nil:
			s.run.warn("Watchman's pass was not read: %v", err)
			s.run.deny(guardCannotCheck)
			return true
		case state.Passed:
			return true
		case state.OwnerMerges:
			return false
		}
	}
	c := s.item()
	c.Key, c.PassKeys, c.MergePR = mergeCheckKey(pr), s.ownersKeys(), pr
	if c.Text, err = s.stopText(); err != nil {
		s.run.warn("the check was not queued: %v", err)
		s.run.deny(guardCannotCheck)
		return true
	}
	id, inserted, err := s.read.store.QueueGuardCheck(c, s.deps.now())
	switch {
	case errors.Is(err, db.ErrOwnersPassWaits): // he allowed the merge meanwhile
		if s.lateToTake() {
			return true
		}
		if state, err := s.read.store.TakeGuardPass(s.session, c.PassKeys, db.GuardByOwner, s.deps.now()); err != nil || !state.Passed {
			s.run.deny(guardPassUnread)
		}
	case errors.Is(err, db.ErrTooManyChecks):
		s.run.deny(guardTooManyChecks)
	case err != nil:
		s.run.warn("the check was not queued: %v", err)
		s.run.deny(guardCannotCheck)
	default:
		s.run.deny(fmt.Sprintf(guardMergeChecking, pr.Number, id))
	}
	if inserted {
		s.deps.wake()
	}
	return true
}

// watchmansPass is Watchman's pass for this very merge, and its pull request as
// he read it; 0 = none.
func (s guardStop) watchmansPass() (int64, db.GuardPR, error) {
	if s.command == "" {
		return 0, db.GuardPR{}, nil
	}
	return s.read.store.MergeGuardPass(context.Background(), s.session, mergeGuardKey(s.command), s.deps.now())
}

// withdrawForOwnersLine denies the merge of pr, which has the pass, when the
// owner wrote after the review: the pass becomes his stop. Lines that cannot be
// read leave the pass as it is, for the same command in a minute. left is the
// pass when he wrote nothing; 0 when he did and another call took or ended it
// meanwhile, so nothing but a new check can let this one run.
func (s guardStop) withdrawForOwnersLine(pass int64, pr db.GuardPR) (left int64, denied bool) {
	why, err := watchmanact.MergeLeftToOwner(s.ownerWrote(pr))
	if err != nil {
		s.run.warn("the owner's lines were not read: %s", logredact.Full(err))
		s.run.deny(watchmanact.MergeUnreadLine)
		return pass, true
	}
	if why == "" {
		return pass, false
	}
	withdrawn, err := s.read.store.WithdrawMergePass(pass, why, s.deps.now())
	if err != nil {
		s.run.warn("the pass was not withdrawn: %v", err)
		s.run.deny(watchmanact.MergeUnreadLine)
		return pass, true
	}
	if withdrawn {
		s.run.deny(watchmanact.MergeWaitsLine(pr, why))
		s.deps.wakeMerge()
	}
	return 0, withdrawn
}

// ownerWrote is deps.ownerWrote, given up on after watchmanGuardLinesWait: a
// disk or a lock that hangs does not see the context.
func (s guardStop) ownerWrote(pr db.GuardPR) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), watchmanGuardLinesWait)
	defer cancel()
	type answer struct {
		wrote bool
		err   error
	}
	answers := make(chan answer, 1)
	go func() {
		var a answer
		defer func() {
			if p := recover(); p != nil {
				a = answer{err: fmt.Errorf("panic: %v", p)}
			}
			answers <- a
		}()
		a.wrote, a.err = s.deps.ownerWrote(ctx, s.session, pr)
	}()
	select {
	case a := <-answers:
		return a.wrote, a.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// sendBack denies a call of class rewrite.
func (s guardStop) sendBack() {
	s.run.deny(watchman.RewriteText(s.verdict))
	if s.read.err != nil {
		return
	}
	if err := s.read.store.RecordGuardRewrite(s.item(), s.deps.now()); err != nil {
		s.run.warn("the denial was not journalled: %v", err)
	}
}

// ownerDetails is what the item of an owner's stop says about its push (as
// push_refs) or its merge, read from the call and the local repository only:
// the daemon asks GitHub about the pull request. why is set for a push whose
// refs or commits cannot be told, slow when git did not answer in time.
func (s guardStop) ownerDetails() (push string, merge *db.GuardPR, why watchman.RewriteWhy, slow bool) {
	ctx, cancel := context.WithTimeout(context.Background(), watchmanGuardRefsWait)
	defer cancel()
	refs, err := s.plain, error(nil)
	if refs == nil {
		refs, err = s.deps.push(ctx, s.dir, s.ask)
	}
	if err == nil && refs != nil {
		push, err = refs.Encode()
	}
	switch {
	case errors.Is(err, watchmanact.ErrPushNotAlone):
		return "", nil, watchman.WhyHidden, false
	case errors.Is(err, watchmanact.ErrPushUnnamed):
		return "", nil, watchman.WhyPushRefs, false
	case err != nil:
		s.run.warn("the push was not read: %s", logredact.Full(err))
		return "", nil, watchman.WhyPushForm, errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil
	}
	if merge, err = s.deps.merge(ctx, s.dir, s.ask); err != nil {
		s.run.warn("the pull request was not looked up: %s", logredact.Full(err))
		return "", nil, "", true
	}
	return push, merge, "", false
}

// review is the answer to a call Watchman checks: "" when its pass was taken,
// else the text of the denial. queued is a new check the daemon should hear
// about.
func (s guardStop) review() (reason string, queued bool) {
	checked := s.checked()
	if len(checked.Call)+len(checked.Description) > watchmanGuardCheckBytes {
		return guardTooLarge, false
	}
	if s.read.err != nil {
		return guardCannotCheck, false
	}
	state, err := s.read.store.TakeGuardPass(s.session, []string{s.key()}, db.GuardByWatchman, s.deps.now())
	switch {
	case err != nil:
		s.run.warn("the check was not read: %v", err)
		return guardCannotCheck, false
	case state.Passed:
		return "", false
	}
	// A check that was left to him may have his yes. It lets this call run only
	// as the one he saw: a rewrite or an owner's action does not get here.
	passed, err := s.takeOwnersPass()
	switch {
	case err != nil:
		return guardPassUnread, false
	case passed:
		return "", false
	case state.Open != 0:
		return fmt.Sprintf(guardChecking, state.Open), false
	case state.Refused != "":
		return fmt.Sprintf(guardRefused, state.Refused), false
	}
	item := s.item()
	if item.Text, err = checked.StoredText(); err != nil {
		s.run.warn("the check was not queued: %v", err)
		return guardCannotCheck, false
	}
	id, inserted, err := s.read.store.QueueGuardCheck(item, s.deps.now())
	switch {
	case errors.Is(err, db.ErrOwnersPassWaits): // he allowed the call meanwhile
		if passed, err := s.takeOwnersPass(); err != nil || !passed {
			return guardPassUnread, false
		}
		return "", false
	case errors.Is(err, db.ErrTooManyChecks):
		return guardTooManyChecks, false
	case err != nil:
		s.run.warn("the check was not queued: %v", err)
		return guardCannotCheck, false
	}
	return fmt.Sprintf(guardChecking, id), inserted
}

// takeOwnersPass takes the owner's pass for this very call.
func (s guardStop) takeOwnersPass() (bool, error) {
	state, err := s.read.store.TakeGuardPass(s.session, []string{s.key()}, db.GuardByOwner, s.deps.now())
	if err != nil {
		s.run.warn("the owner's pass was not read: %v", err)
	}
	return state.Passed, err
}

// checked is the whole call, not redacted yet.
func (s guardStop) checked() watchmanact.GuardCheckedCall {
	c := watchmanact.GuardCheckedCall{Tool: s.ask.Tool, Cwd: s.in.Cwd, Word: s.verdict.Word, Call: string(s.in.WholeInput())}
	if s.command != "" {
		c.Call, c.Description = s.command, toolDescription(s.in.ToolInput)
	}
	return c
}

// ownersKeys are ownersPassKeys of the call.
func (s guardStop) ownersKeys() []string {
	return ownersPassKeys(s.in.ToolName, s.in.Cwd, s.in.WholeInput())
}

func (s guardStop) key() string { return guardKey(s.in.ToolName, s.in.Cwd, s.in.WholeInput()) }

// item is the stopped call for the journal, without its text.
func (s guardStop) item() db.GuardCall {
	folder := guardCallFolder(s.dir, s.command)
	branch := ""
	switch {
	case s.ask.Branch != nil && folder == s.dir:
		branch = s.ask.Branch.Current
	case folder != "":
		branch = s.deps.branchIn(folder)
	}
	call := watchmanGuardSummary(s.in)
	if len(s.refused) > 0 {
		call = strings.Join(s.refused, ", ")
	}
	return db.GuardCall{WorkbenchID: s.read.session.WorkbenchID, SessionID: s.session, TargetID: s.read.session.TargetID,
		Key: s.key(), Branch: branch, Limit: string(s.verdict.Limit),
		Question: watchmanGuardLine(s.verdict.Limit, s.ask.Tool, call)}
}

// park journals an owner's stop; without the database there is no journal.
func (s guardStop) park(it db.WatchmanItem) {
	if s.read.err != nil {
		return
	}
	it.WorkbenchID, it.SessionID, it.TargetID = s.read.session.WorkbenchID, s.session, s.read.session.TargetID
	if err := s.read.store.ParkWatchmanGuard(it, s.deps.now()); err != nil {
		s.run.warn("the denial was not journalled: %v", err)
	}
}

// watchmanGuardLine is an item's question, "<limit> — <tool>: <call>" on one
// line, the call redacted before it is cut.
func watchmanGuardLine(limit watchman.HardLimit, tool, call string) string {
	redacted, _ := watchman.RedactInput(json.RawMessage(call))
	return watchman.Clip(fmt.Sprintf("%s — %s: %s", limit, tool, strings.Join(strings.Fields(string(redacted)), " ")), watchmanGuardLineRunes)
}

// toolDescription is a Bash call's description, "" when it has none.
func toolDescription(input json.RawMessage) string {
	var in struct {
		Description string `json:"description"`
	}
	_ = json.Unmarshal(input, &in) // the description is only shown
	return in.Description
}

// watchmanGuardSummary is the tool call as its item shows it, and, but for a
// shell command, as the hard-limit table reads it: a file tool's relative
// path is made absolute against the call's working directory cwd. A shell
// command keeps its text, its description behind it as a comment; its start
// directory goes to the table as PermissionAsk.Cwd.
func watchmanGuardSummary(in hookEvent) string {
	if in.ToolName == "Bash" || in.Cwd == "" || !filepath.IsAbs(in.Cwd) {
		return permissionSummaryText(in.ToolName, in.ToolInput)
	}
	return permissionSummaryText(in.ToolName, absToolPaths(in.ToolInput, in.Cwd))
}

// absToolPaths rewrites a tool input's relative file_path, notebook_path
// and path against cwd; anything else is kept as it was.
func absToolPaths(input json.RawMessage, cwd string) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) != nil {
		return input
	}
	changed := false
	for _, key := range []string{"file_path", "notebook_path", "path"} {
		var p string
		if json.Unmarshal(fields[key], &p) != nil || p == "" || filepath.IsAbs(p) || strings.HasPrefix(p, "~") {
			continue
		}
		raw, err := json.Marshal(filepath.Join(cwd, p))
		if err != nil {
			continue
		}
		fields[key], changed = raw, true
	}
	if !changed {
		return input
	}
	out, err := json.Marshal(fields)
	if err != nil {
		return input
	}
	return out
}

// pathWithin reports whether p is root or lies under it.
func pathWithin(p, root string) bool {
	p, root = filepath.Clean(p), filepath.Clean(root)
	return p == root || strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/")
}

// watchmanGuardDecision is the guard's verdict on one tool call: the class
// the hard-limit table and the owner's limits give it, a pass while the
// session is not armed.
func watchmanGuardDecision(in hookEvent, armed bool, r watchman.PermissionAsk, extra []db.WatchmanExtraLimit) watchman.Verdict {
	if !armed || in.ToolName == "" {
		return watchman.Verdict{}
	}
	return watchman.Classify(r, extra)
}

// watchmanGuardReason is what the agent is told instead of an owner's action.
func watchmanGuardReason(limit watchman.HardLimit) string {
	return "Parked for the owner: " + string(limit) + " — continue with other work"
}

// sidecarWorktreesOf is the armed worktree the hook runs in, by its working
// directory, for the hard-limit table's placement; none (every
// path-dependent row parks) when cwd lies in no listed worktree.
func sidecarWorktreesOf(sc watchmanact.Sidecar, cwd string) []string {
	if cwd == "" {
		return nil
	}
	for _, w := range sc.Worktrees {
		if pathWithin(cwd, w) {
			return []string{w}
		}
	}
	return nil
}
