package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/agentbus"
	"watchtower/internal/agentkind"
	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/workbenchfolders"
)

// Sub-session limits (spec 2026-11-18 §6.5): a sub-session nests at most
// MaxSubSessionDepth below its root session, and at most MaxLiveSubSessions
// sub-sessions — grandchildren included — are live under one root.
const (
	MaxSubSessionDepth = 3
	MaxLiveSubSessions = 6
)

// CodeLimit is start_session's refusal of a sub-session past a limit.
const CodeLimit = "limit"

// maxBriefRunes caps start_session's brief (the header comes on top).
const maxBriefRunes = 20000

// maxSessionTitleRunes caps start_session's title.
const maxSessionTitleRunes = 200

// maxChain bounds a walk along parent_session_id links.
const maxChain = 64

// startingSQL is true for a row whose start has not reached the host yet:
// no state reported, no failure recorded (a failed start writes 'waiting'),
// created within the detached finish's budget. Such a row counts as live,
// so a burst of starts cannot pass the limit before the first one launches.
const startingSQL = `(agent_state IS NULL AND created_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-3 minutes'))`

// errNoStartSession refuses start_session outside a Watchtower terminal
// session of the bound workbench: a sub-session needs a parent.
var errNoStartSession = &ValidationError{Msg: "start_session needs a Watchtower terminal session"}

// startTurn serialises this process's sub-session starts from the limit
// check until the row is written, so parallel calls of one agent cannot
// all pass the limit.
var startTurn sync.Mutex

// runs is m.Runs, or a refusal when there is none.
func (m SessionDeps) runs(ctx context.Context) (map[int64]bool, error) {
	if m.Runs == nil {
		return nil, errors.New("the session host cannot be reached from this process")
	}
	return m.Runs(ctx)
}

type startSessionArgs struct {
	Folder   string `json:"folder" jsonschema:"the bench folder to start in: its name, id or path (workbench_info lists them)"`
	Brief    string `json:"brief" jsonschema:"the sub-session's task, at most 20000 characters"`
	Title    string `json:"title,omitempty" jsonschema:"optional title, at most 200 characters"`
	TargetID int64  `json:"target_id,omitempty" jsonschema:"the target it works on (optional; without one, a session handed to Watchman passes its own target)"`
	Agent    string `json:"agent,omitempty"` // described in startSessionSchema
	Reason   string `json:"reason" jsonschema:"one sentence: why this work goes to a sub-session"`
}

// startSessionSchema is startSessionArgs' schema with the agent argument
// naming the agents a start may pick, which a struct tag cannot.
func startSessionSchema() *jsonschema.Schema {
	schema := mustSchema[startSessionArgs]("start_session")
	schema.Properties["agent"].Description = agentkind.LaunchChoices("or") + " (default: this session's agent)"
	return schema
}

// startSessionResult is start_session's answer: folder is the folder's
// stored name; place the placement asked for (auto: the folder, or its own
// worktree when an agent already works there); worktree the worktree's path
// once the session is placed in one, else "" (placement finishes after the
// answer).
type startSessionResult struct {
	SessionID int64  `json:"session_id"`
	Folder    string `json:"folder"`
	Place     string `json:"place"`
	Worktree  string `json:"worktree"`
}

