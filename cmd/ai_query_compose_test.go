package cmd

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/inboxtune"
	"watchtower/internal/instructions"
	"watchtower/internal/orchestrator"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/tools"
)

// composeLockWaitEnv sets a CLI subprocess's composeLockWait (TestMain).
const composeLockWaitEnv = "WATCHTOWER_TEST_COMPOSE_LOCK_WAIT"

// composeDeleteBeforeStartEnv makes a CLI subprocess delete its chat after
// compose, before the start commit (TestMain).
const composeDeleteBeforeStartEnv = "WATCHTOWER_TEST_COMPOSE_DELETE_BEFORE_START"

// composeLeafBeforeStartEnv makes a CLI subprocess move its chat's leaf to
// the row it names after compose, before the start commit (TestMain), as a
// select landing in between.
const composeLeafBeforeStartEnv = "WATCHTOWER_TEST_COMPOSE_LEAF_BEFORE_START"

// composeNoteBeforeStartEnv makes a CLI subprocess write a Watchman note
// (linked under the leaf, as every note writer links it) into its chat after
// compose, before the start commit (TestMain).
const composeNoteBeforeStartEnv = "WATCHTOWER_TEST_COMPOSE_NOTE_BEFORE_START"

// composeEnv is a workspace with one Inbox Tune chat (folder 3) and a
// claude stub that saves the system prompt and the prompt it got
// (capture/system.txt, capture/prompt.txt). With a release FIFO the stub
// waits for one line on it before it answers.
type composeEnv struct {
	dir, dbPath, cfg, capture string
	d                         *db.DB
	conv                      int64
	release                   *os.File      // the FIFO's test end; nil = the stub answers at once
	ready                     *bufio.Reader // the stub's "ready" line: it runs (exec'd) and waits on release
}

func newComposeEnv(t *testing.T, blocking bool) *composeEnv {
	t.Helper()
	policytest.Set(t, nil)
	t.Setenv("HOME", t.TempDir())
	t.Setenv(composeLockWaitEnv, "0s")
	e := &composeEnv{dir: t.TempDir()}
	e.dbPath = filepath.Join(e.dir, "wt.db")
	e.capture = filepath.Join(e.dir, "capture")
	require.NoError(t, os.MkdirAll(e.capture, 0o700))
	d, err := db.Open(e.dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { d.Close() })
	e.d = d
	e.conv = e.newChat(t, "inbox_tuning", "3")
	fifo := ""
	if blocking {
		fifo = filepath.Join(e.dir, "release")
		require.NoError(t, syscall.Mkfifo(fifo, 0o600))
		// O_RDWR never blocks on a FIFO, and the open end keeps a written
		// line until the stub reads it.
		e.release, err = os.OpenFile(fifo, os.O_RDWR, 0)
		require.NoError(t, err)
		t.Cleanup(func() { _ = e.release.Close() })
		require.NoError(t, syscall.Mkfifo(fifo+"-ready", 0o600))
		readyEnd, err := os.OpenFile(fifo+"-ready", os.O_RDWR, 0)
		require.NoError(t, err)
		t.Cleanup(func() { _ = readyEnd.Close() })
		e.ready = bufio.NewReader(readyEnd)
	}
	e.cfg = filepath.Join(e.dir, "config.yaml")
	require.NoError(t, os.WriteFile(e.cfg, fmt.Appendf(nil, `active_workspace: test-ws
workspaces:
  test-ws:
    slack_token: "xoxp-test-token"
claude_path: %q
ai:
  provider: claude
`, composeClaudeStub(t, e.capture, fifo)), 0o600))
	return e
}

// composeClaudeStub is v2ClaudeStub's answer, after it saved what it got.
func composeClaudeStub(t *testing.T, capture, fifo string) string {
	t.Helper()
	jsonl := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"s"}`,
		`{"type":"assistant","message":{"model":"claude-x","content":[{"type":"text","text":"Found it."}]}}`,
		`{"type":"result","subtype":"success","result":"Found it.","session_id":"s","usage":{"input_tokens":40,"output_tokens":7}}`,
	}, "\n")
	wait := ""
	if fifo != "" {
		wait = fmt.Sprintf("echo ready > %q\nread _go < %q\n", fifo+"-ready", fifo)
	}
	script := fmt.Sprintf(`#!/bin/sh
while [ $# -gt 0 ]; do
  if [ "$1" = "--system-prompt-file" ]; then cat "$2" > %[1]q/system.txt; fi
  shift
done
cat > %[1]q/prompt.txt
%[2]scat <<'__EOF__'
%[3]s
__EOF__
`, capture, wait, jsonl)
	path := filepath.Join(t.TempDir(), "claude")
	require.NoError(t, os.WriteFile(path, []byte(script), 0o755))
	return path
}

func (e *composeEnv) newChat(t *testing.T, contextType, contextID string) int64 {
	t.Helper()
	res, err := e.d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, ?, 1, 1)`, contextType, contextID)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func (e *composeEnv) args(conv int64, turn string, extra ...string) []string {
	return append([]string{"ai", "query", "--config", e.cfg, "--db-path", e.dbPath, "--events", "v2", "--prompt-stdin",
		"--persist", "--conversation", fmt.Sprint(conv), "--turn", turn, "--compose", "inbox_tuning"}, extra...)
}

func (e *composeEnv) captured(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(e.capture, name))
	require.NoError(t, err)
	return string(b)
}

// query is the --prompt-stdin object; ownerText nil = a Retry.
func query(t *testing.T, prompt string, ownerText *string, systemPrompt string) []byte {
	t.Helper()
	q := map[string]any{"prompt": prompt}
	if ownerText != nil {
		q["owner_text"] = *ownerText
	}
	if systemPrompt != "" {
		q["system_prompt"] = systemPrompt
	}
	b, err := json.Marshal(q)
	require.NoError(t, err)
	return b
}

// runQuery runs `ai query` to its end and returns its events.
func runQuery(t *testing.T, stdin []byte, args ...string) []chat.Event {
	t.Helper()
	p := startCLI(t, args...)
	_, err := p.stdin.Write(stdin)
	require.NoError(t, err)
	require.NoError(t, p.stdin.Close())
	var evs []chat.Event
	for line := range p.lines {
		var e chat.Event
		require.NoError(t, json.Unmarshal([]byte(line), &e), line)
		evs = append(evs, e)
	}
	_ = p.wait()
	return evs
}

func eventTypes(evs []chat.Event) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return out
}

func firstOf(evs []chat.Event, typ string) (chat.Event, bool) {
	for _, e := range evs {
		if e.Type == typ {
			return e, true
		}
	}
	return chat.Event{}, false
}

