package cmd

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/db"
	"watchtower/internal/watchmangoal"
)

// The Watchman check-in turn (#3048 §3): `ai query --compose watchman_goal
// --turn-origin watchman --checkin <slot>`.

var testCheckinSlot = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

// newCheckinEnv is a goal chat whose target has a goal row, as every goal
// the daemon claims has.
func newCheckinEnv(t *testing.T) (e *composeEnv, goal int64) {
	t.Helper()
	e, target := newGoalComposeEnv(t)
	goal, err := strconv.ParseInt(target, 10, 64)
	require.NoError(t, err)
	_, err = e.d.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (?, 'Ship the search by Friday', '2026-12-10T09:00:00Z', 'owner_ui')`, goal)
	require.NoError(t, err)
	_, err = e.d.Exec(`UPDATE targets SET created_at = '2026-12-10T08:00:00Z' WHERE id = ?`, goal)
	require.NoError(t, err)
	return e, goal
}

func (e *composeEnv) checkinArgs(turn string, extra ...string) []string {
	return e.goalArgs(turn, append([]string{"--turn-origin", "watchman", "--checkin", testCheckinSlot.Format(time.RFC3339),
		"--purpose", watchmangoal.CheckinPurpose}, extra...)...)
}

// checkinRows are the conversation's trigger rows and the replies under the
// first.
func checkinRows(t *testing.T, e *composeEnv, goal int64) (trigger int64, triggers int, replies []int64) {
	t.Helper()
	key := db.CheckinTriggerKey(goal, testCheckinSlot)
	require.NoError(t, e.d.QueryRow(`SELECT COUNT(*), COALESCE(MIN(id), 0) FROM chat_messages WHERE conversation_id = ? AND client_key = ?`,
		e.conv, key).Scan(&triggers, &trigger))
	rows, err := e.d.Query(`SELECT id FROM chat_messages WHERE parent_id = ? AND role = 'assistant' ORDER BY id`, trigger)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var id int64
		require.NoError(t, rows.Scan(&id))
		replies = append(replies, id)
	}
	require.NoError(t, rows.Err())
	return trigger, triggers, replies
}

// TestWatchmanCompose_CheckinWritesKeyedTriggerOnce: the slot's first run
// writes the trigger «Плановая проверка» keyed by the slot, and its reply
// under it; a rerun of the slot after a failed reply (the same turn id) adds
// a reply under the same trigger, never a second one; a slot with its reply
// takes no turn, and neither does another turn id for it. Every row is
// linked.
func TestWatchmanCompose_CheckinWritesKeyedTriggerOnce(t *testing.T) {
	e, goal := newCheckinEnv(t)
	evs := runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	trigger, triggers, replies := checkinRows(t, e, goal)
	require.Equal(t, 1, triggers)
	assert.Equal(t, trigger, started.OwnerMessageID)
	require.Equal(t, []int64{started.AssistantMessageID}, replies)
	var text, turn string
	require.NoError(t, e.d.QueryRow(`SELECT text, turn_id FROM chat_messages WHERE id = ?`, trigger).Scan(&text, &turn))
	assert.Equal(t, "Плановая проверка", text)
	assert.Equal(t, "checkin-1", turn)

	// The run failed: the daemon reruns the slot.
	_, err := e.d.Exec(`UPDATE chat_messages SET status = 'error' WHERE id = ?`, replies[0])
	require.NoError(t, err)
	evs = runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...)
	again, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	assert.Zero(t, again.OwnerMessageID, "a rerun writes no owner row")
	_, triggers, replies = checkinRows(t, e, goal)
	assert.Equal(t, 1, triggers)
	assert.Equal(t, []int64{started.AssistantMessageID, again.AssistantMessageID}, replies)
	var unlinked int
	require.NoError(t, e.d.QueryRow(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ? AND parent_id IS NULL`, e.conv).Scan(&unlinked))
	assert.Equal(t, 1, unlinked, "only the trigger, the chat's first row, is a root")

	rows := rowCount(t, e.d, e.conv)
	ev, ok := firstOf(runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...), chat.EventError)
	require.True(t, ok)
	assert.Equal(t, chat.ReasonTurnExists, ev.Reason, "the slot has its reply")
	_, err = e.d.Exec(`UPDATE chat_messages SET status = 'error' WHERE id = ?`, again.AssistantMessageID)
	require.NoError(t, err)
	ev, ok = firstOf(runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-2")...), chat.EventError)
	require.True(t, ok)
	assert.Contains(t, ev.Message, "checkin-1", "a rerun keeps the slot's turn id")
	assert.Equal(t, rows, rowCount(t, e.d, e.conv))
}

