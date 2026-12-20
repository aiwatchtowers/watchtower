package journal

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// primaryDB is journalDB as a *db.DB, for the store calls a test makes on
// the primary (the stranded-effect settle).
func primaryDB(t *testing.T) *db.DB {
	t.Helper()
	d := db.OpenTestDB(t)
	d.SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA foreign_keys = OFF", "PRAGMA ignore_check_constraints = ON"} {
		_, err := d.Exec(q)
		require.NoError(t, err)
	}
	_, err := InstallTriggers(context.Background(), d.DB, RolePrimary)
	require.NoError(t, err)
	return d
}

// actionsHeldByAOH seeds the holder's ended run 1 of its personal recipe,
// with action 1 an executing External write the host closed on, action 2
// an applied create_target whose task, run step and dispatched reaction
// command point at it; the Mac holds its own run 1 and two private chat
// proposals at ids 1 and 2 (conversation_id set: they never ship).
func actionsHeldByAOH(t *testing.T, p, a *sql.DB) {
	t.Helper()
	unlogged(t, p, `INSERT INTO automations (id, slug, scope, path, origin, builtin_id, name) VALUES (7, 'brief', 'personal', 'builtin:brief', 'builtin', 'brief', 'Brief')`)
	unlogged(t, a, `INSERT INTO automations (id, slug, scope, path, origin, builtin_id, name) VALUES (3, 'brief', 'personal', 'builtin:brief', 'builtin', 'brief', 'Brief')`)
	unlogged(t, p, `INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 7, 'manual', 'succeeded')`)
	for id := 1; id <= 2; id++ {
		mustExec(t, p, `INSERT INTO agent_actions (id, tool, args_json, surface, conversation_id) VALUES (?, 'create_target', '{}', 'chat', 5)`, id)
	}
	mustExec(t, p, `INSERT INTO targets (text, period_start, period_end, source_type, source_id) VALUES ('mac task', '2026-12-01', '2026-12-31', 'chat', 'action:1')`)

	mustExec(t, a, `INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 3, 'manual', 'failed')`)
	mustExec(t, a, `INSERT INTO agent_actions (id, tool, external, args_json, surface, context_type, context_id, status, trust_at_create)
		VALUES (1, 'post_note', 1, '{}', 'automation', 'automation_run', '1', 'executing', 'execute')`)
	mustExec(t, a, `INSERT INTO agent_actions (id, tool, args_json, surface, context_type, context_id, status, trust_at_create)
		VALUES (2, 'create_target', '{}', 'automation', 'automation_run', '1', 'applied', 'execute')`)
	mustExec(t, a, `INSERT INTO automation_run_steps (run_id, seq, kind, status, action_id) VALUES (1, 1, 'tool', 'applied', 2)`)
	mustExec(t, a, `INSERT INTO targets (text, period_start, period_end, source_type, source_id) VALUES ('aoh task', '2026-12-01', '2026-12-31', 'chat', 'action:2')`)
	mustExec(t, a, `INSERT INTO reaction_commands (account_id, channel_id, message_ts, emoji, status, action_id) VALUES (3, '3:C1', '1700000000.000100', 'memo', 'dispatched', 2)`)
}

// peerID is the receiver's local id of the peer's row origin of table.
func peerID(t *testing.T, d *sql.DB, table, host string, origin int) int {
	t.Helper()
	return count(t, d, `SELECT id FROM `+table+` WHERE host = ? AND origin_id = ?`, host, origin)
}

