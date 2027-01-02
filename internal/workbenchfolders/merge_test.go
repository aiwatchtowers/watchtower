package workbenchfolders

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// mergeKeyAllowlist is every workbench-looking key that is not a Watchtower
// workbench id, with the reason.
var mergeKeyAllowlist = map[string]string{
	"chat_conversations.project_id":   "references chat_projects (chat projects, not workbenches)",
	"chat_attachments.project_id":     "references chat_projects",
	"chat_project_sources.project_id": "references chat_projects",
	"linear_issues.project_id":        "a Linear project id (TEXT)",
}

// workbenchKeyedColumns is every table.column of the live schema keyed by a
// workbench id: a foreign key to projects, or a column named project_id or
// workbench_id.
func workbenchKeyedColumns(t *testing.T, d *db.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT m.name || '.' || c.name FROM sqlite_master m JOIN pragma_table_info(m.name) c
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' AND m.name <> 'projects' AND c.name IN ('project_id', 'workbench_id')
		UNION
		SELECT m.name || '.' || f."from" FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) f
		WHERE m.type = 'table' AND f."table" = 'projects'
		ORDER BY 1`)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		require.NoError(t, rows.Scan(&k))
		out = append(out, k)
	}
	require.NoError(t, rows.Err())
	return out
}

// TestMergeCoversEveryWorkbenchKeyedTable lists the tables keyed by a
// workbench id column. The Watchman project goal (watchman_instructions,
// scope 'workbench') is keyed by scope/ref_id instead, so it is not in the
// list: Merge carries it in its own step, moveWatchmanGoal (#2727 §2).
func TestMergeCoversEveryWorkbenchKeyedTable(t *testing.T) {
	d := testDB(t)
	covered := map[string]bool{}
	for _, m := range mergeTables {
		covered[m.table+"."+m.column] = true
	}
	var missing []string
	for _, key := range workbenchKeyedColumns(t, d) {
		if !covered[key] && mergeKeyAllowlist[key] == "" {
			missing = append(missing, key)
		}
	}
	assert.Empty(t, missing, "tables keyed by a workbench id that Merge does not move: add them to mergeTables (or to the allowlist with a reason)")
	keys := map[string]bool{}
	for _, k := range workbenchKeyedColumns(t, d) {
		keys[k] = true
	}
	for _, m := range mergeTables {
		assert.True(t, keys[m.table+"."+m.column], "mergeTables names %s.%s, which the schema does not have", m.table, m.column)
	}
}

// insertTarget inserts a workbench target; the triggers derive the parent's
// status as a board write would.
func insertTarget(t *testing.T, d *db.DB, wb int64, text, status string, parent int64, column int64) int64 {
	t.Helper()
	var p, c any
	if parent != 0 {
		p = parent
	}
	if column != 0 {
		c = column
	}
	res, err := d.Exec(`INSERT INTO targets (text, period_start, period_end, status, project_id, parent_id, board_column_id)
		VALUES (?, '2026-11-01', '2026-11-30', ?, ?, ?, ?)`, text, status, wb, p, c)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func insertColumn(t *testing.T, d *db.DB, wb int64, status, title string, pos int) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO workbench_board_columns (project_id, status, title, position, created_at)
		VALUES (?, ?, ?, ?, '2026-11-01T00:00:00Z')`, wb, status, title, pos)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

type targetState struct {
	project, parent sql.NullInt64
	status          string
	column, folder  sql.NullInt64
}

func readTarget(t *testing.T, d *db.DB, id int64) targetState {
	t.Helper()
	var s targetState
	require.NoError(t, d.QueryRow(`SELECT project_id, parent_id, status, board_column_id, workbench_folder_id FROM targets WHERE id = ?`, id).
		Scan(&s.project, &s.parent, &s.status, &s.column, &s.folder))
	return s
}

func countRows(t *testing.T, d *db.DB, q string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(q, args...).Scan(&n))
	return n
}

func homeOf(t *testing.T, d *db.DB, wb int64) db.WorkbenchFolder {
	t.Helper()
	f, err := d.HomeFolder(context.Background(), wb)
	require.NoError(t, err)
	return *f
}

// PROJ-09 (amended, ask #1548): a merge moves every target of the merged
// bench with its tree intact — parents, children, statuses — into the
// surviving bench, each in that bench's first column of its status
// (PROJ-19), and the PROJ-05 rollup keeps working on the moved tree.
func TestProj09_MergeMovesEveryTargetWithItsTree(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	aFirst := insertColumn(t, d, a, "in_progress", "Doing", 0)
	bCol := insertColumn(t, d, b, "in_progress", "Building", 0)
	insertTarget(t, d, a, "a's own", "todo", 0, 0)

	// A tree whose rollup holds only with every child counted: moving the
	// rows one by one with the trigger live would re-derive the parent from
	// a part of them.
	parent := insertTarget(t, d, b, "parent", "todo", 0, 0)
	done := insertTarget(t, d, b, "done child", "done", parent, 0)
	open := insertTarget(t, d, b, "open child", "todo", parent, 0)
	grand := insertTarget(t, d, b, "grandchild", "todo", open, 0)
	_, err := d.Exec(`UPDATE targets SET board_column_id = ? WHERE id = ?`, bCol, parent)
	require.NoError(t, err)
	before := map[int64]targetState{}
	for _, id := range []int64{parent, done, open, grand} {
		before[id] = readTarget(t, d, id)
	}
	require.Equal(t, "in_progress", before[parent].status, "the seeded tree rolled up")
	history := countRows(t, d, `SELECT COUNT(*) FROM target_status_history`)

	rep, err := Merge(ctx, d, b, a, nil)
	require.NoError(t, err)
	assert.Equal(t, 4, rep.Targets)

	bHome := before[parent].folder
	for id, was := range before {
		now := readTarget(t, d, id)
		assert.Equal(t, a, now.project.Int64, "target %d moved", id)
		assert.Equal(t, was.parent, now.parent, "target %d keeps its parent", id)
		assert.Equal(t, was.status, now.status, "target %d keeps its status", id)
		assert.False(t, now.column.Valid, "target %d lands in A's first column of its status", id)
		if !bHome.Valid {
			assert.True(t, now.folder.Valid, "target %d is pinned to B's home folder", id)
		}
	}
	assert.Equal(t, history, countRows(t, d, `SELECT COUNT(*) FROM target_status_history`), "no status changed")
	assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM workbench_board_columns WHERE id = ?`, bCol), "B's columns are dropped")
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM workbench_board_columns WHERE id = ?`, aFirst))

	// PROJ-05 still rolls the moved tree up: the trigger is back.
	_, err = d.Exec(`UPDATE targets SET status = 'done' WHERE id = ?`, grand)
	require.NoError(t, err)
	assert.Equal(t, "done", readTarget(t, d, open).status)
	assert.Equal(t, "done", readTarget(t, d, parent).status)
}

