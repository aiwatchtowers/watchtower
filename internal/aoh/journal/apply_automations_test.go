package journal

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func builtinAutomation(t *testing.T, d *sql.DB, id int) {
	t.Helper()
	mustExec(t, d, `INSERT INTO automations (id, slug, scope, path, origin, builtin_id, name) VALUES (?, 'brief', 'personal', 'builtin:brief', 'builtin', 'brief', 'Brief')`, id)
}

func outputOf(t *testing.T, d *sql.DB, automation, run int, key any, title string) {
	t.Helper()
	mustExec(t, d, `INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (?, ?, 'manual', 'succeeded')`, run, automation)
	mustExec(t, d, `INSERT INTO automation_outputs (automation_id, run_id, kind, title, body, output_key) VALUES (?, ?, 'report', ?, '', ?)`, automation, run, title, key)
}

// A reference to an automation lands as the receiver's own id of the same
// automation (@automation_key), never the sender's id; a keyed living
// output updates the receiver's output of that key instead of a second one.
func TestAOHApplyAutomationRefsAndLivingOutputs(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	// The AOH's own output was shipped before (no pending change of it):
	// an unshipped one would win the merge (TestAOHAltKeyRowKeepsMergeRule).
	unlogged(t, a, `INSERT INTO automations (id, slug, scope, path, origin, builtin_id, name) VALUES (3, 'brief', 'personal', 'builtin:brief', 'builtin', 'brief', 'Brief')`)
	unlogged(t, a, `INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 3, 'manual', 'succeeded')`)
	unlogged(t, a, `INSERT INTO automation_outputs (automation_id, run_id, kind, title, body, output_key) VALUES (3, 1, 'report', 'aoh today', '', 'today')`)
	builtinAutomation(t, p, 7)
	outputOf(t, p, 7, 5, "today", "mac today")
	outputOf(t, p, 7, 6, nil, "mac feed")

	applyAll(t, a, atAOH, send(t, testWriter(p), &fakeSaver{}))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM automations`))
	assert.Equal(t, 0, count(t, a, `SELECT COUNT(*) FROM automation_runs WHERE automation_id != 3`))
	assert.Equal(t, 0, count(t, a, `SELECT COUNT(*) FROM automation_outputs WHERE automation_id != 3`))
	assert.Equal(t, "mac today", str(t, a, `SELECT title FROM automation_outputs WHERE output_key = 'today'`), "one living output, the newest")
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM automation_outputs WHERE title = 'mac feed'`))
	assert.Equal(t, 0, count(t, a, `SELECT COUNT(*) FROM handback_apply_skipped`))
}

