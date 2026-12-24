package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/workbenchfiles"
	"watchtower/internal/workbenchfolders"
)

// seedWorkbench creates a project bound to a fresh temp folder and returns its id.
func seedWorkbench(t *testing.T, d *db.DB, name string) int64 {
	t.Helper()
	folder, err := db.ResolveWorkbenchFolder(t.TempDir(), nil)
	require.NoError(t, err)
	id, err := d.CreateWorkbench(name, folder)
	require.NoError(t, err)
	return id
}

// newWorkbenchEchoTool is a write tool on the given surfaces that records every
// Execute call, so a test can see whether and with which binding it ran.
func newWorkbenchEchoTool(t *testing.T, external bool, surfaces []string, executed *[]Call) *Tool {
	t.Helper()
	schema, err := jsonschema.For[echoArgs](nil)
	require.NoError(t, err)
	return &Tool{
		Name: "pecho", Description: "test tool", InputSchema: schema,
		Access: AccessWrite, External: external, Surfaces: surfaces,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute: func(_ context.Context, _ *db.DB, call Call) (any, error) {
			*executed = append(*executed, call)
			return map[string]any{"ok": true}, nil
		},
	}
}

func directBinding(workbenchID int64) Binding {
	return Binding{Surface: "project", WorkbenchID: workbenchID, DirectApply: true}
}

const pechoArgs = `{"text":"hi","reason":"r"}`

// DEV-06: DirectApply never runs an External tool — not even once, not as a
// pending proposal: the call is refused before any row is written.
func TestDev06_ExternalToolRefusedUnderDirectApply(t *testing.T) {
	d := openDB(t)
	pid := seedWorkbench(t, d, "acme")
	var executed []Call
	reg := New(d)
	require.NoError(t, reg.Register(newWorkbenchEchoTool(t, true, []string{"project"}, &executed)))

	_, err := reg.Propose(context.Background(), "pecho", json.RawMessage(pechoArgs), directBinding(pid))
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Contains(t, verr.Msg, "never runs in a direct-apply session")
	assert.Empty(t, executed, "an External tool must never execute under DirectApply")
	rows, err := d.ListAgentActions(db.AgentActionFilter{})
	require.NoError(t, err)
	assert.Empty(t, rows, "a refused direct-apply call writes no row")
}

// DirectApply applies a non-External tool inline with a full audit row, for
// this call only: the owner's stored trust stays "ask".
func TestDirectApply_AppliesInlineWithAuditRow(t *testing.T) {
	d := openDB(t)
	pid := seedWorkbench(t, d, "acme")
	var executed []Call
	reg := New(d)
	require.NoError(t, reg.Register(newWorkbenchEchoTool(t, false, []string{"project"}, &executed)))

	rc, err := reg.Propose(context.Background(), "pecho", json.RawMessage(pechoArgs), directBinding(pid))
	require.NoError(t, err)
	assert.Equal(t, "applied", rc.Status)
	require.Len(t, executed, 1)
	assert.Equal(t, pid, executed[0].Binding.WorkbenchID, "Execute sees the bound project")

	row, err := d.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "applied", row.Status)
	assert.Equal(t, "execute", row.TrustAtCreate)
	assert.Equal(t, "project", row.ContextType)
	assert.Equal(t, strconv.FormatInt(pid, 10), row.ContextID)
	assert.Equal(t, "r", row.Reason)

	trust, err := reg.Trust("pecho", "project")
	require.NoError(t, err)
	assert.Equal(t, TrustAsk, trust, "DirectApply is not global trust")
}

// A tool that does not name the project surface (or names none, which means
// "every surface") never inherits direct apply.
func TestDirectApply_RefusesToolNotOnTheSurface(t *testing.T) {
	d := openDB(t)
	pid := seedWorkbench(t, d, "acme")
	for _, surfaces := range [][]string{nil, {"main"}} {
		var executed []Call
		reg := New(d)
		require.NoError(t, reg.Register(newWorkbenchEchoTool(t, false, surfaces, &executed)))
		_, err := reg.Propose(context.Background(), "pecho", json.RawMessage(pechoArgs), directBinding(pid))
		var verr *ValidationError
		require.ErrorAs(t, err, &verr, "surfaces %v", surfaces)
		assert.Empty(t, executed)
	}
}