func TestMergeMovesEveryKeyedRowAndDeletesTheBench(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	aDir, bDir := dir(t, "acme"), dir(t, "tools")
	a := bench(t, d, "acme", aDir)
	b := bench(t, d, "tools", bDir)
	bHome := homeOf(t, d, b)
	sess := seedSession(t, d, bHome)
	_, err := d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-11-01T00:00:00.000Z', workbench_folder_id = NULL WHERE id = ?`, sess)
	require.NoError(t, err)
	for _, q := range []string{
		`INSERT INTO project_sources (project_id, kind, ref) VALUES (?, 'link', 'https://example.com/shared')`,
		`INSERT INTO workbench_folder_declines (workbench_id, folder_path) VALUES (?, '/tmp/never')`,
	} {
		_, err = d.Exec(q, b)
		require.NoError(t, err, q)
	}
	_, err = d.Exec(`INSERT INTO project_sources (project_id, kind, ref) VALUES (?, 'link', 'https://example.com/shared')`, a)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO project_sources (project_id, kind, ref) VALUES (?, 'link', 'https://example.com/b-only')`, b)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO permission_requests (terminal_session_id, workbench_id, tool_name, status, created_at)
		VALUES (?, ?, 'Bash', 'pending', '2026-11-01T00:00:00Z')`, sess, b)
	require.NoError(t, err)
	// Same slug on both benches: B's becomes <folder>/<slug>.
	for _, row := range []struct {
		wb   int64
		path string
	}{{a, filepath.Join(aDir, ".watchtower", "automations", "daily.md")}, {b, filepath.Join(bDir, ".watchtower", "automations", "daily.md")}} {
		_, err = d.Exec(`INSERT INTO automations (slug, scope, project_id, path) VALUES ('daily', 'workbench', ?, ?)`, row.wb, row.path)
		require.NoError(t, err)
	}

	_, err = Merge(ctx, d, b, a, nil)
	require.NoError(t, err)

	_, err = d.GetWorkbench(b)
	require.ErrorIs(t, err, db.ErrWorkbenchNotFound, "B leaves the workbench list")
	var proj, folder sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT project_id, workbench_folder_id FROM terminal_sessions WHERE id = ?`, sess).Scan(&proj, &folder))
	assert.Equal(t, a, proj.Int64)
	assert.Equal(t, bHome.ID, folder.Int64, "a row read as B's home is pinned to that folder")
	assert.Equal(t, 2, countRows(t, d, `SELECT COUNT(*) FROM project_sources WHERE project_id = ?`, a), "sources deduplicated")
	assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM workbench_folder_declines`), "B's declines are dropped")
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM permission_requests WHERE workbench_id = ?`, a))
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM automations WHERE project_id = ? AND slug = 'tools/daily'`, a))
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM automations WHERE project_id = ? AND slug = 'daily'`, a))
	f, err := d.WorkbenchFolderByID(ctx, bHome.ID)
	require.NoError(t, err)
	assert.Equal(t, a, f.WorkbenchID)
	assert.Equal(t, 1, f.Position, "after A's folders")
}

func TestMergeRenamesAClashingFolder(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "code", "app"))
	otherApp := dir(t, "other", "app")
	b := bench(t, d, "tools", otherApp)

	rep, err := Merge(ctx, d, b, a, nil)
	require.NoError(t, err)
	require.Len(t, rep.MovedFolders, 1)
	assert.Equal(t, "other-app", rep.MovedFolders[0].Name)

	mine, err := Resolve(ctx, d, a, "app")
	require.NoError(t, err)
	assert.NotEqual(t, otherApp, mine.FolderPath, "app is still A's own folder")
	moved, err := Resolve(ctx, d, a, "other-app")
	require.NoError(t, err)
	assert.Equal(t, otherApp, moved.FolderPath)
	byPath, err := Resolve(ctx, d, a, otherApp)
	require.NoError(t, err)
	assert.Equal(t, moved.ID, byPath.ID)
}

func TestMergeRefusedWhileBHasLiveSessions(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	seedSession(t, d, homeOf(t, d, b))

	_, err := Merge(ctx, d, b, a, nil)
	r := refusal(t, err, CodeSessionsRunning)
	assert.Equal(t, "sessions_running: 1 session is running in tools. Finish it first.", r.Error())

	host := func(context.Context, int64) (int, error) { return 3, nil }
	_, err = Merge(ctx, d, b, a, host)
	r = refusal(t, err, CodeSessionsRunning)
	assert.Equal(t, "sessions_running: 3 sessions are running in tools. Finish them first.", r.Error())

	_, err = d.GetWorkbench(b)
	require.NoError(t, err, "nothing moved")
}

// Spec §7 "merge": a session of B starting between the dialog and the merge
// is re-checked inside the transaction.
func TestMergeRaceRecheckedInTheTransaction(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	bHome := homeOf(t, d, b)
	// The host answered "none running"; a start lands right after.
	host := func(context.Context, int64) (int, error) {
		seedSession(t, d, bHome)
		return 0, nil
	}
	_, err := Merge(ctx, d, b, a, host)
	refusal(t, err, CodeSessionsRunning)
	_, err = d.GetWorkbench(b)
	require.NoError(t, err, "nothing moved")
	assert.Equal(t, b, homeOf(t, d, b).WorkbenchID)
}

// A resume keeps its row id and its finished_at until its first state
// report; the recount still sees it: every resume touches last_active_at.
func TestMergeRaceRecheckedForAResume(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	sess := seedSession(t, d, homeOf(t, d, b))
	_, err := d.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = '2026-01-01T00:00:00.000Z',
		finished_at = '2026-01-01T00:00:00.000Z', last_active_at = '2026-01-01T00:00:00Z' WHERE id = ?`, sess)
	require.NoError(t, err)
	resume := func(context.Context, int64) (int, error) {
		_, err := d.Exec(`UPDATE terminal_sessions SET last_active_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, sess)
		require.NoError(t, err)
		return 0, nil
	}
	_, err = Merge(ctx, d, b, a, resume)
	refusal(t, err, CodeSessionsRunning)
	_, err = d.GetWorkbench(b)
	require.NoError(t, err, "nothing moved")

	// The same row, not resumed: the host's answer stands and the merge runs.
	_, err = d.Exec(`UPDATE terminal_sessions SET last_active_at = '2026-01-01T00:00:00Z' WHERE id = ?`, sess)
	require.NoError(t, err)
	_, err = Merge(ctx, d, b, a, func(context.Context, int64) (int, error) { return 0, nil })
	require.NoError(t, err)
}

// The merge leaves no folder suggestion naming a bench that is gone or the
// bench the ask is on.
func TestMergeRewritesStaleOtherBench(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	c := bench(t, d, "site", dir(t, "site"))
	ask := func(wb, other int64) int64 {
		payload := fmt.Sprintf(`{"path":"/tmp/x","repo_root":"/tmp/x","touches":1,"why":"w","other_bench":{"id":%d,"name":"n"}}`, other)
		res, err := d.Exec(`INSERT INTO owner_asks (project_id, kind, title, payload) VALUES (?, 'folder', 'Put x on the bench?', ?)`, wb, payload)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	onANamingB, onBNamingA, onCNamingB := ask(a, b), ask(b, a), ask(c, b)

	_, err := Merge(ctx, d, b, a, nil)
	require.NoError(t, err)
	other := func(id int64) sql.NullString {
		var s sql.NullString
		require.NoError(t, d.QueryRow(`SELECT json_extract(payload, '$.other_bench') FROM owner_asks WHERE id = ?`, id).Scan(&s))
		return s
	}
	assert.False(t, other(onANamingB).Valid, "the folder is on the ask's own bench now")
	assert.False(t, other(onBNamingA).Valid, "moved to A, naming A")
	assert.JSONEq(t, fmt.Sprintf(`{"id":%d,"name":"acme"}`, a), other(onCNamingB).String, "B is gone: it names A")
}

// Chats keyed by the workbench id follow it: code questions, spec review
// threads, ask explain chats — the whole-ask `<wb>:<ask>` and the item
// `<wb>:<ask>:q<N>` forms (spec 2026-11-27 D3) — and their queued drafts,
// reviewer threads (B's home-folder thread gains its folder).
func TestMergeReKeysTheChats(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	bHome := homeOf(t, d, b).ID
	chat := func(kind, key string) int64 {
		res, err := d.Exec(`INSERT INTO chat_conversations (context_type, context_id, created_at, updated_at) VALUES (?, ?, 1, 1)`, kind, key)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	bs, as := strconv.FormatInt(b, 10), strconv.FormatInt(a, 10)
	question := chat("code_question", bs+":src/main.go:12")
	thread := chat(db.SpecReviewThreadContextType, bs+":7:item-1")
	explain := chat(db.AskExplainContextType, bs+":9")
	explainItem := chat(db.AskExplainContextType, bs+":9:q2")
	discuss := chat(db.SessionDecisionDiscussContextType, db.SessionDecisionDiscussContextID(b, 4))
	home := chat("review_reviewer", bs+":main")
	folder := chat("review_reviewer", bs+":f"+strconv.FormatInt(bHome, 10)+":wt/fix")
	mine := chat("review_reviewer", as+":main")
	// The explain chat's queued follow-up, by the Desktop's surface key; a
	// bench whose id only starts with B's keeps its own.
	explainDraft := fmt.Sprintf("owner_ask_explain.%s:9.%d", bs, explain)
	explainItemDraft := fmt.Sprintf("owner_ask_explain.%s:9:q2.%d", bs, explainItem)
	longerDraft := fmt.Sprintf("owner_ask_explain.%s1:9.1", bs)
	discussDraft := fmt.Sprintf("session_decision_discuss.%s:4.%d", bs, discuss)
	// The Inbox setup's kept words are no chat's: a merge leaves them.
	const setupDraft = "inbox_setup.draft"
	for _, k := range []string{explainDraft, explainItemDraft, longerDraft, discussDraft, setupDraft} {
		_, err := d.Exec(`INSERT INTO chat_queued_drafts (surface_key, text, at) VALUES (?, 'and B?', 1)`, k)
		require.NoError(t, err)
	}
	for _, status := range []string{"pending", "approved", "applied", "rejected", "failed"} {
		_, err := d.Exec(`INSERT INTO agent_actions (tool, args_json, context_type, context_id, status)
			VALUES ('update_target', '{}', 'project', ?, ?)`, bs, status)
		require.NoError(t, err)
	}

	_, err := Merge(ctx, d, b, a, nil)
	require.NoError(t, err)
	assert.Equal(t, 2, countRows(t, d, `SELECT COUNT(*) FROM agent_actions WHERE context_type = 'project' AND context_id = ?
		AND status IN ('pending', 'approved')`, as), "B's open action proposals belong to A now")
	assert.Equal(t, 3, countRows(t, d, `SELECT COUNT(*) FROM agent_actions WHERE context_type = 'project' AND context_id = ?`, bs),
		"decided rows keep B's attribution: audit rows outlive their workbench")
	key := func(id int64) string {
		var k string
		require.NoError(t, d.QueryRow(`SELECT context_id FROM chat_conversations WHERE id = ?`, id).Scan(&k))
		return k
	}
	assert.Equal(t, as+":src/main.go:12", key(question))
	assert.Equal(t, as+":7:item-1", key(thread))
	assert.Equal(t, as+":9", key(explain))
	assert.Equal(t, as+":9:q2", key(explainItem))
	assert.Equal(t, db.SessionDecisionDiscussContextID(a, 4), key(discuss), "a decision's Discuss chat follows its workbench")
	assert.Equal(t, as+":f"+strconv.FormatInt(bHome, 10)+":main", key(home), "B's home is a folder of A now")
	assert.Equal(t, as+":f"+strconv.FormatInt(bHome, 10)+":wt/fix", key(folder))
	assert.Equal(t, as+":main", key(mine), "A's own thread untouched")
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ?`,
		fmt.Sprintf("owner_ask_explain.%s:9.%d", as, explain)), "the draft follows its chat to A")
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ?`, longerDraft),
		"a longer id with B's leading digits is untouched")
	assert.Equal(t, 0, countRows(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ?`, explainDraft))
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ?`,
		fmt.Sprintf("owner_ask_explain.%s:9:q2.%d", as, explainItem)), "the item chat's draft follows it to A")
	assert.Equal(t, 0, countRows(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ?`, explainItemDraft))
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ?`,
		fmt.Sprintf("session_decision_discuss.%s:4.%d", as, discuss)), "the Discuss chat's draft follows it to A")
	assert.Equal(t, 0, countRows(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ?`, discussDraft))
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ? AND text = 'and B?'`, setupDraft),
		"the Inbox setup's kept words stay")
}

// The unsent words of every chat keyed by the workbench id move with it: the
// Desktop saves them under "<context type>.<context id>.<conversation>", and
// a row left on B's key is words nobody can find.
func TestMergeMovesTheUnsentWordsOfItsChats(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	bHome := homeOf(t, d, b).ID
	save := func(key, text string) {
		_, err := d.Exec(`INSERT INTO chat_queued_drafts (surface_key, text, at) VALUES (?, ?, 1)`, key, text)
		require.NoError(t, err)
	}
	moves := []struct{ name, from, into string }{
		{"code question", "code_question.%d:src/main.go:12.31", "code_question.%d:src/main.go:12.31"},
		{"spec review thread", "spec_review_thread.%d:7:ag:2.32", "spec_review_thread.%d:7:ag:2.32"},
		{"ask explain", "owner_ask_explain.%d:9:q2.33", "owner_ask_explain.%d:9:q2.33"},
		{"discuss", "session_decision_discuss.%d:4.34", "session_decision_discuss.%d:4.34"},
		{"reviewer, B's home", "review_reviewer.%d:release/1.2.35", fmt.Sprintf("review_reviewer.%%d:f%d:release/1.2.35", bHome)},
		{"reviewer, a folder", "review_reviewer.%d:f77:wt/fix.36", "review_reviewer.%d:f77:wt/fix.36"},
	}
	for _, m := range moves {
		save(fmt.Sprintf(m.from, b), m.name)
		// A bench whose id only starts with B's digits.
		save(fmt.Sprintf(m.from, b*10+1), "longer")
	}
	// A row already on the new key is a leftover: a conversation has one chat, and it was B's until now.
	save(fmt.Sprintf(moves[0].into, a), "leftover")
	save(fmt.Sprintf("review_reviewer.%d:main.40", a), "A's own")
	save(fmt.Sprintf("target.%d:1.41", b), "another kind")

	_, err := Merge(ctx, d, b, a, nil)
	require.NoError(t, err)
	text := func(key string) string {
		var v string
		err := d.QueryRow(`SELECT text FROM chat_queued_drafts WHERE surface_key = ?`, key).Scan(&v)
		if errors.Is(err, sql.ErrNoRows) {
			return ""
		}
		require.NoError(t, err)
		return v
	}
	for _, m := range moves {
		assert.Equal(t, m.name, text(fmt.Sprintf(m.into, a)), m.name)
		assert.Empty(t, text(fmt.Sprintf(m.from, b)), m.name)
		assert.Equal(t, "longer", text(fmt.Sprintf(m.from, b*10+1)), m.name)
	}
	assert.Equal(t, "A's own", text(fmt.Sprintf("review_reviewer.%d:main.40", a)))
	assert.Equal(t, "another kind", text(fmt.Sprintf("target.%d:1.41", b)))
}

// An ask's questions and checklist key its "Not clear?" item chats by
// position (spec 2026-11-27 D3/D18): the merge moves a question ask and a
// check ask without touching their payload.
func TestMergeLeavesQuestionAndCheckPayloadsAsTheyWere(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	payloads := map[string]string{
		"question": `{"questions":[{"id":"1","text":"Which DB?","options":["a","b"]},{"id":"pick-db","text":"Why?"}]}`,
		// A stray other_bench naming B: only folder asks' are rewritten.
		"check": fmt.Sprintf(`{"checklist":[{"id":"1","text":"Open the app"},{"id":"2","text":"Click  Save"}],"other_bench":{"id":%d}}`, b),
	}
	ids := map[string]int64{}
	for kind, payload := range payloads {
		res, err := d.Exec(`INSERT INTO owner_asks (project_id, kind, title, payload) VALUES (?, ?, 't', ?)`, b, kind, payload)
		require.NoError(t, err)
		ids[kind], err = res.LastInsertId()
		require.NoError(t, err)
	}

	_, err := Merge(ctx, d, b, a, nil)
	require.NoError(t, err)
	for kind, id := range ids {
		var got string
		var wb int64
		require.NoError(t, d.QueryRow(`SELECT payload, project_id FROM owner_asks WHERE id = ?`, id).Scan(&got, &wb))
		assert.Equal(t, a, wb, kind)
		assert.Equal(t, payloads[kind], got, "the %s ask's payload is byte for byte as filed", kind)
	}
}

// Spec §7 "crash mid-move": a failure on any table rolls the whole merge
// back.
func TestMergeIsAllOrNothing(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	parent := insertTarget(t, d, b, "parent", "todo", 0, 0)
	insertTarget(t, d, b, "child", "done", parent, 0)
	insertColumn(t, d, b, "todo", "Later", 0)
	bs := strconv.FormatInt(b, 10)
	_, err := d.Exec(`INSERT INTO agent_actions (tool, args_json, context_type, context_id) VALUES ('update_target', '{}', 'project', ?)`, bs)
	require.NoError(t, err)
	setGoal(t, d, a, "A's goal")
	setGoal(t, d, b, "B's goal")
	require.NoError(t, d.SetWorktreeCleanupMode(ctx, b, db.CleanupLeave))
	_, _, err = d.AddCacheFolder(ctx, b, db.CacheFolderRow{Path: ".derived", State: db.CacheFolderAdded, AddedBy: db.CacheAddedByOwner})
	require.NoError(t, err)
	t.Cleanup(func() { mergeStepHook = nil })
	// The same bench is merged again and again, failing one table later
	// each time: every earlier table had moved when it fails.
	var steps []string
	for _, t := range mergeTables {
		steps = append(steps, t.table)
	}
	steps = append(steps, chatContextsStep, watchmanGoalStep)
	for _, step := range steps {
		mergeStepHook = func(table string) error {
			if table == step {
				return errors.New("injected")
			}
			return nil
		}
		_, err := Merge(ctx, d, b, a, nil)
		require.ErrorContains(t, err, "injected", step)
		_, err = d.GetWorkbench(b)
		require.NoError(t, err, step)
		assert.Equal(t, 2, countRows(t, d, `SELECT COUNT(*) FROM targets WHERE project_id = ?`, b), step)
		assert.Equal(t, "done", readTarget(t, d, parent).status, step)
		assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM workbench_folders WHERE workbench_id = ?`, b), step)
		assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM workbench_board_columns WHERE project_id = ?`, b), step)
		assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'trigger' AND name = ?`, rollupTrigger), step)
		assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM agent_actions WHERE context_type = 'project' AND context_id = ?`, bs), step)
		assert.Equal(t, map[int64]string{a: "A's goal", b: "B's goal"}, goalRows(t, d), step)
		assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM workbench_cache_folders WHERE workbench_id = ?`, b), step)
		assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM projects WHERE id = ? AND worktree_cleanup IS NULL`, a), step)
	}
}

func TestMergeReinstallsWorktreesOfMovedSessions(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	bDir := dir(t, "tools")
	b := bench(t, d, "tools", bDir)
	// A linked worktree of B's folder: its .git file names <bDir>/.git/worktrees/<name>.
	worktree := func(path, main string) string {
		require.NoError(t, os.MkdirAll(path, 0o755))
		name := filepath.Base(path)
		require.NoError(t, os.WriteFile(filepath.Join(path, ".git"), []byte("gitdir: "+filepath.Join(main, ".git", "worktrees", name)+"\n"), 0o644))
		return path
	}
	wt := worktree(filepath.Join(bDir, ".claude", "worktrees", "fix-login"), bDir)
	elsewhere := worktree(dir(t, "elsewhere", "tools-wt"), bDir) // outside the folder, still B's repository
	gone := filepath.Join(bDir, ".claude", "worktrees", "gone")
	unrelated := dir(t, "other-repo") // a repository a session merely touched
	require.NoError(t, os.MkdirAll(filepath.Join(unrelated, ".git"), 0o755))
	removed := dir(t, "old-folder") // a folder that left B's bench
	_, err := d.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name, removed_at)
		VALUES (?, ?, 5, 'owner', 'old-folder', '2026-11-01T00:00:00Z')`, b, removed)
	require.NoError(t, err)

	sess := seedSession(t, d, homeOf(t, d, b))
	_, err = d.Exec(`UPDATE terminal_sessions SET folder_path = ?, finished_at = '2026-11-01T00:00:00.000Z' WHERE id = ?`, wt, sess)
	require.NoError(t, err)
	other := seedSession(t, d, homeOf(t, d, b))
	_, err = d.Exec(`UPDATE terminal_sessions SET folder_path = ?, finished_at = '2026-11-01T00:00:00.000Z' WHERE id = ?`, removed, other)
	require.NoError(t, err)
	for _, root := range []string{elsewhere, gone, bDir, unrelated} {
		_, err = d.Exec(`INSERT INTO terminal_session_worktrees (session_id, root, first_at) VALUES (?, ?, '2026-11-01T00:00:00.000Z')`, sess, root)
		require.NoError(t, err)
	}

	rep, err := Merge(ctx, d, b, a, nil)
	require.NoError(t, err)
	require.NotEmpty(t, rep.Reinstall)
	assert.Equal(t, bDir, rep.Reinstall[0], "the moved folder first")
	assert.ElementsMatch(t, []string{bDir, wt, elsewhere}, rep.Reinstall,
		"the moved folder and its existing worktrees only: not a gone one, another repository or a removed folder")
}

