package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestWorkbench creates a project bound to a fresh temp folder.
func newTestWorkbench(t *testing.T, d *DB) int64 {
	t.Helper()
	id, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	return id
}

// newOldSchemaWorkbench plants a bare projects row, for a test that migrated
// down below 00209 (CreateWorkbench writes workbench_folders too).
func newOldSchemaWorkbench(t *testing.T, d *DB) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO projects (name, folder_path) VALUES ('acme', ?)`, t.TempDir())
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func nullID(id int64) sql.NullInt64 { return sql.NullInt64{Int64: id, Valid: true} }

// insertWorkbenchTargetRow plants a project target with raw SQL, independent of
// CreateProjectTarget (Task 3).
func insertWorkbenchTargetRow(t *testing.T, d *DB, workbenchID int64, text string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id)
		VALUES (?, 'custom', 'project', '2026-09-29', '2026-09-29', 'chat', ?)`, text, workbenchID)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func TestResolveProjectFolder_ResolvesSymlinksSpacesAndUnicode(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "my проект dir")
	require.NoError(t, os.Mkdir(realDir, 0o755))
	link := filepath.Join(base, "link to it")
	require.NoError(t, os.Symlink(realDir, link))
	want, err := filepath.EvalSymlinks(realDir)
	require.NoError(t, err)

	got, err := ResolveWorkbenchFolder(link, nil)
	require.NoError(t, err)
	assert.Equal(t, want, got, "the symlink is resolved to the real folder")
	assert.True(t, filepath.IsAbs(got))
}

func TestResolveProjectFolder_RefusesMissingAndNonDirectories(t *testing.T) {
	base := t.TempDir()
	_, err := ResolveWorkbenchFolder(filepath.Join(base, "gone"), nil)
	assert.Error(t, err, "a missing folder is refused")

	file := filepath.Join(base, "README.md")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	_, err = ResolveWorkbenchFolder(file, nil)
	assert.ErrorContains(t, err, "not a directory")

	_, err = ResolveWorkbenchFolder("  ", nil)
	assert.Error(t, err, "an empty folder is refused")
}

func TestResolveProjectFolder_RelativePathBecomesAbsolute(t *testing.T) {
	base := t.TempDir()
	t.Chdir(base)
	require.NoError(t, os.Mkdir("repo", 0o755))
	want, err := filepath.EvalSymlinks(filepath.Join(base, "repo"))
	require.NoError(t, err)

	got, err := ResolveWorkbenchFolder("repo", nil)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestCreateProject_SecondBindingOfTheSameFolderIsRefused(t *testing.T) {
	d := openTestDB(t)
	folder := t.TempDir()
	id, err := d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	assert.Positive(t, id)

	_, err = d.CreateWorkbench("again", folder)
	assert.ErrorIs(t, err, ErrWorkbenchFolderTaken)
	_, err = d.CreateWorkbench("relative", "relative/dir")
	assert.Error(t, err, "an unresolved relative folder is refused")
	_, err = d.CreateWorkbench("  ", t.TempDir())
	assert.Error(t, err, "an empty name is refused")
}

func TestGetProject_RoundTripsAndReportsNotFound(t *testing.T) {
	d := openTestDB(t)
	folder := t.TempDir()
	id, err := d.CreateWorkbench("acme", folder)
	require.NoError(t, err)

	p, err := d.GetWorkbench(id)
	require.NoError(t, err)
	assert.Equal(t, "acme", p.Name)
	assert.Equal(t, folder, p.FolderPath)
	assert.Empty(t, p.Description)
	assert.NotEmpty(t, p.CreatedAt)

	_, err = d.GetWorkbench(id + 100)
	assert.ErrorIs(t, err, ErrWorkbenchNotFound)

	list, err := d.ListWorkbenches()
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, id, list[0].ID)
}

