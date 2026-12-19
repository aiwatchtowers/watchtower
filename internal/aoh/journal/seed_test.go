package journal

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var seedNow = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func seedLog(t *testing.T, w *Writer, id string, mem uint64) ProducerSeed {
	t.Helper()
	s, err := SeedLog(context.Background(), w.DB, w.Role, w.BaselineID, id, mem, seedNow)
	require.NoError(t, err)
	return s
}

func slackTS(d time.Duration) string {
	return fmt.Sprintf("%d.000100", seedNow.Add(-d).Unix())
}

// The seed carries raw tables only within 30 days, plus the open issues
// whatever their age; the rest of a journalled table whole.
func TestAOHSeedRawWindowIs30Days(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	unlogged(t, p, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('3:C1', ?, '3:U1', 'fresh')`, slackTS(24*time.Hour))
	unlogged(t, p, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('3:C1', ?, '3:U1', 'stale')`, slackTS(40*24*time.Hour))
	old := seedNow.Add(-90 * 24 * time.Hour).Format(time.RFC3339)
	fresh := seedNow.Add(-2 * 24 * time.Hour).Format(time.RFC3339)
	for _, r := range []struct{ key, cat, upd string }{{"A-1", "indeterminate", old}, {"A-2", "done", old}, {"A-3", "done", fresh}} {
		unlogged(t, p, `INSERT INTO jira_issues (account_id, key, project_key, summary, status, status_category, created_at, updated_at, synced_at) VALUES (4, ?, 'A', 's', 'x', ?, ?3, ?3, ?3)`, r.key, r.cat, r.upd)
	}
	target(t, p, 1, "old target") // not raw: always whole
	mustExec(t, p, `DELETE FROM handback_log`)

	s := seedLog(t, testWriter(p), "req-1", 0)
	assert.Equal(t, uint64(0), s.Skip)
	sv := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), sv))
	assert.Equal(t, "fresh", str(t, a, `SELECT group_concat(text) FROM messages`))
	assert.Equal(t, "A-1,A-3", str(t, a, `SELECT group_concat(key) FROM (SELECT key FROM jira_issues ORDER BY key)`))
	assert.Equal(t, "old target", texts(t, a))
	pending, err := SeedPending(context.Background(), p, s.Last)
	require.NoError(t, err)
	assert.Zero(t, pending)
}

// The seed ships every account's watermarks (a projection row) and the
// workspace's, and the receiver merges them onto its own rows.
func TestAOHSeedShipsProjections(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	for _, d := range []*sql.DB{p, a} {
		unlogged(t, d, `INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (3, 'T1', '3:U1')`)
		unlogged(t, d, `INSERT INTO workspace (id, name) VALUES ('T1', 'acme')`)
	}
	unlogged(t, p, `UPDATE slack_accounts SET search_last_date = '2026-12-10'`)
	unlogged(t, p, `UPDATE workspace SET inbox_last_processed_ts = 1765000000`)
	seedLog(t, testWriter(p), "req-1", 0)
	sv := &fakeSaver{}
	bs := send(t, testWriter(p), sv)
	require.NotEmpty(t, bs)
	assert.Contains(t, tables(bs...), "slack_accounts")
	assert.Contains(t, tables(bs...), "workspace")
	applyAll(t, a, atAOH, bs)
	assert.Equal(t, "2026-12-10", str(t, a, `SELECT search_last_date FROM slack_accounts`))
	assert.Equal(t, "1765000000", str(t, a, `SELECT CAST(inbox_last_processed_ts AS INTEGER) FROM workspace`))
	// Nothing logged by the apply, nothing more to ship.
	assert.Empty(t, send(t, aohWriter(a), sv))
	assert.Empty(t, send(t, testWriter(p), sv))
}

