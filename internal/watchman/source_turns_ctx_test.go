package watchman

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
)

// endingFeeds serves feeds and ends the run's ctx in the read of session at,
// which then fails with the ctx's error, as a transcript's read does.
func endingFeeds(ctx context.Context, end context.CancelFunc, feeds map[int64][]sessionfeed.Entry, at int64) func(db.RecentWorkbenchSession) ([]sessionfeed.Entry, error) {
	return func(s db.RecentWorkbenchSession) ([]sessionfeed.Entry, error) {
		if s.ID == at {
			end()
			return nil, ctx.Err()
		}
		return feeds[s.ID], nil
	}
}

// A run that ends in the read of the last backfill session has not read it:
// the cursor stays and the next run learns the session.
func TestTurnSource_RunEndedInTheBackfillKeepsTheCursor(t *testing.T) {
	d, wb := learnDB(t)
	older, newer := addSession(t, d, wb, "a1"), addSession(t, d, wb, "a2")
	feeds := map[int64][]sessionfeed.Entry{
		older: {entry("a1", sessionfeed.KindAgent, "Add a cache?", 0), entry("u1", sessionfeed.KindOwner, "no", 1)},
		newer: {entry("a2", sessionfeed.KindAgent, "Rename it?", 10), entry("u2", sessionfeed.KindOwner, "yes", 11)},
	}
	learn := func(ctx context.Context, src Source) error {
		_, err := Learn(ctx, d, wb, LearnOptions{Now: fixedNow, Sources: []Source{src}, BatchSize: 1, Labeler: &fakeLabeler{label: "scope"}})
		return err
	}
	ctx, end := context.WithCancel(context.Background())
	defer end()
	require.ErrorIs(t, learn(ctx, TurnSource(endingFeeds(ctx, end, feeds, older))), context.Canceled)
	require.Equal(t, 1, precedentCount(t, d, wb), "the newer session's batch is stored")
	cursor, err := d.WatchmanCursor(wb, "turn")
	require.NoError(t, err)
	hi, lo, done, has, _, err := parseTurnCursor(cursor)
	require.NoError(t, err)
	assert.True(t, has)
	assert.False(t, done, "the backfill is not over: %q", cursor)
	assert.Equal(t, newer, hi.sid)
	assert.Equal(t, newer, lo.sid)

	require.NoError(t, learn(context.Background(), TurnSource(fakeFeeds(feeds))))
	assert.Equal(t, 2, precedentCount(t, d, wb), "the older session is learned")
}

// The same in the newer pass: an idle session the cursor tracks keeps its mark,
// so its unread turns are read by the next run. The session the cursor stands on
// is gone from the list, so no later session's check sees that the run ended.
func TestTurnSource_RunEndedInTheNewerPassKeepsTheMark(t *testing.T) {
	d, wb := learnDB(t)
	now := turnT0.Add(48 * time.Hour)
	older, newer := addSession(t, d, wb, "a1"), addSession(t, d, wb, "a2")
	setLastActive(t, d, older, now)
	setLastActive(t, d, newer, now)
	feeds := map[int64][]sessionfeed.Entry{
		older: {entry("a1", sessionfeed.KindAgent, "Add a cache?", 0), entry("u1", sessionfeed.KindOwner, "no", 1)},
		newer: {entry("a2", sessionfeed.KindAgent, "Rename it?", 10), entry("u2", sessionfeed.KindOwner, "yes", 11)},
	}
	learn := func(ctx context.Context, src turnSource) error {
		src.now = func() time.Time { return now }
		_, err := Learn(ctx, d, wb, LearnOptions{Now: fixedNow, Sources: []Source{src}, Labeler: &fakeLabeler{label: "scope"}})
		return err
	}
	require.NoError(t, learn(context.Background(), turnSource{read: fakeFeeds(feeds)}))
	before, err := d.WatchmanCursor(wb, "turn")
	require.NoError(t, err)
	_, _, _, _, marks, err := parseTurnCursor(before)
	require.NoError(t, err)
	require.Contains(t, marks, older)

	feeds[older] = append(feeds[older], entry("a3", sessionfeed.KindAgent, "And the index?", 20), entry("u3", sessionfeed.KindOwner, "later", 21))
	_, err = d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, newer)
	require.NoError(t, err)
	now = now.Add(2 * turnReadGrace)
	ctx, end := context.WithCancel(context.Background())
	defer end()
	require.ErrorIs(t, learn(ctx, turnSource{read: endingFeeds(ctx, end, feeds, older)}), context.Canceled)
	after, err := d.WatchmanCursor(wb, "turn")
	require.NoError(t, err)
	assert.Equal(t, before, after)

	require.NoError(t, learn(context.Background(), turnSource{read: fakeFeeds(feeds)}))
	assert.Equal(t, 3, precedentCount(t, d, wb), "the turn written before it went idle is learned")
}