// Review Focus #5: once the bound project is deleted, every call — write or
// read, project tool or not — answers "project N no longer exists".
func TestProjectBinding_DeletedProjectAnswersNoLongerExists(t *testing.T) {
	d := openDB(t)
	pid := seedWorkbench(t, d, "acme")
	var executed, reads []Call
	reg := New(d)
	require.NoError(t, reg.Register(newWorkbenchEchoTool(t, false, []string{"project"}, &executed)))
	require.NoError(t, reg.Register(newPeekTool(t, &reads)))
	require.NoError(t, d.DeleteWorkbench(pid))
	want := "workbench " + strconv.FormatInt(pid, 10) + " no longer exists"

	_, err := reg.Propose(context.Background(), "pecho", json.RawMessage(pechoArgs), directBinding(pid))
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Equal(t, want, verr.Msg)

	_, err = reg.CallRead(context.Background(), "peek", json.RawMessage(`{"query":"x"}`), directBinding(pid))
	require.ErrorAs(t, err, &verr)
	assert.Equal(t, want, verr.Msg)
	assert.Empty(t, executed)
	assert.Empty(t, reads)
}

// CallRead hands the binding to Execute.
func TestCallRead_PassesBindingToExecute(t *testing.T) {
	d := openDB(t)
	pid := seedWorkbench(t, d, "acme")
	var reads []Call
	reg := New(d)
	require.NoError(t, reg.Register(newPeekTool(t, &reads)))

	_, err := reg.CallRead(context.Background(), "peek", json.RawMessage(`{"query":"x"}`), Binding{Surface: "project", WorkbenchID: pid})
	require.NoError(t, err)
	require.Len(t, reads, 1)
	assert.Equal(t, pid, reads[0].Binding.WorkbenchID)
}

// Scope runs in Propose (a refusal writes no row) and again in Apply against
// the binding rebuilt from the row: an approved project proposal whose
// project was deleted meanwhile fails instead of executing.
func TestScope_RunsInProposeAndAgainInApply(t *testing.T) {
	d := openDB(t)
	pid := seedWorkbench(t, d, "acme")
	var executed []Call
	tool := newWorkbenchEchoTool(t, false, []string{"project"}, &executed)
	var scoped []Binding
	tool.Scope = func(_ context.Context, _ *db.DB, raw json.RawMessage, b Binding) error {
		scoped = append(scoped, b)
		if string(raw) == `{"text":"bad","reason":"r"}` {
			return &ValidationError{Msg: "out of scope"}
		}
		return nil
	}
	reg := New(d)
	require.NoError(t, reg.Register(tool))
	bound := Binding{Surface: "project", WorkbenchID: pid} // ask trust: stays pending

	_, err := reg.Propose(context.Background(), "pecho", json.RawMessage(`{"text":"bad","reason":"r"}`), bound)
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
	rows, _ := d.ListAgentActions(db.AgentActionFilter{})
	assert.Empty(t, rows, "a Scope refusal writes no row")

	rc, err := reg.Propose(context.Background(), "pecho", json.RawMessage(pechoArgs), bound)
	require.NoError(t, err)
	require.Equal(t, "pending", rc.Status)
	ok, err := d.TransitionAgentAction(rc.ActionID, []string{"pending"}, "approved", "", "")
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, d.DeleteWorkbench(pid))

	row, err := reg.Apply(context.Background(), rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "failed", row.Status)
	assert.Contains(t, row.Error, "no longer exists")
	assert.Empty(t, executed, "a de-scoped row never executes")
	require.Len(t, scoped, 2, "Scope ran for both proposals, never again once the project was gone")
	assert.Equal(t, pid, scoped[1].WorkbenchID)
}

// chatBinding is a chat's binding, bound to workbench wb (0 = none).
func chatBinding(surface string, wb int64) Binding {
	return Binding{Surface: surface, ConversationID: 7, TurnID: "turn-1", WorkbenchID: wb}
}

