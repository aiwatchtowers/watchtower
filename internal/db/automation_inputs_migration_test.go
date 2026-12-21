package db

import (
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// automationInputsPrevVersion is the last migration before 00250.
const automationInputsPrevVersion = 249

const queuedTriggerIndex = "index:idx_automation_runs_queued_trigger"

// automationRunObjectsAtPrev returns automation_runs' indexes and trigger as
// they are before 00250, from a fresh database migrated up through 00249
// only — never through 00250's Down, the code under test.
func automationRunObjectsAtPrev(t *testing.T) map[string]string {
	t.Helper()
	raw := openRawDBAtVersion(t, automationInputsPrevVersion)
	return automationRunObjects(t, &DB{DB: raw})
}

// wantObjectsAfter00250 is the 00249 set with only the queued-trigger
// index's predicate widened, plus the always-on hub's (host, origin_id) index:
// gooseUp runs the hub's migrations after main's, as db.Open does.
func wantObjectsAfter00250(t *testing.T, before map[string]string) map[string]string {
	t.Helper()
	require.Contains(t, before, queuedTriggerIndex)
	require.NotContains(t, before[queuedTriggerIndex], "input_json")
	want := make(map[string]string, len(before))
	for k, v := range before {
		want[k] = v
	}
	want[queuedTriggerIndex] = before[queuedTriggerIndex] + " AND input_json IS NULL"
	want["index:idx_automation_runs_host_origin"] = "CREATE UNIQUE INDEX idx_automation_runs_host_origin ON automation_runs(host, origin_id)"
	return want
}

func TestMigration00250_AutomationInputs(t *testing.T) {
	before := automationRunObjectsAtPrev(t)
	require.Len(t, before, 7, "six indexes and the replay cleanup trigger")
	d := openTestDB(t)
	require.NoError(t, gooseDownTo(d.DB, "migrations", automationInputsPrevVersion))

	a := seedOldSchemaAutomationRow(t, d, "digest", "/acme/automations/digest.md", "h1")
	_, err := d.Exec(`INSERT INTO automation_runs (id, automation_id, trigger, status, rerun_of, resume_pending) VALUES
		(1, ?, 'manual', 'succeeded', NULL, 0),
		(2, ?, 'schedule', 'waiting', NULL, 1),
		(3, ?, 'manual', 'queued', 1, 0),
		(4, ?, 'button', 'succeeded', NULL, 0)`, a, a, a, a)
	require.NoError(t, err)
	// A deleted top id: the carried sequence must never hand it out again.
	_, err = d.Exec(`DELETE FROM automation_runs WHERE id = 4`)
	require.NoError(t, err)
	seq := runsSeq(t, d)
	require.Equal(t, int64(4), seq)
	_, err = d.Exec(`INSERT INTO automation_run_steps (run_id, seq, kind, status) VALUES (1, 1, 'llm', 'ok'), (2, 1, 'ask', 'waiting')`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO automation_run_replay (run_id, seq, kind, name, args_hash, pending) VALUES (2, 1, 'ask', 'question', 'a1', 1)`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO automation_outputs (automation_id, run_id, kind, title, body) VALUES (?, 1, 'inbox', 't', 'b')`, a)
	require.NoError(t, err)

	require.NoError(t, gooseUp(d.DB, "migrations"))

	assert.Equal(t, 3, countWhere(t, d, `SELECT COUNT(*) FROM automation_runs WHERE id IN (1, 2, 3)`), "every run keeps its id")
	assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automation_runs WHERE id = 3 AND rerun_of = 1`), "rerun_of survives")
	assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automation_runs WHERE id = 2 AND resume_pending = 1 AND status = 'waiting'`))
	assert.Equal(t, 2, countWhere(t, d, `SELECT COUNT(*) FROM automation_run_steps`), "no step was cascaded away")
	assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automation_run_replay WHERE run_id = 2`), "the replay row survives")
	assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automation_outputs WHERE run_id = 1`), "the output keeps its run")
	assert.Equal(t, 3, countWhere(t, d, `SELECT COUNT(*) FROM automation_runs WHERE input_json IS NULL`))
	assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automations WHERE id = ? AND inputs_json = '[]'`, a))
	assert.Equal(t, seq, runsSeq(t, d), "the AUTOINCREMENT high-water mark is carried")
	assert.Equal(t, 1, countWhere(t, d, `PRAGMA foreign_keys`), "foreign keys are back on")
	assert.Equal(t, wantObjectsAfter00250(t, before), automationRunObjects(t, d),
		"every index and the trigger are recreated; only the queued-trigger index gains AND input_json IS NULL")

	_, err = d.Exec(`UPDATE automation_runs SET status = 'failed', error_kind = 'input' WHERE id = 1`)
	require.NoError(t, err, "the CHECK accepts error_kind input")
	_, err = d.Exec(`UPDATE automation_runs SET error_kind = 'bogus' WHERE id = 1`)
	require.Error(t, err, "the CHECK still refuses an unknown error_kind")

	_, err = d.Exec(`UPDATE automation_runs SET status = 'failed' WHERE id = 2`)
	require.NoError(t, err)
	assert.Equal(t, 0, countWhere(t, d, `SELECT COUNT(*) FROM automation_run_replay WHERE run_id = 2`),
		"automation_runs_replay_cleanup fires after the rebuild")
	assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automation_runs WHERE id = 2 AND resume_pending = 0`))

	_, err = d.Exec(`INSERT INTO automation_runs (automation_id, trigger, input_json) VALUES
		(?, 'manual', '{"a":1}'), (?, 'manual', '{"a":2}')`, a, a)
	require.NoError(t, err, "two queued manual runs with input fit the partial unique index")
	_, err = d.Exec(`INSERT INTO automation_runs (automation_id, trigger) VALUES (?, 'manual')`, a)
	require.Error(t, err, "a second queued manual run without input still collides with run 3")
	assert.Greater(t, runsSeq(t, d), seq)
}