func TestWorkbenchByFolder_MatchesTheBoundFolderOnly(t *testing.T) {
	d := openTestDB(t)
	folder := filepath.Join(t.TempDir(), "Acme")
	require.NoError(t, os.Mkdir(folder, 0o755))
	id, err := d.CreateWorkbench("acme", folder)
	require.NoError(t, err)

	got, err := d.WorkbenchByFolder(folder)
	require.NoError(t, err)
	assert.Equal(t, id, got.ID)
	assert.Equal(t, folder, got.FolderPath)

	// APFS is case-insensitive: another spelling of the folder is the folder.
	got, err = d.WorkbenchByFolder(strings.ToLower(folder))
	require.NoError(t, err)
	assert.Equal(t, id, got.ID)

	_, err = d.WorkbenchByFolder(filepath.Join(folder, "sub"))
	assert.ErrorIs(t, err, ErrWorkbenchNotFound, "a subfolder is not the workbench folder")
	_, err = d.WorkbenchByFolder(filepath.Dir(folder))
	assert.ErrorIs(t, err, ErrWorkbenchNotFound)
}

func TestUpdateProjectDescription(t *testing.T) {
	d := openTestDB(t)
	id := newTestWorkbench(t, d)
	require.NoError(t, d.UpdateWorkbenchDescription(id, "  A CLI and a desktop app. "))
	p, err := d.GetWorkbench(id)
	require.NoError(t, err)
	assert.Equal(t, "A CLI and a desktop app.", p.Description)
	assert.ErrorIs(t, d.UpdateWorkbenchDescription(id+100, "x"), ErrWorkbenchNotFound)
}

func TestProjectSources_AddIsIdempotentAndRemoveIsScoped(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)

	src := WorkbenchSource{WorkbenchID: pid, Kind: "slack_channel", Ref: "1:C1", Label: "#eng"}
	id1, err := d.AddWorkbenchSource(src)
	require.NoError(t, err)
	id2, err := d.AddWorkbenchSource(src)
	require.NoError(t, err)
	assert.Equal(t, id1, id2, "a duplicate add returns the existing row")

	_, err = d.AddWorkbenchSource(WorkbenchSource{WorkbenchID: pid, Kind: "wiki", Ref: "x"})
	assert.Error(t, err, "unknown kind")
	_, err = d.AddWorkbenchSource(WorkbenchSource{WorkbenchID: pid, Kind: "link", Ref: "  "})
	assert.Error(t, err, "empty ref")

	assert.ErrorIs(t, d.RemoveWorkbenchSource(other, id1), ErrNotInWorkbench)
	require.NoError(t, d.RemoveWorkbenchSource(pid, id1))
	list, err := d.ListWorkbenchSources(pid)
	require.NoError(t, err)
	assert.Empty(t, list)
}

