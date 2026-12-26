package journal

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/peer"
)

// cut is the local cut-off the fake fences of these tests give.
var cut = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

const (
	beforeCut = "2026-12-01T09:59:59.999Z"
	afterCut  = "2026-12-01T10:00:00.001Z"
)

// Void is per key: Pack ships a row's current state, so once any change of
// a key was written after the cut-off, every unpacked log row of that key
// goes (the earlier ones too) and the key is counted in handback_skipped.
func TestAOHPackVoidIsPerKey(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Role = RoleAOH
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('k', 'https://example.com/old.png')`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ?`, beforeCut)
	mustExec(t, d, `UPDATE custom_emojis SET url = 'https://example.com/new.png' WHERE name = 'k'`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE created_at != ?`, afterCut, beforeCut)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('early', 'x')`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE nkey = '["early"]'`, beforeCut)

	w.Fence = &fakeFence{held: false, cut: cut}
	assert.Empty(t, pack(t, w, 1))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE nkey = '["k"]'`), "both log rows of the key are void")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE nkey = '["early"]' AND shipped_seq IS NULL`), "a key with no later change waits")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_skipped WHERE reason = 'fenced_void' AND tbl = 'custom_emojis' AND nkey = '["k"]'`))

	w.Fence = &fakeFence{held: true}
	s := &fakeSaver{}
	shipAll(t, w, s, pack(t, w, 1))
	assert.NotContains(t, savedText(s), "new.png", "nothing of the void key ships")
	assert.Equal(t, []string{"custom_emojis"}, tables(s.record(t, 1, peer.NoAccountTag)), "the waiting key ships")

	// A key packed (pre-cut) into a seq not shipped yet, changed after the
	// cut-off: void everywhere it is not shipped, the packed copy too, so a
	// later Ship cannot unpin it to wait and the regained lease ships
	// nothing of it.
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('p', 'https://example.com/p-old.png')`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE nkey = '["p"]'`, beforeCut)
	bs := pack(t, w, 2)
	require.Len(t, bs, 1)
	seq := bs[0].SeqFrom
	w.Fence = &fakeFence{held: false, cut: cut}
	mustExec(t, d, `UPDATE custom_emojis SET url = 'https://example.com/p-new.png' WHERE name = 'p'`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE nkey = '["p"]' AND shipped_seq IS NULL`, afterCut)
	pack(t, w, seq)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batch_rows WHERE nkey = '["p"]'`), "the packed copy is void")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE nkey = '["p"]'`), "every unshipped log row of the key is void")
	s = &fakeSaver{}
	require.NoError(t, w.Ship(context.Background(), s, seq))
	w.Fence = &fakeFence{held: true}
	shipAll(t, w, s, pack(t, w, seq+1))
	assert.NotContains(t, savedText(s), "p-old.png")
	assert.NotContains(t, savedText(s), "p-new.png", "the regained lease ships nothing of the void key")
}

// The same void when Ship runs before Pack voids: the packed row was written
// before the cut-off, the key changed after it; Ship voids it rather than
// unpin it to wait.
func TestAOHShipVoidsPackedKeyChangedLater(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Role = RoleAOH
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('p', 'https://example.com/p-old.png')`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ?`, beforeCut)
	require.Len(t, pack(t, w, 1), 1)
	w.Fence = &fakeFence{held: false, cut: cut}
	mustExec(t, d, `UPDATE custom_emojis SET url = 'https://example.com/p-new.png' WHERE name = 'p'`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE shipped_seq IS NULL`, afterCut)
	s := &fakeSaver{}
	require.NoError(t, w.Ship(context.Background(), s, 1))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE nkey = '["p"]'`))
	w.Fence = &fakeFence{held: true}
	shipAll(t, w, s, pack(t, w, 2))
	assert.NotContains(t, savedText(s), "p-new.png")
}

// Ship's void counts a key once per lease loss: a second loss with a new
// post-cut change of the same key counts again.
func TestAOHShipVoidCountedPerLoss(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Role = RoleAOH
	voids := `SELECT COUNT(*) FROM handback_skipped WHERE reason = 'fenced_void' AND nkey = '["p"]'`
	s := &fakeSaver{}
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('p', 'https://example.com/p-1.png')`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ?`, beforeCut)
	require.Len(t, pack(t, w, 1), 1)
	w.Fence = &fakeFence{held: false, cut: cut}
	mustExec(t, d, `UPDATE custom_emojis SET url = 'https://example.com/p-2.png' WHERE name = 'p'`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE shipped_seq IS NULL`, afterCut)
	require.NoError(t, w.Ship(context.Background(), s, 1))
	require.Equal(t, 1, count(t, d, voids))

	cut2 := cut.Add(24 * time.Hour)
	w.Fence = &fakeFence{held: true}
	mustExec(t, d, `UPDATE custom_emojis SET url = 'https://example.com/p-3.png' WHERE name = 'p'`)
	mustExec(t, d, `UPDATE handback_log SET created_at = '2026-12-02T09:00:00.000Z' WHERE shipped_seq IS NULL`)
	require.Len(t, pack(t, w, 2), 1)
	w.Fence = &fakeFence{held: false, cut: cut2}
	mustExec(t, d, `UPDATE custom_emojis SET url = 'https://example.com/p-4.png' WHERE name = 'p'`)
	mustExec(t, d, `UPDATE handback_log SET created_at = '2026-12-02T10:00:00.001Z' WHERE shipped_seq IS NULL`)
	require.NoError(t, w.Ship(context.Background(), s, 2))
	assert.Equal(t, 2, count(t, d, voids), "a later loss counts again")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE nkey = '["p"]' AND shipped_seq IS NULL`))
}

// A key void twice after one lease loss is counted once; void again after a
// later loss, it is counted again.
func TestAOHPackFencedVoidCountedPerLoss(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Role = RoleAOH
	w.Fence = &fakeFence{held: false, cut: cut}
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('k', 'a')`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ?`, afterCut)
	pack(t, w, 1)
	mustExec(t, d, `UPDATE custom_emojis SET url = 'b' WHERE name = 'k'`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ?`, afterCut)
	pack(t, w, 1)
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_skipped WHERE reason = 'fenced_void' AND nkey = '["k"]'`), "once per loss")

	w.Fence = &fakeFence{held: false, cut: cut.Add(24 * time.Hour)}
	mustExec(t, d, `UPDATE custom_emojis SET url = 'c' WHERE name = 'k'`)
	mustExec(t, d, `UPDATE handback_log SET created_at = '2026-12-02T10:00:00.001Z'`)
	pack(t, w, 1)
	assert.Equal(t, 2, count(t, d, `SELECT COUNT(*) FROM handback_skipped WHERE reason = 'fenced_void' AND nkey = '["k"]'`), "a later loss counts again")
}

// Each dropped unresolved delete is counted, also of the same key.
func TestAOHPackDroppedDeleteCountedPerDrop(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	dropped := `SELECT COUNT(*) FROM handback_skipped WHERE reason = 'unresolved_delete_dropped' AND nkey = '["e2"]'`
	insertWith(t, d, "calendar_events", map[string]any{"id": "e2", "calendar_id": "cal-gone"})
	mustExec(t, d, `DELETE FROM calendar_events WHERE id = 'e2'`)
	pack(t, w, 1)
	pack(t, w, 1)
	assert.Equal(t, 1, count(t, d, dropped))
	insertWith(t, d, "calendar_events", map[string]any{"id": "e2", "calendar_id": "cal-gone"})
	mustExec(t, d, `DELETE FROM calendar_events WHERE id = 'e2'`)
	pack(t, w, 1)
	assert.Equal(t, 2, count(t, d, dropped))
}

// fillPending stores n unshipped seqs from seq 2 on, so a Pack from 2 has
// room for MaxPackBatches - n new ones.
func fillPending(t *testing.T, d *sql.DB, w *Writer, n int) {
	t.Helper()
	for i := range n {
		mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES (?, 'x')`, fmt.Sprintf("pending-%d", i))
		require.Len(t, pack(t, w, 2), i+1)
	}
}

