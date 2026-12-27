package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/agentfiles"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
	"watchtower/internal/workbenchcheck"
)

const (
	// stopHookBudget bounds the Stop hook's git work, well under the hook's
	// own timeout (devpack's stopSpec), so a slow repository never holds a
	// turn's end for long. stopHookStdinWait bounds reading the hook input
	// (a run from a terminal has none).
	stopHookBudget    = 8 * time.Second
	stopHookStdinWait = 2 * time.Second
	// hookStdinLimit caps what a hook reads of Claude Code's input.
	hookStdinLimit = 1 << 20
	// stopHookMaxFindings caps the list handed back to the agent.
	stopHookMaxFindings = 20
)

var workbenchCheckCmd = &cobra.Command{
	Use:   "check",
	Short: "Find board drift: targets whose status disagrees with their git branch or pull request",
	Long: "Mechanical, no AI, reads only: compares each target's branch (and, with gh and\n" +
		"network allowed, its pull request) with the folder's default branch —\n" +
		"  merged_but_open    the branch/PR is merged, the target is still open\n" +
		"  done_but_unmerged  done in the last 14 days, branch not merged / PR open, no open target on it\n" +
		"  branch_missing     an in-progress/in-review target's branch exists nowhere\n" +
		"  pr_closed_unmerged the PR was closed without a merge, the target is still open\n" +
		"  stale              an in-progress target with no movement for --stale-days\n" +
		"--stop-hook is the Claude Code Stop hook installed by `integrate claude-code --workbench N`:\n" +
		"it reads the hook input on stdin, runs offline, and asks the agent to fix the board\n" +
		"(once per stop) when git certainly disagrees with it — never for stale or\n" +
		"done_but_unmerged. In a Desktop terminal it also records that the session waits for\n" +
		"you when it lets the turn end. It always exits 0. The check never runs git fetch.",
	// No root schema/config pre-run: in --stop-hook mode a broken config must
	// not fail the hook (the workbench brief precedent); the DB is opened by
	// the command itself.
	PersistentPreRunE:  func(*cobra.Command, []string) error { return nil },
	Args:               cobra.ArbitraryArgs,
	FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlags: true},
	RunE:               runWorkbenchCheck,
}

var (
	workbenchCheckFlagWorkbench string
	workbenchCheckFlagJSON      bool
	workbenchCheckFlagStaleDays int
	workbenchCheckFlagNoNetwork bool
	workbenchCheckFlagStopHook  bool
	workbenchCheckFlagAgent     string
)

func init() {
	workbenchCheckCmd.Flags().StringVar(&workbenchCheckFlagWorkbench, workbenchFlag, "", "workbench id")
	workbenchCheckCmd.Flags().BoolVar(&workbenchCheckFlagJSON, "json", false, "output JSON")
	workbenchCheckCmd.Flags().IntVar(&workbenchCheckFlagStaleDays, "stale-days", int(workbenchcheck.DefaultStaleAfter/(24*time.Hour)),
		"days without movement before an in-progress target counts as stale")
	workbenchCheckCmd.Flags().BoolVar(&workbenchCheckFlagNoNetwork, "no-network", false, "skip pull request states (no gh call)")
	workbenchCheckCmd.Flags().BoolVar(&workbenchCheckFlagStopHook, "stop-hook", false, "run as the Claude Code Stop hook (stdin input, always exit 0)")
	addHookAgentFlag(workbenchCheckCmd, &workbenchCheckFlagAgent)
	workbenchCmd.AddCommand(workbenchCheckCmd)
}

// userHooksAgent is the display name of agent id when its hooks are a
// user-level file (harness.UserHooks), else "".
func userHooksAgent(id string) string {
	h, err := harness.Lookup(harness.ID(id))
	if err != nil {
		return ""
	}
	if _, ok := harness.As[harness.UserHooks](h); !ok {
		return ""
	}
	return h.Info().DisplayName
}