// TestProj02_DeleteProjectLeavesNoRows is the DB half of PROJ-02
// (docs/inventory/workbench.md): deleting a project leaves no project, target,
// source, comment, ask, session link, session worktree ledger or PR cache
// row of it (the ledger since board #535), leaves the owner's
// presence on one of its sessions in no session, and touches no other project.
// Task 12 adds the folder half.
func TestProj02_DeleteProjectLeavesNoRows(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	keep := newTestWorkbench(t, d)

	parent := insertWorkbenchTargetRow(t, d, pid, "feature")
	_, err := d.Exec(`INSERT INTO targets (text, period_start, period_end, project_id, parent_id)
		VALUES ('task', '2026-09-29', '2026-09-29', ?, ?)`, pid, parent)
	require.NoError(t, err)
	keepTarget := insertWorkbenchTargetRow(t, d, keep, "other board")
	root, err := d.AddWorkbenchComment(WorkbenchComment{WorkbenchID: pid, TargetID: nullID(parent), Author: "owner", Body: "why?"})
	require.NoError(t, err)
	_, err = d.AddWorkbenchComment(WorkbenchComment{WorkbenchID: pid, ParentID: nullID(root), Author: "agent", Body: "because"})
	require.NoError(t, err)
	_, err = d.AddWorkbenchComment(WorkbenchComment{WorkbenchID: pid, TargetID: nullID(parent), Author: "agent", Body: "blocked"})
	require.NoError(t, err)
	_, err = d.AddWorkbenchSource(WorkbenchSource{WorkbenchID: pid, Kind: "link", Ref: "https://example.com"})
	require.NoError(t, err)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		_, err := AddWorkbenchTargetImageTx(tx, WorkbenchTargetImage{WorkbenchID: pid, TargetID: parent,
			FileName: "shot.png", MIME: "image/png", Size: 3, SHA256: "abc", Path: "/tmp/abc.png"})
		return err
	}))

	sid := newTestSession(t, d, pid)
	mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, SessionID: nullID(sid), TargetID: nullID(parent),
		Kind: "question", Title: "Which?"})
	answered := mustInsertAsk(t, d, questionAsk(pid, "Done?"))
	markAskAnswered(t, d, answered)
	keepAsk := mustInsertAsk(t, d, questionAsk(keep, "Theirs"))
	require.NoError(t, d.LinkSessionTarget(sid, parent))
	setPresence(t, d, sid, "2026-10-10T12:00:00.000Z")
	// The session cleanup ledger (board #535): this workbench's session's
	// rows go with it, another workbench's session's row stays.
	keepSession := newTestSession(t, d, keep)
	for _, row := range []struct {
		session int64
		branch  string
	}{{sid, "feat/x"}, {sid, ""}, {keepSession, "feat/theirs"}} {
		_, err = d.Exec(`INSERT INTO terminal_session_worktrees (session_id, root, branch, first_at)
			VALUES (?, '/tmp/acme/.claude/worktrees/x', ?, '2026-10-12T12:00:00.000Z')`, row.session, row.branch)
		require.NoError(t, err)
	}
	require.NoError(t, d.UpsertPRState(PRState{WorkbenchID: pid, FolderID: homeFolderID(t, d, pid), Ref: "pr:7", State: "open", CheckedAt: "2026-10-03T10:00:00Z"}))
	require.NoError(t, d.UpsertPRState(PRState{WorkbenchID: keep, FolderID: homeFolderID(t, d, keep), Ref: "pr:7", State: "open", CheckedAt: "2026-10-03T10:00:00Z"}))
	// Multi-folder rows (#2003): a second folder, a decline and a session message.
	_, err = d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, '/tmp/code/hub', 1, 'owner', 'hub')`, pid)
	require.NoError(t, err)
	require.NoError(t, d.DeclineFolder(context.Background(), pid, "/tmp/code/site"))
	_, err = d.InsertSessionMessage(context.Background(), SessionMessage{WorkbenchID: pid, FromSessionID: nullID(sid),
		ToSessionID: nullID(sid), Kind: "message", Text: "hello"})
	require.NoError(t, err)
	// The folder files' search index entries (PROJ-08), this project's and another's.
	for _, doc := range []struct {
		id  string
		pid int64
	}{{"project_doc:1", pid}, {"project_doc:2", keep}} {
		_, err = d.Exec(`INSERT INTO kb_documents (id, source, title, anchor_json) VALUES (?, 'project_doc', 'spec', ?)`,
			doc.id, fmt.Sprintf(`{"project_id":"%d"}`, doc.pid))
		require.NoError(t, err)
		_, err = d.Exec(`INSERT INTO kb_chunks (doc_id, idx, body) VALUES (?, 0, 'spec text')`, doc.id)
		require.NoError(t, err)
	}
	_, err = d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path)
		VALUES (NULL, 'shell', 'Terminal', '/tmp/acme')`)
	require.NoError(t, err)
	// Code questions quote the folder's code: this workbench's go, another's
	// (and a main-chat row) stay.
	question := insertCodeQuestion(t, d, fmt.Sprintf("%d:Sources/App.swift:12", pid), "what does this do?")
	noFile := insertCodeQuestion(t, d, fmt.Sprintf("%d::0", pid), "where is the config read?")
	keepQuestion := insertCodeQuestion(t, d, fmt.Sprintf("%d:Sources/App.swift:12", keep), "theirs")
	_, err = d.Exec(`INSERT INTO chat_conversations (title, context_id, created_at, updated_at)
		VALUES ('main', ?, 0, 0)`, fmt.Sprintf("%d:x:1", pid))
	require.NoError(t, err)

	require.NoError(t, d.DeleteWorkbench(pid))

	for _, q := range []string{
		`SELECT COUNT(*) FROM projects WHERE id = ?`,
		`SELECT COUNT(*) FROM terminal_sessions WHERE project_id = ?`,
		`SELECT COUNT(*) FROM targets WHERE project_id = ?`,
		`SELECT COUNT(*) FROM project_sources WHERE project_id = ?`,
		`SELECT COUNT(*) FROM project_comments WHERE project_id = ?`,
		`SELECT COUNT(*) FROM project_target_images WHERE project_id = ?`,
		`SELECT COUNT(*) FROM owner_asks WHERE project_id = ?`,
		`SELECT COUNT(*) FROM workbench_pr_states WHERE project_id = ?`,
		`SELECT COUNT(*) FROM workbench_folders WHERE workbench_id = ?`,
		`SELECT COUNT(*) FROM workbench_folder_declines WHERE workbench_id = ?`,
		`SELECT COUNT(*) FROM session_messages WHERE workbench_id = ?`,
		`SELECT COUNT(*) FROM terminal_session_targets l JOIN targets t ON t.id = l.target_id WHERE t.project_id = ?`,
	} {
		var n int
		require.NoError(t, d.QueryRow(q, pid).Scan(&n))
		assert.Zero(t, n, q)
	}
	for _, q := range []string{
		`SELECT COUNT(*) FROM kb_documents WHERE id = 'project_doc:1'`,
		`SELECT COUNT(*) FROM kb_chunks WHERE doc_id = 'project_doc:1'`,
	} {
		var n int
		require.NoError(t, d.QueryRow(q).Scan(&n))
		assert.Zero(t, n, q)
	}
	var kept int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM kb_chunks WHERE doc_id = 'project_doc:2'`).Scan(&kept))
	assert.Equal(t, 1, kept, "another project's index entries are untouched")
	_, err = d.GetTargetByID(int(keepTarget))
	assert.NoError(t, err, "another project's board is untouched")
	_, err = d.GetOwnerAsk(keep, keepAsk)
	assert.NoError(t, err, "another project's asks are untouched")
	var keptPR int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM workbench_pr_states WHERE project_id = ?`, keep).Scan(&keptPR))
	assert.Equal(t, 1, keptPR, "another project's PR cache is untouched")
	var links int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM terminal_session_targets`).Scan(&links))
	assert.Zero(t, links, "the deleted project's session links are gone")
	var ledger int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM terminal_session_worktrees WHERE session_id = ?`, sid).Scan(&ledger))
	assert.Zero(t, ledger, "the deleted project's session worktree ledger is gone")
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM terminal_session_worktrees`).Scan(&ledger))
	assert.Equal(t, 1, ledger, "another project's session worktree ledger is untouched")
	var standalone int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM terminal_sessions WHERE project_id IS NULL`).Scan(&standalone))
	assert.Equal(t, 1, standalone, "a standalone terminal survives a project delete")
	var presence sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT session_id FROM owner_presence WHERE id = 1`).Scan(&presence))
	assert.False(t, presence.Valid, "the presence row is left in no session")
	for _, conv := range []int64{question, noFile} {
		for _, q := range []string{
			`SELECT COUNT(*) FROM chat_conversations WHERE id = ?`,
			`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`,
		} {
			var n int
			require.NoError(t, d.QueryRow(q, conv).Scan(&n))
			assert.Zero(t, n, q)
		}
	}
	var hits int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_fts WHERE chat_fts MATCH 'config'`).Scan(&hits))
	assert.Zero(t, hits, "the deleted questions leave no search rows")
	var keptQuestions int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, keepQuestion).Scan(&keptQuestions))
	assert.Equal(t, 1, keptQuestions, "another workbench's code questions are untouched")
	var mainChat int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_conversations WHERE context_type IS NULL`).Scan(&mainChat))
	assert.Equal(t, 1, mainChat, "only code_question rows go, whatever their context_id")
	assert.ErrorIs(t, d.DeleteWorkbench(pid), ErrWorkbenchNotFound)
}

// TestProj02_DeleteRemovesAutomationRows extends PROJ-02 to the workbench's
// automations (spec 2026-10-14 P5): its automations, their runs, steps,
// state and outputs, and its owner asks go with it; another workbench's stay;
// the recipe files in the folder are the owner's repo files and are untouched.
func TestProj02_DeleteRemovesAutomationRows(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	keep := newTestWorkbench(t, d)
	wb, err := d.GetWorkbench(pid)
	require.NoError(t, err)
	recipe := filepath.Join(wb.FolderPath, ".watchtower", "automations", "release.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(recipe), 0o755))
	require.NoError(t, os.WriteFile(recipe, []byte("---\nname: Release\n---\n"), 0o644))

	seed := func(project int64) (automation, run int64) {
		t.Helper()
		automation, err := d.UpsertAutomationIndex(Automation{
			Slug: "release", Scope: "workbench", ProjectID: project, Path: fmt.Sprintf("/w%d/release.md", project),
			Name: "Release", TriggerKind: "manual", TriggerSpec: `{"manual":true}`, MissedPolicy: "run_once",
			Concurrency: 1, BudgetTokens: 50000, BudgetMinutes: 5, PauseTimeoutHours: 72,
			PermissionsJSON: `["llm"]`, OutputsJSON: `["inbox"]`, RecipeText: "x", ContentHash: "c", ApprovalHash: "h",
		})
		require.NoError(t, err)
		done, _, err := d.EnqueueAutomationRun(EnqueueRequest{AutomationID: automation, Trigger: TriggerManual, Now: runTestNow})
		require.NoError(t, err)
		ok, err := d.ClaimAutomationRun(done, "h", "x", 50000, 5, runTestNow)
		require.NoError(t, err)
		require.True(t, ok)
		mustAppendAutomationRunStep(t, d, done, "llm", "ok")
		require.NoError(t, d.FinishAutomationRun(done, RunFinish{Status: RunSucceeded, Now: runTestNow},
			&RunCommit{StateJSON: []byte(`{"k":1}`), Outputs: []AutomationOutput{{Kind: "inbox", Title: "t", Body: "b"}}}))
		run, _, err = d.EnqueueAutomationRun(EnqueueRequest{AutomationID: automation, Trigger: TriggerManual, Now: runTestNow})
		require.NoError(t, err)
		ok, err = d.ClaimAutomationRun(run, "h", "x", 50000, 5, runTestNow)
		require.NoError(t, err)
		require.True(t, ok)
		mustAppendAutomationRunStep(t, d, run, "llm", "waiting")
		mustInsertAsk(t, d, questionAsk(project, "Ship it?"))
		return automation, run
	}
	gone, goneRun := seed(pid)
	kept, _ := seed(keep)

	require.NoError(t, d.DeleteWorkbench(pid))

	for _, q := range []string{
		`SELECT COUNT(*) FROM automations WHERE project_id = ?`,
		`SELECT COUNT(*) FROM owner_asks WHERE project_id = ?`,
	} {
		var n int
		require.NoError(t, d.QueryRow(q, pid).Scan(&n))
		assert.Zero(t, n, q)
	}
	for _, q := range []string{
		`SELECT COUNT(*) FROM automation_runs WHERE automation_id = ?`,
		`SELECT COUNT(*) FROM automation_run_steps WHERE run_id IN (SELECT id FROM automation_runs WHERE automation_id = ?)`,
		`SELECT COUNT(*) FROM automation_state WHERE automation_id = ?`,
		`SELECT COUNT(*) FROM automation_outputs WHERE automation_id = ?`,
	} {
		var n int
		require.NoError(t, d.QueryRow(q, gone).Scan(&n))
		assert.Zero(t, n, q)
	}
	var steps int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM automation_run_steps WHERE run_id = ?`, goneRun).Scan(&steps))
	assert.Zero(t, steps, "the in-flight run's steps are gone")
	for _, q := range []string{
		`SELECT COUNT(*) FROM automation_runs WHERE automation_id = ?`,
		`SELECT COUNT(*) FROM automation_state WHERE automation_id = ?`,
		`SELECT COUNT(*) FROM automation_outputs WHERE automation_id = ?`,
	} {
		var n int
		require.NoError(t, d.QueryRow(q, kept).Scan(&n))
		assert.NotZero(t, n, "another workbench's rows are untouched: "+q)
	}
	got, err := os.ReadFile(recipe)
	require.NoError(t, err, "the recipe file in the folder survives the delete")
	assert.Equal(t, "---\nname: Release\n---\n", string(got))
}