func rowCount(t *testing.T, d *db.DB, conv int64) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ?`, conv).Scan(&n))
	return n
}

func ptr(s string) *string { return &s }

// refusedBeforeStart: an error line, no started, nothing written.
func refusedBeforeStart(t *testing.T, e *composeEnv, evs []chat.Event) chat.Event {
	t.Helper()
	assert.NotContains(t, eventTypes(evs), chat.EventStarted)
	errEv, ok := firstOf(evs, chat.EventError)
	require.True(t, ok, "an error line: %v", eventTypes(evs))
	assert.Zero(t, rowCount(t, e.d, e.conv), "nothing is written")
	return errEv
}

func TestQueryCompose_NeedsPersist(t *testing.T) {
	e := newComposeEnv(t, false)
	args := e.args(e.conv, "t1")
	var noPersist []string
	for _, a := range args {
		if a != "--persist" {
			noPersist = append(noPersist, a)
		}
	}
	evs := runQuery(t, query(t, "Hi", nil, ""), noPersist...)
	ev := refusedBeforeStart(t, e, evs)
	assert.Contains(t, ev.Message, "--compose needs --persist")
}

func TestQueryCompose_OnlyInboxTuning(t *testing.T) {
	e := newComposeEnv(t, false)
	args := e.args(e.conv, "t1")
	args[len(args)-1] = "tuning"
	ev := refusedBeforeStart(t, e, runQuery(t, query(t, "Hi", ptr("Hi"), ""), args...))
	assert.Contains(t, ev.Message, "--compose takes only inbox_tuning")
	// Tools on another surface are refused too.
	ev = refusedBeforeStart(t, e, runQuery(t, query(t, "Hi", ptr("Hi"), ""),
		e.args(e.conv, "t1", "--tools", "chat", "--surface", "main")...))
	assert.Contains(t, ev.Message, "--surface inbox_tuning")
}

// TestQueryCompose_RefusesASystemPromptOnStdin: the composed turn's system
// prompt is Go's; one on stdin is refused before anything is written.
func TestQueryCompose_RefusesASystemPromptOnStdin(t *testing.T) {
	e := newComposeEnv(t, false)
	ev := refusedBeforeStart(t, e, runQuery(t, query(t, "Hi", ptr("Hi"), "You are something else."), e.args(e.conv, "t1")...))
	assert.Contains(t, ev.Message, "system prompt")
}

// TestQueryCompose_RefusesANonTuneConversation: a target chat, or a gone
// one, is not a Tune chat: reason not_found on code internal, nothing
// written, and no lock file made — checked before the lock, so a turn id
// already in another chat is not turn_exists.
func TestQueryCompose_RefusesANonTuneConversation(t *testing.T) {
	e := newComposeEnv(t, false)
	target := e.newChat(t, "target", "3")
	_, err := e.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', 'Hi', 1, 't1')`, target)
	require.NoError(t, err)
	for _, conv := range []int64{target, 999} {
		evs := runQuery(t, query(t, "Hi", ptr("Hi"), ""), e.args(conv, "t1")...)
		assert.NotContains(t, eventTypes(evs), chat.EventStarted)
		ev, ok := firstOf(evs, chat.EventError)
		require.True(t, ok)
		assert.Equal(t, chat.CodeInternal, ev.Code)
		assert.Equal(t, chat.ReasonNotFound, ev.Reason, "conversation %d", conv)
		assert.Contains(t, ev.Message, inboxtune.ErrNotATuneChat.Error())
	}
	assert.Equal(t, 1, rowCount(t, e.d, target))
	assert.NoDirExists(t, filepath.Join(e.dir, chatstore.TurnLocksDirName), "no lock file for another chat")
}

// TestQueryCompose_NeedsPromptStdin: the owner's text rides --prompt-stdin;
// a positional prompt (no owner_text) would run as a Retry.
func TestQueryCompose_NeedsPromptStdin(t *testing.T) {
	e := newComposeEnv(t, false)
	var args []string
	for _, a := range e.args(e.conv, "t1") {
		if a != "--prompt-stdin" {
			args = append(args, a)
		}
	}
	ev := refusedBeforeStart(t, e, runQuery(t, nil, append(args, "Hi")...))
	assert.Contains(t, ev.Message, "--compose needs --prompt-stdin")
}

// TestQueryCompose_RefusesAFolderToRead: a Tune turn reads no folder.
func TestQueryCompose_RefusesAFolderToRead(t *testing.T) {
	e := newComposeEnv(t, false)
	for _, flag := range [][]string{{"--read-folder", e.dir}, {"--read-folder-ask", "0"}, {"--read-folder-round", "1"}} {
		ev := refusedBeforeStart(t, e, runQuery(t, query(t, "Hi", ptr("Hi"), ""), e.args(e.conv, "t1", flag...)...))
		assert.Contains(t, ev.Message, "reads no folder", flag[0])
	}
}

// TestQueryCompose_ToolsNeedTheConversationsFolder: a tool-bearing turn
// must name the conversation's folder; without --context-id its tools
// would read an empty binding.
func TestQueryCompose_ToolsNeedTheConversationsFolder(t *testing.T) {
	e := newComposeEnv(t, false)
	ev := refusedBeforeStart(t, e, runQuery(t, query(t, "Hi", ptr("Hi"), ""),
		e.args(e.conv, "t1", "--tools", "chat", "--surface", "inbox_tuning", "--context-type", "inbox_tuning")...))
	assert.Contains(t, ev.Message, "--context-id")
}

// TestQueryCompose_SymlinkedDBPathSharesTheLock: a child handed the
// database through a symlinked folder locks the same lock file inode as one
// handed the real path, so no path canonicalisation is needed.
func TestQueryCompose_SymlinkedDBPathSharesTheLock(t *testing.T) {
	e := newComposeEnv(t, false)
	holdTurnLock(t, e, e.conv)
	link := filepath.Join(t.TempDir(), "ws")
	require.NoError(t, os.Symlink(e.dir, link))
	args := e.args(e.conv, "t1")
	for i, a := range args {
		if a == e.dbPath {
			args[i] = filepath.Join(link, "wt.db")
		}
	}
	ev := refusedBeforeStart(t, e, runQuery(t, query(t, "Hi", ptr("Hi"), ""), args...))
	assert.Equal(t, chat.ReasonConversationBusy, ev.Reason)
}

// TestQueryCompose_ContextFlagsMustMatchTheConversation: the tools bracket's
// context flags name the conversation's own folder, or the turn is refused.
func TestQueryCompose_ContextFlagsMustMatchTheConversation(t *testing.T) {
	e := newComposeEnv(t, false)
	ev := refusedBeforeStart(t, e, runQuery(t, query(t, "Hi", ptr("Hi"), ""),
		e.args(e.conv, "t1", "--tools", "chat", "--surface", "inbox_tuning", "--context-type", "inbox_tuning", "--context-id", "4")...))
	assert.Contains(t, ev.Message, "--context-id")
}

func ownerInstructionsRun(t *testing.T) (system, slot string) {
	t.Helper()
	e := newComposeEnv(t, false)
	require.NoError(t, e.d.SetOwnerInstruction(db.InstructionChat, "Answer in one line."))
	g, err := e.d.GetOwnerInstructions()
	require.NoError(t, err)
	slot = instructions.ChatSlot(g)
	evs := runQuery(t, query(t, "Hi", ptr("Hi"), ""), e.args(e.conv, "t1", "--owner-instructions")...)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%v", evs)
	return e.captured(t, "system.txt"), slot
}

// TestQueryCompose_OwnerInstructionsReachTheSystemPrompt: compose applies
// --owner-instructions itself (workbench.md, ask #522): the generic step
// runs only for a stdin system prompt, which compose forbids.
func TestQueryCompose_OwnerInstructionsReachTheSystemPrompt(t *testing.T) {
	system, slot := ownerInstructionsRun(t)
	assert.True(t, strings.HasPrefix(system, inboxtune.SystemPrompt(false)), "the draft-only Tune prompt (no --tools)")
	assert.Contains(t, system, slot)
}

