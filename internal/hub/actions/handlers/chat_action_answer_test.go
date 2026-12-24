package handlers

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/wire"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/tools"
	"watchtower/internal/tower/api"
)

// The retry and dismiss decisions of chat_action_answer (mobile Inbox spec
// §12.9): inbox.act's own rules (inboxfeed.RetryAction, DismissAction).

// failedChatAction inserts a chat's failed action of tool with error msg.
func (c *chatEnv) failedChatAction(tool, msg string) int64 {
	c.t.Helper()
	id, _ := c.chatAction(tool, "pending")
	if _, err := c.db.TransitionAgentAction(id, []string{"pending"}, "failed", "", msg); err != nil {
		c.t.Fatal(err)
	}
	return id
}

func (c *chatEnv) answer(id int64, decision string) map[string]any {
	return map[string]any{"action_id": id, "decision": decision}
}

func TestChatActionAnswer_RetryRunsApplyAfterTheAnswer(t *testing.T) {
	c := newChatEnv(t, false)
	id := c.failedChatAction("fake_send", "jira: 503")
	out := c.run("chat_action_answer", c.answer(id, "retry"))
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["status"] != "approved" {
		t.Fatalf("result %+v", out.Result)
	}
	c.h.WaitChat()
	if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, id); got != "applied" {
		t.Fatalf("status %q", got)
	}
}

func TestChatActionAnswer_RetryOfASessionCallIsRefused(t *testing.T) {
	c := newChatEnv(t, false)
	id := c.failedChatAction("claude_ai_connector_call", "session ended while the call ran; outcome unknown")
	out := c.run("chat_action_answer", c.answer(id, "retry"))
	wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
	if out.Message != "This runs only in its chat on the Mac" {
		t.Fatalf("message %q", out.Message)
	}
	if c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, id) != "failed" {
		t.Fatal("the session call moved")
	}
}