// TestDeleteWorkbench_CodeQuestionPrefixIsExact: deleting workbench 1 never
// takes workbench 10's code questions.
func TestDeleteWorkbench_CodeQuestionPrefixIsExact(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	longer := insertCodeQuestion(t, d, fmt.Sprintf("%d0:main.go:3", pid), "a longer id")
	insertCodeQuestion(t, d, fmt.Sprintf("%d:main.go:3", pid), "mine")

	require.NoError(t, d.DeleteWorkbench(pid))

	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_conversations WHERE context_type = 'code_question'`).Scan(&n))
	assert.Equal(t, 1, n)
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_conversations WHERE id = ?`, longer).Scan(&n))
	assert.Equal(t, 1, n, "the id with the same leading digits survives")
}

// TestDeleteWorkbenchDropsAskExplainChats: a workbench's "Not clear?" chats go
// with it, the prefix matched exactly (workbench 1 never takes 10's) — the
// whole-ask chats (`<wb>:<ask>`) and the item chats (`<wb>:<ask>:q<N>`/`s<N>`,
// spec 2026-11-27 D3) alike, with their queued drafts.
func TestDeleteWorkbenchDropsAskExplainChats(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	insert := func(contextID string) int64 {
		res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
			VALUES ('q', ?, ?, 0, 0)`, AskExplainContextType, contextID)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	mine := insert(fmt.Sprintf("%d:5", pid))
	longer := insert(fmt.Sprintf("%d1:5", pid))
	mineQ := insert(fmt.Sprintf("%d:5:q1", pid))
	mineS := insert(fmt.Sprintf("%d:5:s3", pid))
	longerQ := insert(fmt.Sprintf("%d1:5:q1", pid))
	// Queued follow-ups, keyed by the Desktop's surface key.
	mineDraft := fmt.Sprintf("owner_ask_explain.%d:5.%d", pid, mine)
	longerDraft := fmt.Sprintf("owner_ask_explain.%d1:5.%d", pid, longer)
	mineQDraft := fmt.Sprintf("owner_ask_explain.%d:5:q1.%d", pid, mineQ)
	longerQDraft := fmt.Sprintf("owner_ask_explain.%d1:5:q1.%d", pid, longerQ)
	otherKind := fmt.Sprintf("code_question.%d:a.go:3.9", pid)
	for _, key := range []string{mineDraft, longerDraft, mineQDraft, longerQDraft, otherKind} {
		_, err := d.Exec(`INSERT INTO chat_queued_drafts (surface_key, text, at) VALUES (?, 'and B?', 1)`, key)
		require.NoError(t, err)
	}

	require.NoError(t, d.DeleteWorkbench(pid))

	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_conversations WHERE id = ?`, mine).Scan(&n))
	assert.Equal(t, 0, n, "the workbench's explain chat is gone")
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_conversations WHERE id = ?`, longer).Scan(&n))
	assert.Equal(t, 1, n, "the id with the same leading digits survives")
	for _, id := range []int64{mineQ, mineS} {
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_conversations WHERE id = ?`, id).Scan(&n))
		assert.Equal(t, 0, n, "the workbench's item explain chat %d is gone", id)
	}
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_conversations WHERE id = ?`, longerQ).Scan(&n))
	assert.Equal(t, 1, n, "the item chat of the id with the same leading digits survives")
	var keys []string
	rows, err := d.Query(`SELECT surface_key FROM chat_queued_drafts ORDER BY surface_key`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var k string
		require.NoError(t, rows.Scan(&k))
		keys = append(keys, k)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{otherKind, longerDraft, longerQDraft}, keys,
		"the workbench's explain drafts are gone; another bench's and another kind's stay")
}

// TestDeleteWorkbenchDropsSessionDecisionDiscussChats: a workbench's decision
// "Discuss" chats go with it and their queued drafts too, the prefix matched
// exactly (workbench 1 never takes 10's).
func TestDeleteWorkbenchDropsSessionDecisionDiscussChats(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	insert := func(contextID string) int64 {
		res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
			VALUES ('q', ?, ?, 0, 0)`, SessionDecisionDiscussContextType, contextID)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	mine := insert(SessionDecisionDiscussContextID(pid, 5))
	longer := insert(fmt.Sprintf("%d1:5", pid))
	mineDraft := fmt.Sprintf("session_decision_discuss.%d:5.%d", pid, mine)
	longerDraft := fmt.Sprintf("session_decision_discuss.%d1:5.%d", pid, longer)
	for _, key := range []string{mineDraft, longerDraft} {
		_, err := d.Exec(`INSERT INTO chat_queued_drafts (surface_key, text, at) VALUES (?, 'and B?', 1)`, key)
		require.NoError(t, err)
	}

	require.NoError(t, d.DeleteWorkbench(pid))

	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_conversations WHERE id = ?`, mine).Scan(&n))
	assert.Equal(t, 0, n, "the workbench's Discuss chat is gone")
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_conversations WHERE id = ?`, longer).Scan(&n))
	assert.Equal(t, 1, n, "the id with the same leading digits survives")
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ?`, mineDraft).Scan(&n))
	assert.Equal(t, 0, n)
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ?`, longerDraft).Scan(&n))
	assert.Equal(t, 1, n)
}

