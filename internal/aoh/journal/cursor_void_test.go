package journal

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/db"
)

// Sync cursors under the sticky void (#3135, AOH-04): watermark.go's
// cursorColumns. Per cursor table, the hole is present (the row travels
// whole, so a later change of a voided row ships a cursor past the window
// nobody shipped) and closed, or absent by its writer, each with a test.

// cursorCase is one cursor table: insert writes the row with its cursor at
// a value the peer gets, advance moves the cursor to a value marked
// voidMark (VOIDMARK or 4242.25) after the lease is lost, later changes the
// row again (under a regained lease, marked laterMark), cursor reads the cursor back as text.
type cursorCase struct {
	table, insert, advance, later, cursor, shipped string
}

var cursorCases = []cursorCase{
	{"sync_state",
		`INSERT INTO sync_state (channel_id, last_synced_ts, oldest_synced_ts, cursor) VALUES ('3:C1', '100.000001', '50.000001', 'cur-1')`,
		`UPDATE sync_state SET last_synced_ts = '4242.000001', cursor = 'VOIDMARK'`,
		`UPDATE sync_state SET error = 'LATERMARK'`,
		`SELECT last_synced_ts || '/' || cursor FROM sync_state`, "100.000001/cur-1"},
	{"jira_sync_state",
		`INSERT INTO jira_sync_state (account_id, project_key, last_synced_at) VALUES (3, 'PRJ', '2026-11-01T00:00:00Z')`,
		`UPDATE jira_sync_state SET last_synced_at = 'VOIDMARK'`,
		`UPDATE jira_sync_state SET last_error = 'LATERMARK'`,
		`SELECT last_synced_at FROM jira_sync_state`, "2026-11-01T00:00:00Z"},
	{"linear_sync_state",
		`INSERT INTO linear_sync_state (account_id, team_id, watermark) VALUES (4, 'T', '2026-11-01T00:00:00Z')`,
		`UPDATE linear_sync_state SET watermark = 'VOIDMARK'`,
		`UPDATE linear_sync_state SET last_error = 'LATERMARK'`,
		`SELECT watermark FROM linear_sync_state`, "2026-11-01T00:00:00Z"},
	{"history_backfill",
		`INSERT INTO history_backfill (id, source_kind, account_id, floor_ts, upper_ts, reached_ts, started_at, updated_at) VALUES (1, 'gmail', 5, 10, 1000, 900, 's', 'u')`,
		`UPDATE history_backfill SET reached_ts = 4242.25`,
		`UPDATE history_backfill SET last_error = 'LATERMARK'`,
		`SELECT CAST(reached_ts AS TEXT) FROM history_backfill`, "900.0"},
	{"history_backfill_considered",
		`INSERT INTO history_backfill_considered (account_id, channel_id, from_ts, to_ts, reached_ts) VALUES (5, 'C1', 10, 1000, 900)`,
		`UPDATE history_backfill_considered SET reached_ts = 4242.25`,
		`UPDATE history_backfill_considered SET reached_ts = 7777.25`,
		`SELECT CAST(reached_ts AS TEXT) FROM history_backfill_considered`, "900.0"},
	{"ideas_extraction_windows",
		`INSERT INTO ideas_extraction_windows (source, account_id, window_key, from_value, to_value, reached_value) VALUES ('gmail', 6, 'w', 'a', 'z', 'c')`,
		`UPDATE ideas_extraction_windows SET reached_value = 'VOIDMARK', complete = 1`,
		`UPDATE ideas_extraction_windows SET to_value = 'LATERMARK'`,
		`SELECT reached_value || '/' || complete FROM ideas_extraction_windows`, "c/0"},
}