func runWorkbenchCheck(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	if workbenchCheckFlagStopHook {
		// The hook exits 0 whatever its flags; a refused one goes to its log only.
		runLegacyHook(cmd, "check", workbenchCheckFlagAgent, workbenchCheckFlagWorkbench,
			harness.HookCheck, "board drift check skipped")
		return nil
	}
	h, flagErr := legacyHookModule(cmd, "check", workbenchCheckFlagAgent)
	if flagErr != nil {
		if name := userHooksAgent(workbenchCheckFlagAgent); name != "" {
			return fmt.Errorf("--agent %[1]s: %[2]s's hooks are its user-level file (integrate user-setup --agent %[1]s) "+
				"and run `workbench hook --agent %[1]s`, never this command; for the drift report run `workbench check --%[3]s N` without --agent",
				workbenchCheckFlagAgent, name, workbenchFlag)
		}
		return flagErr
	}
	if h.Caps().Session.LaunchHooks {
		return fmt.Errorf("--agent %s runs only with --stop-hook", h.ID())
	}
	id, err := parseWorkbenchID(strings.TrimSpace(workbenchCheckFlagWorkbench))
	if err != nil {
		return fmt.Errorf("--%s: %w", workbenchFlag, err)
	}
	if workbenchCheckFlagStaleDays <= 0 {
		return errors.New("--stale-days must be positive")
	}
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	rep, err := checkWorkbench(ctx, database, id, workbenchcheck.Options{
		StaleAfter: time.Duration(workbenchCheckFlagStaleDays) * 24 * time.Hour,
		Network:    !workbenchCheckFlagNoNetwork,
		CacheDir:   driftCacheDir(cfg),
	})
	if err != nil {
		return err
	}
	if workbenchCheckFlagJSON {
		return writeJSON(cmd.OutOrStdout(), rep)
	}
	printCheckReport(cmd.OutOrStdout(), rep)
	return nil
}

// driftCacheDir is where the drift check keeps its verdict cache: inside the
// workspace, never inside a repository (PROJ-07).
func driftCacheDir(cfg *config.Config) string {
	return filepath.Join(cfg.WorkspaceDir(), "cache", "drift")
}

// checkWorkbench loads workbench id's board and checks each target in its
// folder; o.Folder (the home folder) and o.FolderOf are filled in here. A
// home folder gone from disk is no failure: the check skips it (Report.Skipped)
// and still checks the targets of the bench's other folders.
func checkWorkbench(ctx context.Context, database *db.DB, id int64, o workbenchcheck.Options) (workbenchcheck.Report, error) {
	p, err := database.GetWorkbench(id)
	if err != nil {
		return workbenchcheck.Report{}, fmt.Errorf("workbench %d: %w", id, err)
	}
	board, err := database.GetWorkbenchBoard(p.ID)
	if err != nil {
		return workbenchcheck.Report{}, fmt.Errorf("loading board: %w", err)
	}
	o.Folder = p.FolderPath
	if o.FolderOf, err = targetFolders(ctx, database, p.ID, board); err != nil {
		return workbenchcheck.Report{}, err
	}
	return workbenchcheck.Check(ctx, p.ID, board, o), nil
}

// targetFolders is the drift check's FolderOf for workbench workbenchID's
// board (PROJ-07, spec 2026-11-18 §6.10): a target's own folder row, live
// or removed; a target with no folder (or one whose row is gone) is the
// home folder, which Check reads as Options.Folder.
func targetFolders(ctx context.Context, database *db.DB, workbenchID int64, board []db.BoardNode) (func(int64) (string, bool), error) {
	folders, err := database.WorkbenchFolders(ctx, workbenchID, true)
	if err != nil {
		return nil, fmt.Errorf("loading the folders of workbench %d: %w", workbenchID, err)
	}
	byID := make(map[int64]db.WorkbenchFolder, len(folders))
	for _, f := range folders {
		byID[f.ID] = f
	}
	type place struct {
		path    string
		removed bool
	}
	of := map[int64]place{}
	var walk func([]db.BoardNode)
	walk = func(level []db.BoardNode) {
		for _, n := range level {
			if id := n.Target.WorkbenchFolderID; id.Valid {
				if f, ok := byID[id.Int64]; ok {
					of[int64(n.Target.ID)] = place{path: f.FolderPath, removed: f.RemovedAt.Valid}
				}
			}
			walk(n.Children)
		}
	}
	walk(board)
	return func(targetID int64) (string, bool) {
		p := of[targetID]
		return p.path, p.removed
	}, nil
}

// workbenchWithFolder loads workbench id and checks that its folder still
// exists.
func workbenchWithFolder(database *db.DB, id int64) (*db.Workbench, error) {
	p, err := database.GetWorkbench(id)
	if err != nil {
		return nil, fmt.Errorf("workbench %d: %w", id, err)
	}
	if _, err := os.Stat(p.FolderPath); err != nil {
		return nil, fmt.Errorf("workbench %d: folder %s is missing (moved or deleted?)", id, p.FolderPath)
	}
	return p, nil
}