// Spec 2026-12-03 §1 (asks #2068, #2078): a chat with no workbench is offered
// the workbench tools that take workbench_id (their schema carries it) and
// list_workbenches, and never one that acts for a terminal session; a bound
// chat is offered the same set.
func TestListFor_UnboundChatOffersWorkbenchToolsWithArg(t *testing.T) {
	d := openDB(t)
	reg := workbenchRegistry(t, d)
	require.NoError(t, reg.Register(NewListWorkbenches()))
	names := func(b Binding) map[string]*Tool {
		out := map[string]*Tool{}
		for _, tl := range listFor(t, reg, b) {
			out[tl.Name] = tl
		}
		return out
	}
	unbound := names(chatBinding("main", 0))
	require.Contains(t, unbound, "update_target")
	assert.Contains(t, unbound["update_target"].InputSchema.Properties, "workbench_id")
	assert.NotContains(t, unbound["update_target"].InputSchema.Required, "workbench_id", "bound chats leave it out")
	assert.Contains(t, unbound, ListWorkbenchesTool)
	for _, session := range []string{"finish_session", "start_session", "send_to_session", "set_session_target",
		"annotate_changes", "answer_review_question", "record_decision"} {
		assert.NotContains(t, unbound, session, "%s acts for a terminal session", session)
	}
	wb := seedWorkbench(t, d, "acme")
	assert.Equal(t, len(unbound), len(names(chatBinding("main", wb))))

	// A workbench tool that cannot take the argument is offered only where a
	// workbench is bound.
	bare := newWorkbenchEchoTool(t, false, append([]string{WorkbenchSurface}, AllChatSurfaces()...), nil)
	bare.needsWorkbench = true
	require.NoError(t, reg.Register(bare))
	assert.NotContains(t, names(chatBinding("main", 0)), bare.Name)
	assert.Contains(t, names(chatBinding("main", wb)), bare.Name)
	assert.Contains(t, names(Binding{Surface: WorkbenchSurface, WorkbenchID: wb}), bare.Name)
}

