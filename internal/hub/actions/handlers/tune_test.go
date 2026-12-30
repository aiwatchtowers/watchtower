package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
)

// fakeTuneRunner is the hub's Tune runner with a scripted start: no child
// process. start (nil = a started turn writing its rows) runs in Start.
type fakeTuneRunner struct {
	mu      sync.Mutex
	starts  []TuneTurn
	start   func(TuneTurn) (TuneStart, error)
	cancels []string
	running map[string]string // "<conv>/<turn>" → the device that started the hub's own child
	held    map[int64]bool    // the conversation's turn lock is held
	// signalErr (nil = none) fails the Stop's signal.
	signalErr error
	// claim (nil = none) is a started child taking its message out of
	// chat_taken_turns, as the transaction of its owner row does.
	claim func(TuneTurn)
}

func newFakeTuneRunner() *fakeTuneRunner {
	return &fakeTuneRunner{running: map[string]string{}, held: map[int64]bool{}}
}

func (f *fakeTuneRunner) Start(_ context.Context, t TuneTurn) (TuneStart, error) {
	f.mu.Lock()
	f.starts = append(f.starts, t)
	start, claim := f.start, f.claim
	f.mu.Unlock()
	st, err := TuneStart{Started: true}, error(nil)
	if start != nil {
		st, err = start(t)
	}
	if st.Started && t.Taken() && claim != nil {
		claim(t)
	}
	return st, err
}

func (f *fakeTuneRunner) Runs(conv int64, turnID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.running[fmt.Sprintf("%d/%s", conv, turnID)]
	return ok
}

func (f *fakeTuneRunner) Cancel(conv int64, turnID, device string) (found, otherDevice bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := fmt.Sprintf("%d/%s", conv, turnID)
	owner, ok := f.running[key]
	if !ok {
		return false, false, nil
	}
	if owner != device {
		return true, true, nil
	}
	if f.signalErr != nil {
		return true, false, f.signalErr
	}
	f.cancels = append(f.cancels, key)
	return true, false, nil
}

func (f *fakeTuneRunner) HubTurn(conv int64) (turn, device string, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	prefix := fmt.Sprintf("%d/", conv)
	for key, dev := range f.running {
		if strings.HasPrefix(key, prefix) {
			return strings.TrimPrefix(key, prefix), dev, true
		}
	}
	return "", "", false
}

func (f *fakeTuneRunner) Held(conv int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held[conv], nil
}

func (f *fakeTuneRunner) startCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.starts)
}

// tuneChat is an Inbox Tune conversation in folder.
func (c *chatEnv) tuneChat(folder string) int64 {
	c.t.Helper()
	res, err := c.db.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', 'inbox_tuning', ?, 1, 1)`, folder)
	if err != nil {
		c.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// commitTurn writes a turn's owner and reply rows as a composed child's
// start commit leaves them; it returns the owner row's id.
func (c *chatEnv) commitTurn(conv int64, turnID, text string) int64 {
	c.t.Helper()
	res, err := c.db.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', ?, 2, ?)`,
		conv, text, turnID)
	if err != nil {
		c.t.Fatal(err)
	}
	owner, _ := res.LastInsertId()
	if _, err := c.db.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, status)
		VALUES (?, 'assistant', '', 2, ?, 'partial')`, conv, turnID); err != nil {
		c.t.Fatal(err)
	}
	return owner
}

func (c *chatEnv) messageCount() int {
	c.t.Helper()
	var n int
	if err := c.db.QueryRow(`SELECT COUNT(*) FROM chat_messages`).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}

// runTune applies a Tune kind with params through its registered handler.
func (c *chatEnv) runTune(kind string, params map[string]any) actions.Outcome {
	c.t.Helper()
	r := c.request(kind, nil, params)
	r.Action.CreatedAt = wire.Time{Time: c.now}
	fn, ok := c.h.tuneKinds()[kind]
	if !ok {
		c.t.Fatalf("no tune kind %s", kind)
	}
	return fn(context.Background(), r)
}

func tuneKindParams(conv int64) map[string]map[string]any {
	return map[string]map[string]any{
		"tune_start":         {"folder_id": 7, "new": false, "client_key": "K-start"},
		"tune_turn":          {"conversation_id": conv, "text": "Why is this here?", "client_key": "K-turn"},
		"tune_cancel":        {"conversation_id": conv, "turn_id": "hub-K-turn"},
		"tune_feed_request":  {"conversation_id": conv, "purpose": "open"},
		"tune_branch_select": {"conversation_id": conv, "message_id": 1},
	}
}

func resultInt(t *testing.T, o actions.Outcome, key string) int64 {
	t.Helper()
	switch v := o.Result[key].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	}
	t.Fatalf("result %s = %#v (%+v)", key, o.Result[key], o)
	return 0
}

func TestTuneStart_ReusesTheNewestOrCreates(t *testing.T) {
	c := newChatEnv(t, false)
	created := c.runTune("tune_start", map[string]any{"folder_id": 7, "new": false, "client_key": "K1"})
	if created.Status != wire.StatusApplied {
		t.Fatalf("first start: %+v", created)
	}
	first := resultInt(t, created, "conversation_id")
	var ctxType, ctxID string
	if err := c.db.QueryRow(`SELECT context_type, context_id FROM chat_conversations WHERE id = ?`, first).Scan(&ctxType, &ctxID); err != nil {
		t.Fatal(err)
	}
	if ctxType != "inbox_tuning" || ctxID != "7" {
		t.Fatalf("created in %s %s", ctxType, ctxID)
	}
	reused := c.runTune("tune_start", map[string]any{"folder_id": 9, "new": false, "client_key": "K2"})
	if got := resultInt(t, reused, "conversation_id"); got != first {
		t.Fatalf("new=false answers the newest Tune chat of any folder: %d, want %d", got, first)
	}
	fresh := c.runTune("tune_start", map[string]any{"folder_id": 9, "new": true, "client_key": "K3"})
	second := resultInt(t, fresh, "conversation_id")
	if second == first {
		t.Fatal("new=true makes a new chat")
	}
	again := c.runTune("tune_start", map[string]any{"folder_id": 9, "new": true, "client_key": "K3"})
	if got := resultInt(t, again, "conversation_id"); got != second {
		t.Fatalf("a repeated client_key answers the first id: %d, want %d", got, second)
	}
	var n int
	if err := c.db.QueryRow(`SELECT COUNT(*) FROM chat_conversations WHERE context_type = 'inbox_tuning'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("%d Tune chats (%v)", n, err)
	}
	if out := c.runTune("tune_start", map[string]any{"folder_id": 9, "new": true}); out.Reason != reasonInvalidParams {
		t.Fatalf("no client_key: %+v", out)
	}
}

