package journal

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// macWaitingRun seeds the primary's own personal run 1 of automation 7,
// waiting for a resume, with one journalled step and one replayed call.
func macWaitingRun(t *testing.T, p *sql.DB) {
	t.Helper()
	builtinAutomation(t, p, 7)
	mustExec(t, p, `INSERT INTO automation_runs (id, automation_id, trigger, status, waiting_reason, resume_pending) VALUES (1, 7, 'manual', 'waiting', 'approval', 1)`)
	mustExec(t, p, `INSERT INTO automation_run_steps (run_id, seq, kind, name, status) VALUES (1, 1, 'tool', 'search', 'ok')`)
	mustExec(t, p, `INSERT INTO automation_run_replay (run_id, seq, kind, name, args_hash, pending) VALUES (1, 1, 'tool', 'search', 'h1', 1)`)
}

// A run the primary started and the always-on host resumes (AUTO-08 across
// hosts, Task 21): the holder's progress on the peer's run ships back and
// lands on the primary's own row, its own id kept, with no second copy and
// nothing for the primary to resume again. Writers: the lease holder only
// (the run tables are Journal class); the primary writes none of these rows
// while the AOH holds the lease (TestAOHAutomationRunsByScope, the
// executor's writer gate).
func TestAOHResumedRunShipsBackToItsOrigin(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	macWaitingRun(t, p)
	builtinAutomation(t, a, 3)
	s := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), s))

	var run int64
	require.NoError(t, a.QueryRow(`SELECT id FROM automation_runs WHERE host = ? AND origin_id = 1`, testHost).Scan(&run))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM automation_run_replay WHERE run_id = ?`, run), "the replay log came with the run")

	// The AOH resumes and finishes it: the replayed call, one more step, the end.
	mustExec(t, a, `UPDATE automation_runs SET status = 'running', waiting_reason = '', resume_pending = 0 WHERE id = ?`, run)
	mustExec(t, a, `UPDATE automation_run_replay SET pending = 0, result_json = '{}' WHERE run_id = ? AND seq = 1`, run)
	mustExec(t, a, `INSERT INTO automation_run_steps (run_id, seq, kind, name, status) VALUES (?, 2, 'output', 'report', 'ok')`, run)
	mustExec(t, a, `UPDATE automation_runs SET status = 'succeeded', summary = 'done on the aoh', finished_at = '2026-12-14T10:00:00Z' WHERE id = ?`, run)
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))

	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM automation_runs`), "no copy of the primary's own run")
	assert.Equal(t, "succeeded|done on the aoh|0", str(t, p, `SELECT status || '|' || summary || '|' || resume_pending FROM automation_runs WHERE id = 1 AND host = ''`))
	assert.Equal(t, 2, count(t, p, `SELECT COUNT(*) FROM automation_run_steps WHERE run_id = 1`), "the AOH's step lands under the own run")
	assert.Zero(t, count(t, p, `SELECT COUNT(*) FROM automation_run_replay`), "an ended run keeps no replay log")
	assert.Zero(t, count(t, p, `SELECT COUNT(*) FROM automation_runs WHERE status IN ('queued','running','waiting')`), "nothing left to resume on the primary")

	// Applied rows are never logged again.
	assert.Empty(t, send(t, testWriter(p), s))
	assert.Empty(t, send(t, aohWriter(a), s))
}

// A write to a run made after the AOH lost the lease is the old holder's: it
// never ships, not even once the lease comes back (spec §6.1 fencing).
func TestAOHRunWriteAfterLeaseLostNotShipped(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	macWaitingRun(t, p)
	builtinAutomation(t, a, 3)
	s := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), s))

	w := aohWriter(a)
	w.Fence = &fakeFence{held: false, cut: cut}
	mustExec(t, a, `UPDATE automation_runs SET status = 'failed', error = 'late' WHERE host = ?`, testHost)
	mustExec(t, a, `UPDATE handback_log SET created_at = ? WHERE tbl = 'automation_runs'`, afterCut)
	shipAll(t, w, s, pack(t, w, 1))
	assert.NotContains(t, savedText(s), "late", "no write of the old holder ships")

	w.Fence = &fakeFence{held: true}
	shipAll(t, w, s, pack(t, w, 1))
	assert.NotContains(t, savedText(s), "late", "the regained lease ships nothing of the void run")
}

// A workbench recipe's run on a primary that does not hold the lease (spec
// §6.1, P16): it runs there, local, and none of its run or step writes is
// journalled, so nothing of it ever ships to the holder. A personal run's
// write in the same file is journalled (the Where filter is per recipe
// scope, not per table). Writers: the primary's executor alone writes a
// workbench run; the holder never sees one, so no race exists.
func TestAOHWorkbenchRunOnNonHolderNotJournalled(t *testing.T) {
	p := journalDB(t)
	mustExec(t, p, `INSERT INTO projects (id, name, folder_path) VALUES (5, 'acme', 'acme-folder')`)
	mustExec(t, p, `INSERT INTO automations (id, slug, scope, project_id, path, origin, name) VALUES (9, 'build', 'workbench', 5, 'build.md', 'owner', 'Build')`)
	mustExec(t, p, `DELETE FROM handback_log`)

	mustExec(t, p, `INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (4, 9, 'manual', 'running')`)
	mustExec(t, p, `INSERT INTO automation_run_steps (run_id, seq, kind, name, status) VALUES (4, 1, 'llm', 'light', 'ok')`)
	mustExec(t, p, `UPDATE automation_runs SET status = 'succeeded', summary = 'bench done' WHERE id = 4`)
	assert.Zero(t, count(t, p, `SELECT COUNT(*) FROM handback_log WHERE tbl LIKE 'automation_run%'`), "a workbench run is never journalled")

	w := testWriter(p)
	w.Fence = &fakeFence{held: false}
	s := &fakeSaver{}
	shipAll(t, w, s, pack(t, w, 1))
	assert.NotContains(t, savedText(s), "bench done", "nothing of the workbench run ships")

	builtinAutomation(t, p, 7)
	mustExec(t, p, `INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (6, 7, 'manual', 'queued')`)
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'automation_runs'`), "a personal run is journalled")
}