// A peer's row matched by AltKey (a living output of the same automation
// and output_key) goes through the merge rule on the local row it updates:
// an unshipped local read of the AOH's own output survives the primary's
// older change of its own row of that key, ships, and wins on the primary
// too, so both hosts converge.
func TestAOHAltKeyRowKeepsMergeRule(t *testing.T) {
	_, saver := memZone(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	p, a := journalDB(t), aohDB(t)
	ctx := context.Background()
	builtinAutomation(t, p, 7)
	outputOf(t, p, 7, 5, "today", "mac today")
	shipAll(t, testWriter(p), saver, pack(t, testWriter(p), 1))
	unlogged(t, a, `INSERT INTO automations (id, slug, scope, path, origin, builtin_id, name) VALUES (3, 'brief', 'personal', 'builtin:brief', 'builtin', 'brief', 'Brief')`)
	unlogged(t, a, `INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 3, 'manual', 'succeeded')`)
	unlogged(t, a, `INSERT INTO automation_outputs (automation_id, run_id, kind, title, body, output_key) VALUES (3, 1, 'report', 'aoh today', '', 'today')`)
	pullApply(t, a, atAOH, saver)
	require.Equal(t, "mac today", str(t, a, `SELECT title FROM automation_outputs WHERE output_key = 'today'`))

	// The primary changes its row and ships; the AOH reads its own row
	// after that save and has not shipped yet.
	mustExec(t, p, `UPDATE automation_outputs SET title = 'mac v2' WHERE output_key = 'today'`)
	shipAll(t, testWriter(p), saver, pack(t, testWriter(p), 2))
	mustExec(t, a, `UPDATE automation_outputs SET read_at = '2026-12-01T10:05:00Z' WHERE output_key = 'today'`)
	pullApply(t, a, atAOH, saver)
	assert.Equal(t, "2026-12-01T10:05:00Z", str(t, a, `SELECT COALESCE(read_at, '') FROM automation_outputs WHERE output_key = 'today'`), "the unshipped local read survives")

	require.NoError(t, aohWriter(a).Ship(ctx, saver, pack(t, aohWriter(a), 1)[0].SeqFrom))
	pullApply(t, p, atPrimary, saver)
	row := `SELECT title || '|' || COALESCE(read_at, '') FROM automation_outputs WHERE output_key = 'today'`
	assert.Equal(t, str(t, a, row), str(t, p, row), "both hosts converge")
	assert.Equal(t, "2026-12-01T10:05:00Z", str(t, p, `SELECT COALESCE(read_at, '') FROM automation_outputs WHERE output_key = 'today'`))
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM automation_outputs WHERE output_key = 'today'`))
}

// insertOwnerRecipe inserts a personal owner recipe (journalled on d).
func insertOwnerRecipe(t *testing.T, d *sql.DB, id int, slug, text string) {
	t.Helper()
	mustExec(t, d, `INSERT INTO automations (id, slug, scope, path, name, recipe_text, content_hash, approval_hash, confirmed_hash)
		VALUES (?, ?, 'personal', '/recipes/' || ? || '.md', 'Mine', ?, 'c-' || ?, 'a-' || ?, 'a-' || ?)`, id, slug, slug, text, text, text, text)
}

// atAOHWithRecipes is the AOH as its runner builds it: its own recipe folder.
func atAOHWithRecipes(t *testing.T) ApplyHost {
	t.Helper()
	h := atAOH
	h.RecipeDir = t.TempDir()
	return h
}

// The primary's owner recipes come from its own recipe files: a row it
// lacks was deleted there, so an owner recipe the AOH ships that the
// primary does not hold is not inserted. It and the rows under it are
// skipped as 'task21', and the batch applies.
func TestAOHApplyPrimarySkipsMissingOwnerRecipe(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	insertOwnerRecipe(t, a, 4, "mine", "aoh text")
	outputOf(t, a, 4, 9, nil, "mine out")
	mustExec(t, a, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'https://example.com/1.png')`)

	applyAll(t, p, atPrimary, send(t, aohWriter(a), &fakeSaver{}))
	assert.Equal(t, 0, count(t, p, `SELECT COUNT(*) FROM automations`))
	assert.Equal(t, 0, count(t, p, `SELECT COUNT(*) FROM automation_outputs`))
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM custom_emojis`), "the rest applies")
	assert.Equal(t, "automation_outputs,automation_runs,automations", str(t, p,
		`SELECT group_concat(tbl, ',') FROM (SELECT tbl FROM handback_apply_skipped WHERE reason = 'task21' ORDER BY tbl)`))
}

// On the AOH an owner recipe it lacks is inserted at its file in the AOH's
// recipe folder (the file the config record writes, Task 22), and the rows
// under it (runs, outputs, state, grants) apply with it.
func TestAOHApplyInsertsOwnerRecipeAtRecipeDir(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	at := atAOHWithRecipes(t)
	insertOwnerRecipe(t, p, 4, "mine", "mac text")
	outputOf(t, p, 4, 9, nil, "mine out")
	mustExec(t, p, `INSERT INTO automation_state (automation_id, state_json, run_id) VALUES (4, '{"n":1}', 9)`)
	mustExec(t, p, `INSERT INTO automation_tool_grants (automation_id, tool, grant_hash) VALUES (4, 'slack.read', 'a-mac text')`)

	applyAll(t, a, at, send(t, testWriter(p), &fakeSaver{}))
	assert.Equal(t, 0, count(t, a, `SELECT COUNT(*) FROM handback_apply_skipped`))
	assert.Equal(t, filepath.Join(at.RecipeDir, "mine.md"), str(t, a, `SELECT path FROM automations WHERE slug = 'mine'`))
	assert.Equal(t, "mac text|a-mac text|personal|owner", str(t, a,
		`SELECT recipe_text || '|' || confirmed_hash || '|' || scope || '|' || origin FROM automations WHERE slug = 'mine' AND project_id IS NULL AND builtin_id IS NULL`))
	id := count(t, a, `SELECT id FROM automations WHERE slug = 'mine'`)
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM automation_runs WHERE automation_id = ?`, id))
	assert.Equal(t, "mine out", str(t, a, `SELECT title FROM automation_outputs WHERE automation_id = ?`, id))
	assert.Equal(t, `{"n":1}`, str(t, a, `SELECT state_json FROM automation_state WHERE automation_id = ?`, id))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM automation_tool_grants WHERE automation_id = ? AND tool = 'slack.read'`, id))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_log`), "applied rows never ship back")
}