// TestDeleteWorkbenchDropsSpecReviewAndReviewerDrafts: the words still waiting
// in a workbench's spec review threads and reviewer chats go with it, the
// prefix matched exactly (workbench 1 never takes 10's).
func TestDeleteWorkbenchDropsSpecReviewAndReviewerDrafts(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	require.Equal(t, int64(1), pid, "10 starts with this id")
	kept := []string{"review_reviewer.10:main.8", "spec_review_thread.10:5:ag:2.7"}
	gone := []string{"review_reviewer.1:main.6", "review_reviewer.1:f3:main.9", "spec_review_thread.1:5:ag:2.5"}
	for _, key := range append(gone, kept...) {
		_, err := d.Exec(`INSERT INTO chat_queued_drafts (surface_key, text, at) VALUES (?, 'and B?', 1)`, key)
		require.NoError(t, err)
	}

	require.NoError(t, d.DeleteWorkbench(pid))

	rows, err := d.Query(`SELECT surface_key FROM chat_queued_drafts ORDER BY surface_key`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var keys []string
	for rows.Next() {
		var k string
		require.NoError(t, rows.Scan(&k))
		keys = append(keys, k)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, kept, keys)
}

// insertCodeQuestion plants a code question conversation with one owner
// message, as the Desktop writes it.
func insertCodeQuestion(t *testing.T, d *DB, contextID, question string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('q', 'code_question', ?, 0, 0)`, contextID)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at) VALUES (?, 'user', ?, 0)`, id, question)
	require.NoError(t, err)
	return id
}

