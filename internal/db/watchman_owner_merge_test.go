package db

import (
	"context"
	"database/sql"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The owner-merge columns' writers (#2730, spec §3): the leased merge pass
// stamps and clears the marker, the owner's gesture only asks.

var ownerMergeNow = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

// mergeSession is the armed session of leasedMergeItem's item (no session
// row: a merge outlives its session).
const mergeSession = 5

// leasedMergeItem queues a merge item of an armed session on a fresh bench
// and leases it at ownerMergeNow; it returns the bench and the leased item.
func leasedMergeItem(t *testing.T, d *DB) (int64, *WatchmanItem) {
	t.Helper()
	wb := newTestWorkbench(t, d)
	require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: mergeSession, ArmedAt: ownerMergeNow, ArmedBy: "cli"}))
	queueMergeItem(t, d, WatchmanItem{WorkbenchID: wb, SessionID: mergeSession, RefKind: "round", RefID: wb, Question: "feature/billing", CreatedAt: ownerMergeNow})
	it, err := d.leaseWatchmanItem(ownerMergeNow, 10*time.Minute, nil, false)
	require.NoError(t, err)
	require.NotNil(t, it)
	return wb, it
}

func readItem(t *testing.T, d *DB, id int64) *WatchmanItem {
	t.Helper()
	it, err := scanWatchmanItem(d.QueryRow(`SELECT `+watchmanItemCols+` FROM watchman_items WHERE id = ?`, id))
	require.NoError(t, err)
	return it
}

// releaseLease re-leases an item the pass deferred (its next pass).
func releaseLease(t *testing.T, d *DB, at time.Time) *WatchmanItem {
	t.Helper()
	it, err := d.leaseWatchmanItem(at, 10*time.Minute, nil, false)
	require.NoError(t, err)
	require.NotNil(t, it)
	return it
}

// offGate defers the leased item off the owner-merge gate at when and leases
// it again.
func offGate(t *testing.T, d *DB, it *WatchmanItem, when time.Time) *WatchmanItem {
	t.Helper()
	ok, err := d.DeferWatchmanItem(it.ID, *it.LeaseUntil, when, 0, false, false, it.OwnerMergeAsk, when)
	require.NoError(t, err)
	require.True(t, ok)
	it = releaseLease(t, d, when)
	require.Nil(t, it.OwnerMergeSince)
	return it
}

// at is ownerMergeNow plus m minutes.
func at(m int) time.Time { return ownerMergeNow.Add(time.Duration(m) * time.Minute) }

var none OwnerMergeAsk // the pass read no gesture

// stamped stamps the owner-merge marker under its lease at minute 0 and
// defers the item to minute 10.
func stamped(t *testing.T, d *DB, it *WatchmanItem, card OwnerMergeCard) {
	t.Helper()
	_, ok, err := d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, card, none, at(10), at(0))
	require.NoError(t, err)
	require.True(t, ok)
}

// isToken asserts tok is a gesture of ask made at when: the stamp, then a
// random suffix that makes every write's token unique.
func isToken(t *testing.T, tok OwnerMergeAsk, ask string, when time.Time) {
	t.Helper()
	assert.Equal(t, ask, tok.Ask)
	assert.Regexp(t, `^`+regexp.QuoteMeta(wmNanoTime(when))+`#[0-9a-f]{16}$`, tok.At)
}

var taskCard = OwnerMergeCard{Base: "feature/billing", Branch: "wt/42-x", Title: "Task", HasCI: true}

func TestNoteWatchmanMergeCall_LeaseLostVsRefused(t *testing.T) {
	d := openTestDB(t)
	wb, it := leasedMergeItem(t, d)
	mark := WatchmanMergeCallPrefix + "#7 at 2026-12-09T10:00:00Z"

	res, err := d.NoteWatchmanMergeCall(it.ID, it.LeaseUntil.Add(time.Second), mark, []string{"all"})
	require.NoError(t, err)
	assert.Equal(t, MergeCallLeaseLost, res)

	_, err = SetWatchmanProjectSetting(d, wb, "auto_merge", "off", ownerMergeNow)
	require.NoError(t, err)
	res, err = d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, mark, []string{"all"})
	require.NoError(t, err)
	assert.Equal(t, MergeCallRefused, res)
	assert.Empty(t, readItem(t, d, it.ID).Error, "a refused call leaves the error column alone")

	_, err = SetWatchmanProjectSetting(d, wb, "auto_merge", "umbrella", ownerMergeNow)
	require.NoError(t, err)
	res, err = d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, mark, []string{"all"})
	require.NoError(t, err)
	assert.Equal(t, MergeCallRefused, res, "umbrella does not allow a merge into main")
	res, err = d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, mark, []string{"umbrella", "all"})
	require.NoError(t, err)
	assert.Equal(t, MergeCallMarked, res, "a task into its umbrella")

	_, err = SetWatchmanProjectSetting(d, wb, "auto_merge", "", ownerMergeNow)
	require.NoError(t, err)
	res, err = d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, mark, []string{"all"})
	require.NoError(t, err)
	assert.Equal(t, MergeCallMarked, res, "no row is all")
	assert.Equal(t, mark, readItem(t, d, it.ID).Error)
}

