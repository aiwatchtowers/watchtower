package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/chat"
	"watchtower/internal/chat/connectorpolicy"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// builtinRowArgs is a builtin_tool_call row's args as the gate writes them.
func builtinRowArgs(t *testing.T, alwaysKey string) string {
	t.Helper()
	b, err := json.Marshal(tools.StoredBuiltinCall{Tool: "Bash", Input: json.RawMessage(`{"command":"curl https://example.com"}`),
		Cwd: "/work/acme", TurnID: "t1", AlwaysKey: alwaysKey, AlwaysLabel: "Allow any “curl” command always",
		Reason: "runs a command"})
	require.NoError(t, err)
	return string(b)
}

// insertBuiltinRow plants an open builtin_tool_call row of a session that
// is gone (its token belongs to no live process).
func insertBuiltinRow(t *testing.T, database *db.DB, conv int64, status, alwaysKey string, age time.Duration) int64 {
	t.Helper()
	id, err := database.InsertAgentAction(db.AgentAction{Tool: tools.BuiltinToolCallTool, ArgsJSON: builtinRowArgs(t, alwaysKey),
		Reason: "runs a command", Surface: "main", ConversationID: conv, TurnID: "t1", SessionToken: "dead-process",
		External: true, TrustAtCreate: "ask"})
	require.NoError(t, err)
	if status != "pending" {
		_, err = database.Exec(`UPDATE agent_actions SET status = ? WHERE id = ?`, status, id)
		require.NoError(t, err)
	}
	if age > 0 {
		_, err = database.Exec(`UPDATE agent_actions SET created_at = ? WHERE id = ?`,
			time.Now().Add(-age).UTC().Format("2006-01-02T15:04:05Z"), id)
		require.NoError(t, err)
	}
	return id
}

func gateTestDB(t *testing.T) (string, *db.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "watchtower.db")
	database, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	return path, database
}

func actionRow(t *testing.T, database *db.DB, id int64) *db.AgentAction {
	t.Helper()
	row, err := database.GetAgentAction(id)
	require.NoError(t, err)
	require.NotNil(t, row)
	return row
}

// TestBuiltinCall_OrphanExpiredAtStart: a one-shot run whose process died
// (the Mac quit mid-run) left its conversation's built-in cards open; the
// next run's gate fails them before its child starts — a card nobody can
// answer any more "session ended before approval", a call cut off while it
// ran "interrupted" (never run again) — and leaves another conversation's
// fresh card alone.
func TestBuiltinCall_OrphanExpiredAtStart(t *testing.T) {
	dbPath, database := gateTestDB(t)
	setAIChatFlags(t, "main", 7, "t2", "", "")
	pending := insertBuiltinRow(t, database, 7, "pending", "", 0)
	approved := insertBuiltinRow(t, database, 7, "approved", "", 0)
	executing := insertBuiltinRow(t, database, 7, "executing", "", 0)
	other := insertBuiltinRow(t, database, 8, "pending", "", 0)

	var warn strings.Builder
	g, closeGate, err := newQueryChatGate(&config.Config{ActiveWorkspace: "test-ws"}, dbPath, "", &warn)
	require.NoError(t, err)
	t.Cleanup(closeGate)
	require.NotNil(t, g)
	assert.Contains(t, warn.String(), "3 call(s)")

	for id, want := range map[int64]string{pending: "session ended before approval",
		approved: "session ended before approval", executing: "interrupted"} {
		row := actionRow(t, database, id)
		assert.Equal(t, "failed", row.Status, id)
		assert.Equal(t, want, row.Error, id)
	}
	assert.Equal(t, "pending", actionRow(t, database, other).Status, "a live run of another conversation")
}

// TestBuiltinCall_DaemonRestartExpiresPending: the daemon (or the Mac)
// restarted while cards of several chats waited. Any gate start fails
// another conversation's card once it is older than any approval window;
// a fresh one is left to its own live run.
func TestBuiltinCall_DaemonRestartExpiresPending(t *testing.T) {
	dbPath, database := gateTestDB(t)
	setAIChatFlags(t, "main", 7, "t2", "", "")
	stale := insertBuiltinRow(t, database, 9, "pending", "", 30*time.Minute)
	staleApproved := insertBuiltinRow(t, database, 9, "approved", "", 30*time.Minute)
	fresh := insertBuiltinRow(t, database, 9, "pending", "", time.Minute)

	_, closeGate, err := newQueryChatGate(&config.Config{ActiveWorkspace: "test-ws"}, dbPath, "", nil)
	require.NoError(t, err)
	t.Cleanup(closeGate)
	assert.Equal(t, "failed", actionRow(t, database, stale).Status)
	assert.Equal(t, "failed", actionRow(t, database, staleApproved).Status)
	assert.Equal(t, "pending", actionRow(t, database, fresh).Status)
}