// The agent_actions key is (host, origin_id), AOH migration v9. The Mac
// inserts chat proposals outside the lease that never ship, so the holder's
// automation actions reuse its ids; keyed by id, apply found the Mac's
// private row and skipped the holder's action, its executing External
// write among them, which nobody then settled. Now both survive, every
// reference to the holder's action lands as the Mac's own id of it
// (context_id of a run and an output, a run step's action_id, a dispatched
// reaction command's action_id, a task's source_id), and the Mac's
// stranded-effect settle finds the handed-back executing write and settles
// it; the settle ships back to the holder's own row.
//
// Writers of agent_actions: the Mac's chat, workbench and automation
// proposals (own rows, ids from its sequence), the holder's automation and
// reaction proposals (own rows, its sequence), and on either host the
// owner's or the executor's edit of the other host's row (approve, apply,
// settle, dismiss), which merges by relay order (JournalOwner).
func TestAOHActionIDsNeverCollide(t *testing.T) {
	pd, a := primaryDB(t), aohDB(t)
	p := pd.DB
	actionsHeldByAOH(t, p, a)
	s := &fakeSaver{}
	toAOH := send(t, testWriter(p), s)
	applyAll(t, a, atAOH, toAOH)
	back := send(t, aohWriter(a), s)
	applyAll(t, p, atPrimary, back)

	assert.Equal(t, 2, count(t, p, `SELECT COUNT(*) FROM agent_actions WHERE host = '' AND conversation_id = 5 AND id IN (1, 2)`), "the Mac's private rows stand")
	act1, act2 := peerID(t, p, "agent_actions", aohHost, 1), peerID(t, p, "agent_actions", aohHost, 2)
	assert.NotContains(t, []int{0, 1, 2}, act1, "the holder's action takes an id of its own here")
	assert.NotContains(t, []int{0, 1, 2}, act2)
	run := peerID(t, p, "automation_runs", aohHost, 1)
	require.NotEqual(t, 1, run, "the holder's run is not the Mac's run 1")
	assert.Equal(t, strconv.Itoa(run), str(t, p, `SELECT context_id FROM agent_actions WHERE id = ?`, act1), "context_id names the Mac's id of the run")
	assert.Equal(t, act2, count(t, p, `SELECT action_id FROM automation_run_steps WHERE run_id = ?`, run))
	assert.Equal(t, act2, count(t, p, `SELECT action_id FROM reaction_commands WHERE emoji = 'memo'`))
	assert.Equal(t, "action:"+strconv.Itoa(act2), str(t, p, `SELECT source_id FROM targets WHERE text = 'aoh task'`))
	assert.Equal(t, "action:1", str(t, p, `SELECT source_id FROM targets WHERE text = 'mac task'`), "the Mac's own task keeps its action")
	assert.Equal(t, "action:0", str(t, a, `SELECT source_id FROM targets WHERE text = 'mac task'`), "a private action never ships: no action on the holder")
	assert.Equal(t, "action:2", str(t, a, `SELECT source_id FROM targets WHERE text = 'aoh task'`))

	// The Mac settles the executing write the holder closed on.
	stranded, err := pd.ListStrandedAutomationEffects(nil)
	require.NoError(t, err)
	require.Len(t, stranded, 1)
	require.Equal(t, int64(act1), stranded[0].Action.ID)
	require.Equal(t, int64(run), stranded[0].RunID)
	card := db.AutomationOutput{Kind: "inbox", AutomationID: stranded[0].AutomationID, RunID: stranded[0].RunID,
		OutputKey: db.SystemOutputKeyPrefix + "outcome_unknown:" + strconv.Itoa(act1), Title: "t", Body: "b", ContentHash: "h"}
	ok, err := pd.SettleStrandedEffectUnknown(time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC), stranded[0], "stopped", card, nil)
	require.NoError(t, err)
	require.True(t, ok)

	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	assert.Equal(t, "failed", str(t, a, `SELECT status FROM agent_actions WHERE id = 1`), "the settle lands on the holder's own row")
	assert.True(t, strings.HasPrefix(str(t, a, `SELECT error FROM agent_actions WHERE id = 1`), db.OutcomeUnknownPrefix))
	assert.Equal(t, 2, count(t, a, `SELECT COUNT(*) FROM agent_actions`), "no copy of the holder's row, none of the Mac's private ones")

	// A restart or a resend of the same batches: applied_seq makes them a no-op.
	applyAll(t, p, atPrimary, back)
	assert.Equal(t, 4, count(t, p, `SELECT COUNT(*) FROM agent_actions`))
	assert.Equal(t, "failed", str(t, p, `SELECT status FROM agent_actions WHERE id = ?`, act1), "the settle survives a resend")
}

