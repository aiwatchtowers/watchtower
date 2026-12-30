package handlers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"watchtower/internal/chat"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/wire"
)

// arm hands target's goal to Watchman.
func (c *chatEnv) arm(target int64) {
	c.t.Helper()
	c.exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('target', ?, '2026-12-01T00:00:00Z', 'desktop')`, target)
}

// disarm ends every hand-over.
func (c *chatEnv) disarm() {
	c.t.Helper()
	c.exec(`DELETE FROM watchman_arming`)
}

func (c *chatEnv) exec(q string, args ...any) {
	c.t.Helper()
	if _, err := c.db.Exec(q, args...); err != nil {
		c.t.Fatal(err)
	}
}

// drain is one tick of the hub, with the starts it made and the wakes before
// it behind it.
func (c *chatEnv) drain() {
	c.t.Helper()
	c.h.WaitChat()
	c.h.DrainTakenTurns(context.Background())
	c.h.WaitChat()
}

// claimTaken is what a child's owner-row transaction does to its message.
func (c *chatEnv) claimTaken(t TuneTurn) {
	if err := db.DeleteTakenTurn(context.Background(), c.db, t.TurnID); err != nil {
		c.t.Error(err)
	}
}

// taken are conv's taken messages as "<turn id>" or "<turn id>: <error>".
func (c *chatEnv) taken(conv int64) []string {
	c.t.Helper()
	ts, err := db.TakenTurns(context.Background(), c.db, conv)
	if err != nil {
		c.t.Fatal(err)
	}
	out := []string{}
	for _, t := range ts {
		s := t.TurnID
		if t.Error != "" {
			s += ": " + t.Error
		}
		out = append(out, s)
	}
	return out
}

func (c *chatEnv) wantTaken(conv int64, want ...string) {
	c.t.Helper()
	if want == nil {
		want = []string{}
	}
	if got := c.taken(conv); !reflect.DeepEqual(got, want) {
		c.t.Fatalf("taken messages %q, want %q", got, want)
	}
}

// armedGoalChat is a Watchman goal chat whose goal is handed over.
func (c *chatEnv) armedGoalChat() int64 {
	c.t.Helper()
	conv := c.goalChat()
	c.arm(7)
	return conv
}

func (c *chatEnv) send(conv int64, key string, extra ...any) actions.Outcome {
	c.t.Helper()
	p := map[string]any{"conversation_id": conv, "text": "text " + key, "client_key": key}
	for i := 0; i+1 < len(extra); i += 2 {
		p[extra[i].(string)] = extra[i+1]
	}
	return c.runTune("tune_turn", p)
}

func (c *chatEnv) wantSent(conv int64, key string, extra ...any) {
	c.t.Helper()
	o := c.send(conv, key, extra...)
	wantOutcome(c.t, o, wire.StatusApplied, "")
	if o.Result["already"] != false || resultInt(c.t, o, "owner_message_id") != 0 || o.Result["turn_id"] != "hub-"+key {
		c.t.Fatalf("taking %s answered %+v", key, o.Result)
	}
}

func (f *fakeTuneRunner) hold(conv int64, on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held[conv] = on
}

func (f *fakeTuneRunner) onStart(fn func(TuneTurn) (TuneStart, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.start = fn
}

func (f *fakeTuneRunner) startedTurns() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for _, t := range f.starts {
		out = append(out, t.TurnID)
	}
	return out
}

func (f *fakeTuneRunner) wantStarts(t *testing.T, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if got := f.startedTurns(); !reflect.DeepEqual(got, want) {
		t.Fatalf("starts %q, want %q", got, want)
	}
}

func (f *fakeTuneRunner) last() TuneTurn {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts[len(f.starts)-1]
}

// pendingFile is a file of conv not sent yet.
func (c *chatEnv) pendingFile(conv int64) int64 {
	c.t.Helper()
	res, err := c.db.Exec(`INSERT INTO chat_attachments (conversation_id, path, mime, name, size, sha256, created_at) VALUES (?, 'x/a.png', 'image/png', 'a.png', 1, 'x', 1)`, conv)
	if err != nil {
		c.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (c *chatEnv) restart() *fakeTuneRunner {
	c.h.WaitChat()
	d := c.h.d
	d.Running = nil
	d.Chat = &ChatDeps{Available: d.Chat.Available, Engine: d.Chat.Engine, Requests: d.Chat.Requests, Tools: d.Chat.Tools,
		FilesDir: d.Chat.FilesDir, Tune: newFakeTuneRunner()}
	c.tune = d.Chat.Tune.(*fakeTuneRunner)
	c.tune.claim = c.claimTaken
	c.h = Register(actions.NewDispatcher(), d)
	c.t.Cleanup(c.h.WaitChat)
	return c.tune
}

func TestTuneTurn_WatchmanSendIsTakenWhileATurnRuns(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	c.wantSent(conv, "K2", "attachment_ids", []int64{c.pendingFile(conv)})
	c.drain()
	c.tune.wantStarts(t)
	c.wantTaken(conv, "hub-K1", "hub-K2")
	if c.messageCount() != 0 {
		t.Fatal("a waiting message is in the chat")
	}
}

func TestTuneTurn_FreeWatchmanChatAppliedBeforeThePrompt(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	started, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	c.tune.onStart(func(TuneTurn) (TuneStart, error) {
		close(started)
		<-release
		return TuneStart{}, ErrTuneStopping
	})
	c.wantSent(conv, "K1")
	<-started // the prompt is being prepared, and the phone has its answer
	c.wantTaken(conv, "hub-K1")
}

func TestTuneTurn_TakenMessagesRunOldestFirst(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	c.wantSent(conv, "K2")
	c.h.WaitChat()
	c.tune.hold(conv, false)
	c.drain()
	c.tune.wantStarts(t, "hub-K1")
	c.drain()
	c.tune.wantStarts(t, "hub-K1", "hub-K2")
	if got := c.tune.last(); got.Text != "text K2" || got.Device != c.device.String() || !got.Taken() {
		t.Fatalf("%+v", got)
	}
	c.wantTaken(conv)
}

func TestTuneTurn_SixthWaitingMessageIsRefused(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	want := []string{}
	for i := range maxTakenTurns {
		c.wantSent(conv, fmt.Sprint("K", i))
		want = append(want, fmt.Sprint("hub-K", i))
	}
	c.refusedFull(conv, "K9", "text K9")
	c.wantTaken(conv, want...)
	// A failed message waits no more. The retry carries no pick (the phone
	// takes a busy answer as "the pick is stored") and still runs on it.
	c.exec(`UPDATE chat_taken_turns SET error = 'taken back' WHERE turn_id = 'hub-K0'`)
	c.wantSent(conv, "K9")
	if n := c.count(`SELECT COUNT(*) FROM chat_taken_turns WHERE turn_id = 'hub-K9' AND provider = 'codex' AND model = 'x'`); n != 1 {
		t.Fatal("the retry does not carry the refused send's pick")
	}
}

// refusedFull sends text with a new model pick into a full chat: the message
// is refused, and the pick is the chat's, as after every busy answer.
func (c *chatEnv) refusedFull(conv int64, key, text string) {
	c.t.Helper()
	o := c.send(conv, key, "text", text, "routing", map[string]any{"mode": "pinned", "provider": "codex", "model": "x"})
	if wantOutcome(c.t, o, wire.StatusFailed, reasonConversationBusy); o.Message != takenFullMessage {
		c.t.Fatalf("%+v", o)
	}
	if n := c.count(`SELECT COUNT(*) FROM chat_conversations WHERE id = ? AND provider = 'codex' AND model = 'x'`, conv); n != 1 {
		c.t.Fatal("the refusal did not store the pick")
	}
}

// TestTuneTurn_WaitingTextsOverTheirShareAreRefused: fewer than five long
// messages fill the share of the chat's record their texts have; the next one
// is refused as a sixth is, with only its pick stored, and a short one still
// fits.
func TestTuneTurn_WaitingTextsOverTheirShareAreRefused(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	long := strings.Repeat("\U0001F600", MaxChatText) // 4 bytes each
	for i := range 3 {
		c.wantSent(conv, fmt.Sprint("K", i), "text", long)
	}
	c.refusedFull(conv, "K3", long)
	c.wantTaken(conv, "hub-K0", "hub-K1", "hub-K2")
	if o := c.send(conv, "K2", "text", long); o.Result["already"] != true {
		t.Fatalf("a resend in a full chat: %+v", o)
	}
	c.wantSent(conv, "K4")
	// Only waiting texts count.
	c.exec(`UPDATE chat_taken_turns SET error = 'taken back' WHERE turn_id = 'hub-K0'`)
	c.wantSent(conv, "K3", "text", long)
}

func TestTuneTurn_OnlyAWatchmanSendIsTaken(t *testing.T) {
	c := newChatEnv(t, false)
	busy := func(TuneTurn) (TuneStart, error) {
		return TuneStart{Errored: true, Reason: chat.ReasonConversationBusy}, nil
	}
	c.tune.onStart(busy)
	tune := c.tuneChat("9")
	wantOutcome(t, c.send(tune, "T1"), wire.StatusFailed, reasonConversationBusy)
	conv := c.armedGoalChat()
	owner := c.row(conv, "user", "Hi", 0, "t1")
	reply := c.row(conv, "assistant", "Hello", owner, "t1")
	wantOutcome(t, c.send(conv, "E1", "mode", "edit", "message_id", owner), wire.StatusFailed, reasonConversationBusy)
	wantOutcome(t, c.runTune("tune_turn", map[string]any{"conversation_id": conv, "client_key": "R1", "mode": "regenerate", "message_id": reply}),
		wire.StatusFailed, reasonConversationBusy)
	c.wantTaken(conv)
	c.wantTaken(tune)
}

func TestTuneTurn_FilesOnAFreeChatStartAsToday(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.onStart(func(tt TuneTurn) (TuneStart, error) {
		return TuneStart{Started: true, OwnerMessageID: c.commitTurn(tt.ConversationID, tt.TurnID, tt.Text)}, nil
	})
	o := c.send(conv, "K1", "attachment_ids", []int64{c.pendingFile(conv)})
	wantOutcome(t, o, wire.StatusApplied, "")
	if resultInt(t, o, "owner_message_id") == 0 || c.tune.last().Taken() {
		t.Fatalf("%+v", o)
	}
	c.wantTaken(conv)
	// Behind a waiting message it waits too, or it would overtake it.
	c.tune.hold(conv, true)
	c.wantSent(conv, "K2")
	c.h.WaitChat()
	c.tune.hold(conv, false)
	c.tune.onStart(func(TuneTurn) (TuneStart, error) { return TuneStart{}, ErrTuneFull })
	c.wantSent(conv, "K3", "attachment_ids", []int64{c.pendingFile(conv)})
	c.wantTaken(conv, "hub-K2", "hub-K3")
}

func TestTuneTurn_StartThatLosesTheLockIsTaken(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	answers := []func() (TuneStart, error){
		func() (TuneStart, error) {
			return TuneStart{Errored: true, Reason: chat.ReasonConversationBusy}, nil
		},
		func() (TuneStart, error) { return TuneStart{}, ErrTuneFull },
	}
	for i, answer := range answers {
		c.tune.hold(conv, false)
		c.exec(`DELETE FROM chat_taken_turns`)
		c.tune.onStart(func(TuneTurn) (TuneStart, error) {
			c.tune.hold(conv, true)
			return answer()
		})
		key := fmt.Sprint("K", i)
		c.wantSent(conv, key, "attachment_ids", []int64{c.pendingFile(conv)})
		c.h.WaitChat()
		c.wantTaken(conv, "hub-"+key)
	}
	// An earlier child of the same turn wrote it: the turn, no second copy.
	c.exec(`DELETE FROM chat_taken_turns`)
	c.tune.hold(conv, false)
	var owner int64
	c.tune.onStart(func(tt TuneTurn) (TuneStart, error) {
		owner = c.commitTurn(conv, tt.TurnID, tt.Text)
		return TuneStart{Errored: true, Reason: chat.ReasonConversationBusy}, nil
	})
	if o := c.send(conv, "K9", "attachment_ids", []int64{c.pendingFile(conv)}); resultInt(t, o, "owner_message_id") != owner {
		t.Fatalf("%+v", o)
	}
	c.wantTaken(conv)
}

func TestTuneTurn_ResendOfATakenMessage(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	again := func() {
		t.Helper()
		o := c.send(conv, "K1")
		wantOutcome(t, o, wire.StatusApplied, "")
		if o.Result["already"] != true || resultInt(t, o, "owner_message_id") != 0 {
			t.Fatalf("%+v", o.Result)
		}
		c.wantTaken(conv, "hub-K1")
	}
	again()
	c.restart().hold(conv, true) // the hub closed before its answer
	again()
}

func TestTuneTurn_MissingFileIsRefusedBeforeTaking(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	wantOutcome(t, c.send(conv, "K1", "attachment_ids", []int64{99}, "routing", map[string]any{"mode": "pinned", "provider": "codex", "model": "x"}),
		wire.StatusFailed, reasonAttachmentMissing)
	c.wantTaken(conv)
	if n := c.count(`SELECT COUNT(*) FROM chat_conversations WHERE provider IS NOT NULL`); n != 0 {
		t.Fatal("a refused message stored its pick")
	}
}

func (c *chatEnv) count(q string, args ...any) (n int) {
	c.t.Helper()
	if err := c.db.QueryRow(q, args...).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}

func TestTuneTurn_TakingIntoAClearedChat(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	// Cleared between the first look at the chat and the store.
	c.exec(`DELETE FROM chat_conversations WHERE id = ?`, conv)
	o := c.h.storeTaken(context.Background(), db.TakenTurn{TurnID: "hub-K1", ConversationID: conv, Device: "d", SentAt: c.now, TakenAt: c.now}, nil)
	if wantOutcome(t, o, wire.StatusFailed, reasonNotFound); o.Message != chatGoneMessage {
		t.Fatalf("%+v", o)
	}
	c.wantTaken(conv)
}

func TestTuneTurn_TakenMessageKeepsItsModelPick(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.exec(`UPDATE chat_conversations SET provider = 'claude', model = 'chat-model' WHERE id = ?`, conv)
	c.wantSent(conv, "K1") // no pick of its own: the chat's now
	c.wantSent(conv, "K2", "routing", map[string]any{"mode": "pinned", "provider": "codex", "model": "own-model"})
	c.wantSent(conv, "K3", "routing", map[string]any{"mode": "auto"})
	c.exec(`UPDATE chat_conversations SET provider = 'claude', model = 'later' WHERE id = ?`, conv)
	ts, err := db.TakenTurns(context.Background(), c.db, conv)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tt := range ts {
		got = append(got, tt.Provider+"/"+tt.Model)
	}
	if want := []string{"claude/chat-model", "codex/own-model", "/"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("picks %q, want %q", got, want)
	}
	// A pick that came with a send is the chat's from then on, as before.
	c.wantSent(conv, "K4", "routing", map[string]any{"mode": "pinned", "provider": "codex", "model": "newest"})
	if n := c.count(`SELECT COUNT(*) FROM chat_conversations WHERE id = ? AND provider = 'codex' AND model = 'newest'`, conv); n != 1 {
		t.Fatal("the send's pick is not the chat's")
	}
}

// stalePass is a pass that read the waiting messages, K1 and K2, before
// change: it judges them after it, when the chat is free.
func stalePass(t *testing.T, change func(c *chatEnv)) (c *chatEnv, conv int64) {
	t.Helper()
	c = newChatEnv(t, false)
	conv = c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	c.wantSent(conv, "K2")
	c.h.WaitChat()
	read, err := db.WaitingTakenTurns(context.Background(), c.db)
	if err != nil || len(read) != 2 {
		t.Fatalf("read %+v, %v", read, err)
	}
	c.tune.hold(conv, false)
	change(c)
	c.h.drainChat(context.Background(), c.h.d.Chat, conv, read)
	c.h.WaitChat()
	return c, conv
}

// TestTakenDrain_StalePassStartsNoMessageTwice: of two wakes at once the
// second may have read a message the first one's start then took. It starts
// the chat's next message, never that one again.
func TestTakenDrain_StalePassStartsNoMessageTwice(t *testing.T) {
	t.Run("started", func(t *testing.T) {
		c, conv := stalePass(t, func(c *chatEnv) {
			c.drain()
			c.tune.wantStarts(t, "hub-K1")
		})
		c.tune.wantStarts(t, "hub-K1", "hub-K2")
		c.wantTaken(conv)
	})
	t.Run("taken back", func(t *testing.T) {
		c, conv := stalePass(t, func(c *chatEnv) { c.exec(`DELETE FROM chat_taken_turns WHERE turn_id = 'hub-K1'`) })
		c.tune.wantStarts(t, "hub-K2")
		c.wantTaken(conv)
	})
	t.Run("failed", func(t *testing.T) {
		c, conv := stalePass(t, func(c *chatEnv) {
			c.exec(`UPDATE chat_taken_turns SET error = 'a file is gone' WHERE turn_id = 'hub-K1'`)
		})
		c.tune.wantStarts(t, "hub-K2")
		c.wantTaken(conv, "hub-K1: a file is gone")
	})
}

// TestTakenDrain_UnreadableMessageIsNotStarted: whether it still waits is not
// known; a later pass starts it.
func TestTakenDrain_UnreadableMessageIsNotStarted(t *testing.T) {
	c, conv := stalePass(t, func(c *chatEnv) { c.exec(`ALTER TABLE chat_taken_turns RENAME TO away`) })
	c.tune.wantStarts(t)
	c.exec(`ALTER TABLE away RENAME TO chat_taken_turns`)
	c.drain()
	c.tune.wantStarts(t, "hub-K1")
	c.wantTaken(conv, "hub-K2")
}

func TestTakenDrain_WakeStartsAtOnce(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.wantSent(conv, "K1")
	c.h.WaitChat() // no tick
	c.tune.wantStarts(t, "hub-K1")
	c.tune.hold(conv, true)
	c.wantSent(conv, "K2")
	c.h.WaitChat()
	c.tune.hold(conv, false)
	c.h.WakeTakenTurns() // the running reply's child ended
	c.h.WaitChat()
	c.tune.wantStarts(t, "hub-K1", "hub-K2")
}

func TestTakenDrain_RunsAfterARestart(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	c.restart()
	c.drain()
	c.tune.wantStarts(t, "hub-K1")
	c.wantTaken(conv)
}

func TestTakenDrain_TimeoutStartsNothingTwice(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	running := fmt.Sprintf("%d/hub-K1", conv)
	c.tune.onStart(func(tt TuneTurn) (TuneStart, error) {
		c.tune.mu.Lock()
		c.tune.running[running] = tt.Device // the child lives past the wait
		c.tune.mu.Unlock()
		return TuneStart{}, context.DeadlineExceeded
	})
	c.wantSent(conv, "K1")
	c.drain()
	c.drain()
	c.tune.wantStarts(t, "hub-K1")
	if n := c.attempts("hub-K1"); n != 0 {
		t.Fatalf("a living child counted %d failed starts", n)
	}
	// It wrote its turn after all: the leftover row goes, nothing starts.
	c.commitTurn(conv, "hub-K1", "text K1")
	c.tune.mu.Lock()
	delete(c.tune.running, running)
	c.tune.mu.Unlock()
	c.drain()
	c.tune.wantStarts(t, "hub-K1")
	c.wantTaken(conv)

	// One that died without a word is a failed start.
	c.tune.onStart(func(TuneTurn) (TuneStart, error) { return TuneStart{}, context.DeadlineExceeded })
	c.wantSent(conv, "K2")
	c.h.WaitChat()
	c.drain()
	if n := c.attempts("hub-K2"); n != 1 {
		t.Fatalf("%d failed starts, want 1", n)
	}
}

func (c *chatEnv) attempts(turnID string) int {
	c.t.Helper()
	return c.count(`SELECT attempts FROM chat_taken_turns WHERE turn_id = ?`, turnID)
}

func TestTakenDrain_ThirdFailedStartIsFinal(t *testing.T) {
	for name, start := range map[string]func() (TuneStart, error){
		"died":       func() (TuneStart, error) { return TuneStart{}, nil },
		"no fork":    func() (TuneStart, error) { return TuneStart{}, errors.New("fork") },
		"unreadable": func() (TuneStart, error) { return TuneStart{Errored: true, Reason: chat.ReasonTakenUnreadable}, nil },
	} {
		t.Run(name, func(t *testing.T) {
			c := newChatEnv(t, false)
			conv := c.armedGoalChat()
			c.tune.hold(conv, true)
			c.wantSent(conv, "K1")
			c.wantSent(conv, "K2")
			c.h.WaitChat()
			c.tune.hold(conv, false)
			c.tune.onStart(func(tt TuneTurn) (TuneStart, error) {
				if tt.TurnID == "hub-K1" {
					return start()
				}
				return TuneStart{Started: true}, nil
			})
			c.drain()
			for range 5 { // wakes between two ticks are no further tries
				c.h.WakeTakenTurns()
			}
			c.h.WaitChat()
			if n := c.attempts("hub-K1"); n != 1 {
				t.Fatalf("%d tries in one tick", n)
			}
			c.drain()
			c.wantTaken(conv, "hub-K1", "hub-K2")
			c.drain()
			c.wantTaken(conv, "hub-K1: "+takenNoStartReason, "hub-K2")
			c.drain()
			c.wantTaken(conv, "hub-K1: "+takenNoStartReason)
			c.tune.wantStarts(t, "hub-K1", "hub-K1", "hub-K1", "hub-K2")
		})
	}
}

func TestTakenDrain_FinalErrorIsNotRetried(t *testing.T) {
	for reason, want := range map[string]string{
		chat.ReasonAttachmentMissing:     takenFileGoneReason,
		chat.ReasonAttachmentUnsupported: takenFileUnfitReason,
		"":                               takenNoStartReason,
	} {
		c := newChatEnv(t, false)
		conv := c.armedGoalChat()
		c.tune.onStart(func(TuneTurn) (TuneStart, error) {
			return TuneStart{Errored: true, Reason: reason, Message: "/private/secret detail"}, nil
		})
		c.wantSent(conv, "K1")
		c.h.WaitChat()
		c.wantTaken(conv, "hub-K1: "+want)
		c.drain()
		c.tune.wantStarts(t, "hub-K1")
	}
}

// TestTakenDrain_BranchMovedReturnsTheMessage: another version of the chat was
// picked while the message's child prepared. The phone has its applied
// already, so the text comes back instead of a conflict, and nothing is tried
// again; the chat's next message still runs.
func TestTakenDrain_BranchMovedReturnsTheMessage(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.onStart(func(tt TuneTurn) (TuneStart, error) {
		if tt.TurnID == "hub-K1" {
			return TuneStart{Errored: true, Reason: chat.ReasonBranchMoved, Message: "moved"}, nil
		}
		return TuneStart{Started: true}, nil
	})
	c.wantSent(conv, "K1")
	c.h.WaitChat()
	c.wantTaken(conv, "hub-K1: "+takenNoStartReason)
	c.wantSent(conv, "K2")
	c.h.WaitChat()
	c.drain()
	c.tune.wantStarts(t, "hub-K1", "hub-K2")
	c.wantTaken(conv, "hub-K1: "+takenNoStartReason)
}

func TestTakenDrain_BusyStaysWaiting(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	answers := []func() (TuneStart, error){
		func() (TuneStart, error) { return TuneStart{}, ErrTuneFull },
		func() (TuneStart, error) {
			return TuneStart{Errored: true, Reason: chat.ReasonConversationBusy}, nil
		},
		func() (TuneStart, error) { return TuneStart{}, ErrTuneStopping },
		func() (TuneStart, error) { return TuneStart{}, ErrTuneTurnRunning },
	}
	n := 0
	c.tune.onStart(func(TuneTurn) (TuneStart, error) {
		n++
		if n > len(answers) {
			return TuneStart{Started: true}, nil
		}
		return answers[n-1]()
	})
	c.wantSent(conv, "K1")
	c.h.WaitChat()
	for i := range answers {
		if c.tune.startCount() != i+1 || c.attempts("hub-K1") != 0 {
			t.Fatalf("after %d: %d starts, %d counted", i, c.tune.startCount(), c.attempts("hub-K1"))
		}
		c.wantTaken(conv, "hub-K1")
		c.drain()
	}
	c.wantTaken(conv)
}

func TestTakenDrain_UnlinkedPhoneRunsNothing(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	c.wantSent(conv, "K2")
	c.exec(`INSERT INTO chat_taken_turns (turn_id, conversation_id, device, text, sent_at, taken_at)
		VALUES ('hub-other', ?, 'other-phone', 'x', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`, conv)
	c.h.WaitChat()
	c.tune.hold(conv, false)
	c.tune.onStart(func(tt TuneTurn) (TuneStart, error) {
		if tt.Device == "other-phone" {
			return TuneStart{Started: true}, nil
		}
		return TuneStart{}, ErrTuneUnlinked
	})
	c.drain()
	c.wantTaken(conv)
	c.tune.wantStarts(t, "hub-K1", "hub-other")
}

// unlink removes this phone's link, without the hub's revoke call.
func (c *chatEnv) unlink() {
	c.t.Helper()
	if err := c.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM devices`)
		return err
	}); err != nil {
		c.t.Fatal(err)
	}
}

