package db

import (
	"context"
	"encoding/json"
	"errors"
	"os"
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
	_, err := db.HoldPrompt(context.Background(), id, "", prompt)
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
	const text = "Review the changes against main."
	dropped := []string{"The first prompt was not sent. Other words came first, so Watchtower will not send it.\n\n/review main"}
	for _, c := range []struct {
		name  string
		typed func(t *testing.T, db *DB, id int64)
		want  []string
	}{
		{"typed", func(t *testing.T, db *DB, id int64) {
			require.NoError(t, db.MarkHeldPromptTyped(id, AgentStateStamp(now), "/review main"))
			var wb int64
			require.NoError(t, db.QueryRow(`SELECT project_id FROM terminal_sessions WHERE id = ?`, id).Scan(&wb))
			_, err := db.RecordTerminalAgentTurn(id, wb, "ses_1", "agent-1", true, now) // keeps the note
			require.NoError(t, err)
		}, nil},
		{"never typed", func(*testing.T, *DB, int64) {}, dropped},
		{"typed in another run", func(t *testing.T, db *DB, id int64) {
			require.NoError(t, db.MarkHeldPromptTyped(id, AgentStateStamp(now), "/review main"))
			require.NoError(t, db.StartHookPluginRun(id, "ses_1", now.Add(time.Millisecond)))
			require.NoError(t, db.MarkHeldPromptTyped(id, AgentStateStamp(now), "/review main"))
		}, dropped},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, wb, id := heldPromptRow(t, "/review main", now)
			require.NoError(t, db.ParkHeldPrompt(id, now))
			require.Len(t, waitingGuards(t, db, id), 1)
			c.typed(t, db, id)
			require.NoError(t, db.ReportHeldPrompt(id, wb, "ses_1", text, now.Add(time.Second)))
			assert.Empty(t, heldPrompt(t, db, id))
			assert.Equal(t, c.want, waitingGuards(t, db, id))
		})
	}
}

// A launch ends its owner lines only while the row holds its prompt or a run
// may have sent it, and only those nobody took or ended since: a wrong end loses the owner's words.
func TestEndHeldWatchmanLines(t *testing.T) {
	const prompt = "Work.\n\nThe owner did it: Sign in."
	now := time.Now()
	for _, c := range []struct {
		name, since, want string // since: what happened after the lines were taken
		ran               bool
	}{
		{name: "the row holds it", want: WatchmanLineOpened},
		{name: "a run sent it", since: `UPDATE terminal_sessions SET held_prompt = NULL`, ran: true, want: WatchmanLineOpened},
		{name: "a run, another prompt", since: `UPDATE terminal_sessions SET held_prompt = 'other'`, ran: true},
		{name: "another prompt", since: `UPDATE terminal_sessions SET held_prompt = 'other'`},
		{name: "no prompt", since: `UPDATE terminal_sessions SET held_prompt = NULL`},
		{name: "its delete was asked for", since: `UPDATE terminal_sessions SET delete_requested_at = '2026-01-01T00:00:00Z'`},
		{name: "the row is gone", since: `DELETE FROM terminal_sessions`, ran: true},
		{name: "typed elsewhere", since: `UPDATE terminal_sessions SET held_prompt = 'other'; UPDATE watchman_lines SET delivery = 'typed'`, want: "typed"},
		{name: "taken by a newer launch", since: `UPDATE terminal_sessions SET held_prompt = 'other'; UPDATE watchman_lines SET delivered_at = '2099-01-01T00:00:00Z'`, want: WatchmanLineOpening},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, wb, id := heldPromptRow(t, prompt, now)
			res, err := db.Exec(`INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('Ship it', '2026-01-01', '2026-12-31', ?)`, wb)
			require.NoError(t, err)
			target, err := res.LastInsertId()
			require.NoError(t, err)
			_, err = db.Exec(`INSERT INTO watchman_lines (target_id, line, created_at) VALUES (?, 'The owner did it: Sign in.', ?)`, target, wmTime(now))
			require.NoError(t, err)
			lines, err := db.TakeTargetLines(context.Background(), target, func(int64) bool { return false }, now)
			require.NoError(t, err)
			require.Len(t, lines, 1)
			_, err = db.Exec(c.since)
			require.NoError(t, err)
			require.NoError(t, db.EndHeldWatchmanLines(id, prompt, c.ran, now, lines...))
			var delivery string
			var waits bool
			require.NoError(t, db.QueryRow(`SELECT delivery, delivered_at IS NULL FROM watchman_lines`).Scan(&delivery, &waits))
			assert.Equal(t, c.want, delivery)
			assert.Equal(t, c.want == "", waits)
			// Giving them back leaves a newer launch's mark alone too.
			require.NoError(t, db.GiveBackWatchmanLines(lines...))
			require.NoError(t, db.QueryRow(`SELECT delivered_at IS NULL FROM watchman_lines`).Scan(&waits))
			assert.Equal(t, c.want != WatchmanLineOpening, waits)
		})
	}
}

