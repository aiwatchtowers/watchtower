package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/workbenchfiles"
)

// workbenchFixture is two projects side by side plus a plain (non-project)
// target, so every scope test can aim a call at the other project.
type workbenchFixture struct {
	d                       *db.DB
	a, b                    int64 // project ids; sessions are bound to a
	aTarget, bTarget, plain int64
	bSource, bComment       int64
	bImage                  int64
}

func newWorkbenchFixture(t *testing.T) workbenchFixture {
	t.Helper()
	d := openDB(t)
	fx := workbenchFixture{d: d, a: seedWorkbench(t, d, "alpha"), b: seedWorkbench(t, d, "beta")}
	var err error
	fx.aTarget = db.SeedTestWorkbenchTarget(t, d, fx.a, sql.NullInt64{}, "Alpha feature")
	fx.bTarget = db.SeedTestWorkbenchTarget(t, d, fx.b, sql.NullInt64{}, "Beta feature")
	fx.plain, err = d.CreateTarget(db.Target{Text: "Personal task", Level: "day", Status: "todo",
		Priority: "medium", Ownership: "mine", SourceType: "manual"})
	require.NoError(t, err)
	fx.bSource, err = d.AddWorkbenchSource(db.WorkbenchSource{WorkbenchID: fx.b, Kind: "link", Ref: "https://example.com/beta"})
	require.NoError(t, err)
	fx.bComment, err = d.AddWorkbenchComment(db.WorkbenchComment{WorkbenchID: fx.b,
		TargetID: sql.NullInt64{Int64: fx.bTarget, Valid: true}, Author: "owner", Body: "why?"})
	require.NoError(t, err)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		fx.bImage, err = db.AddWorkbenchTargetImageTx(tx, db.WorkbenchTargetImage{WorkbenchID: fx.b, TargetID: fx.bTarget,
			FileName: "beta.png", MIME: "image/png", Size: 3, SHA256: "beta", Path: "/store/2/beta.png"})
		return err
	}))
	return fx
}

func workbenchRegistry(t *testing.T, d *db.DB) *Registry {
	t.Helper()
	reg := New(d)
	for _, tool := range append(WorkbenchTools(WorkbenchDeps{Files: workbenchfiles.New(t.TempDir())}), NewListTargets(), NewGetTarget()) {
		require.NoError(t, reg.Register(tool))
	}
	return reg
}

// proposeIn runs a write tool the way `mcp --workbench` does: DirectApply,
// bound to workbenchID.
func proposeIn(t *testing.T, reg *Registry, workbenchID int64, name, args string) (Receipt, error) {
	t.Helper()
	return reg.Propose(context.Background(), name, json.RawMessage(args), directBinding(workbenchID))
}

func mustApply(t *testing.T, reg *Registry, workbenchID int64, name, args string) map[string]any {
	t.Helper()
	rc, err := proposeIn(t, reg, workbenchID, name, args)
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, "receipt: %+v", rc)
	out, ok := rc.Result.(map[string]any)
	require.True(t, ok, "result %T", rc.Result)
	return out
}

