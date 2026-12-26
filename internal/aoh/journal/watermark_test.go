package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The sticky watermark void (#3122, AOH-04, ask #2682): watermark.go.

// aohVoided is an always-on host that shipped its workspace watermark at
// shipped while holding the lease, then lost it and advanced the watermark
// to late after the cut-off; a Pack without the lease voided the key.
func aohVoided(t *testing.T, shipped, late string) (*sql.DB, *Writer, *fakeSaver) {
	t.Helper()
	d := journalDB(t)
	w := testWriter(d)
	w.Role = RoleAOH
	mustExec(t, d, `INSERT INTO workspace (id, name) VALUES ('T1', 'acme')`)
	s := &fakeSaver{}
	if shipped != "" {
		mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = `+shipped)
		mustExec(t, d, `UPDATE handback_log SET created_at = ?`, beforeCut)
		shipAll(t, w, s, pack(t, w, 1))
		require.Contains(t, savedText(s), shipped)
	}
	w.Fence = &fakeFence{held: false, cut: cut}
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = `+late)
	mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE shipped_seq IS NULL`, afterCut)
	shipAll(t, w, s, pack(t, w, 1))
	require.NotContains(t, savedText(s), late)
	return d, w, s
}

func voidedKeyCount(t *testing.T, d *sql.DB) int {
	t.Helper()
	return count(t, d, `SELECT COUNT(*) FROM handback_watermarks WHERE voided_at != ''`)
}

func rewind(t *testing.T, d *sql.DB) int {
	t.Helper()
	n, err := RewindVoidedWatermarks(context.Background(), d)
	require.NoError(t, err)
	return n
}

func inboxTS(t *testing.T, d *sql.DB) float64 {
	t.Helper()
	var v float64
	require.NoError(t, d.QueryRow(`SELECT inbox_last_processed_ts FROM workspace`).Scan(&v))
	return v
}

// TestAOHVoidStaysUntilRewound: the bug of #3122. A later change of the
// voided row, on the old host holding the lease again, used to ship the
// row's current watermark, past the void cut-off: the peer took it and
// skipped the window nobody shipped. Now the key ships nothing until the
// rewind; the rewind takes the watermark back to what the peer has, and
// the holder's own processing ships it from there.
func TestAOHVoidStaysUntilRewound(t *testing.T) {
	d, w, s := aohVoided(t, "100.5", "4242.5")
	require.Equal(t, 1, voidedKeyCount(t, d))

	w.Fence = &fakeFence{held: true}
	mustExec(t, d, `UPDATE workspace SET compose_last_run_ts = 77.5`)
	shipAll(t, w, s, pack(t, w, 1))
	assert.NotContains(t, savedText(s), "4242.5", "the later change carries no watermark past the void")
	assert.NotContains(t, savedText(s), "77.5", "nothing of the key ships before the rewind")
	assert.Positive(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'workspace' AND shipped_seq IS NULL`), "its log rows wait unpacked")

	ok, err := HasVoidedWatermarks(context.Background(), d)
	require.NoError(t, err)
	require.True(t, ok)
	shipped := count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq IS NOT NULL`)
	assert.Equal(t, 1, rewind(t, d))
	assert.InDelta(t, 100.5, inboxTS(t, d), 0, "back to the shipped value, the peer's")
	assert.Equal(t, 0, voidedKeyCount(t, d))
	assert.Equal(t, shipped, count(t, d, `SELECT COUNT(*) FROM handback_log`), "the rewind is not journalled, and the key's held log rows are gone")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_applying`))

	// The held rows would ship the rewound state at their old place in the
	// log, ahead of the recovery's rows (codex review): nothing ships now.
	before := savedText(s)
	shipAll(t, w, s, pack(t, w, 1))
	assert.Equal(t, before, savedText(s), "no stale row of the key ships after the rewind")

	// The holder processes the window itself; its watermark advances and ships.
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 4343.5`)
	shipAll(t, w, s, pack(t, w, 1))
	assert.Contains(t, savedText(s), "4343.5")
	assert.Equal(t, 0, rewind(t, d), "nothing left to rewind")
}

// TestAOHVoidHostGoneForGood: a host that never holds the lease again
// ships nothing of the voided key, also after its next changes; the peer
// keeps its own watermark.
func TestAOHVoidHostGoneForGood(t *testing.T) {
	d, w, s := aohVoided(t, "", "4242.5")
	for _, v := range []string{"4300.5", "4400.5"} {
		mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = `+v)
		mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE shipped_seq IS NULL`, afterCut)
		shipAll(t, w, s, pack(t, w, 1))
		assert.NotContains(t, savedText(s), v)
	}
	assert.NotContains(t, savedText(s), "inbox_last_processed_ts")
	assert.Equal(t, 1, voidedKeyCount(t, d), "still void")
}

// TestAOHVoidSurvivesRestartUntilRewound: a crash between the void and the
// rewind (a new Writer on the same file: a restart) keeps the key void:
// Pack holds it under the regained lease, and the rewind owed takes it.
func TestAOHVoidSurvivesRestartUntilRewound(t *testing.T) {
	d, _, s := aohVoided(t, "", "4242.5")
	w := testWriter(d)
	w.Role = RoleAOH
	shipAll(t, w, s, pack(t, w, 1))
	mustExec(t, d, `UPDATE workspace SET compose_last_run_ts = 77.5`)
	shipAll(t, w, s, pack(t, w, 1))
	assert.NotContains(t, savedText(s), "4242.5")
	ok, err := HasVoidedWatermarks(context.Background(), d)
	require.NoError(t, err)
	assert.True(t, ok, "the rewind is owed across the restart")
	assert.Equal(t, 1, rewind(t, d))
	assert.InDelta(t, 0, inboxTS(t, d), 0, "nothing shipped or applied: back to empty")
}

// TestAOHVoidSecondVoidKeepsFirstCut: a second void of a key before its
// rewind keeps the first cut-off.
func TestAOHVoidSecondVoidKeepsFirstCut(t *testing.T) {
	d, w, s := aohVoided(t, "", "4242.5")
	w.Fence = &fakeFence{held: false, cut: cut.Add(time.Hour)}
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 5000.5`)
	mustExec(t, d, `UPDATE handback_log SET created_at = '2026-12-01T11:00:00.001Z' WHERE shipped_seq IS NULL`)
	shipAll(t, w, s, pack(t, w, 1))
	var at string
	require.NoError(t, d.QueryRow(`SELECT voided_at FROM handback_watermarks`).Scan(&at))
	assert.Contains(t, at, "2026-12-01T10:00:00")
}