// I3 (final review of the projects POC): a plain
// rowid PK hands out max(rowid)+1, so deleting the newest project and
// creating another would reuse its id — silently rebinding the old folder's
// hook, MCP registration ("watchtower mcp --workbench N") and any
// comment_id the agent still holds to the new project's board.
// AUTOINCREMENT on projects/project_comments (migration 00081) must make that
// impossible.
func TestProj02_DeletedProjectAndCommentIDsAreNeverReused(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	sourceID, err := d.AddWorkbenchSource(WorkbenchSource{WorkbenchID: pid, Kind: "link", Ref: "https://example.com"})
	require.NoError(t, err)
	target := insertWorkbenchTargetRow(t, d, pid, "feature")
	commentID, err := d.AddWorkbenchComment(WorkbenchComment{WorkbenchID: pid, TargetID: nullID(target), Author: "owner", Body: "why?"})
	require.NoError(t, err)

	require.NoError(t, d.DeleteWorkbench(pid))

	newPID := newTestWorkbench(t, d)
	assert.Greater(t, newPID, pid, "a new project must never reuse a deleted project's id")

	newTarget := insertWorkbenchTargetRow(t, d, newPID, "feature")
	newCommentID, err := d.AddWorkbenchComment(WorkbenchComment{WorkbenchID: newPID, TargetID: nullID(newTarget), Author: "owner", Body: "why?"})
	require.NoError(t, err)
	assert.Greater(t, newCommentID, commentID, "a new comment must never reuse a deleted one's id")

	// add_project_source/remove_project_source round-trip source_id too.
	newSourceID, err := d.AddWorkbenchSource(WorkbenchSource{WorkbenchID: newPID, Kind: "link", Ref: "https://example.com"})
	require.NoError(t, err)
	assert.Greater(t, newSourceID, sourceID, "a new source must never reuse a deleted one's id")
}