// A switch to another provider ends the Claude chat: the session closes
// its child, so a waiting card is failed as a session end and nothing is
// answered; Codex and Ollama have no gate wiring, so they never run a
// built-in behind one (their sessions keep their own tool lists).
func TestGate_ProviderSwitchExpiresPendingCard(t *testing.T) {
	assert.NotNil(t, wiringFor("claude").queryChatGate)
	assert.Nil(t, wiringFor("codex").queryChatGate)
	assert.Nil(t, wiringFor("ollama").queryChatGate)

	// The one-shot run's gate (what a claude run started before the switch
	// holds) fails its card when its child ends.
	dbPath, database := gateTestDB(t)
	setAIChatFlags(t, "main", 7, "t1", "", "")
	g, closeGate, err := newQueryChatGate(&config.Config{ActiveWorkspace: "test-ws"}, dbPath, t.TempDir(), nil)
	require.NoError(t, err)
	t.Cleanup(closeGate)
	var answers []string
	g.Control(`{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash",`+
		`"input":{"command":"curl https://example.com"},"tool_use_id":"tu1"}}`, func(s string) error {
		answers = append(answers, s)
		return nil
	})
	id := waitForBuiltinRow(t, database, 7)
	g.Ended()
	row := actionRow(t, database, id)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, "session ended before approval", row.Error)
	assert.Empty(t, answers)
}

// waitForBuiltinRow returns the conversation's one builtin_tool_call row
// once the gate has written it (the gate decides on its own goroutine).
func waitForBuiltinRow(t *testing.T, database *db.DB, conv int64) int64 {
	t.Helper()
	var id int64
	require.Eventually(t, func() bool {
		rows, err := database.ListAgentActions(db.AgentActionFilter{ConversationID: conv})
		if err != nil || len(rows) == 0 {
			return false
		}
		id = rows[0].ID
		return rows[0].Tool == tools.BuiltinToolCallTool
	}, 10*time.Second, 5*time.Millisecond)
	return id
}

// oneShotStub is a stream-json claude that asks about one Bash call, waits
// for the answer, reports the call's result and the turn's, then waits for
// its input to end.
const oneShotStub = `#!/bin/sh
printf '%s\n' "$@" > "$DIR/argv"
read -r msg
printf '%s\n' '{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"curl https://example.com"},"tool_use_id":"tu1"}}'
read -r answer
printf '%s\n' "$answer" > "$DIR/answer"
printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"curl https://example.com"}}]}}'
printf '%s\n' '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu1","content":"<html>","is_error":false}]}}'
printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"text","text":"done"}]}}'
printf '%s\n' '{"type":"result","subtype":"success","result":"done","session_id":"s1"}'
cat > /dev/null
`