// TestAOHRewindNeverRaises: a watermark reset below its safe value since
// the void (a re-sync from the start) stays where it is.
func TestAOHRewindNeverRaises(t *testing.T) {
	d, _, _ := aohVoided(t, "100.5", "4242.5")
	mustExec(t, d, `INSERT OR IGNORE INTO handback_applying (id) VALUES (1)`)
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 3.5`)
	mustExec(t, d, `DELETE FROM handback_applying`)
	assert.Equal(t, 1, rewind(t, d))
	assert.InDelta(t, 3.5, inboxTS(t, d), 0)
}

// TestAOHSafeFromApplied: a watermark the host applied from its peer is
// safe too; the merge keeps the larger one (and never moves back).
func TestAOHSafeFromApplied(t *testing.T) {
	d, _, _ := aohVoided(t, "100.5", "4242.5")
	project := func(v float64) {
		t.Helper()
		tx, err := d.Begin()
		require.NoError(t, err)
		require.NoError(t, ProjectCursors(context.Background(), tx, "workspace", 0, map[string]any{"inbox_last_processed_ts": json.Number(jsonFloat(v))}))
		require.NoError(t, tx.Commit())
	}
	project(200.5)
	project(150.5) // older: the safe value stays
	assert.Equal(t, 1, rewind(t, d))
	assert.InDelta(t, 200.5, inboxTS(t, d), 0)
}

func jsonFloat(v float64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// TestAOHRewindEmailPairAndFirstCycle: email_accounts' last_uid and
// uidvalidity rewind as a pair; first_cycle_at stays when the peer has it
// and goes empty when not; a column with no safe value goes empty.
func TestAOHRewindEmailPairAndFirstCycle(t *testing.T) {
	ctx := context.Background()
	d := journalDB(t)
	mustExec(t, d, `INSERT INTO email_accounts (id, provider, host, port, email_address, folder, last_uid, uidvalidity) VALUES (2, 'imap', 'mail.example.com', 993, 'a@example.com', 'INBOX', 500, 7)`)
	mustExec(t, d, `INSERT INTO slack_accounts (id, team_id, current_user_id, first_cycle_at, search_last_date) VALUES (3, 'T1', '3:U1', '2026-12-01', '2026-12-02')`)
	tx, err := d.Begin()
	require.NoError(t, err)
	require.NoError(t, mergeSafe(ctx, tx, "email_accounts", "[2]", sql.NullInt64{Int64: 2, Valid: true}, "imap", map[string]any{"last_uid": json.Number("40"), "uidvalidity": json.Number("7")}, false))
	require.NoError(t, mergeSafe(ctx, tx, "email_accounts", "[2]", sql.NullInt64{Int64: 2, Valid: true}, "imap", map[string]any{"last_uid": json.Number("30"), "uidvalidity": json.Number("7")}, false))
	require.NoError(t, mergeSafe(ctx, tx, "slack_accounts", "[3]", sql.NullInt64{Int64: 3, Valid: true}, "slack", map[string]any{"first_cycle_at": "2026-11-30"}, false))
	require.NoError(t, markWatermarkVoid(ctx, tx, "email_accounts", "[2]", "c", sql.NullInt64{Int64: 2, Valid: true}, "imap"))
	require.NoError(t, markWatermarkVoid(ctx, tx, "slack_accounts", "[3]", "c", sql.NullInt64{Int64: 3, Valid: true}, "slack"))
	require.NoError(t, markWatermarkVoid(ctx, tx, "messages", "[1]", "c", sql.NullInt64{}, ""), "not a projection: no mark")
	require.NoError(t, tx.Commit())
	assert.Equal(t, 2, voidedKeyCount(t, d))
	assert.Equal(t, 2, rewind(t, d))

	var lu, uv int64
	require.NoError(t, d.QueryRow(`SELECT last_uid, uidvalidity FROM email_accounts WHERE id = 2`).Scan(&lu, &uv))
	assert.Equal(t, [2]int64{40, 7}, [2]int64{lu, uv}, "the larger last_uid of the same uidvalidity")
	var first, search string
	require.NoError(t, d.QueryRow(`SELECT first_cycle_at, search_last_date FROM slack_accounts WHERE id = 3`).Scan(&first, &search))
	assert.Equal(t, "2026-12-01", first, "the peer has a first cycle: the stamp stays")
	assert.Empty(t, search, "no safe value: empty")

	// Another uidvalidity never replaces a safe pair: the peer keeps its
	// own non-zero one (ProjectCursors). The host's mailbox reset since
	// (local 9 under 5): no safe UID is known under 5, so last_uid goes to
	// 0 under 5 — never raised to the safe last_uid, never put back on a
	// uidvalidity the mailbox left.
	mustExec(t, d, `UPDATE email_accounts SET last_uid = 9, uidvalidity = 5 WHERE id = 2`)
	tx, err = d.Begin()
	require.NoError(t, err)
	require.NoError(t, mergeSafe(ctx, tx, "email_accounts", "[2]", sql.NullInt64{Int64: 2, Valid: true}, "imap", map[string]any{"last_uid": json.Number("3"), "uidvalidity": json.Number("8")}, false))
	require.NoError(t, markWatermarkVoid(ctx, tx, "email_accounts", "[2]", "c", sql.NullInt64{Int64: 2, Valid: true}, "imap"))
	require.NoError(t, tx.Commit())
	assert.Equal(t, 1, rewind(t, d))
	require.NoError(t, d.QueryRow(`SELECT last_uid, uidvalidity FROM email_accounts WHERE id = 2`).Scan(&lu, &uv))
	assert.Equal(t, [2]int64{0, 5}, [2]int64{lu, uv})
	var safe string
	require.NoError(t, d.QueryRow(`SELECT safe FROM handback_watermarks WHERE tbl = 'email_accounts'`).Scan(&safe))
	assert.JSONEq(t, `{"last_uid":40,"uidvalidity":7}`, safe)

	// A row applied from the peer (ProjectCursors) is the pair it holds:
	// the peer's own mailbox reset (20 under 5) replaces the safe pair, and
	// the rewind then lowers the host's last_uid under 5 to it.
	mustExec(t, d, `UPDATE email_accounts SET last_uid = 50, uidvalidity = 5 WHERE id = 2`)
	tx, err = d.Begin()
	require.NoError(t, err)
	require.NoError(t, ProjectCursors(ctx, tx, "email_accounts", 2, map[string]any{"last_uid": json.Number("20"), "uidvalidity": json.Number("5")}))
	require.NoError(t, markWatermarkVoid(ctx, tx, "email_accounts", "[2]", "c", sql.NullInt64{Int64: 2, Valid: true}, "imap"))
	require.NoError(t, tx.Commit())
	assert.Equal(t, 1, rewind(t, d))
	require.NoError(t, d.QueryRow(`SELECT last_uid, uidvalidity FROM email_accounts WHERE id = 2`).Scan(&lu, &uv))
	assert.Equal(t, [2]int64{20, 5}, [2]int64{lu, uv})
}

func TestAOHWatermarkLessOrder(t *testing.T) {
	assert.True(t, watermarkLess(int64(2), 3.5))
	assert.True(t, watermarkLess(9.5, "1"), "numbers sort below text")
	assert.True(t, watermarkLess("2026-01-01", "2026-01-02"))
	assert.False(t, watermarkLess("b", int64(1)))
	assert.True(t, watermarkEqual(int64(3), 3.0))
}

// TestAOHLeaveDropsWatermarks: the old link's safe values and voids go
// with it (codex review of #3122): a later link on the same file owes no
// rewind from the old one and trusts no value the old peer had.
func TestAOHLeaveDropsWatermarks(t *testing.T) {
	d, _, _ := aohVoided(t, "100.5", "4242.5")
	require.Equal(t, 1, voidedKeyCount(t, d))
	require.NoError(t, Leave(context.Background(), d))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_watermarks`))
}

