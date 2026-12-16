package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
)

// branchedGoalChat seeds a goal chat with a picked branch: 52/53 is the
// first answer to the second question, 54/55 its edit (the leaf). Texts
// are distinct so a prompt shows which rows it replayed.
func branchedGoalChat(t *testing.T, e *composeEnv) {
	t.Helper()
	_, err := e.d.Exec(`INSERT INTO chat_messages (id, conversation_id, role, text, status, created_at, turn_id, parent_id)
		VALUES (50, ?, 'user', 'root question', 'complete', 1, 'a', NULL), (51, ?, 'assistant', 'root answer', 'complete', 2, 'a', 50),
		(52, ?, 'user', 'old question', 'complete', 3, 'b', 51), (53, ?, 'assistant', 'old answer', 'complete', 4, 'b', 52),
		(54, ?, 'user', 'new question', 'complete', 5, 'c', 51), (55, ?, 'assistant', 'new answer', 'complete', 6, 'c', 54)`,
		e.conv, e.conv, e.conv, e.conv, e.conv, e.conv)
	require.NoError(t, err)
	_, err = e.d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = 55 WHERE id = ?`, e.conv)
	require.NoError(t, err)
}

func parentOf(t *testing.T, d *db.DB, id int64) int64 {
	t.Helper()
	var p int64
	require.NoError(t, d.QueryRow(`SELECT COALESCE(parent_id, 0) FROM chat_messages WHERE id = ?`, id).Scan(&p))
	return p
}

// TestQueryCompose_EditRegenerateExpectReplyExclusive: --edit, --regenerate
// and --expect-reply are one each; the two forms need a Watchman --compose
// (and so --persist) and a message id.
func TestQueryCompose_EditRegenerateExpectReplyExclusive(t *testing.T) {
	base := []string{"--persist", "--prompt-stdin", "--events", "v2", "--conversation", "3", "--turn", "t1"}
	cases := []struct {
		argv []string
		want string
	}{
		{[]string{"--compose", "watchman_goal", "--edit", "5", "--regenerate", "6"}, "mutually exclusive"},
		{[]string{"--compose", "watchman_goal", "--edit", "5", "--expect-reply", "6"}, "mutually exclusive"},
		{[]string{"--compose", "orchestrator", "--regenerate", "5", "--expect-reply", "6"}, "mutually exclusive"},
		{[]string{"--edit", "5"}, "need --compose"},
		{[]string{"--regenerate", "5"}, "need --compose"},
		{[]string{"--compose", "inbox_tuning", "--edit", "5"}, "need --compose watchman_goal or orchestrator"},
		{[]string{"--compose", "watchman_goal", "--edit", "0"}, "take a message id"},
		{[]string{"--compose", "watchman_goal", "--regenerate", "-2"}, "take a message id"},
		{[]string{"--compose", "watchman_goal", "--edit", "5"}, ""},
		{[]string{"--compose", "orchestrator", "--regenerate", "5"}, ""},
	}
	for _, c := range cases {
		t.Run(strings.Join(c.argv, " "), func(t *testing.T) {
			resetAIQueryFlags(t)
			require.NoError(t, aiQueryCmd.ParseFlags(append(append([]string{}, base...), c.argv...)))
			require.NoError(t, checkQueryPersist())
			err := checkQueryCompose(aiQueryCmd)
			if c.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, c.want)
		})
	}
	t.Run("--compose needs --persist", func(t *testing.T) {
		resetAIQueryFlags(t)
		require.NoError(t, aiQueryCmd.ParseFlags([]string{"--prompt-stdin", "--compose", "watchman_goal", "--edit", "5"}))
		require.ErrorContains(t, checkQueryCompose(aiQueryCmd), "--compose needs --persist")
	})
}

// TestChat04_AIQueryEditArgvCarriesIdsOnly: --edit and --regenerate take
// message ids only (CHAT-04): the edited text rides stdin's owner_text, and a
// text on argv is refused by the flag parser itself.
func TestChat04_AIQueryEditArgvCarriesIdsOnly(t *testing.T) {
	for _, name := range []string{"edit", "regenerate"} {
		resetAIQueryFlags(t)
		assert.Equal(t, "int64", aiQueryCmd.Flags().Lookup(name).Value.Type(), name)
		for _, bad := range []string{"new text", "./shot.png", "5,6", "0x4z"} {
			resetAIQueryFlags(t)
			assert.Error(t, aiQueryCmd.ParseFlags([]string{"--" + name, bad}), name+" "+bad)
		}
	}
	resetAIQueryFlags(t)
	require.NoError(t, aiQueryCmd.ParseFlags([]string{"--edit", "52"}))
	assert.Equal(t, int64(52), aiFlagEdit)
}

// TestQueryInput_EditAndRegenerateOwnerText: an edit's new text is stdin's
// owner_text (blank only for a message whose files are sent again); a
// regenerate has none.
func TestQueryInput_EditAndRegenerateOwnerText(t *testing.T) {
	t.Cleanup(func() {
		aiFlagPromptStdin, aiFlagPersist, aiFlagCompose, aiFlagEdit, aiFlagRegenerate = false, false, "", 0, 0
		aiQueryOwnerText, aiQueryRetryWithoutText = nil, false
	})
	aiFlagPromptStdin, aiFlagPersist, aiFlagCompose = true, true, db.WatchmanGoalContextType
	aiFlagEdit = 52
	_, _, err := queryInput(nil, strings.NewReader(`{"prompt":"x"}`))
	assert.ErrorContains(t, err, "--edit needs")
	_, _, err = queryInput(nil, strings.NewReader(`{"prompt":"","owner_text":""}`))
	require.NoError(t, err, "an edit of a message with files may drop its text")
	_, _, err = queryInput(nil, strings.NewReader(`{"prompt":"","owner_text":"lost"}`))
	assert.ErrorContains(t, err, "the query has no prompt", "a prompt lost on the way")
	aiFlagEdit, aiFlagRegenerate = 0, 53
	_, _, err = queryInput(nil, strings.NewReader(`{"prompt":"x","owner_text":"x"}`))
	assert.ErrorContains(t, err, "--regenerate takes no owner_text")
	_, _, err = queryInput(nil, strings.NewReader(`{"prompt":"old question"}`))
	require.NoError(t, err)
}

// TestQueryCompose_WatchmanGoalEdit: an edit replays the path above the
// edited message only, writes its owner row as a sibling of it and its reply
// under that row, and the leaf follows (#3014 D4b).
func TestQueryCompose_WatchmanGoalEdit(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	branchedGoalChat(t, e)
	text := "edited question"
	evs := runQuery(t, query(t, text, ptr(text), ""), e.goalArgs("t1", "--edit", "54")...)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	prompt := e.captured(t, "prompt.txt")
	assert.Contains(t, prompt, "root answer")
	assert.NotContains(t, prompt, "new answer", "the edited branch is not replayed")
	assert.NotContains(t, prompt, "old answer")
	assert.Equal(t, int64(51), parentOf(t, e.d, started.OwnerMessageID), "a sibling of the edited message")
	assert.Equal(t, started.OwnerMessageID, parentOf(t, e.d, started.AssistantMessageID))
	var leaf int64
	require.NoError(t, e.d.QueryRow(`SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?`, e.conv).Scan(&leaf))
	assert.Equal(t, started.AssistantMessageID, leaf)
}

// TestQueryCompose_WatchmanGoalEditOfTheRoot: an edit of the first message
// replays no history and is a root.
func TestQueryCompose_WatchmanGoalEditOfTheRoot(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	branchedGoalChat(t, e)
	text := "another start"
	evs := runQuery(t, query(t, text, ptr(text), ""), e.goalArgs("t1", "--edit", "50")...)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	assert.NotContains(t, e.captured(t, "prompt.txt"), "root answer")
	assert.Zero(t, parentOf(t, e.d, started.OwnerMessageID), "a root")
}

// TestQueryCompose_WatchmanGoalRegenerate: a regenerate replays the path up
// to the replaced reply's owner, writes no owner row and hangs its reply
// under that owner.
func TestQueryCompose_WatchmanGoalRegenerate(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	branchedGoalChat(t, e)
	evs := runQuery(t, query(t, "new question", nil, ""), e.goalArgs("t1", "--regenerate", "55")...)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	assert.Zero(t, started.OwnerMessageID)
	assert.NotContains(t, e.captured(t, "prompt.txt"), "new answer", "the replaced reply is not replayed")
	assert.Equal(t, int64(54), parentOf(t, e.d, started.AssistantMessageID))
	assert.Equal(t, 7, rowCount(t, e.d, e.conv))
}

// formRefused: a stale_retry error line, no started, nothing written, the
// provider never ran.
func formRefused(t *testing.T, e *composeEnv, evs []chat.Event, rows int) {
	t.Helper()
	assert.NotContains(t, eventTypes(evs), chat.EventStarted)
	ev, ok := firstOf(evs, chat.EventError)
	require.True(t, ok, "%+v", evs)
	assert.Equal(t, chat.ReasonStaleRetry, ev.Reason)
	assert.Contains(t, ev.Message, "no longer applies")
	assert.Equal(t, rows, rowCount(t, e.d, e.conv), "nothing is written")
	assert.NoFileExists(t, filepath.Join(e.capture, "prompt.txt"), "the provider never ran")
}

// TestQueryCompose_EditOffThePathWritesNothing: an edit of a message off the
// active path (a branch another device left), of a reply, or of a Watchman
// note is stale_retry and writes nothing.
func TestQueryCompose_EditOffThePathWritesNothing(t *testing.T) {
	for what, id := range map[string]string{"off the path": "52", "a reply": "55", "a note": "56"} {
		t.Run(what, func(t *testing.T) {
			e, _ := newGoalComposeEnv(t)
			branchedGoalChat(t, e)
			_, err := e.d.Exec(`INSERT INTO chat_messages (id, conversation_id, role, text, status, created_at, turn_id, client_key, parent_id)
				VALUES (56, ?, 'user', 'goal reached', 'complete', 7, '', 'watchman:goal-reached:1', 55)`, e.conv)
			require.NoError(t, err)
			_, err = e.d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = 56 WHERE id = ?`, e.conv)
			require.NoError(t, err)
			text := "edited"
			formRefused(t, e, runQuery(t, query(t, text, ptr(text), ""), e.goalArgs("t1", "--edit", id)...), 7)
		})
	}
}