// TestQueryCompose_OwnerInstructionsAppearOnce: the generic step is skipped
// under --compose, so the slot is appended once.
func TestQueryCompose_OwnerInstructionsAppearOnce(t *testing.T) {
	system, slot := ownerInstructionsRun(t)
	assert.Equal(t, 1, strings.Count(system, "Answer in one line."), system)
	assert.Equal(t, inboxtune.SystemPrompt(false)+"\n\n"+slot, system)
}

// TestQueryCompose_RetryWritesNoOwnerRow: a Retry (no owner_text) writes
// only its reply; the retried message is the turn's text, not replayed.
func TestQueryCompose_RetryWritesNoOwnerRow(t *testing.T) {
	e := newComposeEnv(t, false)
	_, err := e.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, status)
		VALUES (?, 'user', 'Hi', 1, 't0', 'complete'), (?, 'assistant', 'Hello', 2, 't0', 'complete'),
		       (?, 'user', 'Quieter?', 3, 't1', 'complete'), (?, 'assistant', '', 4, 't1', 'error')`, e.conv, e.conv, e.conv, e.conv)
	require.NoError(t, err)
	evs := runQuery(t, query(t, "Quieter?", nil, ""), e.args(e.conv, "t2")...)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%v", evs)
	assert.Zero(t, started.OwnerMessageID)
	rows := persistedRows(t, e.d, e.conv)
	require.Len(t, rows, 5)
	assert.Equal(t, []string{"assistant", "t2", "complete"}, []string{rows[4].Role, rows[4].TurnID, rows[4].Status})
	prompt := e.captured(t, "prompt.txt")
	assert.True(t, strings.HasSuffix(strings.TrimSpace(prompt), "Quieter?"), prompt)
	assert.Contains(t, prompt, "Owner: Hi")
	assert.NotContains(t, prompt, "Owner: Quieter?")
	assert.Contains(t, prompt, "=== INBOX ===\nOpen folder: 3")
}

// TestQueryCompose_ExistingTurnIdWritesNothing: a row with the turn's id
// already in the conversation (a replacement hub's second child for one
// key) → an error line with reason turn_exists, nothing written.
func TestQueryCompose_ExistingTurnIdWritesNothing(t *testing.T) {
	e := newComposeEnv(t, false)
	_, err := e.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', 'Hi', 1, 'hub-k')`, e.conv)
	require.NoError(t, err)
	evs := runQuery(t, query(t, "Hi", ptr("Hi"), ""), e.args(e.conv, "hub-k")...)
	assert.NotContains(t, eventTypes(evs), chat.EventStarted)
	ev, ok := firstOf(evs, chat.EventError)
	require.True(t, ok)
	assert.Equal(t, chat.CodeInternal, ev.Code)
	assert.Equal(t, chat.ReasonTurnExists, ev.Reason)
	assert.Equal(t, 1, rowCount(t, e.d, e.conv), "nothing written")
}

// TestQueryCompose_RememberWritesTheLineOnce: the composed child runs the
// remember line in-process, once, and records its outcome with the line.
func TestQueryCompose_RememberWritesTheLineOnce(t *testing.T) {
	e := newComposeEnv(t, false)
	text := "remember: Keep cards short"
	evs := runQuery(t, query(t, text, ptr(text), ""), e.args(e.conv, "t1")...)
	started, ok := firstOf(evs, chat.EventStarted)
	require.True(t, ok, "%v", evs)
	g, err := e.d.GetOwnerInstructions()
	require.NoError(t, err)
	assert.Equal(t, "Keep cards short", g.Chat)
	var lineID int64
	var n int
	require.NoError(t, e.d.QueryRow(`SELECT COUNT(*), MAX(id) FROM instruction_chat_lines WHERE message_id = ?`, started.OwnerMessageID).Scan(&n, &lineID))
	assert.Equal(t, 1, n)
	outcome, recorded := readOutcome(t, e.d, started.OwnerMessageID)
	assert.Equal(t, "added", outcome)
	assert.Equal(t, lineID, recorded)
}

func readOutcome(t *testing.T, d *db.DB, messageID int64) (string, int64) {
	t.Helper()
	var outcome string
	var line sql.NullInt64
	require.NoError(t, d.QueryRow(`SELECT outcome, line_id FROM instruction_chat_outcomes WHERE message_id = ?`, messageID).Scan(&outcome, &line))
	return outcome, line.Int64
}

