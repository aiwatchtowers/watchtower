package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/peer"
)

const aohHost = "host-b"

var (
	atAOH     = ApplyHost{Self: aohHost, Primary: testHost}
	atPrimary = ApplyHost{Self: testHost, Primary: testHost}
)

// aohDB is the always-on host's database, its triggers installed.
func aohDB(t *testing.T) *sql.DB {
	t.Helper()
	d := openLooseDB(t)
	_, err := InstallTriggers(context.Background(), d, RoleAOH)
	require.NoError(t, err)
	return d
}

// aohWriter is the always-on host holding the lease, every account keyed.
func aohWriter(d *sql.DB) *Writer {
	return &Writer{DB: d, Host: aohHost, BaselineID: testBaseline, Epoch: 1, Role: RoleAOH, Keys: fakeKeys{}, Fence: &fakeFence{held: true}}
}

// send packs and ships every change of w not shipped yet into the zone s
// and returns the batches as the peer receives them (received).
func send(t *testing.T, w *Writer, s *fakeSaver) []Batch {
	t.Helper()
	var shipped int64
	err := w.DB.QueryRow(`SELECT shipped_seq FROM handback_ship_state WHERE baseline_id = ?`, w.BaselineID).Scan(&shipped)
	if err != nil {
		require.ErrorIs(t, err, sql.ErrNoRows)
	}
	bs := pack(t, w, uint64(shipped)+1)
	shipAll(t, w, s, bs)
	out := make([]Batch, 0, len(bs))
	for _, b := range bs {
		out = append(out, received(t, s, w.Host, b.SeqFrom))
	}
	return out
}

// received is seq of host's journal as Pull gives it: every tag's record
// decoded and merged, RecordSeq per tag (a replaced record at its first
// save's order, as Pull ranks it).
func received(t *testing.T, s *fakeSaver, host string, seq uint64) Batch {
	t.Helper()
	var out Batch
	names := make([]string, 0, len(s.saved))
	for n := range s.saved {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		bl, h, sq, tag, err := peer.ParseJournalName(n)
		if err != nil || h != host || bl != testBaseline || sq != seq {
			continue
		}
		b, err := decodeRecord(s.saved[n])
		require.NoError(t, err)
		if out.RecordSeq == nil {
			out = b
			out.Rows, out.RecordSeq, out.Accounts = nil, map[string]uint64{}, nil
		}
		out.Rows = append(out.Rows, b.Rows...)
		out.Accounts = mergeAccounts(out.Accounts, b.Accounts)
		out.RecordSeq[tag] = s.order(n)
	}
	require.NotNil(t, out.RecordSeq, "seq %d of %s not saved", seq, host)
	sort.SliceStable(out.Rows, func(i, j int) bool { return out.Rows[i].Order < out.Rows[j].Order })
	return out
}

func apply(t *testing.T, d *sql.DB, h ApplyHost, b Batch) ApplyResult {
	t.Helper()
	res, err := Apply(context.Background(), d, h, withDirectory(t, b), sameAccounts{})
	require.NoError(t, err)
	return res
}

// withDirectory gives a hand-built batch with no account directory the
// test one fakeKeys ships: every account its rows reference, keyed
// "<source>:<id>". A batch Ship built keeps its own.
func withDirectory(t *testing.T, b Batch) Batch {
	t.Helper()
	if len(b.Accounts) > 0 {
		return b
	}
	for _, r := range b.Rows {
		refs, err := rowAccountRefs(r)
		require.NoError(t, err)
		b.Accounts = mergeAccounts(b.Accounts, refs)
	}
	for i := range b.Accounts {
		b.Accounts[i].Key = fmt.Sprintf("%s:%d", b.Accounts[i].Source, b.Accounts[i].ID)
	}
	return b
}

func applyAll(t *testing.T, d *sql.DB, h ApplyHost, bs []Batch) {
	t.Helper()
	for _, b := range bs {
		res := apply(t, d, h, b)
		require.True(t, res.Applied, "%+v", res)
	}
}

func str(t *testing.T, d *sql.DB, q string, args ...any) string {
	t.Helper()
	var s string
	require.NoError(t, d.QueryRow(q, args...).Scan(&s), q)
	return s
}