// The chat's Retry of a settled row (a chat proposal a workbench merge
// closed) is refused changed before any apply: never answered "approved".
func TestChatActionAnswer_RetryOfASettledRowIsRefused(t *testing.T) {
	c := newChatEnv(t, false)
	const reason = "workbench 2 (tools) was merged into workbench 1 (acme); ask the chat again"
	id := c.failedChatAction("fake_send", reason)
	if _, err := c.db.Exec(`UPDATE agent_actions SET dismissed_at = '2026-12-04T09:00:00Z' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	out := c.run("chat_action_answer", c.answer(id, "retry"))
	wantOutcome(t, out, wire.StatusFailed, reasonChanged)
	c.h.WaitChat()
	if got := c.scalar(`SELECT error FROM agent_actions WHERE id = ?`, id); got != reason {
		t.Fatalf("error %q", got)
	}
}

func TestChatActionAnswer_RetryOfAnAppliedRowIsNotPending(t *testing.T) {
	c := newChatEnv(t, false)
	id, sum := c.chatAction("fake_send", "pending")
	wantOutcome(t, c.run("chat_action_answer", map[string]any{"action_id": id, "decision": "approve", "args_sha256": sum}),
		wire.StatusApplied, "")
	c.h.WaitChat()
	out := c.run("chat_action_answer", c.answer(id, "retry"))
	wantOutcome(t, out, wire.StatusFailed, reasonNotPending)
	if out.Message != "Already approved" || out.Result["status"] != "applied" || out.Result["already"] != true {
		t.Fatalf("message %q result %+v", out.Message, out.Result)
	}
}

func TestChatActionAnswer_DismissOnlyAnUnknownOutcome(t *testing.T) {
	c := newChatEnv(t, false)
	plain := c.failedChatAction("fake_send", "jira: 503")
	out := c.run("chat_action_answer", c.answer(plain, "dismiss"))
	wantOutcome(t, out, wire.StatusFailed, reasonChanged)
	if c.scalar(`SELECT dismissed_at FROM agent_actions WHERE id = ?`, plain) != "" {
		t.Fatal("an ordinary failed row was dismissed")
	}
	unknown := c.failedChatAction("claude_ai_connector_call", "session ended while the call ran; outcome unknown")
	out = c.run("chat_action_answer", c.answer(unknown, "dismiss"))
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["dismissed"] != true || out.Result["already"] != false {
		t.Fatalf("result %+v", out.Result)
	}
	if c.scalar(`SELECT dismissed_at FROM agent_actions WHERE id = ?`, unknown) == "" {
		t.Fatal("not dismissed")
	}
	wantOutcome(t, c.run("chat_action_answer", c.answer(4242, "dismiss")), wire.StatusFailed, reasonNotFound)
}

func TestChatActionAnswer_DismissTwiceAnswersAlready(t *testing.T) {
	c := newChatEnv(t, false)
	id := c.failedChatAction("claude_ai_connector_call", "session ended while the call ran; outcome unknown")
	wantOutcome(t, c.run("chat_action_answer", c.answer(id, "dismiss")), wire.StatusApplied, "")
	first := c.scalar(`SELECT dismissed_at FROM agent_actions WHERE id = ?`, id)
	c.now = c.now.Add(1)
	out := c.run("chat_action_answer", c.answer(id, "dismiss"))
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["already"] != true || out.Result["dismissed"] != true {
		t.Fatalf("result %+v", out.Result)
	}
	if got := c.scalar(`SELECT dismissed_at FROM agent_actions WHERE id = ?`, id); got != first {
		t.Fatalf("written again: %q then %q", first, got)
	}
}

func TestChatActionAnswer_RetryAndDismissNeedPermissions(t *testing.T) {
	c := newChatEnv(t, true)
	failed := c.failedChatAction("fake_send", "jira: 503")
	unknown := c.failedChatAction("claude_ai_connector_call", "session ended while the call ran; outcome unknown")
	c.setGrant("permissions_allowed", false)
	wantOutcome(t, c.run("chat_action_answer", c.answer(failed, "retry")), wire.StatusFailed, reasonDeviceNotAllowed)
	wantOutcome(t, c.run("chat_action_answer", c.answer(unknown, "dismiss")), wire.StatusFailed, reasonDeviceNotAllowed)
	if c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, failed) != "failed" ||
		c.scalar(`SELECT dismissed_at FROM agent_actions WHERE id = ?`, unknown) != "" {
		t.Fatal("decided without the permissions grant")
	}
}

func TestChatActionAnswer_RetryAndDismissMainChatsOnly(t *testing.T) {
	c := newChatEnv(t, false)
	conv, _ := c.discussChat()
	id, err := c.db.InsertAgentAction(db.AgentAction{Tool: "fake_send", ArgsJSON: `{"text":"hi"}`, Surface: "chat", ConversationID: conv,
		TurnID: "T", Status: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.db.TransitionAgentAction(id, []string{"pending"}, "failed", "", "jira: 503"); err != nil {
		t.Fatal(err)
	}
	for _, decision := range []string{"retry", "dismiss"} {
		wantOutcome(t, c.run("chat_action_answer", c.answer(id, decision)), wire.StatusFailed, reasonNotFound)
	}
	if c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, id) != "failed" {
		t.Fatal("a Discuss chat's action was retried from the phone")
	}
}

// TestChatActionAnswer_RetryRacesTheInboxRetry: the chat's Retry twice and the
// Inbox's retry (inboxfeed.RetryAction, then Apply, as inbox.act runs it) on
// one failed row, all at once: Apply claims the row, so the tool runs once.
func TestChatActionAnswer_RetryRacesTheInboxRetry(t *testing.T) {
	c := newChatEnv(t, false)
	var runs atomic.Int32
	schema, err := jsonschema.For[struct {
		Text string `json:"text"`
	}](nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.reg.Register(&tools.Tool{
		Name: "fake_count", Description: "counts its runs", InputSchema: schema, Access: tools.AccessWrite,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute:  func(context.Context, *db.DB, tools.Call) (any, error) { runs.Add(1); return "ok", nil },
	}); err != nil {
		t.Fatal(err)
	}
	var held []func()
	c.h.d.Chat.Spawn = func(work func()) bool { held = append(held, work); return true }
	id := c.failedChatAction("fake_count", "flaky")
	for range 2 {
		wantOutcome(t, c.run("chat_action_answer", c.answer(id, "retry")), wire.StatusApplied, "")
	}
	row, _, run, err := inboxfeed.RetryAction(c.db, c.reg, id, c.now)
	if err != nil || !run || row == nil {
		t.Fatalf("inbox retry: run %v err %v", run, err)
	}
	var wg sync.WaitGroup
	for _, work := range held {
		wg.Go(work)
	}
	wg.Go(func() { _, _ = c.reg.Apply(context.Background(), id) })
	wg.Wait()
	c.h.WaitChat()
	if got := runs.Load(); got != 1 {
		t.Fatalf("the tool ran %d times", got)
	}
	if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, id); got != "applied" {
		t.Fatalf("status %q", got)
	}
}

// TestChatActionAnswer_RetryWhileTheHubStopsRunsNothing: a Retry the stopping
// hub cannot start answers "stopping" (nothing on disk, the row still
// failed), never applied.
func TestChatActionAnswer_RetryWhileTheHubStopsRunsNothing(t *testing.T) {
	c := newChatEnv(t, false)
	c.h.d.Chat.Spawn = func(func()) bool { return false }
	id := c.failedChatAction("fake_send", "jira: 503")
	out := c.run("chat_action_answer", c.answer(id, "retry"))
	wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
	if out.Message != chatHubStoppingMessage {
		t.Fatalf("message %q", out.Message)
	}
	c.h.WaitChat()
	if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, id); got != "failed" {
		t.Fatalf("status %q", got)
	}
}

// builtinCall inserts a chat's pending builtin_tool_call (#2595) whose card
// offers the Allow always rule alwaysKey ("" = none) and returns its id and
// args hash; the env's registry learns the tool.
func (c *chatEnv) builtinCall(alwaysKey string) (int64, string) {
	c.t.Helper()
	if _, known := c.reg.Get(tools.BuiltinToolCallTool); !known {
		if err := c.reg.Register(tools.NewBuiltinToolCall()); err != nil {
			c.t.Fatal(err)
		}
	}
	b, err := json.Marshal(tools.StoredBuiltinCall{Tool: "Bash", Input: json.RawMessage(`{"command":"git log --oneline -5"}`),
		Cwd: "/work/acme", TurnID: "T", AlwaysKey: alwaysKey, AlwaysLabel: "Allow always “git log”", Reason: "runs a command"})
	if err != nil {
		c.t.Fatal(err)
	}
	id, err := c.db.InsertAgentAction(db.AgentAction{Tool: tools.BuiltinToolCallTool, ArgsJSON: string(b), Surface: "chat",
		ConversationID: c.conversation(), TurnID: "T", Status: "pending"})
	if err != nil {
		c.t.Fatal(err)
	}
	return id, tools.ArgsSHA256(string(b))
}

func (c *chatEnv) allowAlways(id int64, sum string) actions.Outcome {
	c.t.Helper()
	return c.run("chat_action_answer", map[string]any{"action_id": id, "decision": "approve", "args_sha256": sum, "always": true})
}

// Allow always from the phone (#2595): the approve lands with the rule in
// one write, the rule's outcome on the row; the session-applied call is not
// run by the hub (its chat runs it).
func TestChatActionAnswer_AlwaysWritesRuleThenApproves(t *testing.T) {
	c := newChatEnv(t, false)
	id, sum := c.builtinCall("Bash\x00git log")
	out := c.allowAlways(id, sum)
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["status"] != "approved" {
		t.Fatalf("result %+v", out.Result)
	}
	c.h.WaitChat()
	if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, id); got != "approved" {
		t.Fatalf("status %q: the hub must not run a session call", got)
	}
	if got := c.scalar(`SELECT result_json FROM agent_actions WHERE id = ?`, id); got != `{"rule":"saved"}` {
		t.Fatalf("result_json %q", got)
	}
	if got := c.scalar(`SELECT tool || ' ' || pattern FROM chat_tool_rules`); got != "Bash git log" {
		t.Fatalf("rule %q", got)
	}
}

// Allow always on a compound card saves every rule it offers (#2874 T4).
func TestChatActionAnswer_AlwaysSavesEveryKey(t *testing.T) {
	c := newChatEnv(t, false)
	if err := c.reg.Register(tools.NewBuiltinToolCall()); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(tools.StoredBuiltinCall{Tool: "Bash", Input: json.RawMessage(`{"command":"git log | head"}`),
		Cwd: "/work/acme", TurnID: "T", AlwaysKey: "Bash\x00git log", AlwaysKeys: []string{"Bash\x00git log", "Bash\x00head"},
		AlwaysLabel: "Allow always “git log”, “head”", Reason: "runs a command"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := c.db.InsertAgentAction(db.AgentAction{Tool: tools.BuiltinToolCallTool, ArgsJSON: string(b), Surface: "chat",
		ConversationID: c.conversation(), TurnID: "T", Status: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	wantOutcome(t, c.allowAlways(id, tools.ArgsSHA256(string(b))), wire.StatusApplied, "")
	c.h.WaitChat()
	if got := c.scalar(`SELECT group_concat(tool || ' ' || pattern, ',') FROM (SELECT tool, pattern FROM chat_tool_rules ORDER BY id)`); got != "Bash git log,Bash head" {
		t.Fatalf("rules %q", got)
	}
	if got := c.scalar(`SELECT result_json FROM agent_actions WHERE id = ?`, id); got != `{"rule":"saved"}` {
		t.Fatalf("result_json %q", got)
	}
}

// A rule that cannot be saved still allows the call once; the error is on
// the row (the card's "Allowed once — the rule was not saved: …") and in
// the answer.
func TestChatActionAnswer_AlwaysRuleErrorOnRow(t *testing.T) {
	c := newChatEnv(t, false)
	id, sum := c.builtinCall("no separator")
	out := c.allowAlways(id, sum)
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["status"] != "approved" || out.Result["rule_error"] == nil {
		t.Fatalf("result %+v", out.Result)
	}
	if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, id); got != "approved" {
		t.Fatalf("status %q", got)
	}
	var stored map[string]string
	if err := json.Unmarshal([]byte(c.scalar(`SELECT result_json FROM agent_actions WHERE id = ?`, id)), &stored); err != nil {
		t.Fatal(err)
	}
	if stored["rule_error"] == "" || stored["rule"] != "" {
		t.Fatalf("result_json %+v", stored)
	}
	if got := c.scalar(`SELECT COUNT(*) FROM chat_tool_rules`); got != "0" {
		t.Fatalf("%s rules", got)
	}
}

// Allow always needs the permissions grant like any approve (Review Focus
// 5): refused, nothing written — no approval, no rule.
func TestChatActionAnswer_AlwaysNeedsPermissionsGrant(t *testing.T) {
	c := newChatEnv(t, false)
	id, sum := c.builtinCall("Bash\x00git log")
	c.setGrant("permissions_allowed", false)
	wantOutcome(t, c.allowAlways(id, sum), wire.StatusFailed, reasonDeviceNotAllowed)
	if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, id); got != "pending" {
		t.Fatalf("status %q", got)
	}
	if got := c.scalar(`SELECT COUNT(*) FROM chat_tool_rules`); got != "0" {
		t.Fatalf("%s rules", got)
	}
}

// always on a card that offers no rule (a compound command), on a reject,
// or on another tool is refused before anything is written; a stale hash is
// refused changed and saves no rule.
func TestChatActionAnswer_AlwaysRefusedWithoutARule(t *testing.T) {
	c := newChatEnv(t, false)
	none, noneSum := c.builtinCall("")
	wantOutcome(t, c.allowAlways(none, noneSum), wire.StatusFailed, reasonInvalidParams)
	send, sendSum := c.chatAction("fake_send", "pending")
	wantOutcome(t, c.allowAlways(send, sendSum), wire.StatusFailed, reasonInvalidParams)
	keyed, _ := c.builtinCall("Bash\x00git log")
	wantOutcome(t, c.run("chat_action_answer", map[string]any{"action_id": keyed, "decision": "reject", "always": true}),
		wire.StatusFailed, reasonInvalidParams)
	wantOutcome(t, c.allowAlways(keyed, "deadbeef"), wire.StatusFailed, reasonChanged)
	for _, id := range []int64{none, send, keyed} {
		if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, id); got != "pending" {
			t.Fatalf("action %d status %q", id, got)
		}
	}
	if got := c.scalar(`SELECT COUNT(*) FROM chat_tool_rules`); got != "0" {
		t.Fatalf("%s rules", got)
	}
}

// Board #1237: the phone's Reject closes a failed chat action that waits on
// a Retry — applied {"status":"rejected"}, its error kept; a settled failure
// and a NoRetry tool's failure answer not_pending and stay as they are.
func TestChatActionAnswer_RejectClosesAFailedRow(t *testing.T) {
	c := newChatEnv(t, false)
	id := c.failedChatAction("fake_send", "jira: 503")
	out := c.run("chat_action_answer", c.answer(id, "reject"))
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["status"] != "rejected" {
		t.Fatalf("result %+v", out.Result)
	}
	if got := c.scalar(`SELECT status || '|' || error FROM agent_actions WHERE id = ?`, id); got != "rejected|jira: 503" {
		t.Fatalf("row %q, want rejected with its error", got)
	}

	settled := c.failedChatAction("fake_send", "closed")
	if _, err := c.db.Exec(`UPDATE agent_actions SET dismissed_at = '2026-12-04T09:00:00Z' WHERE id = ?`, settled); err != nil {
		t.Fatal(err)
	}
	wantOutcome(t, c.run("chat_action_answer", c.answer(settled, "reject")), wire.StatusFailed, reasonNotPending)
	if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, settled); got != "failed" {
		t.Fatalf("settled row %q", got)
	}

	schema, err := jsonschema.For[struct {
		Text string `json:"text"`
	}](nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.reg.Register(&tools.Tool{
		Name: "fake_stale", Description: "never retried", InputSchema: schema, Access: tools.AccessWrite, NoRetry: true,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute:  func(context.Context, *db.DB, tools.Call) (any, error) { return nil, nil },
	}); err != nil {
		t.Fatal(err)
	}
	noRetry := c.failedChatAction("fake_stale", "the menu changed")
	wantOutcome(t, c.run("chat_action_answer", c.answer(noRetry, "reject")), wire.StatusFailed, reasonNotPending)
	if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, noRetry); got != "failed" {
		t.Fatalf("NoRetry row %q", got)
	}
}

// The always-on host's writer lease (AOH). A chat's action is never
// journalled (journal.AgentActionKeptLocal): no peer holds it, so the Mac
// decides it whatever the lease, as its own press would (owner ask #2728).
// A journalled row's writes stay fenced (chatActionFence; end to end in
// inboxfeed's TestInboxAct_KeptLocalActionsRunWithoutTheLease).

func TestChatActionAnswer_KeptLocalActionRunsWithoutTheLease(t *testing.T) {
	c := newChatEnvHolder(t, false, func() bool { return false })
	pending, sum := c.chatAction("fake_send", "pending")
	rejectMe, _ := c.chatAction("fake_send", "pending")
	unknown := c.failedChatAction("claude_ai_connector_call", "session ended while the call ran; outcome unknown")

	wantOutcome(t, c.run("chat_action_answer", map[string]any{"action_id": pending, "decision": "approve", "args_sha256": sum}), wire.StatusApplied, "")
	wantOutcome(t, c.run("chat_action_answer", c.answer(rejectMe, "reject")), wire.StatusApplied, "")
	wantOutcome(t, c.run("chat_action_answer", c.answer(unknown, "dismiss")), wire.StatusApplied, "")
	c.h.WaitChat()
	if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, pending); got != "applied" {
		t.Fatalf("approved row %q, want applied", got)
	}
	if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, rejectMe); got != "rejected" {
		t.Fatalf("rejected row %q", got)
	}
	if c.scalar(`SELECT dismissed_at FROM agent_actions WHERE id = ?`, unknown) == "" {
		t.Fatal("not dismissed")
	}
}

// A retry of a chat's failed action claims and runs it without the lease.
func TestChatActionAnswer_KeptLocalRetryRunsWithoutTheLease(t *testing.T) {
	c := newChatEnvHolder(t, false, func() bool { return false })
	id := c.failedChatAction("fake_send", "jira: 503")
	wantOutcome(t, c.run("chat_action_answer", c.answer(id, "retry")), wire.StatusApplied, "")
	c.h.WaitChat()
	if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, id); got != "applied" {
		t.Fatalf("status %q, want applied", got)
	}
}

// A stuck row's retry writes before the claim (executing → failed); for a
// chat's row that write and the claim run without the lease too.
func TestChatActionAnswer_KeptLocalStuckRetryRunsWithoutTheLease(t *testing.T) {
	c := newChatEnvHolder(t, false, func() bool { return false })
	id, _ := c.chatAction("fake_send", "executing")
	if _, err := c.db.Exec(`UPDATE agent_actions SET context_type = ?, decided_at = ? WHERE id = ?`,
		db.InboxButtonContextType, c.now.Add(-time.Hour).UTC().Format(time.RFC3339Nano), id); err != nil {
		t.Fatal(err)
	}
	wantOutcome(t, c.run("chat_action_answer", c.answer(id, "retry")), wire.StatusApplied, "")
	c.h.WaitChat()
	if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, id); got != "applied" {
		t.Fatalf("status %q, want applied", got)
	}
}

// chatActionFence: a journalled row's writes ask the lease and are refused
// not_holder while another host holds it; a chat's row gets no fence; an
// unlinked install (no lease probe) fences nothing.
func TestChatActionFence_JournalledRowStaysFenced(t *testing.T) {
	c := newChatEnvHolder(t, false, func() bool { return false })
	shared, err := c.db.InsertAgentAction(db.AgentAction{Tool: "fake_send", ArgsJSON: `{"text":"hi"}`, Surface: "inbox", Status: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	fence, err := c.h.chatActionFence(context.Background(), shared)
	if err != nil || fence == nil {
		t.Fatalf("fence %v, err %v: a journalled row must be fenced", fence != nil, err)
	}
	if _, held := notHolderOutcome(fence()); !held {
		t.Fatal("the fence did not refuse not_holder")
	}
	local, _ := c.chatAction("fake_send", "pending")
	if fence, err := c.h.chatActionFence(context.Background(), local); err != nil || fence != nil {
		t.Fatalf("a chat's row: fence %v, err %v; want none", fence != nil, err)
	}

	unlinked := newChatEnvHolder(t, false, nil)
	if fence, err := unlinked.h.chatActionFence(context.Background(), shared); err != nil || fence != nil {
		t.Fatalf("unlinked: fence %v, err %v; want none", fence != nil, err)
	}
}

// An unlinked install (no lease probe) is unchanged: the same answers run.
func TestChatActionAnswer_UnlinkedHostIsUnfenced(t *testing.T) {
	c := newChatEnvHolder(t, false, nil)
	id := c.failedChatAction("claude_ai_connector_call", "session ended while the call ran; outcome unknown")
	wantOutcome(t, c.run("chat_action_answer", c.answer(id, "dismiss")), wire.StatusApplied, "")
	pending, _ := c.chatAction("fake_send", "pending")
	wantOutcome(t, c.run("chat_action_answer", c.answer(pending, "reject")), wire.StatusApplied, "")
}

// A personal recipe's proposal whose output is gone (replaced by a later
// run) was journalled and a peer may hold it: chatActionFence keeps it
// fenced, it never reads as the Mac's own.
func TestChatActionFence_OrphanedRecipeActionStaysFenced(t *testing.T) {
	c := newChatEnvHolder(t, false, func() bool { return false })
	for _, q := range []string{
		`INSERT INTO automations (id, slug, scope, path, origin, name) VALUES (1, 'p', 'personal', 'p.md', 'owner', 'P')`,
		`INSERT INTO automation_runs (id, automation_id, trigger) VALUES (11, 1, 'manual')`,
		`INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body) VALUES (21, 1, 11, 'inbox', 't', 'b')`,
	} {
		if _, err := c.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	id, err := c.db.InsertAgentAction(db.AgentAction{Tool: "fake_send", ArgsJSON: `{"text":"hi"}`, Surface: "inbox", Status: "pending",
		ContextType: "automation_output", ContextID: "21:0:h"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.db.Exec(`DELETE FROM automation_outputs WHERE id = 21`); err != nil {
		t.Fatal(err)
	}
	fence, err := c.h.chatActionFence(context.Background(), id)
	if err != nil || fence == nil {
		t.Fatalf("fence %v, err %v: an orphaned recipe row must stay fenced", fence != nil, err)
	}
	if _, held := notHolderOutcome(fence()); !held {
		t.Fatal("the fence did not refuse not_holder")
	}
}

// A chat's proposal whose tool inserts a row the always-on hub journals
// under a bare id (create_track, remind_me) waits for the lease (owner ask
// #2739): approve and retry are refused not_holder in plain words, nothing
// written, the row as it was; reject still runs without the lease; with the
// lease the same answers run.

func (c *chatEnv) insertingAction(tool, args, status string) (int64, string) {
	c.t.Helper()
	id, err := c.db.InsertAgentAction(db.AgentAction{Tool: tool, ArgsJSON: args, Surface: "chat", ConversationID: c.conversation(),
		TurnID: "T", Status: "pending"})
	if err != nil {
		c.t.Fatal(err)
	}
	if status == "failed" {
		if _, err := c.db.TransitionAgentAction(id, []string{"pending"}, "failed", "", "boom"); err != nil {
			c.t.Fatal(err)
		}
	}
	return id, tools.ArgsSHA256(args)
}

func newInsertingChatEnv(t *testing.T, holder func() bool) *chatEnv {
	t.Helper()
	c := newChatEnvHolder(t, false, holder)
	for _, tool := range []*tools.Tool{tools.NewCreateTrack(), tools.NewRemindMe()} {
		if err := c.reg.Register(tool); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

const (
	chatTrackArgs  = `{"text":"Watch the acme launch","reason":"r"}`
	chatRemindArgs = `{"remind_at":"2026-11-20T09:00:00Z","note":"follow up","reason":"r"}`
)

func TestChatActionAnswer_KeptLocalInsertWaitsForTheLease(t *testing.T) {
	c := newInsertingChatEnv(t, func() bool { return false })
	track, sum := c.insertingAction("create_track", chatTrackArgs, "pending")
	remind, _ := c.insertingAction("remind_me", chatRemindArgs, "failed")
	reminders := c.scalar(`SELECT COUNT(*) FROM reminders`)
	for _, step := range []struct {
		id     int64
		params map[string]any
		want   string
	}{
		{track, map[string]any{"action_id": track, "decision": "approve", "args_sha256": sum}, "pending"},
		{remind, c.answer(remind, "retry"), "failed"},
	} {
		out := c.run("chat_action_answer", step.params)
		wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
		if out.Result["code"] != string(api.CodeNotHolder) || out.Message != inboxfeed.SentenceWaitsForLease {
			t.Fatalf("a%d: result %+v message %q, want not_holder in plain words", step.id, out.Result, out.Message)
		}
		c.h.WaitChat()
		if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, step.id); got != step.want {
			t.Fatalf("a%d %q, want %s", step.id, got, step.want)
		}
	}
	if n := c.scalar(`SELECT COUNT(*) FROM tracks`); n != "0" {
		t.Fatalf("%s tracks rows, want none", n)
	}
	if n := c.scalar(`SELECT COUNT(*) FROM reminders`); n != reminders {
		t.Fatalf("%s reminders rows, want %s", n, reminders)
	}
	rejectMe, _ := c.insertingAction("create_track", chatTrackArgs, "pending")
	wantOutcome(t, c.run("chat_action_answer", c.answer(rejectMe, "reject")), wire.StatusApplied, "")
	if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, rejectMe); got != "rejected" {
		t.Fatalf("rejected row %q", got)
	}
}

func TestChatActionAnswer_KeptLocalInsertRunsWithTheLease(t *testing.T) {
	for name, holder := range map[string]func() bool{"held": func() bool { return true }, "unlinked": nil} {
		t.Run(name, func(t *testing.T) {
			c := newInsertingChatEnv(t, holder)
			track, sum := c.insertingAction("create_track", chatTrackArgs, "pending")
			remind, _ := c.insertingAction("remind_me", chatRemindArgs, "failed")
			wantOutcome(t, c.run("chat_action_answer", map[string]any{"action_id": track, "decision": "approve", "args_sha256": sum}), wire.StatusApplied, "")
			wantOutcome(t, c.run("chat_action_answer", c.answer(remind, "retry")), wire.StatusApplied, "")
			c.h.WaitChat()
			for _, id := range []int64{track, remind} {
				if got := c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, id); got != "applied" {
					t.Fatalf("a%d %q, want applied", id, got)
				}
			}
			if n := c.scalar(`SELECT COUNT(*) FROM tracks`); n != "1" {
				t.Fatalf("%s tracks rows, want 1", n)
			}
		})
	}
}