// A Take back committed before the mark: nothing is written, so no merge
// follows. Coverage through the target counts as the session's own.
func TestNoteWatchmanMergeCall_TakenBack(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	mark := WatchmanMergeCallPrefix + "#7 at 2026-12-09T10:00:00Z"
	_, err := d.ClearWatchmanArming()
	require.NoError(t, err)
	res, err := d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, mark, []string{"all"})
	require.NoError(t, err)
	assert.Equal(t, MergeCallTakenBack, res)
	assert.Empty(t, readItem(t, d, it.ID).Error)
}

func TestNoteWatchmanMergeCall_UnknownValueRefused(t *testing.T) {
	d := openTestDB(t)
	wb, it := leasedMergeItem(t, d)
	putProjectSetting(t, d, wb, "auto_merge", "bogus", ownerMergeNow)
	for _, allowed := range [][]string{{"all"}, {"umbrella", "all"}, {"off", "umbrella", "all"}, nil, {"bogus"}} {
		res, err := d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, WatchmanMergeCallPrefix+"#7 at x", allowed)
		require.NoError(t, err)
		assert.Equal(t, MergeCallRefused, res, "%v", allowed)
	}
	assert.Empty(t, readItem(t, d, it.ID).Error)
}

// A call mark clears the owner-merge marker and any gesture in the same
// write: the merge goes.
func TestNoteWatchmanMergeCall_ClearsMarker(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	stamped(t, d, it, OwnerMergeCard{PR: 7, Base: "main", Branch: "feature/billing", HasCI: true})
	ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, "check", at(1))
	require.NoError(t, err)
	require.True(t, ok)
	it = releaseLease(t, d, at(1))
	res, err := d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, WatchmanMergeCallPrefix+"#7 at x", []string{"all"})
	require.NoError(t, err)
	require.Equal(t, MergeCallMarked, res)
	got := readItem(t, d, it.ID)
	assert.Nil(t, got.OwnerMergeSince)
	assert.Nil(t, got.OwnerMergeCard)
	assert.Equal(t, none, got.OwnerMergeAsk)
}

func TestNoteWatchmanOwnerMerge_StoresCardFacts(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	card := OwnerMergeCard{PR: 42, Base: "main", Branch: "feature/billing", Title: "Billing", HasCI: false}

	first, ok, err := d.NoteWatchmanOwnerMerge(it.ID, it.LeaseUntil.Add(time.Second), card, none, at(10), at(0))
	require.NoError(t, err)
	assert.False(t, ok, "a stale lease writes nothing")
	assert.False(t, first)

	first, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, card, none, at(10), at(0))
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, first)
	got := readItem(t, d, it.ID)
	require.NotNil(t, got.OwnerMergeSince)
	assert.Equal(t, at(0), *got.OwnerMergeSince)
	require.NotNil(t, got.OwnerMergeCard)
	assert.Equal(t, card, *got.OwnerMergeCard)
	assert.Equal(t, "queued", got.State, "deferred")
	assert.Equal(t, it.Attempts-1, got.Attempts, "no attempt spent")
	assert.Nil(t, got.LeaseUntil)
	require.NotNil(t, got.NotBefore)
	assert.Equal(t, at(10), *got.NotBefore)
	var raw string
	require.NoError(t, d.QueryRow(`SELECT owner_merge_card FROM watchman_items WHERE id = ?`, it.ID).Scan(&raw))
	assert.JSONEq(t, `{"pr":42,"base":"main","branch":"feature/billing","title":"Billing","has_ci":false}`, raw)

	it = releaseLease(t, d, at(10))
	card.Title = "Billing v2"
	first, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, card, none, at(20), at(10))
	require.NoError(t, err)
	require.True(t, ok)
	assert.False(t, first, "the marker was already set")
	got = readItem(t, d, it.ID)
	assert.Equal(t, at(0), *got.OwnerMergeSince, "the marker keeps its first stamp")
	assert.Equal(t, "Billing v2", got.OwnerMergeCard.Title, "the card's facts are rewritten")
}

func TestNoteWatchmanOwnerMerge_KeepsNotLandedAcrossPasses(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	stamped(t, d, it, taskCard)

	it = releaseLease(t, d, at(10))
	ok, err := d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, at(10), none)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, wmTime(at(10)), readItem(t, d, it.ID).OwnerMergeCard.NotLandedAt)

	// The next pass rewrites the facts without not_landed_at: it is kept.
	_, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, taskCard, none, at(20), at(10))
	require.NoError(t, err)
	require.True(t, ok)
	got := readItem(t, d, it.ID)
	assert.Equal(t, wmTime(at(10)), got.OwnerMergeCard.NotLandedAt)
	assert.Equal(t, "wt/42-x", got.OwnerMergeCard.Branch)

	it = offGate(t, d, releaseLease(t, d, at(20)), at(20))
	_, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, taskCard, none, at(30), at(20))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Empty(t, readItem(t, d, it.ID).OwnerMergeCard.NotLandedAt, "dropped with the marker")
}

