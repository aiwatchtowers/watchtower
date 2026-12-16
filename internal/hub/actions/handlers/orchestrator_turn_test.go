package handlers

import (
	"context"
	"database/sql"
	"strconv"
	"sync"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/wire"
	"watchtower/internal/policy"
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

// commitOrchestratorTurn writes a console turn as the child's start commit
// does: the owner and reply rows and the turn's key (orchestrator_turns).
func (c *chatEnv) commitOrchestratorTurn(conv int64, turnID string) int64 {
	c.t.Helper()
	owner := c.commitTurn(conv, turnID, "stop the billing session")
	if err := c.db.WithTx(func(tx *sql.Tx) error {
		return db.InsertOrchestratorTurnTx(tx, turnID, conv, owner,
			db.OrchestratorTurnAccess{Origin: "phone", Grants: "none", SentAt: c.now.UTC().Format(time.RFC3339)}, c.now)
	}); err != nil {
		c.t.Fatal(err)
	}
	return owner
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

// startWrites makes the fake runner commit each turn it starts, as the child
// does, and answer its start.
func (c *chatEnv) startWrites() {
	c.tune.start = func(t TuneTurn) (TuneStart, error) {
		return TuneStart{Started: true, OwnerMessageID: c.commitOrchestratorTurn(t.ConversationID, t.TurnID)}, nil
	}
}

// TestOrchestratorTurn_FirstUseCreatesOneChat: the context form opens the
// workbench's one console chat on first use, also for two first turns at
// once; any other context type, a workbench that does not exist, or a bad
// id is refused before a chat or a child — the tower's refusal by its own
// code's reason (refusalReason: a gone workbench not_found, a bad id
// not_supported).
func TestOrchestratorTurn_FirstUseCreatesOneChat(t *testing.T) {
	c := newChatEnv(t, true)
	wb := c.orchestratorWorkbench()
	var wg sync.WaitGroup
	outs := make([]actions.Outcome, 2)
	for i := range outs {
		r := c.request("tune_turn", nil, orchestratorTurnParams(wb, "k"+strconv.Itoa(i)))
		r.Action.CreatedAt = wire.Time{Time: c.now}
		wg.Go(func() { outs[i] = c.h.tuneTurn(context.Background(), r) })
	}
	wg.Wait()
	for _, o := range outs {
		wantOutcome(t, o, wire.StatusApplied, "")
	}
	if a, b := resultInt(t, outs[0], "conversation_id"), resultInt(t, outs[1], "conversation_id"); a != b || a <= 0 {
		t.Fatalf("conversations %d and %d, want one", a, b)
	}
	if n := c.orchestratorChats(); n != 1 {
		t.Fatalf("%d console chats, want 1", n)
	}
	for _, st := range c.tune.starts {
		if st.ContextType != db.OrchestratorContextType || st.ContextID != strconv.FormatInt(wb, 10) {
			t.Fatalf("started %+v", st)
		}
		if !st.SentAt.Equal(c.now) {
			t.Fatalf("sent at %v, want the action's %v", st.SentAt, c.now)
		}
	}

	starts := c.tune.startCount()
	for name, tc := range map[string]struct {
		params map[string]any
		reason string
	}{
		"inbox tuning context": {map[string]any{"context_type": "inbox_tuning", "context_id": "3", "text": "hi", "client_key": "k9"}, reasonInvalidParams},
		"watchman context":     {map[string]any{"context_type": db.WatchmanGoalContextType, "context_id": "3", "text": "hi", "client_key": "k9"}, reasonInvalidParams},
		"both forms":           {map[string]any{"conversation_id": 1, "context_type": db.OrchestratorContextType, "context_id": "1", "text": "hi", "client_key": "k9"}, reasonInvalidParams},
		"unknown workbench":    {orchestratorTurnParams(wb+40, "k9"), reasonNotFound},
		"bad workbench id":     {map[string]any{"context_type": db.OrchestratorContextType, "context_id": "acme", "text": "hi", "client_key": "k9"}, reasonNotSupported},
	} {
		wantOutcomeNamed(t, name, c.runTune("tune_turn", tc.params), wire.StatusFailed, tc.reason)
	}
	if n := c.orchestratorChats(); n != 1 || c.tune.startCount() != starts {
		t.Fatalf("%d chats, %d starts after the refusals", n, c.tune.startCount())
	}
}

func wantOutcomeNamed(t *testing.T, name string, got actions.Outcome, status, reason string) {
	t.Helper()
	if got.Status != status || got.Reason != reason {
		t.Errorf("%s: outcome = %+v, want %s/%s", name, got, status, reason)
	}
}

// TestOrchestratorTurn_FilesRefusedBeforeTheChat: a by-context turn with
// attachment_ids is refused (the console chat takes no files) before the
// workbench's console chat is created or a child starts (#3001).
func TestOrchestratorTurn_FilesRefusedBeforeTheChat(t *testing.T) {
	c := newChatEnv(t, true)
	wb := c.orchestratorWorkbench()
	c.startWrites()
	params := orchestratorTurnParams(wb, "k1")
	params["attachment_ids"] = []any{7}
	wantOutcome(t, c.runTune("tune_turn", params), wire.StatusFailed, reasonInvalidParams)
	if n := c.orchestratorChats(); n != 0 || c.tune.startCount() != 0 {
		t.Fatalf("%d chats, %d starts after the refusal", n, c.tune.startCount())
	}
}

// TestOrchestratorTurn_ResendAnswersFirstTurn: a resend of the key answers
// the first turn with already: true and starts no second child.
func TestOrchestratorTurn_ResendAnswersFirstTurn(t *testing.T) {
	c := newChatEnv(t, true)
	wb := c.orchestratorWorkbench()
	c.startWrites()
	first := c.runTune("tune_turn", orchestratorTurnParams(wb, "k1"))
	wantOutcome(t, first, wire.StatusApplied, "")
	again := c.runTune("tune_turn", orchestratorTurnParams(wb, "k1"))
	wantOutcome(t, again, wire.StatusApplied, "")
	if again.Result["already"] != true || resultInt(t, again, "owner_message_id") != resultInt(t, first, "owner_message_id") {
		t.Fatalf("resend %+v, first %+v", again, first)
	}
	conv := resultInt(t, first, "conversation_id")
	byID := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "stop the billing session", "client_key": "k1"})
	if byID.Result["already"] != true {
		t.Fatalf("resend by id %+v", byID)
	}
	if n := c.tune.startCount(); n != 1 {
		t.Fatalf("%d children, want 1", n)
	}
}

