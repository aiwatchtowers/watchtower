package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var takenT0 = time.Date(2026, 12, 29, 12, 0, 0, 500, time.UTC)

func takenChat(t *testing.T, d *DB, target int64) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', 'watchman_goal', ?, 1, 1)`, target)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func TestTakenTurns_StoreAndChange(t *testing.T) {
	ctx, d := context.Background(), openTestDB(t)
	conv, other := takenChat(t, d, 7), takenChat(t, d, 8)
	a := TakenTurn{TurnID: "hub-a", ConversationID: conv, Device: "phone-1", Text: "first", AttachmentIDs: []int64{4, 2},
		Provider: "claude", Model: "sonnet", SentAt: takenT0, TakenAt: takenT0.Add(time.Second)}
	b := TakenTurn{TurnID: "hub-b", ConversationID: conv, Device: "phone-2", Text: "second", AttachmentIDs: []int64{},
		SentAt: takenT0, TakenAt: takenT0} // the clock went back: still after a
	c := TakenTurn{TurnID: "hub-c", ConversationID: other, Device: "phone-1", Text: "third", AttachmentIDs: []int64{}, SentAt: takenT0, TakenAt: takenT0}
	for _, x := range []TakenTurn{a, b, c} {
		require.NoError(t, InsertTakenTurn(ctx, d, x))
	}
	require.Error(t, InsertTakenTurn(ctx, d, a), "the same turn twice")

	got, err := TakenTurns(ctx, d, conv)
	require.NoError(t, err)
	assert.Equal(t, []TakenTurn{a, b}, got)
	_, found, err := TakenTurnByID(ctx, d, other, "hub-a")
	require.NoError(t, err)
	assert.False(t, found, "another chat's")

	for since, want := range map[time.Time]bool{a.TakenAt: true, a.TakenAt.Add(time.Nanosecond): false} {
		waits, err := TakenTurnWaitsSince(ctx, d, conv, since)
		require.NoError(t, err)
		assert.Equal(t, want, waits)
	}

	count := func(want bool) {
		t.Helper()
		done, err := CountFailedTakenStart(ctx, d, "hub-a", 2, "couldn't start")
		require.NoError(t, err)
		assert.Equal(t, want, done)
	}
	count(true)
	one, _, err := TakenTurnByID(ctx, d, conv, "hub-a")
	require.NoError(t, err)
	assert.Equal(t, 1, one.Attempts)
	assert.Empty(t, one.Error)
	count(true)
	count(false) // it waits no more
	done, err := FailTakenTurn(ctx, d, "hub-a", "taken back")
	require.NoError(t, err)
	assert.False(t, done, "it has an error already")
	done, err = DeleteWaitingTakenTurn(ctx, d, "hub-a")
	require.NoError(t, err)
	assert.False(t, done, "a failed message is not started")
	one, _, err = TakenTurnByID(ctx, d, conv, "hub-a")
	require.NoError(t, err)
	assert.Equal(t, "couldn't start", one.Error)
	waiting, err := WaitingTakenTurns(ctx, d)
	require.NoError(t, err)
	assert.Equal(t, []TakenTurn{b, c}, waiting)

	done, err = DeleteTakenTurnOfSender(ctx, d, conv, "hub-a", "phone-2")
	require.NoError(t, err)
	assert.False(t, done, "another phone's message")
	require.NoError(t, DeleteTakenTurnsOfDevice(ctx, d, "phone-1"))
	done, err = DeleteWaitingTakenTurn(ctx, d, "hub-b")
	require.NoError(t, err)
	assert.True(t, done)
	assert.Zero(t, countRows(t, d, `SELECT COUNT(*) FROM chat_taken_turns`))
}

