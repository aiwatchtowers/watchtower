package journal

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tablesIn maps each table with a row in bs to the last seq holding one.
func tablesIn(bs []Batch) map[string]uint64 {
	out := map[string]uint64{}
	for _, b := range bs {
		for _, r := range b.Rows {
			out[r.Table] = b.SeqFrom
		}
	}
	return out
}

// A child never ships before its NOT NULL parent: while the parent waits
// (its account has no key yet), so does the child, though its own account
// (none) would ship now.
func TestAOHPackHoldsChildOfHeldBackParent(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Keys = fakeKeys{missing: map[int64]bool{5: true}}
	mustExec(t, d, `INSERT INTO digests (id, channel_id, period_from, period_to, type, summary) VALUES (7, '5:C1', 1, 2, 'channel', 's')`)
	mustExec(t, d, `INSERT INTO digest_topics (id, digest_id, title) VALUES (11, 7, 't')`)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'u')`)

	bs := pack(t, w, 1)
	assert.Equal(t, map[string]uint64{"custom_emojis": 1}, tablesIn(bs), "the topic waits with its digest")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'digest_topics' AND shipped_seq IS NULL`))

	w.Keys = fakeKeys{}
	more := pack(t, w, 2)
	got := tablesIn(more)
	require.Contains(t, got, "digests")
	require.Contains(t, got, "digest_topics")
	assert.LessOrEqual(t, got["digests"], got["digest_topics"], "the parent ships no later than its child")
}

// Children held back with their parent take no room: with one new seq
// left, a record's worth of topics under a waiting digest does not keep an
// unrelated row logged after them from shipping.
func TestAOHPackHeldChildrenDoNotStarveLaterRows(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Keys = fakeKeys{missing: map[int64]bool{5: true}}
	for i := range MaxPackBatches - 1 {
		mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES (?, 'u')`, fmt.Sprintf("e%d", i))
		pack(t, w, 1)
	}
	require.Equal(t, MaxPackBatches-1, count(t, d, `SELECT COUNT(*) FROM handback_batches`), "one new seq left")

	mustExec(t, d, `INSERT INTO digests (id, channel_id, period_from, period_to, type, summary) VALUES (7, '5:C1', 1, 2, 'channel', 's')`)
	title := strings.Repeat("t", 4000)
	for i := range 300 {
		mustExec(t, d, `INSERT INTO digest_topics (id, digest_id, idx, title) VALUES (?, 7, ?, ?)`, 100+i, i, title)
	}
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('late', 'u')`)

	bs := pack(t, w, 1)
	var late bool
	for _, b := range bs {
		for _, r := range b.Rows {
			require.NotEqual(t, "digest_topics", r.Table, "the topics wait with their digest")
			if r.Table == "custom_emojis" && string(r.NKey) == `["late"]` {
				late = true
			}
		}
	}
	assert.True(t, late, "the unrelated row ships")
}

// A row whose nullable reference points at a parent deferred in this Pack
// is deferred with it: an llm_calls row of a run that waits for its
// automation (logged after both) ships after the run, in its seq or later,
// so the receiver never applies it before the run and loses
// automation_run_id.
func TestAOHPackNullableChildFollowsDeferredParent(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	unlogged(t, d, `INSERT INTO automations (id, slug, scope, path, origin, builtin_id, name) VALUES (9, 'brief', 'personal', 'builtin:brief', 'builtin', 'brief', 'Brief')`)
	mustExec(t, d, `INSERT INTO automation_runs (id, automation_id, trigger, status, host) VALUES (4, 9, 'manual', 'succeeded', '')`)
	mustExec(t, d, `INSERT INTO llm_calls (call_id, at, surface, purpose, automation_id, automation_run_id, host) VALUES ('c1', '2026-12-01T10:00:00Z', 'watchtower', 'automation.run', 9, 4, '')`)
	mustExec(t, d, `UPDATE automations SET name = 'Brief 2' WHERE id = 9`) // logged after both

	bs := pack(t, w, 1)
	type at struct {
		seq   uint64
		order int
	}
	pos := map[string]at{}
	for _, b := range bs {
		for _, r := range b.Rows {
			pos[r.Table] = at{b.SeqFrom, r.Order}
		}
	}
	require.Contains(t, pos, "automation_runs")
	require.Contains(t, pos, "llm_calls")
	run, call := pos["automation_runs"], pos["llm_calls"]
	assert.True(t, call.seq > run.seq || (call.seq == run.seq && call.order > run.order), "the call follows its run: run %v, call %v", run, call)
}

// Deferral memory is bounded: past maxDeferred deferred rows, a row that
// would be deferred too is left unpacked for a later Pack (not held), while
// the scan goes on, so the parent logged after its children still ships and
// the rest follow it in the next Pack. Stopping the scan instead would
// never reach that parent: each Pack reads the log from its start.
func TestAOHPackDeferralCap(t *testing.T) {
	old := maxDeferred
	maxDeferred = 2
	t.Cleanup(func() { maxDeferred = old })
	d := journalDB(t)
	w := testWriter(d)
	unlogged(t, d, `INSERT INTO digests (id, channel_id, period_from, period_to, type, summary) VALUES (7, '5:C1', 1, 2, 'channel', 's')`)
	for i := range 5 {
		mustExec(t, d, `INSERT INTO digest_topics (id, digest_id, idx, title) VALUES (?, 7, ?, 't')`, 100+i, i)
	}
	mustExec(t, d, `UPDATE digests SET summary = 's2' WHERE id = 7`) // logged after its topics
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('late', 'u')`)

	topics := func(bs []Batch) (n int, digest bool, emoji bool) {
		for _, b := range bs {
			for _, r := range b.Rows {
				switch r.Table {
				case "digest_topics":
					n++
				case "digests":
					digest = true
				case "custom_emojis":
					emoji = true
				}
			}
		}
		return
	}
	n, digest, emoji := topics(pack(t, w, 1))
	assert.True(t, digest, "the parent past the cap ships")
	assert.True(t, emoji, "the scan goes on past the cap")
	assert.Equal(t, 2, n, "only the capped deferred topics ship with it")
	assert.Equal(t, 3, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'digest_topics' AND shipped_seq IS NULL`))

	bs := pack(t, w, 2)
	n, _, _ = topics(bs)
	assert.Equal(t, 3, n, "the rest follow in the next Pack")
}

