package tuning

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/coach"
	"watchtower/internal/db"
	"watchtower/internal/llmusage"
	"watchtower/internal/prompts"
	"watchtower/internal/tools"
)

var testNow = time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)

// reportCall is one recorded Deps.AgentReport call.
type reportCall struct {
	wb    int64
	days  int
	agent string
}

type fixture struct {
	d       *db.DB
	reg     *tools.Registry
	wb      int64
	home    string
	reports []reportCall
	report  any // what the fake AgentReport returns
	deps    Deps
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "w.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	f := &fixture{d: d, reg: tools.New(d), wb: wb, home: t.TempDir(), report: map[string]any{"sessions": []any{}}}
	deps := Deps{
		Store: func(d *db.DB) *prompts.Store { return prompts.New(d, nil) },
		AgentReport: func(_ context.Context, _ *db.DB, wb int64, days int, agent string) (any, error) {
			f.reports = append(f.reports, reportCall{wb, days, agent})
			return f.report, nil
		},
		AgentSession: func(_ context.Context, _ *db.DB, _ int64, uuid string) (any, error) {
			if uuid != "s-1" {
				return nil, fmt.Errorf("session %s: %w", uuid, ErrNotFound)
			}
			return map[string]any{"session": map[string]any{"uuid": uuid}}, nil
		},
		LLMUsage: func(_ context.Context, period string) (any, error) {
			return map[string]any{"period": period}, nil
		},
		Now:      func() time.Time { return testNow },
		CoachEnv: func() coach.Env { return coach.Env{Home: f.home, RepoState: gitRepoState} },
	}
	for _, tl := range ReadTools(deps) {
		require.NoError(t, f.reg.Register(tl))
	}
	f.deps = deps
	return f
}

func (f *fixture) binding(contextID string) tools.Binding {
	wb, _ := strconv.ParseInt(contextID, 10, 64)
	return tools.Binding{Surface: tools.WorkbenchSurface, WorkbenchID: wb, DirectApply: true}
}

// call runs a read tool on the panel's workbench and returns its JSON.
func (f *fixture) call(t *testing.T, name, args string) (map[string]any, error) {
	t.Helper()
	res, err := f.reg.CallRead(context.Background(), name, json.RawMessage(args), f.binding(fmt.Sprint(f.wb)))
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil {
		out = map[string]any{"list": json.RawMessage(raw)}
	}
	return out, nil
}

func TestReadTools_SurfaceAndMarks(t *testing.T) {
	ts := ReadTools(Deps{})
	var names []string
	for _, tl := range ts {
		names = append(names, tl.Name)
		assert.Equal(t, []string{tools.WorkbenchSurface}, tl.Surfaces, tl.Name)
		assert.Equal(t, tools.AccessRead, tl.Access, tl.Name)
		assert.True(t, tl.CompanyData, tl.Name)
	}
	assert.Equal(t, []string{"get_agent_report", "list_agent_sessions", "get_agent_session",
		"get_llm_usage", "list_prompts", "get_prompt",
		"list_skills", "get_skill", "get_agent_instructions", "list_coach_proposals"}, names)
	assert.Nil(t, tools.UndecidedReadTools(ts))
}

func TestGetAgentReport_Args(t *testing.T) {
	cases := []struct {
		name, args string
		wantErr    string
		want       *reportCall
	}{
		{"negative days", `{"days":-1}`, "days must not be negative", nil},
		{"whole retention", `{"days":0}`, "", &reportCall{days: 0}},
		{"clamped", `{"days":400}`, "", &reportCall{days: 90}},
		{"bad agent", `{"days":7,"agent":"gpt"}`, `invalid agent "gpt"`, nil},
		{"codex", `{"days":7,"agent":"codex"}`, "", &reportCall{days: 7, agent: "codex"}},
		{"missing workbench", `{"days":7,"workbench_id":99}`, "workbench 99 not found", nil},
	}
	for _, tool := range []string{"get_agent_report", "list_agent_sessions"} {
		for _, c := range cases {
			t.Run(tool+"/"+c.name, func(t *testing.T) {
				f := newFixture(t)
				_, err := f.call(t, tool, c.args)
				if c.wantErr != "" {
					require.Error(t, err)
					var ve *tools.ValidationError
					require.ErrorAs(t, err, &ve)
					assert.Contains(t, err.Error(), c.wantErr)
					assert.Empty(t, f.reports, "the report is never read")
					return
				}
				require.NoError(t, err)
				c.want.wb = f.wb // absent workbench_id → the binding's context id
				assert.Equal(t, []reportCall{*c.want}, f.reports)
			})
		}
	}
}