func printCheckReport(w io.Writer, rep workbenchcheck.Report) {
	head := fmt.Sprintf("Workbench %d board drift", rep.WorkbenchID)
	if rep.Base != "" {
		head += " (against " + rep.Base + ")"
	}
	fmt.Fprintln(w, head+":")
	switch {
	case len(rep.Findings) > 0:
	case rep.Incomplete:
		fmt.Fprintln(w, "  No drift found in the part checked before time ran out.")
	case rep.Base == "":
		fmt.Fprintln(w, "  Branch checks did not run (see the notes); no other drift.")
	default:
		fmt.Fprintln(w, "  No drift.")
	}
	for _, f := range rep.Findings {
		fmt.Fprintf(w, "  - [%s] %s\n", f.Kind, f.Line())
	}
	for _, n := range rep.Notes {
		fmt.Fprintf(w, "  note: %s\n", n)
	}
}

// backgroundTasks is a hook input's background_tasks (sessionagent).
type backgroundTasks = sessionagent.BackgroundTasks

// backgroundAgents counts the background agents tasks reports as working
// (spec 2026-10-10-session-background-agents-design §11.3): every subagent
// and workflow entry but a subagent whose turn turns says ended (the list
// keeps a finished subagent until the main agent takes its result, board
// #543), plus the open turns no entry lists — teammates in their turn, whose
// entry carries another id — at most one per teammate entry, so a turn whose
// SubagentStop never came stops counting once its teammate is gone. Shells,
// monitors, idle teammates and every other type never count. No status
// filter: Claude Code drops a finished task from the list rather than
// changing its status (only "running" was observed, spec A.7). The agent
// except (a stopping SubagentStop's own, "" for none) never counts, whatever
// the stamps of its async hooks say. ok is false
// when the field was absent, null or not an array.
//
// Board #1710 (ask #1195): with parents (the subagents' meta files, nil when
// unknown) the count also follows the agent tree. An open turn no entry
// lists whose ancestor is a listed subagent counts as that subagent's work,
// not as a teammate; and every ancestor of a counted agent counts too — a
// subagent that ended its turn to wait for its own background agents (its
// turn closed, maybe no longer listed) is alive until they report, and
// Claude Code resumes it then. except never counts through its own turn but
// does as such an ancestor. Without parents the count is the rule above.
func backgroundAgents(tasks backgroundTasks, turns db.AgentTurns, except string, parents agentParents) (n int64, ok bool) {
	if !tasks.Present {
		return 0, false
	}
	listed := make(map[string]bool, len(tasks.List))
	listedSubagents := make(map[string]bool, len(tasks.List))
	var teammates int64
	var working []string
	for _, task := range tasks.List {
		listed[task.ID] = true
		switch task.Type {
		case "subagent", "workflow":
			if task.Type == "subagent" {
				listedSubagents[task.ID] = true
			}
			if (except == "" || task.ID != except) && !turns.Closed(task.ID) {
				n++
				working = append(working, task.ID)
			}
		case "teammate":
			teammates++
		}
	}
	var loose []string
	for id := range turns {
		if (except == "" || id != except) && !listed[id] && turns.Open(id) {
			if launchedUnder(id, listedSubagents, parents) {
				n++
				working = append(working, id)
				continue
			}
			loose = append(loose, id)
		}
	}
	waiting := waitingAncestors(working, parents)
	var open int64
	for _, id := range loose {
		if !waiting[id] { // an open turn waiting on a counted agent counts once, as such
			open++
		}
	}
	return n + int64(len(waiting)) + min(open, teammates), true
}

// agentParents resolves an agent id to the agent that launched it: "" for
// one the main agent launched, a teammate, or when it is not known.
type agentParents func(agentID string) string

// maxSpawnDepth bounds an ancestor walk (Claude Code nests two deep today).
const maxSpawnDepth = 8

// subagentParents reads the parents from the meta files of the session whose
// main transcript is transcriptPath, each at most once; nil when the path
// names no session folder (then no agent has a known parent).
func subagentParents(transcriptPath string) agentParents {
	dir := agentfiles.SubagentsDir(transcriptPath)
	if dir == "" {
		return nil
	}
	seen := map[string]string{}
	return func(id string) string {
		if p, ok := seen[id]; ok {
			return p
		}
		p := agentfiles.SubagentParent(dir, id)
		seen[id] = p
		return p
	}
}