// unlogged runs q on d as Apply writes: the marker set, nothing logged (a
// row both hosts hold since the seed).
func unlogged(t *testing.T, d *sql.DB, q string, args ...any) {
	t.Helper()
	mustExec(t, d, `INSERT INTO handback_applying (id) VALUES (1)`)
	mustExec(t, d, q, args...)
	mustExec(t, d, `DELETE FROM handback_applying`)
}

func TestAOHApplyWritesNoHandbackLog(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	mustExec(t, p, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'https://example.com/1.png')`)
	mustExec(t, p, `INSERT INTO custom_emojis (name, url) VALUES ('gone', 'https://example.com/g.png')`)
	s := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	mustExec(t, p, `UPDATE custom_emojis SET url = 'https://example.com/2.png' WHERE name = 'acme'`)
	mustExec(t, p, `DELETE FROM custom_emojis WHERE name = 'gone'`)
	applyAll(t, a, atAOH, send(t, testWriter(p), s))

	assert.Equal(t, "https://example.com/2.png", str(t, a, `SELECT url FROM custom_emojis WHERE name = 'acme'`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM custom_emojis WHERE name = 'gone'`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_log`), "applied rows never log: no echo")
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_applying`), "the marker is gone")
	assert.Equal(t, 2, count(t, a, `SELECT applied_seq FROM handback_applied WHERE writer_host = ? AND baseline_id = ?`, testHost, testBaseline))

	mustExec(t, a, `UPDATE custom_emojis SET url = 'https://example.com/3.png' WHERE name = 'acme'`)
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_log`), "a local write right after is logged")
}

func TestAOHApplyRepeatIsNoop(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	mustExec(t, p, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'https://example.com/1.png')`)
	s := &fakeSaver{}
	bs := send(t, testWriter(p), s)
	applyAll(t, a, atAOH, bs)
	mustExec(t, a, `UPDATE custom_emojis SET url = 'https://example.com/local.png' WHERE name = 'acme'`)

	res := apply(t, a, atAOH, bs[0])
	assert.Equal(t, ApplyResult{Applied: true}, res, "a repeat is applied already")
	assert.Equal(t, "https://example.com/local.png", str(t, a, `SELECT url FROM custom_emojis WHERE name = 'acme'`), "a repeat writes nothing")
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM custom_emojis`))
}

func TestAOHApplyCrashLeavesNoMarker(t *testing.T) {
	p := journalDB(t)
	for i := range 3 {
		mustExec(t, p, `INSERT INTO custom_emojis (name, url) VALUES (?, 'https://example.com/e.png')`, fmt.Sprintf("e%d", i))
	}
	bs := send(t, testWriter(p), &fakeSaver{})
	require.Len(t, bs, 1)
	require.Len(t, bs[0].Rows, 3)

	crashed, clean := aohDB(t), aohDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	rows := 0
	setStageHook(t, func(s string) {
		if s == stageApplyRow {
			if rows++; rows == 2 {
				cancel() // the host closes after the first row
			}
		}
	})
	_, err := Apply(ctx, crashed, atAOH, bs[0], sameAccounts{})
	require.Error(t, err)
	assert.Zero(t, count(t, crashed, `SELECT COUNT(*) FROM handback_applying`), "the marker rolled back")
	assert.Zero(t, count(t, crashed, `SELECT COUNT(*) FROM handback_applied`), "applied_seq unchanged")
	assert.Zero(t, count(t, crashed, `SELECT COUNT(*) FROM custom_emojis`), "no row of the batch")
	stageHook = nil

	applyAll(t, crashed, atAOH, bs)
	applyAll(t, clean, atAOH, bs)
	dump := func(d *sql.DB) string {
		return str(t, d, `SELECT group_concat(name || '=' || url, ',') FROM (SELECT * FROM custom_emojis ORDER BY name)`)
	}
	assert.Equal(t, dump(clean), dump(crashed), "a re-apply equals a clean run")
	assert.Zero(t, count(t, crashed, `SELECT COUNT(*) FROM handback_log`))
}

func TestAOHGapWaitsThenResends(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	s := &fakeSaver{}
	w := testWriter(p)
	mustExec(t, p, `INSERT INTO custom_emojis (name, url) VALUES ('one', 'https://example.com/1.png')`)
	first := send(t, w, s)
	mustExec(t, p, `INSERT INTO custom_emojis (name, url) VALUES ('two', 'https://example.com/2.png')`)
	second := send(t, w, s)
	require.Equal(t, uint64(2), second[0].SeqFrom)

	saved := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	second[0].SavedAt = saved
	assert.Equal(t, ApplyResult{Waiting: WaitGap}, apply(t, a, atAOH, second[0]), "seq 2 waits for seq 1")
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM custom_emojis`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_applied`))

	assert.False(t, ResendDue(saved, saved.Add(5*time.Minute)), "a young gap waits")
	assert.False(t, ResendDue(saved, saved.Add(ResendAfter)))
	assert.False(t, ResendDue(saved, time.Time{}), "no relay time: no resend")
	require.True(t, ResendDue(saved, saved.Add(ResendAfter+time.Second)), "past 10 min of relay time the gap asks again")

	zone := &fakeSaver{}
	require.NoError(t, RequestResend(context.Background(), a, zone, aohHost, testHost, testBaseline, 1))
	raw, ok := zone.saved[peer.AppliedPrefix+aohHost]
	require.True(t, ok, "applied/<self> saved")
	var rec AppliedRecord
	require.NoError(t, json.Unmarshal(raw, &rec))
	assert.Equal(t, &ResendFrom{Writer: testHost, BaselineID: testBaseline, From: 1}, rec.Resend)

	applyAll(t, a, atAOH, first)
	applyAll(t, a, atAOH, second)
	assert.Equal(t, 2, count(t, a, `SELECT COUNT(*) FROM custom_emojis`))
}

func TestAOH02_ApplyMarksKbDirty(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	mustExec(t, p, `INSERT INTO messages (channel_id, ts, user_id, text, thread_ts) VALUES ('3:C1', '1700000000.000100', '3:U1', 'hi', '')`)
	mustExec(t, p, `INSERT INTO messages (channel_id, ts, user_id, text, thread_ts) VALUES ('3:C1', '1700000100.000100', '3:U1', 'reply', '1700000000.000100')`)
	mustExec(t, p, `INSERT INTO jira_issues (account_id, key, project_key, summary, status, status_category, created_at, updated_at, synced_at) VALUES (4, 'ACME-1', 'ACME', 's', 'Open', 'todo', '', '', '')`)
	mustExec(t, p, `INSERT INTO jira_comments (account_id, issue_key, id) VALUES (4, 'ACME-2', 'c1')`)
	mustExec(t, p, `INSERT INTO gmail_messages (account_id, id, thread_id) VALUES (5, 'm1', '')`)
	s := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), s))

	keys := func() []string {
		rows, err := a.Query(`SELECT source || ' ' || key FROM kb_dirty ORDER BY 1`)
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
	want := []string{
		"gmail gmail:5:m:m1",
		"jira jira:4:ACME-1",
		"jira jira:4:ACME-2",
		"slack slack:day:3:C1:2023-11-14",
		"slack slack:thread:3:C1:1700000000.000100",
	}
	assert.Equal(t, want, keys(), "SRCDEL-03's keys")

	mustExec(t, a, `DELETE FROM kb_dirty`)
	mustExec(t, p, `DELETE FROM jira_issues WHERE key = 'ACME-1'`)
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	assert.Equal(t, []string{"jira jira:4:ACME-1"}, keys(), "a delete marks the document it leaves")
}

// The peer's ideas arrive with the peer's times, which can lie behind this
// host's index cursor, and a merge moves quotes without touching the idea that
// gets them: every document whose text changed is marked.
func TestAOHApplyMarksIdeas(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	marked := func(key string) int {
		return count(t, a, `SELECT COUNT(*) FROM kb_dirty WHERE source = 'idea' AND key = '`+key+`'`)
	}
	for _, id := range []string{"1", "2"} {
		mustExec(t, p, `INSERT INTO ideas (id, kind, title) VALUES (`+id+`, 'idea', 'acme idea')`)
		mustExec(t, p, `INSERT INTO idea_mentions (id, idea_id, source, quote) VALUES (`+id+`, `+id+`, 'jira', 'q')`)
	}
	s := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	assert.Equal(t, []int{1, 1}, []int{marked("idea:1"), marked("idea:2")}, "new ideas")

	mustExec(t, a, `DELETE FROM kb_dirty`)
	mustExec(t, p, `UPDATE idea_mentions SET idea_id = 2 WHERE id = 1`)
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	assert.Equal(t, []int{1, 1}, []int{marked("idea:1"), marked("idea:2")}, "the idea a quote left and the one it joined")

	mustExec(t, a, `DELETE FROM kb_dirty`)
	mustExec(t, p, `DELETE FROM idea_mentions WHERE id = 1`)
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	assert.Equal(t, []int{0, 1}, []int{marked("idea:1"), marked("idea:2")}, "a deleted quote")

	mustExec(t, a, `DELETE FROM kb_dirty`)
	mustExec(t, p, `DELETE FROM ideas WHERE id = 1`)
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	assert.Equal(t, []int{1, 0}, []int{marked("idea:1"), marked("idea:2")}, "a deleted idea")
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_log`), "applied rows never log: no echo")
}