func TestGetAgentReport_WorkbenchFromBinding(t *testing.T) {
	f := newFixture(t)
	other, err := f.d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	_, err = f.reg.CallRead(context.Background(), "get_agent_report", json.RawMessage(`{"days":7}`), f.binding(fmt.Sprint(other)))
	require.NoError(t, err)
	_, err = f.call(t, "get_agent_report", fmt.Sprintf(`{"days":7,"workbench_id":%d}`, f.wb))
	require.NoError(t, err)
	assert.Equal(t, []int64{other, f.wb}, []int64{f.reports[0].wb, f.reports[1].wb})

	_, err = f.reg.CallRead(context.Background(), "get_agent_report", json.RawMessage(`{"days":7}`),
		tools.Binding{Surface: tools.WorkbenchSurface})
	require.ErrorContains(t, err, "workbench_id is required")
	assert.Len(t, f.reports, 2, "the report is never read")
}

func TestGetAgentReport_EmptyPeriodAndOneAgent(t *testing.T) {
	f := newFixture(t)
	f.report = map[string]any{"agent": "claude", "agents": []string{}, "sessions": []any{}, "totals": map[string]any{"sessions": 0}}
	got, err := f.call(t, "get_agent_report", `{"days":1,"agent":"claude"}`)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"agent": "claude", "agents": []any{}, "sessions": []any{},
		"totals": map[string]any{"sessions": float64(0)}}, got)
}

func TestGetAgentReport_CodexWithNoData(t *testing.T) {
	f := newFixture(t)
	f.report = map[string]any{"agent": "codex", "sessions": []any{}, "models": []any{}, "hints": []any{}}
	_, err := f.call(t, "get_agent_report", `{"days":30,"agent":"codex"}`)
	require.NoError(t, err)
}

func TestListAgentSessions_KeepsTheSessionList(t *testing.T) {
	f := newFixture(t)
	f.report = map[string]any{"since": "2026-11-03", "agent": "all", "sessions": []any{map[string]any{"uuid": "s-1"}},
		"hints": []any{"h"}, "totals": map[string]any{}, "enabled": true, "import": map[string]any{"state": "done"}}
	got, err := f.call(t, "list_agent_sessions", `{"days":7}`)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"since": "2026-11-03", "agent": "all",
		"sessions": []any{map[string]any{"uuid": "s-1"}}, "enabled": true, "import": map[string]any{"state": "done"}}, got)

	// Analytics off: the empty list says why.
	f.report = map[string]any{"sessions": []any{}, "enabled": false}
	got, err = f.call(t, "list_agent_sessions", `{"days":7}`)
	require.NoError(t, err)
	assert.Equal(t, false, got["enabled"])
}

func TestGetAgentSession(t *testing.T) {
	f := newFixture(t)
	got, err := f.call(t, "get_agent_session", `{"session":"s-1"}`)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"uuid": "s-1"}, got["session"])

	_, err = f.call(t, "get_agent_session", `{"session":"nope"}`)
	var ve *tools.ValidationError
	require.ErrorAs(t, err, &ve)
	assert.Equal(t, "session nope not found", err.Error())

	_, err = f.call(t, "get_agent_session", `{"session":"s-1","workbench_id":99}`)
	require.ErrorContains(t, err, "workbench 99 not found")
}