// Skip is the seq packed before the seed: an asker skipping to it loses
// nothing, the snapshot carries those rows; End is the last seq with a
// seed row, set once all are packed.
func TestAOHSeedSkipAndEnd(t *testing.T) {
	ctx := context.Background()
	p, a := journalDB(t), aohDB(t)
	target(t, p, 1, "one")
	sv := &fakeSaver{}
	first := send(t, testWriter(p), sv) // seq 1: the asker never gets it
	require.Len(t, first, 1)
	s := seedLog(t, testWriter(p), "req-1", 7)
	assert.Equal(t, uint64(1), s.Skip)

	got, _, err := ReadSeed(ctx, p)
	require.NoError(t, err)
	assert.False(t, got.Done, "packing")
	end, done, err := FinishSeed(ctx, p, testBaseline, "other")
	require.NoError(t, err)
	assert.False(t, done, "another request's end is never set")
	assert.Zero(t, end)

	bs := send(t, testWriter(p), sv)
	end, done, err = FinishSeed(ctx, p, testBaseline, "req-1")
	require.NoError(t, err)
	assert.True(t, done)
	assert.Equal(t, bs[len(bs)-1].SeqTo, end)
	got, ok, err := ReadSeed(ctx, p)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, SeedOffer{ID: "req-1", Skip: 1, End: end, Done: true, Mem: 7}, got.SeedOffer)

	require.NoError(t, SetAside(ctx, a, RoleAOH, "req-1"))
	require.NoError(t, SkipTo(ctx, a, "req-1", testHost, testBaseline, s.Skip))
	applyAll(t, a, atAOH, bs)
	assert.Equal(t, "one", texts(t, a))
	require.NoError(t, ClearSeed(ctx, p))
	_, ok, err = ReadSeed(ctx, p)
	require.NoError(t, err)
	assert.False(t, ok)
}

// The asker's own unshipped changes survive the snapshot: an edit, a
// delete and a new row are set aside, the snapshot overwrites, Replay puts
// them back and they still ship. Writers: the asker (its change, logged
// before the request) and the producer's snapshot (applied after): the
// asker's unshipped change wins, as Apply's merge rule says.
func TestAOHOfflineInboxEditSurvivesReseed(t *testing.T) {
	ctx := context.Background()
	p, a := journalDB(t), aohDB(t)
	for _, id := range []int{1, 2} {
		unlogged(t, p, `INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, status) VALUES (?, '3:C1', ?, '3:U1', 'mention', 'pending')`, id, fmt.Sprintf("1700000000.00010%d", id))
	}
	unlogged(t, p, `INSERT INTO inbox_learned_rules (id, rule_type, scope_key, weight, source, last_updated) VALUES (1, 'source_mute', '3:C1', 1.0, 'implicit', '2026-12-01')`)
	sv := &fakeSaver{}
	seedLog(t, testWriter(p), "seed-0", 0)
	applyAll(t, a, atAOH, send(t, testWriter(p), sv))
	require.Equal(t, 2, count(t, a, `SELECT COUNT(*) FROM inbox_items`))
	mustExec(t, a, `DELETE FROM handback_log`)

	// Offline on the AOH: dismiss #1, delete #2.
	mustExec(t, a, `UPDATE inbox_items SET status = 'dismissed' WHERE id = 1`)
	mustExec(t, a, `DELETE FROM inbox_items WHERE id = 2`)
	// and a learned rule, a Journal row the merge rule does not guard.
	mustExec(t, a, `UPDATE inbox_learned_rules SET weight = 2.5`)
	require.NoError(t, SetAside(ctx, a, RoleAOH, "req-1"))
	st, err := ReadAsker(ctx, a)
	require.NoError(t, err)
	assert.Equal(t, AskerState{ID: "req-1", Phase: PhaseAsked}, st)

	// Asked again after a restart: the saved state is kept.
	unlogged(t, a, `UPDATE inbox_items SET status = 'pending' WHERE id = 1`)
	require.NoError(t, SetAside(ctx, a, RoleAOH, "req-1"))

	// Set aside, the keys stay out of Pack until Replay (no state of them
	// ships, the saved copy is never pruned), and a seed this host
	// produces meanwhile does not wait for them.
	applyAll(t, p, atPrimary, send(t, aohWriter(a), sv))
	assert.Equal(t, "pending", str(t, p, `SELECT status FROM inbox_items WHERE id = 1`))
	assert.Equal(t, 2, count(t, p, `SELECT COUNT(*) FROM inbox_items`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq IS NOT NULL`))
	pending, err := SeedPending(ctx, a, 1<<40)
	require.NoError(t, err)
	assert.Zero(t, pending)

	// The snapshot: Apply's merge rule skips the Inbox rows (an unshipped
	// owner change wins), the rule is overwritten.
	s := seedLog(t, testWriter(p), "req-1", 0)
	require.NoError(t, SkipTo(ctx, a, "req-1", testHost, testBaseline, s.Skip))
	applyAll(t, a, atAOH, send(t, testWriter(p), sv))
	require.Equal(t, "1", str(t, a, `SELECT CAST(weight AS INTEGER) FROM inbox_learned_rules`))

	require.NoError(t, Replay(ctx, a, "req-1", testHost))
	assert.Equal(t, "dismissed", str(t, a, `SELECT status FROM inbox_items WHERE id = 1`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM inbox_items WHERE id = 2`))
	assert.Equal(t, "2.5", str(t, a, `SELECT CAST(weight AS TEXT) FROM inbox_learned_rules`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_log WHERE payload IS NOT NULL`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_applying`))
	st, err = ReadAsker(ctx, a)
	require.NoError(t, err)
	assert.Equal(t, AskerState{Seeded: testHost}, st)

	// They still ship, and the primary takes them.
	applyAll(t, p, atPrimary, send(t, aohWriter(a), sv))
	assert.Equal(t, "dismissed", str(t, p, `SELECT status FROM inbox_items WHERE id = 1`))
	assert.Zero(t, count(t, p, `SELECT COUNT(*) FROM inbox_items WHERE id = 2`))
	assert.Equal(t, "2.5", str(t, p, `SELECT CAST(weight AS TEXT) FROM inbox_learned_rules`))

	// A replay of a request no longer stored changes nothing.
	require.NoError(t, Replay(ctx, a, "req-1", testHost))
}