func TestTuneStart_NeedsTheChatGrant(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	c.setGrant("chat_allowed", false)
	for kind, params := range tuneKindParams(conv) {
		if out := c.runTune(kind, params); out.Reason != reasonDeviceNotAllowed {
			t.Errorf("%s: %+v", kind, out)
		}
	}
	if c.tune.startCount() != 0 || c.messageCount() != 0 {
		t.Fatal("a refused device started a turn")
	}
}

func TestTuneStart_RefusedWhileChatIsOff(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	c.on, c.reason = false, wire.ChatOffNotRelay
	for kind, params := range tuneKindParams(conv) {
		out := c.runTune(kind, params)
		if out.Reason != reasonNotSupported || out.Message != chatOffMessages[wire.ChatOffNotRelay] {
			t.Errorf("%s: %+v", kind, out)
		}
	}
	var n int
	if err := c.db.QueryRow(`SELECT COUNT(*) FROM chat_conversations`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d chats (%v)", n, err)
	}
}

func TestTuneStart_RevokedDeviceIsRefusedWhileAnotherPhoneHoldsChat(t *testing.T) {
	c := newChatEnv(t, false)
	other := secure.ID{0x0e, 0x0f}
	if err := c.env.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		return state.LinkDevice(tx, state.Device{ID: other.String(), Name: "second", Scope: "private", LinkedAt: c.now, ChatAllowed: true})
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.env.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE devices SET chat_allowed = 0 WHERE device_id = ?`, c.device.String())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"folder_id": 7, "new": true, "client_key": "K1"}
	if out := c.runTune("tune_start", params); out.Reason != reasonDeviceNotAllowed {
		t.Fatalf("revoked phone: %+v", out)
	}
	c.device = other
	if out := c.runTune("tune_start", params); out.Status != wire.StatusApplied {
		t.Fatalf("the phone that holds chat: %+v", out)
	}
}

func TestTuneTurn_ResendWithTheSameKeyIsAnsweredWithTheFirstTurn(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	var owner int64
	c.tune.start = func(tt TuneTurn) (TuneStart, error) {
		owner = c.commitTurn(tt.ConversationID, tt.TurnID, tt.Text)
		return TuneStart{Started: true, OwnerMessageID: owner}, nil
	}
	params := map[string]any{"conversation_id": conv, "text": "Why is this here?", "client_key": "K1"}
	first := c.runTune("tune_turn", params)
	if first.Status != wire.StatusApplied || first.Result["already"] != false || first.Result["turn_id"] != "hub-K1" {
		t.Fatalf("first: %+v", first)
	}
	if got := c.tune.starts[0]; got.ContextType != "inbox_tuning" || got.ContextID != "7" || got.TurnID != "hub-K1" || got.Text != "Why is this here?" || got.Device != c.device.String() {
		t.Fatalf("turn %+v", got)
	}
	again := c.runTune("tune_turn", params)
	if again.Status != wire.StatusApplied || again.Result["already"] != true || resultInt(t, again, "owner_message_id") != owner {
		t.Fatalf("resend: %+v", again)
	}
	if c.tune.startCount() != 1 {
		t.Fatalf("%d children for one key", c.tune.startCount())
	}
}

// TestTuneTurn_ResendWaitsForTheFirstStart: tune_turn is serialized per
// conversation, so a resend sent while the first child is still starting
// waits for its start and is answered with it.
func TestTuneTurn_ResendWaitsForTheFirstStart(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	entered, release := make(chan struct{}), make(chan struct{})
	c.tune.start = func(tt TuneTurn) (TuneStart, error) {
		close(entered)
		<-release
		owner := c.commitTurn(tt.ConversationID, tt.TurnID, tt.Text)
		return TuneStart{Started: true, OwnerMessageID: owner}, nil
	}
	params := map[string]any{"conversation_id": conv, "text": "Hi", "client_key": "K1"}
	firstDone := make(chan actions.Outcome, 1)
	go func() { firstDone <- c.runTune("tune_turn", params) }()
	<-entered
	secondDone := make(chan actions.Outcome, 1)
	r := c.request("tune_turn", nil, params)
	go func() { secondDone <- c.h.tuneKinds()["tune_turn"](context.Background(), r) }()
	close(release)
	first, second := <-firstDone, <-secondDone
	if first.Result["already"] != false || second.Result["already"] != true || c.tune.startCount() != 1 {
		t.Fatalf("first %+v second %+v, %d starts", first, second, c.tune.startCount())
	}
}

func TestTuneTurn_StartCommittedThenChildDiedIsApplied(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	var owner int64
	c.tune.start = func(tt TuneTurn) (TuneStart, error) {
		owner = c.commitTurn(tt.ConversationID, tt.TurnID, tt.Text)
		return TuneStart{}, nil // died before `started`
	}
	params := map[string]any{"conversation_id": conv, "text": "Hi", "client_key": "K1"}
	out := c.runTune("tune_turn", params)
	if out.Status != wire.StatusApplied || out.Result["already"] != false || resultInt(t, out, "owner_message_id") != owner {
		t.Fatalf("ambiguous start: %+v", out)
	}
	if again := c.runTune("tune_turn", params); again.Result["already"] != true || c.tune.startCount() != 1 {
		t.Fatalf("resend: %+v, %d starts", again, c.tune.startCount())
	}
}

func TestTuneTurn_BusyWhenTheMacHoldsTheTurn(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	c.tune.start = func(TuneTurn) (TuneStart, error) {
		return TuneStart{Errored: true, Reason: "conversation_busy"}, nil
	}
	out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "Hi", "client_key": "K1"})
	if out.Reason != reasonConversationBusy || out.Message != chatBusyMessage {
		t.Fatalf("%+v", out)
	}
	if c.messageCount() != 0 {
		t.Fatal("a busy send wrote rows")
	}
}

func TestTuneTurn_ThirdConcurrentTurnIsBusy(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	c.tune.start = func(TuneTurn) (TuneStart, error) { return TuneStart{}, ErrTuneFull }
	out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "Hi", "client_key": "K1"})
	if out.Reason != reasonConversationBusy || out.Message != tuneFullMessage {
		t.Fatalf("%+v", out)
	}
}

func TestTuneTurn_FailedStartWritesNothing(t *testing.T) {
	for name, start := range map[string]TuneStart{
		"an error event, exit 0":   {Errored: true, Reason: ""},
		"no event at all, exit 1":  {},
		"an unknown reason":        {Errored: true, Reason: "provider_unavailable"},
		"a stopping hub's refusal": {},
	} {
		t.Run(name, func(t *testing.T) {
			c := newChatEnv(t, false)
			conv := c.tuneChat("7")
			c.tune.start = func(TuneTurn) (TuneStart, error) {
				if name == "a stopping hub's refusal" {
					return TuneStart{}, ErrTuneStopping
				}
				return start, nil
			}
			out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "Hi", "client_key": "K1"})
			want := reasonWriteFailed
			if name == "a stopping hub's refusal" {
				want = reasonNotSupported
			}
			if out.Reason != want || out.Status != wire.StatusFailed {
				t.Fatalf("%+v", out)
			}
			if c.messageCount() != 0 {
				t.Fatal("the hub wrote rows")
			}
		})
	}
}

func TestTuneTurn_GoneOrNotATuneChatIsNotFound(t *testing.T) {
	c := newChatEnv(t, false)
	main := c.conversation()
	res, err := c.db.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('t', 'target', '7', 1, 1)`)
	if err != nil {
		t.Fatal(err)
	}
	target, _ := res.LastInsertId()
	for _, conv := range []int64{main, target, 999} {
		for kind, params := range tuneKindParams(conv) {
			if kind == "tune_start" {
				continue
			}
			if out := c.runTune(kind, params); out.Reason != reasonNotFound {
				t.Errorf("chat %d %s: %+v", conv, kind, out)
			}
		}
	}
	if c.tune.startCount() != 0 {
		t.Fatal("a child was spawned for a chat that is not a Tune chat")
	}
	// The child's own check (the chat deleted between the hub's lookup and
	// its start) answers not_found too.
	tune := c.tuneChat("7")
	c.tune.start = func(TuneTurn) (TuneStart, error) { return TuneStart{Errored: true, Reason: "not_found"}, nil }
	if out := c.runTune("tune_turn", map[string]any{"conversation_id": tune, "text": "Hi", "client_key": "K"}); out.Reason != reasonNotFound {
		t.Fatalf("the child's not_found: %+v", out)
	}
}