// A held settle is said on the card by the pass that holds the lease, only for
// a pending settle, and the next stamp of the card drops it.
func TestNoteWatchmanSettleHeld(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	card := taskCard
	card.NotLandedAt = wmTime(at(0))
	stamped(t, d, it, card)
	note := func(it *WatchmanItem, lease time.Time, want bool) {
		t.Helper()
		ok, err := d.NoteWatchmanSettleHeld(it.ID, lease)
		require.NoError(t, err)
		assert.Equal(t, want, ok)
		assert.Equal(t, want, readItem(t, d, it.ID).OwnerMergeCard.SettleHeld)
	}
	it = releaseLease(t, d, at(10))
	note(it, *it.LeaseUntil, false) // no gesture

	ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, "settle", at(11))
	require.NoError(t, err)
	require.True(t, ok)
	note(it, it.LeaseUntil.Add(time.Second), false) // a stale lease
	note(it, *it.LeaseUntil, true)
	got := readItem(t, d, it.ID)
	assert.Equal(t, "settle", got.OwnerMergeAsk.Ask, "the gesture stays")
	card.SettleHeld = true
	assert.Equal(t, card, *got.OwnerMergeCard, "and the rest of the card")

	_, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, taskCard, none, at(20), at(12))
	require.NoError(t, err)
	require.True(t, ok)
	assert.False(t, readItem(t, d, it.ID).OwnerMergeCard.SettleHeld)
}

// not_landed_at answers for one merge: another PR, base or branch drops it,
// a new title or CI does not.
func TestNoteWatchmanOwnerMerge_ChangedPlaceDropsNotLanded(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*OwnerMergeCard)
		keeps  bool
	}{
		"title":  {func(c *OwnerMergeCard) { c.Title = "Renamed" }, true},
		"CI":     {func(c *OwnerMergeCard) { c.HasCI = false }, true},
		"base":   {func(c *OwnerMergeCard) { c.Base = "feature/invoices" }, false},
		"branch": {func(c *OwnerMergeCard) { c.Branch = "wt/43-x" }, false},
		"pr":     {func(c *OwnerMergeCard) { c.PR = 7 }, false},
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			_, it := leasedMergeItem(t, d)
			old := taskCard
			old.NotLandedAt = wmTime(at(0))
			stamped(t, d, it, old)
			it = releaseLease(t, d, at(10))
			card := taskCard
			c.change(&card)
			_, ok, err := d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, card, none, at(20), at(10))
			require.NoError(t, err)
			require.True(t, ok)
			assert.Equal(t, c.keeps, readItem(t, d, it.ID).OwnerMergeCard.NotLandedAt != "")
		})
	}
}

// "Settle anyway" pressed on the old card while the pass finds another PR,
// base or branch: it goes, the owner never saw the new place. An "I merged it"
// stays, it only looks again.
func TestNoteWatchmanOwnerMerge_ChangedPlaceDropsSettle(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*OwnerMergeCard)
		ask    string
		keeps  bool
	}{
		"same place":    {func(c *OwnerMergeCard) { c.Title = "Renamed" }, "settle", true},
		"base":          {func(c *OwnerMergeCard) { c.Base = "feature/invoices" }, "settle", false},
		"branch":        {func(c *OwnerMergeCard) { c.Branch = "wt/43-x" }, "settle", false},
		"pr":            {func(c *OwnerMergeCard) { c.PR = 7 }, "settle", false},
		"base, a check": {func(c *OwnerMergeCard) { c.Base = "feature/invoices" }, "check", true},
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			_, it := leasedMergeItem(t, d)
			stamped(t, d, it, taskCard)
			ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, "check", at(9))
			require.NoError(t, err)
			require.True(t, ok)
			it = releaseLease(t, d, at(10))
			served := it.OwnerMergeAsk
			ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, at(10), served)
			require.NoError(t, err)
			require.True(t, ok)
			ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, c.ask, at(10))
			require.NoError(t, err)
			require.True(t, ok)

			card := taskCard
			card.NotLandedAt = wmTime(at(10))
			c.change(&card)
			_, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, card, served, at(20), at(10))
			require.NoError(t, err)
			require.True(t, ok)
			got := readItem(t, d, it.ID)
			if c.keeps {
				assert.Equal(t, c.ask, got.OwnerMergeAsk.Ask)
				assert.Equal(t, at(10), *got.NotBefore, "served at once")
				return
			}
			assert.Equal(t, none, got.OwnerMergeAsk)
			assert.Equal(t, at(20), *got.NotBefore)
		})
	}
}