// A crash between the snapshot and the replay: the set-aside is in the
// file (one tx with the marker), so a restart's Replay still puts it back.
func TestAOHOfflineInboxEditSurvivesReseedCrashBetween(t *testing.T) {
	ctx := context.Background()
	p, a := journalDB(t), aohDB(t)
	unlogged(t, p, `INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, status) VALUES (1, '3:C1', '1700000000.000100', '3:U1', 'mention', 'pending')`)
	unlogged(t, a, `INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, status) VALUES (1, '3:C1', '1700000000.000100', '3:U1', 'mention', 'pending')`)
	mustExec(t, a, `UPDATE inbox_items SET status = 'dismissed'`)
	// A new row of the AOH whose id the snapshot gives another row.
	target(t, a, 5, "aoh own")
	target(t, p, 5, "mac own")
	require.NoError(t, SetAside(ctx, a, RoleAOH, "req-1"))
	s := seedLog(t, testWriter(p), "req-1", 0)
	require.NoError(t, SkipTo(ctx, a, "req-1", testHost, testBaseline, s.Skip))
	unlogged(t, a, `DELETE FROM targets`) // as if the snapshot replaced it
	applyAll(t, a, atAOH, send(t, testWriter(p), &fakeSaver{}))

	// "Restart": a fresh handle on the same state.
	st, err := ReadAsker(ctx, a)
	require.NoError(t, err)
	assert.Equal(t, PhaseSkipped, st.Phase)
	require.NoError(t, Replay(ctx, a, st.ID, testHost))
	assert.Equal(t, "dismissed", str(t, a, `SELECT status FROM inbox_items`))
	assert.Equal(t, 2, count(t, a, `SELECT COUNT(*) FROM targets`), "the own row lands under a new id")
	assert.Equal(t, "aoh own", str(t, a, `SELECT text FROM targets WHERE host = ''`))
}