// TestTakenTurns_UnlinkedPhonesMessagesAreDeleted: an unlinked phone's waiting
// message goes with the unlink, and, when the hub missed that, before an
// ended hand-over returns the chat's messages; another phone's stay. A phone
// that only lost its grant keeps its message.
func TestTakenTurns_UnlinkedPhonesMessagesAreDeleted(t *testing.T) {
	setUp := func(t *testing.T) (*chatEnv, int64) {
		c := newChatEnv(t, false)
		conv := c.armedGoalChat()
		c.tune.hold(conv, true)
		c.wantSent(conv, "K1")
		c.wantSent(conv, "K2")
		c.h.WaitChat()
		return c, conv
	}
	t.Run("the unlink", func(t *testing.T) {
		c, conv := setUp(t)
		c.h.Revoked(c.device.String())
		c.wantTaken(conv, "hub-K1", "hub-K2") // still linked: only a grant went
		c.exec(`INSERT INTO chat_taken_turns (turn_id, conversation_id, device, text, sent_at, taken_at)
			VALUES ('hub-other', ?, 'other-phone', 'x', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`, conv)
		c.unlink()
		c.h.Revoked(strings.ToLower(c.device.String()))
		c.wantTaken(conv, "hub-other")
	})
	t.Run("the hand-over's end", func(t *testing.T) {
		c, conv := setUp(t)
		c.unlink()
		c.disarm()
		c.drain()
		c.wantTaken(conv)
	})
}

