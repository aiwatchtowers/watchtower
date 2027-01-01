package watchmangoal

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// callSince is the activity of an agent whose open call started at.
func callSince(at time.Time) ActivityFunc {
	return func(context.Context, int64) Activity {
		return Activity{Text: "go test ./...", Tool: "Bash", Since: at, Known: true}
	}
}

// stallRow writes the stall watch's row of session; parked "" = not parked.
func stallRow(t *testing.T, d *db.DB, session int64, parked string) {
	t.Helper()
	exec(t, d, `INSERT OR REPLACE INTO watchman_stalls (session_id, stopped_at, pings, parked_at)
		VALUES (?, '2026-12-10T08:00:00Z', 3, NULLIF(?, ''))`, session, parked)
}

// cardRow writes the row of a long call the owner was asked about.
func cardRow(t *testing.T, d *db.DB, session int64, started time.Time) {
	t.Helper()
	exec(t, d, `INSERT OR REPLACE INTO watchman_long_calls (session_id, call_started_at, card_at) VALUES (?, ?, ?)`,
		session, started.UTC().Format(time.RFC3339Nano), "2026-12-10T08:59:00Z")
}

func busyBoard(t *testing.T) (d *db.DB, wb, goal, session int64) {
	t.Helper()
	d, wb = board(t)
	goal = newTarget(t, d, wb, 0)
	session = newSession(t, d, wb, "claude", newTarget(t, d, wb, goal))
	working(t, d, session)
	arm(t, d, session, "cli")
	return d, wb, goal, session
}

func TestProgress_StalledOnlyFromAParkedRow(t *testing.T) {
	d, wb, _, session := busyBoard(t)
	root := newSession(t, d, wb, "claude", 0)
	exec(t, d, `UPDATE terminal_sessions SET target_id = (SELECT parent_id FROM targets WHERE parent_id IS NOT NULL) WHERE id = ?`, root)
	item := func(activity ActivityFunc) TaskProgress {
		t.Helper()
		p, err := LoadProgress(context.Background(), d, wb, root, testNow, activity)
		require.NoError(t, err)
		require.Len(t, p.Items, 1)
		return p.Items[0]
	}
	started := testNow.Add(-5 * time.Hour)
	open := callSince(started)
	none := func(context.Context, int64) Activity { return Activity{Known: true} }
	setState := func(state string) {
		exec(t, d, `UPDATE terminal_sessions SET agent_state = ? WHERE id = ?`, state, session)
	}
	assert.False(t, item(open).Stalled, "a long call is no stall")
	setState("waiting")
	assert.False(t, item(none).Stalled, "idle, not parked")
	stallRow(t, d, session, "")
	assert.False(t, item(none).Stalled, "pinged, not parked")
	stallRow(t, d, session, "2026-12-10T08:40:00Z")
	idle := item(none)
	assert.True(t, idle.Stalled)
	assert.Empty(t, idle.Now)
	assert.True(t, item(nil).Stalled, "nothing reads the call")

	// The row outlives the stall: work wins over it.
	for _, state := range []string{"waiting", "working"} {
		setState(state)
		it := item(open)
		assert.False(t, it.Stalled, state)
		assert.True(t, it.NowSince.Equal(started), state)
	}
	assert.False(t, item(none).Stalled, "its turn runs")
}

func TestProgress_NowCarriesItsStart(t *testing.T) {
	d, wb, goal, session := busyBoard(t)
	key := ProgressKey{Workbench: wb, Target: goal}
	since := testNow.Add(-14 * time.Minute)
	load := func(f ActivityFunc) TaskProgress {
		t.Helper()
		p, err := LoadProgressOf(context.Background(), d, key, testNow, f)
		require.NoError(t, err)
		require.Len(t, p.Items, 1)
		return p.Items[0]
	}
	it := load(callSince(since))
	assert.True(t, since.Equal(it.NowSince), "%s", it.NowSince)
	assert.False(t, it.LongCall)
	assert.True(t, since.Equal(load(callSince(since).Redacted()).NowSince), "the phone's and the panel's reader keeps it")

	cardRow(t, d, session, since)
	assert.True(t, load(callSince(since)).LongCall)
	assert.False(t, load(callSince(since.Add(time.Minute))).LongCall, "the card asked about another call")
	assert.False(t, load(callSince(time.Time{})).LongCall)
}

