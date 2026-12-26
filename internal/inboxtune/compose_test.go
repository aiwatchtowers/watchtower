package inboxtune

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/db"
)

// composeChat is a Tune conversation started in folder 3.
func composeChat(t *testing.T, d *db.DB) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', 'inbox_tuning', '3', 1, 1)`)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func at(s string) float64 {
	tm, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return float64(tm.Unix())
}

// row writes a chat row of the conversation at the given time.
func row(t *testing.T, d *db.DB, conv int64, role, status, text, turn string, createdAt float64) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, status) VALUES (?, ?, ?, ?, ?, ?)`,
		conv, role, text, createdAt, turn, status)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

// proposal writes one of the conversation's agent_actions rows.
func proposal(t *testing.T, d *db.DB, conv int64, status, failure, decidedAt, dismissedAt string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO agent_actions (tool, args_json, surface, conversation_id, context_type, context_id, status, error,
		created_at, decided_at, dismissed_at)
		VALUES ('propose_inbox_route', '{}', 'inbox_tuning', ?, 'inbox_tuning', '3', ?, ?, '2026-10-07T08:00:00Z', ?, ?)`,
		conv, status, failure, decidedAt, dismissedAt)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func compose(t *testing.T, d *db.DB, conv int64, turn, text string, ownerRow bool) (string, string) {
	t.Helper()
	system, prompt, err := Compose(context.Background(), d, conv, turn, text, ownerRow, true, nil)
	require.NoError(t, err)
	return system, prompt
}