func TestTakenDrain_GrantOffFails(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.onStart(func(TuneTurn) (TuneStart, error) { return TuneStart{}, ErrTuneNotAllowed })
	c.wantSent(conv, "K1")
	c.h.WaitChat()
	c.wantTaken(conv, "hub-K1: "+takenChatOffReason)
	c.drain()
	c.tune.wantStarts(t, "hub-K1")
}

// heldSend sends K1 and starts it held later.
func heldSend(t *testing.T, held time.Duration) (sentAt time.Time, got TuneTurn) {
	t.Helper()
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	c.h.WaitChat()
	sentAt, c.now = c.now, c.now.Add(held)
	c.tune.hold(conv, false)
	c.drain()
	c.tune.wantStarts(t, "hub-K1")
	return sentAt, c.tune.last()
}

func TestTakenDrain_HeldTimeDoesNotAgeTheMessage(t *testing.T) {
	if sent, got := heldSend(t, 12*time.Minute); !got.SentAt.Equal(sent.Add(12 * time.Minute)) {
		t.Fatalf("sent %v, started as %v", sent, got.SentAt)
	}
}

func TestTakenDrain_HeldOver30MinReadsOnly(t *testing.T) {
	if sent, got := heldSend(t, 31*time.Minute); !got.SentAt.Equal(sent) {
		t.Fatalf("sent %v, started as %v", sent, got.SentAt)
	}
	if sent, got := heldSend(t, takenHeldMax); !got.SentAt.Equal(sent.Add(takenHeldMax)) {
		t.Fatalf("sent %v, started as %v", sent, got.SentAt)
	}
}