// A project folder is never the filesystem root, the home directory or an
// ancestor of it, nor Watchtower's own data directories or anything in them.
func TestResolveProjectFolder_RefusesRootHomeAndWatchtowerDirs(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	for _, dir := range []string{
		filepath.Join(home, "code", "repo"),
		filepath.Join(home, ".local", "share", "watchtower", "acme"),
		filepath.Join(home, ".config", "watchtower"),
		filepath.Join(home, "Library", "Application Support", "Watchtower", "recordings"),
	} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}
	t.Setenv("HOME", home)
	protected := []string{
		filepath.Join(home, ".local", "share", "watchtower"),
		filepath.Join(home, ".config", "watchtower"),
		filepath.Join(home, "Library", "Application Support", "Watchtower"),
	}

	for _, dir := range []string{
		"/",
		home,
		base,
		filepath.Join(home, ".local", "share", "watchtower"),
		filepath.Join(home, ".local", "share", "watchtower", "acme"),
		filepath.Join(home, ".local"),
		filepath.Join(home, ".config", "watchtower"),
		filepath.Join(home, "Library", "Application Support", "Watchtower", "recordings"),
	} {
		_, err := ResolveWorkbenchFolder(dir, protected)
		assert.ErrorIs(t, err, ErrWorkbenchFolderNotAllowed, dir)
	}

	got, err := ResolveWorkbenchFolder(filepath.Join(home, "code", "repo"), protected)
	require.NoError(t, err, "an ordinary folder under home is fine")
	assert.True(t, strings.HasSuffix(got, filepath.Join("code", "repo")))
}