func TestTuneTurn_TextOverTheCapIsRefused(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	for _, text := range []string{"", "  \n ", strings.Repeat("é", MaxChatText+1)} {
		out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": text, "client_key": "K"})
		if out.Reason != reasonInvalidParams {
			t.Errorf("%d runes: %+v", len([]rune(text)), out)
		}
	}
	if out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "Hi"}); out.Reason != reasonInvalidParams {
		t.Errorf("no client_key: %+v", out)
	}
	if c.tune.startCount() != 0 {
		t.Fatal("a refused text started a child")
	}
	if out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": strings.Repeat("é", MaxChatText), "client_key": "K"}); out.Status != wire.StatusApplied {
		t.Fatalf("at the cap: %+v", out)
	}
}

// TestTuneTurn_RestartBeforeTheFirstCommitAnswersTheFirstTurn: a
// replacement hub's child for the same key found the first child's rows
// under the lock (turn_exists) and wrote nothing: the hub answers the first
// turn.
func TestTuneTurn_RestartBeforeTheFirstCommitAnswersTheFirstTurn(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	var owner int64
	c.tune.start = func(tt TuneTurn) (TuneStart, error) {
		owner = c.commitTurn(tt.ConversationID, tt.TurnID, tt.Text) // the orphan's commit
		return TuneStart{Errored: true, Reason: "turn_exists"}, nil
	}
	out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "Hi", "client_key": "K1"})
	if out.Status != wire.StatusApplied || out.Result["already"] != true || resultInt(t, out, "owner_message_id") != owner {
		t.Fatalf("%+v", out)
	}
}

func TestTuneTurn_BusyOnAnOrphanThatCommittedIsApplied(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	var owner int64
	c.tune.start = func(tt TuneTurn) (TuneStart, error) {
		owner = c.commitTurn(tt.ConversationID, tt.TurnID, tt.Text) // the orphan committed while this child waited
		return TuneStart{Errored: true, Reason: "conversation_busy"}, nil
	}
	out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "Hi", "client_key": "K1"})
	if out.Status != wire.StatusApplied || out.Result["already"] != true || resultInt(t, out, "owner_message_id") != owner {
		t.Fatalf("%+v", out)
	}
}

func TestTuneCancel_StopsOnlyTheHubsTurn(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	c.tune.running[fmt.Sprintf("%d/hub-K1", conv)] = c.device.String()
	c.tune.held[conv] = true
	// A late Stop of an earlier turn while this phone's next turn holds
	// the lock: that turn already ended.
	if late := c.runTune("tune_cancel", map[string]any{"conversation_id": conv, "turn_id": "hub-K0"}); late.Result["already"] != true {
		t.Fatalf("a late Stop: %+v", late)
	}
	other := c.device
	c.device = secure.ID{0x0e, 0x0f}
	if err := c.env.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		return state.LinkDevice(tx, state.Device{ID: c.device.String(), Name: "second", Scope: "private", LinkedAt: c.now, ChatAllowed: true})
	}); err != nil {
		t.Fatal(err)
	}
	if out := c.runTune("tune_cancel", map[string]any{"conversation_id": conv, "turn_id": "hub-K1"}); out.Reason != reasonNotPermitted ||
		out.Message != tuneOtherPhoneMessage {
		t.Fatalf("another phone's turn: %+v", out)
	}
	c.device = other
	out := c.runTune("tune_cancel", map[string]any{"conversation_id": conv, "turn_id": "hub-K1"})
	if out.Status != wire.StatusApplied || out.Result["already"] != false || len(c.tune.cancels) != 1 {
		t.Fatalf("the hub's own turn: %+v, cancels %v", out, c.tune.cancels)
	}
	delete(c.tune.running, fmt.Sprintf("%d/hub-K1", conv))
	mac := c.runTune("tune_cancel", map[string]any{"conversation_id": conv, "turn_id": "mac-turn"})
	if mac.Reason != reasonNotPermitted || mac.Message != tuneMacTurnMessage {
		t.Fatalf("a Mac turn: %+v", mac)
	}
	if len(c.tune.cancels) != 1 {
		t.Fatal("a turn of another device was signalled")
	}
}

func TestTuneCancel_AfterTheEndIsAlready(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	out := c.runTune("tune_cancel", map[string]any{"conversation_id": conv, "turn_id": "hub-K1"})
	if out.Status != wire.StatusApplied || out.Result["already"] != true {
		t.Fatalf("%+v", out)
	}
	if out := c.runTune("tune_cancel", map[string]any{"conversation_id": conv}); out.Reason != reasonInvalidParams {
		t.Fatalf("no turn id: %+v", out)
	}
}