// NewStartSession starts a sub-session of the calling terminal session in a
// bench folder (spec 2026-11-18 §6.5): `workbench session start --folder F
// --parent <caller>`, the CLI's one start path, with the brief behind the
// fixed sub-session header.
func NewStartSession(sessionEnv func() string, deps SessionDeps) *Tool {
	return &Tool{
		Name: "start_session",
		Description: "Start a sub-session: another agent session of this workbench, in one of its folders, working on your brief. " +
			"Returns at once with {session_id, folder, place, worktree} and launches in the background. Its brief's header " +
			"names you as parent; it can send_to_session you and its finish_session summary comes to you. A failed launch " +
			"arrives as `[Message to #<id> not delivered: the sub-session did not start: …]`. At most 3 levels deep and 6 " +
			"live under one root session (`limit`); a folder without Watchtower's install is refused (`not_installed`). " +
			"Applied immediately.",
		InputSchema: startSessionSchema(),
		Access:      AccessWrite,
		Surfaces:    sessionToolSurfaces,
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			var a startSessionArgs
			if err := decodeStrict(raw, &a); err != nil {
				return err
			}
			if strings.TrimSpace(a.Folder) == "" {
				return &ValidationError{Msg: "folder is required"}
			}
			if err := requireText("brief", a.Brief, maxBriefRunes); err != nil {
				return err
			}
			if len([]rune(strings.TrimSpace(a.Title))) > maxSessionTitleRunes {
				return &ValidationError{Msg: fmt.Sprintf("title must be at most %d characters", maxSessionTitleRunes)}
			}
			if a.TargetID < 0 {
				return &ValidationError{Msg: "target_id must be positive"}
			}
			return validateEnum("agent", a.Agent, agentkind.LaunchableNames()...)
		},
		Scope: func(ctx context.Context, d *db.DB, raw json.RawMessage, b Binding) error {
			var a startSessionArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return &ValidationError{Msg: "invalid arguments"}
			}
			parent, _, err := startPlan(ctx, d, b, sessionEnv, a)
			if err != nil {
				return err
			}
			// Checked here so a refusal writes no row, and again in Execute
			// under the start turn.
			return checkSubSessionLimits(ctx, d, deps, parent.ID)
		},
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var a startSessionArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, fmt.Errorf("decoding start_session args: %w", err)
			}
			if deps.StartSession == nil {
				return nil, errors.New("sub-sessions cannot be started from this process")
			}
			parent, folder, err := startPlan(ctx, d, call.Binding, sessionEnv, a)
			if err != nil {
				return nil, err
			}
			startTurn.Lock()
			defer startTurn.Unlock()
			if err := checkSubSessionLimits(ctx, d, deps, parent.ID); err != nil {
				return nil, err
			}
			if a.TargetID == 0 {
				if a.TargetID, err = armedParentTarget(d, call.Binding.WorkbenchID, parent.ID); err != nil {
					return nil, err
				}
			}
			parentFolder, err := sessionmsg.FolderName(ctx, d, parent)
			if err != nil {
				return nil, err //nolint:wrapcheck // FolderName names the session
			}
			brief := sessionmsg.SubSessionHeader(parent.ID, parent.Title, parentFolder) + "\n\n" + strings.TrimSpace(a.Brief)
			out, err := deps.StartSession(ctx, startArgs(call.Binding.WorkbenchID, parent, folder, a), brief)
			return startAnswer(out, err)
		},
	}
}

// startPlan is start_session's checks before any start: the calling
// session (the parent), the folder (not_found, folder_removed) and the
// target on this workbench's board. It answers the parent's row and the
// folder.
func startPlan(ctx context.Context, d *db.DB, b Binding, sessionEnv func() string, a startSessionArgs) (*db.TerminalSession, db.WorkbenchFolder, error) {
	p, err := workbenchOf(ctx, d, b)
	if err != nil {
		return nil, db.WorkbenchFolder{}, err
	}
	parent, err := terminalSessionRow(d, p.ID, sessionEnv)
	if err != nil {
		return nil, db.WorkbenchFolder{}, err
	}
	if parent == nil {
		return nil, db.WorkbenchFolder{}, errNoStartSession
	}
	folder, err := workbenchfolders.Resolve(ctx, d, p.ID, a.Folder)
	if err != nil {
		return nil, db.WorkbenchFolder{}, refusalAsValidation(err)
	}
	if a.TargetID > 0 {
		if _, err := targetInWorkbench(d, p.ID, a.TargetID); err != nil {
			return nil, db.WorkbenchFolder{}, err
		}
	}
	return parent, folder, nil
}

// armedParentTarget is the target a sub-session started without one gets: its
// parent's while Watchman holds the parent, so that he covers the sub-session
// too (spec 2026-12-29 §4.3, D16), else 0. A parent's target that is no longer
// on this workbench gives 0. An arming that cannot be read fails the start: a
// helper must not run uncovered without anybody knowing.
func armedParentTarget(d *db.DB, workbenchID, parent int64) (int64, error) {
	// The arming and the target in one read, so they belong together.
	held, armed, err := d.WatchmanArmedSession(parent)
	if err != nil {
		return 0, fmt.Errorf("reading whether this session is armed: %w", err)
	}
	if !armed || held.TargetID == 0 {
		return 0, nil
	}
	_, err = targetInWorkbench(d, workbenchID, held.TargetID)
	if errors.Is(err, db.ErrNotInWorkbench) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return held.TargetID, nil
}