// TestQueryCompose_RegenerateOffThePathWritesNothing: a regenerate of a
// reply off the active path, of an owner message, or of a Watchman note is
// stale_retry and writes nothing.
func TestQueryCompose_RegenerateOffThePathWritesNothing(t *testing.T) {
	for what, id := range map[string]string{"off the path": "53", "an owner message": "54", "a note": "56"} {
		t.Run(what, func(t *testing.T) {
			e, _ := newGoalComposeEnv(t)
			branchedGoalChat(t, e)
			_, err := e.d.Exec(`INSERT INTO chat_messages (id, conversation_id, role, text, status, created_at, turn_id, client_key, parent_id)
				VALUES (56, ?, 'assistant', 'goal reached', 'complete', 7, '', 'watchman:goal-reached:1', 55)`, e.conv)
			require.NoError(t, err)
			_, err = e.d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = 56 WHERE id = ?`, e.conv)
			require.NoError(t, err)
			formRefused(t, e, runQuery(t, query(t, "new question", nil, ""), e.goalArgs("t1", "--regenerate", id)...), 7)
		})
	}
}

// TestQueryCompose_EditLeafMovedBeforeStart: a select that takes the edited
// message off the branch between the compose and the start refuses the
// edit (branch_moved) and writes nothing; the owner's pick stays.
func TestQueryCompose_EditLeafMovedBeforeStart(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	branchedGoalChat(t, e)
	t.Setenv(composeLeafBeforeStartEnv, "53")
	text := "edited"
	evs := runQuery(t, query(t, text, ptr(text), ""), e.goalArgs("t1", "--edit", "54")...)
	assert.NotContains(t, eventTypes(evs), chat.EventStarted)
	ev, ok := firstOf(evs, chat.EventError)
	require.True(t, ok, "%+v", evs)
	assert.Equal(t, chat.ReasonBranchMoved, ev.Reason)
	assert.Equal(t, 6, rowCount(t, e.d, e.conv))
	var leaf int64
	require.NoError(t, e.d.QueryRow(`SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?`, e.conv).Scan(&leaf))
	assert.Equal(t, int64(53), leaf)
}

// TestQueryCompose_EditKeepsItsRowsWhenTheProviderFails: the edit's rows are
// committed before the provider is spawned, so a provider that dies at once
// leaves them linked, the reply ended with the error.
func TestQueryCompose_EditKeepsItsRowsWhenTheProviderFails(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	stub := filepath.Join(t.TempDir(), "claude")
	require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\ncat > /dev/null\necho 'provider exploded' >&2\nexit 1\n"), 0o755))
	e.useProvider(t, "claude", stub)
	branchedGoalChat(t, e)
	text := "edited"
	evs := runQuery(t, query(t, text, ptr(text), ""), e.goalArgs("t1", "--edit", "54")...)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	assert.Equal(t, int64(51), parentOf(t, e.d, started.OwnerMessageID))
	var status string
	require.NoError(t, e.d.QueryRow(`SELECT status FROM chat_messages WHERE id = ?`, started.AssistantMessageID).Scan(&status))
	assert.Equal(t, "error", status)
}

// TestOrchestratorQuery_EditRecordsItsOwnTurn: a console edit records a new
// orchestrator_turns row for its new owner message with this turn's own
// access (orchestratorTurnAccess), not the edited turn's.
func TestOrchestratorQuery_EditRecordsItsOwnTurn(t *testing.T) {
	e := newOrchestratorComposeEnv(t, "")
	evs := runQuery(t, query(t, "Hi", ptr("Hi"), ""), e.orchestratorArgs("k1")...)
	first, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	require.NoError(t, os.Remove(filepath.Join(e.capture, "prompt.txt")))

	sent := time.Now().UTC().Format(time.RFC3339)
	evs = runQuery(t, query(t, "Hello", ptr("Hello"), ""), e.orchestratorArgs("k2", "--edit", fmt.Sprint(first.OwnerMessageID),
		"--turn-origin", "phone", "--turn-grants", "none", "--turn-sent-at", sent)...)
	edit, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	assert.Zero(t, parentOf(t, e.d, edit.OwnerMessageID), "a root, as the edited message")
	rec, found, err := db.OrchestratorTurn(e.d, e.conv, "k2")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, edit.OwnerMessageID, rec.OwnerMessageID)
	assert.Equal(t, db.OrchestratorTurnAccess{Origin: "phone", Grants: "none", SentAt: sent}, rec.Access)

	// A regenerate of the edit's reply copies the edit's turn key.
	require.NoError(t, os.Remove(filepath.Join(e.capture, "prompt.txt")))
	evs = runQuery(t, query(t, "Hello", nil, ""), e.orchestratorArgs("k3", "--regenerate", fmt.Sprint(edit.AssistantMessageID))...)
	re, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	assert.Equal(t, edit.OwnerMessageID, parentOf(t, e.d, re.AssistantMessageID))
	rec, found, err = db.OrchestratorTurn(e.d, e.conv, "k3")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, edit.OwnerMessageID, rec.OwnerMessageID)
	assert.Equal(t, "phone", rec.Access.Origin)
}

// TestQueryCompose_WatchmanGoalRegenerateOfAnOlderBranch: a regenerate of a
// reply on the active path that is not the chat's newest (the owner picked an
// older branch back) hangs under that reply's own owner, never under the
// newest reply's, as a Retry would (#3014 D4b, review F1).
func TestQueryCompose_WatchmanGoalRegenerateOfAnOlderBranch(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	branchedGoalChat(t, e)
	_, err := e.d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = 53 WHERE id = ?`, e.conv)
	require.NoError(t, err)
	evs := runQuery(t, query(t, "old question", nil, ""), e.goalArgs("t1", "--regenerate", "53")...)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	assert.Equal(t, int64(52), parentOf(t, e.d, started.AssistantMessageID), "a sibling of the replaced reply")
	assert.NotContains(t, e.captured(t, "prompt.txt"), "new answer", "another branch is not replayed")
}

// TestQueryCompose_EditFilesPrecheckedBeforeTheTurn: an edit sends the edited
// message's files again, so they are checked against the provider with the
// new ones before anything is written: a PDF for codex refuses the edit
// (attachment_unsupported), no row is written and the leaf stays (#3014
// D4b, codex round 1).
func TestQueryCompose_EditFilesPrecheckedBeforeTheTurn(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	e.useProvider(t, "codex", filesCodexStub(t, e.capture))
	branchedGoalChat(t, e)
	pdf, _ := e.pendingFile(t, "plan.pdf", chatstore.AttachmentKind{Class: "pdf", Mime: "application/pdf"}, onePagePDF)
	_, err := e.d.Exec(`UPDATE chat_attachments SET message_id = 54 WHERE id = ?`, pdf)
	require.NoError(t, err)
	text := "edited"
	evs := runQuery(t, query(t, text, ptr(text), ""), e.goalArgs("t1", "--edit", "54")...)
	assert.NotContains(t, eventTypes(evs), chat.EventStarted)
	ev, ok := firstOf(evs, chat.EventError)
	require.True(t, ok, "%+v", evs)
	assert.Equal(t, chat.ReasonAttachmentUnsupported, ev.Reason)
	assert.Equal(t, 6, rowCount(t, e.d, e.conv), "nothing is written")
	var leaf int64
	require.NoError(t, e.d.QueryRow(`SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?`, e.conv).Scan(&leaf))
	assert.Equal(t, int64(55), leaf)
}

// TestQueryCompose_EditWithNothingToSendWritesNothing: an edit that blanks
// the text of a message with no files, with no new files, is refused at the
// compose with its own sentence; nothing is written and the leaf stays
// (#3014 D4b, review F2).
func TestQueryCompose_EditWithNothingToSendWritesNothing(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	branchedGoalChat(t, e)
	evs := runQuery(t, query(t, "", ptr(" "), ""), e.goalArgs("t1", "--edit", "54")...)
	assert.NotContains(t, eventTypes(evs), chat.EventStarted)
	ev, ok := firstOf(evs, chat.EventError)
	require.True(t, ok, "%+v", evs)
	assert.Equal(t, editEmptyMessage, ev.Message)
	assert.NoFileExists(t, filepath.Join(e.capture, "prompt.txt"), "refused at the compose: the provider never ran")
	assert.Equal(t, 6, rowCount(t, e.d, e.conv), "nothing is written")
	var leaf int64
	require.NoError(t, e.d.QueryRow(`SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?`, e.conv).Scan(&leaf))
	assert.Equal(t, int64(55), leaf)
}

// TestQueryCompose_RegenerateOfAQuotaStoppedReplyIsRefused: a regenerate of
// a reply the provider's quota stopped (error or partial) is refused at the
// compose with quotaStoppedMessage, not retryable; the provider never runs
// and nothing is written (provider-fallback.md; #3014 re-review R3).
func TestQueryCompose_RegenerateOfAQuotaStoppedReplyIsRefused(t *testing.T) {
	for _, status := range []string{"error", "partial"} {
		t.Run(status, func(t *testing.T) {
			e, _ := newGoalComposeEnv(t)
			branchedGoalChat(t, e)
			_, err := e.d.Exec(`UPDATE chat_messages SET status = ?, error_code = 'quota_exhausted' WHERE id = 55`, status)
			require.NoError(t, err)
			evs := runQuery(t, query(t, "new question", nil, ""), e.goalArgs("t1", "--regenerate", "55")...)
			assert.NotContains(t, eventTypes(evs), chat.EventStarted)
			ev, ok := firstOf(evs, chat.EventError)
			require.True(t, ok, "%+v", evs)
			assert.Contains(t, ev.Message, "cannot be regenerated")
			assert.False(t, ev.Retryable, "a quota-stopped turn is never replayed")
			assert.NoFileExists(t, filepath.Join(e.capture, "prompt.txt"), "refused at the compose: the provider never ran")
			assert.Equal(t, 6, rowCount(t, e.d, e.conv), "nothing is written")
		})
	}
}

// TestQueryCompose_GoalRetryOfAQuotaStoppedReplyIsRefused: a goal chat
// Retry whose newest reply the provider's quota stopped is refused at the
// compose like the regenerate above, worded for a Retry: not retryable, the
// provider never runs, nothing is written.
func TestQueryCompose_GoalRetryOfAQuotaStoppedReplyIsRefused(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	branchedGoalChat(t, e)
	_, err := e.d.Exec(`UPDATE chat_messages SET status = 'error', error_code = 'quota_exhausted' WHERE id = 55`)
	require.NoError(t, err)
	evs := runQuery(t, query(t, "new question", nil, ""), e.goalArgs("t1", "--expect-reply", "55")...)
	assert.NotContains(t, eventTypes(evs), chat.EventStarted)
	ev, ok := firstOf(evs, chat.EventError)
	require.True(t, ok, "%+v", evs)
	assert.Contains(t, ev.Message, "cannot be retried")
	assert.False(t, ev.Retryable, "a quota-stopped turn is never replayed")
	assert.NoFileExists(t, filepath.Join(e.capture, "prompt.txt"), "refused at the compose: the provider never ran")
	assert.Equal(t, 6, rowCount(t, e.d, e.conv), "nothing is written")
}

// TestPrecheckQueryFiles_EditOfADeletedChatIsNotFound: the chat is deleted
// (its files go with it) between the precheck's read of an edit's resent
// files and their check, with no new --attachment: the refusal is
// not_found, as the start would answer, not attachment_unsupported. While
// the chat stays, the same file is attachment_unsupported (#3014 D4b, codex
// re-review 1).
func TestPrecheckQueryFiles_EditOfADeletedChatIsNotFound(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	branchedGoalChat(t, e)
	img, _ := e.pendingFile(t, "shot.png", chatstore.AttachmentKind{Class: "image", Mime: "image/png"}, onePixelPNG)
	_, err := e.d.Exec(`UPDATE chat_attachments SET message_id = 54 WHERE id = ?`, img)
	require.NoError(t, err)
	saved, savedFiles, savedEdit, read := aiFlagConversation, aiFlagAttachments, aiFlagEdit, editedQueryFiles
	t.Cleanup(func() {
		aiFlagConversation, aiFlagAttachments, aiFlagEdit, editedQueryFiles = saved, savedFiles, savedEdit, read
	})
	aiFlagConversation, aiFlagAttachments, aiFlagEdit = e.conv, nil, 54

	var refusal *composeRefusal
	require.ErrorAs(t, precheckQueryFiles(context.Background(), e.dbPath, noFilesProvider{}), &refusal)
	assert.Equal(t, chat.ReasonAttachmentUnsupported, refusal.event.Reason)

	editedQueryFiles = func(ctx context.Context, d *db.DB, conv, id int64) ([]chat.Attachment, error) {
		files, err := read(ctx, d, conv, id)
		_, delErr := e.d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, conv)
		require.NoError(t, delErr)
		return files, err
	}
	require.ErrorAs(t, precheckQueryFiles(context.Background(), e.dbPath, noFilesProvider{}), &refusal)
	assert.Equal(t, chat.ReasonNotFound, refusal.event.Reason)
}

// TestPrecheckQueryFiles_FailedChatLookupIsAnError: the chat recheck after a
// failed file check cannot read the database: its error is returned, never
// attachment_unsupported or not_found (review-rules §9; #3014 D4b, codex
// re-review 2).
func TestPrecheckQueryFiles_FailedChatLookupIsAnError(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	branchedGoalChat(t, e)
	img, _ := e.pendingFile(t, "shot.png", chatstore.AttachmentKind{Class: "image", Mime: "image/png"}, onePixelPNG)
	_, err := e.d.Exec(`UPDATE chat_attachments SET message_id = 54 WHERE id = ?`, img)
	require.NoError(t, err)
	saved, savedFiles, savedEdit, read := aiFlagConversation, aiFlagAttachments, aiFlagEdit, editedQueryFiles
	t.Cleanup(func() {
		aiFlagConversation, aiFlagAttachments, aiFlagEdit, editedQueryFiles = saved, savedFiles, savedEdit, read
	})
	aiFlagConversation, aiFlagAttachments, aiFlagEdit = e.conv, nil, 54
	editedQueryFiles = func(ctx context.Context, d *db.DB, conv, id int64) ([]chat.Attachment, error) {
		files, err := read(ctx, d, conv, id)
		require.NoError(t, d.Close(), "the recheck's lookup then fails")
		return files, err
	}
	err = precheckQueryFiles(context.Background(), e.dbPath, noFilesProvider{})
	require.Error(t, err)
	var refusal *composeRefusal
	assert.False(t, errors.As(err, &refusal), "a failed lookup is no refusal: %v", err)
	assert.Contains(t, err.Error(), "rechecking the chat")
}

// TestQueryCompose_BlankEditOfAMessageWithFiles: an edit that blanks the
// text of a message with files is accepted (the Mac's composer sends it, #3014
// D7b fix round 1): it runs, its owner row is a sibling of the edited one
// with no text and the edited message's file goes with it.
func TestQueryCompose_BlankEditOfAMessageWithFiles(t *testing.T) {
	e, _ := newGoalComposeEnv(t)
	e.useProvider(t, "codex", filesCodexStub(t, e.capture))
	branchedGoalChat(t, e)
	img, _ := e.pendingFile(t, "shot.png", chatstore.AttachmentKind{Class: "image", Mime: "image/png"}, onePixelPNG)
	_, err := e.d.Exec(`UPDATE chat_attachments SET message_id = 54 WHERE id = ?`, img)
	require.NoError(t, err)
	evs := runQuery(t, query(t, "", ptr(""), ""), e.goalArgs("t1", "--edit", "54")...)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%+v", evs)
	assert.Equal(t, int64(51), parentOf(t, e.d, started.OwnerMessageID), "a sibling of the edited message")
	var text string
	require.NoError(t, e.d.QueryRow(`SELECT text FROM chat_messages WHERE id = ?`, started.OwnerMessageID).Scan(&text))
	assert.Empty(t, text, "the new owner row keeps no words")
	var linked int
	require.NoError(t, e.d.QueryRow(`SELECT COUNT(*) FROM chat_attachments WHERE message_id = ?`, started.OwnerMessageID).Scan(&linked))
	assert.Equal(t, 1, linked, "the edited message's file is sent again")
	assert.FileExists(t, filepath.Join(e.capture, "image-1"))
}