func TestTakenDrain_EndedHandOverReturnsTheMessage(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true) // a busy chat's messages go back as well
	c.wantSent(conv, "K1")
	c.wantSent(conv, "K2")
	c.h.WaitChat()
	c.disarm()
	c.drain()
	c.wantTaken(conv, "hub-K1: taken back", "hub-K2: taken back")

	c.arm(7)
	c.wantSent(conv, "K3")
	c.h.WaitChat()
	c.disarm()
	c.exec(`INSERT INTO targets (id, text, period_start, period_end) VALUES (7, 'Ship', '2026-12-01', '2026-12-31')`)
	c.exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by, reached_at) VALUES (7, 'Ship', '2026-12-01T00:00:00Z', 'owner_ui', '2026-12-02T00:00:00Z')`)
	c.tune.hold(conv, false)
	c.drain()
	c.wantTaken(conv, "hub-K1: taken back", "hub-K2: taken back", "hub-K3: goal reached")
	c.tune.wantStarts(t)
}

// sessionGoalChat is the Watchman chat of a session's own goal, and a second
// session on the same goal.
func (c *chatEnv) sessionGoalChat() (conv, first, second int64) {
	c.t.Helper()
	first, target := c.goalSession()
	res, err := c.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		SELECT project_id, kind, title, folder_path, 'sid-second', ? FROM terminal_sessions WHERE id = ?`, target, first)
	if err != nil {
		c.t.Fatal(err)
	}
	second, _ = res.LastInsertId()
	res, err = c.db.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at) VALUES ('', ?, ?, 1, 1)`,
		db.WatchmanGoalContextType, strconv.FormatInt(target, 10))
	if err != nil {
		c.t.Fatal(err)
	}
	conv, _ = res.LastInsertId()
	return conv, first, second
}

func (c *chatEnv) armSession(sid int64) {
	c.t.Helper()
	c.exec(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', ?, '2026-12-01T00:00:00Z', 'desktop')`, sid)
}