// The markers never show as a writer in the applied record.
func TestAOHSeedMarkersStayOutOfApplied(t *testing.T) {
	ctx := context.Background()
	p := journalDB(t)
	seedLog(t, testWriter(p), "req-1", 0)
	require.NoError(t, SetAside(ctx, p, RolePrimary, "req-2"))
	tx, err := p.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	got, err := appliedSeqs(ctx, tx)
	require.NoError(t, err)
	assert.Empty(t, got)
}

// The set-aside keeps a value's type: blob, integer, real, text, NULL.
func TestAOHSetAsideCodecKeepsTypes(t *testing.T) {
	for _, v := range []any{nil, int64(42), 1.5, "x", []byte{0, 1, 2}} {
		raw, err := encodeAside(v)
		require.NoError(t, err)
		back, err := decodeAside(raw)
		require.NoError(t, err)
		assert.Equal(t, v, back)
	}
}

// Replay puts a set-aside row back with only its writable columns (a
// messages row: ts_unix is generated), lets an edit made after the
// set-aside win over the saved copy, and refuses to run before SkipTo.
func TestAOHReplayGeneratedColumnsAndNewerEdit(t *testing.T) {
	ctx := context.Background()
	p, a := journalDB(t), aohDB(t)
	mustExec(t, a, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('3:C1', '1765000000.000100', '3:U1', 'aoh text')`)
	target(t, a, 5, "aoh before")
	require.NoError(t, SetAside(ctx, a, RoleAOH, "req-1"))

	err := Replay(ctx, a, "req-1", testHost)
	require.Error(t, err, "before SkipTo the snapshot has not come yet")

	// After the set-aside, before the snapshot: the owner edits the
	// target again. That later log row wins over the saved copy.
	mustExec(t, a, `UPDATE targets SET text = 'aoh after' WHERE id = 5`)
	s := seedLog(t, testWriter(p), "req-1", 0)
	require.NoError(t, SkipTo(ctx, a, "req-1", testHost, testBaseline, s.Skip))
	unlogged(t, a, `DELETE FROM messages`) // as if the snapshot replaced it
	require.NoError(t, Replay(ctx, a, "req-1", testHost))

	assert.Equal(t, "aoh text", str(t, a, `SELECT text FROM messages WHERE ts = '1765000000.000100'`))
	assert.Equal(t, 1765000000, count(t, a, `SELECT CAST(ts_unix AS INTEGER) FROM messages`))
	assert.Equal(t, "aoh after", str(t, a, `SELECT text FROM targets WHERE id = 5`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_log WHERE payload IS NOT NULL`))
}

// Both hosts reseed at once: this host sets its unshipped change aside
// for its own request, then produces a seed for the peer's. The seed
// leaves the set-aside key out (its row would read as a later edit and
// Replay would drop the saved change); the key ships after the replay.
func TestAOHSeedSkipsSetAsideKeys(t *testing.T) {
	ctx := context.Background()
	p, a := journalDB(t), aohDB(t)
	unlogged(t, a, `INSERT INTO inbox_learned_rules (id, rule_type, scope_key, weight, source, last_updated) VALUES (1, 'source_mute', '3:C1', 1.0, 'implicit', '2026-12-01')`)
	mustExec(t, a, `UPDATE inbox_learned_rules SET weight = 2.5`)
	target(t, a, 7, "aoh own")
	require.NoError(t, SetAside(ctx, a, RoleAOH, "req-1"))
	mustExec(t, a, `UPDATE handback_log SET payload = NULL WHERE tbl = 'targets'`) // only the rule set aside

	seedLog(t, aohWriter(a), "peer-req", 0)
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'inbox_learned_rules'`), "no seed row for the set-aside key")
	assert.Equal(t, 2, count(t, a, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'targets'`), "other keys are seeded")

	s := seedLog(t, testWriter(p), "req-1", 0)
	require.NoError(t, SkipTo(ctx, a, "req-1", testHost, testBaseline, s.Skip))
	unlogged(t, a, `UPDATE inbox_learned_rules SET weight = 1.0`) // as if the snapshot replaced it
	require.NoError(t, Replay(ctx, a, "req-1", testHost))
	assert.Equal(t, "2.5", str(t, a, `SELECT CAST(weight AS TEXT) FROM inbox_learned_rules`))
	assert.Contains(t, packedTables(t, aohWriter(a)), "inbox_learned_rules", "the key ships after the replay")
}