// TestWatchmanCompose_CheckinTriggerNotInReplay: the trigger is no owner's
// words: a later owner turn's replay holds the check-in's reply, not it.
func TestWatchmanCompose_CheckinTriggerNotInReplay(t *testing.T) {
	e, _ := newCheckinEnv(t)
	evs := runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...)
	require.Contains(t, eventTypes(evs), chat.EventTurnDone, "%+v", evs)
	text := "What now?"
	evs = runQuery(t, query(t, text, ptr(text), ""), e.goalArgs("o1")...)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	prompt := e.captured(t, "prompt.txt")
	assert.NotContains(t, prompt, "Плановая проверка")
	assert.Contains(t, prompt, "Found it.", "the check-in's reply stays in the replay")
	assert.NotContains(t, e.captured(t, "system.txt"), "scheduled check-in", "an owner turn has no check-in section")
}

// TestWatchmanCompose_CheckinPromptHasDigest: the check-in's system prompt
// holds the digest since the last report, inside the data block, and the
// check-in's rules.
func TestWatchmanCompose_CheckinPromptHasDigest(t *testing.T) {
	e, goal := newCheckinEnv(t)
	_, err := e.d.Exec(`INSERT INTO target_status_history (target_id, from_status, to_status, changed_at, actor) VALUES (?, 'todo', 'in_progress', '2026-12-14T09:30:00Z', 'owner')`, goal)
	require.NoError(t, err)
	since, err := db.WatchmanCheckinSince(t.Context(), e.d, goal, testCheckinSlot)
	require.NoError(t, err)
	digest, err := watchmangoal.ReadCheckinDigest(t.Context(), e.d, goal, since, watchmangoal.CheckinDigestLimit)
	require.NoError(t, err)
	require.Contains(t, digest.Render(), "todo → in_progress")

	evs := runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	system := e.captured(t, "system.txt")
	assert.Contains(t, system, "<data>\n"+digest.Render()+"\n</data>")
	for _, rule := range []string{"scheduled check-in", "стоим, потому что", "8 lines", "owner-ask",
		"You cannot change or propose anything in this turn"} {
		assert.Contains(t, system, rule)
	}
	assert.Contains(t, e.captured(t, "prompt.txt"), "Плановая проверка")
}

// TestWatchmanCompose_CheckinRefusals: a check-in takes no owner text, and a
// goal with no goal row has no check-in; neither writes a row.
func TestWatchmanCompose_CheckinRefusals(t *testing.T) {
	e, _ := newCheckinEnv(t)
	text := "owner words"
	evs := runQuery(t, query(t, text, ptr(text), ""), e.checkinArgs("checkin-1")...)
	refusedBeforeStart(t, e, evs)

	e, goal := newCheckinEnv(t)
	_, err := e.d.Exec(`DELETE FROM watchman_goals WHERE target_id = ?`, goal)
	require.NoError(t, err)
	refusedBeforeStart(t, e, runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...))
}

// TestWatchmanCompose_CheckinRerunNeverHidesOwnerTurns (#3048 §3): the
// owner chatted past a failed check-in, so the slot's rerun is refused
// (checkin_stale, the daemon skips the slot) and writes nothing.
func TestWatchmanCompose_CheckinRerunNeverHidesOwnerTurns(t *testing.T) {
	e, goal := newCheckinEnv(t)
	evs := runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	_, err := e.d.Exec(`UPDATE chat_messages SET status = 'error' WHERE id = ?`, started.AssistantMessageID)
	require.NoError(t, err)
	text := "What now?"
	evs = runQuery(t, query(t, text, ptr(text), ""), e.goalArgs("o1")...)
	require.Contains(t, eventTypes(evs), chat.EventTurnDone, "%+v", evs)
	var leaf int64
	require.NoError(t, e.d.QueryRow(`SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?`, e.conv).Scan(&leaf))
	rows := rowCount(t, e.d, e.conv)

	evs = runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...)
	assert.NotContains(t, eventTypes(evs), chat.EventStarted)
	ev, ok := firstOf(evs, chat.EventError)
	require.True(t, ok, "%+v", evs)
	assert.Equal(t, chat.ReasonCheckinStale, ev.Reason)
	assert.Equal(t, rows, rowCount(t, e.d, e.conv), "nothing is written")
	var after int64
	require.NoError(t, e.d.QueryRow(`SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?`, e.conv).Scan(&after))
	assert.Equal(t, leaf, after)
	_, triggers, _ := checkinRows(t, e, goal)
	assert.Equal(t, 1, triggers)
}