// A crash after 00250's COMMIT but before goose records the version runs the
// rebuild again over the rebuilt table on the next open: it must succeed and
// keep every row.
func TestMigration00250_RerunAfterUnrecordedCommit(t *testing.T) {
	d := openTestDB(t)
	require.NoError(t, gooseDownTo(d.DB, "migrations", automationInputsPrevVersion))
	before := automationRunObjectsAtPrev(t)
	a := seedOldSchemaAutomationRow(t, d, "digest", "/acme/automations/digest.md", "h1")
	_, err := d.Exec(`INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, ?, 'manual', 'queued')`, a)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO automation_run_steps (run_id, seq, kind, status) VALUES (1, 1, 'llm', 'ok')`)
	require.NoError(t, err)

	require.NoError(t, gooseUpTo(d.DB, "migrations", 250))
	_, err = d.Exec(`DELETE FROM goose_db_version WHERE version_id = 250`)
	require.NoError(t, err)
	require.NoError(t, gooseUp(d.DB, "migrations"), "the rebuild runs again over its own result")

	assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automation_runs WHERE id = 1 AND status = 'queued'`))
	assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automation_run_steps WHERE run_id = 1`))
	assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automations WHERE id = ? AND inputs_json = '[]'`, a))
	assert.Equal(t, wantObjectsAfter00250(t, before), automationRunObjects(t, d))
	assert.Equal(t, 1, countWhere(t, d, `PRAGMA foreign_keys`))
}

