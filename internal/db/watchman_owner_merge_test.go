package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The owner-merge columns' writers (#2730, spec §3): the leased merge pass
// stamps and clears the marker, the owner's gesture only asks.

var ownerMergeNow = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

// leasedMergeItem queues a merge item on a fresh bench and leases it at
// ownerMergeNow; it returns the bench and the leased item.
func leasedMergeItem(t *testing.T, d *DB) (int64, *WatchmanItem) {
	t.Helper()
	wb := newTestWorkbench(t, d)
	queueMergeItem(t, d, WatchmanItem{WorkbenchID: wb, RefKind: "round", RefID: wb, Question: "feature/billing", CreatedAt: ownerMergeNow})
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

func TestNoteWatchmanMergeCall_LeaseLostVsRefused(t *testing.T) {
	d := openTestDB(t)
	wb, it := leasedMergeItem(t, d)
	mark := WatchmanMergeCallPrefix + "#7 at 2026-12-09T10:00:00Z"

	res, err := d.NoteWatchmanMergeCall(it.ID, it.LeaseUntil.Add(time.Second), mark, []string{"all"})
	require.NoError(t, err)
	assert.Equal(t, MergeCallLeaseLost, res)

	_, err = SetWatchmanProjectSetting(d, wb, "auto_merge", "off")
	require.NoError(t, err)
	res, err = d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, mark, []string{"all"})
	require.NoError(t, err)
	assert.Equal(t, MergeCallRefused, res)
	assert.Empty(t, readItem(t, d, it.ID).Error, "a refused call leaves the error column alone")

	_, err = SetWatchmanProjectSetting(d, wb, "auto_merge", "umbrella")
	require.NoError(t, err)
	res, err = d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, mark, []string{"all"})
	require.NoError(t, err)
	assert.Equal(t, MergeCallRefused, res, "umbrella does not allow a merge into main")
	res, err = d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, mark, []string{"umbrella", "all"})
	require.NoError(t, err)
	assert.Equal(t, MergeCallMarked, res, "a task into its umbrella")

	_, err = SetWatchmanProjectSetting(d, wb, "auto_merge", "")
	require.NoError(t, err)
	res, err = d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, mark, []string{"all"})
	require.NoError(t, err)
	assert.Equal(t, MergeCallMarked, res, "no row is all")
	assert.Equal(t, mark, readItem(t, d, it.ID).Error)
}

func TestNoteWatchmanMergeCall_UnknownValueRefused(t *testing.T) {
	d := openTestDB(t)
	wb, it := leasedMergeItem(t, d)
	putProjectSetting(t, d, wb, "auto_merge", "bogus", ownerMergeNow)
	for _, allowed := range [][]string{{"all"}, {"umbrella", "all"}, {"off", "umbrella", "all"}, nil} {
		res, err := d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, WatchmanMergeCallPrefix+"#7 at x", allowed)
		require.NoError(t, err)
		assert.Equal(t, MergeCallRefused, res, "%v", allowed)
	}
	assert.Empty(t, readItem(t, d, it.ID).Error)
}

// A call mark clears the owner-merge marker in the same write: the merge goes.
func TestNoteWatchmanMergeCall_ClearsMarker(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	_, ok, err := d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, OwnerMergeCard{PR: 7, Base: "main", Branch: "feature/billing", HasCI: true}, ownerMergeNow.Add(10*time.Minute))
	require.NoError(t, err)
	require.True(t, ok)
	it = releaseLease(t, d, ownerMergeNow.Add(10*time.Minute))
	res, err := d.NoteWatchmanMergeCall(it.ID, *it.LeaseUntil, WatchmanMergeCallPrefix+"#7 at x", []string{"all"})
	require.NoError(t, err)
	require.Equal(t, MergeCallMarked, res)
	got := readItem(t, d, it.ID)
	assert.Nil(t, got.OwnerMergeSince)
	assert.Nil(t, got.OwnerMergeCard)
}

