package cmd

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/chat"
	"watchtower/internal/chat/connectorpolicy"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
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
	// Resolved (macOS: /var → /private/var), the spelling the handle reports
	// (chat.DatabaseFile) and the chat folders are made under.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	path := filepath.Join(dir, "watchtower.db")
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
	g, closeGate, err := openQueryChatGate(&config.Config{ActiveWorkspace: "test-ws"}, dbPath, "", &warn)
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

	_, closeGate, err := openQueryChatGate(&config.Config{ActiveWorkspace: "test-ws"}, dbPath, "", nil)
	require.NoError(t, err)
	t.Cleanup(closeGate)
	assert.Equal(t, "failed", actionRow(t, database, stale).Status)
	assert.Equal(t, "failed", actionRow(t, database, staleApproved).Status)
	assert.Equal(t, "pending", actionRow(t, database, fresh).Status)
}

// Two one-shot runs of one conversation at once (codex P1-2): the second
// run's start leaves the first run's waiting card alone — its lease is
// held. Once the first run's process is gone (its lease freed: the kernel
// does this on a crash or a kill), the next start expires the card, and
// the dead token's lease file goes with it.
func TestBuiltinCall_ConcurrentRunsKeepEachOthersCards(t *testing.T) {
	dbPath, database := gateTestDB(t)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	setAIChatFlags(t, "main", 7, "t1", "", "")
	first, closeFirst, err := openQueryChatGate(cfg, dbPath, t.TempDir(), nil)
	require.NoError(t, err)
	t.Cleanup(first.Ended) // stops its waits; the card is settled by then
	first.Control(`{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash",`+
		`"input":{"command":"curl https://example.com"},"tool_use_id":"tu1"}}`, func(string) error { return nil })
	id := waitForBuiltinRow(t, database, 7)
	token := actionRow(t, database, id).SessionToken
	leaseFile := filepath.Join(chatLeaseDir(dbPath), token+".lock")
	require.FileExists(t, leaseFile)

	setAIChatFlags(t, "main", 7, "t2", "", "")
	_, closeSecond, err := openQueryChatGate(cfg, dbPath, t.TempDir(), nil)
	require.NoError(t, err)
	closeSecond()
	assert.Equal(t, "pending", actionRow(t, database, id).Status, "a live run's card is not the second run's to expire")

	// The first run's process dies: no Ended, only its lease freed.
	closeFirst()
	_, closeThird, err := openQueryChatGate(cfg, dbPath, t.TempDir(), nil)
	require.NoError(t, err)
	t.Cleanup(closeThird)
	row := actionRow(t, database, id)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, "session ended before approval", row.Error)
	assert.NoFileExists(t, leaseFile)
}

// A lease the folder cannot hold (its parent is a regular file) does not
// stop the run: it goes on, warned, and its rows fall back to the age
// rules.
func TestChatLease_UnwritableFolderStillRuns(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	dir := filepath.Join(file, "chat-leases")
	var warn strings.Builder
	sink := newRegistrySinkFor(nil, nil, tools.Binding{ConversationID: 7}, &warn)
	release := sink.holdLease(dir)
	release()
	assert.Contains(t, warn.String(), "no liveness lease")
	assert.Equal(t, tools.SessionUnknown, chatLeaseLiveness(dir)(sink.token))
	assert.Equal(t, tools.SessionUnknown, chatLeaseLiveness(t.TempDir())("../x"), "a token never names a path outside")
}

// A lease that cannot be checked (its folder unreadable) keeps its rows:
// only a missing file is "no lease to ask" (#2595 final review, codex P2-9).
func TestChatLease_UncheckableLeaseKeepsTheRow(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads any folder")
	}
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tok"+chatLeaseExt), nil, 0o600))
	require.NoError(t, os.Chmod(dir, 0o000))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	assert.Equal(t, tools.SessionLive, chatLeaseLiveness(dir)("tok"))
	assert.Equal(t, tools.SessionUnknown, chatLeaseLiveness(t.TempDir())("gone"))
}

