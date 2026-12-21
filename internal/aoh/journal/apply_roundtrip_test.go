package journal

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func target(t *testing.T, d *sql.DB, id int, text string) {
	t.Helper()
	mustExec(t, d, `INSERT INTO targets (id, text, period_start, period_end) VALUES (?, ?, '2026-12-01', '2026-12-31')`, id, text)
}

// texts lists a host's targets by text, its own (an empty host) marked *.
func texts(t *testing.T, d *sql.DB) string {
	t.Helper()
	return str(t, d, `SELECT COALESCE(group_concat(x, ','), '') FROM (SELECT CASE WHEN host = '' THEN '*' ELSE '' END || text AS x FROM targets ORDER BY x)`)
}

// A host-origin row round-trips: the peer's edit of this host's own row
// comes back keyed [self, id] and lands on the own row (no copy), and this
// host's edit of the peer's row lands on the peer's own row there.
func TestAOHHostOriginRoundTrip(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	target(t, p, 1, "mac")
	target(t, a, 1, "aoh")
	s := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	assert.Equal(t, "*mac,aoh", texts(t, p))
	assert.Equal(t, "*aoh,mac", texts(t, a))

	mustExec(t, a, `UPDATE targets SET text = 'mac by aoh' WHERE host != ''`)
	mustExec(t, p, `UPDATE targets SET text = 'aoh by mac' WHERE host != ''`)
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	assert.Equal(t, "*mac by aoh,aoh by mac", texts(t, p))
	assert.Equal(t, "*aoh by mac,mac by aoh", texts(t, a))
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM targets WHERE id = 1 AND host = ''`), "the own row keeps its id")
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM targets WHERE id = 1 AND host = ''`), "the own row keeps its id")

	// Nothing more to ship: an applied change is never logged again.
	assert.Empty(t, send(t, aohWriter(a), s))
	assert.Empty(t, send(t, testWriter(p), s))
}

// The same for an automation output, a row of a host-origin table under a
// remapped parent: the AOH's press on the primary's output lands on the
// primary's own output.
func TestAOHAutomationOutputRoundTrip(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	builtinAutomation(t, p, 7)
	outputOf(t, p, 7, 5, nil, "mac feed")
	builtinAutomation(t, a, 3)
	s := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	mustExec(t, a, `UPDATE automation_outputs SET read_at = '2026-12-02T09:00:00Z'`)
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM automation_outputs`))
	assert.Equal(t, "2026-12-02T09:00:00Z", str(t, p, `SELECT read_at FROM automation_outputs WHERE host = '' AND automation_id = 7`))
}

// An edit the peer made before it took this host's delete races the
// delete. Writers: the primary (delete) and the AOH (edit); relay order
// decides. The AOH holds an unshipped edit, so it skips the delete; its
// edit comes later in relay order, so the primary takes it and the row
// comes back under its own id: both hosts end with the edited row.
func TestAOHEditAfterPeerDeleteRestoresOwnRow(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	target(t, p, 1, "mac")
	s := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), s))

	mustExec(t, a, `UPDATE targets SET text = 'aoh edit'`)
	mustExec(t, p, `DELETE FROM targets`)
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	assert.Equal(t, "aoh edit", texts(t, a))
	assert.Equal(t, "*aoh edit", texts(t, p))
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM targets WHERE id = 1`), "back under its own id")
}

// A child the peer made under a row this host deleted (and has not
// shipped the delete of) is skipped, not waited for: the delete wins, and
// its cascade would take the child anyway.
func TestAOHApplySkipsChildOfRowDeletedHere(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	target(t, p, 1, "mac")
	s := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), s))

	target(t, a, 2, "aoh")
	mustExec(t, a, `INSERT INTO target_links (id, source_target_id, target_target_id, relation) VALUES (1, 2, (SELECT id FROM targets WHERE host != ''), 'blocks')`)
	mustExec(t, p, `DELETE FROM targets`)
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	assert.Equal(t, "aoh", texts(t, p))
	assert.Equal(t, 0, count(t, p, `SELECT COUNT(*) FROM target_links`))
}