func TestProgress_NoDurationUnderAMinute(t *testing.T) {
	d, _, goal, _ := busyBoard(t)
	for _, c := range []struct {
		ran  time.Duration
		want int
		text string
	}{{-time.Minute, 0, ""}, {59 * time.Second, 0, ""}, {time.Minute, 1, "1 min"}, {14*time.Minute + 50*time.Second, 14, "14 min"},
		{2 * time.Hour, 120, "2 h"}, {130 * time.Minute, 130, "2 h 10 min"}} {
		a := callSince(testNow.Add(-c.ran))(t.Context(), 0)
		assert.Equal(t, c.want, CallMinutes(a, testNow), c.ran)
		assert.Equal(t, c.text, CallDuration(c.want), c.ran)
	}
	assert.Equal(t, "#5: tests run 2 h 10 min. Restart?", LongCallQuestion(5, callSince(testNow.Add(-130*time.Minute))(t.Context(), 0), testNow))
	assert.Zero(t, CallMinutes(Activity{Known: true}, testNow), "no call")

	data, _ := composedAt(t, d, goal, callSince(testNow.Add(-59*time.Second)))
	require.Len(t, data.Sessions, 1)
	assert.Equal(t, "Bash", data.Sessions[0].Now)
	assert.Zero(t, data.Sessions[0].NowForMin)
}

// TestCallLabel: the words of a card never quote the command.
func TestCallLabel(t *testing.T) {
	for _, c := range []struct {
		a    Activity
		want string
	}{
		{Activity{Text: "make test-swift FILTER=x -p hunter2", Tool: "Bash"}, "tests"},
		{Activity{Text: "npm run tests", Tool: "Bash"}, "tests"},
		{Activity{Text: "deploy --latest -p hunter2", Tool: "Bash"}, "Bash"},
		{Activity{Text: "plan.md", Tool: "Read", Detail: "plan.md"}, "plan.md"},
		{Activity{}, "a call"},
	} {
		assert.Equal(t, c.want, CallLabel(c.a), c.a.Text)
	}
	assert.Equal(t, "#5: Bash runs 2 h. Restart?",
		LongCallQuestion(5, Activity{Text: "deploy", Tool: "Bash", Since: testNow.Add(-2 * time.Hour)}, testNow))
}

// An activity that cannot be read says nothing: no duration, no long call.
func TestProgress_UnreadableActivityIsZero(t *testing.T) {
	d, wb, goal, session := busyBoard(t)
	cardRow(t, d, session, testNow.Add(-3*time.Hour))
	none := func(context.Context, int64) Activity { return Activity{} }
	p, err := LoadProgressOf(context.Background(), d, ProgressKey{Workbench: wb, Target: goal}, testNow, none)
	require.NoError(t, err)
	require.Len(t, p.Items, 1)
	assert.Empty(t, p.Items[0].Now)
	assert.True(t, p.Items[0].NowSince.IsZero())
	assert.False(t, p.Items[0].LongCall)
	data, _ := composedAt(t, d, goal, none)
	require.Len(t, data.Sessions, 1)
	assert.Zero(t, data.Sessions[0].NowForMin)
	assert.False(t, data.Sessions[0].LongCall)
}

// TestCheckinPrompt_StalledRule: both turns get the rule and the data it is
// about.
func TestCheckinPrompt_StalledRule(t *testing.T) {
	d, _, goal, session := busyBoard(t)
	since := testNow.Add(-130 * time.Minute)
	cardRow(t, d, session, since)
	stallRow(t, d, session, "2026-12-10T08:40:00Z")
	conv := goalChat(t, d, goal)
	for name, rules := range map[string]string{"chat": chatToolRules, "check-in": checkinToolRules, "no tools": chatNoToolRules} {
		t.Run(name, func(t *testing.T) {
			compose := func(state string, activity ActivityFunc) string {
				exec(t, d, `UPDATE terminal_sessions SET agent_state = ? WHERE id = ?`, state, session)
				system, prompt, _, _, err := composeTurn(t.Context(), d, conv, "t1", "Hi", 0, false, rules, false, startData{}, testNow, activity, nil, t.Logf)
				require.NoError(t, err)
				assert.Contains(t, system, "Call a session stalled only when `stalled` is true. A long tool call is work.")
				return prompt
			}
			for _, state := range []string{"working", "waiting"} {
				prompt := compose(state, callSince(since))
				assert.Contains(t, prompt, `"now":"Bash","now_for_min":130,"long_call":true`, state)
				assert.NotContains(t, prompt, `"stalled":true`, state)
			}
			prompt := compose("waiting", func(context.Context, int64) Activity { return Activity{Known: true} })
			assert.Contains(t, prompt, `"stalled":true`)
			assert.NotContains(t, prompt, `"now_for_min"`)
		})
	}
}