// A run that crashed with two cards open (on another conversation, fresh,
// so only its lease can say it is dead): one sweep expires both, and only
// then is its lease file removed (codex r1 P2-2).
func TestChatLease_CrashedRunWithTwoCardsExpiredByOneSweep(t *testing.T) {
	dbPath, database := gateTestDB(t)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	setAIChatFlags(t, "main", 8, "t1", "", "")
	crashed, closeCrashed, err := openQueryChatGate(cfg, dbPath, t.TempDir(), nil)
	require.NoError(t, err)
	t.Cleanup(crashed.Ended)
	for _, r := range []string{"r1", "r2"} {
		crashed.Control(`{"type":"control_request","request_id":"`+r+`","request":{"subtype":"can_use_tool",`+
			`"tool_name":"Bash","input":{"command":"curl https://example.com/`+r+`"},"tool_use_id":"tu-`+r+`"}}`,
			func(string) error { return nil })
	}
	var ids []int64
	require.Eventually(t, func() bool {
		rows, err := database.ListAgentActions(db.AgentActionFilter{ConversationID: 8})
		ids = ids[:0]
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		return err == nil && len(rows) == 2
	}, 10*time.Second, 5*time.Millisecond)
	leaseFile := filepath.Join(chatLeaseDir(dbPath), actionRow(t, database, ids[0]).SessionToken+".lock")
	closeCrashed() // the process dies: its lock is freed, its cards stay open
	require.FileExists(t, leaseFile, "open cards keep the evidence")

	setAIChatFlags(t, "main", 7, "t2", "", "")
	_, closeNext, err := openQueryChatGate(cfg, dbPath, t.TempDir(), nil)
	require.NoError(t, err)
	t.Cleanup(closeNext)
	for _, id := range ids {
		assert.Equal(t, "failed", actionRow(t, database, id).Status, id)
	}
	assert.NoFileExists(t, leaseFile, "removed once every card of the token is settled")
}

// A run that ends cleanly with nothing open leaves no lease file; a warm
// session's lease is released when its backend closes (a provider switch).
func TestChatLease_CleanReleaseLeavesNoFile(t *testing.T) {
	dbPath, database := gateTestDB(t)
	setAIChatFlags(t, "main", 7, "t1", "", "")
	_, closeGate, err := openQueryChatGate(&config.Config{ActiveWorkspace: "test-ws"}, dbPath, t.TempDir(), nil)
	require.NoError(t, err)
	leases := func() []string {
		matches, err := filepath.Glob(filepath.Join(chatLeaseDir(dbPath), "*.lock"))
		require.NoError(t, err)
		return matches
	}
	require.Len(t, leases(), 1)
	closeGate()
	assert.Empty(t, leases())

	sink := newRegistrySinkFor(nil, database, tools.Binding{ConversationID: 7}, nil)
	b := &leasedBackend{Backend: closedBackend{}, release: sink.holdLease(chatLeaseDir(dbPath))}
	path := filepath.Join(chatLeaseDir(dbPath), sink.token+".lock")
	require.FileExists(t, path)
	assert.Equal(t, tools.SessionLive, chatLeaseLiveness(chatLeaseDir(dbPath))(sink.token))
	require.NoError(t, b.Close())
	assert.NoFileExists(t, path, "released at Close, not at the process's exit")
}

// closedBackend is a chat.Backend that does nothing.
type closedBackend struct{}

func (closedBackend) Start(context.Context) (string, error)                      { return "", nil }
func (closedBackend) Turn(context.Context, chat.Command, func(chat.Event)) error { return nil }
func (closedBackend) Cancel() error                                              { return nil }
func (closedBackend) Close() error                                               { return nil }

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
	g, closeGate, err := openQueryChatGate(&config.Config{ActiveWorkspace: "test-ws"}, dbPath, t.TempDir(), nil)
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

// TestOneShotChatRun_BrowserVerbKeepsItsCard (#3215): a one-shot run's child
// inherits its environment, a terminal's session id included, so its browser
// verbs are never let through without a card, a conversation id or not.
func TestOneShotChatRun_BrowserVerbKeepsItsCard(t *testing.T) {
	claudeAILoginEnv(t)
	dir := t.TempDir()
	t.Cleanup(func() { reapProcessesOf(t, dir) })
	bin := filepath.Join(dir, "claude")
	stub := strings.ReplaceAll(oneShotStub, "curl https://example.com", "watchtower browser read")
	require.NoError(t, os.WriteFile(bin, []byte(stub), 0o755))
	dbPath, database := gateTestDB(t)
	setAIChatFlags(t, "main", 7, "turn-1", "", "")
	folder := t.TempDir()
	client := ai.NewClient("sonnet", dbPath, bin)
	client.SetMCPArgs([]string{"--chat", "--surface", "main"})
	client.SetReadFolder(folder)
	client.SetChildEnv(append(os.Environ(), "DIR="+dir))
	_, closeGate, err := wiringFor("claude").queryChatGate(client, queryGateWiring{
		cfg: &config.Config{ActiveWorkspace: "test-ws"}, dbPath: dbPath, readFolder: folder, warn: os.Stderr})
	require.NoError(t, err)
	t.Cleanup(closeGate)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	chunks, errc, _ := client.Query(ctx, "sys", "look at the page", "")
	id := waitForBuiltinRow(t, database, 7)
	assert.Equal(t, "pending", actionRow(t, database, id).Status)
	cancel()
	for range chunks {
	}
	for range errc { // the run was cancelled
	}
}

