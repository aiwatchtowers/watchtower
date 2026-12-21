package tuning

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/prompts"
	"watchtower/internal/tools"
)

// maxReportDays caps the period of an agent report read (spec §4.2).
const maxReportDays = 90

// ErrNotFound is what a Deps reader wraps when the thing it was asked for
// (an agent session) does not exist; the tool turns it into a "not found"
// tool error.
var ErrNotFound = errors.New("not found")

// ReadTools are the tuning session's analytics, usage, prompt, skill,
// instruction and proposal reads. Every one returns the owner's content, so
// every one is CompanyData and counts against the read budget (READ-01);
// none writes anything.
func ReadTools(deps Deps) []*tools.Tool {
	return append([]*tools.Tool{
		readTool[reportArgs]("get_agent_report",
			"Read the agent analytics report of one workbench (agents report JSON): totals, time, subagents, models, "+
				"commands, hints, context, skills (used rows and never_used), trouble, tasks and sessions. days 0 = the whole "+
				"retention, at most 90; agent claude or codex narrows it to one agent. sections picks the sections to return "+
				"(all when omitted); limit cuts every list section to that many rows (default 50, at most 200; the rest is "+
				"counted in <section>_more). A result too big for one read is refused with each section's size: ask again "+
				"for fewer sections.",
			func(ctx context.Context, d *db.DB, b tools.Binding, a reportArgs) (any, error) {
				wb, err := reportScope(d, b, &a)
				if err != nil {
					return nil, err
				}
				rep, err := deps.AgentReport(ctx, d, wb, a.Days, a.Agent)
				if err != nil {
					return nil, err
				}
				return shapeReport(rep, reportMeta, a.Sections, reportRows(a.Limit), retryReport)
			}),
		readTool[sessionListArgs]("list_agent_sessions",
			"List one workbench's agent sessions in a period with their cost, time and PRs (the sessions section of "+
				"get_agent_report, newest first), limit rows (default 50, at most 200; the rest counted in sessions_more). Open one "+
				"with get_agent_session.",
			func(ctx context.Context, d *db.DB, b tools.Binding, a sessionListArgs) (any, error) {
				ra := reportArgs{WorkbenchID: a.WorkbenchID, Days: a.Days, Agent: a.Agent}
				wb, err := reportScope(d, b, &ra)
				if err != nil {
					return nil, err
				}
				rep, err := deps.AgentReport(ctx, d, wb, ra.Days, ra.Agent)
				if err != nil {
					return nil, err
				}
				return shapeReport(rep, reportMeta, []string{"sessions"}, reportRows(a.Limit), retrySessions)
			}),
		readTool[sessionArgs]("get_agent_session",
			"Read one agent session's report: session, time split, subagents, hints, lanes (each agent's timeline as "+
				"totals per category and tool class) and commands. sections and limit work as in get_agent_report.",
			func(ctx context.Context, d *db.DB, b tools.Binding, a sessionArgs) (any, error) {
				if a.Session == "" {
					return nil, &tools.ValidationError{Msg: "session is required"}
				}
				checked, err := goalSessionScope(ctx, d, b, a.WorkbenchID, a.Session)
				if err != nil {
					return nil, err
				}
				if afterGoalScope != nil {
					afterGoalScope()
				}
				if b.Surface == tools.SurfaceWatchman {
					a.WorkbenchID = 0 // the chat's own, checked above
				}
				wb, err := workbenchOf(d, b, a.WorkbenchID)
				if err != nil {
					return nil, err
				}
				uuid := checked // the goal chat reads the uuid its scope checked, never a second lookup
				if b.Surface != tools.SurfaceWatchman {
					if uuid, err = agentSessionUUID(ctx, d, wb, a.Session); err != nil {
						return nil, err
					}
				}
				res, err := deps.AgentSession(ctx, d, wb, uuid)
				if errors.Is(err, ErrNotFound) {
					return nil, &tools.ValidationError{Msg: "session " + a.Session + " not found"}
				}
				if err != nil {
					return nil, err
				}
				det, err := summarizeLanes(res)
				if err != nil {
					return nil, err
				}
				return shapeReport(det, sessionMeta, a.Sections, reportRows(a.Limit), retrySession)
			}),
		readTool[usageArgs]("get_llm_usage",
			"Read what Watchtower spent on AI in a period (usage llm JSON): sections and per-purpose rows.",
			func(ctx context.Context, _ *db.DB, _ tools.Binding, a usageArgs) (any, error) {
				if !slices.Contains([]string{"today", "7d", "30d"}, a.Period) {
					return nil, &tools.ValidationError{Msg: fmt.Sprintf("invalid period %q: must be one of today|7d|30d", a.Period)}
				}
				return deps.LLMUsage(ctx, a.Period)
			}),
		readTool[struct{}]("list_prompts",
			"List Watchtower's prompts: id, description, whether owner additions reach it, version, additions and "+
				"the spend of its purpose over the last 30 days. Open one with get_prompt.",
			func(ctx context.Context, d *db.DB, _ tools.Binding, _ struct{}) (any, error) {
				return listPrompts(ctx, d, deps)
			}),
		readTool[promptArgs]("get_prompt",
			"Read one Watchtower prompt: its template without the additions, its additions and its version history.",
			func(_ context.Context, d *db.DB, _ tools.Binding, a promptArgs) (any, error) {
				return getPrompt(d, deps, a.PromptID)
			}),
	}, skillTools(deps)...)
}