// A stamp gives the attempts of earlier failures back and ends a fix request
// left from before the gate.
func TestNoteWatchmanOwnerMerge_ResetsAttemptsAndFixRequest(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	_, err := d.Exec(`UPDATE watchman_items SET attempts = 3, fix_head = 'h1', fix_reason = 'x', fix_requested_at = ?, fix_requests = 1 WHERE id = ?`,
		wmTime(at(0)), it.ID)
	require.NoError(t, err)
	stamped(t, d, it, taskCard)
	got := readItem(t, d, it.ID)
	assert.Zero(t, got.Attempts)
	assert.Empty(t, got.FixHead)
	assert.Empty(t, got.FixReason)
	assert.Nil(t, got.FixRequestedAt)
	assert.Zero(t, got.FixRequests, "given back, the merge is asked for anew")
}

func TestRequestWatchmanOwnerMergeCheck_RefusedWithoutMarker(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, "check", at(1))
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, none, readItem(t, d, it.ID).OwnerMergeAsk)
	_, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "merge", at(1))
	require.Error(t, err, "ask is check or settle")

	// A marked item that left the queue (done) refuses too.
	stamped(t, d, it, OwnerMergeCard{PR: 7, Base: "main"})
	_, err = d.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'merged' WHERE id = ?`, it.ID)
	require.NoError(t, err)
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "check", at(1))
	require.NoError(t, err)
	assert.False(t, ok)
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID+100, "check", at(1))
	require.NoError(t, err)
	assert.False(t, ok, "no such item")
}

// Work the owner took back is never passed again, so a gesture on it would
// wait for ever: refused, nothing written. Handed over again, by its session
// or by a target above its own, it is taken.
func TestRequestWatchmanOwnerMergeCheck_DisarmedRefused(t *testing.T) {
	for _, ask := range []string{"check", "settle"} {
		t.Run(ask, func(t *testing.T) {
			d := openTestDB(t)
			wb, it := leasedMergeItem(t, d)
			target := func(parent any) int64 {
				res, err := d.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id, parent_id)
					VALUES ('Billing', 'custom', 'project', '2026-12-09', '2026-12-09', 'chat', ?, ?)`, wb, parent)
				require.NoError(t, err)
				id, err := res.LastInsertId()
				require.NoError(t, err)
				return id
			}
			parent := target(nil)
			_, err := d.Exec(`UPDATE watchman_items SET target_id = ? WHERE id = ?`, target(parent), it.ID)
			require.NoError(t, err)
			stamped(t, d, it, taskCard)
			_, err = d.Exec(`UPDATE watchman_items SET owner_merge_card = json_set(owner_merge_card, '$.not_landed_at', ?) WHERE id = ?`, wmTime(at(0)), it.ID)
			require.NoError(t, err)
			_, err = d.Exec(`DELETE FROM watchman_arming`)
			require.NoError(t, err)
			before := readItem(t, d, it.ID)

			ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, ask, at(1))
			require.NoError(t, err)
			assert.False(t, ok)
			assert.Equal(t, before, readItem(t, d, it.ID))
			back, err := WatchmanOwnerMergeTakenBackIn(context.Background(), d, it.ID)
			require.NoError(t, err)
			assert.True(t, back)

			for _, a := range []WatchmanArming{{Scope: "session", RefID: mergeSession}, {Scope: "target", RefID: parent}} {
				a.ArmedAt, a.ArmedBy = at(2), "cli"
				require.NoError(t, d.UpsertWatchmanArming(a))
				back, err = WatchmanOwnerMergeTakenBackIn(context.Background(), d, it.ID)
				require.NoError(t, err)
				assert.False(t, back, a.Scope)
				ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, ask, at(3))
				require.NoError(t, err)
				assert.True(t, ok, a.Scope)
				_, err = d.Exec(`DELETE FROM watchman_arming`)
				require.NoError(t, err)
			}
		})
	}
}

// An item that does not wait for the owner was not taken back from a wait.
func TestWatchmanOwnerMergeTakenBackIn_NotWaiting(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	_, err := d.Exec(`DELETE FROM watchman_arming`)
	require.NoError(t, err)
	for _, id := range []int64{it.ID, it.ID + 100} {
		back, err := WatchmanOwnerMergeTakenBackIn(context.Background(), d, id)
		require.NoError(t, err)
		assert.False(t, back)
	}
}