// cursorVoided is an always-on host that shipped c's row under the lease
// (when shipped), then lost the lease and advanced the cursor after the
// cut-off; a Pack without the lease voided the key.
func cursorVoided(t *testing.T, c cursorCase, shipped bool) (*sql.DB, *Writer, *fakeSaver) {
	t.Helper()
	d := journalDB(t)
	w := testWriter(d)
	w.Role = RoleAOH
	s := &fakeSaver{}
	if shipped {
		mustExec(t, d, c.insert)
		mustExec(t, d, `UPDATE handback_log SET created_at = ?`, beforeCut)
		shipAll(t, w, s, pack(t, w, 1))
	}
	w.Fence = &fakeFence{held: false, cut: cut}
	if !shipped {
		mustExec(t, d, c.insert)
	}
	mustExec(t, d, c.advance)
	mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE shipped_seq IS NULL`, afterCut)
	shipAll(t, w, s, pack(t, w, 1))
	require.False(t, hasMark(s, voidMarks), "the voided cursor ships nothing")
	require.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_watermarks WHERE tbl = ? AND voided_at != ''`, c.table), "the void of a cursor key is sticky")
	return d, w, s
}

func text(t *testing.T, d *sql.DB, q string) string {
	t.Helper()
	var s string
	require.NoError(t, d.QueryRow(q).Scan(&s), q)
	return s
}

// TestAOHCursorVoidStaysUntilRewound: the hole of #3135, per table. The
// voided row changes again under a regained lease: nothing of it ships
// (it would carry the cursor past the window); the rewind puts the cursor
// back to what the peer holds, and what the holder's next sync writes
// from there ships.
func TestAOHCursorVoidStaysUntilRewound(t *testing.T) {
	for _, c := range cursorCases {
		t.Run(c.table, func(t *testing.T) {
			d, w, s := cursorVoided(t, c, true)
			w.Fence = &fakeFence{held: true}
			mustExec(t, d, c.later)
			shipAll(t, w, s, pack(t, w, 1))
			assert.False(t, hasMark(s, voidMarks), "the later change carries no cursor past the void")
			assert.False(t, hasMark(s, laterMarks), "nothing of the key ships before the rewind")

			assert.Equal(t, 1, rewind(t, d))
			assert.Equal(t, c.shipped, text(t, d, c.cursor), "the cursor is back where the peer has it")
			assert.Zero(t, voidedKeyCount(t, d))
			assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq IS NULL`), "the held rows go; no seed: nothing re-logged")

			mustExec(t, d, c.advance)
			shipAll(t, w, s, pack(t, w, 1))
			assert.True(t, hasMark(s, voidMarks), "the next sync from the rewound cursor ships")
		})
	}
}

// TestAOHCursorRewindWithoutCopy: a row the peer never got (written only
// after the cut-off): the rewind takes it away, the host's next sync
// starts that cursor afresh as the peer would. history_backfill goes back
// to its start instead (a delete would cascade to its receipts), and a
// run the voided reached_ts finished is running again.
func TestAOHCursorRewindWithoutCopy(t *testing.T) {
	for _, c := range cursorCases {
		t.Run(c.table, func(t *testing.T) {
			d, _, _ := cursorVoided(t, c, false)
			assert.Equal(t, 1, rewind(t, d))
			if c.table == "history_backfill" {
				assert.Equal(t, "1000.0", text(t, d, c.cursor))
			} else {
				assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM `+c.table))
			}
			assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_watermarks`), "no mark-only row stays")
		})
	}
	t.Run("history_backfill done reopens", func(t *testing.T) {
		c := cursorCases[3]
		c.advance = `UPDATE history_backfill SET reached_ts = 5, status = 'done', done_at = 'x'`
		d, _, _ := cursorVoided(t, c, true)
		assert.Equal(t, 1, rewind(t, d))
		assert.Equal(t, "900.0/running/1", text(t, d, `SELECT CAST(reached_ts AS TEXT) || '/' || status || '/' || (done_at IS NULL) FROM history_backfill`))
	})
	t.Run("history_backfill strikes of the voided chunk go", func(t *testing.T) {
		c := cursorCases[3]
		c.advance = `UPDATE history_backfill SET reached_ts = 4242.25, chunk_failures = 2`
		d, _, _ := cursorVoided(t, c, true)
		assert.Equal(t, 1, rewind(t, d))
		assert.Equal(t, "900.0/0", text(t, d, `SELECT CAST(reached_ts AS TEXT) || '/' || chunk_failures FROM history_backfill`))
	})
	t.Run("ideas forward window replaced after the cut-off", func(t *testing.T) {
		// The peer's window completed (deleted) and a new one claimed under
		// the same key: the rewind puts the peer's bounds back with its
		// progress, so the first window is not skipped.
		c := cursorCases[5]
		c.advance = `DELETE FROM ideas_extraction_windows; INSERT INTO ideas_extraction_windows (source, account_id, window_key, from_value, to_value, reached_value) VALUES ('gmail', 6, 'w', 'm', 'q', 'm')`
		d, _, _ := cursorVoided(t, c, true)
		assert.Equal(t, 1, rewind(t, d))
		assert.Equal(t, "a/z/c/0", text(t, d, `SELECT from_value || '/' || to_value || '/' || reached_value || '/' || complete FROM ideas_extraction_windows`))
	})
	t.Run("history_backfill owner pause kept", func(t *testing.T) {
		c := cursorCases[3]
		c.advance = `UPDATE history_backfill SET reached_ts = 4242.25, status = 'paused'`
		d, _, _ := cursorVoided(t, c, true)
		assert.Equal(t, 1, rewind(t, d))
		assert.Equal(t, "900.0/paused", text(t, d, `SELECT CAST(reached_ts AS TEXT) || '/' || status FROM history_backfill`))
	})
}

// TestAOHCursorCopyFollowsLatestShip: the copy is the last row shipped, not
// the largest (a cursor like oldest_synced_ts runs down), and a shipped
// delete leaves the peer no row: the copy goes, so copies never outlive
// their rows.
func TestAOHCursorCopyFollowsLatestShip(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Role = RoleAOH
	s := &fakeSaver{}
	mustExec(t, d, `INSERT INTO sync_state (channel_id, oldest_synced_ts) VALUES ('3:C1', '500.000001')`)
	shipAll(t, w, s, pack(t, w, 1))
	mustExec(t, d, `UPDATE sync_state SET oldest_synced_ts = '40.000001'`)
	shipAll(t, w, s, pack(t, w, 1))
	assert.Contains(t, text(t, d, `SELECT safe FROM handback_watermarks WHERE tbl = 'sync_state'`), `"oldest_synced_ts":"40.000001"`)

	mustExec(t, d, `DELETE FROM sync_state`)
	shipAll(t, w, s, pack(t, w, 1))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_watermarks WHERE tbl = 'sync_state'`))
}