func TestTuneFeedRequest_WatchesOnlyATuneChat(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	if out := c.runTune("tune_feed_request", map[string]any{"conversation_id": conv, "purpose": "prefetch"}); out.Status != wire.StatusApplied {
		t.Fatalf("%+v", out)
	}
	if out := c.runTune("tune_feed_request", map[string]any{"conversation_id": conv}); out.Status != wire.StatusApplied {
		t.Fatalf("no purpose reads as open: %+v", out)
	}
	at := c.now.Unix()
	want := []string{fmt.Sprintf("%d/prefetch/%d", conv, at), fmt.Sprintf("%d/open/%d", conv, at)}
	if !slices.Equal(c.requests.tunes, want) || len(c.requests.feeds) != 0 {
		t.Fatalf("tune watches %v, chat watches %v", c.requests.tunes, c.requests.feeds)
	}
	if out := c.runTune("tune_feed_request", map[string]any{"conversation_id": conv, "purpose": "later"}); out.Reason != reasonInvalidParams {
		t.Fatalf("bad purpose: %+v", out)
	}
}

type tuneFixture struct {
	Actions []struct {
		Name       string                     `json:"name"`
		Kind       string                     `json:"kind"`
		Params     map[string]json.RawMessage `json:"params"`
		ResultKeys []string                   `json:"result_keys"`
	} `json:"actions"`
	Refusal struct {
		Kind    string `json:"kind"`
		Status  string `json:"status"`
		Reason  string `json:"reason"`
		Message string `json:"message"`
	} `json:"refusal"`
}

// TestTuneKinds_MatchTheKitFixture runs the phone's Tune params
// (WatchtowerKit/Tests/Fixtures/chat/tune.json, which the phone's
// TuneWireTests decode too) through the handlers: every case is applied
// with the result keys it names, every Tune kind has a case, and the
// fixture's refusal is the one the handler answers.
func TestTuneKinds_MatchTheKitFixture(t *testing.T) {
	raw, err := os.ReadFile("../../../../WatchtowerKit/Tests/Fixtures/chat/tune.json")
	if err != nil {
		t.Fatal(err)
	}
	var f tuneFixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	c := newChatEnv(t, false)
	if conv := c.tuneChat("7"); conv != 1 {
		t.Fatalf("seed chat %d", conv)
	}
	c.tune.start = func(tt TuneTurn) (TuneStart, error) {
		return TuneStart{Started: true, OwnerMessageID: c.commitTurn(tt.ConversationID, tt.TurnID, tt.Text)}, nil
	}
	c.tune.running["1/hub-8F1C2B3A-0000-4000-8000-000000000002"] = c.device.String()
	// The Watchman goal chat the edit and branch cases name: chat 2, its
	// owner message 1 with a reply on the shown branch.
	goal := c.goalChat()
	if owner := c.row(goal, "user", "How far?", 0, "t0"); goal != 2 || owner != 1 {
		t.Fatalf("seed goal chat %d, owner %d", goal, owner)
	}
	c.row(goal, "assistant", "Two criteria left", 1, "t0")
	seen := map[string]bool{}
	for _, tc := range f.Actions {
		seen[tc.Kind] = true
		r := c.request(tc.Kind, nil, nil)
		r.Action.Params = tc.Params
		r.Action.CreatedAt = wire.Time{Time: c.now}
		out := c.h.tuneKinds()[tc.Kind](context.Background(), r)
		if out.Status != wire.StatusApplied {
			t.Errorf("%s: %+v", tc.Name, out)
			continue
		}
		keys := slices.Sorted(maps.Keys(out.Result))
		if !slices.Equal(keys, tc.ResultKeys) {
			t.Errorf("%s: result keys %v, want %v", tc.Name, keys, tc.ResultKeys)
		}
	}
	for kind := range c.h.tuneKinds() {
		if !seen[kind] {
			t.Errorf("no fixture case of %s", kind)
		}
	}
	c.tune.start = func(TuneTurn) (TuneStart, error) { return TuneStart{Errored: true, Reason: "conversation_busy"}, nil }
	out := c.runTune(f.Refusal.Kind, map[string]any{"conversation_id": 1, "text": "Hi", "client_key": "busy"})
	if out.Status != f.Refusal.Status || out.Reason != f.Refusal.Reason || out.Message != f.Refusal.Message {
		t.Fatalf("refusal %+v, fixture %+v", out, f.Refusal)
	}
}

// TestTuneTurn_StartPastTheDeadlineIsUnknown: a child that has not started
// by the handlers' deadline leaves the answer unknown (it may still start;
// the phone's resend with the same key finds it), and frees the
// conversation for the next send.
func TestTuneTurn_StartPastTheDeadlineIsUnknown(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	c.tune.start = func(TuneTurn) (TuneStart, error) { return TuneStart{}, context.DeadlineExceeded }
	params := map[string]any{"conversation_id": conv, "text": "Hi", "client_key": "K1"}
	if out := c.runTune("tune_turn", params); out.Reason != reasonOutcomeUnknown {
		t.Fatalf("%+v", out)
	}
	// The conversation is free again: the next send starts.
	c.tune.start = nil
	if out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "Hi", "client_key": "K2"}); out.Status != wire.StatusApplied {
		t.Fatalf("the next send: %+v", out)
	}
}

// TestTuneTurn_ResendWhileItsChildStillStarts: the runner refuses a second
// child for a key whose first child still runs (never replacing it); the
// hub answers the first turn once its rows are there, else unknown.
func TestTuneTurn_ResendWhileItsChildStillStarts(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	c.tune.start = func(TuneTurn) (TuneStart, error) { return TuneStart{}, ErrTuneTurnRunning }
	params := map[string]any{"conversation_id": conv, "text": "Hi", "client_key": "K1"}
	if out := c.runTune("tune_turn", params); out.Reason != reasonOutcomeUnknown {
		t.Fatalf("still starting: %+v", out)
	}
	var owner int64
	c.tune.start = func(tt TuneTurn) (TuneStart, error) {
		owner = c.commitTurn(tt.ConversationID, tt.TurnID, tt.Text)
		return TuneStart{}, ErrTuneTurnRunning
	}
	out := c.runTune("tune_turn", params)
	if out.Status != wire.StatusApplied || out.Result["already"] != true || resultInt(t, out, "owner_message_id") != owner {
		t.Fatalf("committed meanwhile: %+v", out)
	}
}

// TestTuneTurn_LookupFailureAfterSpawnIsUnknown: once a child was spawned
// the hub cannot say it wrote nothing when its turn-id lookup fails.
func TestTuneTurn_LookupFailureAfterSpawnIsUnknown(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	c.tune.start = func(TuneTurn) (TuneStart, error) {
		_ = c.db.Close() // the lookup after the ambiguous start fails
		return TuneStart{}, nil
	}
	out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "Hi", "client_key": "K1"})
	if out.Reason != reasonOutcomeUnknown {
		t.Fatalf("%+v", out)
	}
}