func TestAOHHostScopedRowsNeverCollide(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	mustExec(t, p, `INSERT INTO pipeline_runs (id, pipeline) VALUES (1, 'digests')`)
	mustExec(t, p, `INSERT INTO pipeline_steps (id, run_id, step, total) VALUES (1, 1, 1, 2)`)
	mustExec(t, a, `INSERT INTO pipeline_runs (id, pipeline) VALUES (1, 'tracks')`)
	mustExec(t, a, `INSERT INTO pipeline_steps (id, run_id, step, total) VALUES (1, 1, 1, 5)`)
	s := &fakeSaver{}
	toAOH := send(t, testWriter(p), s)
	toPrimary := send(t, aohWriter(a), s)
	applyAll(t, a, atAOH, toAOH)
	applyAll(t, p, atPrimary, toPrimary)

	for _, c := range []struct {
		d          *sql.DB
		own, other string
		peer       string
	}{{a, "tracks", "digests", testHost}, {p, "digests", "tracks", aohHost}} {
		assert.Equal(t, c.own, str(t, c.d, `SELECT pipeline FROM pipeline_runs WHERE id = 1 AND host = ''`), "the host's own run keeps its id")
		var id int64
		require.NoError(t, c.d.QueryRow(`SELECT id FROM pipeline_runs WHERE host = ? AND origin_id = 1 AND pipeline = ?`, c.peer, c.other).Scan(&id))
		assert.NotEqual(t, int64(1), id, "the peer's run gets an id of its own")
		assert.Equal(t, 1, count(t, c.d, `SELECT COUNT(*) FROM pipeline_steps WHERE run_id = ? AND host = ? AND origin_id = 1`, id, c.peer), "the peer's step points at the peer's run here")
		assert.Equal(t, 1, count(t, c.d, `SELECT COUNT(*) FROM pipeline_steps WHERE id = 1 AND run_id = 1 AND host = ''`))
	}

	// A peer's copy is never logged: only its writer ships a host-scoped row.
	mustExec(t, a, `UPDATE pipeline_runs SET status = 'done' WHERE host = ? AND origin_id = 1`, testHost)
	assert.Empty(t, send(t, aohWriter(a), s))

	// A key naming this host (a reseed from the peer) maps back to the
	// local id.
	back := Batch{Format: Format, BaselineID: "b2", Host: aohHost, SeqFrom: 1, SeqTo: 1, Tags: []string{peer.NoAccountTag},
		Rows: []Row{{Table: "pipeline_runs", Op: "upsert", NKey: json.RawMessage(`["host-a",1]`), Cols: map[string]any{"pipeline": "digests", "status": "done"}, AcctTag: peer.NoAccountTag}}}
	applyAll(t, p, atPrimary, []Batch{back})
	assert.Equal(t, "done", str(t, p, `SELECT status FROM pipeline_runs WHERE id = 1 AND host = ''`))
	assert.Equal(t, 2, count(t, p, `SELECT COUNT(*) FROM pipeline_runs`))
}

