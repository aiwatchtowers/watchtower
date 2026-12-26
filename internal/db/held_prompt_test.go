package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// heldPromptRow is hookPluginRow in a run that began at start, with prompt held.
func heldPromptRow(t *testing.T, prompt string, start time.Time) (db *DB, wb, id int64) {
	t.Helper()
	db, wb, id = hookPluginRow(t)
	_, err := db.HoldPrompt(context.Background(), id, prompt)
	require.NoError(t, err)
	require.NoError(t, db.StartHookPluginRun(id, "ses_1", start))
	return db, wb, id
}

func heldPrompt(t *testing.T, db *DB, id int64) string {
	t.Helper()
	r, err := db.PluginRunOf(id)
	require.NoError(t, err)
	return r.HeldPrompt
}

// waitingGuards are the questions of session id's items the owner still sees.
func waitingGuards(t *testing.T, db *DB, id int64) []string {
	t.Helper()
	rows, err := db.Query(`SELECT question FROM watchman_items WHERE kind = 'guard' AND session_id = ? AND `+WatchmanWaitingClause+` ORDER BY id`, id)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var q string
		require.NoError(t, rows.Scan(&q))
		out = append(out, q)
	}
	require.NoError(t, rows.Err())
	return out
}

func TestHeldPrompt_SameTextClears(t *testing.T) {
	now := time.Now()
	db, wb, id := heldPromptRow(t, "Work on\ttarget 1.\n\nStart\u200b now.", now)
	require.NoError(t, db.ParkHeldPrompt(id, now))
	require.NoError(t, db.ParkHeldPrompt(id, now))
	assert.Len(t, waitingGuards(t, db, id), 1, "one item, however often it is said")
	assert.NotEmpty(t, heldPrompt(t, db, id), "the park keeps the prompt")

	require.NoError(t, db.ReportHeldPrompt(id, wb, "ses_1", " Work on target 1.\nStart now. ", now.Add(time.Second)))
	assert.Empty(t, heldPrompt(t, db, id))
	assert.Empty(t, waitingGuards(t, db, id), "it was sent after all")
	require.NoError(t, db.ReportHeldPrompt(id, wb, "ses_1", "more", now.Add(2*time.Second)))
	require.NoError(t, db.ParkHeldPrompt(id, now))
	assert.Empty(t, waitingGuards(t, db, id), "nothing is held any more")
}

func TestHeldPrompt_OtherWordsDropIt(t *testing.T) {
	now := time.Now()
	for _, parked := range []bool{false, true} {
		long := "Work on target 1. " + strings.Repeat("я", 3000)
		db, wb, id := heldPromptRow(t, long, now)
		if parked {
			require.NoError(t, db.ParkHeldPrompt(id, now))
		}
		require.NoError(t, db.ReportHeldPrompt(id, wb, "ses_1", "look at the build first", now.Add(time.Second)))
		assert.Empty(t, heldPrompt(t, db, id))
		assert.Equal(t, []string{"The first prompt was not sent. Other words came first, so Watchtower will not send it.\n\n" + long},
			waitingGuards(t, db, id))
	}
}

func TestHeldPrompt_Command(t *testing.T) {
	now := time.Now()
	db, wb, id := heldPromptRow(t, "/review main", now)
	require.NoError(t, db.ParkHeldPrompt(id, now))
	require.Len(t, waitingGuards(t, db, id), 1)
	require.NoError(t, db.ReportHeldPrompt(id, wb, "ses_1", "Review the changes against main.", now))
	assert.Empty(t, heldPrompt(t, db, id))
	assert.Empty(t, waitingGuards(t, db, id), "it was sent after all")
}

// A hook of the run before this one, of another conversation or of another
// workbench says nothing about this run's prompt.
func TestHeldPrompt_LateHook(t *testing.T) {
	now := time.Now()
	db, wb, id := heldPromptRow(t, "Work on target 1.", now)
	require.NoError(t, db.ReportHeldPrompt(id, wb, "ses_1", "Work on target 1.", now.Add(-time.Second)))
	require.NoError(t, db.ReportHeldPrompt(id, wb, "ses_2", "Work on target 1.", now.Add(time.Second)))
	require.NoError(t, db.ReportHeldPrompt(id, wb+1, "ses_1", "Work on target 1.", now.Add(time.Second)))
	assert.Equal(t, "Work on target 1.", heldPrompt(t, db, id))
	assert.Empty(t, waitingGuards(t, db, id))
}