// The holder closes mid-apply of the Mac's batch (a crash or a stop after
// some rows): the transaction rolls back with applied_seq, and the next
// apply lands the same rows as a clean one, the collision included.
func TestAOHActionApplyCrashReappliesIdempotent(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	actionsHeldByAOH(t, p, a)
	bs := send(t, aohWriter(a), &fakeSaver{})
	require.Len(t, bs, 1)
	require.Greater(t, len(bs[0].Rows), 3)

	crashed := journalDB(t)
	actionsHeldByAOH(t, crashed, aohDB(t))
	ctx, cancel := context.WithCancel(context.Background())
	rows := 0
	setStageHook(t, func(s string) {
		if s == stageApplyRow {
			if rows++; rows == 3 {
				cancel()
			}
		}
	})
	_, err := Apply(ctx, crashed, atPrimary, bs[0], sameAccounts{})
	require.Error(t, err)
	assert.Zero(t, count(t, crashed, `SELECT COUNT(*) FROM agent_actions WHERE host != ''`), "nothing of the batch")
	assert.Zero(t, count(t, crashed, `SELECT COUNT(*) FROM handback_applied`))
	stageHook = nil

	applyAll(t, crashed, atPrimary, bs)
	applyAll(t, p, atPrimary, bs)
	dump := func(d *sql.DB) string {
		return str(t, d, `SELECT group_concat(v, ';') FROM (SELECT id || ',' || host || ',' || COALESCE(origin_id, '') || ',' || status || ',' || context_id AS v FROM agent_actions ORDER BY id)`)
	}
	assert.Equal(t, dump(p), dump(crashed), "a re-apply equals a clean run")
	assert.Equal(t, 2, count(t, crashed, `SELECT COUNT(*) FROM agent_actions WHERE host = ?`, aohHost))
}

// The owner dismisses the holder's failed action on the Mac while the
// holder retries it (or the other way round): one row, two writers, and
// the edit saved later in the relay wins on both hosts, whatever the
// hosts' clocks, as for every JournalOwner row.
func TestAOHActionDismissRetryLaterWriteWins(t *testing.T) {
	for _, macFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "mac first", false: "aoh first"}[macFirst], func(t *testing.T) {
			p, a := journalDB(t), aohDB(t)
			actionsHeldByAOH(t, p, a)
			mustExec(t, a, `UPDATE agent_actions SET status = 'failed', error = 'boom' WHERE id = 1`)
			s := &fakeSaver{}
			applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
			mac := peerID(t, p, "agent_actions", aohHost, 1)

			mustExec(t, p, `UPDATE agent_actions SET dismissed_at = '2026-12-02T09:00:00Z' WHERE id = ?`, mac)
			mustExec(t, a, `UPDATE agent_actions SET status = 'executing', error = '' WHERE id = 1`)
			mustExec(t, p, `UPDATE handback_log SET created_at = '2099-01-01T00:00:00Z'`) // clocks never decide
			var fromMac, fromAOH []Batch
			if macFirst {
				fromMac = send(t, testWriter(p), s)
				fromAOH = send(t, aohWriter(a), s)
			} else {
				fromAOH = send(t, aohWriter(a), s)
				fromMac = send(t, testWriter(p), s)
			}
			applyAll(t, p, atPrimary, fromAOH)
			applyAll(t, a, atAOH, fromMac)

			want := "executing|" // the holder's retry, saved later
			if !macFirst {
				want = "failed|2026-12-02T09:00:00Z" // the owner's dismiss, saved later
			}
			assert.Equal(t, want, str(t, p, `SELECT status || '|' || dismissed_at FROM agent_actions WHERE id = ?`, mac), "the Mac")
			assert.Equal(t, want, str(t, a, `SELECT status || '|' || dismissed_at FROM agent_actions WHERE id = 1`), "the holder")
		})
	}
}

// Migration 00181 renamed duplicate tasks of one action "action:<id>:dup<n>"
// (n the task's own id there). Such a pair ships with its ":dup<n>" after
// the action's key and lands as "action:<receiver id>" and
// "action:<receiver id>:dup<n>", two values of idx_targets_action_source:
// collapsed to one, the receiver refused the second as a row_error. Edited
// on the receiver and shipped back, both return to the sender's values.
func TestAOHActionSourceDuplicatePairShips(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	mustExec(t, a, `INSERT INTO agent_actions (id, tool, args_json, surface, context_type, context_id, status) VALUES (2, 'create_target', '{}', 'inbox', 'inbox', '9', 'applied')`)
	mustExec(t, a, `INSERT INTO targets (id, text, period_start, period_end, source_type, source_id) VALUES (11, 'orig', '2026-12-01', '2026-12-31', 'chat', 'action:2')`)
	mustExec(t, a, `INSERT INTO targets (id, text, period_start, period_end, source_type, source_id) VALUES (12, 'dup', '2026-12-01', '2026-12-31', 'chat', 'action:2:dup12')`)
	mustExec(t, p, `CREATE UNIQUE INDEX IF NOT EXISTS idx_targets_action_source ON targets(source_id) WHERE source_type = 'chat' AND source_id LIKE 'action:%' AND source_id != 'action:0'`)

	s := &fakeSaver{}
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	assert.Equal(t, 0, count(t, p, `SELECT COUNT(*) FROM handback_apply_skipped`), "nothing refused")
	act := peerID(t, p, "agent_actions", aohHost, 2)
	assert.Equal(t, "action:"+strconv.Itoa(act), str(t, p, `SELECT source_id FROM targets WHERE text = 'orig'`))
	assert.Equal(t, "action:"+strconv.Itoa(act)+":dup12", str(t, p, `SELECT source_id FROM targets WHERE text = 'dup'`), "the duplicate keeps its tag after the receiver's id")

	mustExec(t, p, `UPDATE targets SET status = 'done' WHERE text IN ('orig', 'dup')`)
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	assert.Equal(t, "action:2", str(t, a, `SELECT source_id FROM targets WHERE id = 11`))
	assert.Equal(t, "action:2:dup12", str(t, a, `SELECT source_id FROM targets WHERE id = 12`), "the round trip keeps the tag")
	assert.Equal(t, 2, count(t, a, `SELECT COUNT(*) FROM targets WHERE status = 'done'`))
}