// TestTuneKinds_ClientKeyIsBounded: a client key is a UUID-like token (it
// rides argv as the turn id and names the tower request).
func TestTuneKinds_ClientKeyIsBounded(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	for _, key := range []string{"a b", "../x", strings.Repeat("a", maxTuneClientKey+1), "--config", "é"} {
		if out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "Hi", "client_key": key}); out.Reason != reasonInvalidParams {
			t.Errorf("tune_turn %q: %+v", key, out)
		}
		if out := c.runTune("tune_start", map[string]any{"folder_id": 7, "new": true, "client_key": key}); out.Reason != reasonInvalidParams {
			t.Errorf("tune_start %q: %+v", key, out)
		}
	}
	if c.tune.startCount() != 0 {
		t.Fatal("a bad key started a child")
	}
	if out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "Hi",
		"client_key": "8F1C2B3A-0000-4000-8000-000000000001"}); out.Status != wire.StatusApplied {
		t.Fatalf("a UUID: %+v", out)
	}
}

// TestTuneCancel_FailedSignalIsNotApplied: a Stop whose signal failed is
// never reported as done.
func TestTuneCancel_FailedSignalIsNotApplied(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	c.tune.running[fmt.Sprintf("%d/hub-K1", conv)] = c.device.String()
	c.tune.signalErr = errors.New("operation not permitted")
	out := c.runTune("tune_cancel", map[string]any{"conversation_id": conv, "turn_id": "hub-K1"})
	if out.Status == wire.StatusApplied || out.Reason != reasonOutcomeUnknown {
		t.Fatalf("%+v", out)
	}
}

// TestTuneCancel_ProcessAlreadyDoneIsAlready: a child that exited between
// the lookup and the signal ended its turn: already, not unknown.
func TestTuneCancel_ProcessAlreadyDoneIsAlready(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.tuneChat("7")
	c.tune.running[fmt.Sprintf("%d/hub-K1", conv)] = c.device.String()
	c.tune.signalErr = os.ErrProcessDone
	out := c.runTune("tune_cancel", map[string]any{"conversation_id": conv, "turn_id": "hub-K1"})
	if out.Status != wire.StatusApplied || out.Result["already"] != true {
		t.Fatalf("%+v", out)
	}
}

// TestTuneTurn_WatchmanChatCarriesItsFiles: a Watchman goal chat's turn
// hands its attachment ids to the runner (the child binds them); another
// composed chat, or a malformed list, is refused before any child; the
// child's attachment_missing (a file removed between the upload and the
// send) answers attachment_missing with nothing written.
func TestTuneTurn_WatchmanChatCarriesItsFiles(t *testing.T) {
	c := newChatEnv(t, false)
	res, err := c.db.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, '7', 1, 1)`, db.WatchmanGoalContextType)
	if err != nil {
		t.Fatal(err)
	}
	goal, _ := res.LastInsertId()
	out := c.runTune("tune_turn", map[string]any{"conversation_id": goal, "text": "Look", "client_key": "K1", "attachment_ids": []int64{4, 5}})
	if out.Status != wire.StatusApplied {
		t.Fatalf("%+v", out)
	}
	c.tune.mu.Lock()
	got := c.tune.starts[0].AttachmentIDs
	c.tune.mu.Unlock()
	if len(got) != 2 || got[0] != 4 || got[1] != 5 {
		t.Fatalf("the runner got %v", got)
	}

	tune := c.tuneChat("7")
	for name, ids := range map[string]any{
		"an Inbox Tune chat": []int64{4}, "a negative id": []int64{-1}, "not a list": "4",
		"over the cap": make([]int64, maxTuneAttachments+1),
	} {
		conv := goal
		if name == "an Inbox Tune chat" {
			conv = tune
		}
		out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "Look", "client_key": "K-" + strings.ReplaceAll(name, " ", "-"), "attachment_ids": ids})
		if out.Reason != reasonInvalidParams {
			t.Errorf("%s: %+v", name, out)
		}
	}
	if c.tune.startCount() != 1 {
		t.Fatal("a refused turn spawned a child")
	}

	c.tune.start = func(TuneTurn) (TuneStart, error) {
		return TuneStart{Errored: true, Reason: chat.ReasonAttachmentMissing}, nil
	}
	out = c.runTune("tune_turn", map[string]any{"conversation_id": goal, "text": "Look", "client_key": "K2", "attachment_ids": []int64{9}})
	if out.Reason != reasonAttachmentMissing {
		t.Fatalf("%+v", out)
	}
}

// TestTuneTurn_UnsupportedFileIsRefused: the child's attachment_unsupported
// (a file the provider cannot take, refused before anything was written)
// answers the tune_turn refused with that reason and the child's sentence,
// never applied, so the phone keeps the text and the pills.
func TestTuneTurn_UnsupportedFileIsRefused(t *testing.T) {
	c := newChatEnv(t, false)
	res, err := c.db.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, '7', 1, 1)`, db.WatchmanGoalContextType)
	if err != nil {
		t.Fatal(err)
	}
	goal, _ := res.LastInsertId()
	const why = `attachment "plan.pdf": PDFs need a provider that reads them`
	c.tune.start = func(TuneTurn) (TuneStart, error) {
		return TuneStart{Errored: true, Reason: chat.ReasonAttachmentUnsupported, Message: why}, nil
	}
	out := c.runTune("tune_turn", map[string]any{"conversation_id": goal, "text": "Look", "client_key": "K1", "attachment_ids": []int64{4}})
	if out.Status != wire.StatusFailed || out.Reason != reasonAttachmentUnsupported || out.Message != why {
		t.Fatalf("%+v", out)
	}
}