// The host ends a prompt it typed without a mark only in the run it typed it
// in, and only while nothing covers or vouches for the session.
func TestHeldPrompt_ClearTyped(t *testing.T) {
	now := time.Now()
	clearTyped := func(t *testing.T, db *DB, id int64, start time.Time, sent bool) bool {
		t.Helper()
		done, err := db.ClearTypedHeldPrompt(id, AgentStateStamp(start), sent, now)
		require.NoError(t, err)
		return done
	}
	t.Run("sent", func(t *testing.T) {
		db, _, id := heldPromptRow(t, "Work.", now)
		require.NoError(t, db.ParkHeldPrompt(id, now))
		assert.True(t, clearTyped(t, db, id, now, true))
		assert.Empty(t, heldPrompt(t, db, id))
		assert.Empty(t, waitingGuards(t, db, id))
		assert.False(t, clearTyped(t, db, id, now, true), "the second finds nothing")
	})
	t.Run("left in the prompt", func(t *testing.T) {
		db, _, id := heldPromptRow(t, "Work.", now)
		assert.True(t, clearTyped(t, db, id, now, false))
		assert.Empty(t, heldPrompt(t, db, id))
		assert.Equal(t, []string{"The first prompt was not sent.\n\nWork."}, waitingGuards(t, db, id))
	})
	t.Run("not its own", func(t *testing.T) {
		db, wb, id := heldPromptRow(t, "Work.", now)
		assert.False(t, clearTyped(t, db, id, now.Add(-time.Minute), true), "another run")
		_, err := db.ArmWatchman(WatchmanArming{Scope: "session", RefID: id, ArmedAt: now, ArmedBy: "cli"})
		require.NoError(t, err)
		assert.False(t, clearTyped(t, db, id, now, true), "covered")
		_, err = db.Exec(`DELETE FROM watchman_arming`)
		require.NoError(t, err)
		require.NoError(t, db.RecordHookPluginHeartbeat(id, wb, "ses_1", now, ""))
		assert.False(t, clearTyped(t, db, id, now, true), "marked")
		assert.Equal(t, "Work.", heldPrompt(t, db, id))
	})
}

func TestHoldPromptNeedsAPluginRow(t *testing.T) {
	db, _, id := hookPluginRow(t)
	ctx := context.Background()
	_, err := db.HoldPrompt(ctx, id, "")
	require.Error(t, err)
	_, err = db.HoldPrompt(ctx, id+1, "Work.")
	require.Error(t, err)
	_, err = db.Exec(`UPDATE terminal_sessions SET kind = 'claude' WHERE id = ?`, id)
	require.NoError(t, err)
	_, err = db.HoldPrompt(ctx, id, "Work.")
	require.Error(t, err)
	_, err = db.PluginRunOf(id)
	require.ErrorIs(t, err, ErrTerminalSessionNotFound)
}

// The mark of the run before this one is still on the row until this run marks
// itself: it must not count.
func TestPluginRunMarkedSince(t *testing.T) {
	now := time.Now()
	db, wb, id := heldPromptRow(t, "Work.", now.Add(-time.Hour))
	require.NoError(t, db.RecordHookPluginHeartbeat(id, wb, "ses_1", now.Add(-time.Hour), ""))
	run := func() PluginRun {
		r, err := db.PluginRunOf(id)
		require.NoError(t, err)
		return r
	}
	assert.False(t, run().MarkedSince(now), "the last run's")
	require.NoError(t, db.StartHookPluginRun(id, "ses_1", now))
	assert.False(t, run().MarkedSince(now), "not heard yet")
	require.NoError(t, db.RecordHookPluginHeartbeat(id, wb, "ses_1", now, ""))
	assert.True(t, run().MarkedSince(now))
	require.NoError(t, db.ClearHookPluginMark(id, "another run"))
	assert.True(t, run().MarkedSince(now))
	require.NoError(t, db.ClearHookPluginMark(id, run().Start))
	assert.False(t, run().MarkedSince(now))
}

