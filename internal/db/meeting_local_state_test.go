package db

import (
	"strconv"
	"testing"
	"time"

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
	require.NoError(t, d.SkipTranscript("meeting.chapters", id, TranscriptTooLong, localStateNow))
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

func TestLocalState_SkipTranscriptKeepsTheReason(t *testing.T) {
	d := openTestDB(t)
	id, item := recordingWithLocalState(t, d)
	for _, why := range []int{TranscriptFailed, TranscriptTooLong} {
		require.NoError(t, d.SkipTranscript("meeting.recap", id, why, localStateNow))
		assert.Equal(t, []string{"skipped"}, localStateKinds(t, d, "meeting.recap", item))
		var attempts int
		require.NoError(t, d.QueryRow(`SELECT attempts FROM ai_local_state WHERE tag = 'meeting.recap'`).Scan(&attempts))
		assert.Equal(t, why, attempts)
	}
	waits, err := d.MarkTranscriptWaiting("meeting.recap", id, localStateNow)
	require.NoError(t, err)
	assert.False(t, waits, "given up on: nothing waits")
}

func TestLocalState_APrivateOrGoneRecordingGetsNoRow(t *testing.T) {
	d := openTestDB(t)
	id, err := d.InsertMeetingTranscript(MeetingTranscript{Title: "Sync", TranscriptText: "text", Private: true})
	require.NoError(t, err)
	for _, id := range []int64{id, id + 1} {
		waits, err := d.MarkTranscriptWaiting("meeting.recap", id, localStateNow)
		require.NoError(t, err)
		assert.False(t, waits)
		require.NoError(t, d.SkipTranscript("meeting.recap", id, TranscriptFailed, localStateNow))
	}
	var rows int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM ai_local_state`).Scan(&rows))
	assert.Zero(t, rows)
}

func TestLocalState_WaitingTranscriptsOrder(t *testing.T) {
	d := openTestDB(t)
	at := func(minutes int) time.Time { return localStateNow.Add(time.Duration(minutes) * time.Minute) }
	for id := int64(1); id <= 3; id++ {
		_, err := d.InsertMeetingTranscript(MeetingTranscript{Title: "Sync", TranscriptText: "text"})
		require.NoError(t, err)
		for _, tag := range []string{"meeting.chapters", "meeting.recap"} {
			_, err := d.MarkTranscriptWaiting(tag, id, at(-int(id)))
			require.NoError(t, err)
		}
	}
	require.NoError(t, d.MarkLocalWaiting("digest.channel", "1", at(-9)))
	order := func() (out []string) {
		rows, err := d.WaitingTranscripts()
		require.NoError(t, err)
		for _, r := range rows {
			out = append(out, r.Tag+" "+r.Item)
		}
		return out
	}
	assert.Equal(t, []string{"meeting.recap 3", "meeting.recap 2", "meeting.recap 1",
		"meeting.chapters 3", "meeting.chapters 2", "meeting.chapters 1"}, order())

	require.NoError(t, d.TranscriptTried("meeting.recap", 3, at(1)))
	require.NoError(t, d.TranscriptTimedOut("meeting.chapters", 3, at(2)))
	require.NoError(t, d.TranscriptTried("meeting.recap", 2, at(3)))
	assert.Equal(t, []string{"meeting.recap 1", "meeting.chapters 2", "meeting.chapters 1",
		"meeting.recap 3", "meeting.chapters 3", "meeting.recap 2"}, order(), "the last tried goes last")
	require.NoError(t, d.TranscriptTried("meeting.recap", 3, at(4)))
	assert.Equal(t, "meeting.recap 3", order()[5])
}

func TestLocalState_OnlyTimeoutsOfWaitingTranscriptsCount(t *testing.T) {
	d := openTestDB(t)
	id, err := d.InsertMeetingTranscript(MeetingTranscript{Title: "Sync", TranscriptText: "text"})
	require.NoError(t, err)
	item := strconv.FormatInt(id, 10)
	require.NoError(t, d.TranscriptTried("meeting.recap", id, localStateNow))
	require.NoError(t, d.TranscriptTimedOut("meeting.recap", id, localStateNow))
	assert.Empty(t, localStateKinds(t, d, "meeting.recap", item), "nothing waits")

	_, err = d.MarkTranscriptWaiting("meeting.recap", id, localStateNow)
	require.NoError(t, err)
	localTry := func() time.Time {
		rows, err := d.WaitingTranscripts()
		require.NoError(t, err)
		require.Len(t, rows, 1)
		return rows[0].LocalTry
	}
	assert.Zero(t, localTry())
	require.NoError(t, d.TranscriptTimedOut("meeting.recap", id, localStateNow))
	assert.Zero(t, localTry(), "a counted timeout is the cloud model's")
	for range localFailureLimit + 1 {
		require.NoError(t, d.TranscriptTried("meeting.recap", id, localStateNow))
		assert.Equal(t, localStateNow, localTry())
	}
	for range localFailureLimit {
		assert.Contains(t, localStateKinds(t, d, "meeting.recap", item), "waiting")
		require.NoError(t, d.TranscriptTimedOut("meeting.recap", id, localStateNow))
	}
	assert.Equal(t, []string{"skipped"}, localStateKinds(t, d, "meeting.recap", item))
	var attempts int
	require.NoError(t, d.QueryRow(`SELECT attempts FROM ai_local_state`).Scan(&attempts))
	assert.Equal(t, TranscriptNoAnswer, attempts)
}

func TestLocalState_MarkTranscriptWaitingKeepsTheEarliestTime(t *testing.T) {
	d := openTestDB(t)
	id, err := d.InsertMeetingTranscript(MeetingTranscript{Title: "Sync", TranscriptText: "text"})
	require.NoError(t, err)
	for _, at := range []time.Time{localStateNow, localStateNow.Add(time.Hour)} {
		waits, err := d.MarkTranscriptWaiting("meeting.recap", id, at)
		require.NoError(t, err)
		assert.True(t, waits)
	}
	rows, err := d.LocalWaiting("meeting.recap")
	require.NoError(t, err)
	assert.Equal(t, []LocalStateRow{{Tag: "meeting.recap", Item: strconv.FormatInt(id, 10), At: localStateNow}}, rows)
	waits, err := d.IsTranscriptWaiting("meeting.recap", id)
	require.NoError(t, err)
	assert.True(t, waits)
}