// A delete tagged from a later log row of its key (on a page Pack did not
// read: its batch filled first) waits when a purge takes that row between
// Pack's read and its write.
func TestAOHPackDeleteLatestRowPurgedBetweenReadAndWrite(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	insertWith(t, d, "calendar_calendars", map[string]any{"id": "cal-a", "account_id": 3})
	insertWith(t, d, "calendar_calendars", map[string]any{"id": "cal-b", "account_id": 5})
	shipAll(t, w, &fakeSaver{}, pack(t, w, 1))
	fillPending(t, d, w, MaxPackBatches-1)
	insertWith(t, d, "calendar_events", map[string]any{"id": "e1", "calendar_id": "cal-a"}) // logged under A
	big := strings.Repeat("x", maxRecordBytes/2)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('big1', ?), ('big2', ?)`, big, big)
	mustExec(t, d, `UPDATE calendar_events SET calendar_id = 'cal-b' WHERE id = 'e1'`) // logged under B
	mustExec(t, d, `DELETE FROM calendar_events WHERE id = 'e1'`)                      // logged under B
	old := logPage
	logPage = 3
	t.Cleanup(func() { logPage = old })
	setStageHook(t, func(stage string) {
		if stage == stagePackWrite {
			mustExec(t, d, `DELETE FROM handback_log WHERE account_source = 'google' AND account_id = 5`)
			mustExec(t, d, `DELETE FROM handback_batch_rows WHERE account_source = 'google' AND account_id = 5`)
		}
	})
	pack(t, w, 2)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batch_rows WHERE tbl = 'calendar_events'`), "nothing stored under the purged account")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'calendar_events' AND shipped_seq IS NULL`), "A's row waits")
}

// A Pack that fills its room looks up the latest log rows of the keys on the
// pages it read, not of the whole backlog.
func TestAOHPackLatestLookupBoundedToReadPages(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	fillPending(t, d, w, MaxPackBatches-1)
	big := strings.Repeat("x", maxRecordBytes/3)
	for i := range 20 {
		mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES (?, ?)`, fmt.Sprintf("big-%d", i), big)
	}
	old := logPage
	logPage = 5
	t.Cleanup(func() { logPage = old })
	lookups := 0
	setStageHook(t, func(stage string) {
		if stage == stageLatestLog {
			lookups++
		}
	})
	require.Len(t, pack(t, w, 2), MaxPackBatches)
	assert.LessOrEqual(t, lookups, 5, "one page's keys")
}