func countWorkbenchTargets(t *testing.T, d *db.DB, workbenchID int64) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT count(*) FROM targets WHERE project_id = ?`, workbenchID).Scan(&n))
	return n
}

func countActions(t *testing.T, d *db.DB) int {
	t.Helper()
	rows, err := d.ListAgentActions(db.AgentActionFilter{})
	require.NoError(t, err)
	return len(rows)
}

// Every workbench tool is on the project surface, never External, and scopes
// its writes. Since spec 2026-12-03 §1 (asks #2068, #2069, #2078) every one
// that does not act for the calling terminal session is on every chat too,
// taking workbench_id; the session tools stay on the project surface only.
func TestProjectTools_AllOnProjectSurfaceNeverExternal(t *testing.T) {
	sessionTools := []string{"finish_session", "record_decision", "set_session_target", "annotate_changes", "send_to_session",
		"start_session", "answer_review_question", "set_cache_folder", "claim", "post_to_channel", "read_channel",
		"workbench_guide"}
	for _, tool := range WorkbenchTools(WorkbenchDeps{}) {
		if slices.Contains(sessionTools, tool.Name) {
			assert.Equal(t, []string{"project"}, tool.Surfaces, tool.Name)
			assert.False(t, tool.AcceptsWorkbenchArg, tool.Name)
		} else {
			assert.Equal(t, append([]string{"project"}, AllChatSurfaces()...), tool.Surfaces, tool.Name)
			assert.True(t, tool.AcceptsWorkbenchArg, tool.Name)
			assert.Contains(t, tool.InputSchema.Properties, "workbench_id", tool.Name)
		}
		assert.False(t, tool.External, "%s must stay on this machine (DEV-06)", tool.Name)
		if tool.Access == AccessWrite {
			assert.NotNil(t, tool.Scope, "%s must scope its writes to the bound project", tool.Name)
		}
	}
}

func TestProjectInfo_DescribesTheBoundProject(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	mustApply(t, reg, fx.a, "update_workbench", `{"description":"A test project.","reason":"setup"}`)

	got := callReadIn(t, reg, fx.a, "workbench_info", `{}`)
	assert.Contains(t, got, `"name":"alpha"`)
	assert.Contains(t, got, `"description":"A test project."`)
	assert.Contains(t, got, `"targets_by_status":{"todo":1}`)
	assert.NotContains(t, got, `"documents"`)
	assert.NotContains(t, got, "beta", "another project's data never leaks into project_info")
}

func TestProjectInfo_BoardAlwaysFollowsTheSessionLanguage(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	// A value stored before board item #153 retired the override is ignored.
	_, err := fx.d.Exec(`UPDATE projects SET board_language = 'Russian' WHERE id = ?`, fx.a)
	require.NoError(t, err)

	got := callReadIn(t, reg, fx.a, "workbench_info", `{}`)
	assert.Contains(t, got, "Board language: follow the session language")
	assert.NotContains(t, got, "Russian")
}

// TestUpdateProject_StoresTheTrimmedDescription: the value stored is the
// trimmed text requireText validated (UpdateWorkbenchDescription trims), not
// the raw argument.
func TestUpdateProject_StoresTheTrimmedDescription(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	mustApply(t, reg, fx.a, "update_workbench", `{"description":"  A test project.\n","reason":"setup"}`)

	p, err := fx.d.GetWorkbench(fx.a)
	require.NoError(t, err)
	assert.Equal(t, "A test project.", p.Description)
}

func TestUpdateProject_RefusesBadInputWithoutWriting(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	for _, args := range []string{
		`{"reason":"nothing to change"}`,
		`{"board_language":"Russian","reason":"the override is gone"}`,
		`{"description":"  ","reason":"x"}`,
	} {
		_, err := proposeIn(t, reg, fx.a, "update_workbench", args)
		var ve *ValidationError
		assert.ErrorAs(t, err, &ve, args)
	}
	p, err := fx.d.GetWorkbench(fx.a)
	require.NoError(t, err)
	assert.Empty(t, p.Description)
}

func callReadIn(t *testing.T, reg *Registry, workbenchID int64, name, args string) string {
	t.Helper()
	data, err := reg.CallRead(context.Background(), name, json.RawMessage(args), directBinding(workbenchID))
	require.NoError(t, err)
	b, err := json.Marshal(data)
	require.NoError(t, err)
	return string(b)
}

func TestProjectBoard_ReturnsTheTree(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	mustApply(t, reg, fx.a, "create_targets", fmt.Sprintf(
		`{"items":[{"text":"Task 1","parent_id":%d}],"reason":"plan"}`, fx.aTarget))

	got := callReadIn(t, reg, fx.a, "workbench_board", `{}`)
	assert.Contains(t, got, `"text":"Alpha feature"`)
	assert.Contains(t, got, `"children":[{"id":`)
	assert.Contains(t, got, `"text":"Task 1"`)
	assert.NotContains(t, got, "Beta feature")
	assert.NotContains(t, got, `"documents"`, "attached documents are gone (spec 2026-10-03 §4)")
}

func TestProjectSources_AddAndRemove(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	out := mustApply(t, reg, fx.a, "add_workbench_source", `{"kind":"jira_project","ref":"ACME","reason":"named in README"}`)
	id := int64(out["source_id"].(float64))

	sources, err := fx.d.ListWorkbenchSources(fx.a)
	require.NoError(t, err)
	require.Len(t, sources, 1)
	assert.Equal(t, "ACME", sources[0].Ref)

	mustApply(t, reg, fx.a, "remove_workbench_source", fmt.Sprintf(`{"source_id":%d,"reason":"wrong"}`, id))
	sources, err = fx.d.ListWorkbenchSources(fx.a)
	require.NoError(t, err)
	assert.Empty(t, sources)

	_, err = proposeIn(t, reg, fx.a, "add_workbench_source", `{"kind":"wiki","ref":"x","reason":"r"}`)
	var verr *ValidationError
	require.ErrorAs(t, err, &verr)
}

// Review Focus #3: a whole plan in one call — a feature, its tasks under it by
// parent_key, a sub-step two levels down, and one more task under an existing
// target by parent_id.
func TestCreateTargets_NestedPlanInOneCall(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	out := mustApply(t, reg, fx.a, "create_targets", fmt.Sprintf(`{"items":[
		{"key":"f","text":"Feature X","intent":"spec docs/x.md"},
		{"key":"t1","text":"Task 1","intent":"plan docs/x-plan.md task 1","parent_key":"f"},
		{"text":"Task 1a","parent_key":"t1"},
		{"text":"Task 2","parent_key":"f"},
		{"text":"Follow-up","parent_id":%d}
	],"reason":"plan docs/x-plan.md"}`, fx.aTarget))

	created := out["created"].([]any)
	require.Len(t, created, 5)
	id := func(i int) int { return int(created[i].(map[string]any)["target_id"].(float64)) }
	assert.Equal(t, 6, countWorkbenchTargets(t, fx.d, fx.a))

	sub, err := fx.d.GetTargetByID(id(2))
	require.NoError(t, err)
	assert.Equal(t, int64(id(1)), sub.ParentID.Int64, "Task 1a nests under Task 1 via parent_key")
	task1, err := fx.d.GetTargetByID(id(1))
	require.NoError(t, err)
	assert.Equal(t, int64(id(0)), task1.ParentID.Int64)
	assert.Equal(t, "plan docs/x-plan.md task 1", task1.Intent)
	assert.Equal(t, fx.a, task1.WorkbenchID.Int64, "project_id comes from the binding")
	followUp, err := fx.d.GetTargetByID(id(4))
	require.NoError(t, err)
	assert.Equal(t, fx.aTarget, followUp.ParentID.Int64)

	var byAgent int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM target_status_history
		WHERE from_status IS NULL AND actor = 'agent' AND target_id IN (?, ?, ?, ?, ?)`,
		id(0), id(1), id(2), id(3), id(4)).Scan(&byAgent))
	assert.Equal(t, 5, byAgent, "create_targets records every creation as the agent's (PROJ-06)")
}