func TestMergeRefusesItself(t *testing.T) {
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	_, err := Merge(context.Background(), d, a, a, nil)
	refusal(t, err, CodeAlreadyHere)
}

func TestMergeOfAMissingBench(t *testing.T) {
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	_, err := Merge(context.Background(), d, a+100, a, nil)
	require.ErrorIs(t, err, db.ErrWorkbenchNotFound)
	_, err = Merge(context.Background(), d, a, a+100, nil)
	require.ErrorIs(t, err, db.ErrWorkbenchNotFound)
	_, err = d.GetWorkbench(a)
	require.NoError(t, err)
}

// A chat's proposal of a workbench tool pins its bench in args_json, not in
// its context. On a merge a pending or approved one naming B closes as
// failed with the reason, its arguments unchanged (AGENT-07: approval binds
// the args the owner saw); an executing row is left to its Apply; a decided
// row, a row naming another bench, a session row and a non-workbench tool's
// row (save_automation) are not touched.
func TestMergeClosesOpenChatProposals(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	other := bench(t, d, "misc", dir(t, "misc"))
	insert := func(tool, surface, args, status string) int64 {
		res, err := d.Exec(`INSERT INTO agent_actions (tool, args_json, surface, context_type, context_id, status)
			VALUES (?, ?, ?, '', '', ?)`, tool, args, surface, status)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	pinned := func(wb int64) string { return fmt.Sprintf(`{"target_id":5,"status":"done","workbench_id":%d}`, wb) }
	pending := insert("update_target", "main", pinned(b), "pending")
	approved := insert("ask_owner", "target", pinned(b), "approved")
	executing := insert("update_target", "main", pinned(b), "executing")
	applied := insert("update_target", "main", pinned(b), "applied")
	elsewhere := insert("update_target", "main", pinned(other), "pending")
	unpinned := insert("update_target", "main", `{"target_id":5,"status":"done"}`, "pending")
	saveAutomation := insert("save_automation", "main", fmt.Sprintf(`{"slug":"x","recipe_text":"y","workbench_id":%d}`, b), "pending")
	automationRun := insert("update_target", "automation", pinned(b), "pending")

	// The hook reads the row from another connection: it sees "failed" only
	// once the merge committed.
	heard := map[string]string{}
	d.SetApprovalHook(func(ref string) {
		var status string
		_, id, err := db.ParseApprovalRef(ref)
		require.NoError(t, err)
		require.NoError(t, d.QueryRow(`SELECT status FROM agent_actions WHERE id = ?`, id).Scan(&status))
		heard[ref] = status
	})
	t.Cleanup(func() { d.SetApprovalHook(nil) })

	rep, err := Merge(ctx, d, b, a, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []int64{pending, approved}, rep.ClosedActions)
	assert.Equal(t, map[string]string{db.ActionRef(pending): "failed", db.ActionRef(approved): "failed"}, heard,
		"the approval hook hears of each closed row after the commit")
	var awaiting int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM agent_actions WHERE id IN (?, ?) AND `+db.AwaitingOwnerClause(),
		pending, approved).Scan(&awaiting))
	assert.Zero(t, awaiting, "a closed row waits on no one (Needs approval)")
	for _, id := range []int64{pending, approved} {
		r, err := d.GetAgentAction(id)
		require.NoError(t, err)
		assert.NotEmpty(t, r.AppliedAt, "the next turn's ACTIONS block reads applied_at")
		assert.NotEmpty(t, r.DismissedAt, "settled: no Retry")
	}
	type row struct{ args, status, errText string }
	read := func(id int64) row {
		var r row
		require.NoError(t, d.QueryRow(`SELECT args_json, status, error FROM agent_actions WHERE id = ?`, id).
			Scan(&r.args, &r.status, &r.errText))
		return r
	}
	for _, id := range []int64{pending, approved} {
		r := read(id)
		assert.Equal(t, "failed", r.status)
		assert.Contains(t, r.errText, fmt.Sprintf("workbench %d (tools) was merged into workbench %d (acme); ask the chat again", b, a))
		assert.JSONEq(t, pinned(b), r.args, "never re-pinned")
	}
	assert.Equal(t, row{pinned(b), "executing", ""}, read(executing), "left to its Apply")
	assert.Equal(t, row{pinned(b), "applied", ""}, read(applied))
	assert.Equal(t, row{pinned(other), "pending", ""}, read(elsewhere))
	assert.Equal(t, "pending", read(unpinned).status)
	assert.Equal(t, row{fmt.Sprintf(`{"slug":"x","recipe_text":"y","workbench_id":%d}`, b), "pending", ""}, read(saveAutomation))
	assert.Equal(t, "pending", read(automationRun).status)
}

// The decisions journal (00219) follows its sessions: a decision recorded on
// the merged-away bench ends on the survivor, row and id intact.
func TestMergeMovesSessionDecisions(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	session, err := d.CreateTerminalSession(ctx, db.NewTerminalSession{WorkbenchID: b, Kind: "shell", Title: "Work", FolderPath: "/tmp"})
	require.NoError(t, err)
	id, _, err := d.InsertSessionDecision(ctx, db.SessionDecisionInsert{
		WorkbenchID: b, SessionID: session, DecidedBy: "agent", Decision: "Use the queue"})
	require.NoError(t, err)

	_, err = Merge(ctx, d, b, a, nil)
	require.NoError(t, err)

	got, err := d.GetSessionDecision(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, a, got.WorkbenchID)
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM session_decisions`))
}