// A purge that took the batch row between Ship's read and its withholding
// write: Ship neither voids the key's other rows nor counts it.
func TestAOHShipVoidSkipsPurgedBatchRow(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Role = RoleAOH
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('k', 'x')`)
	require.Len(t, pack(t, w, 1), 1)
	mustExec(t, d, `UPDATE handback_log SET created_at = ?`, afterCut)
	w.Fence = &fakeFence{held: false, cut: cut}
	setStageHook(t, func(stage string) {
		if stage == stageRecheckWrite {
			mustExec(t, d, `DELETE FROM handback_batch_rows`)
			mustExec(t, d, `DELETE FROM handback_log`)
			mustExec(t, d, `INSERT INTO handback_log (tbl, op, nkey) VALUES ('custom_emojis', 'upsert', '["k"]')`)
		}
	})
	require.NoError(t, w.Ship(context.Background(), &fakeSaver{}, 1))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_skipped`))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log`), "a row the purge did not take stays")
}

// setStageHook sets stageHook for one test.
func setStageHook(t *testing.T, f func(stage string)) {
	t.Helper()
	stageHook = f
	t.Cleanup(func() { stageHook = nil })
}

// A purge committed between Pack's read and its write: an event moved from
// A's calendar to B's, B purged meanwhile; nothing of B is stored.
func TestAOHPackPurgeBetweenReadAndWrite(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	insertWith(t, d, "calendar_calendars", map[string]any{"id": "cal-a", "account_id": 3})
	insertWith(t, d, "calendar_calendars", map[string]any{"id": "cal-b", "account_id": 5})
	shipAll(t, w, &fakeSaver{}, pack(t, w, 1))
	insertWith(t, d, "calendar_events", map[string]any{"id": "e1", "calendar_id": "cal-a"})
	mustExec(t, d, `UPDATE calendar_events SET calendar_id = 'cal-b' WHERE id = 'e1'`)
	setStageHook(t, func(stage string) {
		if stage == stagePackWrite {
			// The purge of B: its log rows, packed rows and data.
			mustExec(t, d, `DELETE FROM handback_log WHERE account_source = 'google' AND account_id = 5`)
			mustExec(t, d, `DELETE FROM handback_batch_rows WHERE account_source = 'google' AND account_id = 5`)
			mustExec(t, d, `DELETE FROM calendar_events WHERE calendar_id = 'cal-b'`)
		}
	})
	pack(t, w, 2)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batch_rows WHERE account_source = 'google' AND account_id = 5`))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batch_rows WHERE tbl = 'calendar_events' AND acct_tag = ?`, tagOf("google", 5)))
}

// The same race when only B's account mapping goes (its calendar): the event
// read under B no longer has B's account in the write, so it is left out.
func TestAOHPackAccountGoneBetweenReadAndWrite(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	insertWith(t, d, "calendar_calendars", map[string]any{"id": "cal-b", "account_id": 5})
	shipAll(t, w, &fakeSaver{}, pack(t, w, 1))
	insertWith(t, d, "calendar_events", map[string]any{"id": "e1", "calendar_id": "cal-b"})
	setStageHook(t, func(stage string) {
		if stage == stagePackWrite {
			mustExec(t, d, `DELETE FROM calendar_calendars WHERE id = 'cal-b'`)
		}
	})
	pack(t, w, 2)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batch_rows WHERE tbl = 'calendar_events'`))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'calendar_events' AND shipped_seq IS NULL`), "the event waits for the next Pack")
}

// A delete's tag is its key's latest log row's, also when that row is on a
// later page than the key's first one.
func TestAOHPackDeleteTagAcrossPages(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	insertWith(t, d, "calendar_calendars", map[string]any{"id": "cal-a", "account_id": 3})
	insertWith(t, d, "calendar_calendars", map[string]any{"id": "cal-b", "account_id": 5})
	shipAll(t, w, &fakeSaver{}, pack(t, w, 1))
	insertWith(t, d, "calendar_events", map[string]any{"id": "e1", "calendar_id": "cal-a"}) // logged under A
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('filler', 'x')`)
	mustExec(t, d, `UPDATE calendar_events SET calendar_id = 'cal-b' WHERE id = 'e1'`) // logged under B
	mustExec(t, d, `DELETE FROM calendar_events WHERE id = 'e1'`)                      // logged under B
	old := logPage
	logPage = 2
	t.Cleanup(func() { logPage = old })
	bs := pack(t, w, 2)
	require.Len(t, bs, 1)
	var tags []string
	for _, r := range bs[0].Rows {
		if r.Table == "calendar_events" {
			tags = append(tags, r.AcctTag)
		}
	}
	assert.Equal(t, []string{tagOf("google", 5)}, tags)
}