// Review Focus #3: one bad item and nothing is created — no target, no row.
func TestCreateTargets_OneBadItemCreatesNothing(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	cases := map[string]string{
		"unknown parent_key":          `{"items":[{"key":"f","text":"F"},{"text":"T","parent_key":"nope"}],"reason":"r"}`,
		"parent_key forward ref":      `{"items":[{"text":"T","parent_key":"f"},{"key":"f","text":"F"}],"reason":"r"}`,
		"empty text":                  `{"items":[{"key":"f","text":"F"},{"text":"  ","parent_key":"f"}],"reason":"r"}`,
		"duplicate key":               `{"items":[{"key":"f","text":"F"},{"key":"f","text":"G"}],"reason":"r"}`,
		"both parents":                fmt.Sprintf(`{"items":[{"key":"f","text":"F"},{"text":"T","parent_key":"f","parent_id":%d}],"reason":"r"}`, fx.aTarget),
		"parent in other project":     fmt.Sprintf(`{"items":[{"text":"F"},{"text":"T","parent_id":%d}],"reason":"r"}`, fx.bTarget),
		"parent not a project target": fmt.Sprintf(`{"items":[{"text":"F"},{"text":"T","parent_id":%d}],"reason":"r"}`, fx.plain),
		"no items":                    `{"items":[],"reason":"r"}`,
	}
	for name, args := range cases {
		_, err := proposeIn(t, reg, fx.a, "create_targets", args)
		var verr *ValidationError
		require.ErrorAs(t, err, &verr, name)
	}
	assert.Equal(t, 1, countWorkbenchTargets(t, fx.d, fx.a), "only the fixture's own target")
	assert.Equal(t, 0, countActions(t, fx.d), "a refused batch writes no audit row")
}