// TestOrchestratorTurn_ResendAfterHubRestart: a new hub (no memory of the
// first answer) finds the turn by its key and starts nothing.
func TestOrchestratorTurn_ResendAfterHubRestart(t *testing.T) {
	c := newChatEnv(t, true)
	wb := c.orchestratorWorkbench()
	c.startWrites()
	first := c.runTune("tune_turn", orchestratorTurnParams(wb, "k1"))
	wantOutcome(t, first, wire.StatusApplied, "")

	c.tune = newFakeTuneRunner()
	d := c.h.d
	d.Chat.Tune = c.tune
	c.h = Register(actions.NewDispatcher(), d)
	again := c.runTune("tune_turn", orchestratorTurnParams(wb, "k1"))
	wantOutcome(t, again, wire.StatusApplied, "")
	if again.Result["already"] != true || resultInt(t, again, "owner_message_id") != resultInt(t, first, "owner_message_id") {
		t.Fatalf("resend %+v", again)
	}
	if n := c.tune.startCount(); n != 0 {
		t.Fatalf("the new hub started %d children", n)
	}
}

// TestOrchestratorTurn_ResendAfterClear (hub half): a Clear deletes the
// messages but keeps the key, so the resend answers the first turn.
func TestOrchestratorTurn_ResendAfterClear(t *testing.T) {
	c := newChatEnv(t, true)
	wb := c.orchestratorWorkbench()
	c.startWrites()
	first := c.runTune("tune_turn", orchestratorTurnParams(wb, "k1"))
	wantOutcome(t, first, wire.StatusApplied, "")
	if _, err := c.db.Exec(`DELETE FROM chat_messages`); err != nil {
		t.Fatal(err)
	}
	again := c.runTune("tune_turn", orchestratorTurnParams(wb, "k1"))
	wantOutcome(t, again, wire.StatusApplied, "")
	if again.Result["already"] != true || resultInt(t, again, "owner_message_id") != resultInt(t, first, "owner_message_id") {
		t.Fatalf("resend %+v", again)
	}
	if n := c.tune.startCount(); n != 1 {
		t.Fatalf("%d children, want 1", n)
	}
}