// A step of a run this host does not hold waits (plan Task 14: "a step whose
// run is absent fails the batch as waiting") and applies nothing.
func TestAOHApplyWaitsForMissingParent(t *testing.T) {
	a := aohDB(t)
	b := Batch{Format: Format, BaselineID: testBaseline, Host: testHost, SeqFrom: 1, SeqTo: 1, Tags: []string{peer.NoAccountTag},
		Rows: []Row{
			{Table: "custom_emojis", Op: "upsert", NKey: json.RawMessage(`["acme"]`), Cols: map[string]any{"name": "acme", "url": "u"}, AcctTag: peer.NoAccountTag},
			{Table: "pipeline_steps", Op: "upsert", NKey: json.RawMessage(`["host-a",7]`), Cols: map[string]any{"run_id": json.RawMessage(`["host-a",9]`), "step": json.Number("1"), "total": json.Number("1")}, AcctTag: peer.NoAccountTag, Order: 1},
		}}
	assert.Equal(t, ApplyResult{Waiting: WaitMissingParent}, apply(t, a, atAOH, b))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM custom_emojis`), "nothing of the batch")
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_applied`))

	// The run later in the same seq: applied in one pass.
	b.Rows = append(b.Rows, Row{Table: "pipeline_runs", Op: "upsert", NKey: json.RawMessage(`["host-a",9]`), Cols: map[string]any{"pipeline": "digests"}, AcctTag: peer.NoAccountTag, Order: 2})
	assert.Equal(t, ApplyResult{Applied: true}, apply(t, a, atAOH, b))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM pipeline_steps s JOIN pipeline_runs r ON r.id = s.run_id WHERE r.host = 'host-a' AND r.origin_id = 9`))
}

// inboxRow seeds inbox item 1 on both hosts, as the seed leaves it.
func inboxRow(t *testing.T, ds ...*sql.DB) {
	t.Helper()
	for _, d := range ds {
		unlogged(t, d, `INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, status) VALUES (1, '3:C1', '1700000000.000100', '3:U1', 'mention', 'pending')`)
	}
}

func inboxStatus(t *testing.T, d *sql.DB) string {
	t.Helper()
	return str(t, d, `SELECT status FROM inbox_items WHERE id = 1`)
}

func TestAOHApplySkipsRowWithNewerLocalChange(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	inboxRow(t, p, a)
	s := &fakeSaver{}
	mustExec(t, a, `UPDATE inbox_items SET status = 'resolved' WHERE id = 1`) // not shipped yet
	mustExec(t, p, `UPDATE inbox_items SET status = 'dismissed' WHERE id = 1`)
	fromPrimary := send(t, testWriter(p), s)

	res := apply(t, a, atAOH, fromPrimary[0])
	assert.Equal(t, ApplyResult{Applied: true, Skipped: 1}, res)
	assert.Equal(t, "resolved", inboxStatus(t, a), "the unshipped local change stands")

	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	assert.Equal(t, "resolved", inboxStatus(t, p), "it ships later in relay order and wins on the peer too")
}

func TestAOHMergeOrderIgnoresHostClocks(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	inboxRow(t, p, a)
	s := &fakeSaver{}
	mustExec(t, a, `UPDATE inbox_items SET status = 'resolved' WHERE id = 1`)
	fromAOH := send(t, aohWriter(a), s) // saved first
	mustExec(t, p, `UPDATE inbox_items SET status = 'dismissed' WHERE id = 1`)
	// The primary's clock runs far behind, the AOH's far ahead: the change
	// saved later still wins.
	mustExec(t, p, `UPDATE handback_log SET created_at = '2000-01-01T00:00:00Z'`)
	mustExec(t, a, `UPDATE handback_log SET created_at = '2099-01-01T00:00:00Z'`)
	fromPrimary := send(t, testWriter(p), s) // saved second
	require.Greater(t, fromPrimary[0].RecordSeq[peer.NoAccountTag]+fromPrimary[0].RecordSeq[tagOf("slack", 3)], uint64(0))

	applyAll(t, p, atPrimary, fromAOH)
	applyAll(t, a, atAOH, fromPrimary)
	assert.Equal(t, "dismissed", inboxStatus(t, p), "the earlier save is skipped")
	assert.Equal(t, "dismissed", inboxStatus(t, a), "the later save applies")
}

func TestAOHMergeTieGoesToPrimary(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	inboxRow(t, p, a)
	// Two zones whose counters run alike: both records save at the same
	// relay order (zone_seq, pos), a tie no real zone produces.
	sp, sa := &fakeSaver{}, &fakeSaver{}
	mustExec(t, p, `UPDATE inbox_items SET status = 'dismissed' WHERE id = 1`)
	mustExec(t, a, `UPDATE inbox_items SET status = 'resolved' WHERE id = 1`)
	fromPrimary := send(t, testWriter(p), sp)
	fromAOH := send(t, aohWriter(a), sa)
	require.Equal(t, fromPrimary[0].RecordSeq, fromAOH[0].RecordSeq, "equal relay order")

	applyAll(t, p, atPrimary, fromAOH)
	applyAll(t, a, atAOH, fromPrimary)
	assert.Equal(t, "dismissed", inboxStatus(t, p), "the primary keeps its own")
	assert.Equal(t, "dismissed", inboxStatus(t, a), "the AOH takes the primary's")
}

// Ship records the relay order of its own JournalOwner rows, so a peer
// change saved before it is skipped.
func TestAOHShipRecordsRowOrder(t *testing.T) {
	p := journalDB(t)
	inboxRow(t, p)
	mustExec(t, p, `UPDATE inbox_items SET status = 'dismissed' WHERE id = 1`)
	mustExec(t, p, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'https://example.com/1.png')`)
	s := &fakeSaver{zone: 41}
	bs := send(t, testWriter(p), s)
	var seq int64
	var pos int
	require.NoError(t, p.QueryRow(`SELECT zone_seq, pos FROM handback_row_order WHERE tbl = 'inbox_items' AND nkey = '[1]'`).Scan(&seq, &pos))
	assert.Equal(t, int64(bs[0].RecordSeq[tagOf("slack", 3)]), seq, "the save's record seq")
	assert.Greater(t, seq, int64(41))
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM handback_row_order`), "only JournalOwner rows")

	// A resend of the same record keeps the first save's order.
	require.NoError(t, testWriter(p).Ship(context.Background(), s, 1))
	var again int64
	require.NoError(t, p.QueryRow(`SELECT zone_seq FROM handback_row_order WHERE tbl = 'inbox_items'`).Scan(&again))
	assert.Equal(t, seq, again)
}

func TestAOHApplyDropsWhatNeverShips(t *testing.T) {
	a := aohDB(t)
	b := Batch{Format: Format, BaselineID: testBaseline, Host: aohHost + "-x", SeqFrom: 1, SeqTo: 1, Tags: []string{peer.NoAccountTag},
		Rows: []Row{{Table: "meeting_recaps", Op: "upsert", NKey: json.RawMessage(`[1]`), Cols: map[string]any{"id": json.Number("1")}, AcctTag: peer.NoAccountTag}}}
	spec, ok := Spec("meeting_recaps")
	require.True(t, ok)
	require.True(t, spec.OneWay, "a OneWay table")
	res := apply(t, a, atAOH, b)
	assert.Equal(t, ApplyResult{Applied: true, Skipped: 1}, res, "a OneWay row from a non-primary is dropped")
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM meeting_recaps`))
}