// ownerRow writes an owner row of conv.
func ownerRow(t *testing.T, d *db.DB, conv int64, text string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', ?, 1, 'tx')`, conv, text)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

// TestQueryCompose_RememberRecordsEveryOutcome: added with its line id,
// already_present, too_long with a full store, and empty are each recorded
// by owner message; a message without the prefix records nothing.
func TestQueryCompose_RememberRecordsEveryOutcome(t *testing.T) {
	d := db.OpenTestDB(t)
	e := &composeEnv{d: d}
	conv := e.newChat(t, "inbox_tuning", "3")
	store := chatstore.New(d, db.ChatLeaseDesktop, "")

	added := ownerRow(t, d, conv, "remember: Keep cards short")
	rememberComposed(store, d, conv, added, "remember: Keep cards short")
	outcome, line := readOutcome(t, d, added)
	assert.Equal(t, "added", outcome)
	assert.NotZero(t, line)

	again := ownerRow(t, d, conv, "remember: Keep cards short")
	rememberComposed(store, d, conv, again, "remember: Keep cards short")
	outcome, line = readOutcome(t, d, again)
	assert.Equal(t, "already_present", outcome)
	assert.Zero(t, line)

	require.NoError(t, d.SetOwnerInstruction(db.InstructionChat, strings.Repeat("x", instructions.MaxRunes)))
	full := ownerRow(t, d, conv, "remember: One more")
	rememberComposed(store, d, conv, full, "remember: One more")
	outcome, _ = readOutcome(t, d, full)
	assert.Equal(t, "too_long", outcome)

	empty := ownerRow(t, d, conv, "remember:")
	rememberComposed(store, d, conv, empty, "remember:")
	outcome, _ = readOutcome(t, d, empty)
	assert.Equal(t, "empty", outcome)

	plain := ownerRow(t, d, conv, "Make it quieter")
	rememberComposed(store, d, conv, plain, "Make it quieter")
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM instruction_chat_outcomes WHERE message_id = ?`, plain).Scan(&n))
	assert.Zero(t, n, "no prefix, no outcome")
}

// TestQueryCompose_RememberOwnWordsAcceptedInALiveSlackChat: in a Tune chat
// marked Live Slack the owner's own words are still remembered verbatim
// (LiveSlackOwnerLineOK; its negative case is TestLIVE01_LiveSlackOwnerLineOK).
func TestQueryCompose_RememberOwnWordsAcceptedInALiveSlackChat(t *testing.T) {
	d := db.OpenTestDB(t)
	e := &composeEnv{d: d}
	conv := e.newChat(t, "inbox_tuning", "3")
	_, err := d.Exec(`UPDATE chat_conversations SET live_slack_since = 1 WHERE id = ?`, conv)
	require.NoError(t, err)
	text := "remember:   Use   bullet points"
	id := ownerRow(t, d, conv, text)
	rememberComposed(chatstore.New(d, db.ChatLeaseDesktop, ""), d, conv, id, text)
	outcome, line := readOutcome(t, d, id)
	assert.Equal(t, "added", outcome)
	assert.NotZero(t, line)
}

// TestQueryCompose_RememberRecordsNotOwnerTextAndFailed: in a Live Slack
// chat a line that is not in the owner's own message is not_owner_text,
// and a store that fails is failed; neither adds a line.
func TestQueryCompose_RememberRecordsNotOwnerTextAndFailed(t *testing.T) {
	d := db.OpenTestDB(t)
	e := &composeEnv{d: d}
	conv := e.newChat(t, "inbox_tuning", "3")
	store := chatstore.New(d, db.ChatLeaseDesktop, "")
	_, err := d.Exec(`UPDATE chat_conversations SET live_slack_since = 1 WHERE id = ?`, conv)
	require.NoError(t, err)
	foreign := ownerRow(t, d, conv, "What did the launch thread say?")
	rememberComposed(store, d, conv, foreign, "remember: the launch moved to Friday")
	outcome, line := readOutcome(t, d, foreign)
	assert.Equal(t, "not_owner_text", outcome)
	assert.Zero(t, line)

	_, err = d.Exec(`CREATE TRIGGER fail_lines BEFORE INSERT ON instruction_chat_lines BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	require.NoError(t, err)
	text := "remember: Keep cards short"
	failing := ownerRow(t, d, conv, text)
	rememberComposed(store, d, conv, failing, text)
	outcome, line = readOutcome(t, d, failing)
	assert.Equal(t, "failed", outcome)
	assert.Zero(t, line)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM instruction_chat_lines`).Scan(&n))
	assert.Zero(t, n)
	g, err := d.GetOwnerInstructions()
	require.NoError(t, err)
	assert.Empty(t, g.Chat, "the append rolled back with the ledger row")
}

// TestQueryCompose_SymlinkedDBFileSharesTheLock: a child handed a symlink
// to the database file (in another folder) takes the lock beside the real
// file, so it is busy while that lock is held.
func TestQueryCompose_SymlinkedDBFileSharesTheLock(t *testing.T) {
	e := newComposeEnv(t, false)
	holdTurnLock(t, e, e.conv)
	link := filepath.Join(t.TempDir(), "wt.db")
	require.NoError(t, os.Symlink(e.dbPath, link))
	args := e.args(e.conv, "t1")
	for i, a := range args {
		if a == e.dbPath {
			args[i] = link
		}
	}
	ev := refusedBeforeStart(t, e, runQuery(t, query(t, "Hi", ptr("Hi"), ""), args...))
	assert.Equal(t, chat.ReasonConversationBusy, ev.Reason)
	assert.NoDirExists(t, filepath.Join(filepath.Dir(link), chatstore.TurnLocksDirName), "no lock beside the symlink")
}

// composeGlobals sets the flags a composed turn reads, for an in-process
// call, and restores them.
func composeGlobals(t *testing.T, conv int64, turn string, ownerText *string) {
	t.Helper()
	saved := []any{aiFlagConversation, aiFlagTurn, aiQueryOwnerText, aiFlagCompose, aiFlagTools, aiFlagContextID}
	t.Cleanup(func() {
		aiFlagConversation, aiFlagTurn = saved[0].(int64), saved[1].(string)
		aiQueryOwnerText, aiFlagCompose = saved[2].(*string), saved[3].(string)
		aiFlagTools, aiFlagContextID = saved[4].(string), saved[5].(string)
	})
	aiFlagConversation, aiFlagTurn, aiQueryOwnerText, aiFlagCompose = conv, turn, ownerText, inboxtune.ContextType
	aiFlagTools, aiFlagContextID = "", ""
}

func requireNotFound(t *testing.T, err error) {
	t.Helper()
	var refusal *composeRefusal
	require.ErrorAs(t, err, &refusal, "%v", err)
	assert.Equal(t, chat.CodeInternal, refusal.event.Code)
	assert.Equal(t, chat.ReasonNotFound, refusal.event.Reason)
}

// TestQueryCompose_DeletedWhileWaitingForTheLockIsNotFound: the chat
// deleted after the pre-lock check, while the child waits for the lock, is
// reason not_found too, and the lock is let go.
func TestQueryCompose_DeletedWhileWaitingForTheLockIsNotFound(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "wt.db")
	d, err := db.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { d.Close() })
	e := &composeEnv{d: d}
	conv := e.newChat(t, "inbox_tuning", "3")
	composeGlobals(t, conv, "t1", ptr("Hi"))
	composeWaitHook = func() {
		_, err := d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, conv)
		require.NoError(t, err)
	}
	t.Cleanup(func() { composeWaitHook = nil })
	turn, err := beginCompose(context.Background(), &config.Config{}, dbPath, "Hi")
	require.Nil(t, turn)
	requireNotFound(t, err)
	held, err := fsutil.ProbeLockFile(chatstore.TurnLockPath(dir, conv))
	require.NoError(t, err)
	assert.False(t, held, "the lock is let go")
}

// TestQueryCompose_StopEndsTheComposing: a Stop while the prompts are built
// ends that work and lets go of the turn lock; nothing is written.
func TestQueryCompose_StopEndsTheComposing(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "wt.db")
	d, err := db.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { d.Close() })
	e := &composeEnv{d: d}
	conv := e.newChat(t, "inbox_tuning", "3")
	composeGlobals(t, conv, "t1", ptr("Hi"))
	ctx, stop := context.WithCancel(context.Background())
	kind := composeKinds["inbox_tuning"]
	t.Cleanup(func() { composeKinds["inbox_tuning"] = kind })
	slow := kind
	slow.Compose = func(ctx context.Context, _ *db.DB, _ int64, _, _ string, _, _ bool, _ func(string, ...any)) (string, string, error) {
		stop()
		<-ctx.Done()
		return "", "", ctx.Err()
	}
	composeKinds["inbox_tuning"] = slow
	_, err = beginCompose(ctx, &config.Config{}, dbPath, "Hi")
	require.ErrorIs(t, err, context.Canceled)
	held, err := fsutil.ProbeLockFile(chatstore.TurnLockPath(dir, conv))
	require.NoError(t, err)
	assert.False(t, held, "the lock is let go")
	assert.Zero(t, rowCount(t, d, conv))
}

// TestQueryCompose_DeletedBeforeTheStartIsNotFound: the chat deleted
// after compose, before the start commit (BeginEmbedded's
// ErrConversationGone), answers an error line with reason not_found and no
// started, through the real CLI; nothing is written.
func TestQueryCompose_DeletedBeforeTheStartIsNotFound(t *testing.T) {
	e := newComposeEnv(t, false)
	t.Setenv(composeDeleteBeforeStartEnv, "1")
	evs := runQuery(t, query(t, "Hi", ptr("Hi"), ""), e.args(e.conv, "t1")...)
	assert.NotContains(t, eventTypes(evs), chat.EventStarted)
	ev, ok := firstOf(evs, chat.EventError)
	require.True(t, ok, "%v", eventTypes(evs))
	assert.Equal(t, chat.CodeInternal, ev.Code)
	assert.Equal(t, chat.ReasonNotFound, ev.Reason, ev.Message)
	assert.Zero(t, rowCount(t, e.d, e.conv))
}

// TestQueryCompose_DeletedWhileBusyIsNotFound: a waiter that times out on
// the lock of a chat deleted meanwhile (its delete unlinked the lock file
// another holder still has) answers not_found, not conversation_busy.
func TestQueryCompose_DeletedWhileBusyIsNotFound(t *testing.T) {
	e := newComposeEnv(t, false)
	holdTurnLock(t, e, e.conv)
	composeGlobals(t, e.conv, "t1", ptr("Hi"))
	saved := composeLockWait
	composeLockWait = 0
	composeWaitHook = func() {
		_, err := e.d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, e.conv)
		require.NoError(t, err)
	}
	t.Cleanup(func() { composeWaitHook, composeLockWait = nil, saved })
	turn, err := beginCompose(context.Background(), &config.Config{}, e.dbPath, "Hi")
	require.Nil(t, turn)
	requireNotFound(t, err)
	assert.False(t, signal.Ignored(syscall.SIGPIPE), "the CLI path ignores SIGPIPE, never beginCompose in this test binary")
}

// startedProbe is a writer that, at the started line, reads the owner
// message's recorded remember outcome.
type startedProbe struct {
	t       *testing.T
	d       *db.DB
	outcome string
	seen    bool
	buf     bytes.Buffer
}

func (p *startedProbe) Write(b []byte) (int, error) {
	p.buf.Write(b)
	var ev chat.Event
	if json.Unmarshal(bytes.TrimSpace(b), &ev) == nil && ev.Type == chat.EventStarted {
		p.seen = true
		_ = p.d.QueryRow(`SELECT outcome FROM instruction_chat_outcomes WHERE message_id = ?`, ev.OwnerMessageID).Scan(&p.outcome)
	}
	return len(b), nil
}

// TestQueryCompose_RememberOutcomeBeforeStarted: the outcome is on disk
// when started is written, so a client reading it at started finds it.
func TestQueryCompose_RememberOutcomeBeforeStarted(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "wt.db")
	d, err := db.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { d.Close() })
	e := &composeEnv{d: d}
	conv := e.newChat(t, "inbox_tuning", "3")
	text := "remember: Keep cards short"
	saved := []any{aiFlagConversation, aiFlagTurn, aiQueryOwnerText, aiFlagCompose}
	t.Cleanup(func() {
		aiFlagConversation, aiFlagTurn = saved[0].(int64), saved[1].(string)
		aiQueryOwnerText, aiFlagCompose = saved[2].(*string), saved[3].(string)
	})
	aiFlagConversation, aiFlagTurn, aiQueryOwnerText, aiFlagCompose = conv, "t1", &text, inboxtune.ContextType
	probe := &startedProbe{t: t, d: d}
	q, err := beginQueryPersist(context.Background(), &config.Config{}, dbPath, probe)
	require.NoError(t, err)
	q.close()
	require.True(t, probe.seen, probe.buf.String())
	assert.Equal(t, "added", probe.outcome, "recorded before started")
}

// lockPath is conv's turn lock file.
func (e *composeEnv) lockPath(t *testing.T, conv int64) string {
	t.Helper()
	return chatstore.TurnLockPath(e.dir, conv)
}

// holdTurnLock takes conv's turn lock in this process, as another turn
// would.
func holdTurnLock(t *testing.T, e *composeEnv, conv int64) {
	t.Helper()
	path := e.lockPath(t, conv)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	unlock, err := fsutil.LockFile(context.Background(), path)
	require.NoError(t, err)
	t.Cleanup(unlock)
}

// TestQueryCompose_SecondTurnInOneConversationIsBusy: with the turn lock
// held (and no wait), the turn answers reason conversation_busy on code
// internal, retryable, before started, and writes nothing.
func TestQueryCompose_SecondTurnInOneConversationIsBusy(t *testing.T) {
	e := newComposeEnv(t, false)
	holdTurnLock(t, e, e.conv)
	ev := refusedBeforeStart(t, e, runQuery(t, query(t, "Hi", ptr("Hi"), ""), e.args(e.conv, "t1")...))
	assert.Equal(t, chat.CodeInternal, ev.Code)
	assert.Equal(t, chat.ReasonConversationBusy, ev.Reason)
	assert.True(t, ev.Retryable)
}

// TestQueryCompose_OtherConversationsDoNotWait: one Tune chat's held lock
// does not hold another's turn.
func TestQueryCompose_OtherConversationsDoNotWait(t *testing.T) {
	e := newComposeEnv(t, false)
	holdTurnLock(t, e, e.conv)
	other := e.newChat(t, "inbox_tuning", "4")
	evs := runQuery(t, query(t, "Hi", ptr("Hi"), ""), e.args(other, "t1")...)
	assert.Contains(t, eventTypes(evs), chat.EventStarted)
	done, ok := firstOf(evs, chat.EventTurnDone)
	require.True(t, ok, "%v", eventTypes(evs))
	assert.Equal(t, chat.StatusComplete, done.Status)
}

// rawCLI is a CLI subprocess whose stdout read end the test can close.
type rawCLI struct {
	cmd    *exec.Cmd
	stdout *os.File
	lines  *bufio.Scanner
	stderr bytes.Buffer // read it only after exited
	// exited closes once the process was reaped; waitErr is its result.
	exited  chan struct{}
	waitErr error
}

// wait waits for the process's exit and returns its result.
func (p *rawCLI) wait() error {
	<-p.exited
	return p.waitErr
}

func startRawCLI(t *testing.T, stdin []byte, args ...string) *rawCLI {
	t.Helper()
	c := exec.Command(os.Args[0], args...)
	c.Env = append(os.Environ(), runCLIEnv+"=1", "GORACE=atexit_sleep_ms=0")
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Stdin = bytes.NewReader(stdin)
	r, w, err := os.Pipe()
	require.NoError(t, err)
	p := &rawCLI{cmd: c, stdout: r, exited: make(chan struct{})}
	c.Stdout = w
	c.Stderr = &p.stderr
	require.NoError(t, c.Start())
	_ = w.Close()
	p.lines = bufio.NewScanner(r)
	go func() {
		p.waitErr = c.Wait()
		close(p.exited)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL) // the CLI's group
		_ = r.Close()
		<-p.exited
	})
	return p
}

// untilStarted reads lines until started and returns it.
func (p *rawCLI) untilStarted(t *testing.T) chat.Event {
	t.Helper()
	for p.lines.Scan() {
		var ev chat.Event
		require.NoError(t, json.Unmarshal(p.lines.Bytes(), &ev))
		if ev.Type == chat.EventStarted {
			return ev
		}
		require.NotEqual(t, chat.EventError, ev.Type, "%+v", ev)
	}
	t.Fatalf("no started line; stderr: %s", p.stderr.String())
	return chat.Event{}
}

// awaitStubReady waits for the provider stub's ready line, or fails the
// test if the CLI exits first (the provider never launched): no deadline,
// the process's own end bounds the wait.
func (e *composeEnv) awaitStubReady(t *testing.T, p *rawCLI) {
	t.Helper()
	got := make(chan error, 1)
	go func() {
		_, err := e.ready.ReadString('\n')
		got <- err
	}()
	select {
	case err := <-got:
		require.NoError(t, err)
	case <-p.exited:
		t.Fatalf("the CLI exited before the provider stub ran (%v): %s", p.waitErr, p.stderr.String())
	}
}

func (e *composeEnv) releaseStub(t *testing.T) {
	t.Helper()
	_, err := e.release.WriteString("go\n")
	require.NoError(t, err)
}

func replyStatus(t *testing.T, d *db.DB, id int64) string {
	t.Helper()
	var status string
	require.NoError(t, d.QueryRow(`SELECT status FROM chat_messages WHERE id = ?`, id).Scan(&status))
	return status
}

// TestQueryCompose_LockFreedWhenTheProcessDies: a composed child holds the
// lock while it runs; killed with SIGKILL, the kernel frees it.
func TestQueryCompose_LockFreedWhenTheProcessDies(t *testing.T) {
	e := newComposeEnv(t, true)
	p := startRawCLI(t, query(t, "Hi", ptr("Hi"), ""), e.args(e.conv, "t1")...)
	p.untilStarted(t)
	// The provider child runs in its own process group: wait until it has
	// exec'd (its copy of the lock fd closed on exec), or the group kill
	// below can leave a just-forked copy holding the lock for a moment.
	e.awaitStubReady(t, p)
	lock := e.lockPath(t, e.conv)
	held, err := fsutil.ProbeLockFile(lock)
	require.NoError(t, err)
	assert.True(t, held, "running while the child lives")
	holder, err := chatstore.TurnLockHolder(lock)
	require.NoError(t, err)
	assert.Equal(t, "t1", holder, "the lock names its holder's turn")
	require.NoError(t, syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL))
	_ = p.wait()
	held, err = fsutil.ProbeLockFile(lock)
	require.NoError(t, err)
	assert.False(t, held, "freed by the child's death")
	holder, err = chatstore.TurnLockHolder(lock)
	require.NoError(t, err)
	assert.Empty(t, holder, "a killed holder's name is ignored")
}

// TestQueryCompose_ClosedStdoutStillFinalizes: the reader gone under a live
// composed child (the hub died), the child ignores SIGPIPE, streams to its
// end, writes its final rows and exits; the lock frees.
func TestQueryCompose_ClosedStdoutStillFinalizes(t *testing.T) {
	e := newComposeEnv(t, true)
	p := startRawCLI(t, query(t, "Hi", ptr("Hi"), ""), e.args(e.conv, "t1")...)
	started := p.untilStarted(t)
	require.NoError(t, p.stdout.Close())
	e.releaseStub(t)
	err := p.wait()
	require.NoError(t, err, p.stderr.String())
	assert.Equal(t, "complete", replyStatus(t, e.d, started.AssistantMessageID))
	held, err := fsutil.ProbeLockFile(e.lockPath(t, e.conv))
	require.NoError(t, err)
	assert.False(t, held)
	b, err := os.ReadFile(e.lockPath(t, e.conv))
	require.NoError(t, err)
	assert.Empty(t, b, "the holder clears its name before it unlocks")
}

// TestQueryPersist_NonComposeTakesNoLock: another embedded surface's
// --persist turn takes no turn lock (no chat_turns folder, no wait on one
// held), and still dies on a closed stdout.
func TestQueryPersist_NonComposeTakesNoLock(t *testing.T) {
	e := newComposeEnv(t, true)
	track := e.newChat(t, "track", "7")
	args := e.args(track, "t1")
	args = args[:len(args)-2] // no --compose
	p := startRawCLI(t, query(t, "Hi", ptr("Hi"), ""), args...)
	started := p.untilStarted(t)
	assert.NoDirExists(t, filepath.Join(e.dir, chatstore.TurnLocksDirName), "no lock folder")
	require.NoError(t, p.stdout.Close())
	e.releaseStub(t)
	err := p.wait()
	var exit *exec.ExitError
	require.True(t, errors.As(err, &exit), "the child dies on its closed stdout: %v", err)
	ws, ok := exit.Sys().(syscall.WaitStatus)
	require.True(t, ok)
	assert.True(t, ws.Signaled() && ws.Signal() == syscall.SIGPIPE, "killed by SIGPIPE: %v", ws)
	assert.Equal(t, "partial", replyStatus(t, e.d, started.AssistantMessageID), "its end was never written")

	// A held lock file of the same id is no reason to wait.
	holdTurnLock(t, e, track)
	e.releaseStub(t)
	again := e.args(track, "t2")
	evs := runQuery(t, query(t, "Again", ptr("Again"), ""), again[:len(again)-2]...)
	done, ok := firstOf(evs, chat.EventTurnDone)
	require.True(t, ok, "%v", eventTypes(evs))
	assert.Equal(t, chat.StatusComplete, done.Status)
}

// TestQueryCompose_StaleRetryWritesNothing: a Retry names the reply it
// reruns (--expect-reply). Checked under the conversation's turn lock, a
// newer reply in the chat (another device's turn landed meanwhile) refuses
// it: reason stale_retry on code internal, nothing written.
func TestQueryCompose_StaleRetryWritesNothing(t *testing.T) {
	e := newComposeEnv(t, false)
	var failed int64
	_, err := e.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', 'Hi', 1, 'mac-1')`, e.conv)
	require.NoError(t, err)
	require.NoError(t, e.d.QueryRow(`INSERT INTO chat_messages (conversation_id, role, text, status, created_at, turn_id)
		VALUES (?, 'assistant', '', 'error', 2, 'mac-1') RETURNING id`, e.conv).Scan(&failed))
	_, err = e.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', 'From the phone', 3, 'hub-1'),
		(?, 'assistant', 'Phone answer', 4, 'hub-1')`, e.conv, e.conv)
	require.NoError(t, err)

	evs := runQuery(t, query(t, "Hi", nil, ""), e.args(e.conv, "t2", "--expect-reply", fmt.Sprint(failed))...)
	assert.NotContains(t, eventTypes(evs), chat.EventStarted)
	ev, ok := firstOf(evs, chat.EventError)
	require.True(t, ok, "%v", eventTypes(evs))
	assert.Equal(t, chat.CodeInternal, ev.Code)
	assert.Equal(t, chat.ReasonStaleRetry, ev.Reason)
	assert.Equal(t, 4, rowCount(t, e.d, e.conv), "nothing written")
}

// TestQueryCompose_ExpectedReplyStillNewestStarts: the Retry's reply is
// still the newest: the turn runs.
func TestQueryCompose_ExpectedReplyStillNewestStarts(t *testing.T) {
	e := newComposeEnv(t, false)
	var failed int64
	_, err := e.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', 'Hi', 1, 'mac-1')`, e.conv)
	require.NoError(t, err)
	require.NoError(t, e.d.QueryRow(`INSERT INTO chat_messages (conversation_id, role, text, status, created_at, turn_id)
		VALUES (?, 'assistant', '', 'error', 2, 'mac-1') RETURNING id`, e.conv).Scan(&failed))
	evs := runQuery(t, query(t, "Hi", nil, ""), e.args(e.conv, "t2", "--expect-reply", fmt.Sprint(failed))...)
	_, ok := firstOf(evs, chat.EventStarted)
	assert.True(t, ok, "%v", eventTypes(evs))
}