// Only a parked stall is an event for the digest: not a ping, not a time.
func TestCheckinDigestData_StalledChangesIt(t *testing.T) {
	d, _, goal, session := busyBoard(t)
	before := digestBody(t, d, goal, testNow)
	stallRow(t, d, session, "2026-12-10T08:40:00Z")
	assert.Equal(t, before, digestBody(t, d, goal, testNow), "parked once, works again")
	exec(t, d, `DELETE FROM watchman_stalls`)
	exec(t, d, `UPDATE terminal_sessions SET agent_state = 'waiting' WHERE id = ?`, session)
	before = digestBody(t, d, goal, testNow)
	stallRow(t, d, session, "")
	assert.Equal(t, before, digestBody(t, d, goal, testNow))
	stallRow(t, d, session, "2026-12-10T08:40:00Z")
	stalled := digestBody(t, d, goal, testNow)
	assert.NotEqual(t, before, stalled)
	stallRow(t, d, session, "2026-12-10T08:50:00Z")
	assert.Equal(t, stalled, digestBody(t, d, goal, testNow.Add(time.Hour)), "a time is no event")
}

// A call left open in the log by a run that is over hides no stall, on the
// board, in a turn and in the digest alike; the live run's call does.
func TestStalled_OnlyTheLiveRunsCallHidesIt(t *testing.T) {
	d, wb, goal, session := busyBoard(t)
	exec(t, d, `UPDATE terminal_sessions SET agent_state = 'waiting' WHERE id = ?`, session)
	stallRow(t, d, session, "2026-12-10T08:40:00Z")
	started := testNow.Add(-3 * time.Hour)
	stalled := digestBody(t, d, goal, testNow)
	for name, tc := range map[string]struct {
		runs map[int64]time.Time
		want bool // stalled
	}{
		"its own run":             {map[int64]time.Time{session: started.Add(-time.Minute)}, false},
		"started again since":     {map[int64]time.Time{session: started.Add(time.Minute)}, true},
		"no run":                  {map[int64]time.Time{session + 1: started}, true},
		"the host did not answer": {nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			activity := callSince(started).OfRuns(tc.runs)
			p, err := LoadProgressOf(t.Context(), d, ProgressKey{Workbench: wb, Target: goal}, testNow, activity)
			require.NoError(t, err)
			require.Len(t, p.Items, 1)
			assert.Equal(t, tc.want, p.Items[0].Stalled)
			assert.Equal(t, tc.want, p.Items[0].NowSince.IsZero())
			data, _ := composedAt(t, d, goal, activity)
			require.Len(t, data.Sessions, 1)
			assert.Equal(t, tc.want, data.Sessions[0].Stalled)
			assert.Equal(t, tc.want, data.Sessions[0].Now == "")
			assert.Equal(t, tc.want, digestWith(t, d, goal, testNow, activity) == stalled)
		})
	}
}

// Without a live run the log is not read: whatever it says is a dead agent's.
func TestActivityOfRuns_NoRunReadsNothing(t *testing.T) {
	var reads []int64
	f := ActivityFunc(func(_ context.Context, session int64) Activity {
		reads = append(reads, session)
		return Activity{Text: "go test ./...", Tool: "Bash", Since: testNow, Known: true}
	})
	assert.Zero(t, f.OfRuns(map[int64]time.Time{8: testNow})(t.Context(), 7))
	assert.Empty(t, reads)
	assert.Equal(t, "Bash", f.OfRuns(map[int64]time.Time{7: testNow})(t.Context(), 7).Tool)
	assert.Equal(t, []int64{7}, reads)
	assert.Equal(t, Activity{Text: "go test ./...", Tool: "Bash", Known: true}, f.OfRuns(nil)(t.Context(), 7),
		"a host that did not answer does not say that the session has no run")
}

