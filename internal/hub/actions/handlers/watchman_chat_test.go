package handlers

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/wire"
)

// goalSession is a claude session on a workbench's target.
func (c *chatEnv) goalSession() (sid, target int64) {
	c.t.Helper()
	wb, err := c.db.CreateWorkbench("acme", c.t.TempDir())
	if err != nil {
		c.t.Fatal(err)
	}
	target = c.boardTarget(wb)
	res, err := c.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 'acme', '/work', 'sid-acme', ?)`, wb, target)
	if err != nil {
		c.t.Fatal(err)
	}
	sid, _ = res.LastInsertId()
	return sid, target
}

func (e *env) boardTarget(wb int64) int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO targets (text, period_start, period_end, project_id)
		VALUES ('Ship it', '2026-10-01', '2026-10-31', ?)`, wb)
	if err != nil {
		e.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (c *chatEnv) startWatchmanChat(sid, target int64) actions.Outcome {
	c.t.Helper()
	return c.h.watchmanKinds()["watchman_chat_start"](context.Background(),
		c.request("watchman_chat_start", &sid, map[string]any{"target_id": target}))
}

func (c *chatEnv) commitTurns() {
	c.tune.start = func(t TuneTurn) (TuneStart, error) {
		return TuneStart{Started: true, OwnerMessageID: c.commitTurn(t.ConversationID, t.TurnID, t.Text)}, nil
	}
}

func TestHubWatchmanChat_RoutesToGoalConversation(t *testing.T) {
	c := newChatEnv(t, false)
	c.commitTurns()
	sid, target := c.goalSession()
	out := c.startWatchmanChat(sid, target)
	wantOutcome(t, out, wire.StatusApplied, "")
	conv := resultInt(t, out, "conversation_id")
	// Asked again (a resend, a second phone), it is the same chat.
	if again := resultInt(t, c.startWatchmanChat(sid, target), "conversation_id"); again != conv {
		t.Fatalf("chats %d and %d", conv, again)
	}

	c.arm(target)
	wantOutcome(t, c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "How far?", "client_key": "K1"}), wire.StatusApplied, "")
	c.drain()
	if got := c.tune.starts[0]; got.ConversationID != conv || got.ContextType != "watchman_goal" ||
		got.ContextID != strconv.FormatInt(target, 10) || got.TurnID != "hub-K1" || got.Text != "How far?" {
		t.Fatalf("turn %+v", got)
	}
	wantOutcome(t, c.runTune("tune_feed_request", map[string]any{"conversation_id": conv, "purpose": "open"}), wire.StatusApplied, "")
	// The Inbox's own start never hands out a Watchman chat.
	if tune := resultInt(t, c.runTune("tune_start", tuneKindParams(0)["tune_start"]), "conversation_id"); tune == conv {
		t.Fatal("tune_start answered the Watchman chat")
	}
	c.tune.start = func(TuneTurn) (TuneStart, error) { return TuneStart{}, ErrTuneFull }
	full := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "And now?", "client_key": "K2"})
	c.drain()
	if full.Status != wire.StatusApplied || c.messageCount() != 2 {
		t.Fatalf("full: %+v", full)
	}
	c.wantTaken(conv, "hub-K2")
}

// The session changed on the Mac between the phone's tap and the write.
func TestHubWatchmanChat_StartRefusals(t *testing.T) {
	c := newChatEnv(t, false)
	sid, target := c.goalSession()
	refused := func(check func(actions.Outcome)) {
		t.Helper()
		check(c.startWatchmanChat(sid, target))
		var n int
		if err := c.db.QueryRow(`SELECT COUNT(*) FROM chat_conversations`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%d chats, %v", n, err)
		}
	}
	exec := func(q string) {
		t.Helper()
		if _, err := c.db.Exec(q, sid); err != nil {
			t.Fatal(err)
		}
	}
	c.setGrant("chat_allowed", false)
	refused(func(o actions.Outcome) { wantOutcome(t, o, wire.StatusFailed, reasonDeviceNotAllowed) })
	c.setGrant("chat_allowed", true)
	exec(`UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`)
	refused(func(o actions.Outcome) { wantCode(t, o, "stale") })
	exec(`UPDATE terminal_sessions SET finished_at = '2026-10-02T00:00:00Z' WHERE id = ?`)
	refused(func(o actions.Outcome) { wantCode(t, o, "finished") })
	exec(`DELETE FROM terminal_sessions WHERE id = ?`)
	refused(func(o actions.Outcome) { wantOutcome(t, o, wire.StatusFailed, reasonNotFound) })
}