// The push queue (00275) moves whole: a waiting save, a deletion whose
// automation is gone, and a settled row, which holds what is known about main.
func TestMergeMovesTheAutomationPushes(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	bDir := dir(t, "tools")
	b := bench(t, d, "tools", bDir)
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	recipe := func(slug string) *db.Automation {
		t.Helper()
		id, err := d.UpsertAutomationIndex(db.Automation{
			Slug: slug, Scope: "workbench", ProjectID: b, Path: filepath.Join(bDir, ".watchtower", "automations", slug+".md"),
			Name: slug, TriggerKind: "manual", RecipeText: slug, ContentHash: "c", ApprovalHash: "h",
		})
		require.NoError(t, err)
		require.NoError(t, d.ConfirmAutomation(id, db.AutomationSeen{ApprovalHash: "h", ContentHash: "c", SavedHere: true}, db.NoPushBase, now))
		got, err := d.GetAutomation(id)
		require.NoError(t, err)
		return got
	}
	recipe("waiting")
	deleted, settled := recipe("deleted"), recipe("settled")
	require.NoError(t, d.DeleteIdleAutomation(deleted.ID, db.NoPushBase, now))
	read, err := d.GetAutomationPush(settled.Path)
	require.NoError(t, err)
	ok, err := d.FinishAutomationPush(*read, db.AutomationPushResult{
		State: db.PushPushed, PushedBlob: "blob", PushedCommit: "commit", Synced: true}, now)
	require.NoError(t, err)
	require.True(t, ok)
	want, err := d.ListAutomationPushes()
	require.NoError(t, err)
	require.Len(t, want, 3)
	for i := range want {
		want[i].WorkbenchID = a
	}

	_, err = Merge(ctx, d, b, a, nil)
	require.NoError(t, err)

	got, err := d.ListAutomationPushes()
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

// SDEC-02: the merge re-keys the decisions journal and never deletes from it,
// so its mergeTables entry must be the plain re-key (opDrop and opDedupe
// delete rows). The db-side guard scans SQL text, which the generic UPDATE
// loop never names; this pins the op.
func TestSDEC02_MergeRekeysSessionDecisions(t *testing.T) {
	found := false
	for _, m := range mergeTables {
		if m.table != "session_decisions" {
			continue
		}
		found = true
		assert.Equal(t, "workbench_id", m.column)
		assert.Equal(t, opMove, m.op, "a decision is re-keyed, never dropped or deduped (SDEC-02)")
	}
	assert.True(t, found, "mergeTables has a session_decisions entry")
}

// watchmanFinalItem queues an umbrella's final merge item for target on
// workbench wb with a NULL folder (the home folder).
func watchmanFinalItem(t *testing.T, d *db.DB, wb, target int64) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, target_id, kind, ref_kind, ref_id, question, created_at)
		VALUES (?, ?, 'merge', 'target', ?, 'feature/x', '2026-12-01T09:00:00Z')`, wb, target, target)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

// A merge pins B's Watchman items that name B's home by NULL to that folder,
// as it pins B's targets (#2568 X3): on A, NULL would read as A's home, and
// a final item of a target pinned to B's home would read as moved.
func TestMergePinsWatchmanItemsToBsHome(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	bHome := homeOf(t, d, b)
	target := insertTarget(t, d, b, "umbrella", "todo", 0, 0)
	item := watchmanFinalItem(t, d, b, target)
	moved, err := d.WatchmanFinalFolderMoved(ctx, item)
	require.NoError(t, err)
	require.False(t, moved)

	_, err = Merge(ctx, d, b, a, nil)
	require.NoError(t, err)

	var folder sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT workbench_folder_id FROM watchman_items WHERE id = ?`, item).Scan(&folder))
	assert.Equal(t, sql.NullInt64{Int64: bHome.ID, Valid: true}, folder, "pinned to B's former home")
	moved, err = d.WatchmanFinalFolderMoved(ctx, item)
	require.NoError(t, err)
	assert.False(t, moved, "no false folder drift after the merge")
}