// A failure inside the transaction (forced by a trigger on the third insert)
// rolls the whole batch back; the audit row records the failure.
func TestCreateTargets_MidBatchFailureRollsBack(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	_, err := fx.d.Exec(`CREATE TRIGGER fail_boom BEFORE INSERT ON targets WHEN NEW.text = 'boom'
		BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	require.NoError(t, err)

	rc, err := proposeIn(t, reg, fx.a, "create_targets",
		`{"items":[{"key":"f","text":"F"},{"text":"ok","parent_key":"f"},{"text":"boom","parent_key":"f"}],"reason":"r"}`)
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "boom")
	assert.Equal(t, 1, countWorkbenchTargets(t, fx.d, fx.a), "nothing half-created")
}

func TestUpdateTarget_ChangesStatusProgressAndText(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	mustApply(t, reg, fx.a, "update_target", fmt.Sprintf(
		`{"target_id":%d,"status":"in_progress","progress":0.4,"text":"Alpha feature v2","intent":"ship it","reason":"started"}`, fx.aTarget))

	got, err := fx.d.GetTargetByID(int(fx.aTarget))
	require.NoError(t, err)
	assert.Equal(t, "in_progress", got.Status)
	assert.InDelta(t, 0.4, got.Progress, 1e-9)
	assert.Equal(t, "Alpha feature v2", got.Text)
	assert.Equal(t, "ship it", got.Intent)
	assert.Equal(t, fx.a, got.WorkbenchID.Int64, "an edit keeps the target on its board")

	for _, args := range []string{
		fmt.Sprintf(`{"target_id":%d,"reason":"r"}`, fx.aTarget),
		fmt.Sprintf(`{"target_id":%d,"status":"snoozed","reason":"r"}`, fx.aTarget),
		fmt.Sprintf(`{"target_id":%d,"progress":1.5,"reason":"r"}`, fx.aTarget),
	} {
		_, err := proposeIn(t, reg, fx.a, "update_target", args)
		var verr *ValidationError
		require.ErrorAs(t, err, &verr, args)
	}
}

// #104: create_targets takes an optional per-item priority, update_target
// changes it without touching progress, and project_board reports it with
// siblings sorted by priority.
func TestProjectTargets_PriorityOnCreateUpdateAndBoard(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	out := mustApply(t, reg, fx.a, "create_targets",
		`{"items":[{"text":"Low one","priority":"low"},{"text":"High one","priority":"high"},{"text":"Plain one"}],"reason":"plan"}`)
	created := out["created"].([]any)
	id := func(i int) int { return int(created[i].(map[string]any)["target_id"].(float64)) }
	for i, want := range []string{"low", "high", "medium"} {
		got, err := fx.d.GetTargetByID(id(i))
		require.NoError(t, err)
		assert.Equal(t, want, got.Priority, "item %d", i)
	}

	mustApply(t, reg, fx.a, "update_target", fmt.Sprintf(
		`{"target_id":%d,"status":"in_progress","progress":0.3,"reason":"started"}`, id(0)))
	mustApply(t, reg, fx.a, "update_target", fmt.Sprintf(`{"target_id":%d,"priority":"high","reason":"urgent now"}`, id(0)))
	got, err := fx.d.GetTargetByID(id(0))
	require.NoError(t, err)
	assert.Equal(t, "high", got.Priority)
	assert.InDelta(t, 0.3, got.Progress, 1e-9, "a priority change leaves progress alone")

	board := callReadIn(t, reg, fx.a, "workbench_board", `{}`)
	assert.Contains(t, board, `"priority":"high"`)
	assert.Less(t, strings.Index(board, "Low one"), strings.Index(board, "Alpha feature"),
		"a high-priority root sorts before the medium fixture target")

	var verr *ValidationError
	_, err = proposeIn(t, reg, fx.a, "create_targets", `{"items":[{"text":"X","priority":"urgent"}],"reason":"r"}`)
	require.ErrorAs(t, err, &verr)
	_, err = proposeIn(t, reg, fx.a, "update_target", fmt.Sprintf(`{"target_id":%d,"priority":"urgent","reason":"r"}`, id(0)))
	require.ErrorAs(t, err, &verr)
}

// I4 (docs/superpowers/sdd/2026-09-29-projects-poc/final-review.md): a
// text/intent-only update must never reset a leaf's progress. Before the
// fix, applyTargetText rewrote the whole row through db.UpdateTarget, which
// re-derives progress from status on every call — a rename would have
// silently dropped 0.4 back to statusToProgress("in_progress") == 0.5.
func TestUpdateTarget_TextOnlyLeavesProgressAlone(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	mustApply(t, reg, fx.a, "update_target", fmt.Sprintf(
		`{"target_id":%d,"status":"in_progress","progress":0.4,"reason":"started"}`, fx.aTarget))

	mustApply(t, reg, fx.a, "update_target", fmt.Sprintf(
		`{"target_id":%d,"text":"Alpha feature, renamed","reason":"rename"}`, fx.aTarget))

	got, err := fx.d.GetTargetByID(int(fx.aTarget))
	require.NoError(t, err)
	assert.Equal(t, "Alpha feature, renamed", got.Text)
	assert.Equal(t, "in_progress", got.Status, "status is untouched by a text-only update")
	assert.InDelta(t, 0.4, got.Progress, 1e-9, "a rename must not reset progress to the status default")
}

// list_targets/get_target follow the session: a project session sees only its
// board, every other session never sees a project target (PROJ-01).
func TestProj01_TargetReadsFollowTheSessionScope(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)

	inA := callReadIn(t, reg, fx.a, "list_targets", `{}`)
	assert.Contains(t, inA, "Alpha feature")
	assert.NotContains(t, inA, "Beta feature")
	assert.NotContains(t, inA, "Personal task")

	plain := callReadString(t, reg, "list_targets", `{}`)
	assert.Contains(t, plain, "Personal task")
	assert.NotContains(t, plain, "Alpha feature", "a project target never reaches a non-project session")

	_, err := reg.CallRead(context.Background(), "get_target", json.RawMessage(fmt.Sprintf(`{"id":%d}`, fx.bTarget)), directBinding(fx.a))
	assert.ErrorContains(t, err, "no target with id")
	_, err = reg.CallRead(context.Background(), "get_target", json.RawMessage(fmt.Sprintf(`{"id":%d}`, fx.aTarget)), Binding{})
	assert.ErrorContains(t, err, "no target with id")

	// A chat bound to a workbench reads as that workbench's session (ask
	// #2118): its own targets only; an unbound chat as any non-workbench
	// caller.
	for _, surface := range AllChatSurfaces() {
		bound := Binding{Surface: surface, ConversationID: 7, WorkbenchID: fx.a}
		out, err := reg.CallRead(context.Background(), "list_targets", json.RawMessage(`{}`), bound)
		require.NoError(t, err)
		listed, err := json.Marshal(out)
		require.NoError(t, err)
		assert.Contains(t, string(listed), "Alpha feature", surface)
		assert.NotContains(t, string(listed), "Beta feature", surface)
		assert.NotContains(t, string(listed), "Personal task", surface)
		_, err = reg.CallRead(context.Background(), "get_target", json.RawMessage(fmt.Sprintf(`{"id":%d}`, fx.bTarget)), bound)
		assert.ErrorContains(t, err, "no target with id", surface)

		unbound := Binding{Surface: surface, ConversationID: 7}
		_, err = reg.CallRead(context.Background(), "get_target", json.RawMessage(fmt.Sprintf(`{"id":%d}`, fx.aTarget)), unbound)
		assert.ErrorContains(t, err, "no target with id", surface)
	}
}

// outsideWorkbenchCall is one write aimed at data outside the bound project.
// wantNotInWorkbench is true when the refusal must specifically be
// db.ErrNotInWorkbench (as opposed to some other ValidationError, e.g. an
// unknown-field decode failure from a smuggled project_id).
type outsideWorkbenchCall struct {
	name               string
	tool               string
	args               string
	wantNotInWorkbench bool
}

// outsideWorkbenchCalls lists every write the DEV-06 guard aims at project b (or
// at no project) from a session bound to project a.
func outsideWorkbenchCalls(t *testing.T, fx workbenchFixture) []outsideWorkbenchCall {
	t.Helper()
	return []outsideWorkbenchCall{
		{"update another project's target", "update_target", fmt.Sprintf(`{"target_id":%d,"status":"done","reason":"r"}`, fx.bTarget), true},
		{"update a non-project target", "update_target", fmt.Sprintf(`{"target_id":%d,"status":"done","reason":"r"}`, fx.plain), true},
		{"nest under another project's target", "create_targets", fmt.Sprintf(`{"items":[{"text":"x","parent_id":%d}],"reason":"r"}`, fx.bTarget), true},
		{"smuggle a project_id", "create_targets", fmt.Sprintf(`{"project_id":%d,"items":[{"text":"x"}],"reason":"r"}`, fx.b), false},
		{"smuggle a project_id into a source", "add_workbench_source", fmt.Sprintf(`{"project_id":%d,"kind":"link","ref":"x","reason":"r"}`, fx.b), false},
		{"smuggle a workbench_id into a cache folder", "set_cache_folder", fmt.Sprintf(`{"workbench_id":%d,"action":"add","path":".cache","reason":"r"}`, fx.b), false},
		{"remove another project's source", "remove_workbench_source", fmt.Sprintf(`{"source_id":%d,"reason":"r"}`, fx.bSource), true},
		{"comment on another project's target", "add_comment", fmt.Sprintf(`{"target_id":%d,"body":"hi","reason":"r"}`, fx.bTarget), true},
		{"comment on a non-project target", "add_comment", fmt.Sprintf(`{"target_id":%d,"body":"hi","reason":"r"}`, fx.plain), true},
		{"reply in another project's thread", "add_comment", fmt.Sprintf(`{"parent_id":%d,"body":"hi","reason":"r"}`, fx.bComment), true},
		{"resolve another project's comment", "resolve_comment", fmt.Sprintf(`{"comment_id":%d,"reply":"done","reason":"r"}`, fx.bComment), true},
		{"attach an image to another project's target", "update_target", fmt.Sprintf(`{"target_id":%d,"add_images":[%q],"reason":"r"}`, fx.bTarget, fakeImage(t, "x.png", "x")), true},
		{"detach another project's image", "update_target", fmt.Sprintf(`{"target_id":%d,"remove_image_ids":[%d],"reason":"r"}`, fx.aTarget, fx.bImage), true},
	}
}

// DEV-06: a project session writes only its own project's rows. Every write
// aimed elsewhere is refused before any row — data or audit — is written.
func TestDev06_WriteOutsideTheBoundProjectIsRefused(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	before := snapshotWorkbench(t, fx.d, fx.b)
	plainBefore, err := fx.d.GetTargetByID(int(fx.plain))
	require.NoError(t, err)

	for _, c := range outsideWorkbenchCalls(t, fx) {
		_, err := proposeIn(t, reg, fx.a, c.tool, c.args)
		var verr *ValidationError
		require.ErrorAs(t, err, &verr, c.name)
		if c.wantNotInWorkbench {
			assert.ErrorIs(t, err, db.ErrNotInWorkbench, c.name)
		}
	}

	assert.Equal(t, before, snapshotWorkbench(t, fx.d, fx.b), "project b is byte-identical")
	plainAfter, err := fx.d.GetTargetByID(int(fx.plain))
	require.NoError(t, err)
	assert.Equal(t, plainBefore, plainAfter, "the non-project target is untouched")
	assert.Equal(t, 1, countWorkbenchTargets(t, fx.d, fx.a), "nothing landed on the bound project either")
	assert.Equal(t, 0, countActions(t, fx.d), "a refused write leaves no audit row")
}

// snapshotWorkbench dumps every row of one project across the project tables
// and its targets, for a byte-identical before/after comparison.
func snapshotWorkbench(t *testing.T, d *db.DB, workbenchID int64) []string {
	t.Helper()
	queries := []string{
		`SELECT id || '|' || name || '|' || description || '|' || updated_at FROM projects WHERE id = ?`,
		`SELECT id || '|' || kind || '|' || ref FROM project_sources WHERE project_id = ? ORDER BY id`,
		`SELECT id || '|' || text || '|' || status || '|' || progress || '|' || updated_at FROM targets WHERE project_id = ? ORDER BY id`,
		`SELECT id || '|' || status || '|' || body FROM project_comments WHERE project_id = ? ORDER BY id`,
		`SELECT id || '|' || target_id || '|' || path FROM project_target_images WHERE project_id = ? ORDER BY id`,
	}
	var out []string
	for _, q := range queries {
		out = append(out, queryStrings(t, d, q, workbenchID)...)
	}
	return out
}

func queryStrings(t *testing.T, d *db.DB, q string, args ...any) []string {
	t.Helper()
	rows, err := d.Query(q, args...)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

// update_target's text, status and progress writes are one transaction: a
// failure on the last step leaves the target exactly as it was.
func TestUpdateTarget_FailureMidUpdateRollsBack(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	_, err := fx.d.Exec(`CREATE TRIGGER fail_progress BEFORE UPDATE OF progress ON targets
		WHEN NEW.progress = 0.37 BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	require.NoError(t, err)

	rc, err := proposeIn(t, reg, fx.a, "update_target", fmt.Sprintf(
		`{"target_id":%d,"status":"in_progress","progress":0.37,"text":"Renamed","reason":"r"}`, fx.aTarget))
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	got, err := fx.d.GetTargetByID(int(fx.aTarget))
	require.NoError(t, err)
	assert.Equal(t, "Alpha feature", got.Text, "the rename rolled back")
	assert.Equal(t, "todo", got.Status, "the status change rolled back")
}

// PROJ-06 through the agent's tools: update_target accepts in_review and is
// recorded as the agent's, get_target carries the status history, and the
// board says since when each target holds its status.
func TestUpdateTarget_InReviewIsRecordedAsTheAgentsAndShown(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	mustApply(t, reg, fx.a, "update_target", fmt.Sprintf(`{"target_id":%d,"status":"in_progress","reason":"started"}`, fx.aTarget))
	mustApply(t, reg, fx.a, "update_target", fmt.Sprintf(`{"target_id":%d,"status":"in_review","reason":"review started"}`, fx.aTarget))

	got := callReadIn(t, reg, fx.a, "get_target", fmt.Sprintf(`{"id":%d}`, fx.aTarget))
	assert.Contains(t, got, `"Status":"in_review"`)
	assert.Contains(t, got, `"status_history":[{"id":`)
	assert.Contains(t, got, `"from_status":"in_progress","to_status":"in_review","changed_at":"`)
	assert.Contains(t, got, `"actor":"agent"`)
	assert.NotContains(t, got, `"actor":"owner"`, "every write here was the agent's")

	board := callReadIn(t, reg, fx.a, "workbench_board", `{}`)
	assert.Contains(t, board, `"status":"in_review","priority":"medium","progress":0.8,"status_since":"`)

	plain, err := reg.CallRead(context.Background(), "get_target", json.RawMessage(fmt.Sprintf(`{"id":%d}`, fx.plain)), Binding{})
	require.NoError(t, err)
	_, isTarget := plain.(*db.Target)
	assert.True(t, isTarget, "a non-project session's get_target keeps its old shape")
}

// Spec 2026-10-15 §8: workbench_info shows the methodology with its sources,
// read-only — no tool writes it.
func TestWorkbenchInfo_ShowsTheMethodology(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	require.NoError(t, fx.d.SetWorkbenchMethodology(fx.a, db.WorkbenchMethodology{AskGuard: "soft"}))

	got := callReadIn(t, reg, fx.a, "workbench_info", `{}`)

	assert.Contains(t, got, `"methodology":{"preset":"watchtower-flow","ask_guard":"soft","finish_check":"on",`+
		`"sources":{"preset":"default","ask_guard":"personal","finish_check":"default"}}`)
}

// A methodology that cannot be read shows the built-in defaults, with the
// reason, instead of failing workbench_info (as the hooks fall back).
func TestWorkbenchInfo_UnreadableMethodologyShowsTheDefaults(t *testing.T) {
	fx := newWorkbenchFixture(t)
	reg := workbenchRegistry(t, fx.d)
	_, err := fx.d.Exec(`ALTER TABLE projects DROP COLUMN ask_guard_mode`)
	require.NoError(t, err)

	got := callReadIn(t, reg, fx.a, "workbench_info", `{}`)

	assert.Contains(t, got, `"methodology":{"preset":"watchtower-flow","ask_guard":"strict","finish_check":"on",`+
		`"sources":{"preset":"default","ask_guard":"default","finish_check":"default"},"error":"`)
}