func TestRequestWatchmanOwnerMergeCheck_RaceWithPass(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	stamped(t, d, it, taskCard)

	// The next pass holds the lease; the owner taps I merged it meanwhile.
	it = releaseLease(t, d, at(10))
	ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, "check", at(11))
	require.NoError(t, err)
	require.True(t, ok)
	gesture := readItem(t, d, it.ID).OwnerMergeAsk
	isToken(t, gesture, "check", at(11))

	// The pass read no ask: its not-landed write leaves the gesture.
	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, at(12), none)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, gesture, readItem(t, d, it.ID).OwnerMergeAsk)

	// The pass that served this gesture clears it.
	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, at(12), gesture)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, none, readItem(t, d, it.ID).OwnerMergeAsk)

	// A gesture after the clear is stored again.
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "check", at(13))
	require.NoError(t, err)
	require.True(t, ok)
	second := readItem(t, d, it.ID).OwnerMergeAsk
	assert.Equal(t, "check", second.Ask)

	// A pass that served check while a settle came in leaves the settle.
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "settle", at(14))
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, at(15), second)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "settle", readItem(t, d, it.ID).OwnerMergeAsk.Ask)

	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, it.LeaseUntil.Add(time.Second), at(15), none)
	require.NoError(t, err)
	assert.False(t, ok, "a stale lease")
}

// A gesture made during a pass is not pushed back by that pass's defer:
// not_before becomes the pass's now, not its notBefore.
func TestRequestWatchmanOwnerMergeCheck_DuringPass(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	stamped(t, d, it, OwnerMergeCard{PR: 7, Base: "main", HasCI: true})
	it = releaseLease(t, d, at(10))
	require.Equal(t, "deciding", it.State)

	ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, "check", at(11))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, at(11), *readItem(t, d, it.ID).NotBefore)

	_, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, OwnerMergeCard{PR: 7, Base: "main", HasCI: true}, it.OwnerMergeAsk, at(22), at(12))
	require.NoError(t, err)
	require.True(t, ok)
	got := readItem(t, d, it.ID)
	assert.Equal(t, at(12), *got.NotBefore)
	assert.Equal(t, "check", got.OwnerMergeAsk.Ask)
}

// The owner taps I merged it again while the pass serves his first tap: the
// pass clears only the tap it read, and its defer does not push the second
// back (codex#2).
func TestRequestWatchmanOwnerMergeCheck_SameVerbRetapDuringPass(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	stamped(t, d, it, taskCard)
	ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, "check", at(5))
	require.NoError(t, err)
	require.True(t, ok)

	it = releaseLease(t, d, at(5))
	served := it.OwnerMergeAsk
	isToken(t, served, "check", at(5))
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "check", at(6))
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, at(7), served)
	require.NoError(t, err)
	require.True(t, ok)
	isToken(t, readItem(t, d, it.ID).OwnerMergeAsk, "check", at(6)) // the re-tap survives
	_, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, taskCard, served, at(17), at(7))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, at(7), *readItem(t, d, it.ID).NotBefore, "the re-tap is served at once")

	// The next pass serves the re-tap: cleared, and its defer stands.
	it = releaseLease(t, d, at(7))
	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, at(8), it.OwnerMergeAsk)
	require.NoError(t, err)
	require.True(t, ok)
	_, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, taskCard, it.OwnerMergeAsk, at(18), at(8))
	require.NoError(t, err)
	require.True(t, ok)
	got := readItem(t, d, it.ID)
	assert.Equal(t, none, got.OwnerMergeAsk)
	assert.Equal(t, at(18), *got.NotBefore)
}

func TestRequestWatchmanOwnerMergeCheck_SettleOnlyFailedTask(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)

	// A PR never settles on the owner's word.
	stamped(t, d, it, OwnerMergeCard{PR: 7, Base: "main", HasCI: true})
	it = releaseLease(t, d, at(10))
	ok, err := d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, at(10), none)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "settle", at(11))
	require.NoError(t, err)
	assert.False(t, ok, "pr 7")

	// A task before a check failed.
	it = offGate(t, d, it, at(11))
	_, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, OwnerMergeCard{Base: "feature/billing", Branch: "wt/42-x"}, none, at(20), at(11))
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "settle", at(12))
	require.NoError(t, err)
	assert.False(t, ok, "pr 0 without not_landed_at")
	assert.Equal(t, none, readItem(t, d, it.ID).OwnerMergeAsk)

	// A task whose check failed.
	it = releaseLease(t, d, at(20))
	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, at(20), none)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "settle", at(21))
	require.NoError(t, err)
	assert.True(t, ok, "pr 0 with not_landed_at")
	assert.Equal(t, "settle", readItem(t, d, it.ID).OwnerMergeAsk.Ask)
}

// One garbled card must not stop the queue: the item still scans, the card
// reads as none (F9).
func TestScanWatchmanItem_GarbledOwnerMergeCard(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	stamped(t, d, it, taskCard)
	_, err := d.Exec(`UPDATE watchman_items SET owner_merge_card = '{not json' WHERE id = ?`, it.ID)
	require.NoError(t, err)
	got := readItem(t, d, it.ID)
	assert.Nil(t, got.OwnerMergeCard)
	assert.NotNil(t, got.OwnerMergeSince)
	again, err := d.leaseWatchmanItem(at(10), 10*time.Minute, nil, false)
	require.NoError(t, err)
	require.NotNil(t, again)
	assert.Equal(t, it.ID, again.ID)
	// The pass's next stamp rewrites it whole.
	_, ok, err := d.NoteWatchmanOwnerMerge(again.ID, *again.LeaseUntil, taskCard, none, at(20), at(10))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, taskCard, *readItem(t, d, it.ID).OwnerMergeCard)
}