type reportArgs struct {
	WorkbenchID int64    `json:"workbench_id,omitempty" jsonschema:"the workbench; omit for this workbench"`
	Days        int      `json:"days" jsonschema:"the period in days back from now; 0 = the whole retention, at most 90"`
	Agent       string   `json:"agent,omitempty" jsonschema:"claude or codex; omit for both agents"`
	Sections    []string `json:"sections,omitempty" jsonschema:"the report sections to return, e.g. [\"time\",\"skills\"]; omit for all"`
	Limit       int      `json:"limit,omitempty" jsonschema:"rows kept in every list section; default 50, at most 200"`
}

type sessionListArgs struct {
	WorkbenchID int64  `json:"workbench_id,omitempty" jsonschema:"the workbench; omit for this workbench"`
	Days        int    `json:"days" jsonschema:"the period in days back from now; 0 = the whole retention, at most 90"`
	Agent       string `json:"agent,omitempty" jsonschema:"claude or codex; omit for both agents"`
	Limit       int    `json:"limit,omitempty" jsonschema:"sessions to return, newest first; default 50, at most 200"`
}

type sessionArgs struct {
	WorkbenchID int64    `json:"workbench_id,omitempty" jsonschema:"the workbench; omit for this workbench"`
	Session     string   `json:"session" jsonschema:"the session's uuid from list_agent_sessions, or its id from list_sessions"`
	Sections    []string `json:"sections,omitempty" jsonschema:"the sections to return, e.g. [\"time\",\"lanes\"]; omit for all"`
	Limit       int      `json:"limit,omitempty" jsonschema:"rows kept in every list section; default 50, at most 200"`
}

type usageArgs struct {
	Period string `json:"period" jsonschema:"today, 7d or 30d"`
}

type promptArgs struct {
	PromptID string `json:"prompt_id" jsonschema:"the prompt's id, from list_prompts"`
}

// readTool builds one tuning read tool over typed arguments.
func readTool[A any](name, desc string, run func(context.Context, *db.DB, tools.Binding, A) (any, error)) *tools.Tool {
	schema, err := jsonschema.For[A](nil)
	if err != nil {
		panic(name + " schema: " + err.Error())
	}
	return &tools.Tool{
		Name:        name,
		Description: desc,
		InputSchema: schema,
		Access:      tools.AccessRead,
		CompanyData: true,
		Surfaces:    []string{tools.WorkbenchSurface},
		Execute: func(ctx context.Context, d *db.DB, call tools.Call) (any, error) {
			var a A
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, &tools.ValidationError{Msg: "invalid arguments: " + err.Error()}
			}
			return run(ctx, d, call.Binding, a)
		},
	}
}

// reportScope checks a report read's arguments and returns its workbench;
// days past 90 are clamped in a.
func reportScope(d *db.DB, b tools.Binding, a *reportArgs) (int64, error) {
	switch {
	case a.Days < 0:
		return 0, &tools.ValidationError{Msg: "days must not be negative"}
	case a.Agent != "" && !agentkind.IsAgent(a.Agent):
		return 0, &tools.ValidationError{Msg: fmt.Sprintf("invalid agent %q: must be claude or codex", a.Agent)}
	}
	a.Days = min(a.Days, maxReportDays)
	return workbenchOf(d, b, a.WorkbenchID)
}