// A large backlog of rows that wait (accounts without a key, accounts that
// cannot be read and were already counted) is not read again on each Pack.
func TestAOHPackWaitingBacklogNotReread(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Keys = fakeKeys{missing: map[int64]bool{3: true}}
	for i := range 50 {
		mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('3:U0AAA', ?)`, fmt.Sprintf("2026-%02d-%02d", i/28+1, i%28+1)) // leak-check:allow
		insertWith(t, d, "calendar_events", map[string]any{"id": fmt.Sprintf("gone-%d", i), "calendar_id": "cal-gone"})
	}
	reads := 0
	setStageHook(t, func(stage string) {
		if stage == stageReadRow {
			reads++
		}
	})
	assert.Empty(t, pack(t, w, 1))
	assert.LessOrEqual(t, reads, 50, "unkeyed rows are never read; unresolved ones once to count them")
	assert.Equal(t, 50, count(t, d, `SELECT COUNT(*) FROM handback_skipped WHERE reason = 'unresolved_account'`))
	reads = 0
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('k', 'x')`)
	require.Len(t, pack(t, w, 1), 1)
	assert.Equal(t, 1, reads, "only the new row is read")
}

// A dropped unresolved delete stays counted when the key ships later.
func TestAOHPackDroppedUnresolvedDeleteStaysCounted(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	insertWith(t, d, "calendar_events", map[string]any{"id": "e2", "calendar_id": "cal-gone"})
	mustExec(t, d, `DELETE FROM calendar_events WHERE id = 'e2'`)
	assert.Empty(t, pack(t, w, 1))
	insertWith(t, d, "calendar_calendars", map[string]any{"id": "cal-g", "account_id": 8})
	insertWith(t, d, "calendar_events", map[string]any{"id": "e2", "calendar_id": "cal-g"})
	require.Len(t, pack(t, w, 1), 1)
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_skipped WHERE reason = 'unresolved_delete_dropped' AND nkey = '["e2"]'`))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_skipped WHERE reason = 'unresolved_account'`))
}