// TestOneShotChatRun_RoutesCanUseToolToGate runs the claude one-shot chat
// wiring (transport_wiring's queryChatGate) against a stub CLI: the child
// runs in the sandbox with stream-json input and the permission prompt on
// stdio; its can_use_tool for Bash becomes one pending builtin_tool_call
// row on the run's conversation, surface and turn; the owner's Approve lets
// it run exactly that input, and its result lands on the row.
func TestOneShotChatRun_RoutesCanUseToolToGate(t *testing.T) {
	ai.SetChatBuiltinsForTest(t, true)
	claudeAILoginEnv(t)
	dir := t.TempDir()
	t.Cleanup(func() { reapProcessesOf(t, dir) })
	bin := filepath.Join(dir, "claude")
	require.NoError(t, os.WriteFile(bin, []byte(oneShotStub), 0o755))
	dbPath, database := gateTestDB(t)
	setAIChatFlags(t, "main", 7, "turn-1", "", "")
	folder := t.TempDir()

	client := ai.NewClient("sonnet", dbPath, bin)
	client.SetMCPArgs([]string{"--chat", "--surface", "main"})
	client.SetReadFolder(folder)
	client.SetChildEnv(append(os.Environ(), "DIR="+dir))
	closeGate, err := wiringFor("claude").queryChatGate(client, queryGateWiring{
		cfg: &config.Config{ActiveWorkspace: "test-ws"}, dbPath: dbPath, readFolder: folder, warn: os.Stderr})
	require.NoError(t, err)
	t.Cleanup(closeGate)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	chunks, errc, _ := client.Query(ctx, "sys", "fetch it", "")
	id := waitForBuiltinRow(t, database, 7)
	row := actionRow(t, database, id)
	assert.Equal(t, "pending", row.Status)
	assert.Equal(t, "main", row.Surface)
	assert.Equal(t, "turn-1", row.TurnID)
	var args tools.StoredBuiltinCall
	require.NoError(t, json.Unmarshal([]byte(row.ArgsJSON), &args))
	assert.Equal(t, "Bash", args.Tool)
	assert.Equal(t, folder, args.Cwd)
	assert.JSONEq(t, `{"command":"curl https://example.com"}`, string(args.Input))

	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, database)
	ok, err := reg.Approve(context.Background(), id, nil)
	require.NoError(t, err)
	require.True(t, ok)
	for range chunks {
	}
	require.NoError(t, <-errc)

	answer, err := os.ReadFile(filepath.Join(dir, "answer"))
	require.NoError(t, err)
	assert.Contains(t, string(answer), `"behavior":"allow"`)
	assert.Contains(t, string(answer), `"request_id":"r1"`)
	argv, err := os.ReadFile(filepath.Join(dir, "argv"))
	require.NoError(t, err)
	assert.Contains(t, string(argv), "--permission-prompt-tool\nstdio\n")
	assert.Contains(t, string(argv), "--input-format\nstream-json\n")
	row = actionRow(t, database, id)
	assert.Equal(t, "applied", row.Status)
	assert.JSONEq(t, `"<html>"`, row.ResultJSON)
	rows, err := database.ListAgentActions(db.AgentActionFilter{ConversationID: 7})
	require.NoError(t, err)
	assert.Len(t, rows, 1, "one row for one call")
}

// With no file sandbox the one-shot run gets no gate (it never opens the
// database, which here does not exist) and keeps the earlier built-ins: a
// built-in never runs outside the sandbox.
func TestOneShotChatRun_NoSandboxNoGate(t *testing.T) {
	ai.SetChatBuiltinsForTest(t, true)
	prev := aiSessionSandbox
	aiSessionSandbox = func() (*chat.ChildSandbox, error) { return nil, fmt.Errorf("no sandbox-exec") }
	t.Cleanup(func() { aiSessionSandbox = prev })
	client := ai.NewClient("sonnet", "/tmp/w.db", "/usr/bin/false")
	client.SetMCPArgs([]string{"--chat", "--surface", "main"})
	var warn strings.Builder
	closeGate, err := wiringFor("claude").queryChatGate(client, queryGateWiring{
		cfg: &config.Config{}, dbPath: "/nonexistent/w.db", warn: &warn})
	require.NoError(t, err)
	closeGate()
	assert.Contains(t, warn.String(), "chat built-ins are off")
}

// TestActionsApproveAlways_RuleErrorOnRow: Allow always on a card whose rule
// cannot be saved still approves the call once (exit 0), says why on
// stderr, and stores the error on the row while it is pending.
func TestActionsApproveAlways_RuleErrorOnRow(t *testing.T) {
	database := writeActionsConfig(t)
	t.Cleanup(func() { actionsFlagAlways = false })
	id := insertBuiltinRow(t, database, 7, "pending", "Nope\x00curl", 0)

	out, err := runActions(t, "approve", strconv.FormatInt(id, 10), "--always")
	require.NoError(t, err, out)
	assert.Contains(t, out, "rule not saved:")
	row := actionRow(t, database, id)
	assert.Equal(t, "approved", row.Status)
	var res map[string]string
	require.NoError(t, json.Unmarshal([]byte(row.ResultJSON), &res))
	assert.NotEmpty(t, res["rule_error"])
	rules, err := database.ListChatToolRules()
	require.NoError(t, err)
	assert.Empty(t, rules)
}