// D15: a merge never loosens a project's Watchman setting — the survivor
// keeps the stricter auto_merge of the two; with one row only, it survives
// (no row is all, the loosest).
func TestMergeWorkbench_WatchmanSettingsStricterWins(t *testing.T) {
	ctx := context.Background()
	const fromAt, intoAt = "2026-12-09T09:00:00.000000000Z", "2026-12-09T10:00:00.000000000Z"
	for _, tc := range []struct {
		name       string
		from, into string // "-" = no row; "" is a stored empty value
		want       string // "-" = no row on the survivor
		wantAt     string // the survivor row's updated_at: the winner's own
	}{
		{"from stricter", "off", "all", "off", fromAt},
		{"into stricter", "all", "umbrella", "umbrella", intoAt},
		{"from umbrella into all", "umbrella", "all", "umbrella", fromAt},
		{"equal", "umbrella", "umbrella", "umbrella", intoAt},
		{"only from", "off", "-", "off", fromAt},
		{"only into", "-", "umbrella", "umbrella", intoAt},
		{"only from, all is dropped (ask #2360)", "all", "-", "-", ""},
		{"garbled from reads off", "bogus", "all", "off", fromAt},
		{"empty into reads off", "umbrella", "", "off", intoAt},
		{"neither", "-", "-", "-", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := testDB(t)
			a := bench(t, d, "acme-web", dir(t, "acme-web"))
			b := bench(t, d, "tools", dir(t, "tools"))
			for _, r := range []struct {
				wb    int64
				v, at string
			}{{b, tc.from, fromAt}, {a, tc.into, intoAt}} {
				if r.v == "-" {
					continue
				}
				_, err := d.Exec(`INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at)
					VALUES (?, 'auto_merge', ?, ?)`, r.wb, r.v, r.at)
				require.NoError(t, err)
			}
			_, err := Merge(ctx, d, b, a, nil)
			require.NoError(t, err)
			s, err := db.WatchmanEffectiveSettings(d, a)
			require.NoError(t, err)
			if tc.want == "-" {
				assert.Equal(t, db.WatchmanSetting{Value: "all", Source: "default"}, s.Values["auto_merge"])
			} else {
				assert.Equal(t, db.WatchmanSetting{Value: tc.want, Source: "project"}, s.Values["auto_merge"])
				var at string
				require.NoError(t, d.QueryRow(`SELECT updated_at FROM watchman_project_settings WHERE workbench_id = ? AND key = 'auto_merge'`, a).Scan(&at))
				assert.Equal(t, tc.wantAt, at, "a merge is not a save: LastSaved must not move")
			}
			assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM watchman_project_settings WHERE workbench_id = ?`, b))
		})
	}
}

// setGoal stores workbench wb's Watchman project goal.
func setGoal(t *testing.T, d *db.DB, wb int64, text string) {
	t.Helper()
	require.NoError(t, d.SetWatchmanInstruction("workbench", wb, text))
}

// goalRows is every workbench goal row as ref_id -> text.
func goalRows(t *testing.T, d *db.DB) map[int64]string {
	t.Helper()
	rows, err := d.Query(`SELECT ref_id, text FROM watchman_instructions WHERE scope = 'workbench'`)
	require.NoError(t, err)
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var text string
		require.NoError(t, rows.Scan(&id, &text))
		out[id] = text
	}
	require.NoError(t, rows.Err())
	return out
}

// #2727 §2: B's goal moves to an A that has none.
func TestMergeMovesTheWatchmanGoal(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	setGoal(t, d, b, "Ship the importer.")
	_, err := d.Exec(`UPDATE watchman_instructions SET updated_at = '2026-01-01T00:00:00Z'`)
	require.NoError(t, err)

	rep, err := Merge(ctx, d, b, a, nil)
	require.NoError(t, err)
	assert.Equal(t, GoalMoved, rep.GoalMerged)
	assert.Equal(t, map[int64]string{a: "Ship the importer."}, goalRows(t, d))
	var updated string
	require.NoError(t, d.QueryRow(`SELECT updated_at FROM watchman_instructions WHERE scope = 'workbench' AND ref_id = ?`, a).Scan(&updated))
	assert.NotEqual(t, "2026-01-01T00:00:00Z", updated, "the move stamps updated_at")
}

// #2727 §2: when both have a goal, A's row holds A's text, a blank line, the
// label and B's text; B's row is gone.
func TestMergeAppendsTheWatchmanGoal(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	setGoal(t, d, a, "Finish the ticket: green CI, merged PR.")
	setGoal(t, d, b, "Keep the CLI flags stable.")
	_, err := d.Exec(`UPDATE watchman_instructions SET updated_at = '2026-01-01T00:00:00Z'`)
	require.NoError(t, err)

	rep, err := Merge(ctx, d, b, a, nil)
	require.NoError(t, err)
	assert.Equal(t, GoalAppended, rep.GoalMerged)
	assert.Equal(t, map[int64]string{a: "Finish the ticket: green CI, merged PR.\n\nFrom workbench tools:\nKeep the CLI flags stable."}, goalRows(t, d))
	var updated string
	require.NoError(t, d.QueryRow(`SELECT updated_at FROM watchman_instructions WHERE scope = 'workbench' AND ref_id = ?`, a).Scan(&updated))
	assert.NotEqual(t, "2026-01-01T00:00:00Z", updated, "the append stamps updated_at")
}

// Neither bench has a goal: no row, nothing reported; A's own goal stays
// as it was when B has none.
func TestMergeWithoutAWatchmanGoal(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	rep, err := Merge(ctx, d, b, a, nil)
	require.NoError(t, err)
	assert.Empty(t, rep.GoalMerged)
	assert.Empty(t, goalRows(t, d))

	c := bench(t, d, "infra", dir(t, "infra"))
	setGoal(t, d, a, "A's goal")
	rep, err = Merge(ctx, d, c, a, nil)
	require.NoError(t, err)
	assert.Empty(t, rep.GoalMerged)
	assert.Equal(t, map[int64]string{a: "A's goal"}, goalRows(t, d))
}

// #2727 §2: goals that together are over 2000 characters refuse the merge
// with goal_too_long before anything is written — targets, folders and both
// goals are as before; nothing is truncated.
func TestMergeRefusedWhenTheGoalsAreTooLong(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	tid := insertTarget(t, d, b, "work", "todo", 0, 0)
	goalA, goalB := strings.Repeat("a", 1000), strings.Repeat("b", 1000)
	setGoal(t, d, a, goalA)
	setGoal(t, d, b, goalB)

	_, err := Merge(ctx, d, b, a, nil)
	var r *Refusal
	require.ErrorAs(t, err, &r)
	assert.Equal(t, CodeGoalTooLong, r.Code)
	assert.Equal(t, "goal_too_long: The Watchman goals of acme and tools together are longer than 2000 characters — shorten one of them, then merge", r.Error())
	_, err = d.GetWorkbench(b)
	require.NoError(t, err, "B is still there")
	assert.Equal(t, b, readTarget(t, d, tid).project.Int64, "the target did not move")
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM workbench_folders WHERE workbench_id = ?`, b))
	assert.Equal(t, map[int64]string{a: goalA, b: goalB}, goalRows(t, d))
}