// ancestors calls visit for each agent above id, nearest first, up to
// maxSpawnDepth and never twice (a looped chain ends the walk); a visit
// returning false ends it too.
func ancestors(id string, parents agentParents, visit func(string) bool) {
	if parents == nil {
		return
	}
	seen := map[string]bool{id: true}
	for range maxSpawnDepth {
		id = parents(id)
		if id == "" || seen[id] || !visit(id) {
			return
		}
		seen[id] = true
	}
}

// launchedUnder says one of id's ancestors is in set.
func launchedUnder(id string, set map[string]bool, parents agentParents) bool {
	found := false
	ancestors(id, parents, func(a string) bool {
		found = set[a]
		return !found
	})
	return found
}

// waitingAncestors is the set of the working agents' ancestors that are not
// working themselves: agents waiting for their own background agents.
func waitingAncestors(working []string, parents agentParents) map[string]bool {
	waiting := map[string]bool{}
	if parents == nil {
		return waiting
	}
	isWorking := make(map[string]bool, len(working))
	for _, id := range working {
		isWorking[id] = true
	}
	for _, id := range working {
		ancestors(id, parents, func(a string) bool {
			if !isWorking[a] {
				waiting[a] = true
			}
			return true
		})
	}
	return waiting
}

// agentsInTurn is a SubagentStart's count (board #1710; it has no list): the
// agents inside a turn and the agents waiting on them.
func agentsInTurn(turns db.AgentTurns, parents agentParents) int64 {
	var working []string
	for id := range turns {
		if turns.Open(id) {
			working = append(working, id)
		}
	}
	return int64(len(working) + len(waitingAncestors(working, parents)))
}

// backgroundShells counts the background shells tasks reports (board
// #1712): the `shell` entries, a `run_in_background` Bash such as a CI watch
// or a dev server. Claude Code wakes the main agent when one exits, so while
// one runs the session works in the background; a shell that never exits is
// bounded by the Desktop's shell cap (SessionBackgroundPolicy.shellCap) and
// the staleness probe. Monitors and every other type never count. 0 when the
// field was absent, null or not an array.
func backgroundShells(tasks backgroundTasks) int64 {
	var n int64
	for _, task := range tasks.List {
		if task.Type == "shell" {
			n++
		}
	}
	return n
}

// codexBackgroundCount is a Codex Stop's count of background agents: the
// subagent turns still open (spec 2026-10-12 §6.3). Codex sends no
// background_tasks; its SubagentStart and SubagentStop fire on the parent
// session with the child's agent_id (capture note, answer 1).
func codexBackgroundCount(turns db.AgentTurns) int64 {
	var n int64
	for id := range turns {
		if turns.Open(id) {
			n++
		}
	}
	return n
}

// stopHookOutput blocks the stop and hands reason back to the agent.
type stopHookOutput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