// TestAOHRewindKeepsHostLocalFloors (#3137, IDEA-01): ideas_transcript_floor
// is over meeting_transcripts, which never travel (AOH-03); the peer's
// value says nothing about this host's meeting ids. The rewind keeps the
// host's own floor, with or without a safe value, so old meetings are not
// mined again; the floors over shared ids still rewind.
func TestAOHRewindKeepsHostLocalFloors(t *testing.T) {
	for _, tc := range []struct {
		name string
		safe map[string]any
	}{
		{"peer value lower", map[string]any{"ideas_transcript_floor": json.Number("2"), "ideas_digest_floor": json.Number("5")}},
		{"no peer value", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			d, _, _ := aohVoided(t, "", "4242.5")
			mustExec(t, d, `INSERT OR IGNORE INTO handback_applying (id) VALUES (1)`)
			mustExec(t, d, `UPDATE workspace SET ideas_transcript_floor = 60, ideas_digest_floor = 70`)
			mustExec(t, d, `DELETE FROM handback_applying`)
			if tc.safe != nil {
				tx, err := d.Begin()
				require.NoError(t, err)
				require.NoError(t, mergeSafe(ctx, tx, "workspace", "[]", sql.NullInt64{}, "", tc.safe, true))
				require.NoError(t, tx.Commit())
			}
			assert.Equal(t, 1, rewind(t, d))
			assert.Equal(t, 60, count(t, d, `SELECT ideas_transcript_floor FROM workspace`), "this host's meetings stay mined")
			want := 0
			if tc.safe != nil {
				want = 5
			}
			assert.Equal(t, want, count(t, d, `SELECT ideas_digest_floor FROM workspace`), "a shared-id floor still rewinds")
		})
	}
}