// packedTables packs every unshipped change of w and lists the tables.
func packedTables(t *testing.T, w *Writer) []string {
	t.Helper()
	var out []string
	for _, b := range pack(t, w, 1) {
		for _, r := range b.Rows {
			out = append(out, r.Table)
		}
	}
	return out
}

// The other order: this host logs a seed for the peer, then opens its own
// reseed before the seed is packed. The seed's rows are no change of its
// own: a key only in the seed is not set aside (it ships on, and the seed
// stays pending until it does), and a key changed here as well is set
// aside on its own row and replayed over the snapshot, the seed row not
// counting as a newer edit.
func TestAOHSetAsideSkipsSeedRows(t *testing.T) {
	ctx := context.Background()
	p, a := journalDB(t), aohDB(t)
	unlogged(t, a, `INSERT INTO inbox_learned_rules (id, rule_type, scope_key, weight, source, last_updated) VALUES (1, 'source_mute', '3:C1', 1.0, 'implicit', '2026-12-01')`)
	mustExec(t, a, `UPDATE inbox_learned_rules SET weight = 2.5`) // changed here, not shipped
	unlogged(t, a, `INSERT INTO targets (id, text, period_start, period_end) VALUES (7, 'seed only', '2026-12-01', '2026-12-31')`)

	ps := seedLog(t, aohWriter(a), "peer-req", 0)
	require.NoError(t, SetAside(ctx, a, RoleAOH, "req-1"))
	assert.Equal(t, 0, count(t, a, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'targets' AND payload IS NOT NULL`), "a seed-only key is not set aside")
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'inbox_learned_rules' AND payload IS NOT NULL AND id < (SELECT MIN(id) FROM handback_log WHERE tbl = 'targets')`), "set aside on its own row")
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'inbox_learned_rules'`), "the set-aside key's seed row is dropped")
	n, err := SeedPending(ctx, a, ps.Last)
	require.NoError(t, err)
	assert.Positive(t, n, "the seed-only row still has to ship")
	// The peer took this host's seed before this host replays its own:
	// the markers go, and nothing of the seed may read as a newer edit.
	require.NoError(t, ClearSeed(ctx, a))

	s := seedLog(t, testWriter(p), "req-1", 0)
	require.NoError(t, SkipTo(ctx, a, "req-1", testHost, testBaseline, s.Skip))
	unlogged(t, a, `UPDATE inbox_learned_rules SET weight = 1.0`) // as if the snapshot replaced it
	require.NoError(t, Replay(ctx, a, "req-1", testHost))
	assert.Equal(t, "2.5", str(t, a, `SELECT CAST(weight AS TEXT) FROM inbox_learned_rules`), "the seed row is no newer edit")
	tables := packedTables(t, aohWriter(a))
	assert.Contains(t, tables, "inbox_learned_rules")
	assert.Contains(t, tables, "targets")
}

// A seed stored without the #seed-first marker (a file from before it)
// counts no row as a seed row: the local edit is set aside as before.
func TestAOHSetAsideWithoutSeedFirstMarker(t *testing.T) {
	ctx := context.Background()
	a := aohDB(t)
	unlogged(t, a, `INSERT INTO inbox_learned_rules (id, rule_type, scope_key, weight, source, last_updated) VALUES (1, 'source_mute', '3:C1', 1.0, 'implicit', '2026-12-01')`)
	mustExec(t, a, `UPDATE inbox_learned_rules SET weight = 2.5`)
	seedLog(t, aohWriter(a), "peer-req", 0)
	mustExec(t, a, `DELETE FROM handback_applied WHERE writer_host = '#seed-first'`)
	require.NoError(t, SetAside(ctx, a, RoleAOH, "req-1"))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'inbox_learned_rules' AND payload IS NOT NULL`))
}