// The CHECK of 00223: a gesture is check or settle.
func TestOwnerMergeAskCheck(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	_, err := d.Exec(`UPDATE watchman_items SET owner_merge_ask = 'merge' WHERE id = ?`, it.ID)
	require.Error(t, err)
	_, err = d.Exec(`UPDATE watchman_items SET owner_merge_ask = 'settle' WHERE id = ?`, it.ID)
	require.NoError(t, err)
}

// Two taps of one verb at the same clock value are two gestures: the pass
// that served the first does not clear the second (codex#3).
func TestRequestWatchmanOwnerMergeCheck_SameNowUniqueToken(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	stamped(t, d, it, taskCard)
	ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, "check", at(5))
	require.NoError(t, err)
	require.True(t, ok)
	it = releaseLease(t, d, at(5))
	served := it.OwnerMergeAsk
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "check", at(5))
	require.NoError(t, err)
	require.True(t, ok)
	second := readItem(t, d, it.ID).OwnerMergeAsk
	isToken(t, second, "check", at(5))
	assert.NotEqual(t, served, second)
	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, at(6), served)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, second, readItem(t, d, it.ID).OwnerMergeAsk)
}

// A garbled card does not stop the not-landed write: the result is recorded
// on a fresh card and the served gesture cleared.
func TestNoteWatchmanOwnerMergeNotLanded_GarbledCard(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	stamped(t, d, it, taskCard)
	ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, "check", at(5))
	require.NoError(t, err)
	require.True(t, ok)
	_, err = d.Exec(`UPDATE watchman_items SET owner_merge_card = '{not json' WHERE id = ?`, it.ID)
	require.NoError(t, err)
	it = releaseLease(t, d, at(5))
	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, at(6), it.OwnerMergeAsk)
	require.NoError(t, err)
	require.True(t, ok)
	got := readItem(t, d, it.ID)
	require.NotNil(t, got.OwnerMergeCard)
	assert.Equal(t, wmTime(at(6)), got.OwnerMergeCard.NotLandedAt)
	assert.Equal(t, -1, got.OwnerMergeCard.PR, "pr unknown until the next stamp")
	assert.Equal(t, none, got.OwnerMergeAsk)
	// The item may be a PR: settle stays refused until the facts are back.
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "settle", at(7))
	require.NoError(t, err)
	assert.False(t, ok)
}

// Settle on a garbled card is refused, not an SQL error.
func TestRequestWatchmanOwnerMergeCheck_SettleGarbledCard(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	stamped(t, d, it, taskCard)
	_, err := d.Exec(`UPDATE watchman_items SET owner_merge_card = '{not json' WHERE id = ?`, it.ID)
	require.NoError(t, err)
	ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, "settle", at(5))
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, none, readItem(t, d, it.ID).OwnerMergeAsk)
}

// A stored card that is JSON but does not decode (a wrongly typed field)
// loses its not_landed_at with the rewrite: only a card read whole carries it
// forward (codex#2).
func TestNoteWatchmanOwnerMerge_UndecodableCardDropsNotLanded(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	stamped(t, d, it, taskCard)
	_, err := d.Exec(`UPDATE watchman_items SET owner_merge_card = '{"pr":"seven","not_landed_at":"2026-12-09T10:05:00Z"}' WHERE id = ?`, it.ID)
	require.NoError(t, err)
	it = releaseLease(t, d, at(10))
	_, ok, err := d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, taskCard, none, at(20), at(10))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, taskCard, *readItem(t, d, it.ID).OwnerMergeCard)
}