// TestOrchestratorChat_ReachableByTurn: the console chat is a composed chat,
// so its id reaches tune_turn and tune_feed_request, while the main chat's
// kinds still do not see it (as TestChatHandlers_DiscussChatIsNotFound).
func TestOrchestratorChat_ReachableByTurn(t *testing.T) {
	c := newChatEnv(t, true)
	wb := c.orchestratorWorkbench()
	first := c.runTune("tune_turn", orchestratorTurnParams(wb, "k1"))
	wantOutcome(t, first, wire.StatusApplied, "")
	conv := resultInt(t, first, "conversation_id")
	out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "and the reports one", "client_key": "k2"})
	wantOutcome(t, out, wire.StatusApplied, "")
	if st := c.tune.starts[1]; st.ConversationID != conv || st.ContextType != db.OrchestratorContextType || st.ContextID != strconv.FormatInt(wb, 10) {
		t.Fatalf("started %+v", st)
	}
	wantOutcome(t, c.runTune("tune_feed_request", map[string]any{"conversation_id": conv}), wire.StatusApplied, "")
	wantOutcome(t, c.run("chat_feed_request", map[string]any{"conversation_id": conv, "purpose": "open"}), wire.StatusFailed, reasonNotFound)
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

// TestOrchestratorPolicy_QueuedTurnRefused: under any MobileSync but
// allowed, read at the call, a console turn is refused with the policy text
// (by context and by id); no child, no chat. An Inbox Tune turn is not
// this check's business.
func TestOrchestratorPolicy_QueuedTurnRefused(t *testing.T) {
	c := newChatEnv(t, true)
	wb := c.orchestratorWorkbench()
	first := c.runTune("tune_turn", orchestratorTurnParams(wb, "k1"))
	wantOutcome(t, first, wire.StatusApplied, "")
	if _, err := c.db.Exec(`DELETE FROM chat_conversations`); err != nil {
		t.Fatal(err)
	}
	mode := policy.MobileWorkbenchOnly
	c.h.d.Policy = func() string { return mode }
	for _, m := range []string{policy.MobileWorkbenchOnly, policy.MobileOff} {
		mode = m
		out := c.runTune("tune_turn", orchestratorTurnParams(wb, "k2"))
		wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
		if out.Message != orchestratorPolicyMsg {
			t.Fatalf("%s: %q", m, out.Message)
		}
	}
	if c.tune.startCount() != 1 || c.orchestratorChats() != 0 {
		t.Fatalf("%d children, %d chats", c.tune.startCount(), c.orchestratorChats())
	}

	mode = policy.MobileAllowed
	first = c.runTune("tune_turn", orchestratorTurnParams(wb, "k3"))
	wantOutcome(t, first, wire.StatusApplied, "")
	conv := resultInt(t, first, "conversation_id")
	mode = policy.MobileWorkbenchOnly
	out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "hi", "client_key": "k4"})
	wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
	if out.Message != orchestratorPolicyMsg || c.tune.startCount() != 2 {
		t.Fatalf("%+v, %d children", out, c.tune.startCount())
	}
	tune := c.tuneChat("3")
	wantOutcome(t, c.runTune("tune_turn", map[string]any{"conversation_id": tune, "text": "hi", "client_key": "k5"}), wire.StatusApplied, "")
}

// TestOrchestratorTurn_NotAllowedAtSpawn: a phone the runner finds unlinked,
// or with Chat off, at the spawn (handlers.ErrTuneNotAllowed: the grant was
// revoked while the turn waited) is answered device_not_allowed with the
// step that turns it back on, never a write failure.
func TestOrchestratorTurn_NotAllowedAtSpawn(t *testing.T) {
	c := newChatEnv(t, true)
	wb := c.orchestratorWorkbench()
	c.tune.start = func(TuneTurn) (TuneStart, error) { return TuneStart{}, ErrTuneNotAllowed }
	out := c.runTune("tune_turn", orchestratorTurnParams(wb, "k1"))
	wantOutcome(t, out, wire.StatusFailed, reasonDeviceNotAllowed)
	if out.Message == "" || out.Message == tuneStartFailed {
		t.Fatalf("message %q", out.Message)
	}
}