// An agent started again works, but not on the call the run before left open:
// neither the board nor the turn names it.
func TestNow_DoesNotNameTheRunBeforesCall(t *testing.T) {
	d, wb, goal, session := busyBoard(t)
	since := testNow.Add(-3 * time.Hour)
	call := Activity{Text: "plan.md", Tool: "Read", Detail: "plan.md", Since: since, CallID: "toolu_a",
		Others: []OpenCall{{"toolu_b", since}}, Known: true}
	now := func(start time.Time) (board, turn string) {
		t.Helper()
		activity := ActivityFunc(func(context.Context, int64) Activity { return call }).OfRuns(map[int64]time.Time{session: start})
		p, err := LoadProgressOf(t.Context(), d, ProgressKey{Workbench: wb, Target: goal}, testNow, activity)
		require.NoError(t, err)
		require.Len(t, p.Items, 1)
		data, _ := composedAt(t, d, goal, activity)
		require.Len(t, data.Sessions, 1)
		return p.Items[0].Now, data.Sessions[0].Now
	}
	board, turn := now(since.Add(time.Minute))
	assert.Empty(t, board)
	assert.Empty(t, turn)
	board, turn = now(since.Add(-time.Minute))
	assert.Equal(t, "plan.md", board)
	assert.Equal(t, "plan.md", turn)

	assert.Equal(t, Activity{Others: []OpenCall{}, Known: true}, call.OfRun(since.Add(time.Minute)))
	last := Activity{Text: "last: make lint", Tool: "Bash", Last: true, Known: true}
	assert.Equal(t, last, last.OfRun(since), "no open call to drop")
}

// The digest has the `stalled` the turn reads: a call in a parked session is
// no stall, and its end with no change of the session's row is an event. The
// call itself, its minutes included, is not.
func TestCheckinDigestData_StalledIsTheTurnsOwn(t *testing.T) {
	d, _, goal, session := busyBoard(t)
	exec(t, d, `UPDATE terminal_sessions SET agent_state = 'waiting' WHERE id = ?`, session)
	idle := digestBody(t, d, goal, testNow)
	stallRow(t, d, session, "2026-12-10T08:40:00Z")
	open := callSince(testNow.Add(-3 * time.Hour))
	assert.Equal(t, idle, digestWith(t, d, goal, testNow, open), "the turn says: at work")
	assert.Equal(t, idle, digestWith(t, d, goal, testNow.Add(time.Hour), open), "minutes are no event")
	ended := digestWith(t, d, goal, testNow, func(context.Context, int64) Activity { return Activity{Known: true} })
	assert.NotEqual(t, idle, ended)
	assert.Equal(t, digestBody(t, d, goal, testNow), ended)
}

// Past the cap of one turn's reads, or on a session that left its target
// during the read, a parked session stays stalled in both.
func TestCheckinDigestData_StalledFollowsTheTurnsReads(t *testing.T) {
	d, wb, goal, session := busyBoard(t)
	exec(t, d, `UPDATE terminal_sessions SET agent_state = 'waiting' WHERE id = ?`, session)
	task := newTarget(t, d, wb, goal)
	for range maxChatActivity {
		s := newSession(t, d, wb, "claude", task)
		arm(t, d, s, "cli")
		stallRow(t, d, s, "2026-12-10T08:40:00Z")
	}
	stallRow(t, d, session, "2026-12-10T08:40:00Z")
	for name, activity := range map[string]ActivityFunc{
		"the cap": callSince(testNow.Add(-time.Hour)),
		"it moved": func(ctx context.Context, id int64) Activity {
			if id == session {
				exec(t, d, `UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, id)
			}
			return callSince(testNow.Add(-time.Hour))(ctx, id)
		},
	} {
		t.Run(name, func(t *testing.T) {
			var target int64
			require.NoError(t, d.QueryRow(`SELECT target_id FROM terminal_sessions WHERE id = ?`, session).Scan(&target))
			back := func() { exec(t, d, `UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, target, session) }
			data, _ := composedAt(t, d, goal, activity)
			back()
			require.Len(t, data.Sessions, maxChatActivity+1)
			want := 0
			for _, s := range data.Sessions {
				if s.Stalled {
					want++
				}
			}
			assert.Positive(t, want)
			assert.Equal(t, want, strings.Count(digestWith(t, d, goal, testNow, activity), `"stalled":true`))
			back()
		})
	}
}

// Reads that ran out of their time give no digest, so the turn runs.
func TestCheckinDigestData_ActivityOutOfTimeIsAnError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, _, goal, session := busyBoard(t)
		exec(t, d, `UPDATE terminal_sessions SET agent_state = 'waiting' WHERE id = ?`, session)
		stallRow(t, d, session, "2026-12-10T08:40:00Z")
		_, _, err := CheckinDigestData(context.Background(), d, goal, testNow, func(ctx context.Context, _ int64) Activity {
			<-ctx.Done()
			return Activity{}
		}, func(context.Context) (map[int64]bool, error) { return map[int64]bool{}, nil }, nil)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

