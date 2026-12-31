package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// seedWorkbenchesUpTo creates workbenches until one has id want, and returns it.
func seedWorkbenchesUpTo(t *testing.T, d *db.DB, want int64) int64 {
	t.Helper()
	for {
		id := seedWorkbench(t, d, fmt.Sprintf("bench %d", want))
		if id >= want {
			require.Equal(t, want, id)
			return id
		}
	}
}

// seedChatAutomation indexes an automation of workbench wb (0 = personal).
func seedChatAutomation(t *testing.T, d *db.DB, slug string, wb int64) int64 {
	t.Helper()
	scope := "personal"
	if wb != 0 {
		scope = "workbench"
	}
	id, err := d.UpsertAutomationIndex(db.Automation{
		Slug: slug, Scope: scope, ProjectID: wb, Path: "/acme/automations/" + slug + ".md", Name: "Acme " + slug,
		TriggerKind: "manual", TriggerSpec: `{"manual":true}`, MissedPolicy: "run_once",
		Concurrency: 1, BudgetTokens: 50000, BudgetMinutes: 5, PauseTimeoutHours: 72,
		PermissionsJSON: `[]`, OutputsJSON: `[]`, RecipeText: "---\nname: x\n---\n", ContentHash: "c", ApprovalHash: "h",
	})
	require.NoError(t, err)
	return id
}

// seedChatAsk files an open question ask of workbench wb, as a session does.
func seedChatAsk(t *testing.T, d *db.DB, wb int64) int64 {
	t.Helper()
	var id int64
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		var err error
		id, _, err = d.InsertOwnerAsk(tx, db.OwnerAsk{WorkbenchID: wb, Kind: "question", Title: "Which store?",
			Payload: `{"focus":[],"questions":[{"id":"1","question":"Where?","options":[{"label":"SQLite"},{"label":"Files"}]}],"checklist":[]}`})
		return err
	}))
	return id
}

func resolveChat(t *testing.T, d *db.DB, contextType, contextID string, hint int64) int64 {
	t.Helper()
	id, err := ResolveChatWorkbench(context.Background(), d, contextType, contextID, hint)
	require.NoError(t, err, "%s %s", contextType, contextID)
	return id
}

// Spec 2026-12-03 §1: a chat's workbench comes from its context — the
// target's, the automation's (0 = personal), the ask's, the Reviewer's — and
// every other chat has none. A row that no longer exists, or an id that does
// not parse, is no workbench and no error.
func TestChatWorkbench_ResolvesTargetAutomationAndAsk(t *testing.T) {
	d := openDB(t)
	wb := seedWorkbenchesUpTo(t, d, 3)
	target := db.SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "Acme feature")
	personal, err := d.CreateTarget(db.Target{Text: "Personal task", Level: "day", Status: "todo",
		Priority: "medium", Ownership: "mine", SourceType: "manual"})
	require.NoError(t, err)
	benchAuto := seedChatAutomation(t, d, "bench", wb)
	personalAuto := seedChatAutomation(t, d, "mine", 0)
	ask := seedChatAsk(t, d, wb)
	askKey := fmt.Sprintf("%d:%d", wb, ask)

	for _, c := range []struct {
		contextType, contextID string
		want                   int64
	}{
		{"target", strconv.FormatInt(target, 10), 3},
		{"automation", strconv.FormatInt(benchAuto, 10), 3},
		{db.SpecReviewThreadContextType, askKey + ":q1", 3},
		{"owner_ask_explain", askKey + ":q2", 3},
		{"owner_ask_explain", askKey, 3}, // the 0.29.5 whole-ask key
		{"review_reviewer", "3:feature/acme", 3},
		{"review_reviewer", "3:f2:feature/acme", 3},
		// None: main, the other chats, personal rows, gone rows, garbage.
		{"", "", 0},
		{"idea", "5", 0},
		{"inbox_tuning", "inbox", 0},
		{"target", strconv.FormatInt(personal, 10), 0},
		{"automation", strconv.FormatInt(personalAuto, 10), 0},
		{"target", "9999", 0},
		{"automation", "9999", 0},
		{db.SpecReviewThreadContextType, "3:9999:q1", 0},
		{"review_reviewer", "99:main", 0},
		{"target", "acme", 0},
		{"owner_ask_explain", "3", 0},
	} {
		assert.Equal(t, c.want, resolveChat(t, d, c.contextType, c.contextID, 0), "%s %q", c.contextType, c.contextID)
	}
}

