package chatengine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rivo/uniseg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// feedActionOf reads conv's feed with one assistant message of turn "t1" and
// one agent action of that turn, inserted with the given columns.
func feedActionOf(t *testing.T, external int, errText, resultJSON, argsJSON string) FeedAction {
	t.Helper()
	return feedActionRow(t, "create_jira_issue", "main", external, errText, resultJSON, argsJSON)
}

func feedActionRow(t *testing.T, tool, surface string, external int, errText, resultJSON, argsJSON string) FeedAction {
	t.Helper()
	d := openDB(t)
	conv := newConversation(t, d)
	addTurnAnswer(t, d, conv)
	_, err := d.Exec(`INSERT INTO agent_actions (tool, external, args_json, surface, conversation_id, turn_id, status, result_json, error)
		VALUES (?, ?, ?, ?, ?, 't1', 'applied', ?, ?)`, tool, external, argsJSON, surface, conv, resultJSON, errText)
	require.NoError(t, err)
	return onlyAction(t, d, conv)
}

// addTurnAnswer gives conv one assistant message of turn "t1" as its leaf.
func addTurnAnswer(t *testing.T, d *db.DB, conv int64) {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id)
		VALUES (?, 'assistant', 'I propose an issue.', 1, 't1')`, conv)
	require.NoError(t, err)
	msg, _ := res.LastInsertId()
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, msg, conv)
	require.NoError(t, err)
}

func onlyAction(t *testing.T, d *db.DB, conv int64) FeedAction {
	t.Helper()
	f, err := ReadFeed(context.Background(), d, conv, 0, time.Unix(10, 0), nil)
	require.NoError(t, err)
	require.Len(t, f.Actions, 1)
	return f.Actions[0]
}

// TestChatengine_FeedActionCarriesCardFields: the feed action carries what
// the approval card reads beyond the args (ask #1409): external, the row's
// error, the result's card keys and the turn.
func TestChatengine_FeedActionCarriesCardFields(t *testing.T) {
	a := feedActionOf(t, 1, "boom",
		`{"url":"https://example.com/acme-1","label":"ACME-1","warning":"mirror failed"}`, `{"summary":"x"}`)
	assert.True(t, a.External)
	assert.Equal(t, "boom", a.Error)
	assert.Equal(t, "https://example.com/acme-1", a.Result["url"])
	assert.Equal(t, "ACME-1", a.Result["label"])
	assert.Equal(t, "mirror failed", a.Result["warning"])
	assert.Equal(t, "t1", a.TurnID)
	assert.True(t, a.ArgsComplete)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(approvalPart(a).Payload, &payload))
	assert.Equal(t, true, payload["external"])
	assert.Equal(t, "boom", payload["error"])
	assert.Equal(t, "t1", payload["turn_id"])
	assert.Equal(t, true, payload["args_complete"])
	assert.Equal(t, map[string]any{"url": "https://example.com/acme-1", "label": "ACME-1", "warning": "mirror failed"},
		payload["result"])
}

// TestChatengine_FeedActionResultKeepsOnlyCardKeys: a result key the card
// does not show never leaves the Mac, and each value is clipped to 512 bytes.
func TestChatengine_FeedActionResultKeepsOnlyCardKeys(t *testing.T) {
	long := strings.Repeat("é", 2048) // 4 KB
	a := feedActionOf(t, 0, "", `{"label":"`+long+`","token":"secret","target_id":7,"version":3}`, `{}`)
	assert.NotContains(t, a.Result, "token")
	assert.LessOrEqual(t, len(a.Result["label"]), 512)
	assert.True(t, strings.HasPrefix(long, a.Result["label"]), "clipped on a rune boundary")
	assert.Equal(t, "7", a.Result["target_id"])
	assert.Equal(t, "3", a.Result["version"])
	assert.False(t, a.External)
	assert.Empty(t, a.Error)

	none := feedActionOf(t, 0, "", "", `{}`)
	assert.Nil(t, none.Result, "no result: no key on the wire")
}

// TestChatengine_FeedActionArgsCompleteFalseWhenClipped: args past the
// display cap reach the phone clipped, so the card offers no editor.
func TestChatengine_FeedActionArgsCompleteFalseWhenClipped(t *testing.T) {
	big := feedActionOf(t, 1, "", "", `{"text":"`+strings.Repeat("a", tools.MaxArgsDisplay)+`"}`)
	assert.False(t, big.ArgsComplete)
	small := feedActionOf(t, 1, "", "", `{"text":"hi"}`)
	assert.True(t, small.ArgsComplete)
}

// TestChatengine_ClippedArtifactEditCarriesNoDigest: an artifact edit is
// approved word for word, so one the feed had to clip carries no args digest
// (AGENT-07): a phone of any build offers no Approve on a card without one. An
// edit that fits, and another tool's clipped args, keep theirs.
func TestChatengine_ClippedArtifactEditCarriesNoDigest(t *testing.T) {
	edit := func(text string) (FeedAction, string) {
		args := `{"key":"plan","base_version":1,"edits":[{"old_text":"a","new_text":"` + text + `"}]}`
		d := openDB(t)
		conv := newConversation(t, d)
		addTurnAnswer(t, d, conv)
		_, err := d.Exec(`INSERT INTO agent_actions (tool, args_json, surface, conversation_id, turn_id, status)
			VALUES (?, ?, 'main', ?, 't1', 'pending')`, tools.ArtifactEditTool, args, conv)
		require.NoError(t, err)
		return onlyAction(t, d, conv), args
	}
	digestOf := func(a FeedAction) any {
		var payload map[string]any
		require.NoError(t, json.Unmarshal(approvalPart(a).Payload, &payload))
		require.Contains(t, payload, "args_sha256")
		return payload["args_sha256"]
	}

	whole, args := edit("b")
	assert.True(t, whole.ArgsComplete)
	assert.Equal(t, tools.ArgsSHA256(args), whole.ArgsSHA256)
	assert.Equal(t, whole.ArgsSHA256, digestOf(whole))

	clipped, _ := edit(strings.Repeat("b", tools.MaxArgsDisplay))
	assert.False(t, clipped.ArgsComplete)
	assert.Empty(t, clipped.ArgsSHA256)
	assert.Empty(t, digestOf(clipped))

	other := `{"text":"` + strings.Repeat("a", tools.MaxArgsDisplay) + `"}`
	assert.Equal(t, tools.ArgsSHA256(other), feedActionOf(t, 1, "", "", other).ArgsSHA256)
}

// TestChatengine_FeedActionErrorClippedToLabel: a tool failure's error (a
// whole API body) leaves the Mac clipped to maxLabel, in the flat action and
// the approval part alike.
func TestChatengine_FeedActionErrorClippedToLabel(t *testing.T) {
	long := "jira said no: " + strings.Repeat("x", 5000)
	a := feedActionOf(t, 1, long, "", `{}`)
	assert.LessOrEqual(t, uniseg.GraphemeClusterCount(a.Error), maxLabel)
	assert.True(t, strings.HasPrefix(a.Error, "jira said no: "))
	var payload map[string]any
	require.NoError(t, json.Unmarshal(approvalPart(a).Payload, &payload))
	assert.Equal(t, a.Error, payload["error"])
}

// TestChatengine_FeedActionResultEdges: a url past the value cap is dropped
// (a cut link would open somewhere else); a result that is not a JSON object
// yields none; args that are not JSON are shown as stored and whole.
func TestChatengine_FeedActionResultEdges(t *testing.T) {
	longURL := "https://example.com/acme-1?q=" + strings.Repeat("a", 600)
	a := feedActionOf(t, 0, "", `{"url":"`+longURL+`","label":"ACME-1"}`, `{}`)
	assert.NotContains(t, a.Result, "url")
	assert.Equal(t, "ACME-1", a.Result["label"])
	for _, bad := range []string{"not json", `[1,2]`, `"x"`} {
		assert.Nil(t, feedActionOf(t, 0, "", bad, `{}`).Result, bad)
	}
	raw := feedActionOf(t, 0, "", "", "not json")
	assert.Equal(t, "not json", raw.ArgsDisplay)
	assert.True(t, raw.ArgsComplete)
}

// TestChatengine_FeedActionCarriesDismissedAt: a dismissed session call's
// dismissed_at reaches the feed and its approval part (mobile Inbox spec
// §12.9), so the phone stops offering Dismiss; a row not dismissed sends
// none.
func TestChatengine_FeedActionCarriesDismissedAt(t *testing.T) {
	a := feedActionOf(t, 1, "", "", `{"summary":"x"}`)
	assert.Empty(t, a.DismissedAt)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(approvalPart(a).Payload, &payload))
	assert.NotContains(t, payload, "dismissed_at")

	d := openDB(t)
	conv := newConversation(t, d)
	res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id)
		VALUES (?, 'assistant', 'I ran a connector.', 1, 't1')`, conv)
	require.NoError(t, err)
	msg, _ := res.LastInsertId()
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, msg, conv)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO agent_actions (tool, args_json, surface, conversation_id, turn_id, status, error, dismissed_at)
		VALUES ('claude_ai_connector_call', '{}', 'main', ?, 't1', 'failed',
		'session ended while the call ran; outcome unknown', '2026-11-18T09:00:00Z')`, conv)
	require.NoError(t, err)
	a = onlyAction(t, d, conv)
	assert.Equal(t, "2026-11-18T09:00:00Z", a.DismissedAt)
	require.NoError(t, json.Unmarshal(approvalPart(a).Payload, &payload))
	assert.Equal(t, "2026-11-18T09:00:00Z", payload["dismissed_at"])
	// The connector call's class rides with its name (harness modules).
	assert.Equal(t, "connector_call", a.ToolClass)
	assert.Equal(t, "connector_call", payload["tool_class"])
}

// TestChatengine_FeedActionWithoutClassHasNoToolClass: a tool with no class
// carries no tool_class key (the phone then reads the name, as today).
func TestChatengine_FeedActionWithoutClassHasNoToolClass(t *testing.T) {
	a := feedActionOf(t, 1, "", "", `{"summary":"x"}`)
	assert.Empty(t, a.ToolClass)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(approvalPart(a).Payload, &payload))
	assert.NotContains(t, payload, "tool_class")
}

// TestChatengine_FeedActionCarriesTheRuleOutcome: an Allow always press's
// outcome on a built-in call (#2595) reaches the phone's card — the rule
// saved, or why it was not — while the call's own result stays on the Mac.
func TestChatengine_FeedActionCarriesTheRuleOutcome(t *testing.T) {
	a := feedActionOf(t, 1, "", `{"rule_error":"adding chat tool rule: disk full","result":{"stdout":"x"}}`, `{}`)
	assert.Equal(t, map[string]string{"rule_error": "adding chat tool rule: disk full"}, a.Result)
	a = feedActionOf(t, 1, "", `{"rule":"saved"}`, `{}`)
	assert.Equal(t, map[string]string{"rule": "saved"}, a.Result)
}

// TestChatengine_FeedActionCarriesWhatWasReplaced: a Watchman goal chat
// write's card on the phone shows what it overwrote (#2986) — the
// instruction as is, the goal and its criteria as one line; nothing when
// nothing was replaced.
func TestChatengine_FeedActionCarriesWhatWasReplaced(t *testing.T) {
	a := feedActionOf(t, 1, "", `{"scope":"session","ref_id":4,"previous":"keep the tests green"}`, `{}`)
	assert.Equal(t, map[string]string{"previous": "keep the tests green"}, a.Result)
	a = feedActionOf(t, 1, "", `{"target_id":3,"revision":2,"previous":{"goal":"Ship billing","criteria":["tests pass","lint clean"]}}`, `{}`)
	assert.Equal(t, map[string]string{"target_id": "3", "previous": "Ship billing — done when: tests pass; lint clean"}, a.Result)
	a = feedActionOf(t, 1, "", `{"target_id":3,"revision":1,"previous":{"goal":"","criteria":[]}}`, `{}`)
	assert.Equal(t, map[string]string{"target_id": "3"}, a.Result)
	a = feedActionOf(t, 1, "", `{"scope":"target","ref_id":3,"previous":""}`, `{}`)
	assert.Nil(t, a.Result)
}

// TestChatengine_FeedActionCarriesTheReplacedTasks: the task list a criterion
// had before is the "Was:" text on the phone and in the strip; no list, none.
func TestChatengine_FeedActionCarriesTheReplacedTasks(t *testing.T) {
	const tool = "watchman_criterion_tasks"
	result := `{"criterion":1,"target_ids":[7],"previous":[4,5]}`
	assert.Equal(t, map[string]string{"previous": "#4, #5"}, feedActionRow(t, tool, "watchman", 0, "", result, `{}`).Result)
	assert.Equal(t, "#4, #5", ResultPrevious(tool, "watchman", result))
	empty := `{"criterion":1,"target_ids":[7],"previous":[]}`
	assert.Nil(t, feedActionRow(t, tool, "watchman", 0, "", empty, `{}`).Result)
	assert.Empty(t, ResultPrevious(tool, "watchman", empty))
	assert.Empty(t, ResultPrevious(tool, "main", result), "the goal chat's own")
}

// TestChatengine_FeedActionCarriesTheCloseLine: a done close's result line
// reaches the phone's card (spec 2026-12-13-watchman-chat-session-control §7).
func TestChatengine_FeedActionCarriesTheCloseLine(t *testing.T) {
	for _, tool := range []string{"close_session", "stop_session", "restart_session", "start_project_session",
		"message_session", "answer_ask"} {
		a := feedActionRow(t, tool, "watchman", 0, "", `{"line":"Closed #12: worktree removed"}`, `{}`)
		assert.Equal(t, map[string]string{"line": "Closed #12: worktree removed"}, a.Result, tool)
		assert.Equal(t, "watchman", a.Surface, "the phone names the retry note by the row's surface")
	}
}

// TestChatengine_FeedActionKeepsLineToTheGoalChat: a connector tool's or
// another surface's `line` never reaches a card.
func TestChatengine_FeedActionKeepsLineToTheGoalChat(t *testing.T) {
	a := feedActionRow(t, "claude_ai_connector_call", "main", 0, "", `{"line":"from outside"}`, `{}`)
	assert.Empty(t, a.Result)
	a = feedActionRow(t, "close_session", "orchestrator", 0, "", `{"line":"from the console"}`, `{}`)
	assert.Empty(t, a.Result)
	a = feedActionRow(t, "create_jira_issue", "watchman", 0, "", `{"line":"not a session tool"}`, `{}`)
	assert.Empty(t, a.Result)
}

// TestChatengine_FeedActionClipsALongPrevious: a long previous is clipped as
// text at maxResultValueBytes on a rune boundary; a goal object is rendered
// to text before the clip, so no half of its JSON reaches the card.
func TestChatengine_FeedActionClipsALongPrevious(t *testing.T) {
	long := strings.Repeat("é", maxResultValueBytes) // 2 bytes a rune
	a := feedActionOf(t, 1, "", `{"scope":"session","ref_id":4,"previous":"`+long+`"}`, `{}`)
	got := a.Result["previous"]
	assert.LessOrEqual(t, len(got), maxResultValueBytes)
	assert.True(t, utf8.ValidString(got))
	assert.True(t, strings.HasSuffix(got, "…"), "a cut value is marked")
	assert.Equal(t, long[:len(got)-len("…")]+"…", got)
	a = feedActionOf(t, 1, "", `{"target_id":3,"previous":{"goal":"`+long+`","criteria":["tests pass"]}}`, `{}`)
	got = a.Result["previous"]
	assert.LessOrEqual(t, len(got), maxResultValueBytes)
	assert.True(t, utf8.ValidString(got))
	assert.True(t, strings.HasSuffix(got, "…"))
	exact := strings.Repeat("a", maxResultValueBytes)
	a = feedActionOf(t, 1, "", `{"scope":"session","ref_id":4,"previous":"`+exact+`"}`, `{}`)
	assert.Equal(t, exact, a.Result["previous"], "a value that fits is not marked")
	assert.NotContains(t, got, `{`, "text, not cut JSON")
	assert.True(t, strings.HasPrefix(got, "éé"))
}

// TestChatengine_ApprovalPartCarriesTheRowsSurface: the phone names the retry
// note by the part's surface; an empty one is left out (an older client).
func TestChatengine_ApprovalPartCarriesTheRowsSurface(t *testing.T) {
	for _, surface := range []string{"watchman", "orchestrator"} {
		a := feedActionRow(t, "message_session", surface, 0, "", `{}`, `{}`)
		var payload map[string]any
		require.NoError(t, json.Unmarshal(approvalPart(a).Payload, &payload))
		assert.Equal(t, surface, payload["surface"])
	}
	var payload map[string]any
	require.NoError(t, json.Unmarshal(approvalPart(FeedAction{ID: 1, Tool: "x"}).Payload, &payload))
	assert.NotContains(t, payload, "surface")
}