// TestTuneTurn_BlankTextNeedsFiles: a turn of blank text is refused as
// before when it carries no files, and spawned when it does (#3014 B3): a
// Watchman message may be files only, and its owner row stores no text. An
// Inbox Tune chat takes no files, so its blank turn stays refused.
func TestTuneTurn_BlankTextNeedsFiles(t *testing.T) {
	c := newChatEnv(t, false)
	res, err := c.db.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, '7', 1, 1)`, db.WatchmanGoalContextType)
	if err != nil {
		t.Fatal(err)
	}
	goal, _ := res.LastInsertId()
	tune := c.tuneChat("7")
	for name, params := range map[string]map[string]any{
		"blank, no ids":          {"conversation_id": goal, "text": "  \n", "client_key": "K1"},
		"blank, empty ids":       {"conversation_id": goal, "text": "", "client_key": "K2", "attachment_ids": []int64{}},
		"blank, inbox tune file": {"conversation_id": tune, "text": "", "client_key": "K3", "attachment_ids": []int64{4}},
	} {
		if out := c.runTune("tune_turn", params); out.Reason != reasonInvalidParams {
			t.Errorf("%s: %+v", name, out)
		}
	}
	if c.tune.startCount() != 0 {
		t.Fatal("a refused turn spawned a child")
	}

	out := c.runTune("tune_turn", map[string]any{"conversation_id": goal, "text": " \n ", "client_key": "K4", "attachment_ids": []int64{4, 5}})
	if out.Status != wire.StatusApplied {
		t.Fatalf("%+v", out)
	}
	c.tune.mu.Lock()
	got := c.tune.starts[0]
	c.tune.mu.Unlock()
	if got.Text != "" || len(got.AttachmentIDs) != 2 {
		t.Fatalf("the runner got text %q and files %v; want no text and both files", got.Text, got.AttachmentIDs)
	}
}

// goalChat is a Watchman goal conversation.
func (c *chatEnv) goalChat() int64 {
	c.t.Helper()
	res, err := c.db.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, '7', 1, 1)`, db.WatchmanGoalContextType)
	if err != nil {
		c.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// row writes a message of conv under parent (0 = a root) with turn id
// turnID, and moves the chat's leaf to it, as a linked write does.
func (c *chatEnv) row(conv int64, role, text string, parent int64, turnID string) int64 {
	c.t.Helper()
	p := sql.NullInt64{Int64: parent, Valid: parent != 0}
	res, err := c.db.Exec(`INSERT INTO chat_messages (conversation_id, role, text, parent_id, created_at, turn_id)
		VALUES (?, ?, ?, ?, 2, ?)`, conv, role, text, p, turnID)
	if err != nil {
		c.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := c.db.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, id, conv); err != nil {
		c.t.Fatal(err)
	}
	return id
}

func (c *chatEnv) leaf(conv int64) int64 {
	c.t.Helper()
	var leaf sql.NullInt64
	if err := c.db.QueryRow(`SELECT active_leaf_message_id FROM chat_conversations WHERE id = ?`, conv).Scan(&leaf); err != nil {
		c.t.Fatal(err)
	}
	return leaf.Int64
}

func (c *chatEnv) setLeaf(conv, id int64) {
	c.t.Helper()
	if _, err := c.db.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, id, conv); err != nil {
		c.t.Fatal(err)
	}
}

// TestTuneBranchSelect_Applies: tune_branch_select moves a Watchman goal
// chat's leaf to the newest leaf under the picked message (#3014 D5b); a
// replay of the same action (a resend after a lost answer, a hub restart)
// is the same set and answers applied again; a message of another chat or
// a gone chat is not_found, and nothing moves.
func TestTuneBranchSelect_Applies(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.goalChat()
	owner := c.row(conv, "user", "q", 0, "t1")
	first := c.row(conv, "assistant", "a", owner, "t1")
	second := c.row(conv, "assistant", "b", owner, "t2")
	params := map[string]any{"conversation_id": conv, "message_id": first}
	for i := range 2 {
		if out := c.runTune("tune_branch_select", params); out.Status != wire.StatusApplied {
			t.Fatalf("select %d: %+v", i, out)
		}
		if got := c.leaf(conv); got != first {
			t.Fatalf("select %d: leaf %d, want %d", i, got, first)
		}
	}
	if out := c.runTune("tune_branch_select", map[string]any{"conversation_id": conv, "message_id": owner}); out.Status != wire.StatusApplied || c.leaf(conv) != second {
		t.Fatalf("the newest leaf under the owner: %+v, leaf %d", out, c.leaf(conv))
	}
	other := c.goalChat()
	stray := c.row(other, "user", "x", 0, "t3")
	if out := c.runTune("tune_branch_select", map[string]any{"conversation_id": conv, "message_id": stray}); out.Reason != reasonNotFound || out.Message != chatMessageGoneMessage {
		t.Fatalf("another chat's message: %+v", out)
	}
	if out := c.runTune("tune_branch_select", map[string]any{"conversation_id": 999, "message_id": first}); out.Reason != reasonNotFound {
		t.Fatalf("a gone chat: %+v", out)
	}
	for _, params := range []map[string]any{{"conversation_id": conv}, {"conversation_id": conv, "message_id": 0}, {"message_id": first}} {
		if out := c.runTune("tune_branch_select", params); out.Reason != reasonInvalidParams {
			t.Errorf("%v: %+v", params, out)
		}
	}
	if c.leaf(conv) != second || c.tune.startCount() != 0 {
		t.Fatalf("a refused select moved the leaf to %d", c.leaf(conv))
	}
}

// TestTuneBranchSelect_RefusesNonWatchman: only a Watchman goal chat's
// branch is selected over the hub (ask #2622 removed the console); an Inbox
// Tune chat, a console chat and a main chat are not_found, and their leaf
// stays.
func TestTuneBranchSelect_RefusesNonWatchman(t *testing.T) {
	c := newChatEnv(t, false)
	tune := c.tuneChat("7")
	res, err := c.db.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', ?, '3', 1, 1)`, db.OrchestratorContextType)
	if err != nil {
		t.Fatal(err)
	}
	console, _ := res.LastInsertId()
	for name, conv := range map[string]int64{"inbox tune": tune, "console": console, "main": c.conversation()} {
		a := c.row(conv, "user", "q", 0, "t-"+name)
		c.row(conv, "assistant", "x", a, "t-"+name)
		b := c.row(conv, "assistant", "y", a, "t2-"+name)
		out := c.runTune("tune_branch_select", map[string]any{"conversation_id": conv, "message_id": a + 1})
		if out.Status == wire.StatusApplied || out.Reason != reasonNotFound {
			t.Errorf("%s: %+v", name, out)
		}
		if c.leaf(conv) != b {
			t.Errorf("%s: the leaf moved to %d", name, c.leaf(conv))
		}
	}
}

// TestTuneTurn_EditResendIsOneTurn: an edit of a Watchman goal chat's owner
// message runs one child with --edit's form (the new text on stdin); a
// resend of its key (the answer was lost, or the hub restarted) finds the
// turn by its owner row and answers already: true with the same owner,
// so the chat gets one new sibling, not two.
func TestTuneTurn_EditResendIsOneTurn(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.goalChat()
	old := c.row(conv, "user", "old words", 0, "t1")
	c.row(conv, "assistant", "a", old, "t1")
	c.tune.start = func(tt TuneTurn) (TuneStart, error) {
		if tt.Mode != TuneModeEdit || tt.MessageID != old || tt.Text != "new words" {
			t.Errorf("turn %+v", tt)
		}
		owner := c.row(conv, "user", tt.Text, 0, tt.TurnID)
		c.row(conv, "assistant", "", owner, tt.TurnID)
		return TuneStart{Started: true, OwnerMessageID: owner}, nil
	}
	params := map[string]any{"conversation_id": conv, "text": "new words", "client_key": "K1", "mode": "edit", "message_id": old}
	first := c.runTune("tune_turn", params)
	if first.Status != wire.StatusApplied || first.Result["already"] != false {
		t.Fatalf("first: %+v", first)
	}
	again := c.runTune("tune_turn", params)
	if again.Result["already"] != true || resultInt(t, again, "owner_message_id") != resultInt(t, first, "owner_message_id") {
		t.Fatalf("resend: %+v, first %+v", again, first)
	}
	var roots int
	if err := c.db.QueryRow(`SELECT COUNT(*) FROM chat_messages WHERE conversation_id = ? AND parent_id IS NULL`, conv).Scan(&roots); err != nil || roots != 2 {
		t.Fatalf("%d roots (%v): one sibling per key", roots, err)
	}
	if c.tune.startCount() != 1 {
		t.Fatalf("%d children for one key", c.tune.startCount())
	}
}