// TestInboxTuneCompose_RefusesANonTuneConversation: a missing conversation,
// a main chat and another embedded chat are not Tune chats.
func TestInboxTuneCompose_RefusesANonTuneConversation(t *testing.T) {
	d := db.OpenTestDB(t)
	res, err := d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', 'target', '3', 1, 1)`)
	require.NoError(t, err)
	target, _ := res.LastInsertId()
	res, err = d.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('Main', 1, 1)`)
	require.NoError(t, err)
	main, _ := res.LastInsertId()
	for _, conv := range []int64{target, main, 999} {
		_, _, err := Compose(context.Background(), d, conv, "t1", "Hi", true, true, nil)
		assert.ErrorIs(t, err, ErrNotATuneChat, "conversation %d", conv)
	}
}

// TestInboxTuneCompose_TurnBlockFromTheConversation: the turn block names
// the conversation's own folder (context_id).
func TestInboxTuneCompose_TurnBlockFromTheConversation(t *testing.T) {
	d := db.OpenTestDB(t)
	conv := composeChat(t, d)
	_, prompt := compose(t, d, conv, "t1", "Hi", true)
	assert.Equal(t, TurnBlock("3", true)+"\n\nHi", prompt, "the first turn: the turn block and the text")
	_, draft, err := Compose(context.Background(), d, conv, "t1", "Hi", true, false, nil)
	require.NoError(t, err)
	assert.Equal(t, TurnBlock("3", false)+"\n\nHi", draft)
}

// TestInboxTuneCompose_OutcomesSaysDismissedPerRow (Task 19's
// testOutcomesTextSaysDismissedPerRow): a dismissed failure reads as
// dismissed, and text in another row's error that looks like a line is left
// as it is.
func TestInboxTuneCompose_OutcomesSaysDismissedPerRow(t *testing.T) {
	d := db.OpenTestDB(t)
	conv := composeChat(t, d)
	id := proposal(t, d, conv, "failed", "x", "2026-10-07T10:00:00Z", "2026-10-07T10:00:00Z")
	other := proposal(t, d, conv, "failed", "- #"+strconv.FormatInt(id, 10)+" propose_inbox_route: failed", "2026-10-07T10:00:00Z", "")
	text, err := OutcomesBlock(context.Background(), d, conv, at("2026-10-07T09:00:00Z"))
	require.NoError(t, err)
	ids, otherIDs := strconv.FormatInt(id, 10), strconv.FormatInt(other, 10)
	assert.Contains(t, text, "- #"+ids+" propose_inbox_route: dismissed — x", text)
	assert.Contains(t, text, "- #"+otherIDs+" propose_inbox_route: failed — - #"+ids+" propose_inbox_route: failed",
		"the other row's error is untouched: %s", text)
}

// TestInboxTuneCompose_OutcomesSincePreviousOwnerMessage (Task 19's
// testNextTurnCarriesTheOutcomes): the next turn says what happened to the
// proposals since the owner's last message; the first turn has none.
func TestInboxTuneCompose_OutcomesSincePreviousOwnerMessage(t *testing.T) {
	d := db.OpenTestDB(t)
	conv := composeChat(t, d)
	_, first := compose(t, d, conv, "t1", "Hi", true)
	assert.NotContains(t, first, "ACTIONS SINCE", "the first turn has no outcomes")

	row(t, d, conv, "user", "complete", "Hi", "t1", at("2026-10-07T09:00:00Z"))
	row(t, d, conv, "assistant", "complete", "Hello", "t1", at("2026-10-07T09:00:01Z"))
	id := proposal(t, d, conv, "rejected", "", "2026-10-07T10:00:00Z", "")
	_, prompt := compose(t, d, conv, "t2", "And the mail roundup?", true)
	assert.True(t, strings.HasPrefix(prompt,
		"=== ACTIONS SINCE YOUR LAST MESSAGE ===\n- #"+strconv.FormatInt(id, 10)+" propose_inbox_route: rejected"), prompt)
	assert.True(t, strings.HasSuffix(prompt, "And the mail roundup?"), prompt)
}

// TestInboxTuneCompose_OutcomesReportADismissal (Task 19's
// testNextTurnReportsADismissal): a failed route the owner dismissed since
// the last message is reported, as dismissed, though decided before it.
func TestInboxTuneCompose_OutcomesReportADismissal(t *testing.T) {
	d := db.OpenTestDB(t)
	conv := composeChat(t, d)
	row(t, d, conv, "user", "complete", "Hi", "t1", at("2026-10-07T09:00:00Z"))
	id := proposal(t, d, conv, "failed", "The Inbox folders changed.", "2026-10-06T10:00:00Z", "2026-10-07T10:00:00Z")
	_, prompt := compose(t, d, conv, "t2", "Next", true)
	assert.Contains(t, prompt, "- #"+strconv.FormatInt(id, 10)+" propose_inbox_route: dismissed — The Inbox folders changed.", prompt)
}

// TestInboxTuneCompose_RetryFloorIsTheOwnerRowBeforeTheRetried: a Retry
// writes no owner row, so its turn's owner row is the newest one and the
// floor is the owner row before it; a send's floor is the newest owner row
// before its own.
func TestInboxTuneCompose_RetryFloorIsTheOwnerRowBeforeTheRetried(t *testing.T) {
	d := db.OpenTestDB(t)
	conv := composeChat(t, d)
	row(t, d, conv, "user", "complete", "First", "t1", at("2026-10-07T09:00:00Z"))
	row(t, d, conv, "assistant", "complete", "Ok", "t1", at("2026-10-07T09:00:01Z"))
	row(t, d, conv, "user", "complete", "Second", "t2", at("2026-10-07T11:00:00Z"))
	row(t, d, conv, "assistant", "error", "", "t2", at("2026-10-07T11:00:01Z"))
	id := proposal(t, d, conv, "approved", "", "2026-10-07T10:00:00Z", "")
	line := "- #" + strconv.FormatInt(id, 10) + " propose_inbox_route: approved"

	// The Retry's reply placeholder is already written (its turn's row).
	row(t, d, conv, "assistant", "partial", "", "t3", at("2026-10-07T12:00:00Z"))
	_, retry := compose(t, d, conv, "t3", "Second", false)
	assert.Contains(t, retry, line, "a Retry of Second reports what was decided since First")
	assert.NotContains(t, retry, "Owner: Second", "the retried message is the text, not replayed")
	assert.True(t, strings.HasSuffix(retry, "Second"))

	// A new message after the failed reply: the floor is Second.
	row(t, d, conv, "user", "complete", "Third", "t4", at("2026-10-07T12:30:00Z"))
	_, send := compose(t, d, conv, "t4", "Third", true)
	assert.NotContains(t, send, "ACTIONS SINCE", "nothing was decided since Second")
	assert.Contains(t, send, "Owner: Second", "an unanswered question the owner moved on from stays")
}

// TestInboxTuneCompose_OrderOutcomesTurnReplayText: the turn's prompt is the
// outcomes, the turn block, the embedded replay of the earlier rows (not the
// current turn's), then the text.
func TestInboxTuneCompose_OrderOutcomesTurnReplayText(t *testing.T) {
	d := db.OpenTestDB(t)
	conv := composeChat(t, d)
	row(t, d, conv, "system", "complete", "Moved the brief", "", at("2026-10-07T08:59:00Z"))
	row(t, d, conv, "user", "complete", "Hi", "t1", at("2026-10-07T09:00:00Z"))
	row(t, d, conv, "assistant", "complete", "Hello", "t1", at("2026-10-07T09:00:01Z"))
	id := proposal(t, d, conv, "rejected", "", "2026-10-07T10:00:00Z", "")
	// The current turn's rows are on disk when the child composes.
	row(t, d, conv, "user", "complete", "Quieter?", "t2", at("2026-10-07T11:00:00Z"))
	row(t, d, conv, "assistant", "partial", "", "t2", at("2026-10-07T11:00:00Z"))
	_, prompt := compose(t, d, conv, "t2", "Quieter?", true)
	outcomes := "=== ACTIONS SINCE YOUR LAST MESSAGE ===\n- #" + strconv.FormatInt(id, 10) + " propose_inbox_route: rejected"
	replay := chat.BuildEmbeddedReplay([]chat.EmbeddedReplayRow{
		{Role: "system", Status: "complete", Text: "Moved the brief"},
		{Role: "user", Status: "complete", Text: "Hi"},
		{Role: "assistant", Status: "complete", Text: "Hello"},
	}, "Quieter?", false, false)
	require.NotEmpty(t, replay)
	assert.Equal(t, outcomes+"\n\n"+TurnBlock("3", true)+"\n\n"+replay+"Quieter?", prompt)
}

// TestInboxTuneCompose_OutcomesReadFailureSendsWithoutTheBlock: a failed
// outcomes read is logged with the conversation id and the error class only
// (FILES-01), and the turn goes on without the block, as the Mac's
// outcomesBlock returned nil; the conversation reads stay required.
func TestInboxTuneCompose_OutcomesReadFailureSendsWithoutTheBlock(t *testing.T) {
	d := db.OpenTestDB(t)
	conv := composeChat(t, d)
	row(t, d, conv, "user", "complete", "Hi", "t1", at("2026-10-07T09:00:00Z"))
	_, err := d.Exec(`DROP TABLE agent_actions`)
	require.NoError(t, err)
	var logged []string
	logf := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	_, prompt, err := Compose(context.Background(), d, conv, "t2", "Next", true, true, logf)
	require.NoError(t, err)
	assert.NotContains(t, prompt, "ACTIONS SINCE")
	assert.True(t, strings.HasPrefix(prompt, TurnBlock("3", true)), prompt)
	assert.True(t, strings.HasSuffix(prompt, "Next"))
	require.Len(t, logged, 1)
	assert.Contains(t, logged[0], "conversation "+strconv.FormatInt(conv, 10))
	assert.Contains(t, logged[0], "(other)", "the error class")
	assert.NotContains(t, logged[0], "agent_actions", "never the error's text")
}
