package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"testing"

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

// A chat's workbench is the workbench tools' alone: in a chat bound to a
// workbench, list_targets and get_target keep the non-session scope (PROJ-01:
// a workbench target reaches only its workbench's own session), while
// workbench_board reads the bound board.
func TestChatBinding_OtherToolsKeepTheUnboundScope(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	ctx := context.Background()
	b := chatBinding("target", fx.a)
	out, err := reg.CallRead(ctx, "list_targets", json.RawMessage(`{}`), b)
	require.NoError(t, err)
	listed, err := json.Marshal(out)
	require.NoError(t, err)
	assert.Contains(t, string(listed), "Personal task")
	assert.NotContains(t, string(listed), "Alpha feature")
	_, err = reg.CallRead(ctx, "get_target", json.RawMessage(fmt.Sprintf(`{"id":%d}`, fx.aTarget)), b)
	assert.ErrorContains(t, err, fmt.Sprintf("no target with id %d", fx.aTarget))
	board, err := reg.CallRead(ctx, "workbench_board", json.RawMessage(`{}`), b)
	require.NoError(t, err)
	shown, err := json.Marshal(board)
	require.NoError(t, err)
	assert.Contains(t, string(shown), "Alpha feature")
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