func TestNoteWatchmanOwnerMerge_StoresCardFacts(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	card := OwnerMergeCard{PR: 42, Base: "main", Branch: "feature/billing", Title: "Billing", HasCI: false}
	until := ownerMergeNow.Add(10 * time.Minute)

	first, ok, err := d.NoteWatchmanOwnerMerge(it.ID, it.LeaseUntil.Add(time.Second), card, until)
	require.NoError(t, err)
	assert.False(t, ok, "a stale lease writes nothing")
	assert.False(t, first)

	first, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, card, until)
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, first)
	got := readItem(t, d, it.ID)
	require.NotNil(t, got.OwnerMergeSince)
	require.NotNil(t, got.OwnerMergeCard)
	assert.Equal(t, card, *got.OwnerMergeCard)
	assert.Equal(t, "queued", got.State, "deferred")
	assert.Equal(t, it.Attempts-1, got.Attempts, "no attempt spent")
	assert.Nil(t, got.LeaseUntil)
	require.NotNil(t, got.NotBefore)
	assert.Equal(t, until, *got.NotBefore)
	var raw string
	require.NoError(t, d.QueryRow(`SELECT owner_merge_card FROM watchman_items WHERE id = ?`, it.ID).Scan(&raw))
	assert.JSONEq(t, `{"pr":42,"base":"main","branch":"feature/billing","title":"Billing","has_ci":false}`, raw)

	since := *got.OwnerMergeSince
	it = releaseLease(t, d, until)
	card.Title = "Billing v2"
	first, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, card, until.Add(10*time.Minute))
	require.NoError(t, err)
	require.True(t, ok)
	assert.False(t, first, "the marker was already set")
	got = readItem(t, d, it.ID)
	assert.Equal(t, since, *got.OwnerMergeSince, "the marker keeps its first stamp")
	assert.Equal(t, "Billing v2", got.OwnerMergeCard.Title, "the card's facts are rewritten")

	it = releaseLease(t, d, until.Add(10*time.Minute))
	ok, err = d.ClearWatchmanOwnerMerge(it.ID, *it.LeaseUntil)
	require.NoError(t, err)
	require.True(t, ok)
	got = readItem(t, d, it.ID)
	assert.Nil(t, got.OwnerMergeSince)
	assert.Nil(t, got.OwnerMergeCard)
	assert.Equal(t, "deciding", got.State, "the clear records nothing else")
	ok, err = d.ClearWatchmanOwnerMerge(it.ID, it.LeaseUntil.Add(time.Second))
	require.NoError(t, err)
	assert.False(t, ok, "a stale lease")
}

func TestNoteWatchmanOwnerMerge_KeepsNotLandedAcrossPasses(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	card := OwnerMergeCard{Base: "feature/billing", Branch: "wt/42-x", Title: "Task", HasCI: true}
	until := ownerMergeNow.Add(10 * time.Minute)
	_, ok, err := d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, card, until)
	require.NoError(t, err)
	require.True(t, ok)

	it = releaseLease(t, d, until)
	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, until, "")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, wmTime(until), readItem(t, d, it.ID).OwnerMergeCard.NotLandedAt)

	// The next pass rewrites the facts without not_landed_at: it is kept.
	_, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, card, until.Add(10*time.Minute))
	require.NoError(t, err)
	require.True(t, ok)
	got := readItem(t, d, it.ID)
	assert.Equal(t, wmTime(until), got.OwnerMergeCard.NotLandedAt)
	assert.Equal(t, "wt/42-x", got.OwnerMergeCard.Branch)

	it = releaseLease(t, d, until.Add(10*time.Minute))
	ok, err = d.ClearWatchmanOwnerMerge(it.ID, *it.LeaseUntil)
	require.NoError(t, err)
	require.True(t, ok)
	_, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, card, until.Add(20*time.Minute))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Empty(t, readItem(t, d, it.ID).OwnerMergeCard.NotLandedAt, "dropped with the marker")
}