// A session covered by an armed ancestor shows that ancestor's goal, so its
// Watchman chat is the ancestor's: the phone keys the chat on the shown
// goal's target, and the hub takes it. Uncovered, the ancestor is stale.
func TestHubWatchmanChat_StartsTheShownGoalsChat(t *testing.T) {
	c := newChatEnv(t, false)
	sid, target := c.goalSession()
	var wb int64
	if err := c.db.QueryRow(`SELECT project_id FROM targets WHERE id = ?`, target).Scan(&wb); err != nil {
		t.Fatal(err)
	}
	root := c.boardTarget(wb)
	if _, err := c.db.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, root, target); err != nil {
		t.Fatal(err)
	}
	if _, err := c.db.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by) VALUES (?, 'Ship the release', '2026-12-01T00:00:00Z', 'owner_ui')`, root); err != nil {
		t.Fatal(err)
	}
	wantCode(t, c.startWatchmanChat(sid, root), "stale")
	if _, err := c.db.Exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('target', ?, '2026-12-01T00:00:00Z', 'desktop')`, root); err != nil {
		t.Fatal(err)
	}
	out := c.startWatchmanChat(sid, root)
	wantOutcome(t, out, wire.StatusApplied, "")
	var ref string
	if err := c.db.QueryRow(`SELECT context_id FROM chat_conversations WHERE id = ?`, resultInt(t, out, "conversation_id")).Scan(&ref); err != nil || ref != strconv.FormatInt(root, 10) {
		t.Fatalf("chat of %q, %v", ref, err)
	}
	wantCode(t, c.startWatchmanChat(sid, target), "stale")
}

// A replayed message is one turn, in one hub's life and over a restart in the
// middle of the turn (the child writes its rows on; the new hub reads them).
func TestHubWatchmanChat_RetrySameClientKeyOneTurn(t *testing.T) {
	c := newChatEnv(t, false)
	c.commitTurns()
	sid, target := c.goalSession()
	conv := resultInt(t, c.startWatchmanChat(sid, target), "conversation_id")
	c.arm(target)
	turn := map[string]any{"conversation_id": conv, "text": "How far?", "client_key": "K1"}
	if first := c.runTune("tune_turn", turn); first.Result["already"] != false {
		t.Fatalf("first: %+v", first)
	}
	c.drain()
	owner := resultInt(t, c.runTune("tune_turn", turn), "owner_message_id")

	c.h.d.Running = nil
	d := c.h.d
	d.Chat = &ChatDeps{Available: d.Chat.Available, Engine: d.Chat.Engine, Requests: d.Chat.Requests, Tools: d.Chat.Tools,
		FilesDir: d.Chat.FilesDir, Tune: newFakeTuneRunner()}
	restarted := Register(actions.NewDispatcher(), d)
	out := restarted.tuneKinds()["tune_turn"](context.Background(), c.request("tune_turn", nil, turn))
	if out.Result["already"] != true || resultInt(t, out, "owner_message_id") != owner {
		t.Fatalf("after the restart: %+v", out)
	}
	if n := d.Chat.Tune.(*fakeTuneRunner).startCount(); c.tune.startCount() != 1 || n != 0 {
		t.Fatalf("%d children, then %d", c.tune.startCount(), n)
	}
}

