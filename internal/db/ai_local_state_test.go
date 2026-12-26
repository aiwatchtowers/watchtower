package db

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var localStateNow = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)

// localStateKinds returns the kinds stored for one item, sorted.
func localStateKinds(t *testing.T, d *DB, tag, item string) []string {
	t.Helper()
	rows, err := d.Query(`SELECT kind FROM ai_local_state WHERE tag = ? AND item = ? ORDER BY kind`, tag, item)
	require.NoError(t, err)
	defer rows.Close()
	kinds := []string{}
	for rows.Next() {
		var k string
		require.NoError(t, rows.Scan(&k))
		kinds = append(kinds, k)
	}
	require.NoError(t, rows.Err())
	return kinds
}

func skipLocalItem(t *testing.T, d *DB, tag, item string, at time.Time) {
	t.Helper()
	for range localFailureLimit {
		_, _, err := d.RecordLocalFailure(tag, item, at)
		require.NoError(t, err)
	}
}

func TestLocalFailing_ListsOneTagsFailingItems(t *testing.T) {
	d := openTestDB(t)
	for _, item := range []string{"b", "a"} {
		_, _, err := d.RecordLocalFailure("digest.channel", item, localStateNow)
		require.NoError(t, err)
	}
	_, _, err := d.RecordLocalFailure("other", "c", localStateNow)
	require.NoError(t, err)
	skipLocalItem(t, d, "digest.channel", "skipped", localStateNow)
	require.NoError(t, d.MarkLocalWaiting("digest.channel", "", localStateNow))
	items, err := d.LocalFailing("digest.channel")
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, items)
}

func TestLocalState_WaitingByTag(t *testing.T) {
	d := openTestDB(t)
	require.NoError(t, d.MarkLocalWaiting("meeting.recap", "1", localStateNow))
	require.NoError(t, d.MarkLocalWaiting("meeting.recap", "2", localStateNow.Add(-time.Hour)))
	require.NoError(t, d.MarkLocalWaiting("briefing.daily", "", localStateNow))
	skipLocalItem(t, d, "ideas.consolidate", "7", localStateNow)
	got, err := d.LocalWaitingByTag()
	require.NoError(t, err)
	assert.Equal(t, map[string]LocalWaitingTag{
		"meeting.recap": {Rows: 2, Since: localStateNow.Add(-time.Hour)}, "briefing.daily": {Rows: 1, Since: localStateNow},
	}, got)
}

// The last call of a tag decides, whichever of its items waits longest.
func TestLocalState_TheLastReasonOfATag(t *testing.T) {
	d := openTestDB(t)
	last := func() LocalWaitingTag {
		got, err := d.LocalWaitingByTag()
		require.NoError(t, err)
		return got["meeting.recap"]
	}
	require.NoError(t, d.NoteLocalWait("meeting.recap", "1", "busy", localStateNow))
	assert.Empty(t, last(), "nothing waits, so there is nothing to note")

	require.NoError(t, d.MarkLocalWaiting("meeting.recap", "1", localStateNow.Add(-time.Hour)))
	require.NoError(t, d.MarkLocalWaiting("meeting.recap", "2", localStateNow))
	assert.Equal(t, LocalWaitingTag{Rows: 2, Since: localStateNow.Add(-time.Hour)}, last())

	require.NoError(t, d.NoteLocalWait("meeting.recap", "2", "busy", localStateNow))
	at := localStateNow.Add(time.Millisecond)
	require.NoError(t, d.NoteLocalWait("meeting.recap", "1", "model_not_loaded", at))
	want := LocalWaitingTag{Rows: 2, Since: localStateNow.Add(-time.Hour), Reason: "model_not_loaded", ReasonAt: at}
	assert.Equal(t, want, last())

	require.NoError(t, d.MarkLocalWaiting("meeting.recap", "1", localStateNow))
	require.NoError(t, d.MarkLocalWaiting("meeting.recap", "3", localStateNow))
	want.Rows = 3
	assert.Equal(t, want, last(), "an item that was not tried says nothing")

	require.NoError(t, d.ClearLocalState("meeting.recap", "1"))
	assert.Equal(t, "busy", last().Reason)
}

func TestLocalState_ForgetReason(t *testing.T) {
	d := openTestDB(t)
	for tag, reason := range map[string]string{"digest.channel": "gone", "briefing.daily": "gone", "meeting.recap": "busy", "later": "gone"} {
		require.NoError(t, d.MarkLocalWaiting(tag, "", localStateNow))
		at := localStateNow
		if tag == "later" {
			at = at.Add(time.Second)
		}
		require.NoError(t, d.NoteLocalWait(tag, "", reason, at))
	}
	require.NoError(t, d.ForgetLocalReason("gone", localStateNow))
	got, err := d.LocalWaitingByTag()
	require.NoError(t, err)
	reasons := map[string]string{}
	for tag, w := range got {
		reasons[tag] = w.Reason
		assert.Equal(t, localStateNow, w.Since, "it still waits")
	}
	assert.Equal(t, map[string]string{"digest.channel": "", "briefing.daily": "", "meeting.recap": "busy", "later": "gone"}, reasons)

	// With nothing to forget it does not write: a handle that cannot would fail.
	require.NoError(t, d.SetReadOnly())
	require.Error(t, d.ForgetLocalReason("gone", localStateNow.Add(time.Minute)))
	require.NoError(t, d.ForgetLocalReason("gone", localStateNow))
}