func TestTakenDrain_StillHandedOverRuns(t *testing.T) {
	c := newChatEnv(t, false)
	conv, first, second := c.sessionGoalChat()
	c.armSession(first)
	c.armSession(second)
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	c.h.WaitChat()
	c.exec(`DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, first)
	c.tune.hold(conv, false)
	c.drain()
	c.tune.wantStarts(t, "hub-K1")
}

func TestTakenDrain_CoveredThroughAParentRuns(t *testing.T) {
	c := newChatEnv(t, false)
	conv, child, _ := c.sessionGoalChat()
	res, err := c.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		SELECT project_id, kind, title, folder_path, 'sid-parent' FROM terminal_sessions WHERE id = ?`, child)
	if err != nil {
		t.Fatal(err)
	}
	parent, _ := res.LastInsertId()
	c.exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, child)
	c.armSession(parent)
	c.wantSent(conv, "K1")
	c.drain()
	c.tune.wantStarts(t, "hub-K1")
	c.wantTaken(conv)
}

func TestTakenDrain_NeverHandedOverReturnsTheMessage(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.goalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1", "attachment_ids", []int64{c.pendingFile(conv)})
	c.h.WaitChat()
	c.tune.hold(conv, false)
	c.wantSent(conv, "K2")
	c.drain()
	c.wantTaken(conv, "hub-K1: taken back", "hub-K2: taken back")
	c.tune.wantStarts(t)
}