// TestTuneTurn_RegenerateResendIsOneTurn: a regenerate of a reply runs one
// child with the owner's stored text as its prompt and no files; its
// answer names the owner (it writes no owner row). A resend of its key
// finds the turn by its reply row and answers already: true; one sibling.
func TestTuneTurn_RegenerateResendIsOneTurn(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.goalChat()
	owner := c.row(conv, "user", "the question", 0, "t1")
	reply := c.row(conv, "assistant", "a", owner, "t1")
	c.tune.start = func(tt TuneTurn) (TuneStart, error) {
		if tt.Mode != TuneModeRegenerate || tt.MessageID != reply || tt.Text != "the question" {
			t.Errorf("turn %+v", tt)
		}
		c.row(conv, "assistant", "", owner, tt.TurnID)
		return TuneStart{Started: true}, nil // a regenerate's started names no owner row
	}
	params := map[string]any{"conversation_id": conv, "client_key": "K1", "mode": "regenerate", "message_id": reply}
	first := c.runTune("tune_turn", params)
	if first.Status != wire.StatusApplied || first.Result["already"] != false || resultInt(t, first, "owner_message_id") != owner {
		t.Fatalf("first: %+v", first)
	}
	again := c.runTune("tune_turn", params)
	if again.Result["already"] != true || resultInt(t, again, "owner_message_id") != owner {
		t.Fatalf("resend: %+v", again)
	}
	var replies int
	if err := c.db.QueryRow(`SELECT COUNT(*) FROM chat_messages WHERE parent_id = ?`, owner).Scan(&replies); err != nil || replies != 2 {
		t.Fatalf("%d replies (%v): one sibling per key", replies, err)
	}
	if c.tune.startCount() != 1 {
		t.Fatalf("%d children for one key", c.tune.startCount())
	}
	// The child died after its start commit, before started: the lookup by
	// the reply row answers the turn.
	c.tune.start = func(tt TuneTurn) (TuneStart, error) {
		c.row(conv, "assistant", "", owner, tt.TurnID)
		return TuneStart{}, nil
	}
	c.setLeaf(conv, reply)
	died := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "client_key": "K2", "mode": "regenerate", "message_id": reply})
	if died.Status != wire.StatusApplied || resultInt(t, died, "owner_message_id") != owner {
		t.Fatalf("died after commit: %+v", died)
	}
}

// TestTuneTurn_ModesRefused: a mode is refused before any child runs when
// it is unknown, lacks its message, names a message off the branch
// (conflict), edits to nothing (invalid_params), regenerates with files or
// targets a chat that is not a Watchman goal chat; the child's own
// refusals after a select landed meanwhile (stale_retry, branch_moved)
// answer conflict with its sentence, and nothing is written.
func TestTuneTurn_ModesRefused(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.goalChat()
	owner := c.row(conv, "user", "q", 0, "t1")
	old := c.row(conv, "assistant", "a", owner, "t1")
	reply := c.row(conv, "assistant", "b", owner, "t2")
	tune := c.tuneChat("7")
	tuneOwner := c.row(tune, "user", "q", 0, "t3")
	n := 0
	run := func(p map[string]any) actions.Outcome {
		n++
		p["client_key"] = fmt.Sprintf("K%d", n)
		return c.runTune("tune_turn", p)
	}
	for name, tc := range map[string]struct {
		params map[string]any
		reason string
	}{
		"an unknown mode":           {map[string]any{"conversation_id": conv, "text": "x", "mode": "fork", "message_id": owner}, reasonInvalidParams},
		"an edit with no message":   {map[string]any{"conversation_id": conv, "text": "x", "mode": "edit"}, reasonInvalidParams},
		"a send with a message":     {map[string]any{"conversation_id": conv, "text": "x", "message_id": owner}, reasonInvalidParams},
		"a regenerate with files":   {map[string]any{"conversation_id": conv, "mode": "regenerate", "message_id": reply, "attachment_ids": []int64{4}}, reasonInvalidParams},
		"a reply off the branch":    {map[string]any{"conversation_id": conv, "mode": "regenerate", "message_id": old}, reasonConflict},
		"an owner row regenerated":  {map[string]any{"conversation_id": conv, "mode": "regenerate", "message_id": owner}, reasonConflict},
		"an edit to nothing":        {map[string]any{"conversation_id": conv, "text": " ", "mode": "edit", "message_id": owner}, reasonInvalidParams},
		"an Inbox Tune chat's edit": {map[string]any{"conversation_id": tune, "text": "x", "mode": "edit", "message_id": tuneOwner}, reasonInvalidParams},
		"a gone chat's regenerate":  {map[string]any{"conversation_id": 999, "mode": "regenerate", "message_id": reply}, reasonNotFound},
		// The by-context form was the console's alone; since #3058 it is refused as removed.
		"a by-context regenerate": {map[string]any{"context_type": db.OrchestratorContextType, "context_id": "3", "mode": "regenerate", "message_id": reply}, reasonNotSupported},
	} {
		if out := run(tc.params); out.Reason != tc.reason {
			t.Errorf("%s: %+v", name, out)
		}
	}
	if c.tune.startCount() != 0 {
		t.Fatalf("%d children for refused modes", c.tune.startCount())
	}
	for _, reason := range []string{chat.ReasonStaleRetry, chat.ReasonBranchMoved, chat.ReasonCheckinStale} {
		c.tune.start = func(TuneTurn) (TuneStart, error) {
			return TuneStart{Errored: true, Reason: reason, Message: "moved"}, nil
		}
		out := run(map[string]any{"conversation_id": conv, "mode": "regenerate", "message_id": reply})
		if out.Status == wire.StatusApplied || out.Reason != reasonConflict || out.Message != "moved" {
			t.Errorf("%s: %+v", reason, out)
		}
	}
	// A plain send whose child finds a select landed since its compose
	// (D3b) is a conflict too.
	c.tune.start = func(TuneTurn) (TuneStart, error) {
		return TuneStart{Errored: true, Reason: chat.ReasonBranchMoved}, nil
	}
	if out := run(map[string]any{"conversation_id": conv, "text": "hi"}); out.Reason != reasonConflict || out.Message != tuneFormStaleMessage {
		t.Errorf("a send's branch_moved: %+v", out)
	}
	// A regenerate of a reply with no owner message above it says so.
	bare := c.goalChat()
	lone := c.row(bare, "assistant", "hello", 0, "t9")
	if out := run(map[string]any{"conversation_id": bare, "mode": "regenerate", "message_id": lone}); out.Reason != reasonInvalidParams || out.Message != tuneNoOwnerMessage {
		t.Errorf("a reply with no owner: %+v", out)
	}
	// A reply the provider's quota stopped is never replayed (provider-fallback.md).
	stopped := c.goalChat()
	asked := c.row(stopped, "user", "How far?", 0, "t8")
	quota := c.row(stopped, "assistant", "Two crit", asked, "t8")
	if _, err := c.db.Exec(`UPDATE chat_messages SET status = 'partial', error_code = 'quota_exhausted' WHERE id = ?`, quota); err != nil {
		t.Fatal(err)
	}
	if out := run(map[string]any{"conversation_id": stopped, "mode": "regenerate", "message_id": quota}); out.Reason != reasonInvalidParams || out.Message != tuneQuotaStoppedMessage {
		t.Errorf("a quota-stopped reply: %+v", out)
	}
	if got := c.leaf(conv); got != reply {
		t.Fatalf("leaf %d", got)
	}
}