// goalSessionScope is get_agent_session's scope on a Watchman goal chat
// (spec 2026-12-13-watchman-chat-session-control §3.3): the chat's own
// workbench, never one the call names, and a session in the goal's session
// tree. The report is read by agent session uuid, and one uuid can sit on
// several terminal rows (a resume in another tab): every row carrying it must
// be in the tree, whether the call names the uuid or a row's id. It returns
// the uuid it checked, read in the same transaction, and the caller reads the
// report for exactly that one (a SessionStart hook re-pointing the row
// afterwards does not change what is read). A row being deleted is never in
// the tree (InGoalSessionTreeTx skips it) and, named by id, names no uuid;
// but it still owns its uuid's analytics events, which the report reads, so
// a deleting row sharing the uuid refuses the read (fail closed). Every
// other surface passes with "", and the caller resolves the session itself.
func goalSessionScope(ctx context.Context, d *db.DB, b tools.Binding, named int64, session string) (string, error) {
	if b.Surface != tools.SurfaceWatchman {
		return "", nil
	}
	if b.WorkbenchID == 0 || b.GoalTargetID == 0 {
		return "", &tools.ValidationError{Msg: "this chat has no project"}
	}
	if named != 0 && named != b.WorkbenchID {
		return "", &tools.ValidationError{Msg: fmt.Sprintf("this chat works on workbench %d: leave workbench_id out", b.WorkbenchID)}
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", fmt.Errorf("reading the goal's sessions: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	refusal := &tools.ValidationError{Msg: "session " + session + " is not in this goal's sessions"}
	uuid := session
	if id, perr := strconv.ParseInt(session, 10, 64); perr == nil {
		refusal.Msg = fmt.Sprintf("session #%d is not in this goal's sessions", id)
		in, err := db.InGoalSessionTreeTx(tx, b.GoalTargetID, id)
		if err != nil {
			return "", err //nolint:wrapcheck // InGoalSessionTreeTx names the session and the goal
		}
		if !in {
			return "", refusal
		}
		var u sql.NullString
		err = tx.QueryRowContext(ctx, `SELECT claude_session_id FROM terminal_sessions WHERE id = ? AND project_id = ? AND `+db.NotDeletingSQL,
			id, b.WorkbenchID).Scan(&u)
		if errors.Is(err, sql.ErrNoRows) {
			return "", refusal
		}
		if err != nil {
			return "", fmt.Errorf("reading session %d: %w", id, err)
		}
		if u.String == "" {
			return "", &tools.ValidationError{Msg: "session " + session + " not found"} // no agent session yet
		}
		uuid = u.String
	}
	ids, err := sessionIDsOf(ctx, tx, uuid)
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		return "", refusal
	}
	for _, id := range ids {
		in, err := db.InGoalSessionTreeTx(tx, b.GoalTargetID, id)
		if err != nil {
			return "", err //nolint:wrapcheck // InGoalSessionTreeTx names the session and the goal
		}
		if !in {
			return "", refusal
		}
	}
	return uuid, nil
}