// A chat turn changes no goal and no arming itself, and a card of its chat is
// not approved by a phone without the permissions grant.
func TestHubWatchmanChat_PhoneApproveNeedsPermissions(t *testing.T) {
	c := newChatEnv(t, false)
	c.commitTurns()
	conv := resultInt(t, c.startWatchmanChat(c.goalSession()), "conversation_id")
	wantOutcome(t, c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "Add a criterion", "client_key": "K1"}), wire.StatusApplied, "")
	action, sum := c.chatAction("fake_send", "pending")
	if _, err := c.db.Exec(`UPDATE agent_actions SET conversation_id = ? WHERE id = ?`, conv, action); err != nil {
		t.Fatal(err)
	}
	c.setGrant("permissions_allowed", false)
	wantOutcome(t, c.run("chat_action_answer", map[string]any{"action_id": action, "decision": "approve", "args_sha256": sum}),
		wire.StatusFailed, reasonDeviceNotAllowed)
	var status string
	var writes int
	if err := c.db.QueryRow(`SELECT status, (SELECT COUNT(*) FROM watchman_goals) + (SELECT COUNT(*) FROM watchman_criteria)
		+ (SELECT COUNT(*) FROM watchman_arming) FROM agent_actions WHERE id = ?`, action).Scan(&status, &writes); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || writes != 0 {
		t.Fatalf("card %s, %d Watchman rows", status, writes)
	}
}

func TestHubWatchmanGoalDraft_ReturnsDraft(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	e.grant(false, false)
	var asked [2]int64
	var fail error
	e.h.d.Watchman.Draft = func(_ context.Context, target, session int64) (string, []string, error) {
		asked = [2]int64{target, session}
		return "Ship it", []string{"Tests pass"}, fail
	}
	out := e.act("watchman_goal_draft", e.sid, nil)
	wantOutcome(t, out, wire.StatusApplied, "")
	if out.Result["goal"] != "Ship it" || len(out.Result["criteria"].([]string)) != 1 || out.Result["target_id"] != int64(0) || asked != [2]int64{0, e.sid} {
		t.Fatalf("result %v, asked for %v", out.Result, asked)
	}
	e.wantNothingWritten()

	target := e.boardTarget(e.wb)
	e.exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, target, e.sid)
	if out := e.act("watchman_goal_draft", e.sid, nil); out.Result["target_id"] != target || asked[0] != target {
		t.Fatalf("result %v, asked for %v", out.Result, asked)
	}

	// The provider's error text never leaves the Mac.
	fail = errors.New("provider: secret text")
	if out := e.act("watchman_goal_draft", e.sid, nil); out.Reason != reasonWriteFailed || out.Message != watchmanDraftFailedMsg {
		t.Fatalf("failed draft: %+v", out)
	}
	asked = [2]int64{}
	e.exec(`UPDATE terminal_sessions SET finished_at = '2026-10-02T00:00:00Z' WHERE id = ?`, e.sid)
	wantCode(t, e.act("watchman_goal_draft", e.sid, nil), "finished")
	wantOutcome(t, e.act("watchman_goal_draft", 9999, nil), wire.StatusFailed, reasonNotFound)
	if asked != [2]int64{} {
		t.Fatal("the model was asked for a session that is over")
	}
	e.h.d.Watchman.Draft = nil
	wantOutcome(t, e.act("watchman_goal_draft", e.sid, nil), wire.StatusFailed, reasonNotSupported)
}

// The hub's process stops in the middle of a draft: the phone, told held, gets
// outcome_unknown at the next start, and a new request drafts again.
func TestHubWatchmanGoalDraft_HubRestart(t *testing.T) {
	e := newWatchmanSessionEnv(t)
	echoes := &lineEchoes{}
	release := make(chan struct{})
	e.h.d.Watchman.Draft = func(context.Context, int64, int64) (string, []string, error) {
		<-release
		return "Ship it", []string{"Tests pass"}, nil
	}
	timeout := e.h.d.Timeout
	e.h.d.LateEcho, e.h.d.Timeout = echoes.add, time.Nanosecond
	e.h.StartRunning()
	wantOutcome(t, e.act("watchman_goal_draft", e.sid, nil), wire.StatusHeld, "")
	first := e.h.d.Running
	e.h.StopRunning()

	e.h.d.Running = NewRunning()
	e.h.StartRunning()
	e.h.d.Running.Wait()
	if len(echoes.items) != 1 || echoes.items[0].o.Reason != reasonOutcomeUnknown {
		t.Fatalf("echoes after the restart: %+v", echoes.items)
	}
	close(release)
	first.Wait()
	e.h.d.Timeout = timeout
	wantOutcome(t, e.act("watchman_goal_draft", e.sid, nil), wire.StatusApplied, "")
	e.wantNothingWritten()
}