// An unbound chat's workbench tool must name its workbench, which must exist;
// the proposal's stored args carry the resolved id, the row keeps the chat's
// own context, and nothing is applied on propose.
func TestWorkbenchTool_UnboundChatScopesWorkbenchID(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	ctx := context.Background()
	b := chatBinding("main", 0)
	args := func(extra string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"target_id":%d,"status":"in_progress","reason":"started"%s}`, fx.aTarget, extra))
	}

	_, err := reg.Propose(ctx, "update_target", args(""), b)
	assert.Equal(t, "name the workbench: call list_workbenches and pass its id as workbench_id", refusal(t, err))
	_, err = reg.Propose(ctx, "update_target", args(`,"workbench_id":9`), b)
	assert.Equal(t, "workbench 9 no longer exists", refusal(t, err))
	_, err = reg.Propose(ctx, "update_target", args(fmt.Sprintf(`,"workbench_id":%d`, fx.b)), b)
	assert.ErrorIs(t, err, db.ErrNotInWorkbench, "the target is scoped to the named workbench")
	assert.Equal(t, 0, countActions(t, fx.d), "a refused call writes no row")

	rc, err := reg.Propose(ctx, "update_target", args(fmt.Sprintf(`,"workbench_id":%d`, fx.a)), b)
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status, "a chat's workbench write is a proposal (never DirectApply)")
	row, err := fx.d.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	var stored map[string]any
	require.NoError(t, json.Unmarshal([]byte(row.ArgsJSON), &stored))
	assert.EqualValues(t, fx.a, stored["workbench_id"])
	assert.Equal(t, "main", row.Surface)
	assert.Empty(t, row.ContextType, "the row keeps the chat's context, not the workbench's")
	got, err := fx.d.GetTargetByID(int(fx.aTarget))
	require.NoError(t, err)
	assert.Equal(t, "todo", got.Status, "nothing applied on propose")

	// Approved and applied, it acts in the pinned workbench.
	ok, err := reg.Approve(ctx, rc.ActionID, nil)
	require.NoError(t, err)
	require.True(t, ok)
	applied, err := reg.Apply(ctx, rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "applied", applied.Status, applied.Error)
	got, err = fx.d.GetTargetByID(int(fx.aTarget))
	require.NoError(t, err)
	assert.Equal(t, "in_progress", got.Status)
}

// A bound chat may leave workbench_id out or name its own workbench; another
// workbench is refused, with no row.
func TestWorkbenchTool_BoundChatRejectsOtherWorkbench(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	ctx := context.Background()
	b := chatBinding("target", fx.a)
	propose := func(extra string) (Receipt, error) {
		return reg.Propose(ctx, "update_target", json.RawMessage(fmt.Sprintf(
			`{"target_id":%d,"status":"in_progress","reason":"started"%s}`, fx.aTarget, extra)), b)
	}
	_, err := propose(fmt.Sprintf(`,"workbench_id":%d`, fx.b))
	assert.Equal(t, fmt.Sprintf("this chat works on workbench %d: leave workbench_id out or pass %d", fx.a, fx.a), refusal(t, err))
	assert.Equal(t, 0, countActions(t, fx.d))

	for _, extra := range []string{"", fmt.Sprintf(`,"workbench_id":%d`, fx.a)} {
		rc, err := propose(extra)
		require.NoError(t, err, extra)
		assert.Equal(t, "pending", rc.Status)
		row, err := fx.d.GetAgentAction(rc.ActionID)
		require.NoError(t, err)
		assert.Contains(t, row.ArgsJSON, fmt.Sprintf(`"workbench_id":%d`, fx.a), "the bound workbench is pinned")
	}
	// A workbench session keeps its own wording and its row's context.
	_, err = reg.Propose(ctx, "update_target", json.RawMessage(fmt.Sprintf(
		`{"target_id":%d,"status":"in_progress","reason":"r","workbench_id":%d}`, fx.aTarget, fx.b)), directBinding(fx.a))
	assert.Contains(t, refusal(t, err), "this session works on workbench")
}

// The pinned workbench is checked again at Apply: a proposal approved before
// its workbench was deleted fails with "workbench N no longer exists" and
// nothing executes.
func TestWorkbenchTool_ApplyRechecksWorkbench(t *testing.T) {
	d := openDB(t)
	wb := seedWorkbenchesUpTo(t, d, 9)
	target := db.SeedTestWorkbenchTarget(t, d, wb, sql.NullInt64{}, "Acme feature")
	reg := workbenchRegistry(t, d)
	ctx := context.Background()
	rc, err := reg.Propose(ctx, "update_target", json.RawMessage(fmt.Sprintf(
		`{"target_id":%d,"status":"in_progress","reason":"started","workbench_id":9}`, target)), chatBinding("main", 0))
	require.NoError(t, err)
	ok, err := reg.Approve(ctx, rc.ActionID, nil)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, d.DeleteWorkbench(wb))
	applied, err := reg.Apply(ctx, rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "failed", applied.Status)
	assert.Equal(t, "workbench 9 no longer exists", applied.Error)
}

// A workbench write takes a trust level on every chat it is on, never on the
// workbench surface (DEV-06): the owner can set update_target to execute on
// main.
func TestTrustSurfaces_WorkbenchToolsOnChatSurfaces(t *testing.T) {
	d := openDB(t)
	reg := workbenchRegistry(t, d)
	ut, ok := reg.Get("update_target")
	require.True(t, ok)
	assert.Equal(t, []string{"main", "target", "automation_editor", "inbox_tuning"}, TrustSurfaces(ut))
	assert.NotContains(t, TrustSurfaces(ut), WorkbenchSurface)
	require.NoError(t, reg.SetTrust("update_target", "main", TrustExecute))
	assert.Error(t, reg.SetTrust("update_target", WorkbenchSurface, TrustExecute))
	for _, session := range []string{"finish_session", "start_session"} {
		st, ok := reg.Get(session)
		require.True(t, ok)
		assert.Empty(t, TrustSurfaces(st), "%s is on the workbench surface only", session)
	}

	// Executed under that trust, a chat's update_target still runs through
	// the registry's scope: inline, in the named workbench, one audited row.
	fx := newWorkbenchFixture(t)
	reg = workbenchRegistry(t, fx.d)
	require.NoError(t, reg.SetTrust("update_target", "main", TrustExecute))
	rc, err := reg.Propose(context.Background(), "update_target", json.RawMessage(fmt.Sprintf(
		`{"target_id":%d,"status":"in_progress","reason":"started","workbench_id":%d}`, fx.aTarget, fx.a)), chatBinding("main", 0))
	require.NoError(t, err)
	assert.Equal(t, "applied", rc.Status)
}

// get_ask from a chat returns the answer without delivering it: delivery is
// the asking session's receipt (DEV-06 rule 2), and a workbench session's
// read still delivers.
func TestGetAsk_ChatReadDoesNotDeliver(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	id := askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAsk))
	answerAsk(t, fx.d, id, `{"answers":[{"id":"1","labels":["SQLite"]}]}`)
	args := json.RawMessage(fmt.Sprintf(`{"ask_id":%d}`, id))
	_, err := reg.CallRead(context.Background(), "get_ask", args, chatBinding("main", fx.a))
	require.NoError(t, err)
	assert.Equal(t, "answered", storedAsk(t, fx.d, fx.a, id).Status, "a chat's read is no delivery")
	_, err = reg.CallRead(context.Background(), "get_ask", args, directBinding(fx.a))
	require.NoError(t, err)
	assert.Equal(t, "delivered", storedAsk(t, fx.d, fx.a, id).Status)
}

// get_review from a chat returns the round without delivering it: the round
// keeps waiting for the session it was sent to, and that session's read
// delivers it.
func TestGetReview_ChatReadLeavesRoundWaiting(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	rid := seedSentReviewRound(t, fx.d, fx.a, "a.go", 10, 12, "x := 1", "rename x")
	args := json.RawMessage(fmt.Sprintf(`{"round_id":%d}`, rid))
	_, err := reg.CallRead(context.Background(), "get_review", args, chatBinding("main", fx.a))
	require.NoError(t, err)
	r, err := fx.d.GetReviewRound(fx.a, rid)
	require.NoError(t, err)
	assert.Equal(t, "sent", r.Status, "a chat's read is no delivery")
	_, err = reg.CallRead(context.Background(), "get_review", args, directBinding(fx.a))
	require.NoError(t, err)
	r, err = fx.d.GetReviewRound(fx.a, rid)
	require.NoError(t, err)
	assert.Equal(t, "delivered", r.Status)
}

// A chat is no terminal session even when its process inherited
// WATCHTOWER_TERMINAL_SESSION_ID: its ask is session-less, at Propose and at
// Apply alike; a workbench session's ask with the same env is bound.
func TestAskOwner_ChatIgnoresTerminalSessionEnv(t *testing.T) {
	fx := newWorkbenchFixture(t)
	session := seedTerminalSession(t, fx.d, fx.a)
	reg := askRegistry(t, fx.d, strconv.FormatInt(session, 10))
	ctx := context.Background()
	rc, err := reg.Propose(ctx, "ask_owner", json.RawMessage(strings.Replace(questionAsk, `"reason"`,
		fmt.Sprintf(`"workbench_id":%d,"reason"`, fx.a), 1)), chatBinding("main", 0))
	require.NoError(t, err)
	ok, err := reg.Approve(ctx, rc.ActionID, nil)
	require.NoError(t, err)
	require.True(t, ok)
	applied, err := reg.Apply(ctx, rc.ActionID)
	require.NoError(t, err)
	require.Equal(t, "applied", applied.Status, applied.Error)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(applied.ResultJSON), &out))
	assert.False(t, storedAsk(t, fx.d, fx.a, askID(t, out)).SessionID.Valid, "a chat's ask names no session")

	sessionAsk := storedAsk(t, fx.d, fx.a, askID(t, mustApply(t, reg, fx.a, "ask_owner", questionAskTitled("Which cache?"))))
	assert.Equal(t, session, sessionAsk.SessionID.Int64, "a workbench session's ask is bound")
}

// A chat lists the workbench tools with chat wording: no write says it is
// applied immediately or speaks of a terminal session — each says it is a
// proposal; a workbench session keeps the session wording.
func TestListFor_ChatGetsProposalWording(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := askRegistry(t, fx.d, "")
	for _, surface := range AllChatSurfaces() {
		for _, tl := range listFor(t, reg, chatBinding(surface, 0)) {
			if !tl.AcceptsWorkbenchArg {
				continue
			}
			assert.NotContains(t, tl.Description, "Applied immediately", "%s on %s", tl.Name, surface)
			assert.NotContains(t, tl.Description, "this session", "%s on %s", tl.Name, surface)
			if tl.Access == AccessWrite {
				assert.Contains(t, tl.Description, "records a proposal", "%s on %s", tl.Name, surface)
				assert.Contains(t, tl.Description, "pre-approved this tool on this surface it applies at once",
					"%s on %s: the trusted outcome too", tl.Name, surface)
			}
			schema, err := json.Marshal(tl.InputSchema)
			require.NoError(t, err)
			assert.NotContains(t, string(schema), "this session", "%s on %s: parameter text", tl.Name, surface)
			assert.Contains(t, string(schema), `"workbench_id"`, "%s on %s", tl.Name, surface)
		}
	}
	for _, tl := range listFor(t, reg, directBinding(fx.a)) {
		if tl.Name == "update_target" {
			assert.Contains(t, tl.Description, "Applied immediately.", "a session keeps its wording")
		}
	}
	got, ok := reg.Get("update_target")
	require.True(t, ok)
	assert.Contains(t, got.Description, "Applied immediately.", "the chat copy leaves the registered tool alone")
	assert.Contains(t, got.InputSchema.Properties["folder"].Description, "this session's folder")

	// The folder parameters say what an omitted folder means in a chat.
	chatTool := func(name string) *Tool {
		for _, tl := range listFor(t, reg, chatBinding("main", 0)) {
			if tl.Name == name {
				return tl
			}
		}
		t.Fatalf("%s not listed", name)
		return nil
	}
	assert.Contains(t, chatTool("update_target").InputSchema.Properties["folder"].Description,
		"omitted, the target keeps its folder")
	assert.Contains(t, chatTool("create_targets").InputSchema.Properties["items"].Items.Properties["folder"].Description,
		"omitted, a new target gets the home folder")
}

// A workbench merge closes the chat proposals it can recognise by the tool
// and surface lists workbenchfolders keeps (it cannot import this package):
// they are exactly the workbench write tools that take workbench_id and the
// chat surfaces, the rows admitProposal pins.
func TestChatPinnedTools_MatchTheMergesLists(t *testing.T) {
	var pinned []string
	for _, tl := range workbenchTools(WorkbenchDeps{Files: workbenchfiles.New(t.TempDir())}, func() string { return "" }) {
		if tl.AcceptsWorkbenchArg && tl.Access == AccessWrite {
			pinned = append(pinned, tl.Name)
		}
	}
	slices.Sort(pinned)
	assert.Equal(t, pinned, slices.Sorted(slices.Values(workbenchfolders.ChatPinnedTools)))
	assert.ElementsMatch(t, AllChatSurfaces(), workbenchfolders.ChatSurfaces)
}

// listFor is reg.ListFor for a binding whose workbench reads.
func listFor(t *testing.T, reg *Registry, b Binding) []*Tool {
	t.Helper()
	list, err := reg.ListFor(b)
	require.NoError(t, err)
	return list
}

// A settled row (failed and dismissed — a chat proposal a workbench merge
// closed) is never run again: Apply refuses it before any claim, and its
// error stays the reason it was closed for.
func TestApply_SettledRowIsNeverRetried(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	ctx := context.Background()
	rc, err := reg.Propose(ctx, "update_target", json.RawMessage(fmt.Sprintf(
		`{"target_id":%d,"status":"in_progress","reason":"r","workbench_id":%d}`, fx.aTarget, fx.a)), chatBinding("main", 0))
	require.NoError(t, err)
	const reason = "workbench 2 (tools) was merged into workbench 1 (acme); ask the chat again"
	var notify func()
	require.NoError(t, fx.d.WithTx(func(tx *sql.Tx) error {
		_, notify, err = fx.d.SettleAgentActionsTx(tx, []int64{rc.ActionID}, []string{"pending", "approved"}, reason)
		return err
	}))
	notify()
	_, err = reg.Apply(ctx, rc.ActionID)
	require.ErrorIs(t, err, ErrBadTransition)
	row, err := fx.d.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, reason, row.Error, "the close's reason survives a Retry")
}

// TestAskOnly_FilesCardDespiteExecuteTrust: an AskOnly binding (a Watchman
// check-in, #3048 D4) files a pending card where the stored trust is
// execute, and nothing runs; the same call without it runs at once.
func TestAskOnly_FilesCardDespiteExecuteTrust(t *testing.T) {
	d := openDB(t)
	var executed []Call
	reg := New(d)
	require.NoError(t, reg.Register(newWorkbenchEchoTool(t, false, []string{"main"}, &executed)))
	require.NoError(t, reg.SetTrust("pecho", "main", TrustExecute))

	b := Binding{Surface: "main", AskOnly: true}
	rc, err := reg.Propose(context.Background(), "pecho", json.RawMessage(pechoArgs), b)
	require.NoError(t, err)
	assert.Equal(t, "pending", rc.Status)
	assert.Empty(t, executed, "a card runs nothing before the owner approves")
	row, err := d.GetAgentAction(rc.ActionID)
	require.NoError(t, err)
	assert.Equal(t, "ask", row.TrustAtCreate)

	b.AskOnly = false
	rc, err = reg.Propose(context.Background(), "pecho", json.RawMessage(pechoArgs), b)
	require.NoError(t, err)
	assert.Equal(t, "applied", rc.Status)
	assert.Len(t, executed, 1)
}