// The cut-off is in the local clock, the clock handback_log.created_at is
// written with: a row written locally after the last renewal is void,
// however far a skewed relay clock would place the loss.
func TestAOHFenceCutOffInLocalClock(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Role = RoleAOH
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('now', 'x')`) // created_at: the local now
	// The last renewal succeeded a minute ago by the local clock; the relay,
	// an hour ahead, saw the loss later still.
	w.Fence = &fakeFence{held: false, cut: time.Now().Add(-time.Minute)}
	assert.Empty(t, pack(t, w, 1))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log`), "written after the local cut-off: void")

	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('later', 'x')`)
	w.Fence = &fakeFence{held: false, cut: time.Now().Add(time.Hour)}
	assert.Empty(t, pack(t, w, 1))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq IS NULL`), "written before the cut-off: waits")
}

// The fence never touches a seq that already shipped: its resend after the
// lease was lost carries the same content and no log row is deleted.
func TestAOHShipResendOfShippedSeqIgnoresFence(t *testing.T) {
	for _, role := range []Role{RolePrimary, RoleAOH} {
		t.Run(fmt.Sprint(role), func(t *testing.T) {
			d := journalDB(t)
			w := testWriter(d)
			w.Role = role
			mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'x')`)
			mustExec(t, d, `UPDATE handback_log SET created_at = ?`, afterCut)
			bs := pack(t, w, 1)
			first := &fakeSaver{}
			shipAll(t, w, first, bs)

			w.Fence = &fakeFence{held: false, cut: cut}
			again := &fakeSaver{}
			require.NoError(t, w.Ship(context.Background(), again, 1))
			assert.Equal(t, first.saved, again.saved, "the resend is the shipped content")
			assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq = 1`))
			assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_batch_rows WHERE seq = 1`))
		})
	}
}

// A void never deletes a shipped log row, also when the same key has a
// later unpacked change.
func TestAOHPackVoidKeepsShippedRows(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Role = RoleAOH
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('k', 'x')`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ?`, afterCut)
	shipAll(t, w, &fakeSaver{}, pack(t, w, 1))
	mustExec(t, d, `UPDATE custom_emojis SET url = 'y' WHERE name = 'k'`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE shipped_seq IS NULL`, afterCut)

	w.Fence = &fakeFence{held: false, cut: cut}
	assert.Len(t, pack(t, w, 1), 1, "the shipped seq stays")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq = 1`), "the shipped log row stays")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq IS NULL`), "the later change is void")
}

// The account tag comes from the row as packed: an event moved to another
// account's calendar before Pack ships under that account, and waits when
// that account has no key.
func TestAOHPackTagsAccountOfPackedRow(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	insertWith(t, d, "calendar_calendars", map[string]any{"id": "cal-a", "account_id": 3})
	insertWith(t, d, "calendar_calendars", map[string]any{"id": "cal-b", "account_id": 5})
	shipAll(t, w, &fakeSaver{}, pack(t, w, 1))
	insertWith(t, d, "calendar_events", map[string]any{"id": "e1", "calendar_id": "cal-a"})
	mustExec(t, d, `UPDATE calendar_events SET calendar_id = 'cal-b' WHERE id = 'e1'`)

	w.Keys = fakeKeys{missing: map[int64]bool{5: true}}
	assert.Len(t, pack(t, w, 2), 0, "the event is B's now and B has no key: it waits")
	assert.Equal(t, 2, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'calendar_events' AND shipped_seq IS NULL`))

	w.Keys = fakeKeys{}
	bs := pack(t, w, 2)
	require.Len(t, bs, 1)
	assert.Equal(t, []string{tagOf("google", 5)}, bs[0].Tags)
	require.Len(t, bs[0].Rows, 1)
	assert.Equal(t, tagOf("google", 5), bs[0].Rows[0].AcctTag)
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_batch_rows WHERE seq = 2 AND account_source = 'google' AND account_id = 5`))
}