// The owner's lines in a first prompt never sent wait again when its row goes
// or another prompt takes its place, and are ended again when it comes back.
func TestHeldPrompt_GivesBackOwnerLines(t *testing.T) {
	now := time.Now()
	ctx := context.Background()
	setup := func(t *testing.T) (db *DB, id, target int64) {
		t.Helper()
		db, wb, id := heldPromptRow(t, "Work.\n\nThe owner did it: Sign in.", now)
		res, err := db.Exec(`INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('Ship it', '2026-01-01', '2026-12-31', ?)`, wb)
		require.NoError(t, err)
		target, err = res.LastInsertId()
		require.NoError(t, err)
		_, err = db.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, target, id)
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO watchman_lines (session_id, line, created_at, delivered_at, delivery) VALUES
			(?1, 'The owner did it: Sign in.', ?2, ?2, 'opened'), (?1, 'Sent before.', ?2, ?2, 'opened'), (?1, 'Work.', ?2, ?2, 'typed')`, id, wmTime(now))
		require.NoError(t, err)
		return db, id, target
	}
	waiting := func(t *testing.T, db *DB, target int64) (out []string) {
		t.Helper()
		lines, err := db.TakeTargetLines(ctx, target, func(int64) bool { return false }, now)
		require.NoError(t, err)
		for _, l := range lines {
			out = append(out, l.Text())
		}
		require.NoError(t, db.GiveBackWatchmanLines(lines...))
		return out
	}
	given := []string{"The owner did it: Sign in."}
	for name, del := range map[string]func(db *DB, id int64, stamp string) (bool, error){
		"deleted": func(db *DB, id int64, s string) (bool, error) { return db.DeleteMarkedTerminalSession(ctx, id, s) },
		"deleted childless": func(db *DB, id int64, s string) (bool, error) {
			return db.DeleteMarkedChildlessTerminalSession(ctx, id, s, nil, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			db, id, target := setup(t)
			_, err := db.MarkTerminalDeleteRequested(ctx, id, closeStampA)
			require.NoError(t, err)
			gone, err := del(db, id, closeStampB)
			require.NoError(t, err)
			require.False(t, gone)
			assert.Empty(t, waiting(t, db, target), "the row stays, with its prompt")
			gone, err = del(db, id, closeStampA)
			require.NoError(t, err)
			require.True(t, gone)
			assert.Equal(t, given, waiting(t, db, target))
		})
	}
	t.Run("deleted after it was sent", func(t *testing.T) {
		db, id, target := setup(t)
		_, err := db.Exec(`UPDATE terminal_sessions SET held_prompt = NULL WHERE id = ?`, id)
		require.NoError(t, err)
		_, err = db.MarkTerminalDeleteRequested(ctx, id, closeStampA)
		require.NoError(t, err)
		gone, err := db.DeleteMarkedTerminalSession(ctx, id, closeStampA)
		require.NoError(t, err)
		require.True(t, gone)
		assert.Empty(t, waiting(t, db, target))
	})
	t.Run("replaced and put back", func(t *testing.T) {
		db, id, target := setup(t)
		before, err := db.HoldPrompt(ctx, id, AgentStateStamp(now), "Ours.")
		require.NoError(t, err)
		assert.Equal(t, given, waiting(t, db, target))
		_, _, err = db.TakeBackHeldPrompt(ctx, id, "Ours.", before)
		require.NoError(t, err)
		assert.Empty(t, waiting(t, db, target))
	})
}

// A run that began since the launch looked is not the launch's: nothing is
// stored over its prompt. A start cleared meanwhile is no run.
func TestHoldPrompt_OtherRun(t *testing.T) {
	now := time.Now()
	ctx := context.Background()
	db, _, id := heldPromptRow(t, "Work.", now)
	for _, start := range []string{"", AgentStateStamp(now.Add(-time.Second))} {
		_, err := db.HoldPrompt(ctx, id, start, "Ours.")
		require.ErrorIs(t, err, ErrHeldPromptOtherRun)
		assert.Equal(t, "Work.", heldPrompt(t, db, id))
	}
	_, err := db.Exec(`UPDATE terminal_sessions SET agent_turns = NULL WHERE id = ?`, id)
	require.NoError(t, err)
	before, err := db.HoldPrompt(ctx, id, AgentStateStamp(now), "Ours.")
	require.NoError(t, err)
	assert.Equal(t, "Work.", before)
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
		done, other, err := db.ClearTypedHeldPrompt(id, AgentStateStamp(start), "Work.", sent, now)
		require.NoError(t, err)
		assert.False(t, other)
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
	t.Run("another text", func(t *testing.T) {
		db, _, id := heldPromptRow(t, "Theirs.", now)
		done, other, err := db.ClearTypedHeldPrompt(id, AgentStateStamp(now), "Work.", true, now)
		require.NoError(t, err)
		assert.False(t, done)
		assert.True(t, other)
		assert.Equal(t, "Theirs.", heldPrompt(t, db, id))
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
	_, err := db.HoldPrompt(ctx, id, "", "")
	require.Error(t, err)
	_, err = db.HoldPrompt(ctx, id+1, "", "Work.")
	require.Error(t, err)
	_, err = db.Exec(`UPDATE terminal_sessions SET kind = 'claude' WHERE id = ?`, id)
	require.NoError(t, err)
	_, err = db.HoldPrompt(ctx, id, "", "Work.")
	require.Error(t, err)
	_, err = db.PluginRunOf(id)
	require.ErrorIs(t, err, ErrTerminalSessionNotFound)
}

// The mark of the run before this one is still on the row until this run marks
// itself: it must not count.
func TestPluginRunMarkedIn(t *testing.T) {
	now := time.Now()
	earlier, start := AgentStateStamp(now.Add(-time.Hour)), AgentStateStamp(now)
	db, wb, id := heldPromptRow(t, "Work.", now.Add(-time.Hour))
	require.NoError(t, db.RecordHookPluginHeartbeat(id, wb, "ses_1", now.Add(-time.Hour), ""))
	run := func() PluginRun {
		r, err := db.PluginRunOf(id)
		require.NoError(t, err)
		return r
	}
	assert.True(t, run().MarkedIn(earlier))
	assert.False(t, run().MarkedIn(start), "the last run's")
	assert.False(t, run().MarkedIn(""), "no run seen")
	require.NoError(t, db.StartHookPluginRun(id, "ses_1", now))
	assert.False(t, run().MarkedIn(start), "not heard yet")
	require.NoError(t, db.RecordHookPluginHeartbeat(id, wb, "ses_1", now, ""))
	assert.True(t, run().MarkedIn(start))
	assert.False(t, run().MarkedIn(earlier))
	require.NoError(t, db.ClearHookPluginMark(id, "another run"))
	assert.True(t, run().MarkedIn(start))
	require.NoError(t, db.ClearHookPluginMark(id, start))
	assert.False(t, run().MarkedIn(start))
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
		start, err := db.SessionRunMark(ctx, id)
		require.NoError(t, err)
		before, err = db.HoldPrompt(ctx, id, start, text)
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
	t.Run("told as not sent", func(t *testing.T) {
		db, _, id := hookPluginRow(t)
		hold(t, db, id, "Ours.")
		require.NoError(t, db.ParkHeldPrompt(id, now))
		takeBack(t, db, id, "Ours.", "")
		assert.Empty(t, waitingGuards(t, db, id), "it is no prompt of this session")

		db, _, id = heldPromptRow(t, "Work.", now)
		require.NoError(t, db.ParkHeldPrompt(id, now))
		before := hold(t, db, id, "Ours.")
		require.NoError(t, db.ParkHeldPrompt(id, now))
		takeBack(t, db, id, "Ours.", before)
		assert.Equal(t, []string{"The first prompt was not sent.\n\nWork."}, waitingGuards(t, db, id))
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

// heldErrorKind names err the way the shared cases do.
func heldErrorKind(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrHeldPromptOtherRun):
		return "other_run"
	case errors.Is(err, ErrTerminalSessionNotFound):
		return "not_found"
	case strings.Contains(err.Error(), "empty first prompt"):
		return "empty"
	default:
		return err.Error()
	}
}

// The rules the Desktop's launches and deletes share with these functions
// (Swift HeldPromptQueriesTests runs the same cases).
func TestHeldPrompt_SharedCases(t *testing.T) {
	raw, err := os.ReadFile("testdata/held_prompt_cases.json")
	require.NoError(t, err)
	var cases []struct {
		Name, Op, Held, Since, Start, Text, Before, Item string
		Deleting                                         bool
		NoPlugin                                         bool `json:"no_plugin"`
		Lines                                            []struct {
			Line, Delivery string
			OtherTarget    bool `json:"other_target"` // the line has a target of its own, not the row's
		}
		Want struct {
			Error          string // the kind of the error, "" for none
			Returns, Held  string
			Waiting, Items []string
			OtherWaiting   []string `json:"other_waiting"`
		}
	}
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.NotEmpty(t, cases)
	ctx := context.Background()
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			db, wb, id := hookPluginRow(t)
			exec := func(q string, args ...any) int64 {
				t.Helper()
				res, err := db.Exec(q, args...)
				require.NoError(t, err)
				n, err := res.LastInsertId()
				require.NoError(t, err)
				return n
			}
			now := wmTime(time.Now())
			target := exec(`INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('Ship it', '2026-01-01', '2026-12-31', ?)`, wb)
			other := exec(`INSERT INTO targets (text, period_start, period_end, project_id) VALUES ('Sail it', '2026-01-01', '2026-12-31', ?)`, wb)
			exec(`UPDATE terminal_sessions SET held_prompt = NULLIF(?, ''), target_id = ?,
				agent_turns = CASE WHEN ?3 != '' THEN json_object('since', ?3) END WHERE id = ?4`, c.Held, target, c.Since, id)
			if c.Deleting || c.Op == "delete" {
				exec(`UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`, closeStampA, id)
			}
			if c.NoPlugin {
				exec(`UPDATE terminal_sessions SET kind = 'claude' WHERE id = ?`, id)
			}
			for _, l := range c.Lines {
				var own any
				if l.OtherTarget {
					own = other
				}
				exec(`INSERT INTO watchman_lines (session_id, line, created_at, delivered_at, delivery, target_id)
					VALUES (?1, ?2, ?3, CASE WHEN ?4 != '' THEN ?3 END, ?4, ?5)`, id, l.Line, now, l.Delivery, own)
			}
			if c.Item != "" {
				exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, question, park_reason, created_at)
					VALUES (?, ?, 'guard', 'guard', 1, 'done', 'parked', ?, 'the first prompt was not sent', ?)`,
					wb, id, "The first prompt was not sent.\n\n"+c.Item, now)
			}

			var returns string
			var err error
			switch c.Op {
			case "hold":
				returns, err = db.HoldPrompt(ctx, id, c.Start, c.Text)
			case "take_back":
				var taken bool
				if taken, _, err = db.TakeBackHeldPrompt(ctx, id, c.Text, c.Before); taken {
					returns = "taken"
				}
			case "delete":
				var gone bool
				gone, err = db.DeleteMarkedTerminalSession(ctx, id, closeStampA)
				require.True(t, gone)
			default:
				t.Fatalf("unknown op %q", c.Op)
			}
			assert.Equal(t, c.Want.Error, heldErrorKind(err), "%v", err)
			assert.Equal(t, c.Want.Returns, returns)
			var held string
			if c.Op != "delete" {
				require.NoError(t, db.QueryRow(`SELECT COALESCE(held_prompt, '') FROM terminal_sessions WHERE id = ?`, id).Scan(&held))
			}
			assert.Equal(t, c.Want.Held, held)
			waiting := func(where string, args ...any) []string {
				t.Helper()
				rows, err := db.Query(`SELECT line FROM watchman_lines WHERE delivered_at IS NULL AND delivery = '' AND `+where+` ORDER BY id`, args...)
				require.NoError(t, err)
				defer rows.Close()
				out := []string{}
				for rows.Next() {
					var l string
					require.NoError(t, rows.Scan(&l))
					out = append(out, l)
				}
				require.NoError(t, rows.Err())
				return out
			}
			assert.Equal(t, c.Want.Waiting, waiting(`(session_id = ? OR target_id = ?)`, id, target))
			assert.Equal(t, append([]string{}, c.Want.OtherWaiting...), waiting(`target_id = ?`, other))
			assert.Equal(t, c.Want.Items, append([]string{}, waitingGuards(t, db, id)...))
		})
	}
}