// TestWatchmanCompose_OwnerRerunsOfACheckinReply (#3048 §3): an owner's
// Retry of a failed check-in reply and a Regenerate of a done one rerun the
// check-in: the trigger is the owner, the check-in section and digest are
// rebuilt, the reply hangs under the trigger with the owner's turn id, and
// the check-in as the chat's first turn is no ErrNotOnBranch.
func TestWatchmanCompose_OwnerRerunsOfACheckinReply(t *testing.T) {
	e, goal := newCheckinEnv(t)
	evs := runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	trigger, _, _ := checkinRows(t, e, goal)
	_, err := e.d.Exec(`UPDATE chat_messages SET status = 'error' WHERE id = ?`, started.AssistantMessageID)
	require.NoError(t, err)

	evs = runQuery(t, query(t, "", nil, ""), e.goalArgs("r1", "--expect-reply", fmt.Sprint(started.AssistantMessageID))...)
	retried, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	require.Contains(t, eventTypes(evs), chat.EventTurnDone, "%+v", evs)
	assert.Zero(t, retried.OwnerMessageID, "a Retry writes no owner row")
	system := e.captured(t, "system.txt")
	assert.Contains(t, system, "scheduled check-in")
	assert.Contains(t, system, "ask it in plain text at the end of the reply, with no fenced block")
	assert.NotContains(t, system, "owner-ask", "nothing files the fence on an owner's rerun")
	assert.Contains(t, e.captured(t, "prompt.txt"), "Плановая проверка")
	var parent int64
	var turn string
	require.NoError(t, e.d.QueryRow(`SELECT parent_id, turn_id FROM chat_messages WHERE id = ?`, retried.AssistantMessageID).Scan(&parent, &turn))
	assert.Equal(t, trigger, parent)
	assert.Equal(t, "r1", turn)

	evs = runQuery(t, query(t, "", nil, ""), e.goalArgs("g1", "--regenerate", fmt.Sprint(retried.AssistantMessageID))...)
	regen, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	require.Contains(t, eventTypes(evs), chat.EventTurnDone, "%+v", evs)
	assert.Contains(t, e.captured(t, "system.txt"), "scheduled check-in")
	require.NoError(t, e.d.QueryRow(`SELECT parent_id FROM chat_messages WHERE id = ?`, regen.AssistantMessageID).Scan(&parent))
	assert.Equal(t, trigger, parent)
	_, triggers, _ := checkinRows(t, e, goal)
	assert.Equal(t, 1, triggers)

	// An owner's rerun never finishes the slot for the daemon: the chat went
	// on past the slot's own failed reply.
	ev, ok := firstOf(runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...), chat.EventError)
	require.True(t, ok)
	assert.Equal(t, chat.ReasonCheckinStale, ev.Reason)
}

// TestWatchmanCompose_OwnerRerunOfAnOldCheckinReplyIsStale (#3048 §3): once
// the chat went on past a check-in's reply, the owner's Regenerate of that
// reply is refused at the compose (checkin_stale) and writes nothing; the
// owner's newer exchange stays the leaf.
func TestWatchmanCompose_OwnerRerunOfAnOldCheckinReplyIsStale(t *testing.T) {
	e, _ := newCheckinEnv(t)
	evs := runQuery(t, query(t, "", nil, ""), e.checkinArgs("checkin-1")...)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	require.Contains(t, eventTypes(evs), chat.EventTurnDone, "%+v", evs)
	text := "What now?"
	require.Contains(t, eventTypes(runQuery(t, query(t, text, ptr(text), ""), e.goalArgs("o1")...)), chat.EventTurnDone)
	// The owner selects the check-in's branch back: the reply is on it, a
	// newer exchange hangs under it.
	_, err := e.d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = (SELECT MAX(id) FROM chat_messages WHERE conversation_id = ?) WHERE id = ?`,
		e.conv, e.conv)
	require.NoError(t, err)
	var leaf int64
	require.NoError(t, e.d.QueryRow(`SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?`, e.conv).Scan(&leaf))
	rows := rowCount(t, e.d, e.conv)

	evs = runQuery(t, query(t, "", nil, ""), e.goalArgs("g1", "--regenerate", fmt.Sprint(started.AssistantMessageID))...)
	assert.NotContains(t, eventTypes(evs), chat.EventStarted)
	ev, ok := firstOf(evs, chat.EventError)
	require.True(t, ok, "%+v", evs)
	assert.Equal(t, chat.ReasonCheckinStale, ev.Reason)
	assert.Equal(t, rows, rowCount(t, e.d, e.conv), "nothing is written")
	var after int64
	require.NoError(t, e.d.QueryRow(`SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?`, e.conv).Scan(&after))
	assert.Equal(t, leaf, after)
}