// The limit counts characters, not bytes: an appended goal of exactly 2000
// characters (multi-byte ones included) merges.
func TestMergeAppendsAGoalOfExactlyTheLimit(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	label := "\n\nFrom workbench tools:\n"
	goalA := strings.Repeat("я", 1000)
	goalB := strings.Repeat("b", db.WatchmanInstructionMaxRunes-1000-len(label))
	setGoal(t, d, a, goalA)
	setGoal(t, d, b, goalB)

	rep, err := Merge(ctx, d, b, a, nil)
	require.NoError(t, err)
	assert.Equal(t, GoalAppended, rep.GoalMerged)
	assert.Equal(t, map[int64]string{a: goalA + label + goalB}, goalRows(t, d))
}

// mergeSetting merges bench b into a, whose rows of key are from and into
// ("-" = none), and returns the survivor's row as stored ("-" = none).
func mergeSetting(t *testing.T, key, from, into string) (value, at string) {
	t.Helper()
	d := testDB(t)
	a := bench(t, d, "acme-web", dir(t, "acme-web"))
	b := bench(t, d, "tools", dir(t, "tools"))
	for _, r := range []struct {
		wb    int64
		v, at string
	}{{b, from, "from"}, {a, into, "into"}} {
		if r.v == "-" {
			continue
		}
		_, err := d.Exec(`INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at) VALUES (?, ?, ?, ?)`, r.wb, key, r.v, r.at)
		require.NoError(t, err)
	}
	_, err := Merge(context.Background(), d, b, a, nil)
	require.NoError(t, err)
	assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM watchman_project_settings WHERE workbench_id = ?`, b))
	err = d.QueryRow(`SELECT value, updated_at FROM watchman_project_settings WHERE workbench_id = ? AND key = ?`, a, key).Scan(&value, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return "-", ""
	}
	require.NoError(t, err)
	return value, at
}

// A review the owner kept on either bench stays his after the merge.
func TestMerge_StricterReviews(t *testing.T) {
	for _, key := range db.WatchmanReviewKeys {
		for _, tc := range []struct{ from, into, want, wantAt string }{
			{"me", "watchman", "me", "from"},
			{"watchman", "me", "me", "into"},
			{"me", "me", "me", "into"},
			{"watchman", "watchman", "watchman", "into"},
			{"bogus", "watchman", "me", "from"}, // an unlisted value reads me
		} {
			t.Run(key+" "+tc.from+" into "+tc.into, func(t *testing.T) {
				value, at := mergeSetting(t, key, tc.from, tc.into)
				assert.Equal(t, tc.want, value)
				assert.Equal(t, tc.wantAt, at)
			})
		}
	}
}

// The surviving project's owner never chose: the merged-in bench's
// "watchman" does not choose for him, its "me" does.
func TestMerge_LoneWatchmanReviewIsDropped(t *testing.T) {
	for _, key := range db.WatchmanReviewKeys {
		for from, want := range map[string]string{"watchman": "-", "me": "me", "bogus": "bogus"} {
			t.Run(key+" "+from, func(t *testing.T) {
				value, _ := mergeSetting(t, key, from, "-")
				assert.Equal(t, want, value)
			})
		}
		t.Run(key+" only into", func(t *testing.T) {
			value, _ := mergeSetting(t, key, "-", "watchman")
			assert.Equal(t, "watchman", value, "the survivor's own choice stands")
		})
	}
	// "Watchman merges everything" does not choose for him either (ask
	// #2360); a stricter lone choice still moves.
	for from, want := range map[string]string{"all": "-", "umbrella": "umbrella", "off": "off"} {
		value, _ := mergeSetting(t, "auto_merge", from, "-")
		assert.Equal(t, want, value, "lone auto_merge %q", from)
	}
	value, _ := mergeSetting(t, "auto_merge", "-", "all")
	assert.Equal(t, "all", value, "the survivor's own choice stands")
}

// A bench with no parallel_sessions row runs three sessions of a goal at once:
// a lone larger number does not raise that on the survivor, a lone smaller one
// lowers it.
func TestMerge_LoneParallelSessionsAboveTheDefaultIsDropped(t *testing.T) {
	for from, want := range map[string]string{"1": "1", "2": "2", "3": "3", "4": "-", "5": "-", "6": "-"} {
		value, _ := mergeSetting(t, "parallel_sessions", from, "-")
		assert.Equal(t, want, value, "lone %s", from)
	}
	value, _ := mergeSetting(t, "parallel_sessions", "-", "6")
	assert.Equal(t, "6", value, "the survivor's own choice stands")
	value, _ = mergeSetting(t, "parallel_sessions", "5", "6")
	assert.Equal(t, "5", value, "both stored: the stricter one")
}

// The orchestrator chat is keyed by the bare workbench id: a merge moves it
// when the surviving bench has none and otherwise drops the merged bench's,
// with its pending actions rejected (never a card that acts on the wrong
// project).
func TestMerge_OrchestratorChat(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T, fromChat, intoChat bool) (d *db.DB, from, into, fromConv, intoConv, fromAction int64) {
		t.Helper()
		d = testDB(t)
		into = bench(t, d, "acme", dir(t, "acme"))
		from = bench(t, d, "tools", dir(t, "tools"))
		chat := func(wb int64) int64 {
			res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
				VALUES ('', ?, ?, 0, 0)`, db.OrchestratorContextType, strconv.FormatInt(wb, 10))
			require.NoError(t, err)
			id, err := res.LastInsertId()
			require.NoError(t, err)
			_, err = d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at) VALUES (?, 'user', 'hi', 1)`, id)
			require.NoError(t, err)
			require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
				return db.InsertOrchestratorTurnTx(tx, "hub-"+strconv.FormatInt(wb, 10), id, 1, db.OrchestratorTurnAccess{}, time.Now())
			}))
			return id
		}
		if fromChat {
			fromConv = chat(from)
		}
		if intoChat {
			intoConv = chat(into)
		}
		res, err := d.Exec(`INSERT INTO agent_actions (tool, args_json, surface, context_type, context_id, status)
			VALUES ('stop_session', '{}', 'orchestrator', 'orchestrator', ?, 'pending')`, strconv.FormatInt(from, 10))
		require.NoError(t, err)
		fromAction, err = res.LastInsertId()
		require.NoError(t, err)
		_, err = d.ExecContext(ctx, `INSERT INTO orchestrator_now (workbench_id, body, trigger, built_at, finished_ids)
			VALUES (?, 'from now', 't', ?, '[]')`, from, time.Now().UTC().Format(time.RFC3339))
		require.NoError(t, err)
		_, err = d.ExecContext(ctx, `INSERT INTO orchestrator_now (workbench_id, body, trigger, built_at, finished_ids)
			VALUES (?, 'into now', 't', ?, '[]')`, into, time.Now().UTC().Format(time.RFC3339))
		require.NoError(t, err)
		return d, from, into, fromConv, intoConv, fromAction
	}
	convContext := func(t *testing.T, d *db.DB, conv int64) (string, bool) {
		var s string
		err := d.QueryRow(`SELECT context_id FROM chat_conversations WHERE id = ?`, conv).Scan(&s)
		if errors.Is(err, sql.ErrNoRows) {
			return "", false
		}
		require.NoError(t, err)
		return s, true
	}

	t.Run("only from has a chat", func(t *testing.T) {
		d, from, into, fromConv, _, action := setup(t, true, false)
		report, err := Merge(ctx, d, from, into, nil)
		require.NoError(t, err)
		got, ok := convContext(t, d, fromConv)
		require.True(t, ok)
		assert.Equal(t, strconv.FormatInt(into, 10), got)
		var status, actCtx, reason string
		require.NoError(t, d.QueryRow(`SELECT status, context_id, error FROM agent_actions WHERE id = ?`, action).Scan(&status, &actCtx, &reason))
		assert.Equal(t, "rejected", status, "an open action is closed, not moved: its approval hash omits the bench")
		assert.Equal(t, strconv.FormatInt(from, 10), actCtx)
		assert.Contains(t, reason, "was merged into")
		assert.Contains(t, report.ClosedActions, action)
		assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, fromConv))
		assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM orchestrator_turns WHERE conversation_id = ?`, fromConv))
		assert.Equal(t, 0, countRows(t, d, `SELECT COUNT(*) FROM orchestrator_now WHERE workbench_id = ?`, from))
		assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM orchestrator_now WHERE workbench_id = ?`, into))
	})

	t.Run("both have one", func(t *testing.T) {
		d, from, into, fromConv, intoConv, action := setup(t, true, true)
		report, err := Merge(ctx, d, from, into, nil)
		require.NoError(t, err)
		assert.Contains(t, report.ClosedActions, action)
		_, ok := convContext(t, d, fromConv)
		assert.False(t, ok, "from's chat is deleted")
		got, ok := convContext(t, d, intoConv)
		require.True(t, ok)
		assert.Equal(t, strconv.FormatInt(into, 10), got)
		assert.Equal(t, 0, countRows(t, d, `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, fromConv))
		assert.Equal(t, 0, countRows(t, d, `SELECT COUNT(*) FROM orchestrator_turns WHERE conversation_id = ?`, fromConv))
		assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM orchestrator_turns WHERE conversation_id = ?`, intoConv))
		var status string
		require.NoError(t, d.QueryRow(`SELECT status FROM agent_actions WHERE id = ?`, action).Scan(&status))
		assert.Equal(t, "rejected", status)
		assert.Equal(t, 0, countRows(t, d, `SELECT COUNT(*) FROM orchestrator_now WHERE workbench_id = ?`, from))
		assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM orchestrator_now WHERE workbench_id = ?`, into))
	})
}