// The "New automation" chat names its workbench only through the hint: one
// that exists binds, one that does not is none; a chat with its own context
// ignores the hint.
func TestChatWorkbench_NewAutomationHint(t *testing.T) {
	d := openDB(t)
	wb := seedWorkbenchesUpTo(t, d, 3)
	assert.Equal(t, wb, resolveChat(t, d, "", "", 3))
	assert.Equal(t, wb, resolveChat(t, d, "automation_draft", "draft-1-wb3", 3))
	assert.Equal(t, int64(0), resolveChat(t, d, "", "", 99))
	assert.Equal(t, int64(0), resolveChat(t, d, "idea", "5", 3), "a context of its own wins over the hint")
}

// A chat's workbench is re-read on every call (Binding.WorkbenchIDFunc): once
// its target's workbench is deleted the binding has none — the workbench
// tools then need workbench_id — and the chat's other tools keep working
// instead of answering "no longer exists".
func TestChatBinding_DeletedWorkbenchFallsBack(t *testing.T) {
	d := openDB(t)
	wb := seedWorkbenchesUpTo(t, d, 3)
	target := db.SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "Acme feature")
	reg := workbenchRegistry(t, d)
	b := Binding{Surface: "target", ConversationID: 7, ContextType: "target", ContextID: strconv.FormatInt(target, 10),
		WorkbenchIDFunc: func() (int64, error) {
			return ResolveChatWorkbench(context.Background(), d, "target", strconv.FormatInt(target, 10), 0)
		}}
	assert.Equal(t, wb, liveWorkbenchID(t, b))
	_, err := reg.CallRead(context.Background(), "workbench_board", json.RawMessage(`{}`), b)
	require.NoError(t, err, "a bound chat reads its board without naming it")

	require.NoError(t, d.DeleteWorkbench(wb))
	assert.Equal(t, int64(0), liveWorkbenchID(t, b), "the binding falls back to no workbench")
	_, err = reg.CallRead(context.Background(), "list_targets", json.RawMessage(`{}`), b)
	require.NoError(t, err, "the chat's other tools keep working")
	_, err = reg.CallRead(context.Background(), "workbench_board", json.RawMessage(`{}`), b)
	assert.Equal(t, "name the workbench: call list_workbenches and pass its id as workbench_id", refusal(t, err))
	listed, err := reg.ListFor(b)
	require.NoError(t, err, "a deleted workbench is no read error")
	assert.NotEmpty(t, listed, "the tool list is still served")
}