// TestOrchestratorTurn_ResendAfterMergeMovedTheChat: the tower's ledger
// answers a resend of the key with the chat its first chat.new made; a
// workbench merge that moved that chat to another workbench in between
// makes the resend not_found (the workbench is gone), with no child in the
// other workbench's chat.
func TestOrchestratorTurn_ResendAfterMergeMovedTheChat(t *testing.T) {
	c := newChatEnv(t, true)
	wb := c.orchestratorWorkbench()
	other := c.orchestratorWorkbench()
	c.tune.start = func(TuneTurn) (TuneStart, error) { return TuneStart{}, ErrTuneFull }
	wantOutcome(t, c.runTune("tune_turn", orchestratorTurnParams(wb, "k1")), wire.StatusFailed, reasonConversationBusy)
	if _, err := c.db.Exec(`UPDATE chat_conversations SET context_id = ? WHERE context_type = ?`,
		strconv.FormatInt(other, 10), db.OrchestratorContextType); err != nil {
		t.Fatal(err)
	}
	c.tune.start = nil
	out := c.runTune("tune_turn", orchestratorTurnParams(wb, "k1"))
	wantOutcome(t, out, wire.StatusFailed, reasonNotFound)
	if out.Message != orchestratorWorkbenchGone || c.tune.startCount() != 1 {
		t.Fatalf("%+v, %d starts", out, c.tune.startCount())
	}
}

// TestOrchestratorPolicy_WinsOverChatGate: the policy's sentence is read
// before chatGate, so a console turn under workbench_only gets it also from
// a hub with chat off (no ChatDeps, as after a restart before chat is wired)
// or without a Tune runner — by context and by id. An Inbox Tune turn there
// still gets the hub's own refusal.
func TestOrchestratorPolicy_WinsOverChatGate(t *testing.T) {
	for _, hub := range []string{"no chat", "no runner"} {
		t.Run(hub, func(t *testing.T) {
			c := newChatEnv(t, true)
			wb := c.orchestratorWorkbench()
			first := c.runTune("tune_turn", orchestratorTurnParams(wb, "k1"))
			wantOutcome(t, first, wire.StatusApplied, "")
			conv := resultInt(t, first, "conversation_id")
			if hub == "no chat" {
				c.h.d.Chat = nil
			} else {
				c.h.d.Chat.Tune = nil
			}
			c.h.d.Policy = func() string { return policy.MobileWorkbenchOnly }
			for name, params := range map[string]map[string]any{
				"context": orchestratorTurnParams(wb, "k2"),
				"id":      {"conversation_id": conv, "text": "hi", "client_key": "k3"},
			} {
				out := c.runTune("tune_turn", params)
				wantOutcome(t, out, wire.StatusFailed, reasonNotSupported)
				if out.Message != orchestratorPolicyMsg {
					t.Fatalf("%s: %q", name, out.Message)
				}
			}
			tune := c.tuneChat("3")
			out := c.runTune("tune_turn", map[string]any{"conversation_id": tune, "text": "hi", "client_key": "k5"})
			if out.Message == orchestratorPolicyMsg || out.Status != wire.StatusFailed {
				t.Fatalf("an Inbox Tune turn: %+v", out)
			}
		})
	}
}

// TestOrchestratorTurn_UnlinkedAtSpawn: a phone the runner finds unlinked at
// the spawn (ErrTuneUnlinked) is told to link it again, not to turn a grant
// on.
func TestOrchestratorTurn_UnlinkedAtSpawn(t *testing.T) {
	c := newChatEnv(t, true)
	wb := c.orchestratorWorkbench()
	c.tune.start = func(TuneTurn) (TuneStart, error) { return TuneStart{}, ErrTuneUnlinked }
	out := c.runTune("tune_turn", orchestratorTurnParams(wb, "k1"))
	wantOutcome(t, out, wire.StatusFailed, reasonDeviceNotAllowed)
	if out.Message != deviceUnlinkedMessage {
		t.Fatalf("message %q", out.Message)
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

// TestTuneTurn_ConsoleByConversationTakesFiles: once the console chat
// exists, a turn by its conversation id hands its attachment ids to the
// runner like a goal chat's turn (#3014 A1); the by-context form still
// refuses files (TestOrchestratorTurn_FilesRefusedBeforeTheChat).
func TestTuneTurn_ConsoleByConversationTakesFiles(t *testing.T) {
	c := newChatEnv(t, true)
	wb := c.orchestratorWorkbench()
	c.startWrites()
	first := c.runTune("tune_turn", orchestratorTurnParams(wb, "k1"))
	wantOutcome(t, first, wire.StatusApplied, "")
	conv := resultInt(t, first, "conversation_id")
	out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "Look", "client_key": "k2", "attachment_ids": []int64{4, 5}})
	wantOutcome(t, out, wire.StatusApplied, "")
	c.tune.mu.Lock()
	got := c.tune.starts[len(c.tune.starts)-1].AttachmentIDs
	c.tune.mu.Unlock()
	if len(got) != 2 || got[0] != 4 || got[1] != 5 {
		t.Fatalf("the runner got %v", got)
	}
}