// runStopHook is the Stop hook: stdout stays empty unless the board
// contradicts git. Every failure — bad input, no config, a deleted workbench
// (a leftover hook of an old install), a missing folder, a slow repository,
// even a panic — lets the turn finish with exit 0; one line on stderr names
// a real failure (Claude Code shows it in its hook log, never to the model).
// stop_hook_active means Claude Code is already continuing because a Stop
// hook blocked this stop, so this one never blocks again: the agent gets one
// chance to fix the board, never an endless loop.
//
// In a Desktop terminal (the terminal env var set) and a folder with the
// session state hooks, the hook also records "waiting" on the session's row
// whenever it lets the turn end: Claude Code runs an event's hooks in
// parallel, so only the process that decides the block knows whether the
// turn really ended. That write comes after the
// drift output, never changes stdout, and a failure is one stderr line.
func runStopHook(ctx context.Context, h harness.Harness, stdin io.Reader, stdout, stderr io.Writer, rawID string) {
	defer func() {
		// A panic would exit 2, which for a Stop hook means "block and feed
		// stderr to the model" — the opposite of this hook's contract.
		if r := recover(); r != nil {
			fmt.Fprintf(stderr, "watchtower: board drift check failed: %v\n", r)
		}
	}()
	at := hookNow()
	inCtx, cancelIn := context.WithTimeout(ctx, stopHookStdinWait)
	// The session state's cap: Stop carries last_assistant_message, and a
	// cut-off input would lose the "waiting" write.
	in, err := readHookEvent(inCtx, stdin, sessionStateStdinLimit, h)
	cancelIn()
	if err != nil {
		if _, inTerminal := os.LookupEnv(terminalSessionEnv); inTerminal && !errors.Is(err, io.EOF) {
			fmt.Fprintf(stderr, "watchtower: session state not recorded: reading the hook input: %v\n", err)
		}
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
	if err != nil || id <= 0 {
		stopHookInvalidID(stderr, in, rawID)
		return
	}
	// database is nil until opened; the state write opens its own then.
	var database *db.DB
	var cacheDir string
	defer func() {
		if database != nil {
			database.Close()
		}
	}()
	if !in.StopHookActive {
		// Not under the hook's own budget: db.Open may be applying a migration,
		// which our deadline must never cut off part-way (Claude Code's hook
		// timeout still bounds the whole run).
		var cfg *config.Config
		if cfg, database, err = openJiraCmdDB(); err != nil {
			fmt.Fprintf(stderr, "watchtower: board drift check skipped%s: %s\n", stopStateLost(in.SessionID), hookErrorText(err))
			return
		}
		cacheDir = driftCacheDir(cfg)
		turnEndErr := markStopTurnEnd(database, id, in)
		if blocked := stopHookDrift(ctx, h, stdout, stderr, database, id, cacheDir); blocked {
			// No state write follows to record it again and report it.
			if turnEndErr != nil {
				fmt.Fprintf(stderr, "watchtower: turn end not recorded: %v\n", turnEndErr)
			}
			return
		}
	}
	recordStopAgentState(stderr, database, id, in, at)
}

// runCodexStopHook serves the current combined Stop and the drift check
// still registered on older launches. Only the combined decision owns the
// session's transition to waiting. ended says it did its part: the row's end
// was written (or held back by a newer event), or the block was printed. A
// HookPlugin agent's plugin reads it as the exit code; no other agent does.
func runCodexStopHook(ctx context.Context, h harness.Harness, stdin io.Reader, stdout, stderr io.Writer, withAskGuard bool) (ended bool) {
	defer func() {
		if r := recover(); r != nil {
			ended = false
			fmt.Fprintf(stderr, "watchtower: board drift check failed: %v\n", r)
		}
	}()
	at := hookNow()
	reported := true
	row, in, ok := readLaunchHookLook(h, stdin, stderr, "board drift check skipped", stopHookStdinWait,
		sessionStateStdinLimit, openHookDB, lookForPluginMark(h, &reported), keepHookToolChange(h, stderr, at))
	if !ok {
		return false
	}
	recordToolChange(stderr, row, in, at)
	if !reported {
		// Before the checks, which may block the stop and return. It is no part
		// of ended: the next hook of the run tries again.
		if err := recordHookPluginHeartbeat(row, in, at); err != nil {
			fmt.Fprintf(stderr, "watchtower: plugin heartbeat not recorded: %s\n", hookErrorText(err))
		}
	}
	noteForeignCodexSession(stderr, row, in.SessionID, "Stop state")
	if !h.Caps().HookPlugin && in.Event != "Stop" {
		// The agent's one Stop event can also mean a failure, or a turn that
		// goes on (Event says which): no end to check.
		if err := recordLaunchHookState(h, stderr, row, in, at); err != nil {
			reportStateHookError(stderr, err)
			return false
		}
		return true
	}
	cfg, database, err := openJiraCmdDB()
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: board drift check skipped%s: %s\n", stopStateLost(in.SessionID), hookErrorText(err))
		return false
	}
	defer database.Close()
	if !withAskGuard {
		// An older launch also runs this drift-only hook. Its independent
		// decision cannot declare the session idle.
		if !in.StopHookActive {
			stopHookDrift(ctx, h, stdout, stderr, database, row.WorkbenchID.Int64, driftCacheDir(cfg))
		}
		return true
	}
	if err := storeStopTranscript(h, database, row, in); err != nil {
		fmt.Fprintf(stderr, "watchtower: transcript path not recorded: %s\n", hookErrorText(err))
	}
	in.LastAssistantMessage = stopMessage(h, stderr, row, in)
	out := &printedWriter{w: stdout}
	if codexCombinedStopBlocked(ctx, h, out, stderr, cfg, database, row, in, at) {
		return out.printed // false: interrupted, or the block did not reach the agent
	}
	if err := recordCodexStopState(database, row, in, at); err != nil {
		fmt.Fprintf(stderr, "watchtower: session state not recorded: %s\n", hookErrorText(err))
		return false
	}
	return in.SessionID != "" && in.SessionID == row.AgentSessionID.String // another session's Stop wrote nothing
}