// TestGetAgentSession_OrchestratorChat: the project console chat reads a
// session of its own workbench without naming one (spec
// 2026-12-09-watchman-orchestrator-design §6.2), and cannot name another.
func TestGetAgentSession_OrchestratorChat(t *testing.T) {
	f := newFixture(t)
	b := tools.Binding{Surface: tools.SurfaceOrchestrator, ConversationID: 1, ContextType: db.OrchestratorContextType,
		ContextID: fmt.Sprint(f.wb), WorkbenchID: f.wb}
	res, err := f.reg.CallRead(context.Background(), "get_agent_session", json.RawMessage(`{"session":"s-1"}`), b)
	require.NoError(t, err)
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"uuid":"s-1"`)

	_, err = f.reg.CallRead(context.Background(), "get_agent_session", json.RawMessage(`{"session":"s-1","workbench_id":99}`), b)
	require.ErrorContains(t, err, "leave workbench_id out")
}

// TestGetAgentSession_ByListSessionsID: get_agent_session takes the numeric
// id list_sessions shows (the console surface has no list_agent_sessions),
// resolved to its agent session within this workbench only (codex P2 #2731).
func TestGetAgentSession_ByListSessionsID(t *testing.T) {
	f := newFixture(t)
	insert := func(wb int64, uuid any) int64 {
		kind := "claude"
		if uuid == nil {
			kind = "codex" // a codex row has no id until its first SessionStart
		}
		res, err := f.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id)
			VALUES (?, ?, 'billing', '/tmp/acme', ?)`, wb, kind, uuid)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	mine := insert(f.wb, "s-1")
	other, err := f.d.CreateWorkbench("acme-other", t.TempDir())
	require.NoError(t, err)
	theirs := insert(other, "s-1")
	unstarted := insert(f.wb, nil)
	b := tools.Binding{Surface: tools.SurfaceOrchestrator, ConversationID: 1, ContextType: db.OrchestratorContextType,
		ContextID: fmt.Sprint(f.wb), WorkbenchID: f.wb}
	call := func(session int64) error {
		_, err := f.reg.CallRead(context.Background(), "get_agent_session", json.RawMessage(fmt.Sprintf(`{"session":"%d"}`, session)), b)
		return err
	}
	require.NoError(t, call(mine))
	require.ErrorContains(t, call(theirs), fmt.Sprintf("session %d not found", theirs))
	require.ErrorContains(t, call(unstarted), fmt.Sprintf("session %d not found", unstarted))
}

func TestGetLLMUsage_Period(t *testing.T) {
	f := newFixture(t)
	got, err := f.call(t, "get_llm_usage", `{"period":"7d"}`)
	require.NoError(t, err)
	assert.Equal(t, "7d", got["period"])

	_, err = f.call(t, "get_llm_usage", `{"period":"week"}`)
	var ve *tools.ValidationError
	require.ErrorAs(t, err, &ve)
}

func TestListPrompts_Shape(t *testing.T) {
	f := newFixture(t)
	_, err := f.d.AddPromptAddition(prompts.DigestChannel, "x", 0, testNow)
	require.NoError(t, err)
	_, err = f.d.AddPromptAddition(prompts.BriefingDaily, "never reaches it", 0, testNow)
	require.NoError(t, err)
	store := prompts.New(f.d, nil)
	require.NoError(t, store.Seed())
	require.NoError(t, store.Update(prompts.DigestDaily, "tuned", "manual edit"))
	cost := 0.25
	require.NoError(t, f.d.InsertLLMCalls([]llmusage.Call{{
		CallID: "c1", At: testNow.Add(-24 * time.Hour).Format(time.RFC3339), Surface: "watchtower",
		Purpose: prompts.DigestChannel, Process: "daemon", Provider: "claude", Model: "m", OK: true,
		Tokens: llmusage.Tokens{Input: 10, Output: 5, ReportedCostUSD: &cost},
	}}))

	res, err := f.reg.CallRead(context.Background(), "list_prompts", nil, f.binding(fmt.Sprint(f.wb)))
	require.NoError(t, err)
	rows, ok := res.([]promptRow)
	require.True(t, ok)
	require.Len(t, rows, len(prompts.AllIDs))
	by := map[string]promptRow{}
	for _, r := range rows {
		by[r.ID] = r
	}
	dc := by[prompts.DigestChannel]
	assert.Equal(t, []string{"x"}, dc.Additions)
	assert.InDelta(t, 0.25, dc.Spend30dUSD, 1e-9)
	assert.True(t, dc.TakesAdditions)
	assert.Equal(t, prompts.Descriptions[prompts.DigestChannel], dc.Description)
	assert.False(t, by[prompts.BriefingDaily].TakesAdditions)
	assert.Equal(t, []string{}, by[prompts.BriefingDaily].Additions, "a prompt that takes no additions shows none")
	assert.Equal(t, prompts.DefaultVersions[prompts.DigestChannel], dc.Version)
	assert.Equal(t, prompts.DefaultVersions[prompts.DigestDaily]+1, by[prompts.DigestDaily].Version)
}