// TestQueryCompose_ExpectReplyNeedsCompose: --expect-reply is a composed
// turn's check only.
func TestQueryCompose_ExpectReplyNeedsCompose(t *testing.T) {
	e := newComposeEnv(t, false)
	var plain []string
	for _, a := range e.args(e.conv, "t1", "--expect-reply", "5") {
		if a != "--compose" && a != "inbox_tuning" {
			plain = append(plain, a)
		}
	}
	evs := runQuery(t, query(t, "Hi", nil, ""), plain...)
	ev := refusedBeforeStart(t, e, evs)
	assert.Contains(t, ev.Message, "--expect-reply needs --compose")
}

// TestQueryCompose_StaleCheckOnADeletedChatIsNotFound: a Retry whose chat
// was deleted while it waited for the lock is not_found, not stale_retry:
// the conversation's existence is checked under the lock before the reply.
func TestQueryCompose_StaleCheckOnADeletedChatIsNotFound(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "wt.db")
	d, err := db.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { d.Close() })
	e := &composeEnv{d: d}
	conv := e.newChat(t, "inbox_tuning", "3")
	composeGlobals(t, conv, "t2", nil)
	aiFlagExpectReply = 5
	t.Cleanup(func() { aiFlagExpectReply = 0 })
	composeWaitHook = func() {
		_, err := d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, conv)
		require.NoError(t, err)
	}
	t.Cleanup(func() { composeWaitHook = nil })
	turn, err := beginCompose(context.Background(), &config.Config{}, dbPath, "Hi")
	require.Nil(t, turn)
	requireNotFound(t, err)
}