// purgeSaver runs purge after the first save, as a purge committed between
// two of Ship's saves would.
type purgeSaver struct {
	fakeSaver
	purge func(savedName string)
}

func (s *purgeSaver) SaveRecord(ctx context.Context, name string, plain []byte) (uint64, error) {
	seq, err := s.fakeSaver.SaveRecord(ctx, name, plain)
	if err != nil {
		return 0, err
	}
	if s.calls == 1 {
		s.purge(name)
	}
	return seq, nil
}

// A purge committed between two tag saves: the later tag's record carries
// none of the purged rows (Ship reads each tag's rows just before its save).
func TestAOHShipPurgeBetweenTagSaves(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('3:U0AAA', '2026-12-01')`) // leak-check:allow
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('5:U0BBB', '2026-12-01')`) // leak-check:allow
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	var purged int64
	s := &purgeSaver{purge: func(name string) {
		purged = 5 // the account whose record is not saved yet
		if name == peer.JournalName(testBaseline, testHost, 1, tagOf("slack", 5)) {
			purged = 3
		}
		mustExec(t, d, `DELETE FROM handback_log WHERE account_source = 'slack' AND account_id = ?`, purged)
		mustExec(t, d, `DELETE FROM handback_batch_rows WHERE account_source = 'slack' AND account_id = ?`, purged)
	}}
	require.NoError(t, w.Ship(context.Background(), s, 1))
	rec := s.record(t, 1, tagOf("slack", purged))
	assert.Empty(t, rec.Rows, "the purged account's record goes out empty")
}

// Prune drops the seqs the peer applied, with the log rows pinned to them;
// later seqs and unpacked rows stay.
func TestAOHPruneDropsAppliedSeqs(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	ctx := context.Background()
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('a', 'x')`)
	shipAll(t, w, &fakeSaver{}, pack(t, w, 1))
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('b', 'x')`)
	shipAll(t, w, &fakeSaver{}, pack(t, w, 2))
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('c', 'x')`)

	require.NoError(t, Prune(ctx, d, testBaseline, 1))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batches WHERE seq = 1`))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batch_rows WHERE seq = 1`))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq = 1`))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_batches WHERE seq = 2`))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq = 2`))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq IS NULL`), "unpacked rows stay")
	require.NoError(t, Prune(ctx, d, testBaseline, 1), "pruning again is a no-op")

	bs := pack(t, w, 2)
	require.Len(t, bs, 2)
	assert.Equal(t, uint64(3), bs[1].SeqFrom)
}

// A row whose account cannot be read is counted once in handback_skipped
// while it waits; once it resolves it ships, its unresolved log rows go
// with it, and the count is cleared. An unresolved delete never resolves:
// it is dropped and stays counted.
func TestAOHPackUnresolvedCountedOnceThenSuperseded(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	insertWith(t, d, "calendar_events", map[string]any{"id": "e1", "calendar_id": "cal-g"})
	unresolved := `SELECT COUNT(*) FROM handback_skipped WHERE reason = 'unresolved_account' AND tbl = 'calendar_events' AND nkey = '["e1"]'`
	assert.Empty(t, pack(t, w, 1))
	assert.Empty(t, pack(t, w, 1))
	assert.Equal(t, 1, count(t, d, unresolved), "counted once")

	insertWith(t, d, "calendar_calendars", map[string]any{"id": "cal-g", "account_id": 8})
	mustExec(t, d, `UPDATE calendar_events SET title = 'standup' WHERE id = 'e1'`)
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	assert.Contains(t, bs[0].Tags, tagOf("google", 8))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE account_source = ? AND shipped_seq IS NULL`, UnresolvedSource), "the superseded unresolved rows went with the seq")
	assert.Zero(t, count(t, d, unresolved), "it shipped: no longer counted")
	shipAll(t, w, &fakeSaver{}, bs)

	insertWith(t, d, "calendar_events", map[string]any{"id": "e2", "calendar_id": "cal-gone"})
	mustExec(t, d, `DELETE FROM calendar_events WHERE id = 'e2'`)
	assert.Len(t, pack(t, w, 2), 0)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE nkey = '["e2"]'`), "an unresolved delete is dropped")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_skipped WHERE reason = 'unresolved_delete_dropped' AND nkey = '["e2"]'`), "a dropped delete is counted under its own reason")
}