func TestGetPrompt(t *testing.T) {
	f := newFixture(t)
	_, err := f.d.AddPromptAddition(prompts.DigestChannel, "x", 0, testNow)
	require.NoError(t, err)
	got, err := f.call(t, "get_prompt", `{"prompt_id":"`+prompts.DigestChannel+`"}`)
	require.NoError(t, err)
	assert.Equal(t, prompts.Defaults[prompts.DigestChannel], got["template"], "the template comes without additions")
	assert.Equal(t, []any{"x"}, got["additions"])
	assert.Equal(t, []any{}, got["history"])
	assert.Equal(t, float64(0), got["version"])

	store := prompts.New(f.d, nil)
	require.NoError(t, store.Seed())
	require.NoError(t, store.Update(prompts.DigestChannel, "tuned text", "manual edit"))
	got, err = f.call(t, "get_prompt", `{"prompt_id":"`+prompts.DigestChannel+`"}`)
	require.NoError(t, err)
	assert.Equal(t, "tuned text", got["template"])
	assert.Equal(t, float64(prompts.DefaultVersions[prompts.DigestChannel]+1), got["version"])
	hist, ok := got["history"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, hist)
	assert.Contains(t, fmt.Sprint(hist), "manual edit")
}

func TestGetPrompt_NotFound(t *testing.T) {
	f := newFixture(t)
	_, err := f.call(t, "get_prompt", `{"prompt_id":"nope"}`)
	var ve *tools.ValidationError
	require.True(t, errors.As(err, &ve))
	assert.Equal(t, "prompt nope not found", err.Error())
}

