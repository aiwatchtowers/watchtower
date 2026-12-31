package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"watchtower/internal/chatengine"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
)

// takenWire is what a phone reads of a goal chat's taken messages. Taken is
// raw so that a test tells an absent key from an empty list.
type takenWire struct {
	Feed struct {
		Messages []struct {
			ID          int64  `json:"id"`
			Text        string `json:"text"`
			ReadOnly    *bool  `json:"read_only"`
			PickDropped *bool  `json:"pick_dropped"`
		} `json:"messages"`
	} `json:"feed"`
	Taken    json.RawMessage `json:"taken"`
	Checking bool            `json:"checking"`
	More     bool            `json:"more"`
}

func (r *tuneRig) takenRecord(t *testing.T) (w takenWire, taken []chatengine.TakenMessage, size int) {
	t.Helper()
	items, err := r.source().Items(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("%d items, %v", len(items), err)
	}
	if err := json.Unmarshal(items[0].Payload, &w); err != nil {
		t.Fatal(err)
	}
	if len(w.Taken) > 0 {
		if err := json.Unmarshal(w.Taken, &taken); err != nil {
			t.Fatal(err)
		}
	}
	return w, taken, len(items[0].Payload)
}

func (s tuneSeed) taken(conv int64, turn, text string, sent time.Time) {
	s.t.Helper()
	if err := db.InsertTakenTurn(context.Background(), s.d, db.TakenTurn{TurnID: turn, ConversationID: conv,
		Device: "phone-1", Text: text, SentAt: sent, TakenAt: sent}); err != nil {
		s.t.Fatal(err)
	}
}

// goalTurn is the access row of the turn that answered owner.
func (s tuneSeed) goalTurn(conv, owner int64, turn, origin, sentAt, composed string, dropped bool) {
	s.t.Helper()
	exec(s.t, s.d, `INSERT INTO orchestrator_turns (turn_id, conversation_id, owner_message_id, created_at, origin, sent_at, pick_dropped)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, turn, conv, owner, composed, origin, sentAt, dropped)
}

// TestTuneFeed_TakenOnlyOnTheWatchmanChat: the key's presence tells the phone
// that this Mac takes a message at once, so an Inbox Tune chat has no key and
// a goal chat with nothing taken has an empty list.
func TestTuneFeed_TakenOnlyOnTheWatchmanChat(t *testing.T) {
	r := newTuneRig(t)
	r.watch(r.seed.conversation("7"))
	if w, _, _ := r.takenRecord(t); w.Taken != nil {
		t.Errorf("an Inbox Tune chat has taken %s", w.Taken)
	}
	r = newTuneRig(t)
	conv, _, _ := branchedGoalFeedChat(t, r)
	if w, _, _ := r.takenRecord(t); string(w.Taken) != "[]" {
		t.Errorf("a goal chat with nothing taken: %q, want []", w.Taken)
	}
	r.seed.taken(conv, "hub-T1", "And the docs?", chatNow)
	r.seed.taken(conv, "hub-T2", "And the tests?", chatNow.Add(time.Second))
	exec(t, r.d, `UPDATE chat_taken_turns SET error = 'taken back' WHERE turn_id = 'hub-T1'`)
	_, got, _ := r.takenRecord(t)
	if len(got) != 2 || got[0].TurnID != "hub-T1" || got[0].Error != "taken back" || got[0].StartedBy != "phone-1" ||
		!got[0].CreatedAt.Equal(chatNow) || got[1].TurnID != "hub-T2" || got[1].Text != "And the tests?" || got[1].Error != "" {
		t.Errorf("taken %+v", got)
	}
}

// TestTuneFeed_TakenAndRowNeverBothOrNeither: while messages move from taken
// to the chat, every read has each one in exactly one of the two.
func TestTuneFeed_TakenAndRowNeverBothOrNeither(t *testing.T) {
	r := newTuneRig(t)
	conv, _, leaf := branchedGoalFeedChat(t, r)
	const n = 25
	for i := range n {
		r.seed.taken(conv, fmt.Sprintf("hub-T%d", i), fmt.Sprintf("message %d", i), chatNow)
	}
	moved := make(chan error, 1)
	go func() {
		moved <- func() error {
			for i := range n {
				tx, err := r.d.Begin()
				if err != nil {
					return err
				}
				defer tx.Rollback() // a no-op after Commit
				turn := fmt.Sprintf("hub-T%d", i)
				res, err := tx.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, parent_id)
					VALUES (?, 'user', ?, ?, ?, ?)`, conv, fmt.Sprintf("message %d", i), 10+i, turn, leaf)
				if err != nil {
					return err
				}
				if leaf, err = res.LastInsertId(); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, leaf, conv); err != nil {
					return err
				}
				if _, err := tx.Exec(`DELETE FROM chat_taken_turns WHERE turn_id = ?`, turn); err != nil {
					return err
				}
				if err := tx.Commit(); err != nil {
					return err
				}
			}
			return nil
		}()
	}()
	for done := false; !done; {
		select {
		case err := <-moved:
			if err != nil {
				t.Fatal(err)
			}
			done = true // one more read, of the end state
		default:
		}
		w, taken, _ := r.takenRecord(t)
		seen := map[string]int{}
		for _, m := range w.Feed.Messages {
			seen[m.Text]++
		}
		for _, m := range taken {
			seen[m.Text]++
		}
		for i := range n {
			if got := seen[fmt.Sprintf("message %d", i)]; got != 1 {
				t.Fatalf("message %d is in the record %d times", i, got)
			}
		}
		if done && len(taken) != 0 {
			t.Fatalf("%d still taken at the end", len(taken))
		}
	}
}

