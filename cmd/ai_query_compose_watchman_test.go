package cmd

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/db"
	"watchtower/internal/watchmangoal"
)

// newGoalComposeEnv is composeEnv with a target's Watchman chat as its chat.
func newGoalComposeEnv(t *testing.T) (e *composeEnv, target string) {
	t.Helper()
	e = newComposeEnv(t, false)
	id, err := e.d.CreateTarget(db.Target{Text: "Ship the search", Intent: "", Level: "day", PeriodStart: "2026-12-10", PeriodEnd: "2026-12-10",
		Status: "todo", Priority: "medium", Ownership: "mine", SourceType: "manual"})
	require.NoError(t, err)
	require.NoError(t, e.d.WithTx(func(tx *sql.Tx) (err error) {
		e.conv, err = watchmangoal.ConversationFor(tx, id)
		return err
	}))
	return e, fmt.Sprint(id)
}

func (e *composeEnv) goalArgs(turn string, extra ...string) []string {
	return append([]string{"ai", "query", "--config", e.cfg, "--db-path", e.dbPath, "--events", "v2", "--prompt-stdin",
		"--persist", "--conversation", fmt.Sprint(e.conv), "--turn", turn, "--compose", "watchman_goal"}, extra...)
}

// TestQueryCompose_WatchmanGoalTurn: the turn's prompts come from the
// target; a second child of the same key is turn_exists; a remember line is
// plain text here (nothing in this chat writes without an Approve).
func TestQueryCompose_WatchmanGoalTurn(t *testing.T) {
	e, target := newGoalComposeEnv(t)
	text := "remember: always run the tests"
	args := e.goalArgs("hub-k1", "--context-type", "watchman_goal", "--context-id", target)
	evs := runQuery(t, query(t, text, ptr(text), ""), args...)
	assert.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	assert.Contains(t, e.captured(t, "system.txt"), "You are Watchman")
	assert.Contains(t, e.captured(t, "prompt.txt"), "Ship the search")
	assert.Equal(t, 2, rowCount(t, e.d, e.conv))
	var remembered int
	require.NoError(t, e.d.QueryRow(`SELECT COUNT(*) FROM instruction_chat_outcomes`).Scan(&remembered))
	assert.Zero(t, remembered)

	ev, ok := firstOf(runQuery(t, query(t, text, ptr(text), ""), args...), chat.EventError)
	require.True(t, ok)
	assert.Equal(t, chat.ReasonTurnExists, ev.Reason)
	assert.Equal(t, 2, rowCount(t, e.d, e.conv))
}

// TestQueryCompose_WatchmanGoalRetry: --expect-reply works on this kind:
// the newest reply runs, an older one is stale.
func TestQueryCompose_WatchmanGoalRetry(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	_, err := e.d.Exec(`INSERT INTO chat_messages (id, conversation_id, role, text, created_at, turn_id)
		VALUES (50, ?, 'user', 'Hi', 1, 'a'), (51, ?, 'assistant', 'one', 2, 'a'), (52, ?, 'assistant', 'two', 3, 'b')`, e.conv, e.conv, e.conv)
	require.NoError(t, err)
	ev, ok := firstOf(runQuery(t, query(t, "Hi", nil, ""), e.goalArgs("r1", "--expect-reply", "51")...), chat.EventError)
	require.True(t, ok)
	assert.Equal(t, chat.ReasonStaleRetry, ev.Reason)
	evs := runQuery(t, query(t, "Hi", nil, ""), e.goalArgs("r2", "--expect-reply", "52")...)
	assert.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
}

// TestQueryCompose_KindsDoNotMix: each kind takes its own chats, surface and
// context only; nothing is written and no lock file is made.
func TestQueryCompose_KindsDoNotMix(t *testing.T) {
	e, target := newGoalComposeEnv(t)
	for name, c := range map[string]struct {
		args   []string
		says   string
		reason string
	}{
		"a Tune turn in a goal chat":  {e.args(e.conv, "t1"), "not a", chat.ReasonNotFound},
		"another surface":             {e.goalArgs("t1", "--tools", "chat", "--surface", "main"), "--surface watchman", ""},
		"the Tune context type":       {e.goalArgs("t1", "--context-type", "inbox_tuning", "--context-id", target), "--context-type watchman_goal", ""},
		"another target's context id": {e.goalArgs("t1", "--context-type", "watchman_goal", "--context-id", target+"0"), "is not the conversation's", ""},
	} {
		t.Run(name, func(t *testing.T) {
			ev := refusedBeforeStart(t, e, runQuery(t, query(t, "Hi", ptr("Hi"), ""), c.args...))
			assert.Contains(t, ev.Message, c.says)
			assert.Equal(t, c.reason, ev.Reason)
		})
	}
	tune := e.newChat(t, "inbox_tuning", "3")
	e.conv = tune
	ev := refusedBeforeStart(t, e, runQuery(t, query(t, "Hi", ptr("Hi"), ""), e.goalArgs("t1")...))
	assert.Equal(t, chat.ReasonNotFound, ev.Reason)
	assert.Contains(t, ev.Message, watchmangoal.ErrNotAGoalChat.Error())
	_, err := os.Stat(filepath.Join(e.dir, "chat_turns"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

// TestQueryCompose_WatchmanToolsWaitForTheSurface: AGENT-04 lists the chat
// surfaces and "watchman" is not one yet, so a turn with tools is refused
// before anything is written.
func TestQueryCompose_WatchmanToolsWaitForTheSurface(t *testing.T) {
	e, target := newGoalComposeEnv(t)
	ev := refusedBeforeStart(t, e, runQuery(t, query(t, "Hi", ptr("Hi"), ""),
		e.goalArgs("t1", "--tools", "chat", "--surface", watchmangoal.ChatSurface, "--context-type", "watchman_goal", "--context-id", target)...))
	assert.Contains(t, ev.Message, "surface")
}