func TestTakenDrain_EndedHandOverAfterARestart(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	c.restart()
	c.disarm()
	c.drain()
	c.wantTaken(conv, "hub-K1: taken back")
	c.tune.wantStarts(t)
}

func TestTakenDrain_FailedReturnRunsNothing(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	c.h.WaitChat()
	c.disarm()
	c.exec(`CREATE TRIGGER no_return BEFORE UPDATE ON chat_taken_turns BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	c.tune.hold(conv, false)
	c.drain()
	c.wantTaken(conv, "hub-K1")
	c.exec(`DROP TRIGGER no_return`)
	c.drain()
	c.wantTaken(conv, "hub-K1: taken back")
	c.tune.wantStarts(t)
}

func TestTakenDrain_UnreadableHandOverIsAFailedStart(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	c.h.WaitChat()
	c.exec(`ALTER TABLE watchman_arming RENAME TO watchman_arming_away`)
	c.drain()
	if n := c.attempts("hub-K1"); n != 0 {
		t.Fatalf("a busy chat counted %d failed starts", n)
	}
	c.tune.hold(conv, false)
	for want := 1; want <= maxTakenStarts; want++ {
		c.drain()
		if n := c.attempts("hub-K1"); n != want {
			t.Fatalf("%d failed starts, want %d", n, want)
		}
	}
	c.wantTaken(conv, "hub-K1: "+takenNoStartReason)
	c.tune.wantStarts(t)
}

func TestTakenDrain_UndoBeforeThePassKeepsWaiting(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	c.h.WaitChat()
	c.disarm()
	c.arm(7)
	c.tune.hold(conv, false)
	c.drain()
	c.tune.wantStarts(t, "hub-K1")
	c.wantTaken(conv)
}

// ---- take back of a message (tune_cancel with waiting) ----

func (c *chatEnv) takeBack(conv int64, key string) actions.Outcome {
	c.t.Helper()
	return c.runTune("tune_cancel", map[string]any{"conversation_id": conv, "turn_id": "hub-" + key, "waiting": true})
}

func (c *chatEnv) wantTakenBack(conv int64, key string, already bool) {
	c.t.Helper()
	o := c.takeBack(conv, key)
	wantOutcome(c.t, o, wire.StatusApplied, "")
	if o.Result["already"] != already {
		c.t.Fatalf("take back of %s answered %+v, want already %v", key, o.Result, already)
	}
}

// ofAnotherPhone moves a message to a phone that did not send the next action.
func (c *chatEnv) ofAnotherPhone(key string) {
	c.t.Helper()
	c.exec(`UPDATE chat_taken_turns SET device = 'other-phone' WHERE turn_id = ?`, "hub-"+key)
}

// runs makes the hub's own child of a message live, sent by the test's phone.
func (c *chatEnv) runs(conv int64, key string) {
	c.t.Helper()
	c.tune.mu.Lock()
	defer c.tune.mu.Unlock()
	c.tune.running[fmt.Sprintf("%d/hub-%s", conv, key)] = c.tune.starts[0].Device
}

func TestTuneCancel_TakesBackAWaitingMessage(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	c.wantSent(conv, "K2")
	c.wantTakenBack(conv, "K1", false)
	c.wantTaken(conv, "hub-K2")
	if len(c.tune.cancels) != 0 {
		t.Fatalf("a take back stopped %v", c.tune.cancels)
	}
	c.tune.hold(conv, false)
	c.drain()
	c.tune.wantStarts(t, "hub-K2")
	o := c.runTune("tune_cancel", map[string]any{"conversation_id": conv, "turn_id": "hub-K1", "waiting": "yes"})
	wantOutcome(t, o, wire.StatusFailed, reasonInvalidParams)
}

func TestTuneCancel_TakeBackIsTheSendersOnly(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	c.ofAnotherPhone("K1")
	o := c.takeBack(conv, "K1")
	if wantOutcome(t, o, wire.StatusFailed, reasonNotPermitted); o.Message != tuneOtherPhoneMessage {
		t.Fatalf("%+v", o)
	}
	c.wantTaken(conv, "hub-K1")
}

// TestTuneCancel_TakeBackAfterTheStart: the message is in the chat; its reply
// is not stopped.
func TestTuneCancel_TakeBackAfterTheStart(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.wantSent(conv, "K1")
	c.h.WaitChat()
	c.wantTaken(conv)
	c.row(conv, "user", "text K1", 0, "hub-K1")
	c.runs(conv, "K1")
	c.wantTakenBack(conv, "K1", true)
	if len(c.tune.cancels) != 0 || c.count(`SELECT COUNT(*) FROM chat_messages WHERE turn_id = 'hub-K1'`) == 0 {
		t.Fatalf("the message or its reply went: cancels %v", c.tune.cancels)
	}
}

func TestTuneCancel_TakeBackAfterTheDrainsError(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	c.disarm()
	c.drain()
	c.wantTaken(conv, "hub-K1: "+takenBackReason)
	c.wantTakenBack(conv, "K1", false)
	c.wantTaken(conv)
	c.wantTakenBack(conv, "K1", false)
}

func TestTuneCancel_RepeatedTakeBackIsTheSameAnswer(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	for range 3 {
		c.wantTakenBack(conv, "K1", false)
	}
	c.wantTaken(conv)
}

func TestTuneCancel_DeletesOnlyTheSendersFailedMessage(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.hold(conv, true)
	c.wantSent(conv, "K1")
	c.wantSent(conv, "K2")
	c.disarm()
	c.drain()
	c.ofAnotherPhone("K2")
	c.arm(7)
	c.wantSent(conv, "K3") // waits
	plain := func(key string) actions.Outcome {
		return c.runTune("tune_cancel", map[string]any{"conversation_id": conv, "turn_id": "hub-" + key})
	}
	wantOutcome(t, plain("K1"), wire.StatusApplied, "")
	if o := plain("K2"); o.Reason != reasonNotPermitted || o.Message != tuneOtherPhoneMessage {
		t.Fatalf("another phone's failed message: %+v", o)
	}
	wantOutcome(t, plain("K3"), wire.StatusApplied, "") // a Stop before its start takes it back
	c.wantTaken(conv, "hub-K2: "+takenBackReason)
	c.ofAnotherPhone("K2")
	c.exec(`UPDATE chat_taken_turns SET error = ''`)
	if o := plain("K2"); o.Reason != reasonNotPermitted {
		t.Fatalf("another phone's waiting message: %+v", o)
	}
	c.wantTaken(conv, "hub-K2")
}

// TestTuneCancel_StopBeforeTheStartIsATakeBack: a plain Stop of a taken
// message whose child is still preparing removes it: the child is stopped, its
// silent end is no failed start, the message never runs again, and the chat's
// next one starts.
func TestTuneCancel_StopBeforeTheStartIsATakeBack(t *testing.T) {
	for name, end := range map[string]TuneStart{
		"died without a word": {},
		"said an error":       {Errored: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := newChatEnv(t, false)
			conv := c.armedGoalChat()
			c.tune.hold(conv, true)
			c.wantSent(conv, "K1")
			c.wantSent(conv, "K2")
			c.h.WaitChat()
			c.tune.hold(conv, false)
			running := fmt.Sprintf("%d/hub-K1", conv)
			preparing, stopped := make(chan struct{}), make(chan struct{})
			c.tune.onStart(func(tt TuneTurn) (TuneStart, error) {
				if tt.TurnID != "hub-K1" {
					c.claimTaken(tt)
					return TuneStart{Started: true}, nil
				}
				c.tune.mu.Lock()
				c.tune.running[running] = tt.Device
				c.tune.mu.Unlock()
				close(preparing)
				<-stopped
				c.tune.mu.Lock()
				delete(c.tune.running, running)
				c.tune.mu.Unlock()
				return end, nil
			})
			c.h.DrainTakenTurns(context.Background())
			<-preparing
			o := c.runTune("tune_cancel", map[string]any{"conversation_id": conv, "turn_id": "hub-K1"})
			close(stopped)
			if wantOutcome(t, o, wire.StatusApplied, ""); !reflect.DeepEqual(o.Result, map[string]any{"already": false}) {
				t.Fatalf("the stop: %+v", o.Result)
			}
			if !slices.Equal(c.tune.cancels, []string{running}) {
				t.Fatalf("stopped children %q", c.tune.cancels)
			}
			c.h.WaitChat()
			c.wantTaken(conv)
			c.tune.wantStarts(t, "hub-K1", "hub-K2")
			c.drain()
			c.tune.wantStarts(t, "hub-K1", "hub-K2")
		})
	}
}

// TestTuneCancel_StopAfterTheOwnerRow: the child wrote the owner's message
// before the Stop, so the Stop ends the reply and the message stays.
func TestTuneCancel_StopAfterTheOwnerRow(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.tune.onStart(func(tt TuneTurn) (TuneStart, error) {
		c.commitTurn(conv, tt.TurnID, tt.Text)
		c.claimTaken(tt)
		return TuneStart{Started: true}, nil
	})
	c.wantSent(conv, "K1")
	c.h.WaitChat()
	c.runs(conv, "K1")
	o := c.runTune("tune_cancel", map[string]any{"conversation_id": conv, "turn_id": "hub-K1"})
	if wantOutcome(t, o, wire.StatusApplied, ""); o.Result["already"] != false || len(c.tune.cancels) != 1 {
		t.Fatalf("the stop: %+v, cancels %v", o.Result, c.tune.cancels)
	}
	if n := c.count(`SELECT COUNT(*) FROM chat_messages WHERE turn_id = 'hub-K1' AND role = 'user'`); n != 1 {
		t.Fatalf("%d owner messages", n)
	}
}

// TestTuneCancel_StopLeavesWaitingMessages: a Stop ends the running reply;
// the messages behind it wait, and the next one starts when the chat is free.
func TestTuneCancel_StopLeavesWaitingMessages(t *testing.T) {
	c := newChatEnv(t, false)
	conv := c.armedGoalChat()
	c.wantSent(conv, "K1")
	c.h.WaitChat()
	c.tune.hold(conv, true)
	c.runs(conv, "K1")
	c.wantSent(conv, "K2")
	c.wantSent(conv, "K3")
	o := c.runTune("tune_cancel", map[string]any{"conversation_id": conv, "turn_id": "hub-K1"})
	if wantOutcome(t, o, wire.StatusApplied, ""); o.Result["already"] != false || !slices.Equal(c.tune.cancels, []string{fmt.Sprintf("%d/hub-K1", conv)}) {
		t.Fatalf("the stop: %+v, cancels %v", o.Result, c.tune.cancels)
	}
	c.wantTaken(conv, "hub-K2", "hub-K3")
	c.h.WaitChat() // the sends' own wakes find the chat busy
	c.tune.hold(conv, false)
	c.h.WakeTakenTurns() // the stopped child's end
	c.h.WaitChat()
	c.tune.wantStarts(t, "hub-K1", "hub-K2")
	c.wantTaken(conv, "hub-K3")
}