// ownerMergeCols is the item's four owner-merge columns, NULLs included.
func ownerMergeCols(t *testing.T, d *DB, id int64) (set int) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT (owner_merge_since IS NOT NULL) + (owner_merge_card IS NOT NULL) +
		(owner_merge_ask IS NOT NULL) + (owner_merge_ask_at IS NOT NULL) FROM watchman_items WHERE id = ?`, id).Scan(&set))
	return set
}

// Every lease-holding write that sets not_before makes the item due now when
// the owner's gesture came during the pass, and defers it as asked when the
// stored gesture is the one the pass read. The writers that take the item off
// the gate drop the marker, the card and the gesture in the same write; the
// ones of a pass that judged nothing (release, requeue) keep them.
func TestWatchmanItemWriters_OwnerMergeGesture(t *testing.T) {
	later := at(40)
	writers := []struct {
		name   string
		clears bool
		write  func(d *DB, it *WatchmanItem, served OwnerMergeAsk, now time.Time) (bool, error)
	}{
		{"defer", true, func(d *DB, it *WatchmanItem, served OwnerMergeAsk, now time.Time) (bool, error) {
			return d.DeferWatchmanItem(it.ID, *it.LeaseUntil, later, 0, false, false, served, now)
		}},
		{"wait fix", true, func(d *DB, it *WatchmanItem, served OwnerMergeAsk, now time.Time) (bool, error) {
			return d.WaitFixWatchmanItem(it.ID, *it.LeaseUntil, later, "conflict", "h1", now, served, now)
		}},
		{"note fix, then rewait", true, func(d *DB, it *WatchmanItem, served OwnerMergeAsk, now time.Time) (bool, error) {
			// The note drops the card, not the gesture: the wait reads it.
			if ok, err := d.NoteFixRequestWatchmanItem(it.ID, *it.LeaseUntil, "conflict", "h1", now); err != nil || !ok {
				return ok, err
			}
			if ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, "check", now); err != nil || ok {
				return !ok, err
			}
			return d.RewaitFixWatchmanItem(it.ID, *it.LeaseUntil, later, "", served, now)
		}},
		{"defer fix start", true, func(d *DB, it *WatchmanItem, served OwnerMergeAsk, now time.Time) (bool, error) {
			return d.DeferFixStartWatchmanItem(it.ID, *it.LeaseUntil, later, "conflict", now, served, now)
		}},
		{"release", false, func(d *DB, it *WatchmanItem, served OwnerMergeAsk, now time.Time) (bool, error) {
			return d.ReleaseWatchmanItem(it.ID, *it.LeaseUntil, 0, later, served, now)
		}},
		{"requeue", false, func(d *DB, it *WatchmanItem, served OwnerMergeAsk, now time.Time) (bool, error) {
			return d.RequeueWatchmanItem(it.ID, *it.LeaseUntil, later, "gh failed", 0, served, now)
		}},
	}
	for _, w := range writers {
		for _, during := range []bool{true, false} {
			name := w.name + "/gesture served"
			if during {
				name = w.name + "/gesture during the pass"
			}
			t.Run(name, func(t *testing.T) {
				d := openTestDB(t)
				_, it := leasedMergeItem(t, d)
				stamped(t, d, it, taskCard)
				ask := func(m int) {
					ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, "check", at(m))
					require.NoError(t, err)
					require.True(t, ok)
				}
				ask(1)
				pass := releaseLease(t, d, at(10))
				want := later
				if during {
					ask(11) // the same verb again: another token
					want = at(12)
				}
				ok, err := w.write(d, pass, pass.OwnerMergeAsk, at(12))
				require.NoError(t, err)
				require.True(t, ok)
				got := readItem(t, d, it.ID)
				require.NotNil(t, got.NotBefore)
				assert.True(t, want.Equal(*got.NotBefore), "not_before = %v, want %v", got.NotBefore, want)
				set := 4
				if w.clears {
					set = 0
				}
				assert.Equal(t, set, ownerMergeCols(t, d, it.ID), "owner-merge columns set")
			})
		}
	}
}

// Every write that ends an item drops the four columns with it: no card and
// no gesture outlive the item.
func TestWatchmanItemEnds_DropOwnerMerge(t *testing.T) {
	ctx := context.Background()
	inTx := func(f func(d *DB, tx *sql.Tx, it *WatchmanItem) error) func(*DB, *WatchmanItem) error {
		return func(d *DB, it *WatchmanItem) error {
			return d.WithTx(func(tx *sql.Tx) error { return f(d, tx, it) })
		}
	}
	for name, end := range map[string]func(*DB, *WatchmanItem) error{
		"finish": inTx(func(d *DB, tx *sql.Tx, it *WatchmanItem) error {
			_, err := d.FinishWatchmanItemTx(tx, it.ID, *it.LeaseUntil, WatchmanOutcome{Outcome: "merged", DecidedAt: at(12)})
			return err
		}),
		"supersede": inTx(func(_ *DB, tx *sql.Tx, it *WatchmanItem) error {
			return supersedeWatchmanItemTx(ctx, tx, it.ID, at(12))
		}),
		"settle merged": inTx(func(_ *DB, tx *sql.Tx, it *WatchmanItem) error {
			_, err := SettleWatchmanMergedTx(ctx, tx, it.ID, "PR #7 into main", "", at(60))
			return err
		}),
		"settle closed": inTx(func(_ *DB, tx *sql.Tx, it *WatchmanItem) error {
			_, err := SettleWatchmanMergeClosedTx(ctx, tx, it.ID, at(60))
			return err
		}),
		"park open": func(d *DB, it *WatchmanItem) error {
			res, err := d.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id)
				VALUES ('Billing', 'custom', 'project', '2026-12-09', '2026-12-09', 'chat', ?)`, it.WorkbenchID)
			if err != nil {
				return err
			}
			target, _ := res.LastInsertId()
			if err := d.UpsertWatchmanArming(WatchmanArming{Scope: "target", RefID: target, ArmedAt: at(0), ArmedBy: "cli"}); err != nil {
				return err
			}
			_, err = d.ParkWatchmanItemOpen(ctx, it.ID, target, "gave up", at(12))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			_, it := leasedMergeItem(t, d)
			stamped(t, d, it, taskCard)
			ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, "check", at(1))
			require.NoError(t, err)
			require.True(t, ok)
			pass := releaseLease(t, d, at(10))
			require.NoError(t, end(d, pass))
			assert.Equal(t, "done", readItem(t, d, it.ID).State)
			assert.Zero(t, ownerMergeCols(t, d, it.ID), "owner-merge columns set")
		})
	}
}

