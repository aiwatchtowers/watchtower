package watchmangoal

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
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
				system, prompt, _, _, err := composeTurn(t.Context(), d, conv, "t1", "Hi", 0, false, rules, false, testNow, activity, nil, t.Logf)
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