// TestAOHCursorCopyFromApply: a cursor row applied from the peer is the
// peer's copy, so a void of the host's own later advance rewinds to it; an
// applied delete leaves no copy to restore, also when this host had
// already deleted the row itself.
func TestAOHCursorCopyFromApply(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	mustExec(t, p, `INSERT INTO jira_sync_state (account_id, project_key, last_synced_at) VALUES (3, 'PRJ', '2026-11-01T00:00:00Z')`)
	s := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	assert.Equal(t, `{"last_synced_at":"2026-11-01T00:00:00Z"}`, text(t, a, `SELECT safe FROM handback_watermarks WHERE tbl = 'jira_sync_state' AND nkey = '[3,"PRJ"]'`))

	w := aohWriter(a)
	w.Fence = &fakeFence{held: false, cut: cut}
	mustExec(t, a, `UPDATE jira_sync_state SET last_synced_at = 'VOIDMARK'`)
	mustExec(t, a, `UPDATE handback_log SET created_at = ?`, afterCut)
	as := &fakeSaver{}
	shipAll(t, w, as, pack(t, w, 1))
	assert.False(t, hasMark(as, voidMarks))
	assert.Equal(t, 1, rewind(t, a))
	assert.Equal(t, "2026-11-01T00:00:00Z", text(t, a, `SELECT last_synced_at FROM jira_sync_state`))

	mustExec(t, p, `DELETE FROM jira_sync_state`)
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_watermarks WHERE tbl = 'jira_sync_state'`))

	t.Run("delete of a row already gone here", func(t *testing.T) {
		p, a := journalDB(t), aohDB(t)
		mustExec(t, p, `INSERT INTO jira_sync_state (account_id, project_key, last_synced_at) VALUES (3, 'PRJ', '2026-11-01T00:00:00Z')`)
		s := &fakeSaver{}
		applyAll(t, a, atAOH, send(t, testWriter(p), s))
		require.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_watermarks WHERE tbl = 'jira_sync_state'`))
		mustExec(t, a, `DELETE FROM jira_sync_state`)
		mustExec(t, p, `DELETE FROM jira_sync_state`)
		applyAll(t, a, atAOH, send(t, testWriter(p), s))
		assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_watermarks WHERE tbl = 'jira_sync_state'`), "no stale copy stays")
	})
}

// TestAOHCursorRelogUnderSeed (#3136 for cursors): under a stored seed the
// rewound cursor is logged once more and ships the peer's copy; a row the
// host deleted after the cut-off stays a local delete, and ships nothing.
func TestAOHCursorRelogUnderSeed(t *testing.T) {
	for _, tc := range []struct {
		name, advance string
		logged        int
	}{
		{"advanced", `UPDATE sync_state SET last_synced_ts = '4242.000001', cursor = 'VOIDMARK'`, 1},
		{"deleted", `DELETE FROM sync_state`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := cursorCases[0]
			c.advance = tc.advance
			d := journalDB(t)
			w := testWriter(d)
			w.Role = RoleAOH
			s := &fakeSaver{}
			mustExec(t, d, c.insert)
			shipAll(t, w, s, pack(t, w, 1))
			seedLog(t, w, "req-1", 0)
			mustExec(t, d, `UPDATE handback_log SET created_at = ?`, beforeCut)
			w.Fence = &fakeFence{held: false, cut: cut}
			mustExec(t, d, c.advance)
			mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE shipped_seq IS NULL AND created_at != ?`, afterCut, beforeCut)
			shipAll(t, w, s, pack(t, w, 1))
			require.Equal(t, 1, voidedKeyCount(t, d))

			w.Fence = &fakeFence{held: true}
			assert.Equal(t, 1, rewind(t, d))
			assert.Equal(t, tc.logged, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'sync_state' AND shipped_seq IS NULL`))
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
			assert.False(t, hasMark(s, voidMarks))
			if tc.logged == 1 {
				assert.Contains(t, shipped.String(), "cur-1", "the relog ships the peer's copy")
			} else {
				assert.NotContains(t, shipped.String(), `"sync_state"`, "the local delete never ships")
			}
		})
	}
}

// TestAOHCursorVoidSurvivesRestartAndLoss: the mark and the copy live in
// handback_watermarks, written in the void's (Pack's) and the mark's
// (Ship's) transactions. A crash between the void and the rewind, or a
// restart, keeps both: a fresh handle still ships nothing of the key and
// rewinds it. A host gone for good never rewinds: its peer holds the
// copy it was shipped, so its own sync re-reads the window from there.
func TestAOHCursorVoidSurvivesRestartAndLoss(t *testing.T) {
	c := cursorCases[0]
	d, w, s := cursorVoided(t, c, true)

	fresh := testWriter(d)
	fresh.Role, fresh.Fence = RoleAOH, &fakeFence{held: true}
	ok, err := HasVoidedWatermarks(context.Background(), d)
	require.NoError(t, err)
	assert.True(t, ok, "the gate stays shut after a restart")
	mustExec(t, d, c.later)
	shipAll(t, fresh, s, pack(t, fresh, 1))
	assert.False(t, hasMark(s, voidMarks))

	peerDB := aohDB(t)
	for seq := uint64(1); ; seq++ {
		b, ok := receivedOK(t, s, w.Host, seq)
		if !ok {
			break
		}
		applyAll(t, peerDB, atAOH, []Batch{b})
	}
	assert.Equal(t, c.shipped, text(t, peerDB, c.cursor), "the host gone for good: the peer's cursor stays where it was shipped")

	assert.Equal(t, 1, rewind(t, d))
	assert.Equal(t, c.shipped, text(t, d, c.cursor))
}

// TestAOHCursorHoleAbsent: the cursor tables left out of cursorColumns.
func TestAOHCursorHoleAbsent(t *testing.T) {
	t.Run("jira_changelog_sync", func(t *testing.T) {
		// The writer rewrites the issue's whole changelog with its cursor
		// in one transaction: whenever a later cursor ships, every
		// changelog row the void took ships with it.
		h := db.OpenTestDB(t)
		d := h.DB
		d.SetMaxOpenConns(1)
		mustExec(t, d, `PRAGMA foreign_keys = OFF`)
		_, err := InstallTriggers(context.Background(), d, RoleAOH)
		require.NoError(t, err)
		w := aohWriter(d)
		s := &fakeSaver{}
		hist := func(updated, change string) []db.JiraIssueHistory {
			return []db.JiraIssueHistory{{Key: "PRJ-1", UpdatedAt: updated, Items: []db.JiraChangelogItem{
				{HistoryID: "h1", Field: "status", ToString: change, ChangedAt: "2026-11-01T00:00:00Z"},
			}}}
		}
		w.Fence = &fakeFence{held: false, cut: cut}
		require.NoError(t, h.ReplaceJiraIssueChangelogs(3, hist("u-VOIDMARK", "s-VOIDMARK")))
		mustExec(t, d, `UPDATE handback_log SET created_at = ?`, afterCut)
		shipAll(t, w, s, pack(t, w, 1))
		require.False(t, hasMark(s, voidMarks))
		assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_watermarks`), "no sticky mark")

		w.Fence = &fakeFence{held: true}
		require.NoError(t, h.ReplaceJiraIssueChangelogs(3, hist("u-LATERMARK", "s-VOIDMARK")))
		shipAll(t, w, s, pack(t, w, 1))
		assert.Contains(t, savedText(s), "u-LATERMARK", "the cursor ships")
		assert.Contains(t, savedText(s), "s-VOIDMARK", "with the changelog the void took")
	})
	t.Run("history_backfill_daily", func(t *testing.T) {
		// Insert-once: a receipt the void took is never logged again, so
		// the peer never gets it and covers that day itself.
		// Both writers (history_backfill_considered.go) insert with ON
		// CONFLICT DO NOTHING; the production one runs here.
		h := db.OpenTestDB(t)
		d := h.DB
		d.SetMaxOpenConns(1)
		mustExec(t, d, `PRAGMA foreign_keys = OFF`)
		_, err := InstallTriggers(context.Background(), d, RoleAOH)
		require.NoError(t, err)
		mustExec(t, d, `INSERT INTO digests (channel_id, period_from, period_to, type, summary) VALUES ('', 10, 20, 'daily', 's')`)
		w := aohWriter(d)
		w.Fence = &fakeFence{held: false, cut: cut}
		require.NoError(t, h.MarkHistoryBackfillDailyExisting(5, 10, 20, 10, 20))
		require.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM history_backfill_daily`))
		mustExec(t, d, `UPDATE handback_log SET created_at = ?`, afterCut)
		pack(t, w, 1)
		mustExec(t, d, `DELETE FROM handback_log`)
		w.Fence = &fakeFence{held: true}
		require.NoError(t, h.MarkHistoryBackfillDailyExisting(5, 10, 20, 10, 20))
		assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'history_backfill_daily'`), "a repeat write logs nothing")
	})
}

// receivedOK is received for a seq that may not have been saved.
func receivedOK(t *testing.T, s *fakeSaver, host string, seq uint64) (Batch, bool) {
	t.Helper()
	for n := range s.saved {
		bl, h, sq, _, err := peer.ParseJournalName(n)
		if err == nil && h == host && bl == testBaseline && sq == seq {
			return received(t, s, host, seq), true
		}
	}
	return Batch{}, false
}

var (
	voidMarks  = []string{"VOIDMARK", "4242.25"}
	laterMarks = []string{"LATERMARK", "7777.25"}
)

func hasMark(s *fakeSaver, marks []string) bool {
	txt := savedText(s)
	for _, m := range marks {
		if strings.Contains(txt, m) {
			return true
		}
	}
	return false
}
