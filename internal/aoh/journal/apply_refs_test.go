package journal

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func targetOf(t *testing.T, d *sql.DB) sql.NullInt64 {
	t.Helper()
	var id sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT target_id FROM inbox_items WHERE id = 1`).Scan(&id))
	return id
}

// A reference to a parent the sender holds but never ships (a workbench
// target, outside targets' Where) ships as "kept local": the receiver's
// update leaves its own value, its insert writes NULL; and a NULL from a
// peer that never saw this host's workbench target keeps the link.
func TestAOHApplyKeepsLinkToUnshippedParent(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	unlogged(t, p, `INSERT INTO targets (id, text, period_start, period_end, project_id) VALUES (7, 'workbench card', '2026-12-01', '2026-12-31', 1)`)
	inboxRow(t, p, a)
	unlogged(t, p, `UPDATE inbox_items SET target_id = 7 WHERE id = 1`)
	s := &fakeSaver{}

	// The primary edits the row: the AOH has no target 7, keeps NULL.
	mustExec(t, p, `UPDATE inbox_items SET status = 'dismissed' WHERE id = 1`)
	from := send(t, testWriter(p), s)
	var shipped Row
	for _, r := range from[0].Rows {
		if r.Table == "inbox_items" {
			shipped = r
		}
	}
	ref, err := refJSON(shipped.Cols["target_id"])
	require.NoError(t, err)
	assert.True(t, isKeptLocal(ref), "ships kept-local, not NULL: %s", ref)
	applyAll(t, a, atAOH, from)
	assert.Equal(t, "dismissed", inboxStatus(t, a))
	assert.False(t, targetOf(t, a).Valid)

	// The AOH edits it back: its NULL does not unlink the primary's card.
	mustExec(t, a, `UPDATE inbox_items SET status = 'resolved' WHERE id = 1`)
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	assert.Equal(t, "resolved", inboxStatus(t, p))
	assert.Equal(t, int64(7), targetOf(t, p).Int64, "the workbench link stays")

	// A new row linked to the workbench card inserts with NULL.
	unlogged(t, p, `DELETE FROM inbox_items`)
	mustExec(t, p, `INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, status, target_id) VALUES (2, '3:C1', '1700000000.000200', '3:U1', 'mention', 'pending', 7)`)
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	var tid sql.NullInt64
	require.NoError(t, a.QueryRow(`SELECT target_id FROM inbox_items WHERE id = 2`).Scan(&tid))
	assert.False(t, tid.Valid)
}

// A nullable parent that comes later in the same batch is resolved: the
// child waits for the rest of the batch before it falls back to NULL.
func TestAOHApplyResolvesNullableParentLaterInBatch(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	mustExec(t, p, `INSERT INTO targets (id, text, period_start, period_end) VALUES (3, 'own card', '2026-12-01', '2026-12-31')`)
	mustExec(t, p, `INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, status, target_id) VALUES (1, '3:C1', '1700000000.000100', '3:U1', 'mention', 'pending', 3)`)
	bs := send(t, testWriter(p), &fakeSaver{})
	require.Len(t, bs, 1)
	// Child first, parent after it.
	for i := range bs[0].Rows {
		if bs[0].Rows[i].Table == "inbox_items" {
			bs[0].Rows[i].Order = -1
		}
	}
	applyAll(t, a, atAOH, bs)
	var want int64
	require.NoError(t, a.QueryRow(`SELECT id FROM targets WHERE host = ? AND origin_id = 3`, testHost).Scan(&want))
	assert.Equal(t, want, targetOf(t, a).Int64)
}

// A nullable parent neither held nor in the batch: NULL, the row applies.
func TestAOHApplyNullsAbsentNullableParent(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	unlogged(t, p, `INSERT INTO targets (id, text, period_start, period_end) VALUES (3, 'own card', '2026-12-01', '2026-12-31')`) // never shipped
	mustExec(t, p, `INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, status, target_id) VALUES (1, '3:C1', '1700000000.000100', '3:U1', 'mention', 'pending', 3)`)
	applyAll(t, a, atAOH, send(t, testWriter(p), &fakeSaver{}))
	assert.False(t, targetOf(t, a).Valid)
}
