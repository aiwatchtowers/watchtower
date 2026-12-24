package db

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingWithLocalState is a recording whose recap waits (and failed twice)
// and whose chapters were given up on.
func recordingWithLocalState(t *testing.T, d *DB) (id int64, item string) {
	t.Helper()
	id, err := d.InsertMeetingTranscript(MeetingTranscript{Title: "Sync", TranscriptText: "text"})
	require.NoError(t, err)
	item = strconv.FormatInt(id, 10)
	require.NoError(t, d.MarkLocalWaiting("meeting.recap", item, localStateNow))
	for range localFailureLimit - 1 {
		_, _, err := d.RecordLocalFailure("meeting.recap", item, localStateNow)
		require.NoError(t, err)
	}
	require.NoError(t, d.SkipLocalItem("meeting.chapters", item, localStateNow))
	return id, item
}

func TestLocalState_GoesWithADeletedRecording(t *testing.T) {
	d := openTestDB(t)
	id, item := recordingWithLocalState(t, d)
	_, other := recordingWithLocalState(t, d)

	tx, err := d.Begin()
	require.NoError(t, err)
	found, _, _, err := DeleteMeetingTranscriptTx(tx, id)
	require.NoError(t, err)
	require.True(t, found)
	require.NoError(t, tx.Commit())

	assert.Empty(t, localStateKinds(t, d, "meeting.recap", item))
	assert.Empty(t, localStateKinds(t, d, "meeting.chapters", item))
	assert.Equal(t, []string{"failing", "waiting"}, localStateKinds(t, d, "meeting.recap", other))
}

func TestLocalState_GoesWhenARecordingTurnsPrivate(t *testing.T) {
	d := openTestDB(t)
	id, item := recordingWithLocalState(t, d)

	found, err := d.SetMeetingTranscriptPrivate(id, false)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, []string{"failing", "waiting"}, localStateKinds(t, d, "meeting.recap", item), "it was not private")

	_, err = d.SetMeetingTranscriptPrivate(id, true)
	require.NoError(t, err)
	assert.Empty(t, localStateKinds(t, d, "meeting.recap", item))
	assert.Empty(t, localStateKinds(t, d, "meeting.chapters", item))
}

// An item that cannot fit is given up on at once. Its attempts stay 0, by
// which a screen tells it from one that failed localFailureLimit times.
func TestLocalState_SkipLocalItemIsFinalAtOnce(t *testing.T) {
	d := openTestDB(t)
	require.NoError(t, d.MarkLocalWaiting("t", "a", localStateNow))
	_, _, err := d.RecordLocalFailure("t", "a", localStateNow)
	require.NoError(t, err)

	require.NoError(t, d.SkipLocalItem("t", "a", localStateNow))
	assert.Equal(t, []string{"skipped"}, localStateKinds(t, d, "t", "a"))
	attempts, skipped, err := d.RecordLocalFailure("t", "a", localStateNow)
	require.NoError(t, err)
	assert.True(t, skipped)
	assert.Zero(t, attempts)

	skipLocalItem(t, d, "t", "b", localStateNow)
	require.NoError(t, d.SkipLocalItem("t", "b", localStateNow))
	attempts, _, err = d.RecordLocalFailure("t", "b", localStateNow)
	require.NoError(t, err)
	assert.Equal(t, localFailureLimit, attempts, "an item given up on earlier stays as it is")
}