// A chat keeps its newest failed messages and the one that failed just now,
// however old it is; waiting ones and another chat's are never counted.
func TestTakenTurns_FailedOnesAreBounded(t *testing.T) {
	ctx, d := context.Background(), openTestDB(t)
	conv, other := takenChat(t, d, 7), takenChat(t, d, 8)
	add := func(chat int64, turn string) {
		require.NoError(t, InsertTakenTurn(ctx, d, TakenTurn{TurnID: turn, ConversationID: chat, Device: "p", Text: "x", SentAt: takenT0, TakenAt: takenT0}))
	}
	fail := func(turn string) {
		done, err := FailTakenTurn(ctx, d, turn, "taken back")
		require.NoError(t, err)
		require.True(t, done)
	}
	add(conv, "hub-old")
	add(conv, "hub-waits")
	add(other, "hub-other")
	fail("hub-other")
	const failures = 13
	for i := range failures {
		turn := fmt.Sprintf("hub-%02d", i)
		add(conv, turn)
		fail(turn)
	}
	left := func() []string {
		ts, err := TakenTurns(ctx, d, conv)
		require.NoError(t, err)
		var out []string
		for _, x := range ts {
			out = append(out, x.TurnID)
		}
		return out
	}
	assert.Equal(t, []string{"hub-old", "hub-waits", "hub-03", "hub-04", "hub-05", "hub-06", "hub-07", "hub-08", "hub-09", "hub-10",
		"hub-11", "hub-12"}, left())
	done, err := CountFailedTakenStart(ctx, d, "hub-old", 2, "couldn't start")
	require.NoError(t, err)
	require.True(t, done)
	assert.Len(t, left(), 12, "a start to try again deletes nothing")
	_, err = CountFailedTakenStart(ctx, d, "hub-old", 2, "couldn't start")
	require.NoError(t, err)
	assert.Equal(t, []string{"hub-old", "hub-waits", "hub-04", "hub-05", "hub-06", "hub-07", "hub-08", "hub-09", "hub-10", "hub-11",
		"hub-12"}, left())
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM chat_taken_turns WHERE turn_id = 'hub-other'`))
}

// Clear and a deleted target delete the chat, and its taken messages go with
// it; nothing is stored for a chat that is gone.
func TestTakenTurns_GoWithTheChat(t *testing.T) {
	ctx, d := context.Background(), openTestDB(t)
	conv, other := takenChat(t, d, 7), takenChat(t, d, 8)
	require.NoError(t, InsertTakenTurn(ctx, d, TakenTurn{TurnID: "hub-a", ConversationID: conv, Device: "p", Text: "x", SentAt: takenT0, TakenAt: takenT0}))
	require.NoError(t, InsertTakenTurn(ctx, d, TakenTurn{TurnID: "hub-b", ConversationID: other, Device: "p", Text: "y", SentAt: takenT0, TakenAt: takenT0}))
	_, err := d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, conv)
	require.NoError(t, err)
	left, err := WaitingTakenTurns(ctx, d)
	require.NoError(t, err)
	require.Len(t, left, 1)
	assert.Equal(t, "hub-b", left[0].TurnID)
	assert.Error(t, InsertTakenTurn(ctx, d, TakenTurn{TurnID: "hub-c", ConversationID: conv, Device: "p", Text: "z", SentAt: takenT0, TakenAt: takenT0}))
}

// WatchmanGoalCovered follows the cover rule: the goal's own row, a target
// above it, a session's own row, and a parent session outside the goal, which
// WatchmanGoalArmed does not see.
func TestWatchmanGoalCovered(t *testing.T) {
	ctx, a := context.Background(), newArmedTree(t)
	goal := a.other
	plantGoal(t, a.d, goal)
	check := func(want bool, why string) {
		t.Helper()
		got, err := WatchmanGoalCovered(ctx, a.d, goal)
		require.NoError(t, err)
		assert.Equal(t, want, got, why)
	}
	parent := driveSession(t, a.d, a.wb, a.l1)
	child := driveSession(t, a.d, a.wb, goal)
	check(false, "nothing of the goal is handed over")
	_, err := a.d.Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, child)
	require.NoError(t, err)
	armed, err := WatchmanGoalArmed(ctx, a.d, goal)
	require.NoError(t, err)
	require.False(t, armed)
	check(true, "through the parent session")
	_, err = a.d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-12-01T10:00:00Z' WHERE id = ?`, child)
	require.NoError(t, err)
	check(false, "the covered session is finished")
	a.arm(t, goal)
	check(true, "its own row")

	ended, cancel := context.WithCancel(ctx)
	cancel()
	_, err = WatchmanGoalCovered(ended, a.d, goal)
	assert.Error(t, err)
}
