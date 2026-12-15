package handlers

import (
	"strconv"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/hub/wire"
)

// orchestratorWorkbench is a live workbench for the console chat's turns.
func (c *chatEnv) orchestratorWorkbench() int64 {
	c.t.Helper()
	wb, err := c.db.CreateWorkbench("acme-web", c.t.TempDir())
	if err != nil {
		c.t.Fatal(err)
	}
	return wb
}

// orchestratorTurnParams are a context-form tune_turn of workbench wb.
func orchestratorTurnParams(wb int64, key string) map[string]any {
	return map[string]any{"context_type": db.OrchestratorContextType, "context_id": strconv.FormatInt(wb, 10),
		"text": "stop the billing session", "client_key": key}
}

func (c *chatEnv) orchestratorChats() int {
	c.t.Helper()
	var n int
	if err := c.db.QueryRow(`SELECT COUNT(*) FROM chat_conversations WHERE context_type = ?`, db.OrchestratorContextType).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}

// TestOrchestratorTurn_FilesRefusedBeforeTheChat: a by-context turn with
// attachment_ids is refused (the console chat takes no files) before the
// workbench's console chat is created or a child starts (#3001).
func TestOrchestratorTurn_FilesRefusedBeforeTheChat(t *testing.T) {
	c := newChatEnv(t, true)
	wb := c.orchestratorWorkbench()
	params := orchestratorTurnParams(wb, "k1")
	params["attachment_ids"] = []any{7}
	wantOutcome(t, c.runTune("tune_turn", params), wire.StatusFailed, reasonInvalidParams)
	if n := c.orchestratorChats(); n != 0 || c.tune.startCount() != 0 {
		t.Fatalf("%d chats, %d starts after the refusal", n, c.tune.startCount())
	}
}

// TestOrchestratorChatGrant_QueuedTurnRefused: a turn that waited while the
// owner turned Chat off for this phone is refused by the grant at the call;
// no child, no chat.
func TestOrchestratorChatGrant_QueuedTurnRefused(t *testing.T) {
	c := newChatEnv(t, true)
	wb := c.orchestratorWorkbench()
	c.setGrant("chat_allowed", false)
	wantOutcome(t, c.runTune("tune_turn", orchestratorTurnParams(wb, "k1")), wire.StatusFailed, reasonDeviceNotAllowed)
	if c.tune.startCount() != 0 || c.orchestratorChats() != 0 {
		t.Fatalf("%d children, %d chats", c.tune.startCount(), c.orchestratorChats())
	}
}

// TestOrchestratorPolicy_PrecheckInsideTheDeadline: the policy precheck runs
// inside the handlers' await (its deadline and its panic containment), not
// before it on the pass's goroutine: a policy read that panics is answered
// as the hub's internal error instead of crashing the pass.
func TestOrchestratorPolicy_PrecheckInsideTheDeadline(t *testing.T) {
	c := newChatEnv(t, true)
	wb := c.orchestratorWorkbench()
	c.h.d.Policy = func() string { panic("policy read") }
	wantOutcome(t, c.runTune("tune_turn", orchestratorTurnParams(wb, "k1")), wire.StatusFailed, reasonWriteFailed)
	if c.tune.startCount() != 0 {
		t.Fatalf("%d starts", c.tune.startCount())
	}
}