// TestQueryCompose_ExpectReplyLookupFailureIsStale: when the newest reply
// cannot be read under the lock, the Retry is refused as stale_retry and
// nothing is written.
func TestQueryCompose_ExpectReplyLookupFailureIsStale(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "wt.db")
	d, err := db.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { d.Close() })
	e := &composeEnv{d: d}
	conv := e.newChat(t, "inbox_tuning", "3")
	composeGlobals(t, conv, "t2", nil)
	aiFlagExpectReply = 5
	t.Cleanup(func() { aiFlagExpectReply = 0 })
	saved := newestTuneReply
	newestTuneReply = func(context.Context, *db.DB, int64) (chatstore.TuneNewestReply, bool, error) {
		return chatstore.TuneNewestReply{}, false, errors.New("disk I/O error")
	}
	t.Cleanup(func() { newestTuneReply = saved })
	turn, err := beginCompose(context.Background(), &config.Config{}, dbPath, "Hi")
	require.Nil(t, turn)
	var refusal *composeRefusal
	require.ErrorAs(t, err, &refusal, "%v", err)
	assert.Equal(t, chat.CodeInternal, refusal.event.Code)
	assert.Equal(t, chat.ReasonStaleRetry, refusal.event.Reason)
	assert.Zero(t, rowCount(t, d, conv), "nothing written")
	held, err := fsutil.ProbeLockFile(chatstore.TurnLockPath(dir, conv))
	require.NoError(t, err)
	assert.False(t, held, "the lock is let go")
}