func TestRequestWatchmanOwnerMergeCheck_RefusedWithoutMarker(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	ok, err := d.RequestWatchmanOwnerMergeCheck(it.ID, "check")
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Empty(t, readItem(t, d, it.ID).OwnerMergeAsk)
	_, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "merge")
	require.Error(t, err, "ask is check or settle")

	// A marked item that left the queue (done) refuses too.
	_, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, OwnerMergeCard{PR: 7, Base: "main"}, ownerMergeNow)
	require.NoError(t, err)
	require.True(t, ok)
	_, err = d.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'merged' WHERE id = ?`, it.ID)
	require.NoError(t, err)
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "check")
	require.NoError(t, err)
	assert.False(t, ok)
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID+100, "check")
	require.NoError(t, err)
	assert.False(t, ok, "no such item")
}

func TestRequestWatchmanOwnerMergeCheck_RaceWithPass(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	card := OwnerMergeCard{Base: "feature/billing", Branch: "wt/42-x", Title: "Task", HasCI: true}
	_, ok, err := d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, card, ownerMergeNow.Add(10*time.Minute))
	require.NoError(t, err)
	require.True(t, ok)

	// The next pass holds the lease; the owner taps I merged it meanwhile.
	it = releaseLease(t, d, ownerMergeNow.Add(10*time.Minute))
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "check")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "check", readItem(t, d, it.ID).OwnerMergeAsk)

	// The pass read no ask: its not-landed write leaves the gesture.
	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, ownerMergeNow.Add(10*time.Minute), "")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "check", readItem(t, d, it.ID).OwnerMergeAsk)

	// The pass that served check clears it.
	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, ownerMergeNow.Add(10*time.Minute), "check")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Empty(t, readItem(t, d, it.ID).OwnerMergeAsk)

	// A gesture after the clear is stored again.
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "check")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "check", readItem(t, d, it.ID).OwnerMergeAsk)

	// A pass that served check while a settle came in leaves the settle.
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "settle")
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, ownerMergeNow.Add(10*time.Minute), "check")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "settle", readItem(t, d, it.ID).OwnerMergeAsk)

	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, it.LeaseUntil.Add(time.Second), ownerMergeNow, "settle")
	require.NoError(t, err)
	assert.False(t, ok, "a stale lease")
}

func TestRequestWatchmanOwnerMergeCheck_DuringPass(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	_, ok, err := d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, OwnerMergeCard{PR: 7, Base: "main", HasCI: true}, ownerMergeNow.Add(10*time.Minute))
	require.NoError(t, err)
	require.True(t, ok)
	it = releaseLease(t, d, ownerMergeNow.Add(10*time.Minute))
	require.Equal(t, "deciding", it.State)

	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "check")
	require.NoError(t, err)
	require.True(t, ok)
	gestureAt := readItem(t, d, it.ID).NotBefore
	require.NotNil(t, gestureAt)

	// The running pass defers the item again: the new gesture is not pushed back.
	_, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, OwnerMergeCard{PR: 7, Base: "main", HasCI: true}, ownerMergeNow.Add(20*time.Minute))
	require.NoError(t, err)
	require.True(t, ok)
	got := readItem(t, d, it.ID)
	assert.Equal(t, *gestureAt, *got.NotBefore)
	assert.Equal(t, "check", got.OwnerMergeAsk)
}

func TestRequestWatchmanOwnerMergeCheck_SettleOnlyFailedTask(t *testing.T) {
	d := openTestDB(t)
	_, it := leasedMergeItem(t, d)
	until := ownerMergeNow.Add(10 * time.Minute)

	// A PR never settles on the owner's word.
	_, ok, err := d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, OwnerMergeCard{PR: 7, Base: "main", HasCI: true}, until)
	require.NoError(t, err)
	require.True(t, ok)
	it = releaseLease(t, d, until)
	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, until, "")
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "settle")
	require.NoError(t, err)
	assert.False(t, ok, "pr 7")

	// A task before a check failed.
	ok, err = d.ClearWatchmanOwnerMerge(it.ID, *it.LeaseUntil)
	require.NoError(t, err)
	require.True(t, ok)
	_, ok, err = d.NoteWatchmanOwnerMerge(it.ID, *it.LeaseUntil, OwnerMergeCard{Base: "feature/billing", Branch: "wt/42-x"}, until.Add(10*time.Minute))
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "settle")
	require.NoError(t, err)
	assert.False(t, ok, "pr 0 without not_landed_at")
	assert.Empty(t, readItem(t, d, it.ID).OwnerMergeAsk)

	// A task whose check failed.
	it = releaseLease(t, d, until.Add(10*time.Minute))
	ok, err = d.NoteWatchmanOwnerMergeNotLanded(it.ID, *it.LeaseUntil, until.Add(10*time.Minute), "")
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = d.RequestWatchmanOwnerMergeCheck(it.ID, "settle")
	require.NoError(t, err)
	assert.True(t, ok, "pr 0 with not_landed_at")
	assert.Equal(t, "settle", readItem(t, d, it.ID).OwnerMergeAsk)
}