// The agent bus (00236): a claim both benches hold stays with the surviving
// bench's holder; the merged bench's other claims move.
func TestMerge_ClaimsKeepIntosHolder(t *testing.T) {
	d := testDB(t)
	a := bench(t, d, "acme-web", dir(t, "acme-web"))
	b := bench(t, d, "tools", dir(t, "tools"))
	sa, sb := seedSession(t, d, homeOf(t, d, a)), seedSession(t, d, homeOf(t, d, b))
	_, err := d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-11-01T00:00:00.000Z' WHERE id IN (?, ?)`, sa, sb)
	require.NoError(t, err)
	for _, r := range []struct {
		wb, sess int64
		key      string
	}{{a, sa, "migration:00232"}, {b, sb, "migration:00232"}, {b, sb, "port:8080"}} {
		_, err := d.Exec(`INSERT INTO session_claims (workbench_id, key, session_id) VALUES (?, ?, ?)`, r.wb, r.key, r.sess)
		require.NoError(t, err)
	}

	_, err = Merge(context.Background(), d, b, a, nil)
	require.NoError(t, err)

	var holder int64
	require.NoError(t, d.QueryRow(`SELECT session_id FROM session_claims WHERE workbench_id = ? AND key = 'migration:00232'`, a).Scan(&holder))
	assert.Equal(t, sa, holder)
	assert.Equal(t, 2, countRows(t, d, `SELECT COUNT(*) FROM session_claims WHERE workbench_id = ?`, a))
	assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM session_claims WHERE workbench_id = ?`, b))
}

// The stricter wake switch wins; no row counts as on.
func TestMerge_WakeSwitchKeepsOff(t *testing.T) {
	for _, tc := range []struct{ from, into, want string }{
		{"off", "on", "off"},
		{"on", "off", "off"},
		{"on", "on", "on"},
		{"off", "-", "off"},
		{"on", "-", "on"},
		{"-", "off", "off"},
	} {
		d := testDB(t)
		a := bench(t, d, "acme-web", dir(t, "acme-web"))
		b := bench(t, d, "tools", dir(t, "tools"))
		for _, r := range []struct {
			wb int64
			v  string
		}{{b, tc.from}, {a, tc.into}} {
			if r.v == "-" {
				continue
			}
			_, err := d.Exec(`INSERT INTO workbench_bus_settings (workbench_id, agent_wakes) VALUES (?, ?)`, r.wb, r.v)
			require.NoError(t, err)
		}
		_, err := Merge(context.Background(), d, b, a, nil)
		require.NoError(t, err)
		var got string
		require.NoError(t, d.QueryRow(`SELECT agent_wakes FROM workbench_bus_settings WHERE workbench_id = ?`, a).Scan(&got))
		assert.Equal(t, tc.want, got, "from %s into %s", tc.from, tc.into)
	}
}

// The agent bus (00236): once both benches' posts share a channel, a cursor
// past a session's own newest post must not hide the other bench's older
// posts; a channel only one side had keeps its cursor.
func TestMerge_ChannelCursorsRewindToMovedPosts(t *testing.T) {
	d := testDB(t)
	a := bench(t, d, "acme-web", dir(t, "acme-web"))
	b := bench(t, d, "tools", dir(t, "tools"))
	sa, sb := seedSession(t, d, homeOf(t, d, a)), seedSession(t, d, homeOf(t, d, b))
	_, err := d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-11-01T00:00:00.000Z' WHERE id IN (?, ?)`, sa, sb)
	require.NoError(t, err)
	post := func(wb int64, channel string) int64 {
		res, err := d.Exec(`INSERT INTO channel_posts (workbench_id, channel, text) VALUES (?, ?, 'x')`, wb, channel)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	bOld := post(b, "bench")
	aNew := post(a, "bench")
	bLater := post(b, "bench")
	aOnly := post(a, "group:ui")
	for _, c := range []struct {
		sess    int64
		channel string
		last    int64
	}{{sa, "bench", aNew}, {sb, "bench", bLater}, {sa, "group:ui", aOnly}} {
		_, err := d.Exec(`INSERT INTO channel_cursors (session_id, channel, last_id) VALUES (?, ?, ?)`, c.sess, c.channel, c.last)
		require.NoError(t, err)
	}
	// A goal's Watchman chat has cursors of its own (00278), under the same rule.
	goal := func(wb int64) int64 {
		res, err := d.Exec(`INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('goal', '2026-01-01', '2026-12-31', ?)`, wb)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	ga, gb := goal(a), goal(b)
	own := fmt.Sprintf("target:%d", ga)
	_, err = d.Exec(`INSERT INTO watchman_channel_cursors (goal_target_id, workbench_id, channel, last_id)
		VALUES (?1, ?6, 'bench', ?2), (?3, ?7, 'bench', ?4), (?1, ?6, ?5, 9)`, ga, aNew, gb, bLater, own, a, b)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE channel_posts SET from_watchman = 1, watchman_goal_id = ? WHERE id = ?`, gb, bLater)
	require.NoError(t, err)

	_, err = Merge(context.Background(), d, b, a, nil)
	require.NoError(t, err)

	cursor := func(sess int64, channel string) int64 {
		var last int64
		require.NoError(t, d.QueryRow(`SELECT last_id FROM channel_cursors WHERE session_id = ? AND channel = ?`, sess, channel).Scan(&last))
		return last
	}
	// A's session read up to its own post: B's older post is unread again.
	assert.Equal(t, bOld-1, cursor(sa, "bench"))
	// B's session read up to B's later post: A's oldest post is aNew, so its
	// cursor drops to just before it.
	assert.Equal(t, aNew-1, cursor(sb, "bench"))
	// A channel only A had posts in is unchanged.
	assert.Equal(t, aOnly, cursor(sa, "group:ui"))
	goalCursor := func(goal int64, channel string) int64 {
		var last int64
		require.NoError(t, d.QueryRow(`SELECT last_id FROM watchman_channel_cursors WHERE goal_target_id = ? AND channel = ?`, goal, channel).Scan(&last))
		return last
	}
	assert.Equal(t, bOld-1, goalCursor(ga, "bench"))
	assert.Equal(t, aNew-1, goalCursor(gb, "bench"))
	assert.Equal(t, int64(9), goalCursor(ga, own))
	assert.Equal(t, 3, countRows(t, d, `SELECT COUNT(*) FROM watchman_channel_cursors WHERE workbench_id = ?`, a))
	// A Watchman post keeps the goal that wrote it.
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM channel_posts WHERE id = ? AND from_watchman = 1 AND watchman_goal_id = ?`, bLater, gb))
	assert.Equal(t, 4, countRows(t, d, `SELECT COUNT(*) FROM channel_posts WHERE workbench_id = ?`, a))
}