// TestGoalScope_GetAgentSession: on a Watchman goal chat get_agent_session
// reads only a session of the goal's tree (spec
// 2026-12-13-watchman-chat-session-control §3.3), by its id or its uuid; the
// console's same call on the same session passes.
func TestGoalScope_GetAgentSession(t *testing.T) {
	f := newFixture(t)
	deps := f.deps
	deps.AgentSession = func(_ context.Context, _ *db.DB, _ int64, uuid string) (any, error) {
		return map[string]any{"session": map[string]any{"uuid": uuid}}, nil
	}
	reg := tools.New(f.d)
	for _, tl := range ReadTools(deps) {
		require.NoError(t, reg.Register(tl))
	}
	target := func(text string) int64 {
		res, err := f.d.Exec(`INSERT INTO targets (text, period_start, period_end, status, project_id)
			VALUES (?, '2026-12-01', '2026-12-31', 'in_progress', ?)`, text, f.wb)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	session := func(target int64, uuid string) int64 {
		res, err := f.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id)
			VALUES (?, 'claude', 'billing', '/tmp/acme', ?, ?)`, f.wb, uuid, target)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	goal, other := target("feature/billing"), target("feature/search")
	in := session(goal, "s-1")
	out := session(other, "s-2")
	goalChat := tools.Binding{Surface: tools.SurfaceWatchman, ConversationID: 1, ContextType: db.WatchmanGoalContextType,
		ContextID: fmt.Sprint(goal), WorkbenchID: f.wb}
	console := tools.Binding{Surface: tools.SurfaceOrchestrator, ConversationID: 2, ContextType: db.OrchestratorContextType,
		ContextID: fmt.Sprint(f.wb), WorkbenchID: f.wb}
	call := func(b tools.Binding, session string) error {
		_, err := reg.CallRead(context.Background(), "get_agent_session", json.RawMessage(fmt.Sprintf(`{"session":%q}`, session)), b)
		return err
	}
	require.NoError(t, call(goalChat, fmt.Sprint(in)))
	require.NoError(t, call(goalChat, "s-1"))
	var ve *tools.ValidationError
	err := call(goalChat, fmt.Sprint(out))
	require.ErrorAs(t, err, &ve)
	assert.Equal(t, fmt.Sprintf("session #%d is not in this goal's sessions", out), ve.Msg)
	err = call(goalChat, "s-2")
	require.ErrorAs(t, err, &ve)
	assert.Equal(t, "session s-2 is not in this goal's sessions", ve.Msg)

	// The console reads the same session: it is the project's.
	require.NoError(t, call(console, fmt.Sprint(out)))
	require.NoError(t, call(console, "s-2"))

	// One uuid on two rows (a resume in another tab), one in the tree and one
	// out: its report covers both, so neither form reads it.
	shared := session(goal, "s-3")
	session(other, "s-3")
	err = call(goalChat, "s-3")
	require.ErrorAs(t, err, &ve)
	assert.Equal(t, "session s-3 is not in this goal's sessions", ve.Msg)
	err = call(goalChat, fmt.Sprint(shared))
	require.ErrorAs(t, err, &ve)
	assert.Equal(t, fmt.Sprintf("session #%d is not in this goal's sessions", shared), ve.Msg)
	require.NoError(t, call(console, "s-3"))

	// The workbench is the chat's: a call cannot name another, and a goal
	// chat with no project reads nothing.
	theirs, err := f.d.CreateWorkbench("acme-other", t.TempDir())
	require.NoError(t, err)
	_, err = reg.CallRead(context.Background(), "get_agent_session",
		json.RawMessage(fmt.Sprintf(`{"session":"s-1","workbench_id":%d}`, theirs)), goalChat)
	require.ErrorAs(t, err, &ve)
	assert.Equal(t, fmt.Sprintf("this chat works on workbench %d: leave workbench_id out", f.wb), ve.Msg)
	_, err = reg.CallRead(context.Background(), "get_agent_session",
		json.RawMessage(fmt.Sprintf(`{"session":"s-1","workbench_id":%d}`, f.wb)), goalChat)
	require.NoError(t, err, "naming its own workbench")
	noProject := goalChat
	noProject.WorkbenchID = 0
	_, err = reg.CallRead(context.Background(), "get_agent_session", json.RawMessage(`{"session":"s-1"}`), noProject)
	require.ErrorAs(t, err, &ve)
	assert.Equal(t, "this chat has no project", ve.Msg)
	_, err = reg.CallRead(context.Background(), "get_agent_session",
		json.RawMessage(fmt.Sprintf(`{"session":"s-1","workbench_id":%d}`, f.wb)), noProject)
	require.ErrorAs(t, err, &ve)
	assert.Equal(t, "this chat has no project", ve.Msg, "a named workbench does not stand in for the chat's")
}

// goalReadFx is a goal T with its Watchman chat binding and a registry whose
// get_agent_session records the uuid it reads.
type goalReadFx struct {
	*fixture
	reg         *tools.Registry
	goal, other int64
	chat        tools.Binding
	read        []string
}

func newGoalReadFx(t *testing.T) *goalReadFx {
	t.Helper()
	g := &goalReadFx{fixture: newFixture(t)}
	deps := g.deps
	deps.AgentSession = func(_ context.Context, _ *db.DB, _ int64, uuid string) (any, error) {
		g.read = append(g.read, uuid)
		return map[string]any{"session": map[string]any{"uuid": uuid}}, nil
	}
	g.reg = tools.New(g.d)
	for _, tl := range ReadTools(deps) {
		require.NoError(t, g.reg.Register(tl))
	}
	target := func(text string) int64 {
		res, err := g.d.Exec(`INSERT INTO targets (text, period_start, period_end, status, project_id)
			VALUES (?, '2026-12-01', '2026-12-31', 'in_progress', ?)`, text, g.wb)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	g.goal, g.other = target("feature/billing"), target("feature/search")
	g.chat = tools.Binding{Surface: tools.SurfaceWatchman, ConversationID: 1, ContextType: db.WatchmanGoalContextType,
		ContextID: fmt.Sprint(g.goal), WorkbenchID: g.wb}
	return g
}

func (g *goalReadFx) session(t *testing.T, target int64, uuid string) int64 {
	t.Helper()
	res, err := g.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id)
		VALUES (?, 'claude', 'billing', '/tmp/acme', ?, ?)`, g.wb, uuid, target)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func (g *goalReadFx) call(b tools.Binding, session string) error {
	_, err := g.reg.CallRead(context.Background(), "get_agent_session", json.RawMessage(fmt.Sprintf(`{"session":%q}`, session)), b)
	return err
}

// TestGoalScope_GetAgentSessionReadsCheckedUUID: the goal chat reads the
// report of the uuid its scope checked. A SessionStart hook re-pointing the
// row to another agent session after the check (here to one that also sits
// outside the tree) does not change what is read.
func TestGoalScope_GetAgentSessionReadsCheckedUUID(t *testing.T) {
	g := newGoalReadFx(t)
	in := g.session(t, g.goal, "s-1")
	g.session(t, g.other, "s-9")
	afterGoalScope = func() {
		_, err := g.d.Exec(`UPDATE terminal_sessions SET claude_session_id = 's-9' WHERE id = ?`, in)
		require.NoError(t, err)
	}
	t.Cleanup(func() { afterGoalScope = nil })
	require.NoError(t, g.call(g.chat, fmt.Sprint(in)))
	assert.Equal(t, []string{"s-1"}, g.read)
}

// TestGoalScope_GetAgentSessionDeletingRows: a row being deleted is never in
// the goal's tree, yet still owns its uuid's analytics events, which the
// report reads. So a deleting out-of-tree row sharing a live in-tree row's
// uuid refuses the read (fail closed), and so do a uuid on deleting rows
// only and a deleting row named by id.
func TestGoalScope_GetAgentSessionDeletingRows(t *testing.T) {
	g := newGoalReadFx(t)
	deleting := func(id int64) {
		_, err := g.d.Exec(`UPDATE terminal_sessions SET delete_requested_at = '2026-12-14T00:00:00Z' WHERE id = ?`, id)
		require.NoError(t, err)
	}
	live := g.session(t, g.goal, "s-4")
	deleting(g.session(t, g.other, "s-4"))
	var ve *tools.ValidationError
	require.ErrorAs(t, g.call(g.chat, "s-4"), &ve)
	assert.Equal(t, "session s-4 is not in this goal's sessions", ve.Msg, "the deleting row out of the tree still owns s-4's events")
	require.ErrorAs(t, g.call(g.chat, fmt.Sprint(live)), &ve)
	assert.Equal(t, fmt.Sprintf("session #%d is not in this goal's sessions", live), ve.Msg, "by the live row's id too")
	gone := g.session(t, g.goal, "s-5")
	deleting(gone)
	require.ErrorAs(t, g.call(g.chat, "s-5"), &ve)
	assert.Equal(t, "session s-5 is not in this goal's sessions", ve.Msg, "the deleting row in the tree does not count")
	require.ErrorAs(t, g.call(g.chat, fmt.Sprint(gone)), &ve)
	assert.Equal(t, fmt.Sprintf("session #%d is not in this goal's sessions", gone), ve.Msg)
	assert.Empty(t, g.read)
}

// TestGoalScope_GetAgentSessionNoGoal: a watchman binding with a workbench but
// no goal (its context is not a goal's) reads nothing.
func TestGoalScope_GetAgentSessionNoGoal(t *testing.T) {
	g := newGoalReadFx(t)
	g.session(t, g.goal, "s-1")
	b := g.chat
	b.ContextType = ""
	b.ContextID = ""
	var ve *tools.ValidationError
	require.ErrorAs(t, g.call(b, "s-1"), &ve)
	assert.Equal(t, "this chat has no project", ve.Msg)
	assert.Empty(t, g.read)
}