// A long call's card is Go's own question to the owner: filing it and closing
// it leave the digest as it was, also when it pushes a proposal past the cap,
// while the chat's turn sees it.
func TestCheckinDigestData_LongCallCardIsNoEvent(t *testing.T) {
	d, _, goal, session := busyBoard(t)
	conv := goalChat(t, d, goal)
	propose := func(args string) {
		exec(t, d, `INSERT INTO agent_actions (tool, args_json, surface, conversation_id, status) VALUES ('restart_session', ?, ?, ?, 'pending')`,
			args, ChatSurface, conv)
	}
	for i := range maxChatProposals {
		propose(fmt.Sprintf(`{"session_id":%d,"reason":"r%d"}`, session, i))
	}
	before := digestBody(t, d, goal, testNow)
	cardRow(t, d, session, testNow)
	propose(fmt.Sprintf(`{"session_id":%d,"reason":"r","long_call_started_at":"2026-12-10T09:00:00Z"}`, session))
	assert.Equal(t, before, digestBody(t, d, goal, testNow))
	exec(t, d, `UPDATE agent_actions SET status = 'failed', error = 'the call ended' WHERE args_json LIKE '%long_call%'`)
	assert.Equal(t, before, digestBody(t, d, goal, testNow))
	exec(t, d, `UPDATE agent_actions SET status = 'pending', error = '' WHERE args_json LIKE '%long_call%'`)
	_, prompt, _, err := composeAt(t.Context(), d, conv, "t1", "Hi", 0, false, true, testNow, nil, t.Logf)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(prompt, "long_call_started_at"))
}

func TestConversationOf(t *testing.T) {
	d, wb := board(t)
	goal := newTarget(t, d, wb, 0)
	of := func() (conv int64, ok bool) {
		t.Helper()
		tx, err := d.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		conv, ok, err = ConversationOf(tx, goal)
		require.NoError(t, err)
		return conv, ok
	}
	_, ok := of()
	assert.False(t, ok)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_conversations`).Scan(&n))
	assert.Zero(t, n)
	want := goalChat(t, d, goal)
	conv, ok := of()
	assert.True(t, ok)
	assert.Equal(t, want, conv)
}

// TestProgress_StallTimes: a stalled task says since when it stands and when
// its session was started in place of another one.
func TestProgress_StallTimes(t *testing.T) {
	d, wb, goal, session := busyBoard(t)
	exec(t, d, `UPDATE terminal_sessions SET agent_state = 'waiting' WHERE id = ?`, session)
	none := func(context.Context, int64) Activity { return Activity{Known: true} }
	item := func(activity ActivityFunc) TaskProgress {
		t.Helper()
		p, err := LoadProgressOf(context.Background(), d, ProgressKey{Workbench: wb, Target: goal}, testNow, activity)
		require.NoError(t, err)
		require.Len(t, p.Items, 1)
		return p.Items[0]
	}
	start := func(session, replaces int64, at string, failed int) {
		exec(t, d, `INSERT INTO watchman_starts (target_id, cause, session_id, started_at, replaces_session_id, failed)
			VALUES (?, 'restart', ?, ?, ?, ?)`, goal, session, at, replaces, failed)
	}
	times := func(it TaskProgress) [2]time.Time { return [2]time.Time{it.StalledSince.UTC(), it.RestartedAt.UTC()} }
	stopped := utc("2026-12-10T08:00:00Z")

	stallRow(t, d, session, "")
	assert.Equal(t, [2]time.Time{}, times(item(none)), "pinged, not parked")
	stallRow(t, d, session, "2026-12-10T08:40:00Z")
	assert.Equal(t, [2]time.Time{stopped, {}}, times(item(none)), "never restarted")

	// A restart that failed half-way: it made no session, or its launch failed.
	// The session it was to replace stands as before.
	start(0, session, "2026-12-10T08:41:00Z", 0)
	start(newSession(t, d, wb, "claude", 0), session, "2026-12-10T08:42:00Z", 1)
	start(session, 0, "2026-12-10T08:43:00Z", 1)
	assert.Equal(t, [2]time.Time{stopped, {}}, times(item(none)))

	start(session, 77, "2026-12-10T07:31:00Z", 0)
	assert.Equal(t, [2]time.Time{stopped, utc("2026-12-10T07:31:00Z")}, times(item(none)))

	assert.Equal(t, [2]time.Time{}, times(item(callSince(testNow.Add(-time.Hour)))), "work wins over the row")
	exec(t, d, `UPDATE watchman_stalls SET stopped_at = 'x'`)
	it := item(none)
	assert.True(t, it.Stalled)
	assert.True(t, it.StalledSince.IsZero(), "a time that cannot be read is no time")
	exec(t, d, `DELETE FROM watchman_stalls`)
	it = item(none)
	assert.False(t, it.Stalled)
	assert.Equal(t, [2]time.Time{}, times(it), "the row is gone")
}