// A rebuild that fails after the old table was dropped and the new one renamed
// (here on the unique index, over rows a file without that index could hold)
// rolls back whole: the old table, its rows and their children stay, both
// pragmas are restored, and the next open succeeds once the cause is gone.
func TestMigration00250_FailurePartWayRollsBack(t *testing.T) {
	d := openTestDB(t)
	require.NoError(t, gooseDownTo(d.DB, "migrations", automationInputsPrevVersion))
	a := seedOldSchemaAutomationRow(t, d, "digest", "/acme/automations/digest.md", "h1")
	_, err := d.Exec(`DROP INDEX idx_automation_runs_queued_trigger`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, ?, 'manual', 'queued'), (2, ?, 'manual', 'queued')`, a, a)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO automation_run_steps (run_id, seq, kind, status) VALUES (1, 1, 'llm', 'ok')`)
	require.NoError(t, err)
	before := automationRunObjects(t, d)

	require.ErrorContains(t, gooseUp(d.DB, "migrations"), "UNIQUE constraint failed")

	assert.Equal(t, 2, countWhere(t, d, `SELECT COUNT(*) FROM automation_runs`))
	assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automation_run_steps WHERE run_id = 1`))
	assert.Equal(t, 0, countWhere(t, d, `SELECT COUNT(*) FROM pragma_table_info('automation_runs') WHERE name = 'input_json'`))
	assert.Equal(t, 0, countWhere(t, d, `SELECT COUNT(*) FROM sqlite_master WHERE name = 'automation_runs_rebuild'`))
	assert.Equal(t, before, automationRunObjects(t, d))
	assert.Equal(t, 1, countWhere(t, d, `PRAGMA foreign_keys`))
	assert.Equal(t, 0, countWhere(t, d, `PRAGMA legacy_alter_table`))

	_, err = d.Exec(`UPDATE automation_runs SET status = 'cancelled' WHERE id = 2`)
	require.NoError(t, err)
	require.NoError(t, gooseUp(d.DB, "migrations"))
	assert.Equal(t, 2, countWhere(t, d, `SELECT COUNT(*) FROM automation_runs WHERE input_json IS NULL`))
}

// A column the rebuild does not know is refused, never dropped with its data.
func TestMigration00250_RefusesUnknownColumn(t *testing.T) {
	d := openTestDB(t)
	require.NoError(t, gooseDownTo(d.DB, "migrations", automationInputsPrevVersion))
	a := seedOldSchemaAutomationRow(t, d, "digest", "/acme/automations/digest.md", "h1")
	_, err := d.Exec(`ALTER TABLE automation_runs ADD COLUMN extra TEXT`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO automation_runs (id, automation_id, trigger, extra) VALUES (1, ?, 'manual', 'keep')`, a)
	require.NoError(t, err)

	require.ErrorContains(t, gooseUp(d.DB, "migrations"), `unknown column "extra"`)

	assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automation_runs WHERE id = 1 AND extra = 'keep'`))
	assert.Equal(t, 1, countWhere(t, d, `PRAGMA foreign_keys`))
	assert.Equal(t, 0, countWhere(t, d, `PRAGMA legacy_alter_table`))
}

// Down keeps every row: an input failure reads as not_runnable, and of the
// queued runs of one (automation, trigger) only the oldest stays queued, the
// others are cancelled, so the old one-queued-run index can be built.
func TestMigration_AutomationRunsInputDown(t *testing.T) {
	type run struct {
		id                        int64
		trigger                   string // "" = manual
		status, errorKind, queued string
		input                     *string
		wantStatus, wantErrorKind string
		wantFinished              bool
	}
	in := inputJSON(`{"a":1}`)
	cases := []struct {
		name string
		runs []run
	}{
		{"input failure becomes not_runnable", []run{
			{id: 1, status: "failed", errorKind: "input", queued: "2026-12-01T09:00:00Z", input: in,
				wantStatus: "failed", wantErrorKind: "not_runnable", wantFinished: true},
		}},
		{"two queued input runs keep the oldest", []run{
			{id: 1, status: "queued", queued: "2026-12-01T09:00:00Z", input: in, wantStatus: "queued"},
			{id: 2, status: "queued", queued: "2026-12-01T09:01:00Z", input: in,
				wantStatus: "cancelled", wantErrorKind: "cancelled", wantFinished: true},
		}},
		{"a newer input run behind one without is cancelled", []run{
			{id: 1, status: "queued", queued: "2026-12-01T09:00:00Z", wantStatus: "queued"},
			{id: 2, status: "queued", queued: "2026-12-01T09:01:00Z", input: in,
				wantStatus: "cancelled", wantErrorKind: "cancelled", wantFinished: true},
		}},
		{"an older input run stays ahead of one without", []run{
			{id: 1, status: "queued", queued: "2026-12-01T09:00:00Z", input: in, wantStatus: "queued"},
			{id: 2, status: "queued", queued: "2026-12-01T09:01:00Z",
				wantStatus: "cancelled", wantErrorKind: "cancelled", wantFinished: true},
		}},
		{"queued reply runs are never cancelled", []run{
			{id: 1, trigger: "reply", status: "queued", queued: "2026-12-01T09:00:00Z", wantStatus: "queued"},
			{id: 2, trigger: "reply", status: "queued", queued: "2026-12-01T09:01:00Z", wantStatus: "queued"},
			{id: 3, status: "queued", queued: "2026-12-01T09:02:00Z", input: in, wantStatus: "queued"},
		}},
		{"queued runs of different triggers each stay", []run{
			{id: 1, trigger: "button", status: "queued", queued: "2026-12-01T09:00:00Z", wantStatus: "queued"},
			{id: 2, status: "queued", queued: "2026-12-01T09:01:00Z", input: in, wantStatus: "queued"},
		}},
	}
	prev := automationRunObjectsAtPrev(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := openTestDB(t)
			a := seedAutomationRow(t, d, "form", "/acme/automations/form.md", "h-form")
			for _, r := range tc.runs {
				trigger := r.trigger
				if trigger == "" {
					trigger = "manual"
				}
				var finished any
				if r.status != "queued" {
					finished = "2026-12-01T09:05:00Z"
				}
				_, err := d.Exec(`INSERT INTO automation_runs (id, automation_id, trigger, status, error_kind, queued_at, finished_at, input_json)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, r.id, a, trigger, r.status, r.errorKind, r.queued, finished, r.input)
				require.NoError(t, err)
				_, err = d.Exec(`INSERT INTO automation_run_steps (run_id, seq, kind, status) VALUES (?, 1, 'llm', 'ok')`, r.id)
				require.NoError(t, err)
				_, err = d.Exec(`INSERT INTO automation_outputs (automation_id, run_id, kind, title, body) VALUES (?, ?, 'inbox', 't', 'b')`, a, r.id)
				require.NoError(t, err)
			}

			require.NoError(t, gooseDownTo(d.DB, "migrations", automationInputsPrevVersion))

			assert.False(t, columnNames(t, d.DB, "automation_runs")["input_json"])
			assert.False(t, columnNames(t, d.DB, "automations")["inputs_json"])
			assert.Equal(t, 1, countWhere(t, d, `PRAGMA foreign_keys`))
			assert.Equal(t, prev, automationRunObjects(t, d), "Down recreates the 00249 indexes and trigger verbatim")
			for _, r := range tc.runs {
				var status, errorKind string
				var finished *string
				require.NoError(t, d.QueryRow(`SELECT status, error_kind, finished_at FROM automation_runs WHERE id = ?`, r.id).
					Scan(&status, &errorKind, &finished))
				assert.Equal(t, r.wantStatus, status, "run %d status", r.id)
				assert.Equal(t, r.wantErrorKind, errorKind, "run %d error_kind", r.id)
				assert.Equal(t, r.wantFinished, finished != nil, "run %d finished_at", r.id)
				assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automation_run_steps WHERE run_id = ?`, r.id), "run %d step", r.id)
				assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automation_outputs WHERE run_id = ?`, r.id), "run %d output", r.id)
			}
			_, err := d.Exec(`UPDATE automation_runs SET error_kind = 'input' WHERE id = 1`)
			require.Error(t, err, "the old CHECK refuses error_kind input")

			require.NoError(t, gooseUp(d.DB, "migrations"), "up again is clean")
		})
	}
}