type noAccounts struct{}

func (noAccounts) Resolve(context.Context, RowQuerier, string, string) (int64, AccountState, error) {
	return 0, AccountUnmapped, nil
}

func TestAOHApplyWaitsForUnmappedAccount(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	mustExec(t, p, `INSERT INTO jira_issues (account_id, key, project_key, summary, status, status_category, created_at, updated_at, synced_at) VALUES (4, 'ACME-1', 'ACME', 's', 'Open', 'todo', '', '', '')`)
	bs := send(t, testWriter(p), &fakeSaver{})
	res, err := Apply(context.Background(), a, atAOH, bs[0], noAccounts{})
	require.NoError(t, err)
	assert.Equal(t, ApplyResult{Waiting: WaitUnmappedAccount}, res)
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM jira_issues`))

	// Once applied, a replay is a no-op before any account is consulted
	// (the map may since have lost the account).
	res, err = Apply(context.Background(), a, atAOH, bs[0], sameAccounts{})
	require.NoError(t, err)
	require.True(t, res.Applied)
	res, err = Apply(context.Background(), a, atAOH, bs[0], noAccounts{})
	require.NoError(t, err)
	assert.Equal(t, ApplyResult{Applied: true}, res, "a replay skips the account check")
}

func TestAOHApplyRefusesOwnOrFutureBatch(t *testing.T) {
	a := aohDB(t)
	for _, b := range []Batch{
		{Format: Format, Host: aohHost, SeqFrom: 1, SeqTo: 1},
		{Format: Format + 1, Host: testHost, SeqFrom: 1, SeqTo: 1},
		{Format: Format, Host: testHost, SeqFrom: 0, SeqTo: 1},
	} {
		_, err := Apply(context.Background(), a, atAOH, b, sameAccounts{})
		assert.Error(t, err)
	}
}