func TestLocalState_ThirdFailureSkipsAndFourthChangesNothing(t *testing.T) {
	d := openTestDB(t)
	for want := 1; want <= 2; want++ {
		attempts, skipped, err := d.RecordLocalFailure("memory.extract", "a", localStateNow)
		require.NoError(t, err)
		assert.Equal(t, want, attempts)
		assert.False(t, skipped)
		isSkipped, err := d.IsLocalSkipped("memory.extract", "a")
		require.NoError(t, err)
		assert.False(t, isSkipped)
	}
	assert.Equal(t, []string{"failing"}, localStateKinds(t, d, "memory.extract", "a"))

	// Work given up on no longer waits; other waiting work does.
	require.NoError(t, d.MarkLocalWaiting("memory.extract", "a", localStateNow.Add(-time.Hour)))
	require.NoError(t, d.MarkLocalWaiting("memory.extract", "other", localStateNow))
	third := localStateNow.Add(time.Hour)
	attempts, skipped, err := d.RecordLocalFailure("memory.extract", "a", third)
	require.NoError(t, err)
	assert.Equal(t, 3, attempts)
	assert.True(t, skipped)
	isSkipped, err := d.IsLocalSkipped("memory.extract", "a")
	require.NoError(t, err)
	assert.True(t, isSkipped)
	assert.Equal(t, []string{"skipped"}, localStateKinds(t, d, "memory.extract", "a"))
	waiting, err := d.LocalWaitingByTag()
	require.NoError(t, err)
	assert.Equal(t, map[string]LocalWaitingTag{"memory.extract": {Rows: 1, Since: localStateNow}}, waiting)

	attempts, skipped, err = d.RecordLocalFailure("memory.extract", "a", third.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, 3, attempts)
	assert.True(t, skipped)
	assert.Equal(t, []string{"skipped"}, localStateKinds(t, d, "memory.extract", "a"))
	var at string
	require.NoError(t, d.QueryRow(`SELECT at FROM ai_local_state WHERE kind = 'skipped'`).Scan(&at))
	assert.Equal(t, "2026-03-10T13:00:00Z", at, "the time of the skip stays")

	// Another item, and the same item under another tag, count on their own.
	for _, k := range [][2]string{{"memory.extract", "b"}, {"digest.channel", "a"}} {
		attempts, skipped, err = d.RecordLocalFailure(k[0], k[1], localStateNow)
		require.NoError(t, err)
		assert.Equal(t, 1, attempts)
		assert.False(t, skipped)
	}
}

func TestLocalState_ClearRemovesWaitingAndFailingOnly(t *testing.T) {
	d := openTestDB(t)
	for _, item := range []string{"a", "b"} {
		require.NoError(t, d.MarkLocalWaiting("digest.channel", item, localStateNow))
		_, _, err := d.RecordLocalFailure("digest.channel", item, localStateNow)
		require.NoError(t, err)
	}
	require.NoError(t, d.ClearLocalState("digest.channel", "a"))
	assert.Empty(t, localStateKinds(t, d, "digest.channel", "a"))
	assert.Equal(t, []string{"failing", "waiting"}, localStateKinds(t, d, "digest.channel", "b"))

	attempts, _, err := d.RecordLocalFailure("digest.channel", "a", localStateNow)
	require.NoError(t, err)
	assert.Equal(t, 1, attempts, "a success starts the count over")

	skipLocalItem(t, d, "digest.channel", "c", localStateNow)
	require.NoError(t, d.ClearLocalState("digest.channel", "c"))
	assert.Equal(t, []string{"skipped"}, localStateKinds(t, d, "digest.channel", "c"))
}

func TestLocalState_SkippedItemNeverWaits(t *testing.T) {
	d := openTestDB(t)
	skipLocalItem(t, d, "digest.channel", "a", localStateNow)
	require.NoError(t, d.MarkLocalWaiting("digest.channel", "a", localStateNow))
	assert.Equal(t, []string{"skipped"}, localStateKinds(t, d, "digest.channel", "a"))

	// The tag's other items, the tag itself and the same item of another tag
	// still wait.
	for _, k := range [][2]string{{"digest.channel", "b"}, {"digest.channel", ""}, {"memory.extract", "a"}} {
		require.NoError(t, d.MarkLocalWaiting(k[0], k[1], localStateNow))
		assert.Equal(t, []string{"waiting"}, localStateKinds(t, d, k[0], k[1]))
	}
}