// AOH-04 guard (plan Task 13): a host without the lease ships none of the
// holder's rows (Journal class), neither the ones it packs now nor the ones
// packed while it still held the lease; the owner's own edits
// (JournalOwner) still ship. Its rows wait, or are void after the cut-off.
func TestAOHFencedHostShipsNoHolderRows(t *testing.T) {
	for _, role := range []Role{RolePrimary, RoleAOH} {
		t.Run(fmt.Sprint(role), func(t *testing.T) {
			d := journalDB(t)
			w := testWriter(d)
			w.Role = role
			mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('packed-held', 'x')`)
			bs := pack(t, w, 1) // packed while held, not shipped yet
			require.Len(t, bs, 1)

			w.Fence = &fakeFence{held: false, cut: cut}
			mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('early', 'x')`)
			mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('late', 'x')`)
			mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE nkey = '["early"]'`, beforeCut)
			mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE nkey IN ('["late"]', '["packed-held"]')`, afterCut)
			mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('U0AAA', '2026-12-01')`) // leak-check:allow
			s := &fakeSaver{}
			shipAll(t, w, s, pack(t, w, 1))
			text := savedText(s)
			assert.NotContains(t, text, "custom_emojis", "no holder row ships without the lease")
			assert.Contains(t, text, "briefings", "the owner's edits ship")

			// A key packed while held, before the cut-off, changed after it.
			w.Fence = &fakeFence{held: true}
			mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('k', 'https://example.com/k-old.png')`)
			mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE nkey = '["k"]'`, beforeCut)
			bs = pack(t, w, 1)
			require.NotEmpty(t, bs)
			w.Fence = &fakeFence{held: false, cut: cut}
			mustExec(t, d, `UPDATE custom_emojis SET url = 'https://example.com/k-new.png' WHERE name = 'k'`)
			mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE nkey = '["k"]' AND shipped_seq IS NULL`, afterCut)
			s = &fakeSaver{}
			shipAll(t, w, s, pack(t, w, 1))
			assert.NotContains(t, savedText(s), "k-", "no holder row ships without the lease")
			if role == RoleAOH {
				w.Fence = &fakeFence{held: true}
				shipAll(t, w, s, pack(t, w, 1))
				assert.NotContains(t, savedText(s), "k-new.png", "the regained lease ships nothing of the void key")
			}
		})
	}
}

// A counted unresolved row whose account resolves without a change of its
// own (its calendar arrives) is read again once unresolvedRecheck passed.
func TestAOHPackUnresolvedRereadAfterRecheck(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	insertWith(t, d, "calendar_events", map[string]any{"id": "e1", "calendar_id": "cal-late"})
	assert.Empty(t, pack(t, w, 1))
	insertWith(t, d, "calendar_calendars", map[string]any{"id": "cal-late", "account_id": 8})
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	assert.Equal(t, []string{"calendar_calendars"}, tables(bs[0]), "not read again within the recheck interval")
	shipAll(t, w, &fakeSaver{}, bs)
	old := unresolvedRecheck
	unresolvedRecheck = 0
	t.Cleanup(func() { unresolvedRecheck = old })
	bs = pack(t, w, 2)
	require.Len(t, bs, 1)
	assert.Equal(t, []string{"calendar_events"}, tables(bs[0]))
	assert.Equal(t, []string{tagOf("google", 8)}, bs[0].Tags)
}

// The per-key lookups seek idx_handback_log_key; neither scans the log.
func TestAOHLatestLogQueryUsesKeyIndex(t *testing.T) {
	d := journalDB(t)
	for name, q := range map[string]struct {
		sql  string
		args []any
	}{
		"latest": {latestLogQuery, []any{`[["custom_emojis","[\"k\"]"]]`}},
		"late":   {lateKeysQuery, []any{`[["custom_emojis","[\"k\"]"]]`, afterCut, "b1"}},
	} {
		plan := queryPlan(t, d, q.sql, q.args...)
		joined := strings.Join(plan, "\n")
		assert.Contains(t, joined, "idx_handback_log_key", "%s:\n%s", name, joined)
		for _, line := range plan {
			if strings.HasPrefix(line, "SCAN ") {
				assert.Contains(t, line, "VIRTUAL TABLE", "%s scans a table:\n%s", name, joined)
			}
		}
	}
}

// queryPlan returns the detail lines of sql's EXPLAIN QUERY PLAN.
func queryPlan(t *testing.T, d *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := d.Query(`EXPLAIN QUERY PLAN `+query, args...)
	require.NoError(t, err)
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
		plan = append(plan, detail)
	}
	require.NoError(t, rows.Err())
	return plan
}

// TestAOHFencedHostShipsNoWatermark: a projected watermark is the holder's
// data (AOH-04): without the lease none ships; on the always-on host one
// moved after the cut-off is void, so the regained lease does not ship it
// by itself (a cursor moved by a void phase would make the primary skip
// what the void rows covered); the primary's waits for its lease.
func TestAOHFencedHostShipsNoWatermark(t *testing.T) {
	t.Run("aoh", func(t *testing.T) {
		d := journalDB(t)
		w := testWriter(d)
		w.Role = RoleAOH
		mustExec(t, d, `INSERT INTO workspace (id, name) VALUES ('T1', 'acme')`)
		w.Fence = &fakeFence{held: false, cut: cut}
		mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 4242.5`)
		mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE tbl = 'workspace'`, afterCut)
		s := &fakeSaver{}
		shipAll(t, w, s, pack(t, w, 1))
		assert.NotContains(t, savedText(s), "inbox_last_processed_ts", "no watermark ships without the lease")
		w.Fence = &fakeFence{held: true}
		shipAll(t, w, s, pack(t, w, 1))
		assert.NotContains(t, savedText(s), "4242.5", "the regained lease ships nothing of the void watermark")
		// The void is sticky (#3122, ask #2682): a later change of the same
		// row ships nothing of the voided watermark either, until the
		// holder rewinds it and processes the window itself.
		mustExec(t, d, `UPDATE workspace SET compose_last_run_ts = 77.5`)
		shipAll(t, w, s, pack(t, w, 1))
		assert.NotContains(t, savedText(s), "4242.5", "a later change of the row ships nothing of the void watermark")
		_, err := RewindVoidedWatermarks(context.Background(), d)
		require.NoError(t, err)
		assert.Equal(t, 0, count(t, d, `SELECT COUNT(*) FROM workspace WHERE inbox_last_processed_ts >= 4242.5`), "the rewind takes the void watermark back")

		mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 4343.5`)
		shipAll(t, w, s, pack(t, w, 1))
		assert.Contains(t, savedText(s), "4343.5", "the holder ships its watermark")
	})
	t.Run("primary", func(t *testing.T) {
		d := journalDB(t)
		w := testWriter(d)
		mustExec(t, d, `INSERT INTO workspace (id, name) VALUES ('T1', 'acme')`)
		w.Fence = &fakeFence{held: false, cut: cut}
		mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 4242.5`)
		s := &fakeSaver{}
		shipAll(t, w, s, pack(t, w, 1))
		assert.NotContains(t, savedText(s), "4242.5", "no watermark ships without the lease")
		w.Fence = &fakeFence{held: true}
		shipAll(t, w, s, pack(t, w, 1))
		assert.Contains(t, savedText(s), "4242.5", "the primary's waits for the lease, then ships")
	})
}