// stopMessage is the message the Stop ends with: the event's own, else what
// the module reads from the row's transcript (harness.StopMessageReader). The
// path is the event's, for the row's own conversation only.
func stopMessage(h harness.Harness, stderr io.Writer, row db.TerminalSession, in hookEvent) string {
	r, ok := harness.As[harness.StopMessageReader](h)
	path := absTranscriptPath(in.TranscriptPath)
	if !ok || in.LastAssistantMessage != "" || path == "" || in.SessionID != row.AgentSessionID.String {
		return in.LastAssistantMessage
	}
	text, err := r.StopMessage(path)
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: ask guard: the last message not read: %s\n", hookErrorText(err))
	}
	return text
}

// printedWriter remembers whether everything written to w got there.
type printedWriter struct {
	w       io.Writer
	printed bool
}

func (p *printedWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.printed = err == nil
	return n, err //nolint:wrapcheck // a pass-through
}

// storeStopTranscript stores the transcript path a Stop reports, for an
// agent whose SessionStart reports none (harness.StopTranscriptReporter). A
// Stop of a conversation the row no longer runs writes nothing: the writer
// checks the id again in its statement. The next Stop repeats a failed write.
// The Stop checks follow, inside the hook's 10 s: the write waits for the
// lock no longer than the hooks' other records, and the handle then gets
// its own timeout back for them.
func storeStopTranscript(h harness.Harness, database *db.DB, row db.TerminalSession, in hookEvent) error {
	path := absTranscriptPath(in.TranscriptPath)
	if _, ok := harness.As[harness.StopTranscriptReporter](h); !ok || path == row.TranscriptPath.String {
		return nil
	}
	if err := database.SetBusyTimeout(sessionRecordBusyTimeout); err != nil {
		return err
	}
	_, err := database.SetTerminalTranscriptPath(row.ID, row.WorkbenchID.Int64, in.SessionID, path)
	return errors.Join(err, database.SetBusyTimeout(db.DefaultBusyTimeout))
}

// recordCodexStopState records the Stop's "waiting" on row with the open
// subagent turns as its background count (recordAgentState keeps it: a Codex
// event has no background_tasks to count); a Stop of another session (or of
// a row with no id yet) writes nothing.
func recordCodexStopState(database *db.DB, row db.TerminalSession, in hookEvent, at time.Time) error {
	if in.SessionID == "" || in.SessionID != row.AgentSessionID.String {
		return nil
	}
	turns, err := database.TerminalAgentTurns(row.ID)
	if err != nil {
		return err
	}
	turn := hookTurn{stop: true, cwd: hookCwd("Stop", "", in.Cwd)}
	if n := codexBackgroundCount(turns); n > 0 {
		turn.background = sql.NullInt64{Int64: n, Valid: true}
	}
	state, _ := agentStateFor("Stop", "")
	return recordAgentEvent(database, row.ID, row.WorkbenchID.Int64, in, agentStateWrite{state: state, at: at, turn: turn})
}

// markStopTurnEnd records the turn end before the drift check, which can
// take seconds: a tool result of the ending turn whose async hook starts in
// the meantime then already finds its call before it (board #368). Only a
// folder with the core four session state hooks gets it (nothing else reads
// it; workbenchHasStateHooks, which does not require SubagentStop). Best
// effort: it returns the write's error, which the caller reports only when
// the check blocks the stop — otherwise the state write after the check
// records it again and reports a failure. Outside a Desktop terminal, or
// in a folder without those hooks, it does nothing.
func markStopTurnEnd(database *db.DB, workbenchID int64, in stopHookInput) error {
	rowID, ok, err := terminalSessionRowID()
	if !ok || (err == nil && in.SessionID == "") {
		return nil
	}
	if err != nil {
		return err
	}
	has, err := workbenchHasStateHooks(database, workbenchID)
	if err != nil || !has {
		return err
	}
	return recordStopTurnEnd(database, rowID, workbenchID, in)
}