// A chat bound to workbench A reads targets as A's own session (owner
// decision, ask #2118): list_targets and get_target see A's targets only —
// another workbench's and a personal target read "no target with id N", as
// in A's session — and an unbound chat keeps the non-session scope.
func TestChatBinding_TargetReadsSeeOnlyTheBoundWorkbench(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	ctx := context.Background()
	list := func(b Binding) string {
		t.Helper()
		out, err := reg.CallRead(ctx, "list_targets", json.RawMessage(`{}`), b)
		require.NoError(t, err)
		listed, err := json.Marshal(out)
		require.NoError(t, err)
		return string(listed)
	}
	get := func(b Binding, id int64) error {
		_, err := reg.CallRead(ctx, "get_target", json.RawMessage(fmt.Sprintf(`{"id":%d}`, id)), b)
		return err
	}

	bound := chatBinding("target", fx.a)
	inA := list(bound)
	assert.Contains(t, inA, "Alpha feature")
	assert.NotContains(t, inA, "Beta feature")
	assert.NotContains(t, inA, "Personal task")
	require.NoError(t, get(bound, fx.aTarget), "its own workbench's target")
	assert.EqualError(t, get(bound, fx.bTarget), fmt.Sprintf("no target with id %d", fx.bTarget))
	assert.EqualError(t, get(bound, fx.plain), fmt.Sprintf("no target with id %d", fx.plain))
	board, err := reg.CallRead(ctx, "workbench_board", json.RawMessage(`{}`), bound)
	require.NoError(t, err, "the bound chat reads its workbench's board")
	shown, err := json.Marshal(board)
	require.NoError(t, err)
	assert.Contains(t, string(shown), "Alpha feature")

	unbound := chatBinding("main", 0)
	plain := list(unbound)
	assert.Contains(t, plain, "Personal task")
	assert.NotContains(t, plain, "Alpha feature")
	assert.EqualError(t, get(unbound, fx.aTarget), fmt.Sprintf("no target with id %d", fx.aTarget))
	require.NoError(t, get(unbound, fx.plain))
}

// The binding is re-resolved per call: a target chat follows its target when
// a merge moves it to another workbench (targets.project_id rewritten), and
// a resolver error fails the read instead of widening it.
func TestChatBinding_TargetReadsFollowTheResolverAndFailClosed(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	ctx := context.Background()
	b := Binding{Surface: "target", ConversationID: 7, ContextType: "target", ContextID: strconv.FormatInt(fx.aTarget, 10),
		WorkbenchIDFunc: func() (int64, error) {
			return ResolveChatWorkbench(ctx, fx.d, "target", strconv.FormatInt(fx.aTarget, 10), 0)
		}}
	read := func(id int64) error {
		_, err := reg.CallRead(ctx, "get_target", json.RawMessage(fmt.Sprintf(`{"id":%d}`, id)), b)
		return err
	}
	require.NoError(t, read(fx.aTarget))
	require.Error(t, read(fx.bTarget))
	_, err := fx.d.Exec(`UPDATE targets SET project_id = ? WHERE id = ?`, fx.b, fx.aTarget) // the merge's re-key
	require.NoError(t, err)
	require.NoError(t, read(fx.bTarget), "bound to the target's new workbench")

	readErr := errors.New("database is locked")
	b.WorkbenchIDFunc = func() (int64, error) { return 0, readErr }
	_, err = reg.CallRead(ctx, "list_targets", json.RawMessage(`{}`), b)
	require.ErrorIs(t, err, readErr)
	require.ErrorIs(t, read(fx.plain), readErr, "never the unbound scope")
}

// liveWorkbenchID is the workbench b binds one call to.
func liveWorkbenchID(t *testing.T, b Binding) int64 {
	t.Helper()
	live, err := b.live()
	require.NoError(t, err)
	return live.WorkbenchID
}

// A bound chat whose workbench cannot be read fails the call — read or
// write — instead of running unbound, where it could name another
// workbench: no row is written.
func TestChatBinding_ResolveErrorFailsClosed(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	ctx := context.Background()
	readErr := errors.New("database is locked")
	b := Binding{Surface: "target", ConversationID: 7, ContextType: "target", ContextID: strconv.FormatInt(fx.aTarget, 10),
		WorkbenchIDFunc: func() (int64, error) { return 0, readErr }}

	_, err := reg.Propose(ctx, "update_target", json.RawMessage(fmt.Sprintf(
		`{"target_id":%d,"status":"in_progress","reason":"r","workbench_id":%d}`, fx.bTarget, fx.b)), b)
	require.ErrorIs(t, err, readErr)
	assert.Equal(t, 0, countActions(t, fx.d), "nothing recorded")
	_, err = reg.CallRead(ctx, "workbench_board", json.RawMessage(fmt.Sprintf(`{"workbench_id":%d}`, fx.b)), b)
	require.ErrorIs(t, err, readErr)
	require.ErrorIs(t, reg.WorkbenchAlive(ctx, b), readErr)
	listed, err := reg.ListFor(b)
	require.ErrorIs(t, err, readErr, "the read error reaches the caller to log")
	assert.NotEmpty(t, listed, "the tool list is still served; each call fails")
}