// On a file the always-on hub's run already migrated, automation_runs carries
// AOH version 2's host/origin_id, their unique index and journal triggers:
// 00250's rebuild (and its Down) keeps the columns with their values and
// recreates every index and trigger it does not write itself
// (TestAOHAlteredTablesNotRebuiltUpstream's concern).
func TestMigration00250_KeepsAOHColumnsAndObjects(t *testing.T) {
	d := openTestDB(t)
	require.True(t, columnNames(t, d.DB, "automation_runs")["host"], "the AOH run added host")
	const trig = `CREATE TRIGGER handback_test_automation_runs AFTER UPDATE OF summary ON automation_runs BEGIN SELECT 1; END`
	_, err := d.Exec(trig)
	require.NoError(t, err)
	// The hub's journal triggers on the child tables read automation_runs in
	// their bodies (journal.Tables' Where).
	const childTrig = `CREATE TRIGGER handback_test_steps AFTER INSERT ON automation_run_steps
		WHEN NEW.run_id IN (SELECT r.id FROM automation_runs r) BEGIN UPDATE automation_runs SET summary = 'seen' WHERE id = NEW.run_id; END`
	_, err = d.Exec(childTrig)
	require.NoError(t, err)

	a := seedAutomationRow(t, d, "digest", "/acme/automations/digest.md", "h1")
	_, err = d.Exec(`INSERT INTO automation_runs (id, automation_id, trigger, status, input_json, host, origin_id) VALUES
		(1, ?, 'manual', 'succeeded', '{"a":1}', 'peer-host', 42),
		(2, ?, 'manual', 'succeeded', NULL, '', NULL)`, a, a)
	require.NoError(t, err)

	// Main's run alone goes down and up again over the AOH-altered table.
	for _, step := range []func() error{
		func() error {
			gooseMu.Lock()
			defer gooseMu.Unlock()
			return goose.DownTo(d.DB, "migrations", automationInputsPrevVersion)
		},
		func() error { return gooseUp(d.DB, "migrations") },
	} {
		require.NoError(t, step())
		cols := columnNames(t, d.DB, "automation_runs")
		assert.True(t, cols["host"] && cols["origin_id"], "the AOH columns survive")
		assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automation_runs WHERE id = 1 AND host = 'peer-host' AND origin_id = 42`))
		assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automation_runs WHERE id = 2 AND host = '' AND origin_id IS NULL`))
		objs := automationRunObjects(t, d)
		assert.Contains(t, objs, "index:idx_automation_runs_host_origin")
		assert.Equal(t, trig, objs["trigger:handback_test_automation_runs"])
		var child string
		require.NoError(t, d.QueryRow(`SELECT sql FROM sqlite_master WHERE name = 'handback_test_steps'`).Scan(&child))
		assert.Equal(t, childTrig, child, "a child table's trigger still names automation_runs")
		assert.Equal(t, 1, countWhere(t, d, `PRAGMA foreign_keys`))
		assert.Equal(t, 0, countWhere(t, d, `PRAGMA legacy_alter_table`))
	}
	_, err = d.Exec(`INSERT INTO automation_run_steps (run_id, seq, kind, status) VALUES (1, 1, 'llm', 'ok')`)
	require.NoError(t, err)
	assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automation_runs WHERE id = 1 AND summary = 'seen'`), "the child table's trigger fires on the rebuilt table")
	assert.Equal(t, 1, countWhere(t, d, `SELECT COUNT(*) FROM automation_runs WHERE id = 1 AND input_json IS NULL`),
		"Down dropped input_json; Up brings the column back empty")
	_, err = d.Exec(`INSERT INTO automation_runs (automation_id, trigger, status, host, origin_id) VALUES (?, 'manual', 'succeeded', 'peer-host', 42)`, a)
	require.Error(t, err, "the (host, origin_id) unique index is back")
}

func TestUpsertAutomationIndex_InputsJSON(t *testing.T) {
	d := openTestDB(t)
	base := Automation{Slug: "plain", Scope: "personal", Path: "/acme/automations/plain.md", Name: "Plain"}
	id, err := d.UpsertAutomationIndex(base)
	require.NoError(t, err)
	assert.Equal(t, "[]", mustGetAutomation(t, d, id).InputsJSON, "an empty InputsJSON stores the default")

	const inputs = `[{"key":"customer","label":"Customer","type":"text","required":true}]`
	form := Automation{Slug: "form", Scope: "personal", Path: "/acme/automations/form.md", Name: "Form", InputsJSON: inputs}
	id, err = d.UpsertAutomationIndex(form)
	require.NoError(t, err)
	assert.Equal(t, inputs, mustGetAutomation(t, d, id).InputsJSON)

	form.InputsJSON = ""
	_, err = d.UpsertAutomationIndex(form)
	require.NoError(t, err)
	assert.Equal(t, "[]", mustGetAutomation(t, d, id).InputsJSON, "a recipe that drops its form re-indexes to []")
}