// recordStopTurnEnd stores the transcript's size as the row's turn end. Read
// first, under the session record's short lock wait: the sync Stop hook
// holds the owner's turn end, and the common case (the end already stored by
// markStopTurnEnd) must not wait for the write lock. A transcript that cannot
// be read leaves the last turn end.
func recordStopTurnEnd(database *db.DB, rowID, workbenchID int64, in stopHookInput) error {
	end, ok := transcriptSize(in.TranscriptPath)
	if !ok {
		return nil
	}
	row, err := database.GetTerminalSession(rowID)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if row.TurnEnd.Valid && row.TurnEnd.Int64 == end {
		return nil
	}
	if err := database.SetBusyTimeout(sessionRecordBusyTimeout); err != nil {
		return err
	}
	_, err = setTerminalTurnEnd(database, rowID, workbenchID, in.SessionID, end)
	return err
}

// setTerminalTurnEnd is the turn end's write; a seam for tests.
var setTerminalTurnEnd = (*db.DB).SetTerminalTurnEnd

// stopHookCheck is the Stop hook's drift check; a seam for tests whose
// subject is the turn state, not the board.
var stopHookCheck = checkWorkbench

// stopHookDrift runs the drift check and prints the block JSON when git
// certainly disagrees with the board; true when it blocked the stop.
func stopHookDrift(ctx context.Context, h harness.Harness, stdout, stderr io.Writer, database *db.DB, id int64, cacheDir string) bool {
	return writeStopBlock(stdout, h, stopHookDriftReason(ctx, stderr, database, id, cacheDir))
}

// writeStopBlock prints h's Stop output sending the turn back with reason: its
// module's own JSON (harness.StopContinuer), else the one Claude Code and
// Codex read. False, and nothing printed, without a reason.
func writeStopBlock(stdout io.Writer, h harness.Harness, reason string) bool {
	if reason == "" {
		return false
	}
	if c, ok := harness.As[harness.StopContinuer](h); ok {
		_, _ = stdout.Write(c.StopContinuation(reason))
		return true
	}
	_ = json.NewEncoder(stdout).Encode(stopHookOutput{Decision: "block", Reason: reason})
	return true
}

func stopHookDriftReason(ctx context.Context, stderr io.Writer, database *db.DB, id int64, cacheDir string) string {
	ctx, cancel := context.WithTimeout(ctx, stopHookBudget)
	defer cancel()
	rep, err := stopHookCheck(ctx, database, id, workbenchcheck.Options{OpenOnly: true, CacheDir: cacheDir})
	switch {
	case errors.Is(err, db.ErrWorkbenchNotFound):
		return "" // a deleted workbench's leftover hook: nothing to say
	case err != nil:
		fmt.Fprintf(stderr, "watchtower: board drift check skipped: %s\n", hookErrorText(err))
		return ""
	case rep.Incomplete:
		fmt.Fprintf(stderr, "watchtower: board drift check ran out of time after %s; only part of the board was checked\n", stopHookBudget)
	case len(rep.Skipped) > 0:
		fmt.Fprintf(stderr, "watchtower: board drift check skipped %s\n", skippedFolders(rep.Skipped))
	}
	findings := rep.BlockingFindings()
	if len(findings) == 0 {
		return ""
	}
	return stopHookReason(id, findings)
}

// skippedFolders lists the folders whose branch checks did not run, as
// "in <folder> (<reason>); in <folder> (<reason>)".
func skippedFolders(skipped []workbenchcheck.FolderSkip) string {
	parts := make([]string, 0, len(skipped))
	for _, s := range skipped {
		parts = append(parts, "in "+s.Folder+" ("+s.Reason+")")
	}
	return strings.Join(parts, "; ")
}

// stopHookInvalidID reports a bad --workbench: the drift check it skips
// (never on the continued turn, which checks nothing) and the state write it
// loses in a Desktop terminal.
func stopHookInvalidID(stderr io.Writer, in stopHookInput, rawID string) {
	switch {
	case !in.StopHookActive:
		fmt.Fprintf(stderr, "watchtower: board drift check skipped%s: invalid --%s %q\n", stopStateLost(in.SessionID), workbenchFlag, rawID)
	case stopStateExpected(in.SessionID):
		fmt.Fprintf(stderr, "watchtower: session state not recorded: invalid --%s %q\n", workbenchFlag, rawID)
	}
}

// stopStateLost is the drift-skipped line's suffix when the state write is
// lost with it.
func stopStateLost(sessionID string) string {
	if stopStateExpected(sessionID) {
		return " and session state not recorded"
	}
	return ""
}