// TestListFor_FailedWorkbenchRead pins the list a chat gets when its
// workbench cannot be read: a workbench tool with no workbench_id argument is
// gone from it, one that takes the argument stays.
func TestListFor_FailedWorkbenchRead(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := New(fx.d)
	require.NoError(t, reg.Register(NeedsWorkbench(&Tool{Name: "session_work", Description: "d", InputSchema: &jsonschema.Schema{Type: "object"},
		Access: AccessRead, Surfaces: []string{SurfaceWatchman},
		Execute: func(context.Context, *db.DB, Call) (any, error) { return nil, nil }})))
	board := NewWorkbenchBoard()
	board.Surfaces = []string{SurfaceWatchman}
	require.NoError(t, reg.Register(board))
	names := func(b Binding) (out []string, err error) {
		list, err := reg.ListFor(b)
		for _, tl := range list {
			out = append(out, tl.Name)
		}
		return out, err
	}

	got, err := names(Binding{Surface: SurfaceWatchman, WorkbenchID: fx.a})
	require.NoError(t, err)
	assert.Equal(t, []string{"session_work", "workbench_board"}, got)
	readErr := errors.New("database is locked")
	got, err = names(Binding{Surface: SurfaceWatchman, WorkbenchID: fx.a, WorkbenchIDFunc: func() (int64, error) { return 0, readErr }})
	require.ErrorIs(t, err, readErr)
	assert.Equal(t, []string{"workbench_board"}, got)
}

// The model is told what a chat sees (ask #2118): list_targets and
// search_knowledge name the bound chat's workbench scope, and an unbound
// chat asking for workbench files is told it is bound to none.
func TestChatBinding_ReadDescriptionsNameTheBoundChat(t *testing.T) {
	for _, tc := range []struct{ tool *Tool }{{NewListTargets()}, {NewSearchKnowledge()}} {
		assert.Contains(t, tc.tool.Description, "a chat bound to a workbench", tc.tool.Name)
	}
	schema, err := json.Marshal(NewSearchKnowledge().InputSchema)
	require.NoError(t, err)
	for _, param := range []string{"sources", "workbench_scope"} {
		text, err := json.Marshal(NewSearchKnowledge().InputSchema.Properties[param])
		require.NoError(t, err)
		assert.Contains(t, string(text), "a chat bound to a workbench", param)
		assert.Contains(t, string(text), "its automations", param)
	}
	assert.NotContains(t, string(schema), "only in a workbench session or a chat bound to a workbench",
		"no exclusive list of callers")

	d := openDB(t)
	reg := New(d)
	require.NoError(t, reg.Register(NewSearchKnowledge()))
	var ve *ValidationError
	args := json.RawMessage(`{"queries":["x"],"sources":["project_doc"]}`)
	_, err = reg.CallRead(context.Background(), "search_knowledge", args, Binding{Surface: "main", ConversationID: 3})
	require.ErrorAs(t, err, &ve)
	assert.Contains(t, ve.Msg, "this chat is bound to no workbench")
	// A plain MCP client or a personal automation is told the rule, not that
	// it is a chat.
	for _, b := range []Binding{{}, {Surface: AutomationSurface, ContextType: "automation_run", ContextID: "4"}} {
		_, err = reg.CallRead(context.Background(), "search_knowledge", args, b)
		require.ErrorAs(t, err, &ve, "%+v", b)
		assert.Equal(t, "project_doc is searchable only by a caller tied to that workbench (its sessions, a chat bound to it, its automations)",
			ve.Msg, "%+v", b)
	}
}