// Task 30 (ask #2469 (a), ask #2595, UI spec §3 as amended): a target the
// Desktop creates while the always-on host holds the lease is an ordinary
// local insert (TargetQueries.create: no id, an empty host), not an owner
// action, also as a child of the holder's target (its parent's progress is
// recomputed on the Mac). The primary ships it without the lease (targets
// are JournalOwner), keyed [primary, id], so it never collides with the
// holder's target of the same local id, and its parent_id reaches the holder
// as the holder's own row. Writers of targets meanwhile: the Desktop and the
// primary's Go (own rows), the holder (its own rows); an owner's edit of the
// other host's row (the parent's progress) merges by relay order like every
// JournalOwner edit. Failures: the primary crashes before the ship (the log
// row stays unshipped and ships on the next pass); the holder gets the same
// batch again after a restart or a resend (applied_seq makes it a no-op, a
// later local change survives it); the lease comes back to the primary
// (nothing of the Mac's card ships again, the holder's rows come back
// without a copy of the Mac's own).
func TestAOHDesktopTargetWhileAOHHoldsShipsOnce(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	s := &fakeSaver{}
	// The holder's card sits at id 2 there and takes id 1 on the Mac, so the
	// Mac's own card (id 2) collides with it by number, and the child's
	// parent must be remapped from 1 to 2 on the way.
	target(t, a, 2, "aoh card")
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	parent := count(t, p, `SELECT id FROM targets WHERE host != ''`) // the holder's card's local id on the Mac
	require.Equal(t, 1, parent, "the holder's id 2 is the Mac's id 1")

	// The Desktop's two inserts while the host holds the lease: a card of
	// its own, then a child of the holder's card (and the parent's progress).
	mustExec(t, p, `INSERT INTO targets (text, period_start, period_end) VALUES ('desktop card', '2026-12-01', '2026-12-31')`)
	mustExec(t, p, `INSERT INTO targets (text, period_start, period_end, parent_id) VALUES ('mac child', '2026-12-01', '2026-12-31', ?)`, parent)
	mustExec(t, p, `UPDATE targets SET progress = 0.5 WHERE id = ?`, parent)
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM targets WHERE text = 'desktop card' AND host = '' AND origin_id IS NULL`), "a plain local insert")

	wp := testWriter(p)
	wp.Fence = &fakeFence{held: false}
	bs := send(t, wp, s)
	require.NotEmpty(t, bs, "the owner's targets ship without the lease")
	applyAll(t, a, atAOH, bs)
	assert.Equal(t, "*aoh card,desktop card,mac child", texts(t, a))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM targets WHERE host = ? AND text = 'desktop card'`, testHost), "keyed by the primary's host")
	assert.Equal(t, 2, count(t, a, `SELECT parent_id FROM targets WHERE text = 'mac child'`), "remapped: the child hangs under the holder's own card")
	assert.Equal(t, "0.5", str(t, a, `SELECT CAST(progress AS TEXT) FROM targets WHERE id = 2`), "the owner's progress lands on the holder's card")

	// The same batch again (a restart, a resend): applied_seq makes it a
	// no-op, so a change made here after the first apply survives it.
	unlogged(t, a, `UPDATE targets SET text = 'desktop card, edited here' WHERE text = 'desktop card'`)
	applyAll(t, a, atAOH, bs)
	assert.Equal(t, "*aoh card,desktop card, edited here,mac child", texts(t, a))

	// The lease comes back to the primary: its cards already shipped, so
	// nothing ships again. The holder's own edit of the Mac's card (logged,
	// so it ships) lands on the Mac's own row, not on a copy keyed by the
	// holder.
	wp.Fence = &fakeFence{held: true}
	assert.Empty(t, send(t, wp, s))
	mustExec(t, a, `UPDATE targets SET progress = 0.25 WHERE text = 'desktop card, edited here'`)
	back := send(t, aohWriter(a), s)
	require.NotEmpty(t, back, "the holder's edit ships back")
	applyAll(t, p, atPrimary, back)
	assert.Equal(t, "0.25", str(t, p, `SELECT CAST(progress AS TEXT) FROM targets WHERE text LIKE 'desktop card%' AND host = '' AND origin_id IS NULL`), "the edit lands on the Mac's own row")
	assert.Equal(t, 3, count(t, p, `SELECT COUNT(*) FROM targets`), "no copy of the Mac's card")
}