// TestQueryCompose_ExpectedReplyMustAlsoBeTheLastWritten: a reply written
// later with an earlier created_at (a clock that went back) does not hide
// behind the expected one: the expected reply must be both the newest in
// the chat's order and the highest id, or the Retry is stale.
func TestQueryCompose_ExpectedReplyMustAlsoBeTheLastWritten(t *testing.T) {
	e := newComposeEnv(t, false)
	var expected int64
	_, err := e.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', 'Hi', 1, 'mac-1')`, e.conv)
	require.NoError(t, err)
	require.NoError(t, e.d.QueryRow(`INSERT INTO chat_messages (conversation_id, role, text, status, created_at, turn_id)
		VALUES (?, 'assistant', '', 'error', 10, 'mac-1') RETURNING id`, e.conv).Scan(&expected))
	_, err = e.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'assistant', 'Phone answer', 5, 'hub-1')`, e.conv)
	require.NoError(t, err)
	evs := runQuery(t, query(t, "Hi", nil, ""), e.args(e.conv, "t2", "--expect-reply", fmt.Sprint(expected))...)
	assert.NotContains(t, eventTypes(evs), chat.EventStarted)
	ev, ok := firstOf(evs, chat.EventError)
	require.True(t, ok, "%v", eventTypes(evs))
	assert.Equal(t, chat.ReasonStaleRetry, ev.Reason)
	assert.Equal(t, 3, rowCount(t, e.d, e.conv), "nothing written")
}

// newGoalWorkbenchEnv is newGoalComposeEnv with the target on a workbench,
// which it answers.
func newGoalWorkbenchEnv(t *testing.T) (e *composeEnv, target string, wb int64) {
	t.Helper()
	clearAgentMarkers(t)
	e, target = newGoalComposeEnv(t)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wb, err = e.d.CreateWorkbench("acme-web", folder)
	require.NoError(t, err)
	_, err = e.d.Exec(`UPDATE targets SET project_id = ? WHERE id = ?`, wb, target)
	require.NoError(t, err)
	return e, target, wb
}

// TestCheckQueryCompose_WatchmanPinsChatWorkbench: a goal chat turn with
// tools pins its MCP child to the workbench its target is on at compose
// (--chat-workbench), so a target moved before a tool runs leaves that turn
// with no workbench; a turn without tools pins nothing.
func TestCheckQueryCompose_WatchmanPinsChatWorkbench(t *testing.T) {
	e, target, wb := newGoalWorkbenchEnv(t)
	savedWB, savedClock := aiFlagChatWorkbench, orchestratorTurnClock
	savedSurface, savedConv, savedType, savedID := aiFlagSurface, aiFlagConversation, aiFlagContextType, aiFlagContextID
	t.Cleanup(func() {
		aiFlagChatWorkbench, orchestratorTurnClock = savedWB, savedClock
		aiFlagSurface, aiFlagConversation, aiFlagContextType, aiFlagContextID = savedSurface, savedConv, savedType, savedID
	})
	ctx := context.Background()
	nolog := func(string, ...any) {}

	aiFlagChatWorkbench, orchestratorTurnClock = 0, time.Time{}
	_, _, err := composeWatchmanGoal(ctx, e.d, e.conv, "t0", "Hi", false, false, nolog)
	require.NoError(t, err)
	assert.Zero(t, aiFlagChatWorkbench, "no tools, nothing pinned")
	assert.False(t, orchestratorTurnClock.IsZero(), "the turn's key records its compose clock")

	_, _, err = composeWatchmanGoal(ctx, e.d, e.conv, "t1", "Hi", false, true, nolog)
	require.NoError(t, err)
	assert.Equal(t, wb, aiFlagChatWorkbench)
	aiFlagSurface, aiFlagConversation = tools.SurfaceWatchman, e.conv
	aiFlagContextType, aiFlagContextID = db.WatchmanGoalContextType, target
	assert.Contains(t, strings.Join(chatMCPArgs(), " "), fmt.Sprintf("--chat-workbench %d", wb))

	other, err := e.d.CreateWorkbench("acme-api", t.TempDir())
	require.NoError(t, err)
	_, err = e.d.Exec(`UPDATE targets SET project_id = ? WHERE id = ?`, other, target)
	require.NoError(t, err)
	got, err := tools.ResolveChatWorkbench(ctx, e.d, db.WatchmanGoalContextType, target, aiFlagChatWorkbench)
	require.NoError(t, err)
	assert.Zero(t, got, "the moved target's turn has no workbench")
	_, _, err = composeWatchmanGoal(ctx, e.d, e.conv, "t2", "Hi", false, true, nolog)
	require.NoError(t, err)
	assert.Equal(t, other, aiFlagChatWorkbench, "the next turn follows the target")
}

// TestCheckQueryCompose_WatchmanTurnFlags: a goal chat turn takes the
// --turn-* flags and records them with its key, as the console's does; a
// compose of another kind still refuses them.
func TestCheckQueryCompose_WatchmanTurnFlags(t *testing.T) {
	e, target, _ := newGoalWorkbenchEnv(t)
	sent := time.Now().UTC().Format(time.RFC3339)
	evs := runQuery(t, query(t, "Stop session 1", ptr("Stop session 1"), ""),
		e.goalArgs("hub-k1", append([]string{"--context-type", "watchman_goal", "--context-id", target}, phoneTurnArgs(sent)...)...)...)
	require.Contains(t, eventTypes(evs), chat.EventStarted, "%+v", evs)
	rec, found, err := db.OrchestratorTurn(e.d, e.conv, "hub-k1")
	require.NoError(t, err)
	require.True(t, found, "the goal chat's turn records its key")
	assert.Equal(t, orchestrator.OriginPhone, rec.Access.Origin)
	assert.Equal(t, "typing,start_sessions,permissions", rec.Access.Grants)
	assert.Equal(t, sent, rec.Access.SentAt)

	mac := runQuery(t, query(t, "Hi", ptr("Hi"), ""),
		e.goalArgs("mac-1", "--context-type", "watchman_goal", "--context-id", target, "--turn-origin", orchestrator.OriginMac)...)
	require.Contains(t, eventTypes(mac), chat.EventStarted, "%+v", mac)
	rec, found, err = db.OrchestratorTurn(e.d, e.conv, "mac-1")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, orchestrator.OriginMac, rec.Access.Origin)

	tune := newComposeEnv(t, false)
	ev := refusedBeforeStart(t, tune, runQuery(t, query(t, "Hi", ptr("Hi"), ""),
		tune.args(tune.conv, "t1", "--turn-origin", orchestrator.OriginMac)...))
	assert.Contains(t, ev.Message, "--turn-origin, --turn-grants and --turn-sent-at need --compose watchman_goal")
}

// TestComposeOrchestrator_RemovedSaysSo: the project console is gone
// (#3058). `ai query --compose orchestrator` refuses with its own line on
// stderr, exits non-zero and writes nothing.
func TestComposeOrchestrator_RemovedSaysSo(t *testing.T) {
	e := newComposeEnv(t, false)
	conv := e.newChat(t, db.OrchestratorContextType, "7")
	args := e.args(conv, "t1")
	args[len(args)-1] = db.OrchestratorContextType
	p := startCLI(t, args...)
	// The refusal comes before stdin is read: no payload, so a write never
	// races the child's exit (EPIPE).
	require.NoError(t, p.stdin.Close())
	for line := range p.lines {
		var ev chat.Event
		require.NoError(t, json.Unmarshal([]byte(line), &ev), line)
		assert.NotEqual(t, chat.EventStarted, ev.Type)
	}
	assert.NotZero(t, exitCode(p.wait()), "a non-zero exit")
	assert.Contains(t, p.stderr.String(),
		"the project console was removed (#3058); talk to Watchman in a session's goal chat")
	var messages, turns int
	require.NoError(t, e.d.QueryRow(`SELECT COUNT(*) FROM chat_messages`).Scan(&messages))
	require.NoError(t, e.d.QueryRow(`SELECT COUNT(*) FROM orchestrator_turns`).Scan(&turns))
	assert.Zero(t, messages, "no chat_messages row")
	assert.Zero(t, turns, "no orchestrator_turns row")
}

// TestCheckQueryCompose_CheckinFlags: --turn-origin and its two companions
// belong to the goal chat (the console went in #3058), except --turn-origin watchman,
// which is a Watchman check-in's (#3048 §3, §6) and comes only with
// --checkin, which comes only with --compose watchman_goal and takes neither
// companion; a check-in is a new turn of its own, never an edit, a
// regenerate, a Retry or a send of files.
func TestCheckQueryCompose_CheckinFlags(t *testing.T) {
	base := []string{"--persist", "--prompt-stdin", "--events", "v2", "--conversation", "3", "--turn", "t1"}
	const slot = "2026-12-14T10:00:00Z"
	cases := []struct {
		argv []string
		want string
	}{
		{[]string{"--turn-origin", "mac"}, "need --compose watchman_goal"},
		{[]string{"--compose", "watchman_goal", "--turn-origin", "mac"}, ""},
		{[]string{"--compose", "watchman_goal", "--turn-grants", "none"}, ""},
		{[]string{"--compose", "inbox_tuning", "--turn-sent-at", slot}, "need --compose watchman_goal"},
		// A check-in.
		{[]string{"--compose", "watchman_goal", "--turn-origin", "watchman", "--checkin", slot}, ""},
		{[]string{"--compose", "watchman_goal", "--turn-origin", "watchman", "--checkin", "2026-12-14T12:00:00+02:00"}, ""},
		{[]string{"--checkin", slot}, "--checkin needs --compose watchman_goal"},
		{[]string{"--checkin", slot, "--turn-origin", "watchman"}, "--checkin needs --compose watchman_goal"},
		{[]string{"--compose", "orchestrator", "--turn-origin", "watchman", "--checkin", slot}, "--checkin needs --compose watchman_goal"},
		{[]string{"--compose", "inbox_tuning", "--turn-origin", "watchman", "--checkin", slot}, "--checkin needs --compose watchman_goal"},
		{[]string{"--compose", "watchman_goal", "--checkin", slot}, "--checkin needs --turn-origin watchman"},
		{[]string{"--compose", "watchman_goal", "--turn-origin", "mac", "--checkin", slot}, "--checkin needs --turn-origin watchman"},
		{[]string{"--compose", "watchman_goal", "--turn-origin", "watchman"}, "--turn-origin watchman needs --checkin"},
		{[]string{"--compose", "orchestrator", "--turn-origin", "watchman"}, "--turn-origin watchman needs --checkin"},
		{[]string{"--turn-origin", "watchman"}, "--turn-origin watchman needs --checkin"},
		{[]string{"--compose", "watchman_goal", "--turn-origin", "watchman", "--checkin", slot, "--turn-grants", "none"}, "--checkin takes no --turn-grants or --turn-sent-at"},
		{[]string{"--compose", "watchman_goal", "--turn-origin", "watchman", "--checkin", slot, "--turn-sent-at", slot}, "--checkin takes no --turn-grants or --turn-sent-at"},
		{[]string{"--compose", "watchman_goal", "--turn-origin", "watchman", "--checkin", "today"}, "RFC 3339"},
		{[]string{"--compose", "watchman_goal", "--turn-origin", "watchman", "--checkin", ""}, "RFC 3339"},
		{[]string{"--compose", "watchman_goal", "--turn-origin", "watchman", "--checkin", slot, "--edit", "5"}, "--checkin is a turn of its own"},
		{[]string{"--compose", "watchman_goal", "--turn-origin", "watchman", "--checkin", slot, "--regenerate", "5"}, "--checkin is a turn of its own"},
		{[]string{"--compose", "watchman_goal", "--turn-origin", "watchman", "--checkin", slot, "--expect-reply", "5"}, "--checkin is a turn of its own"},
		{[]string{"--compose", "watchman_goal", "--turn-origin", "watchman", "--checkin", slot, "--attachment", "4"}, "--checkin is a turn of its own"},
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
}