// The gate's stamp answers the gesture the pass read (a settle it refused):
// cleared, not served again; one made during the pass stays.
func TestNoteWatchmanOwnerMerge_ClearsServedAsk(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	stamped(t, d, it, taskCard)
	ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, "check", at(1))
	require.NoError(t, err)
	require.True(t, ok)
	pass := releaseLease(t, d, at(10))
	_, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *pass.LeaseUntil, taskCard, pass.OwnerMergeAsk, at(20), at(10))
	require.NoError(t, err)
	require.True(t, ok)
	got := readItem(t, d, it.ID)
	assert.Equal(t, none, got.OwnerMergeAsk)
	assert.True(t, at(20).Equal(*got.NotBefore))
}

func TestDeferWatchmanItem_FreshGivesEveryAttemptBack(t *testing.T) {
	for fresh, want := range map[bool]int{false: 1, true: 0} {
		d := openTestDB(t)
		_, it := leasedMergeItem(t, d)
		_, err := d.Exec(`UPDATE watchman_items SET attempts = 2 WHERE id = ?`, it.ID)
		require.NoError(t, err)
		ok, err := d.DeferWatchmanItem(it.ID, *it.LeaseUntil, at(5), 0, false, fresh, none, at(1))
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, want, readItem(t, d, it.ID).Attempts, "fresh %v", fresh)
	}
}

// The reason "the owner wrote" stands for as long as the item's approval: a write
// after which the item goes on leaves it, alone, on a card nobody is shown; the
// merge call and the next card settle it.
func TestWatchmanItemWriters_KeepTheReasonHeWrote(t *testing.T) {
	later := at(40)
	kept := &OwnerMergeCard{Reason: OwnerMergeWrote}
	for name, tc := range map[string]struct {
		write func(d *DB, it *WatchmanItem) (bool, error)
		want  *OwnerMergeCard
	}{
		"defer": {func(d *DB, it *WatchmanItem) (bool, error) {
			return d.DeferWatchmanItem(it.ID, *it.LeaseUntil, later, 0, false, false, none, at(11))
		}, kept},
		"wait fix": {func(d *DB, it *WatchmanItem) (bool, error) {
			return d.WaitFixWatchmanItem(it.ID, *it.LeaseUntil, later, "conflict", "h1", at(11), none, at(11))
		}, kept},
		"note fix": {func(d *DB, it *WatchmanItem) (bool, error) {
			return d.NoteFixRequestWatchmanItem(it.ID, *it.LeaseUntil, "conflict", "h1", at(11))
		}, kept},
		"rewait": {func(d *DB, it *WatchmanItem) (bool, error) {
			return d.RewaitFixWatchmanItem(it.ID, *it.LeaseUntil, later, "", none, at(11))
		}, kept},
		"defer fix start": {func(d *DB, it *WatchmanItem) (bool, error) {
			return d.DeferFixStartWatchmanItem(it.ID, *it.LeaseUntil, later, "conflict", at(11), none, at(11))
		}, kept},
		"merge call": {func(d *DB, it *WatchmanItem) (bool, error) {
			mark, err := d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, "mark", []string{"all", "umbrella", "off"})
			return mark != MergeCallRefused, err
		}, nil},
	} {
		for _, reason := range []string{OwnerMergeWrote, ""} {
			t.Run(name+"/"+reason, func(t *testing.T) {
				d := openTestDB(t)
				_, it := leasedMergeItem(t, d)
				card := taskCard
				card.Reason = reason
				stamped(t, d, it, card)
				pass := releaseLease(t, d, at(10))
				ok, err := tc.write(d, pass)
				require.NoError(t, err)
				require.True(t, ok)
				got := readItem(t, d, it.ID)
				assert.Nil(t, got.OwnerMergeSince, "off the gate")
				if reason == "" {
					assert.Nil(t, got.OwnerMergeCard)
				} else {
					assert.Equal(t, tc.want, got.OwnerMergeCard)
				}
			})
		}
	}
}