// TestAOHRewindRelogsUnderSeed (#3136): a seed stored before the lease
// loss lost its row of the voided key (the void deletes every unsent log
// row of the key). The rewind logs the key once more, so the asker gets
// the rewound state with the seed's rows, not only when the host's next
// sync moves it. With no seed stored the rewind re-logs nothing
// (TestAOHVoidStaysUntilRewound).
func TestAOHRewindRelogsUnderSeed(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Role = RoleAOH
	mustExec(t, d, `INSERT INTO workspace (id, name) VALUES ('T1', 'acme')`)
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 100.5`)
	s := &fakeSaver{}
	shipAll(t, w, s, pack(t, w, 1))
	require.Contains(t, savedText(s), "100.5", "the peer has 100.5")
	seedLog(t, w, "req-1", 0)
	mustExec(t, d, `UPDATE handback_log SET created_at = ?`, beforeCut)
	require.Positive(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'workspace' AND shipped_seq IS NULL`), "the seed logged the workspace row")

	w.Fence = &fakeFence{held: false, cut: cut}
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 4242.5`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE shipped_seq IS NULL AND tbl = 'workspace' AND created_at != ?`, afterCut, beforeCut)
	shipAll(t, w, s, pack(t, w, 1))
	require.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'workspace' AND shipped_seq IS NULL`), "the void took the seed's row of the key")

	w.Fence = &fakeFence{held: true}
	assert.Equal(t, 1, rewind(t, d))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'workspace' AND nkey = '[]' AND shipped_seq IS NULL`), "the rewound key is logged once more")
	before := map[string]bool{}
	for n := range s.saved {
		before[n] = true
	}
	shipAll(t, w, s, pack(t, w, 1))
	var shipped strings.Builder
	for n, raw := range s.saved {
		if !before[n] {
			shipped.Write(raw)
		}
	}
	assert.Contains(t, shipped.String(), "100.5", "the relog ships the rewound watermark")
	assert.NotContains(t, savedText(s), "4242.5")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'workspace' AND shipped_seq IS NULL`), "the rewound state shipped")
}