func TestLocalState_EarliestWaitingTimeWins(t *testing.T) {
	d := openTestDB(t)
	waiting, err := d.LocalWaitingByTag()
	require.NoError(t, err)
	assert.Empty(t, waiting)

	// A failing item is not waiting work.
	_, _, err = d.RecordLocalFailure("digest.channel", "x", localStateNow.Add(-24*time.Hour))
	require.NoError(t, err)
	waiting, err = d.LocalWaitingByTag()
	require.NoError(t, err)
	assert.Empty(t, waiting)

	// The zone of the caller's time does not matter.
	east := time.FixedZone("east", 3*3600)
	require.NoError(t, d.MarkLocalWaiting("meeting.recap", "1", localStateNow.In(east)))
	require.NoError(t, d.MarkLocalWaiting("meeting.recap", "1", localStateNow.Add(time.Hour)))
	require.NoError(t, d.MarkLocalWaiting("meeting.recap", "2", localStateNow.Add(time.Hour)))
	require.NoError(t, d.MarkLocalWaiting("digest.channel", "", localStateNow.Add(-time.Hour)))

	rows, err := d.LocalWaiting("meeting.recap")
	require.NoError(t, err)
	assert.Equal(t, []LocalStateRow{
		{Tag: "meeting.recap", Item: "1", At: localStateNow},
		{Tag: "meeting.recap", Item: "2", At: localStateNow.Add(time.Hour)},
	}, rows)

	waiting, err = d.LocalWaitingByTag()
	require.NoError(t, err)
	assert.Equal(t, map[string]LocalWaitingTag{
		"meeting.recap":  {Rows: 2, Since: localStateNow},
		"digest.channel": {Rows: 1, Since: localStateNow.Add(-time.Hour)},
	}, waiting)

	require.NoError(t, d.MarkLocalWaiting("meeting.recap", "2", localStateNow.Add(-2*time.Hour)))
	waiting, err = d.LocalWaitingByTag()
	require.NoError(t, err)
	assert.Equal(t, localStateNow.Add(-2*time.Hour), waiting["meeting.recap"].Since, "an earlier time replaces a later one")
}

// The daemon and a CLI command may fail on one item at the same time.
func TestLocalState_ConcurrentFailuresSkipOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	var handles []*DB
	for range 2 {
		d, err := Open(path)
		require.NoError(t, err)
		t.Cleanup(func() { _ = d.Close() })
		handles = append(handles, d)
	}
	const callsPerHandle = 4
	start := make(chan struct{})
	errs := make(chan error, callsPerHandle*len(handles))
	for _, d := range handles {
		for range callsPerHandle {
			go func() {
				<-start
				_, _, err := d.RecordLocalFailure("digest.channel", "a", localStateNow)
				errs <- err
			}()
		}
	}
	close(start)
	for range cap(errs) {
		assert.NoError(t, <-errs)
	}

	assert.Equal(t, []string{"skipped"}, localStateKinds(t, handles[0], "digest.channel", "a"))
	var attempts int
	require.NoError(t, handles[1].QueryRow(`SELECT attempts FROM ai_local_state`).Scan(&attempts))
	assert.Equal(t, 3, attempts)
}

func TestLocalState_PruneAndCountSkipped(t *testing.T) {
	d := openTestDB(t)
	day := 24 * time.Hour
	old := localStateNow.Add(-31 * day)
	skipLocalItem(t, d, "digest.channel", "31d", old)
	skipLocalItem(t, d, "digest.channel", "29d", localStateNow.Add(-29*day))
	skipLocalItem(t, d, "digest.channel", "1d", localStateNow.Add(-day))
	require.NoError(t, d.MarkLocalWaiting("digest.channel", "waiting", old))
	_, _, err := d.RecordLocalFailure("digest.channel", "failing 31d", old)
	require.NoError(t, err)
	// Its last failure counts, not its first.
	for _, age := range []time.Duration{31 * day, 29 * day} {
		_, _, err = d.RecordLocalFailure("digest.channel", "failing 29d", localStateNow.Add(-age))
		require.NoError(t, err)
	}

	n, err := d.CountLocalSkipped(localStateNow.Add(-7 * day))
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	require.NoError(t, d.PruneLocalState(localStateNow.Add(-30*day)))
	assert.Empty(t, localStateKinds(t, d, "digest.channel", "31d"))
	assert.Equal(t, []string{"skipped"}, localStateKinds(t, d, "digest.channel", "29d"))
	assert.Equal(t, []string{"waiting"}, localStateKinds(t, d, "digest.channel", "waiting"))
	assert.Empty(t, localStateKinds(t, d, "digest.channel", "failing 31d"))
	assert.Equal(t, []string{"failing"}, localStateKinds(t, d, "digest.channel", "failing 29d"))
	n, err = d.CountLocalSkipped(old)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
}

func TestLocalState_KindIsChecked(t *testing.T) {
	d := openTestDB(t)
	_, err := d.Exec(`INSERT INTO ai_local_state (kind, tag, item, at) VALUES ('other', 't', 'i', '')`)
	assert.ErrorContains(t, err, "CHECK constraint failed")
}