// Past the cap, a row left unpacked is not held, so a row naming it in a
// nullable reference is left too: the llm_calls row never ships before
// the run it names.
func TestAOHPackDeferralCapHoldsNullableChild(t *testing.T) {
	old := maxDeferred
	maxDeferred = 0
	t.Cleanup(func() { maxDeferred = old })
	d := journalDB(t)
	w := testWriter(d)
	unlogged(t, d, `INSERT INTO automations (id, slug, scope, path, origin, builtin_id, name) VALUES (9, 'brief', 'personal', 'builtin:brief', 'builtin', 'brief', 'Brief')`)
	mustExec(t, d, `INSERT INTO automation_runs (id, automation_id, trigger, status, host) VALUES (4, 9, 'manual', 'succeeded', '')`)
	mustExec(t, d, `INSERT INTO llm_calls (call_id, at, surface, purpose, automation_id, automation_run_id, host) VALUES ('c1', '2026-12-01T10:00:00Z', 'watchtower', 'automation.run', 9, 4, '')`)
	mustExec(t, d, `UPDATE automations SET name = 'Brief 2' WHERE id = 9`)

	got := tablesIn(pack(t, w, 1))
	assert.Contains(t, got, "automations")
	assert.NotContains(t, got, "automation_runs", "left past the cap")
	assert.NotContains(t, got, "llm_calls", "left with the run it names")

	more := tablesIn(pack(t, w, 2))
	require.Contains(t, more, "automation_runs")
	require.Contains(t, more, "llm_calls")
}

// A row to defer keeps no payload, whether it is held or, past the cap,
// left unpacked: collect's key index keeps every group of the Pack alive,
// so a left row holding its payload would undo the bound.
func TestAOHPackDeferDropsPayload(t *testing.T) {
	old := maxDeferred
	t.Cleanup(func() { maxDeferred = old })
	for _, limit := range []int{1, 0} {
		maxDeferred = limit
		p := &packer{}
		g := &group{table: "digest_topics", nkey: `[1]`, row: &Row{Table: "digest_topics"}, raw: []byte(`{}`)}
		p.deferGroup(g)
		assert.Nil(t, g.row, "limit %d", limit)
		assert.Nil(t, g.raw, "limit %d", limit)
		assert.Equal(t, limit == 0, p.overflow, "limit %d", limit)
		assert.Len(t, p.deferred, limit, "limit %d", limit)
	}
}

// A dispatched reaction command names its agent_actions row in action_id, a
// conditional reference (RemapIf: status 'dispatched'). Pack orders it after
// the action like any NOT NULL parent: while the action waits (its reaction
// context's account has no key yet), the command waits too, though its own
// account would ship; once the action ships, the command ships with or
// after it and the receiver keeps the redispatch ledger (action_id as its own
// id of the action). Shipped first, the receiver would wait on the missing
// action and, past the orphan bound, skip the command.
func TestAOHPackDispatchedReactionCommandFollowsItsAction(t *testing.T) {
	a, p := aohDB(t), journalDB(t)
	w := aohWriter(a)
	w.Keys = fakeKeys{missing: map[int64]bool{4: true}}
	mustExec(t, a, `INSERT INTO agent_actions (id, tool, args_json, surface, context_type, context_id, status)
		VALUES (2, 'create_target', '{}', 'inbox', 'reaction', '4:C1:1700000000.000100', 'pending')`)
	mustExec(t, a, `INSERT INTO reaction_commands (account_id, channel_id, message_ts, emoji, status, action_id) VALUES (3, '3:C1', '1700000000.000100', 'memo', 'dispatched', 2)`)
	mustExec(t, a, `INSERT INTO reaction_commands (account_id, channel_id, message_ts, emoji, status, action_id) VALUES (3, '3:C1', '1700000000.000100', 'eyes', 'skipped', 2)`)

	s := &fakeSaver{}
	first := send(t, w, s)
	for _, b := range first {
		for _, r := range b.Rows {
			if r.Table == "reaction_commands" {
				assert.Equal(t, "skipped", asText(r.Cols["status"]), "only the undispatched command ships: its action_id is no reference")
			}
			assert.NotEqual(t, "agent_actions", r.Table, "the action waits on its account")
		}
	}
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'reaction_commands' AND shipped_seq IS NULL`), "the dispatched command waits with its action")
	applyAll(t, p, atPrimary, first)

	w.Keys = fakeKeys{}
	more := send(t, w, s)
	got := tablesIn(more)
	require.Contains(t, got, "agent_actions")
	require.Contains(t, got, "reaction_commands")
	assert.LessOrEqual(t, got["agent_actions"], got["reaction_commands"], "the action ships no later than its command")
	applyAll(t, p, atPrimary, more)
	act := peerID(t, p, "agent_actions", aohHost, 2)
	assert.Equal(t, act, count(t, p, `SELECT action_id FROM reaction_commands WHERE emoji = 'memo'`), "the ledger names the receiver's own id of the action")
	assert.Equal(t, "dispatched", str(t, p, `SELECT status FROM reaction_commands WHERE emoji = 'memo'`))
}