// startArgs is the `workbench session start` command line of a sub-session:
// the folder by id (unambiguous), the parent, the agent (default the
// parent's), the brief on stdin and the JSON answer.
func startArgs(wb int64, parent *db.TerminalSession, folder db.WorkbenchFolder, a startSessionArgs) []string {
	agent := a.Agent
	if agent == "" && agentkind.Kind(parent.Kind).LaunchError() == nil {
		agent = parent.Kind
	}
	args := []string{"--workbench", strconv.FormatInt(wb, 10), "--folder", strconv.FormatInt(folder.ID, 10),
		"--parent", strconv.FormatInt(parent.ID, 10)}
	// A parent whose agent no start can run yet leaves the default agent.
	if agent != "" {
		args = append(args, "--agent", agent)
	}
	args = append(args, "--brief-stdin", "--json")
	if t := strings.TrimSpace(a.Title); t != "" {
		args = append(args, "--title", t)
	}
	if a.TargetID > 0 {
		args = append(args, "--target", strconv.FormatInt(a.TargetID, 10))
	}
	return args
}

// cliStartAnswer is the JSON `workbench session start --json` prints: a
// started row, a refusal (ok false, "<code>: <sentence>"), or the Desktop's
// pinned agent-not-found answer (error, agent).
type cliStartAnswer struct {
	OK        bool   `json:"ok"`
	SessionID int64  `json:"session_id"`
	Folder    string `json:"folder"`
	Place     string `json:"place"`
	Worktree  string `json:"worktree"`
	ErrorCode string `json:"error_code"`
	Error     string `json:"error"`
	Agent     string `json:"agent"`
}

// startAnswer reads the start's answer: its result, a refusal as the
// model-facing error, or the start's own failure (a session host that
// cannot be reached leaves no row and comes back here).
func startAnswer(out []byte, runErr error) (any, error) {
	var a cliStartAnswer
	if jerr := json.Unmarshal(out, &a); jerr == nil {
		switch {
		case a.OK && a.SessionID > 0:
			return startSessionResult{SessionID: a.SessionID, Folder: a.Folder, Place: a.Place, Worktree: a.Worktree}, nil
		case a.ErrorCode != "" && a.Error != "":
			return nil, &ValidationError{Msg: a.Error}
		case a.Error == "agent_not_found":
			return nil, &ValidationError{Msg: fmt.Sprintf("agent_not_found: %s is not installed on this Mac.", a.Agent)}
		}
	}
	if runErr != nil {
		return nil, fmt.Errorf("starting the sub-session: %w", runErr)
	}
	return nil, errors.New("starting the sub-session: the start gave no answer")
}

// checkSubSessionLimits refuses a sub-session of parent past a limit: one
// nesting level too deep under its root, or MaxLiveSubSessions live under
// the root already. The tree is counted through every level: a
// grandchild's sub-sessions count under the root, and a session whose
// parent was deleted is a root of its own. The host's runs are read once,
// after the depth check.
func checkSubSessionLimits(ctx context.Context, d *db.DB, deps SessionDeps, parent int64) error {
	return subSessionLimits(ctx, d, parent, func(ctx context.Context) (sessionmsg.LiveFunc, error) {
		runs, err := deps.runs(ctx)
		if err != nil {
			return nil, err
		}
		return func(_ context.Context, id int64) (bool, error) { return runs[id], nil }, nil
	})
}

// SubSessionLimits is start_session's limit check for a sub-session of
// parent started from outside a session (the Watchman goal chat's
// start_project_session): live answers whether a session runs in the host.
func SubSessionLimits(ctx context.Context, d *db.DB, live sessionmsg.LiveFunc, parent int64) error {
	return subSessionLimits(ctx, d, parent, func(context.Context) (sessionmsg.LiveFunc, error) { return live, nil })
}

func subSessionLimits(ctx context.Context, d *db.DB, parent int64, host func(context.Context) (sessionmsg.LiveFunc, error)) error {
	root, depth, err := rootOf(ctx, d, parent)
	if err != nil {
		return err
	}
	if depth+1 > MaxSubSessionDepth {
		return &ValidationError{Msg: fmt.Sprintf("%s: sub-sessions nest at most %d deep; #%d is %d deep under #%d.",
			CodeLimit, MaxSubSessionDepth, parent, depth, root)}
	}
	live, err := host(ctx)
	if err != nil {
		return err
	}
	n, err := liveUnder(ctx, d, live, root)
	if err != nil {
		return err
	}
	if n >= MaxLiveSubSessions {
		return &ValidationError{Msg: fmt.Sprintf("%s: %d sub-sessions are live under #%d", CodeLimit, n, root)}
	}
	return nil
}