func TestPluginRunEventsLost(t *testing.T) {
	now := time.Now()
	db, wb, id := heldPromptRow(t, "Work.", now)
	lost := func() bool {
		r, err := db.PluginRunOf(id)
		require.NoError(t, err)
		return r.EventsLost
	}
	assert.False(t, lost())
	require.NoError(t, db.MarkHookPluginLost(id, wb, "ses_1", now))
	assert.True(t, lost())
	require.NoError(t, db.StartHookPluginRun(id, "ses_1", now.Add(time.Second)))
	assert.False(t, lost(), "a new run")
}

// A launch refused because the session already runs takes its text back and
// leaves the row what it held before; never the text of another launch.
func TestTakeBackHeldPrompt(t *testing.T) {
	now := time.Now()
	ctx := context.Background()
	hold := func(t *testing.T, db *DB, id int64, text string) (before string) {
		t.Helper()
		before, err := db.HoldPrompt(ctx, id, text)
		require.NoError(t, err)
		return before
	}
	takeBack := func(t *testing.T, db *DB, id int64, text, before string) (ours, left string) {
		t.Helper()
		took, now, err := db.TakeBackHeldPrompt(ctx, id, text, before)
		require.NoError(t, err)
		if took {
			ours = text
		}
		return ours, now
	}
	t.Run("nothing before", func(t *testing.T) {
		db, _, id := hookPluginRow(t)
		require.Empty(t, hold(t, db, id, "Ours."))
		ours, _ := takeBack(t, db, id, "Ours.", "")
		assert.Equal(t, "Ours.", ours)
		assert.Empty(t, heldPrompt(t, db, id))
	})
	t.Run("the live run's own before", func(t *testing.T) {
		db, _, id := heldPromptRow(t, "Work.", now)
		before := hold(t, db, id, "Ours.")
		require.Equal(t, "Work.", before)
		ours, _ := takeBack(t, db, id, "Ours.", before)
		assert.Equal(t, "Ours.", ours)
		assert.Equal(t, "Work.", heldPrompt(t, db, id))
	})
	t.Run("already gone", func(t *testing.T) {
		db, wb, id := heldPromptRow(t, "Work.", now)
		before := hold(t, db, id, "Ours.")
		require.NoError(t, db.ReportHeldPrompt(id, wb, "ses_1", "Ours.", now.Add(time.Second)))
		ours, left := takeBack(t, db, id, "Ours.", before)
		assert.Empty(t, ours)
		assert.Empty(t, left)
		assert.Empty(t, heldPrompt(t, db, id), "never put back")
	})
	t.Run("another launch's by now", func(t *testing.T) {
		db, _, id := hookPluginRow(t)
		before := hold(t, db, id, "Ours.")
		hold(t, db, id, "Theirs.")
		ours, left := takeBack(t, db, id, "Ours.", before)
		assert.Empty(t, ours)
		assert.Equal(t, "Theirs.", left)
		assert.Equal(t, "Theirs.", heldPrompt(t, db, id))
	})
	t.Run("the row is gone", func(t *testing.T) {
		db, _, id := hookPluginRow(t)
		_, _, err := db.TakeBackHeldPrompt(ctx, id+1, "Ours.", "")
		require.ErrorIs(t, err, ErrTerminalSessionNotFound)
	})
}

func TestRecordPluginStop(t *testing.T) {
	now := time.Now()
	db, _, id := heldPromptRow(t, "Work.", now)
	issue := func() string {
		var s string
		require.NoError(t, db.QueryRow(`SELECT COALESCE(agent_watch_issue, '') FROM terminal_sessions WHERE id = ?`, id).Scan(&s))
		return s
	}
	require.NoError(t, db.RecordPluginStop(id, "another run", PluginLostStop, now))
	assert.Empty(t, issue(), "a new run is not marked with the old one's issue")
	require.NoError(t, db.RecordPluginStop(id, AgentStateStamp(now), PluginSilentStop, now))
	assert.Equal(t, WatchIssueMissing, issue())
	assert.Equal(t, []string{PluginLostStop, PluginSilentStop}, waitingGuards(t, db, id))
	assert.Equal(t, "Work.", heldPrompt(t, db, id), "a restart types it")
	assert.True(t, errors.Is(db.RecordPluginStop(id+1, "", PluginSilentStop, now), ErrTerminalSessionNotFound))
}