// The protected-dir check folds case (APFS is case-insensitive) and matches
// whole path components only.
func TestPathWithin_FoldsCaseOnWholeComponents(t *testing.T) {
	assert.True(t, pathWithin("/Users/a/Library/Application Support/watchtower/x", "/Users/a/LIBRARY/Application Support/Watchtower"))
	assert.True(t, pathWithin("/Users/a", "/users/A"))
	assert.False(t, pathWithin("/Users/a/.localize", "/Users/a/.local"))
}

// APFS is case-insensitive: another spelling of a bound folder is taken too.
func TestCreateProject_FolderTakenIgnoresCase(t *testing.T) {
	d := openTestDB(t)
	_, err := d.CreateWorkbench("acme", "/work/Acme")
	require.NoError(t, err)
	_, err = d.CreateWorkbench("again", "/work/acme")
	assert.ErrorIs(t, err, ErrWorkbenchFolderTaken)
}

// A folder path is later written verbatim into .git/info/exclude lines, so a
// line break in it is refused at both entry points.
func TestProjectFolder_RefusesLineBreaks(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{"evil\nline", "evil\rline"} {
		dir := filepath.Join(base, name)
		require.NoError(t, os.Mkdir(dir, 0o755))
		_, err := ResolveWorkbenchFolder(dir, nil)
		assert.ErrorIs(t, err, ErrWorkbenchFolderNotAllowed, "%q", name)
	}
	d := openTestDB(t)
	_, err := d.CreateWorkbench("acme", "/work/evil\nline")
	assert.ErrorIs(t, err, ErrWorkbenchFolderNotAllowed)
	_, err = d.CreateWorkbench("acme", "/work/evil\rline")
	assert.ErrorIs(t, err, ErrWorkbenchFolderNotAllowed)
}

// The Desktop's Open Folder… matches this text in the CLI's stderr to open the
// workbench a folder was bound to since its last read (WorkbenchesViewModel
// isFolderTaken, #778); rewording it breaks that fallback.
func TestWorkbenchFolderTakenMessageIsTheDesktopContract(t *testing.T) {
	assert.Equal(t, "folder is already bound to a workbench", ErrWorkbenchFolderTaken.Error())
}

// TestDeleteWorkbenchChatsNamesWhatWent (#2595 fix round 2, codex P2-6): the
// delete returns exactly the chats it took with it — the code questions,
// spec review threads and "Not clear?" chats of this workbench — so the
// caller removes only their chat-work folders; another workbench's chat
// and an unbound chat are not named.
func TestDeleteWorkbenchChatsNamesWhatWent(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	insert := func(ctxType, ctxID string) int64 {
		res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
			VALUES ('q', ?, ?, 0, 0)`, ctxType, ctxID)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	q := insert("code_question", fmt.Sprintf("%d:a.go:1", pid))
	thread := insert(SpecReviewThreadContextType, fmt.Sprintf("%d:7", pid))
	explain := insert(AskExplainContextType, fmt.Sprintf("%d:5", pid))
	insert("code_question", fmt.Sprintf("%d1:a.go:1", pid))
	insert("target", fmt.Sprintf("%d", pid))
	// A reviewer thread's chat goes by cascade (#2595 fix round 3, codex P2).
	reviewer := insertReviewerThread(t, d, pid, "feature/a")
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	insertReviewerThread(t, d, other, "feature/a")

	chats, err := d.DeleteWorkbenchChats(pid)
	require.NoError(t, err)
	assert.ElementsMatch(t, []int64{q, thread, explain, reviewer}, chats)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_conversations WHERE id = ?`, reviewer).Scan(&n))
	assert.Zero(t, n, "the cascade took it")
}