// TestTuneFeed_TakenTextIsNeverCut: a record over the budget drops the chat's
// older messages and cuts its newest one, never a taken message.
func TestTuneFeed_TakenTextIsNeverCut(t *testing.T) {
	for _, newest := range []int{10, MaxTuneFeedBytes} {
		t.Run(fmt.Sprintf("newest message of %d", newest), func(t *testing.T) {
			r := newTuneRig(t)
			conv, _, leaf := branchedGoalFeedChat(t, r)
			for i := range 8 {
				size := MaxTuneFeedBytes / 8
				if i == 7 {
					size = newest
				}
				leaf = execID(t, r.d, `INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, parent_id)
					VALUES (?, 'user', ?, ?, ?, ?)`, conv, strings.Repeat("o", size), 10+i, fmt.Sprintf("mac-%d", i), leaf)
			}
			exec(t, r.d, `UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, leaf, conv)
			texts := make([]string, 5)
			for i := range texts {
				texts[i] = strings.Repeat(string(rune('a'+i)), MaxTuneFeedBytes/10)
				r.seed.taken(conv, fmt.Sprintf("hub-T%d", i), texts[i], chatNow)
			}
			w, taken, size := r.takenRecord(t)
			if size > MaxTuneFeedBytes || !w.More || len(w.Feed.Messages) == 0 {
				t.Fatalf("%d bytes, more %v, %d messages", size, w.More, len(w.Feed.Messages))
			}
			if len(taken) != len(texts) {
				t.Fatalf("%d taken, want %d", len(taken), len(texts))
			}
			for i, want := range texts {
				if taken[i].Text != want {
					t.Errorf("taken %d has %d bytes, want %d", i, len(taken[i].Text), len(want))
				}
			}
		})
	}
}

// TestTuneFeed_FullRecordKeepsEveryWaitingText: waiting texts at the most the
// Mac takes, beside failed texts that do not fit: the oldest failed ones are
// left out, no text is cut and no waiting message is missing.
func TestTuneFeed_FullRecordKeepsEveryWaitingText(t *testing.T) {
	r := newTuneRig(t)
	conv, _, _ := branchedGoalFeedChat(t, r)
	const chunk = 128_000
	for i := range 3 {
		r.seed.taken(conv, fmt.Sprintf("hub-F%d", i), strings.Repeat("f", chunk), chatNow)
	}
	exec(t, r.d, `UPDATE chat_taken_turns SET error = 'taken back'`)
	texts := []string{}
	for i, size := 0, chatstore.MaxTakenTextBytes; size > 0; i, size = i+1, size-chunk {
		texts = append(texts, strings.Repeat(string(rune('a'+i)), min(size, chunk)))
		r.seed.taken(conv, fmt.Sprintf("hub-T%d", i), texts[i], chatNow)
	}
	w, taken, size := r.takenRecord(t)
	if size > MaxTuneFeedBytes || len(w.Feed.Messages) == 0 {
		t.Fatalf("%d bytes, %d messages", size, len(w.Feed.Messages))
	}
	if len(taken) != len(texts)+1 || taken[0].TurnID != "hub-F2" || len(taken[0].Text) != chunk {
		t.Fatalf("%d taken, the first %s", len(taken), taken[0].TurnID)
	}
	for i, want := range texts {
		if taken[i+1].Text != want || taken[i+1].Error != "" {
			t.Errorf("waiting message %d has %d bytes, want %d", i, len(taken[i+1].Text), len(want))
		}
	}
}

// TestTuneFeed_LastTakenLeftOutKeepsTheKey: a record whose only taken message
// is left out has an empty list, not a missing key, which the phone reads as
// an older Mac.
func TestTuneFeed_LastTakenLeftOutKeepsTheKey(t *testing.T) {
	r := newTuneRig(t)
	conv, _, _ := branchedGoalFeedChat(t, r)
	r.seed.taken(conv, "hub-F0", strings.Repeat("f", MaxTuneFeedBytes), chatNow)
	exec(t, r.d, `UPDATE chat_taken_turns SET error = 'taken back'`)
	if w, _, _ := r.takenRecord(t); string(w.Taken) != "[]" {
		t.Fatalf("taken is %q, want []", w.Taken)
	}
}

// TestTuneFeed_OneChatsTakenTextsStopNoOther: a chat whose waiting texts are
// over the whole budget (rows of a hub without the refusal) keeps its last
// record; the other watched chats still publish.
func TestTuneFeed_OneChatsTakenTextsStopNoOther(t *testing.T) {
	r := newTuneRig(t)
	conv, _, _ := branchedGoalFeedChat(t, r)
	other := r.seed.conversation("7")
	r.watch(other)
	for i := range 6 {
		r.seed.taken(conv, fmt.Sprintf("hub-T%d", i), strings.Repeat("x", 128_000), chatNow)
	}
	items, err := r.source().Items(context.Background())
	if err != nil || len(items) != 2 {
		t.Fatalf("%d items, %v", len(items), err)
	}
	for _, it := range items {
		if full := it.ID == fmt.Sprint(conv); it.Keep != full || (len(it.Payload) == 0) != full {
			t.Errorf("chat %s: keep %v, %d bytes", it.ID, it.Keep, len(it.Payload))
		}
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.source().Items(ended); err == nil {
		t.Error("a stopped read answered records")
	}
}

// TestTuneFeed_CheckingFollowsTheHolder: checking is true only while a
// check-in holds the turn lock; an owner's turn or a free lock is none, also
// when the lock file still names the check-in.
func TestTuneFeed_CheckingFollowsTheHolder(t *testing.T) {
	r := newTuneRig(t)
	conv, _, _ := branchedGoalFeedChat(t, r)
	want := func(when string, checking bool) {
		t.Helper()
		if w, _, _ := r.takenRecord(t); w.Checking != checking {
			t.Errorf("%s: checking %v", when, w.Checking)
		}
	}
	want("before any turn", false)
	path, release := r.holdTurnLock(t, conv)
	want("an unnamed holder", false)
	nameHolder(t, path, "checkin-31-1764496800")
	want("a check-in", true)
	nameHolder(t, path, "hub-K2")
	want("an owner's turn", false)
	nameHolder(t, path, "checkin-31-1764496800")
	release()
	want("a free lock that still names the check-in", false)
}

// TestTuneFeed_ReadOnlyTurnIsMarked: a phone's message whose turn was
// composed over ten minutes after it was sent, or with a time nobody can
// read, only read. The age is the turn's, never the reader's; a Regenerate
// is a newer turn and decides; other messages have no key.
func TestTuneFeed_ReadOnlyTurnIsMarked(t *testing.T) {
	const composed = "2026-01-01T10:20:00Z"
	for _, c := range []struct {
		name, origin, sent, composed string
		want                         bool
	}{
		{"old", "phone", "2026-01-01T10:00:00Z", composed, true},
		{"fresh when it was composed", "phone", "2026-01-01T10:15:00Z", composed, false},
		{"no send time", "phone", "", composed, true},
		{"no compose time", "phone", "2026-01-01T10:15:00Z", "", true},
		{"from the Mac", "mac", "", composed, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newTuneRig(t)
			conv, owner, _ := branchedGoalFeedChat(t, r)
			r.seed.goalTurn(conv, owner, "hub-K1", c.origin, c.sent, c.composed, false)
			r.wantMark(t, owner, c.want, false)
		})
	}
	t.Run("a fresh Regenerate", func(t *testing.T) {
		r := newTuneRig(t)
		conv, owner, _ := branchedGoalFeedChat(t, r)
		r.seed.goalTurn(conv, owner, "hub-K1", "phone", "2026-01-01T10:00:00Z", composed, true)
		r.seed.goalTurn(conv, owner, "hub-K2", "phone", "2026-01-01T10:19:00Z", composed, false)
		r.wantMark(t, owner, false, false)
	})
}

// TestTuneFeed_DroppedPickIsMarked: the owner's message says that its model
// was not offered and Watchman answered on Auto.
func TestTuneFeed_DroppedPickIsMarked(t *testing.T) {
	r := newTuneRig(t)
	conv, owner, _ := branchedGoalFeedChat(t, r)
	r.seed.goalTurn(conv, owner, "hub-K1", "mac", "", "2026-01-01T10:20:00Z", true)
	r.wantMark(t, owner, false, true)
}

// wantMark checks the owner message's marks; false is an absent key, and no
// other message has either.
func (r *tuneRig) wantMark(t *testing.T, owner int64, readOnly, dropped bool) {
	t.Helper()
	w, _, _ := r.takenRecord(t)
	found := false
	for _, m := range w.Feed.Messages {
		ro, pd := readOnly && m.ID == owner, dropped && m.ID == owner
		found = found || m.ID == owner
		if (m.ReadOnly != nil) != ro || (m.PickDropped != nil) != pd {
			t.Errorf("message %d: read_only %v, pick_dropped %v; want %v, %v", m.ID, m.ReadOnly != nil, m.PickDropped != nil, ro, pd)
		}
	}
	if !found {
		t.Fatal("the owner's message is not in the record")
	}
}