// stopStateExpected: the Stop hook would record the session state (a
// Desktop terminal and a payload naming its conversation), so a failure
// before the write says the state was lost too.
func stopStateExpected(sessionID string) bool {
	_, inTerminal := os.LookupEnv(terminalSessionEnv)
	return inTerminal && sessionID != ""
}

// recordStopAgentState records "waiting" for a turn the Stop hook let end.
// Outside a Desktop terminal it does nothing and opens nothing; database is
// the hook's own handle, or nil to open one.
func recordStopAgentState(stderr io.Writer, database *db.DB, workbenchID int64, in stopHookInput, at time.Time) {
	rowID, ok, err := terminalSessionRowID()
	if !ok || (err == nil && in.SessionID == "") {
		return
	}
	if err == nil {
		err = writeStopAgentState(stderr, database, rowID, workbenchID, in, at)
	}
	if err != nil {
		fmt.Fprintf(stderr, "watchtower: session state not recorded: %s\n", hookErrorText(err))
	}
}

// writeStopAgentState is recordStopAgentState's write, opening a handle when
// database is nil. Only a folder with the session state hooks gets it:
// without them nothing records "working", so "waiting" would stick after the
// first turn until Repair (board #340). The turn end goes first, also when
// the state write is a repeat (a turn without a prompt over a stored
// "waiting"). It only orders late tool results (board #368, limit (a)): its
// failure is reported on stderr and never costs the state write.
func writeStopAgentState(stderr io.Writer, database *db.DB, rowID, workbenchID int64, in stopHookInput, at time.Time) error {
	if database == nil {
		_, opened, err := openJiraCmdDB()
		if err != nil {
			return err
		}
		defer opened.Close()
		database = opened
	}
	if has, err := workbenchHasStateHooks(database, workbenchID); err != nil || !has {
		return err
	}
	if err := recordStopTurnEnd(database, rowID, workbenchID, in); err != nil {
		fmt.Fprintf(stderr, "watchtower: turn end not recorded: %v\n", err)
	}
	state, _ := agentStateFor("Stop", "")
	turn := hookTurn{stop: true, tasks: in.BackgroundTasks, stopTranscript: in.TranscriptPath, cwd: hookCwd("Stop", "", in.Cwd)}
	return recordAgentEvent(database, rowID, workbenchID, in, agentStateWrite{state: state, at: at, turn: turn})
}

// workbenchHasStateHooks reports whether workbench id's folder has its core
// session state hooks (devpack.HasCoreStateHooks): a folder installed before
// the SubagentStop entry keeps its Stop state and run mark until repaired.
// A gone workbench has none, and so does a settings file that cannot be
// read: that is a normal state the Desktop already offers to repair, so the
// hook stays silent about it.
func workbenchHasStateHooks(database *db.DB, id int64) (bool, error) {
	wb, err := database.GetWorkbench(id)
	if errors.Is(err, db.ErrWorkbenchNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	has, _ := devpack.HasCoreStateHooks(wb.FolderPath, id)
	return has, nil
}

// readHookInputLimit decodes a hook's JSON input from stdin, reading at most
// limit bytes and giving up at ctx's deadline (a run from a terminal may never
// send one).
func readHookInputLimit[T any](ctx context.Context, stdin io.Reader, limit int64) (T, error) {
	type result struct {
		in  T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		var in T
		err := json.NewDecoder(io.LimitReader(stdin, limit)).Decode(&in)
		ch <- result{in, err}
	}()
	select {
	case r := <-ch:
		return r.in, r.err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

// stopHookBoardSection is the watchtower-workbench section the Stop hook
// sends the agent to; the v31 body leaves it out, so the agent reads it on
// demand with load_skill (spec 2026-12-17). A folder that kept an edited older
// skill still has it in its own text, so the reason names both.
const stopHookBoardSection = "Keeping the board in step with git"

func stopHookReason(id int64, findings []workbenchcheck.Finding) string {
	lines := []string{fmt.Sprintf("Watchtower: the board of workbench %d disagrees with git. Fix the board before you finish "+
		"(update_target; the skill's section %q, from your skill text or with load_skill %s, section %q):",
		id, stopHookBoardSection, devpack.WorkbenchSkillName, stopHookBoardSection)}
	for i, f := range findings {
		if i == stopHookMaxFindings {
			lines = append(lines, fmt.Sprintf("- … %d more (watchtower workbench check --workbench %d)", len(findings)-i, id))
			break
		}
		lines = append(lines, "- "+briefClip(f.Line(), 400))
	}
	return strings.Join(lines, "\n")
}