// TestMergeMovesTheCacheFolders: B's cache folder rows move to A; on a path
// both store (without case) A's row stays.
func TestMergeMovesTheCacheFolders(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	add := func(wb int64, path, by, label string) {
		t.Helper()
		_, _, err := d.AddCacheFolder(ctx, wb, db.CacheFolderRow{Path: path, State: db.CacheFolderAdded, AddedBy: by, SessionLabel: label})
		require.NoError(t, err)
	}
	add(a, ".cache", db.CacheAddedByOwner, "")
	add(b, ".Cache", db.CacheAddedByAgent, "B's session")
	add(b, ".derived-mobile", db.CacheAddedByAgent, "Phone tabs")
	require.NoError(t, d.SetCacheKindOff(ctx, b, "node_modules", true))

	_, err := Merge(ctx, d, b, a, nil)
	require.NoError(t, err)

	s, err := d.WorktreeCleanup(ctx, a)
	require.NoError(t, err)
	got := map[string]db.CacheFolderRow{}
	for _, r := range s.Rows {
		got[r.Path] = r
	}
	require.Len(t, got, 3)
	assert.Equal(t, db.CacheAddedByOwner, got[".cache"].AddedBy, "the survivor's row wins a shared path")
	assert.Empty(t, got[".cache"].SessionLabel)
	assert.Equal(t, "Phone tabs", got[".derived-mobile"].SessionLabel, "B's own rows move")
	assert.Equal(t, db.CacheFolderOff, got["node_modules"].State, "B's switched-off kind moves")
	assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM workbench_cache_folders WHERE workbench_id = ?`, b))
}

// TestMergeKeepsTheStricterWorktreeCleanup: the merged bench gets the mode
// that removes less, whichever bench had it (NULL = remove_merged).
func TestMergeKeepsTheStricterWorktreeCleanup(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		from, into db.WorktreeCleanupMode // "" = NULL
		want       db.WorktreeCleanupMode
	}{
		{"from stricter", db.CleanupLeave, db.CleanupCachesOnly, db.CleanupLeave},
		{"into stricter", db.CleanupCachesOnly, db.CleanupLeave, db.CleanupLeave},
		{"from over NULL", db.CleanupCachesOnly, "", db.CleanupCachesOnly},
		{"NULL from keeps into", "", db.CleanupCachesOnly, db.CleanupCachesOnly},
		{"both NULL", "", "", db.CleanupRemoveMerged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := testDB(t)
			a := bench(t, d, "acme", dir(t, "acme"))
			b := bench(t, d, "tools", dir(t, "tools"))
			for wb, m := range map[int64]db.WorktreeCleanupMode{b: tc.from, a: tc.into} {
				if m != "" {
					require.NoError(t, d.SetWorktreeCleanupMode(ctx, wb, m))
				}
			}
			_, err := Merge(ctx, d, b, a, nil)
			require.NoError(t, err)
			s, err := d.WorktreeCleanup(ctx, a)
			require.NoError(t, err)
			assert.Equal(t, tc.want, s.Mode)
		})
	}
}

// TestMergeCacheFoldersOwnerRowWins: on a path both benches store, the
// owner's row survives whichever bench had it; with the same writer the
// surviving bench's row does.
func TestMergeCacheFoldersOwnerRowWins(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name             string
		intoBy, fromBy   string
		wantBy, wantFrom string // wantFrom: the label of the winning row
	}{
		{"survivor agent, merged owner", db.CacheAddedByAgent, db.CacheAddedByOwner, db.CacheAddedByOwner, "from"},
		{"survivor owner, merged agent", db.CacheAddedByOwner, db.CacheAddedByAgent, db.CacheAddedByOwner, "into"},
		{"both agent", db.CacheAddedByAgent, db.CacheAddedByAgent, db.CacheAddedByAgent, "into"},
		{"both owner", db.CacheAddedByOwner, db.CacheAddedByOwner, db.CacheAddedByOwner, "into"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := testDB(t)
			a := bench(t, d, "acme", dir(t, "acme"))
			b := bench(t, d, "tools", dir(t, "tools"))
			_, _, err := d.AddCacheFolder(ctx, a, db.CacheFolderRow{Path: ".cache", State: db.CacheFolderAdded, AddedBy: tc.intoBy, SessionLabel: "into"})
			require.NoError(t, err)
			_, _, err = d.AddCacheFolder(ctx, b, db.CacheFolderRow{Path: ".Cache", State: db.CacheFolderAdded, AddedBy: tc.fromBy, SessionLabel: "from"})
			require.NoError(t, err)

			_, err = Merge(ctx, d, b, a, nil)
			require.NoError(t, err)
			s, err := d.WorktreeCleanup(ctx, a)
			require.NoError(t, err)
			require.Len(t, s.Rows, 1)
			assert.Equal(t, tc.wantBy, s.Rows[0].AddedBy)
			assert.Equal(t, tc.wantFrom, s.Rows[0].SessionLabel)
		})
	}
}

// TestMergeCacheFoldersOwnerOffBeatsAgentAdd: the merged bench's owner 'off'
// row beats the survivor's agent 'added' row on the same name, so the kind
// stays switched off and no agent can remove it.
func TestMergeCacheFoldersOwnerOffBeatsAgentAdd(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	_, _, err := d.AddCacheFolder(ctx, a, db.CacheFolderRow{Path: "node_modules", State: db.CacheFolderAdded, AddedBy: db.CacheAddedByAgent})
	require.NoError(t, err)
	require.NoError(t, d.SetCacheKindOff(ctx, b, "node_modules", true))

	_, err = Merge(ctx, d, b, a, nil)
	require.NoError(t, err)
	removed, err := d.RemoveCacheFolder(ctx, a, "node_modules", true)
	require.NoError(t, err)
	assert.False(t, removed)
	s, err := d.WorktreeCleanup(ctx, a)
	require.NoError(t, err)
	require.Len(t, s.Rows, 1)
	assert.Equal(t, db.CacheFolderOff, s.Rows[0].State)
	assert.Equal(t, db.CacheAddedByOwner, s.Rows[0].AddedBy)
}

// What the owner wrote in a session, how far it was read, and what an approval
// had read follow the session to the other bench.
func TestMergeMovesTheOwnersLines(t *testing.T) {
	ctx := context.Background()
	d := testDB(t)
	a := bench(t, d, "acme", dir(t, "acme"))
	b := bench(t, d, "tools", dir(t, "tools"))
	session, err := d.CreateTerminalSession(ctx, db.NewTerminalSession{WorkbenchID: b, Kind: "claude", Title: "Export", FolderPath: "/tmp", AgentSessionID: "aaaaaaaa-0000-0000-0000-000000000001"})
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-12-31T11:00:00Z' WHERE id = ?`, session) // a live one refuses the merge
	require.NoError(t, err)
	at := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	wrote := db.OwnerLine{Conv: "c1", EntryID: "u1", At: at, Text: "do not merge yet"}
	saved, err := d.SaveOwnerLines(db.OwnerSession{SessionID: session, WorkbenchID: b, Title: "Export", Since: at.Add(-time.Hour), ReadTo: at,
		FirstSavedAt: at, SavedAt: at}, nil, []db.OwnerLine{wrote})
	require.NoError(t, err)
	require.True(t, saved)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		return db.SaveOwnerReadsTx(tx, 1, b, "/tmp", "task/export", map[int64]time.Time{session: at})
	}))
	_, err = d.Exec(`INSERT INTO watchman_items (kind, ref_kind, ref_id, session_id, workbench_id, question, state, outcome, round_id, created_at)
		VALUES ('review_code', 'session', ?, ?, ?, '', 'done', 'approved', 1, '2026-12-31T10:00:00Z')`, session, session, b)
	require.NoError(t, err)

	_, err = Merge(ctx, d, b, a, nil)
	require.NoError(t, err)

	got, lines, err := d.OwnerSessionSaved(session)
	require.NoError(t, err)
	assert.Equal(t, a, got.WorkbenchID)
	assert.True(t, got.ReadTo.Equal(at), got.ReadTo)
	require.Len(t, lines, 1)
	assert.Equal(t, wrote.Text, lines[0].Text)
	read, _, err := d.OwnerApprovals(ctx, a, "/tmp", "task/export")
	require.NoError(t, err)
	assert.True(t, read[session].Equal(at), read)
	set, err := db.WatchmanMergeSet(ctx, d, db.MergeSetOf{WorkbenchID: a, SessionID: session, Branch: "task/export"})
	require.NoError(t, err)
	assert.Equal(t, []int64{session}, set)
}