// rootOf walks session id's parent links up to its root and answers the
// root and how many links it took.
func rootOf(ctx context.Context, d *db.DB, id int64) (root int64, depth int, err error) {
	root = id
	for depth < maxChain {
		var parent sql.NullInt64
		err := d.QueryRowContext(ctx, `SELECT parent_session_id FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, root).Scan(&parent)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return 0, 0, fmt.Errorf("reading session %d's parent: %w", root, err)
		}
		if !parent.Valid {
			break
		}
		root = parent.Int64
		depth++
	}
	return root, depth, nil
}

// liveUnder counts the live sessions below root at every depth: running in
// the host (live) or still starting. The rows are read first, the host
// asked after, so no host read runs with the rows open.
func liveUnder(ctx context.Context, d *db.DB, live sessionmsg.LiveFunc, root int64) (int, error) {
	rows, err := d.QueryContext(ctx, `WITH RECURSIVE tree(id, depth) AS (
			SELECT id, 0 FROM terminal_sessions WHERE id = ?
			UNION ALL
			SELECT t.id, tree.depth + 1 FROM terminal_sessions t JOIN tree ON t.parent_session_id = tree.id
			WHERE tree.depth < ?)
		SELECT s.id, `+startingSQL+` FROM tree JOIN terminal_sessions s ON s.id = tree.id
		WHERE tree.depth > 0 AND s.`+db.NotDeletingSQL, root, maxChain)
	if err != nil {
		return 0, fmt.Errorf("reading the sub-sessions of #%d: %w", root, err)
	}
	defer rows.Close()
	n := 0
	var ask []int64
	for rows.Next() {
		var id int64
		var starting bool
		if err := rows.Scan(&id, &starting); err != nil {
			return 0, fmt.Errorf("reading the sub-sessions of #%d: %w", root, err)
		}
		if starting {
			n++
		} else {
			ask = append(ask, id)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("reading the sub-sessions of #%d: %w", root, err)
	}
	_ = rows.Close()
	for _, id := range ask {
		ok, err := live(ctx, id)
		if err != nil {
			return 0, fmt.Errorf("reading which sub-sessions of #%d run: %w", root, err)
		}
		if ok {
			n++
		}
	}
	return n, nil
}

// sessionView is one list_sessions row: state is the agent's reported state
// (working, waiting, approval) or starting before its first report; live
// is false for a session not in the host (stopped, or still starting).
// LastActiveAt is the hook-written time of the agent's last activity
// (agent_state_at, else created_at), never the resume-bumped last_active_at.
type sessionView struct {
	SessionID       int64    `json:"session_id"`
	Title           string   `json:"title"`
	Folder          string   `json:"folder"`
	State           string   `json:"state"`
	ParentSessionID *int64   `json:"parent_session_id"`
	Live            bool     `json:"live"`
	TargetID        *int64   `json:"target_id"`
	TargetText      string   `json:"target_text"`
	Branch          string   `json:"branch"`
	LastSummary     string   `json:"last_summary"`
	LastActiveAt    string   `json:"last_active_at"`
	Claims          []string `json:"claims"`
	Wakeable        bool     `json:"wakeable"`
	active          bool     // live or starting: kept ahead of stopped rows by the limit
}

const (
	listSessionsDefaultLimit = 50
	listSessionsMaxLimit     = 200
	listSessionsWindowDays   = 30
	lastSummaryRunes         = 500
)

type listSessionsArgs struct {
	IncludeStopped bool   `json:"include_stopped,omitempty" jsonschema:"also list stopped sessions of the last 30 days, newest first"`
	Query          string `json:"query,omitempty" jsonschema:"keep sessions whose title, target text, branch, summary or claim keys contain this text (case-insensitive)"`
	Limit          int    `json:"limit,omitempty" jsonschema:"with include_stopped, the most rows to return; default 50, at most 200"`
}

// NewListSessions is the workbench's session directory (spec 2026-12-13 §4.1):
// the live agent sessions send_to_session can reach, and with include_stopped
// the recent stopped ones with their target, branch, summary and claims.
func NewListSessions(sessionEnv func() string, deps SessionDeps) *Tool {
	return &Tool{
		Name: "list_sessions",
		Description: "List the agent sessions of this workbench: by default the live ones (running, or starting), with " +
			"include_stopped also the stopped ones of the last 30 days, newest first. Each row has id, title, bench " +
			"folder, state (working, waiting, approval or starting), parent session (null for a top-level session), " +
			"live, the session's target (id and text), its branch, the last finish summary, last activity time, the " +
			"claim keys it holds and whether it can be woken. query filters by text in title, target, branch, summary " +
			"or claim keys; limit defaults to 50 (at most 200). Use the ids with send_to_session.",
		InputSchema: mustSchema[listSessionsArgs]("list_sessions"),
		Access:      AccessRead,
		Surfaces:    workbenchSurfaces,
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var a listSessionsArgs
			if len(call.Args) > 0 {
				if err := json.Unmarshal(call.Args, &a); err != nil {
					return nil, fmt.Errorf("decoding list_sessions args: %w", err)
				}
			}
			p, err := workbenchOf(ctx, d, call.Binding)
			if err != nil {
				return nil, err
			}
			runs, err := deps.runs(ctx)
			if err != nil {
				return nil, err
			}
			// The caller is the sender wakeable is read for; outside a
			// session of this bench (a chat, even one whose process
			// inherited a terminal's WATCHTOWER_TERMINAL_SESSION_ID), or
			// when the lookup fails, it is 0: no parent, so a finished row
			// reads as not wakeable. A failed lookup is logged: the field is
			// a hint, so the listing still answers.
			caller, err := terminalSessionOf(d, p.ID, callSessionEnv(call.Binding, sessionEnv))
			if err != nil {
				log.Printf("list_sessions: reading the calling session: %v; wakeable is read with no sender", err)
				caller = sql.NullInt64{}
			}
			return listSessions(ctx, d, p.ID, caller.Int64, runs, a)
		},
	}
}

// listSessions is workbench wb's agent sessions for list_sessions: the live
// or starting ones (runs is the host's running set), or with a.IncludeStopped
// every non-deleted one active within the window, filtered by a.Query and cut
// to the limit. The live-only default is in id order; the stopped view is
// newest first by the hook-written activity time, so a resume that only bumps
// last_active_at lifts nothing. Never nil. sender is the calling session
// (0 = none), whose message wakeable is read for.
func listSessions(ctx context.Context, d *db.DB, wb, sender int64, runs map[int64]bool, a listSessionsArgs) ([]sessionView, error) {
	names, home, err := folderNames(ctx, d, wb)
	if err != nil {
		return nil, err
	}
	claims, err := agentbus.HeldBy(ctx, d, wb)
	if err != nil {
		return nil, err //nolint:wrapcheck // HeldBy names the workbench
	}
	limit := a.Limit
	switch {
	case limit <= 0:
		limit = listSessionsDefaultLimit
	case limit > listSessionsMaxLimit:
		limit = listSessionsMaxLimit
	}
	// The live-only default keeps its id order, window and limit never apply;
	// the stopped view is newest activity first. Times compare as julian days:
	// created_at has whole seconds, agent_state_at milliseconds. A target is
	// shown only when it is on this workbench's board.
	// A stopped row older than the window is cut in SQL (an unparseable stamp
	// reads as oldest); live and starting rows are exempt.
	order, window := "id", ""
	args := []any{wb, wb, fmt.Sprintf("-%d days", listSessionsWindowDays), wb}
	if a.IncludeStopped {
		order = "julianday(COALESCE(agent_state_at, created_at)) DESC, id DESC"
		window = " AND (" + startingSQL + " OR julianday(COALESCE(agent_state_at, created_at)) >= julianday('now', ?)"
		args = append(args, fmt.Sprintf("-%d days", listSessionsWindowDays))
		if len(runs) > 0 {
			window += " OR id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(runs)), ",") + ")"
			for id, up := range runs {
				if up {
					args = append(args, id)
				} else {
					args = append(args, int64(0))
				}
			}
		}
		window += ")"
	}
	rows, err := d.QueryContext(ctx, `SELECT id, title, workbench_folder_id, COALESCE(agent_state, ''), parent_session_id, `+
		startingSQL+`, (SELECT t.id FROM targets t WHERE t.id = target_id AND t.project_id = ?),
		COALESCE((SELECT t.text FROM targets t WHERE t.id = target_id AND t.project_id = ?), ''),
		COALESCE(worktree_branch, ''), finish_summary, COALESCE(agent_state_at, created_at),
		julianday(COALESCE(agent_state_at, created_at)), julianday('now', ?)
		FROM terminal_sessions
		WHERE project_id = ? AND kind IN `+agentkind.SQLKinds()+` AND `+db.NotDeletingSQL+window+`
		ORDER BY `+order, args...)
	if err != nil {
		return nil, fmt.Errorf("listing the sessions of workbench %d: %w", wb, err)
	}
	defer rows.Close()
	needle := strings.ToLower(strings.TrimSpace(a.Query))
	out := []sessionView{}
	for rows.Next() {
		var v sessionView
		var folder, parent, target sql.NullInt64
		var starting bool
		var summary string
		var activity, cutoff sql.NullFloat64
		if err := rows.Scan(&v.SessionID, &v.Title, &folder, &v.State, &parent, &starting, &target, &v.TargetText,
			&v.Branch, &summary, &v.LastActiveAt, &activity, &cutoff); err != nil {
			return nil, fmt.Errorf("listing the sessions of workbench %d: %w", wb, err)
		}
		v.Live = runs[v.SessionID]
		if !v.Live && !starting && (!a.IncludeStopped || !activity.Valid || activity.Float64 < cutoff.Float64) {
			continue
		}
		if v.State == "" && (v.Live || starting) {
			v.State = "starting"
		}
		v.Folder = home
		if folder.Valid {
			v.Folder = names[folder.Int64]
		}
		if parent.Valid {
			v.ParentSessionID = &parent.Int64
		}
		if target.Valid {
			v.TargetID = &target.Int64
		}
		v.Claims = claims[v.SessionID]
		if v.Claims == nil {
			v.Claims = []string{}
		}
		if needle != "" && !sessionMatches(needle, v, summary) {
			continue
		}
		v.LastSummary = clipRunes(summary, lastSummaryRunes)
		v.active = v.Live || starting
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the sessions of workbench %d: %w", wb, err)
	}
	if a.IncludeStopped {
		// Live and starting rows first, recency inside each group, so a small
		// limit never drops a live session for a stopped one.
		slices.SortStableFunc(out, func(x, y sessionView) int {
			switch {
			case x.active && !y.active:
				return -1
			case !x.active && y.active:
				return 1
			}
			return 0
		})
	}
	if a.IncludeStopped && len(out) > limit {
		out = out[:limit]
	}
	now := time.Now()
	for i := range out {
		out[i].Wakeable = wakeable(ctx, d, out[i], sender, runs, now)
	}
	return out, nil
}

// wakeable is a row's wakeable: a message from sender to it would wake it
// now (agentbus.Wakeable answers OK), read with the same running set
// send_to_session hands Send (SessionDeps.Runs, the host's live runs). A
// row with a live run is never woken (it gets its message as is), the rule
// Send and the deliverer apply; every other row, a starting one included,
// is agentbus.Wakeable's to decide, so the directory and delivery agree. A
// pending first launch reads false there: its run mark and transcript path
// are written only at its SessionStart (MarkTerminalAgentRun, the Codex
// hook), so Wakeable refuses it as never run (ReasonNotStarted, db.TerminalRanSQL). A
// failed read is false and never fails list_sessions: the field is a hint,
// the deliverer decides on its own tick. Background AI paused reads false
// (agentbus.HeldByConsent), as the deliverer then holds the wake.
func wakeable(ctx context.Context, d *db.DB, v sessionView, sender int64, runs map[int64]bool, now time.Time) bool {
	if v.Live {
		return false
	}
	dec, err := agentbus.Wakeable(ctx, d, v.SessionID, sender, runs, now)
	return err == nil && agentbus.HeldByConsent(dec, aiconsent.Current()).OK
}

// sessionMatches reports whether the lower-cased needle is a substring of the
// row's title, target text, branch, full summary or any claim key.
func sessionMatches(needle string, v sessionView, summary string) bool {
	for _, f := range append([]string{v.Title, v.TargetText, v.Branch, summary}, v.Claims...) {
		if strings.Contains(strings.ToLower(f), needle) {
			return true
		}
	}
	return false
}

// folderNames is every folder of workbench wb (removed ones included) by id
// to its stored name, and the home folder's name.
func folderNames(ctx context.Context, d *db.DB, wb int64) (map[int64]string, string, error) {
	all, err := d.WorkbenchFolders(ctx, wb, true)
	if err != nil {
		return nil, "", err //nolint:wrapcheck // db's message names the workbench
	}
	names := make(map[int64]string, len(all))
	for _, f := range all {
		names[f.ID] = f.Name
	}
	home, err := d.HomeFolder(ctx, wb)
	if err != nil {
		return nil, "", err //nolint:wrapcheck // db's message names the workbench
	}
	return names, home.Name, nil
}