// A slug that is no recipe file stem (a path out of the recipe folder) is
// never inserted: the row is refused as a row_error.
func TestAOHApplyRefusesOwnerRecipeWithBadSlug(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	mustExec(t, p, `INSERT INTO automations (id, slug, scope, path, name) VALUES (4, '../escape', 'personal', '/recipes/x.md', 'Bad')`)
	mustExec(t, p, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'https://example.com/1.png')`)

	applyAll(t, a, atAOHWithRecipes(t), send(t, testWriter(p), &fakeSaver{}))
	assert.Equal(t, 0, count(t, a, `SELECT COUNT(*) FROM automations`))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_apply_skipped WHERE tbl = 'automations' AND reason = 'row_error'`))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM custom_emojis`), "the rest applies")
}

// The primary is the source of an owner recipe's content (its own file, the
// owner's confirm): an AOH change of the row (its scheduler's due times)
// applies there without the AOH's recipe_text and hashes, so an oversize
// stand-in or an AOH-side parse never overwrites what the owner confirmed.
func TestAOHApplyPrimaryUpdateKeepsOwnRecipeContent(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	s := &fakeSaver{}
	insertOwnerRecipe(t, p, 4, "mine", "mac text")
	applyAll(t, a, atAOHWithRecipes(t), send(t, testWriter(p), s))

	mustExec(t, a, `UPDATE automations SET recipe_text = 'stand-in', content_hash = 'c-x', approval_hash = 'a-x', confirmed_hash = '',
		parse_error = 'over the size cap', last_scheduled_for = '2026-12-01T10:00:00Z', next_run_at = '2026-12-02T10:00:00Z' WHERE slug = 'mine'`)
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	assert.Equal(t, "mac text|c-mac text|a-mac text|1|", str(t, p,
		`SELECT recipe_text || '|' || content_hash || '|' || approval_hash || '|' || (confirmed_hash = approval_hash) || '|' || parse_error FROM automations WHERE id = 4`),
		"the primary's content stays")
	assert.Equal(t, "2026-12-01T10:00:00Z|2026-12-02T10:00:00Z|/recipes/mine.md", str(t, p,
		`SELECT last_scheduled_for || '|' || next_run_at || '|' || path FROM automations WHERE id = 4`), "the due times apply")
}

// Every column the primary's indexer derives from the recipe file (name,
// trigger, policies, budgets, permissions, outputs, start form, removed_at) is the
// primary's too: an AOH update never overwrites them there. enabled stays
// last writer wins (the owner may toggle a recipe on either host).
func TestAOHApplyPrimaryUpdateKeepsFileDerivedColumns(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	s := &fakeSaver{}
	insertOwnerRecipe(t, p, 4, "mine", "mac text")
	mustExec(t, p, `UPDATE automations SET inputs_json = '[{"name":"mac"}]' WHERE id = 4`)
	const fileCols = `name || '|' || trigger_kind || '|' || trigger_spec || '|' || missed_policy || '|' || concurrency || '|' ||
		budget_tokens || '|' || budget_minutes || '|' || pause_timeout_hours || '|' || permissions_json || '|' || outputs_json || '|' || inputs_json || '|' || COALESCE(removed_at, '-')`
	want := str(t, p, `SELECT `+fileCols+` FROM automations WHERE id = 4`)
	applyAll(t, a, atAOHWithRecipes(t), send(t, testWriter(p), s))

	mustExec(t, a, `UPDATE automations SET name = 'aoh name', trigger_kind = 'schedule', trigger_spec = 'every 1h', missed_policy = 'skip',
		concurrency = 'queue', budget_tokens = 99, budget_minutes = 98, pause_timeout_hours = 97, permissions_json = '["aoh"]',
		outputs_json = '["aoh"]', inputs_json = '[]', removed_at = '2026-12-01T10:00:00Z', enabled = 1 WHERE slug = 'mine'`)
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	assert.Equal(t, want, str(t, p, `SELECT `+fileCols+` FROM automations WHERE id = 4`), "the file's columns stay the primary's")
	assert.Equal(t, 1, count(t, p, `SELECT enabled FROM automations WHERE id = 4`), "enabled is last writer wins")
}

// On the AOH the primary's content of an owner recipe applies: a changed
// and confirmed recipe on the Mac reaches the row the AOH runs; the AOH's
// local path stays.
func TestAOHApplyAOHUpdateTakesRecipeContent(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	s := &fakeSaver{}
	at := atAOHWithRecipes(t)
	insertOwnerRecipe(t, p, 4, "mine", "mac text")
	applyAll(t, a, at, send(t, testWriter(p), s))

	mustExec(t, p, `UPDATE automations SET recipe_text = 'mac v2', content_hash = 'c-2', approval_hash = 'a-2', confirmed_hash = 'a-2',
		last_scheduled_for = '2026-12-01T10:00:00Z' WHERE id = 4`)
	applyAll(t, a, at, send(t, testWriter(p), s))
	assert.Equal(t, "mac v2|c-2|a-2|a-2|2026-12-01T10:00:00Z", str(t, a,
		`SELECT recipe_text || '|' || content_hash || '|' || approval_hash || '|' || confirmed_hash || '|' || last_scheduled_for FROM automations WHERE slug = 'mine'`))
	assert.Equal(t, filepath.Join(at.RecipeDir, "mine.md"), str(t, a, `SELECT path FROM automations WHERE slug = 'mine'`))
}

// An Apply that fails after the recipe row (the host closing mid-batch)
// leaves no recipe half-inserted: no row, no applied seq; the batch
// applies whole on the next try.
func TestAOHApplyFailedBatchLeavesNoOwnerRecipe(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	at := atAOHWithRecipes(t)
	insertOwnerRecipe(t, p, 4, "mine", "mac text")
	outputOf(t, p, 4, 9, nil, "mine out")
	bs := send(t, testWriter(p), &fakeSaver{})
	require.Len(t, bs, 1)

	ctx, cancel := context.WithCancel(context.Background())
	rows := 0
	setStageHook(t, func(s string) {
		if s == stageApplyRow {
			if rows++; rows == 2 {
				cancel() // after the recipe row
			}
		}
	})
	_, err := Apply(ctx, a, at, bs[0], sameAccounts{})
	require.Error(t, err)
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM automations`), "no half-inserted recipe")
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM automation_runs`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_applied`))
	stageHook = nil

	applyAll(t, a, at, bs)
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM automations WHERE slug = 'mine'`))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM automation_outputs`))
}

// An imported LLM call keeps its writer's host: it never ships back (only
// rows with an empty host ship), and the receiver's ledger prune deletes it without
// journalling a delete the writer would apply to its own call.
func TestAOHApplyStampsImportedLLMCallsWithTheirHost(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	mustExec(t, p, `INSERT INTO llm_calls (call_id, at, surface) VALUES ('c1', '2026-12-01T10:00:00Z', 'watchtower')`)
	s := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	assert.Equal(t, testHost, str(t, a, `SELECT host FROM llm_calls WHERE call_id = 'c1'`))

	mustExec(t, a, `UPDATE llm_calls SET ok = 0`)
	for _, b := range send(t, aohWriter(a), s) {
		for _, r := range b.Rows {
			assert.NotEqual(t, "llm_calls", r.Table, "an imported call never ships back")
		}
	}
	mustExec(t, a, `DELETE FROM llm_calls WHERE at < '2026-12-02T00:00:00Z'`) // db.PruneLLMCalls
	assert.Equal(t, 0, count(t, a, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'llm_calls' AND shipped_seq IS NULL`))
}