// An action source whose rest is neither a 00181 duplicate tag nor a
// create_personal_targets item index is malformed.
func TestAOHActionSourceRestMustBeADupTagOrAnItem(t *testing.T) {
	spec := Tables["targets"]
	for _, v := range []string{`action:["h",2]:dup`, `action:["h",2]:x1`, `action:["h",2]:dup-1`, `action:["h",2] `,
		`action:["h",2]:`, `action:["h",2]:-1`, `action:["h",2]:+1`, `action:["h",2]:1:2`} {
		_, _, err := embeddedRefOf(spec, Row{Cols: map[string]any{"source_type": "chat", "source_id": v}}, "source_id")
		assert.Error(t, err, v)
	}
	for _, rest := range []string{":dup12", ":0", ":29"} {
		e, ok, err := embeddedRefOf(spec, Row{Cols: map[string]any{"source_type": "chat", "source_id": `action:["h",2]` + rest}}, "source_id")
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, rest, e.rest)
	}
}

// create_personal_targets' items of one action ("action:<id>:<i>") ship
// with their ":<i>" after the action's key and land as
// "action:<receiver id>:<i>", distinct values of idx_targets_action_source;
// edited on the receiver and shipped back, they return to the sender's
// values.
func TestAOHPersonalItemSourcesShip(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	mustExec(t, a, `INSERT INTO agent_actions (id, tool, args_json, surface, context_type, context_id, status) VALUES (2, 'create_personal_targets', '{}', 'targets', 'mcp_targets', 'conn-1', 'applied')`)
	mustExec(t, a, `INSERT INTO targets (id, text, period_start, period_end, source_type, source_id) VALUES (11, 'folder', '2026-12-01', '2026-12-31', 'chat', 'action:2:0')`)
	mustExec(t, a, `INSERT INTO targets (id, text, period_start, period_end, source_type, source_id) VALUES (12, 'child', '2026-12-01', '2026-12-31', 'chat', 'action:2:1')`)
	mustExec(t, p, `CREATE UNIQUE INDEX IF NOT EXISTS idx_targets_action_source ON targets(source_id) WHERE source_type = 'chat' AND source_id LIKE 'action:%' AND source_id != 'action:0'`)

	s := &fakeSaver{}
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	assert.Equal(t, 0, count(t, p, `SELECT COUNT(*) FROM handback_apply_skipped`), "nothing refused")
	act := peerID(t, p, "agent_actions", aohHost, 2)
	assert.Equal(t, "action:"+strconv.Itoa(act)+":0", str(t, p, `SELECT source_id FROM targets WHERE text = 'folder'`))
	assert.Equal(t, "action:"+strconv.Itoa(act)+":1", str(t, p, `SELECT source_id FROM targets WHERE text = 'child'`))

	mustExec(t, p, `UPDATE targets SET status = 'done' WHERE text IN ('folder', 'child')`)
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	assert.Equal(t, "action:2:0", str(t, a, `SELECT source_id FROM targets WHERE id = 11`))
	assert.Equal(t, "action:2:1", str(t, a, `SELECT source_id FROM targets WHERE id = 12`), "the round trip keeps the index")
	assert.Equal(t, 2, count(t, a, `SELECT COUNT(*) FROM targets WHERE status = 'done'`))
}