// sessionIDsOf is the ids of every session whose agent session is uuid, in
// any workbench, rows being deleted included: the report reads the uuid's
// analytics events, a deleting row's among them, so the ownership check must
// see that row too (leaving it out leaks its data past the goal's scope).
func sessionIDsOf(ctx context.Context, tx *sql.Tx, uuid string) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM terminal_sessions WHERE claude_session_id = ?`, uuid)
	if err != nil {
		return nil, fmt.Errorf("reading session %s: %w", uuid, err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading session %s: %w", uuid, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading session %s: %w", uuid, err)
	}
	return ids, nil
}

// afterGoalScope, when set, runs in get_agent_session right after
// goalSessionScope: a test seam for a row re-pointed after the check (a
// SessionStart hook). Production leaves it nil.
var afterGoalScope func()

// agentSessionUUID is get_agent_session's session: a uuid as given, or the
// numeric id list_sessions shows (the console chat has no
// list_agent_sessions), resolved to its agent session within workbench wb
// only; an id of another workbench, or of a session with no agent session
// yet, or of one being deleted, is not found.
func agentSessionUUID(ctx context.Context, d *db.DB, wb int64, session string) (string, error) {
	id, parseErr := strconv.ParseInt(session, 10, 64)
	if parseErr != nil {
		return session, nil //nolint:nilerr // not a number: the session is a uuid as given
	}
	var uuid sql.NullString
	err := d.QueryRowContext(ctx, `SELECT claude_session_id FROM terminal_sessions WHERE id = ? AND project_id = ? AND `+db.NotDeletingSQL, id, wb).Scan(&uuid)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && uuid.String == "") {
		return "", &tools.ValidationError{Msg: "session " + session + " not found"}
	}
	if err != nil {
		return "", fmt.Errorf("reading session %d: %w", id, err)
	}
	return uuid.String, nil
}

// workbenchOf is the named workbench, else the one the session is bound to,
// checked to exist. On the orchestrator chat surface id is always 0 (the
// registry refuses a workbench_id there), so get_agent_session reads the
// chat's own workbench.
func workbenchOf(d *db.DB, b tools.Binding, id int64) (int64, error) {
	if id == 0 {
		id = b.WorkbenchID
	}
	if id <= 0 {
		return 0, &tools.ValidationError{Msg: "workbench_id is required"}
	}
	if _, err := d.GetWorkbench(id); err != nil {
		if errors.Is(err, db.ErrWorkbenchNotFound) {
			return 0, &tools.ValidationError{Msg: fmt.Sprintf("workbench %d not found", id)}
		}
		return 0, err
	}
	return id, nil
}

type promptRow struct {
	ID             string   `json:"id"`
	Description    string   `json:"description"`
	TakesAdditions bool     `json:"takes_additions"`
	Version        int      `json:"version"`
	Additions      []string `json:"additions"`
	Spend30dUSD    float64  `json:"spend_30d_usd"`
}

// listPrompts is list_prompts. The spend reads llm_calls only: calls still
// in the spool file (imported once per daemon cycle) are not counted yet.
func listPrompts(ctx context.Context, d *db.DB, deps Deps) ([]promptRow, error) {
	usage, err := d.ReadLLMUsage(ctx, deps.Now().AddDate(0, 0, -30), nil)
	if err != nil {
		return nil, err
	}
	spend := map[string]float64{}
	for _, g := range usage.Groups {
		spend[g.Purpose] += g.CostUSD
	}
	store := deps.Store(d)
	out := make([]promptRow, 0, len(prompts.AllIDs))
	for _, id := range prompts.AllIDs {
		_, version, err := templateOf(store, id)
		if err != nil {
			return nil, err
		}
		adds, err := additionsOf(d, id)
		if err != nil {
			return nil, err
		}
		out = append(out, promptRow{
			ID: id, Description: prompts.Descriptions[id], TakesAdditions: prompts.TakesAdditions(id),
			Version: version, Additions: adds, Spend30dUSD: spend[id],
		})
	}
	return out, nil
}

type promptVersion struct {
	Version   int    `json:"version"`
	Reason    string `json:"reason"`
	CreatedAt string `json:"created_at"`
	Template  string `json:"template"`
}

type promptDetail struct {
	ID          string          `json:"id"`
	Description string          `json:"description"`
	Version     int             `json:"version"`
	Template    string          `json:"template"`
	Additions   []string        `json:"additions"`
	History     []promptVersion `json:"history"`
}

func getPrompt(d *db.DB, deps Deps, id string) (*promptDetail, error) {
	if _, ok := prompts.Defaults[id]; !ok {
		return nil, &tools.ValidationError{Msg: "prompt " + id + " not found"}
	}
	store := deps.Store(d)
	tmpl, version, err := templateOf(store, id)
	if err != nil {
		return nil, err
	}
	adds, err := additionsOf(d, id)
	if err != nil {
		return nil, err
	}
	hist, err := store.History(id)
	if err != nil {
		return nil, err
	}
	out := &promptDetail{
		ID: id, Description: prompts.Descriptions[id], Version: version, Template: tmpl,
		Additions: adds, History: make([]promptVersion, 0, len(hist)),
	}
	for _, h := range hist {
		out.History = append(out.History, promptVersion{Version: h.Version, Reason: h.Reason, CreatedAt: h.CreatedAt, Template: h.Template})
	}
	return out, nil
}

// templateOf is the base template of a prompt as prompts.Resolve loads it
// without a role and without the additions: the stored row, or the built-in
// default at version 0 when the row is missing or empty. Role variants are
// not shown.
func templateOf(store *prompts.Store, id string) (string, int, error) {
	tmpl, version, err := store.Get(id)
	if err != nil {
		return "", 0, err
	}
	if tmpl == "" {
		return prompts.Defaults[id], 0, nil
	}
	return tmpl, version, nil
}

// additionsOf is the texts of a prompt's stored additions, oldest first; a
// prompt that takes none has none.
func additionsOf(d *db.DB, id string) ([]string, error) {
	out := []string{}
	if !prompts.TakesAdditions(id) {
		return out, nil
	}
	rows, err := d.ListPromptAdditions(id)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out = append(out, r.Text)
	}
	return out, nil
}
