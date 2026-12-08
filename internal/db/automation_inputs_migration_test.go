package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// automationInputsPrevVersion is the last migration before 00221.
const automationInputsPrevVersion = 220

func TestMigration00221_AutomationInputs(t *testing.T) {
	d := openTestDB(t)
	objectsAtHead := automationRunObjects(t, d)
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
	assert.Equal(t, objectsAtHead, automationRunObjects(t, d), "every index and the trigger are recreated")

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

// Down keeps every row: an input failure reads as not_runnable, and of the
// queued runs of one (automation, trigger) only the oldest stays queued, the
// others are cancelled, so the old one-queued-run index can be built.
func TestMigration_AutomationRunsInputDown(t *testing.T) {
	type run struct {
		id                        int64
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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := openTestDB(t)
			a := seedAutomationRow(t, d, "form", "/acme/automations/form.md", "h-form")
			for _, r := range tc.runs {
				var finished any
				if r.status != "queued" {
					finished = "2026-12-01T09:05:00Z"
				}
				_, err := d.Exec(`INSERT INTO automation_runs (id, automation_id, trigger, status, error_kind, queued_at, finished_at, input_json)
					VALUES (?, ?, 'manual', ?, ?, ?, ?, ?)`, r.id, a, r.status, r.errorKind, r.queued, finished, r.input)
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