// TestTuneTurn_RegenerateOfALegacyRetryReply: a legacy Retry left a reply
// under the previous reply. Its regenerate answers the owner message above
// both, the first time and on a resend (found by the reply row, whose
// parent is the older reply, not the owner).
func TestTuneTurn_RegenerateOfALegacyRetryReply(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.goalChat()
	owner := c.row(conv, "user", "the question", 0, "t1")
	first := c.row(conv, "assistant", "a", owner, "t1")
	retried := c.row(conv, "assistant", "b", first, "t2")
	c.tune.start = func(tt TuneTurn) (TuneStart, error) {
		if tt.Text != "the question" || tt.MessageID != retried {
			t.Errorf("turn %+v", tt)
		}
		c.row(conv, "assistant", "", first, tt.TurnID) // the retried reply's sibling
		return TuneStart{Started: true}, nil
	}
	params := map[string]any{"conversation_id": conv, "client_key": "K1", "mode": "regenerate", "message_id": retried}
	if out := c.runTune("tune_turn", params); resultInt(t, out, "owner_message_id") != owner {
		t.Fatalf("first: %+v", out)
	}
	if out := c.runTune("tune_turn", params); out.Result["already"] != true || resultInt(t, out, "owner_message_id") != owner {
		t.Fatalf("resend: %+v", out)
	}
}

// TestTuneTurn_RegenerateResendWithItsOwnerGone: a resend finds the turn by
// its reply, but the owner message above it is gone (retention, a hand
// edit): it is refused, never answered as owner 0.
func TestTuneTurn_RegenerateResendWithItsOwnerGone(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.goalChat()
	reply := c.row(conv, "assistant", "a", 0, "hub-K1")
	out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "client_key": "K1", "mode": "regenerate", "message_id": reply})
	if out.Status == wire.StatusApplied || out.Reason != reasonNotFound || out.Message != tuneOwnerGoneMessage {
		t.Fatalf("%+v", out)
	}
	if c.tune.startCount() != 0 {
		t.Fatal("a found turn ran again")
	}
}

// TestTuneTurn_RoutingStoredBeforeSpawn: tune_turn's routing is the
// Watchman goal chat's model pick, stored before the spawn (#3014 D-M5): the
// runner reads it at the start, a spawn that fails leaves it stored, Auto
// clears it; a provider that runs no child, or routing on another chat, is
// refused with nothing stored.
func TestTuneTurn_RoutingStoredBeforeSpawn(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.goalChat()
	c.arm(7)
	pick := func(id int64) [2]sql.NullString {
		t.Helper()
		var p [2]sql.NullString
		if err := c.db.QueryRow(`SELECT provider, model FROM chat_conversations WHERE id = ?`, id).Scan(&p[0], &p[1]); err != nil {
			t.Fatal(err)
		}
		return p
	}
	var atSpawn [2]sql.NullString
	c.tune.start = func(tt TuneTurn) (TuneStart, error) {
		atSpawn = pick(tt.ConversationID)
		return TuneStart{}, ErrTuneFull // the spawn fails
	}
	pinned := map[string]any{"mode": "pinned", "provider": "codex", "model": "gpt-x"}
	out := c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "Hi", "client_key": "R1", "routing": pinned})
	c.drain()
	if out.Status != wire.StatusApplied || c.messageCount() != 0 {
		t.Fatalf("%+v", out)
	}
	c.wantTaken(conv, "hub-R1")
	want := [2]sql.NullString{{String: "codex", Valid: true}, {String: "gpt-x", Valid: true}}
	if atSpawn != want {
		t.Fatalf("the runner saw %v, want %v", atSpawn, want)
	}
	if got := pick(conv); got != want {
		t.Fatalf("after a failed spawn the pick is %v, want %v", got, want)
	}

	c.tune.start = func(tt TuneTurn) (TuneStart, error) {
		atSpawn = pick(tt.ConversationID)
		return TuneStart{Started: true, OwnerMessageID: c.commitTurn(tt.ConversationID, tt.TurnID, tt.Text)}, nil
	}
	out = c.runTune("tune_turn", map[string]any{"conversation_id": conv, "text": "Hi", "client_key": "R2", "routing": map[string]any{"mode": "auto"}})
	c.drain() // R1's waiting message
	c.drain()
	if out.Status != wire.StatusApplied || atSpawn != ([2]sql.NullString{}) {
		t.Fatalf("auto: %+v, the runner saw %v", out, atSpawn)
	}

	for name, params := range map[string]map[string]any{
		"no child": {"conversation_id": conv, "text": "Hi", "client_key": "R3", "routing": map[string]any{"mode": "pinned", "provider": "ollama"}},
		"unknown":  {"conversation_id": conv, "text": "Hi", "client_key": "R4", "routing": map[string]any{"mode": "pinned", "provider": "gone-ai"}},
		"bad mode": {"conversation_id": conv, "text": "Hi", "client_key": "R5", "routing": map[string]any{"mode": "fast"}},
		"long model": {"conversation_id": conv, "text": "Hi", "client_key": "R7",
			"routing": map[string]any{"mode": "pinned", "provider": "codex", "model": strings.Repeat("m", chatstore.MaxModelIDBytes+1)}},
		"tune": {"conversation_id": c.tuneChat("9"), "text": "Hi", "client_key": "R6", "routing": pinned},
	} {
		if out := c.runTune("tune_turn", params); out.Reason != reasonInvalidParams {
			t.Errorf("%s: %+v", name, out)
		}
	}
	if got := pick(conv); got != ([2]sql.NullString{}) {
		t.Fatalf("a refused routing stored %v", got)
	}
}