// TestAllowAlways_RuleWriteFailureStillAllowsOnce: the rule is saved
// ({"rule":"saved"}, and the next matching call needs no card); a card
// offering no rule refuses --always (usage error, nothing approved); a
// malformed rule fails the rule only.
func TestAllowAlways_RuleWriteFailureStillAllowsOnce(t *testing.T) {
	database := writeActionsConfig(t)
	t.Cleanup(func() { actionsFlagAlways = false })
	id := insertBuiltinRow(t, database, 7, "pending", connectorpolicy.AlwaysKey("Bash", "curl"), 0)
	out, err := runActions(t, "approve", strconv.FormatInt(id, 10), "--always")
	require.NoError(t, err, out)
	assert.NotContains(t, out, "rule not saved")
	row := actionRow(t, database, id)
	assert.Equal(t, "approved", row.Status)
	assert.JSONEq(t, `{"rule":"saved"}`, row.ResultJSON)
	rules, err := database.ListChatToolRules()
	require.NoError(t, err)
	require.Len(t, rules, 1)
	assert.Equal(t, "Bash", rules[0].Tool)
	assert.Equal(t, "curl", rules[0].Pattern)

	none := insertBuiltinRow(t, database, 7, "pending", "", 0)
	actionsFlagAlways = false
	_, err = runActions(t, "approve", strconv.FormatInt(none, 10), "--always")
	require.Error(t, err)
	assert.Equal(t, "pending", actionRow(t, database, none).Status)

	bad := insertBuiltinRow(t, database, 7, "pending", "no separator", 0)
	actionsFlagAlways = false
	out, err = runActions(t, "approve", strconv.FormatInt(bad, 10), "--always")
	require.NoError(t, err, out)
	assert.Contains(t, out, "rule not saved: the card's rule is malformed")
	assert.Equal(t, "approved", actionRow(t, database, bad).Status)
}

// TestBuiltinCall_RuleErrorSurvivesFinish: the chat process claims the
// approved row and records the call's result; the rule error the approve
// stored stays beside it.
func TestBuiltinCall_RuleErrorSurvivesFinish(t *testing.T) {
	database := writeActionsConfig(t)
	t.Cleanup(func() { actionsFlagAlways = false })
	id := insertBuiltinRow(t, database, 7, "pending", "Nope\x00curl", 0)
	_, err := runActions(t, "approve", strconv.FormatInt(id, 10), "--always")
	require.NoError(t, err)

	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test"}, database)
	_, ok, err := reg.ClaimSessionCall(id, "dead-process")
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, reg.FinishSessionCall(id, "dead-process", `"<html>"`, ""))
	row := actionRow(t, database, id)
	assert.Equal(t, "applied", row.Status)
	var res map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(row.ResultJSON), &res))
	assert.JSONEq(t, `"<html>"`, string(res["result"]))
	assert.NotEmpty(t, res["rule_error"])
}

// TestChatGate_LiveSubagentBashReachesGate runs the real claude CLI (opt in
// with WATCHTOWER_LIVE_CLI=1): a Bash call made by an Agent subagent still
// reaches the chat's gate — the sandbox and the card cover subagents too.
func TestChatGate_LiveSubagentBashReachesGate(t *testing.T) {
	if os.Getenv("WATCHTOWER_LIVE_CLI") != "1" {
		t.Skip("set WATCHTOWER_LIVE_CLI=1 to run against the real claude CLI")
	}
	claudePath, err := exec.LookPath("claude")
	require.NoError(t, err)
	ai.SetChatBuiltinsForTest(t, true)
	dbPath, database := gateTestDB(t)
	setAIChatFlags(t, "main", 7, "live-1", "", "")
	folder := t.TempDir()
	client := ai.NewClient("haiku", dbPath, claudePath)
	client.SetMCPArgs([]string{"--chat", "--surface", "main"})
	client.SetReadFolder(folder)
	closeGate, err := wiringFor("claude").queryChatGate(client, queryGateWiring{
		cfg: &config.Config{ActiveWorkspace: "test-ws"}, dbPath: dbPath, readFolder: folder, warn: os.Stderr})
	require.NoError(t, err)
	t.Cleanup(closeGate)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	chunks, errc, _ := client.Query(ctx, "", "Use the Agent tool to start a subagent whose only job is to run the "+
		"shell command `curl -sI https://example.com` with Bash. Do not run it yourself.", "")
	id := waitForBuiltinRow(t, database, 7)
	row := actionRow(t, database, id)
	assert.Equal(t, "pending", row.Status)
	cancel()
	for range chunks {
	}
	<-errc
}