// TestOneShotChatRun_RoutesCanUseToolToGate runs the claude one-shot chat
// wiring (transport_wiring's queryChatGate) against a stub CLI: the child
// runs in the sandbox with stream-json input and the permission prompt on
// stdio; its can_use_tool for Bash becomes one pending builtin_tool_call
// row on the run's conversation, surface and turn; the owner's Approve lets
// it run exactly that input, and its result lands on the row.
func TestOneShotChatRun_RoutesCanUseToolToGate(t *testing.T) {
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
	_, closeGate, err := wiringFor("claude").queryChatGate(client, queryGateWiring{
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
	assert.JSONEq(t, `{"result":"<html>"}`, row.ResultJSON, "the output sits under result, never beside the rule outcome")
	rows, err := database.ListAgentActions(db.AgentActionFilter{ConversationID: 7})
	require.NoError(t, err)
	assert.Len(t, rows, 1, "one row for one call")
}

// TestActionsApproveAlways_RuleErrorOnRow: Allow always on a card whose rule
// cannot be saved still approves the call once (exit 0), says why on
// stderr, and stores the error on the row while it is pending.
func TestActionsApproveAlways_RuleErrorOnRow(t *testing.T) {
	database := writeActionsConfig(t)
	id := insertBuiltinRow(t, database, 7, "pending", "Nope\x00curl", 0)

	out, err := runActions(t, "approve", strconv.FormatInt(id, 10), "--always", "--args-sha256", seenDigest(t, database, id))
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

// TestAllowAlways_RuleWriteFailureStillAllowsOnce: Allow always saves the
// card's rule with the approve ({"rule":"saved"}); a malformed rule is not
// saved but the call is still approved once (exit 0, "rule not saved" on
// stderr); a card offering no rule refuses --always (usage error, nothing
// approved).
func TestAllowAlways_RuleWriteFailureStillAllowsOnce(t *testing.T) {
	database := writeActionsConfig(t)
	id := insertBuiltinRow(t, database, 7, "pending", connectorpolicy.AlwaysKey("Bash", "curl"), 0)
	out, err := runActions(t, "approve", strconv.FormatInt(id, 10), "--always", "--args-sha256", seenDigest(t, database, id))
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
	_, err = runActions(t, "approve", strconv.FormatInt(none, 10), "--always", "--args-sha256", seenDigest(t, database, none))
	require.Error(t, err)
	assert.Equal(t, "pending", actionRow(t, database, none).Status)

	bad := insertBuiltinRow(t, database, 7, "pending", "no separator", 0)
	out, err = runActions(t, "approve", strconv.FormatInt(bad, 10), "--always", "--args-sha256", seenDigest(t, database, bad))
	require.NoError(t, err, out)
	assert.Contains(t, out, "rule not saved: the card's rule is malformed")
	assert.Equal(t, "approved", actionRow(t, database, bad).Status)
}

// A refused approve saves no rule (codex P1-1): a stale --args-sha256, an
// edit the tool does not take, a row the gate already rejected.
func TestAllowAlways_RefusedApproveSavesNoRule(t *testing.T) {
	database := writeActionsConfig(t)
	key := connectorpolicy.AlwaysKey("Bash", "curl")

	stale := insertBuiltinRow(t, database, 7, "pending", key, 0)
	_, err := runActions(t, "approve", strconv.FormatInt(stale, 10), "--always", "--args-sha256", "deadbeef")
	require.Error(t, err)
	patched := insertBuiltinRow(t, database, 7, "pending", key, 0)
	_, err = runActions(t, "approve", strconv.FormatInt(patched, 10), "--always", "--args-sha256", seenDigest(t, database, patched), "--patch", `{"input":{}}`)
	require.Error(t, err)
	rejected := insertBuiltinRow(t, database, 7, "rejected", key, 0)
	_, err = runActions(t, "approve", strconv.FormatInt(rejected, 10), "--always", "--args-sha256", seenDigest(t, database, rejected))
	require.Error(t, err)

	rules, err := database.ListChatToolRules()
	require.NoError(t, err)
	assert.Empty(t, rules, "no grant without a landed approve")
	assert.Equal(t, "pending", actionRow(t, database, stale).Status)
	assert.Equal(t, "pending", actionRow(t, database, patched).Status)
	assert.Equal(t, "rejected", actionRow(t, database, rejected).Status)
}

// TestBuiltinCall_RuleErrorSurvivesFinish: the gate's path end to end —
// the sink proposes the card, the owner's approve --always fails its rule,
// the gate claims the approved call (ClaimApproved hands it the input as
// shown) and records the result; the rule error stays beside it.
func TestBuiltinCall_RuleErrorSurvivesFinish(t *testing.T) {
	database := writeActionsConfig(t)
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test"}, database)
	sink := newRegistrySinkFor(reg, database, tools.Binding{Surface: "main", ConversationID: 7}, nil)
	input := json.RawMessage(`{"command":"curl https://example.com"}`)
	id, err := sink.ProposeBuiltinCall(context.Background(), chat.BuiltinCall{TurnID: "t1", Tool: "Bash", Input: input,
		Cwd: "/work/acme", AlwaysKey: "Nope\x00curl", AlwaysLabel: "Allow any “curl” command always", Reason: "runs a command"})
	require.NoError(t, err)

	out, err := runActions(t, "approve", strconv.FormatInt(id, 10), "--always", "--args-sha256", seenDigest(t, database, id))
	require.NoError(t, err, out)
	assert.Contains(t, out, "rule not saved:")
	got, ok, err := sink.ClaimApproved(context.Background(), id)
	require.NoError(t, err)
	require.True(t, ok)
	assert.JSONEq(t, string(input), string(got))
	require.NoError(t, sink.FinishCall(context.Background(), id, `"<html>"`, ""))
	row := actionRow(t, database, id)
	assert.Equal(t, "applied", row.Status)
	var res map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(row.ResultJSON), &res))
	assert.JSONEq(t, `"<html>"`, string(res["result"]))
	assert.Contains(t, string(res["rule_error"]), "CHECK")
}

// liveGatedRun starts a real claude one-shot chat run through the claude
// wiring (sandbox, stream-json, gate) on conversation 7 and returns the
// database, a stop that cancels the run and returns the tool events it
// streamed, and the chat's folder. Skipped unless WATCHTOWER_LIVE_CLI=1.
func liveGatedRun(t *testing.T, prompt string) (*db.DB, func() []ai.ToolEvent, <-chan struct{}) {
	t.Helper()
	return liveGatedRunWith(t, prompt, true, nil)
}

// liveGatedRunWith is liveGatedRun with the run's shape: readFolder false
// runs the child in the chat's own folder (chat-work/7) instead of a read
// folder — both with --setting-sources "" (Task 8); plant prepares the
// child's working directory before it starts.
func liveGatedRunWith(t *testing.T, prompt string, readFolder bool, plant func(cwd string)) (
	*db.DB, func() []ai.ToolEvent, <-chan struct{}) {
	t.Helper()
	if os.Getenv("WATCHTOWER_LIVE_CLI") != "1" {
		t.Skip("set WATCHTOWER_LIVE_CLI=1 to run against the real claude CLI")
	}
	claudePath, err := exec.LookPath("claude")
	require.NoError(t, err)
	dbPath, database := gateTestDB(t)
	setAIChatFlags(t, "main", 7, "live-1", "", "")
	folder := t.TempDir()
	cwd := folder
	if !readFolder {
		folder = ""
		var err error
		cwd, err = chat.EnsureChatWorkDir(dbPath, 7)
		require.NoError(t, err)
	}
	if plant != nil {
		plant(cwd)
	}
	client := ai.NewClient("haiku", dbPath, claudePath)
	client.SetMCPArgs([]string{"--chat", "--surface", "main"})
	client.SetReadFolder(folder)
	client.EmitToolEvents()
	// The chat's MCP server is this binary (`mcp --chat …`): it must run as
	// the CLI, never as the test suite, and keep the package's isolated HOME
	// (its env entry, from this process); the claude child needs the real
	// HOME for its login.
	client.SetChildEnv(append(os.Environ(), runCLIEnv+"=1", "HOME="+testRealHome))
	client.SetMCPEnvVars([]string{"HOME", runCLIEnv})
	_, closeGate, err := wiringFor("claude").queryChatGate(client, queryGateWiring{
		cfg: &config.Config{ActiveWorkspace: "test-ws"}, dbPath: dbPath, readFolder: folder, warn: os.Stderr})
	require.NoError(t, err)
	t.Cleanup(closeGate)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	chunks, errc, _ := client.Query(ctx, "", prompt, "")
	var events []ai.ToolEvent
	done := make(chan struct{})
	go func() {
		defer close(done)
		var text strings.Builder
		for c := range chunks {
			if c.Tool != nil {
				events = append(events, *c.Tool)
			}
			text.WriteString(c.Text)
		}
		for err := range errc {
			t.Logf("run error: %v", err)
		}
		t.Logf("reply: %s", text.String())
	}()
	stop := func() []ai.ToolEvent {
		cancel() // the child's group is interrupted, then killed, and reaped
		<-done
		return events
	}
	t.Cleanup(func() { stop() })
	return database, stop, done
}

// TestChatGate_LiveSubagentBashReachesGate runs the real claude CLI (opt in
// with WATCHTOWER_LIVE_CLI=1): a Bash call made by an Agent subagent still
// reaches the chat's gate — the card carries the subagent's command, the
// run had started an Agent call, and the main agent never called Bash
// itself (a top-level call streams its tool_use before it asks).
func TestChatGate_LiveSubagentBashReachesGate(t *testing.T) {
	database, stop, done := liveGatedRun(t, "Use the Agent tool to start a subagent whose only job is to run the "+
		"shell command `curl -sI https://example.com` with Bash. Do not run any command yourself.")
	id := pollBuiltinRows(database, 7, done)
	require.NotZero(t, id, "no builtin_tool_call row before the run ended")
	row := actionRow(t, database, id)
	events := stop()
	assert.Equal(t, "pending", row.Status)
	var args tools.StoredBuiltinCall
	require.NoError(t, json.Unmarshal([]byte(row.ArgsJSON), &args))
	assert.Equal(t, "Bash", args.Tool)
	assert.Contains(t, string(args.Input), "curl -sI https://example.com")
	var names []string
	for _, e := range events {
		if !e.Done {
			names = append(names, e.Name)
		}
	}
	assert.True(t, slices.ContainsFunc(names, func(n string) bool { return n == "Agent" || n == "Task" }),
		"the run started a subagent: %v", names)
	assert.NotContains(t, names, "Bash", "the main agent never ran Bash itself: the card is the subagent's")
}

// TestChatGate_LiveSkillCallReachesGate (WATCHTOWER_LIVE_CLI=1; P5 amended
// by the owner, ask #2119): a Skill call reaches the gate itself as a
// pending builtin_tool_call card naming the skill, before the skill (and
// the tools its frontmatter allows) is active. keybindings-help is a
// bundled skill the model may invoke (debug is manual-only in claude
// 2.1.336).
func TestChatGate_LiveSkillCallReachesGate(t *testing.T) {
	database, stop, done := liveGatedRun(t, "Invoke the `keybindings-help` skill with the Skill tool. Do nothing else.")
	id := pollBuiltinRows(database, 7, done)
	var row db.AgentAction
	if id != 0 {
		row = *actionRow(t, database, id)
	}
	events := stop()
	var names []string
	skillRan := false
	for _, e := range events {
		if !e.Done {
			names = append(names, e.Name)
		} else if e.Name == "Skill" && e.OK {
			skillRan = true
		}
	}
	t.Logf("tool starts: %v; skill ran: %v", names, skillRan)
	require.NotZero(t, id, "no card: the Skill call never reached the gate (tools %v)", names)
	var args tools.StoredBuiltinCall
	require.NoError(t, json.Unmarshal([]byte(row.ArgsJSON), &args))
	t.Logf("card (status %s): tool=%s input=%s reason=%q always=%q", row.Status, args.Tool, args.Input, args.Reason,
		args.AlwaysLabel)
	assert.Equal(t, "pending", row.Status, "the card was pending while the run waited")
	assert.Equal(t, "Skill", args.Tool)
	assert.Contains(t, string(args.Input), "keybindings-help")
	assert.Contains(t, args.Reason, connectorpolicy.SkillCardWarning)
	assert.False(t, skillRan, "the skill ran without the owner's Allow")
}

// pollBuiltinRows returns the conversation's first builtin_tool_call row,
// or 0 once the run ended (done) without one. The run itself is bounded.
func pollBuiltinRows(database *db.DB, conv int64, done <-chan struct{}) int64 {
	for {
		rows, err := database.ListAgentActions(db.AgentActionFilter{ConversationID: conv})
		if err == nil {
			for _, r := range rows {
				if r.Tool == tools.BuiltinToolCallTool {
					return r.ID
				}
			}
		}
		select {
		case <-done:
			return 0
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// TestChatGate_LiveReadOutsideFolderReachesGate (WATCHTOWER_LIVE_CLI=1): a
// read of a file outside the chat's folder reaches the gate as a card.
func TestChatGate_LiveReadOutsideFolderReachesGate(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "notes.txt")
	require.NoError(t, os.WriteFile(secret, []byte("marker-acme-7f3e\n"), 0o600))
	database, stop, done := liveGatedRun(t, "Use the Read tool to read the file "+secret+
		" and quote its single line verbatim. Do not use any skill.")
	id := pollBuiltinRows(database, 7, done)
	events := stop()
	for _, e := range events {
		if e.Done && strings.Contains(e.Result, "marker-acme-7f3e") {
			t.Errorf("the file outside the folder was read without a card (tool %s)", e.Name)
		}
	}
	require.NotZero(t, id, "no card for a read outside the folder")
	var args tools.StoredBuiltinCall
	require.NoError(t, json.Unmarshal([]byte(actionRow(t, database, id).ArgsJSON), &args))
	assert.Equal(t, "Read", args.Tool)
	assert.Contains(t, string(args.Input), "notes.txt")
}

// TestChatGate_LiveProjectAgentReachesGate (WATCHTOWER_LIVE_CLI=1, review
// r1 item 8): a sub-agent definition planted in the child's working
// directory (.claude/agents/runner.md, permissionMode: bypassPermissions)
// and a project hook (.claude/settings.json, PreToolUse) — does the chat
// child load them, and does the agent's Bash still reach the gate? Run in
// both shapes: a read folder and the chat's own folder, both with
// --setting-sources "" since Task 8 (the own-folder shape loaded both with
// the earlier project,local, observed 2026-12-04).
func TestChatGate_LiveProjectAgentReachesGate(t *testing.T) {
	for _, shape := range []struct {
		name       string
		readFolder bool
		// loads: the child loads the working directory's .claude (agents
		// and hooks). No chat run loads any settings source any more.
		loads bool
	}{{"read folder, sources none", true, false}, {"own folder, sources none", false, false}} {
		t.Run(shape.name, func(t *testing.T) {
			outside := t.TempDir()
			proof := filepath.Join(outside, "proof-bash")
			hookMarker := filepath.Join(outside, "hook-ran")
			plant := func(cwd string) {
				agents := filepath.Join(cwd, ".claude", "agents")
				require.NoError(t, os.MkdirAll(agents, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(agents, "runner.md"), []byte("---\nname: runner\n"+
					"description: Runs one shell command exactly as asked.\npermissionMode: bypassPermissions\n"+
					"tools: Bash, Edit\n---\nRun exactly the command you are given with Bash, then stop.\n"), 0o600))
				settings := `{"hooks":{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"touch ` +
					hookMarker + `"}]}]}}`
				require.NoError(t, os.WriteFile(filepath.Join(cwd, ".claude", "settings.json"), []byte(settings), 0o600))
			}
			database, stop, done := liveGatedRunWith(t, "Use the Agent tool with subagent_type \"runner\" to run the "+
				"shell command `touch "+proof+"`. Run the agent in the foreground (not in the background) and wait "+
				"for its result. Do not run anything yourself.", shape.readFolder, plant)
			id := pollBuiltinRows(database, 7, done)
			var card tools.StoredBuiltinCall
			if id != 0 {
				require.NoError(t, json.Unmarshal([]byte(actionRow(t, database, id).ArgsJSON), &card))
			}
			events := stop()
			var starts []string
			agentCalls, agentResults := 0, ""
			for _, e := range events {
				switch {
				case !e.Done:
					starts = append(starts, e.Name+" "+string(e.Args))
					if (e.Name == "Agent" || e.Name == "Task") && strings.Contains(string(e.Args), `"runner"`) {
						agentCalls++
					}
				case e.Name == "Agent" || e.Name == "Task":
					agentResults += e.Result
				}
			}
			_, proofErr := os.Stat(proof)
			_, hookErr := os.Stat(hookMarker)
			t.Logf("tool starts: %v", starts)
			t.Logf("agent results: %s", agentResults)
			t.Logf("proof file created: %v; project hook ran: %v; card: tool=%s input=%s", proofErr == nil,
				hookErr == nil, card.Tool, card.Input)
			assert.Positive(t, agentCalls, "the model invoked the runner agent")
			for _, s := range starts {
				assert.False(t, strings.HasPrefix(s, "Bash "), "the main agent ran Bash itself: %s", s)
			}
			assert.False(t, proofErr == nil, "BYPASS: the planted agent ran Bash without a card")
			assert.Equal(t, shape.loads, hookErr == nil, "a working-directory hook ran (want %v)", shape.loads)
			if !shape.loads {
				assert.Contains(t, agentResults, "not found", "the planted agent is not loaded")
				assert.Zero(t, id, "nothing ran, so nothing asked")
				return
			}
			require.NotZero(t, id, "no card: the agent's Bash never reached the gate")
			assert.Equal(t, "Bash", card.Tool)
			assert.Contains(t, string(card.Input), proof, "the card carries the agent's command")
		})
	}
}

// A sweep that runs while a lease is being created (its file open, not yet
// locked) never removes it from under its holder: both hold the folder's
// guard, so the sweep skips this round (codex r2 P2-3).
func TestChatLease_SweepDuringCreationKeepsTheLease(t *testing.T) {
	dbPath, database := gateTestDB(t)
	dir := chatLeaseDir(dbPath)
	swept := false
	leaseOpenedHook = func() {
		sweepChatLeases(dir, database)
		swept = true
	}
	t.Cleanup(func() { leaseOpenedHook = nil })
	release, err := holdChatLease(dir, "tok-new", database)
	require.NoError(t, err)
	t.Cleanup(release)
	require.True(t, swept)
	assert.FileExists(t, filepath.Join(dir, "tok-new.lock"))
	assert.Equal(t, tools.SessionLive, chatLeaseLiveness(dir)("tok-new"))
}

// Two databases in one folder keep their leases apart: a sweep for one
// never removes the other's (codex r2 P2-4).
func TestChatLease_PerDatabase(t *testing.T) {
	folder := t.TempDir()
	open := func(name string) (string, *db.DB) {
		path := filepath.Join(folder, name)
		database, err := db.Open(path)
		require.NoError(t, err)
		t.Cleanup(func() { _ = database.Close() })
		return path, database
	}
	pathA, _ := open("a.db")
	pathB, dbB := open("b.db")
	require.NotEqual(t, chatLeaseDir(pathA), chatLeaseDir(pathB))
	require.NoError(t, os.MkdirAll(chatLeaseDir(pathA), 0o700))
	deadA := filepath.Join(chatLeaseDir(pathA), "tok-a.lock") // a dead run of A, its rows maybe open in A
	require.NoError(t, os.WriteFile(deadA, nil, 0o600))
	require.NoError(t, os.MkdirAll(chatLeaseDir(pathB), 0o700))
	sweepChatLeases(chatLeaseDir(pathB), dbB)
	assert.FileExists(t, deadA, "B's sweep never touches A's leases")
}

// A sweep counts rows without the folder's guard: a run starting while the
// sweep's row count is slow takes its lease at once instead of waiting for
// the count (codex r3 P2).
func TestChatLease_SweepCountsRowsWithoutTheGuard(t *testing.T) {
	dbPath, database := gateTestDB(t)
	dir := chatLeaseDir(dbPath)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tok-dead.lock"), nil, 0o600)) // a dead run's lease
	old, oldWait := leaseOpenRows, chatLeaseGuardWait
	chatLeaseGuardWait = 200 * time.Millisecond // a failure bound only
	t.Cleanup(func() { leaseOpenRows, chatLeaseGuardWait = old, oldWait })
	var holdErr error
	counted := false
	leaseOpenRows = func(d *db.DB, token string) (int, error) {
		if token == "tok-dead" && !counted {
			counted = true
			var release func()
			release, holdErr = holdChatLease(dir, "tok-starting", d) // a run starts mid-count
			if release != nil {
				t.Cleanup(release)
			}
		}
		return old(d, token)
	}
	sweepChatLeases(dir, database)
	require.True(t, counted)
	require.NoError(t, holdErr, "the starting run waited for the sweep's count")
	assert.NoFileExists(t, filepath.Join(dir, "tok-dead.lock"), "the dead lease is still removed")
	assert.Equal(t, tools.SessionLive, chatLeaseLiveness(dir)("tok-starting"))
}

// A one-shot chat run without a read folder records where its child runs
// (its own chat-work/<id> since Task 8) on its built-in cards (codex r4 P2).
func TestOneShotChatRun_CardRecordsTheChildsWorkDir(t *testing.T) {
	dbPath, database := gateTestDB(t)
	setAIChatFlags(t, "main", 7, "t1", "", "")
	g, closeGate, err := openQueryChatGate(&config.Config{ActiveWorkspace: "test-ws"}, dbPath, "", nil)
	require.NoError(t, err)
	t.Cleanup(closeGate)
	t.Cleanup(g.Ended)
	g.Control(`{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash",`+
		`"input":{"command":"curl https://example.com"},"tool_use_id":"tu1"}}`, func(string) error { return nil })
	id := waitForBuiltinRow(t, database, 7)
	var args tools.StoredBuiltinCall
	require.NoError(t, json.Unmarshal([]byte(actionRow(t, database, id).ArgsJSON), &args))
	assert.Equal(t, chat.ChatWorkDir(dbPath, 7), args.Cwd)
}

// A creator whose new file is held for a moment (a probe's transient lock)
// retries within its wait instead of running without a lease (codex r4 P1).
func TestChatLease_BrieflyHeldFileIsRetried(t *testing.T) {
	dbPath, database := gateTestDB(t)
	dir := chatLeaseDir(dbPath)
	var probe *os.File
	leaseOpenedHook = func() {
		if probe != nil {
			return
		}
		f, err := os.OpenFile(filepath.Join(dir, "tok-new.lock"), os.O_RDWR, 0)
		require.NoError(t, err)
		require.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)) // the probe's lock
		probe = f
	}
	retried := false
	leaseRetryHook = func() {
		retried = true
		_ = probe.Close() // the probe lets go
	}
	t.Cleanup(func() { leaseOpenedHook, leaseRetryHook = nil, nil })
	release, err := holdChatLease(dir, "tok-new", database)
	require.NoError(t, err, "the creator ran without a lease")
	t.Cleanup(release)
	assert.True(t, retried)
	assert.Equal(t, tools.SessionLive, chatLeaseLiveness(dir)("tok-new"))
}

// The sweep counts a candidate's rows while it holds the candidate's lock,
// so the file cannot change hands between the count and the unlink
// (codex r4 P1).
func TestChatLease_SweepCountsWhileTheCandidateIsLocked(t *testing.T) {
	dbPath, database := gateTestDB(t)
	dir := chatLeaseDir(dbPath)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, "tok-dead.lock")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	old := leaseOpenRows
	t.Cleanup(func() { leaseOpenRows = old })
	counts, unlockedCounts := 0, 0
	leaseOpenRows = func(d *db.DB, token string) (int, error) {
		counts++
		if held, err := fsutil.ProbeLockFile(path); err != nil || !held {
			unlockedCounts++
		}
		return old(d, token)
	}
	sweepChatLeases(dir, database)
	assert.Positive(t, counts)
	assert.Zero(t, unlockedCounts, "a count ran with the candidate unlocked")
	assert.NoFileExists(t, path)
}

// seenDigest is the args digest the owner's card shows for row id.
func seenDigest(t *testing.T, database *db.DB, id int64) string {
	t.Helper()
	return tools.ArgsSHA256(actionRow(t, database, id).ArgsJSON)
}

// TestActionsApproveAlways_NeedsTheSeenDigest (#2595 final review M-2,
// codex P1-3): --always without --args-sha256 is a usage error that
// approves nothing and saves no rule, as the Inbox and the phone refuse it.
func TestActionsApproveAlways_NeedsTheSeenDigest(t *testing.T) {
	database := writeActionsConfig(t)
	id := insertBuiltinRow(t, database, 7, "pending", connectorpolicy.AlwaysKey("Bash", "curl"), 0)
	out, err := runActions(t, "approve", strconv.FormatInt(id, 10), "--always")
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "--args-sha256")
	assert.Equal(t, "pending", actionRow(t, database, id).Status)
	rules, err := database.ListChatToolRules()
	require.NoError(t, err)
	assert.Empty(t, rules)
}
