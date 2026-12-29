package chatengine

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// askingStep is a live browser_request of the main agent in this state.
func askingStep(state chatstore.StepState) stepOverlay {
	return stepOverlay{steps: []chatstore.Step{{ToolID: "b1", Name: tools.BrowserRequestTool, ArgsJSON: "{}", State: state}}}
}

// TestFeed_BrowserCardWatch: a read asks for the watch only while the live
// turn has a browser_request open, and names the newest card it held.
func TestFeed_BrowserCardWatch(t *testing.T) {
	d := openDB(t)
	conv, _ := editAnswer(t, d, "partial")
	runHelperTurn(t, d, conv, "t1", editNow)
	read := func(live Overlay) *cardWait {
		f, err := ReadFeed(context.Background(), d, conv, 0, editNow, live)
		require.NoError(t, err)
		return f.cardWait
	}
	assert.Nil(t, read(nil), "no engine turn")
	assert.Nil(t, read(stepOverlay{steps: []chatstore.Step{{ToolID: "s1", Name: "search_knowledge", State: chatstore.StepRunning}}}))
	assert.Nil(t, read(askingStep(chatstore.StepSucceeded)), "the call ended")
	assert.Nil(t, read(askingStep(chatstore.StepFailed)), "the call ended")
	assert.Equal(t, &cardWait{}, read(askingStep(chatstore.StepRunning)))
	assert.Equal(t, &cardWait{}, read(askingStep(chatstore.StepWaiting)))

	addEditRow(t, d, conv, "send_slack_message", "pending", editNow, time.Time{})
	held := addEditRow(t, d, conv, db.BrowserGrantCardTool, "failed", editNow, time.Time{})
	addEditRow(t, d, newConversation(t, d), db.BrowserGrantCardTool, "pending", editNow, time.Time{})
	assert.Equal(t, &cardWait{after: held}, read(askingStep(chatstore.StepRunning)), "this chat's cards only")
}

// cardWatcher is a subscription of conv whose last read asked for the watch
// with after as the newest card it held. It has no reader of its own, so
// only the test moves its watch (a real one reads again after each wake).
func cardWatcher(t *testing.T, g *editRig, conv, after int64) *Subscription {
	t.Helper()
	sub := &Subscription{e: g.r, t: Target{Conversation: conv}, kick: make(chan struct{}, 1), cardWait: &cardWait{after: after}}
	g.r.subMu.Lock()
	g.r.subs[sub] = struct{}{}
	g.r.subMu.Unlock()
	t.Cleanup(func() {
		g.r.subMu.Lock()
		delete(g.r.subs, sub)
		g.r.subMu.Unlock()
	})
	return sub
}

// watchingCards is a chat with one such subscription that held no card.
func watchingCards(t *testing.T, g *editRig) (conv int64) {
	t.Helper()
	conv, _ = editAnswer(t, g.d, "partial")
	cardWatcher(t, g, conv, 0)
	return conv
}

// TestEngine_BrowserCardFromAnotherProcess: the chat's MCP server files the
// main agent's browser_grant card with no stream event. A pending card newer
// than the read's wakes the conversation once; a settled one, another tool's,
// another chat's and a chat that does not ask cost no wake.
func TestEngine_BrowserCardFromAnotherProcess(t *testing.T) {
	const card = db.BrowserGrantCardTool
	t.Run("wakes once", func(t *testing.T) {
		g := newEditRig(t)
		conv := watchingCards(t, g)
		require.NoError(t, g.r.checkCardWaits())
		assert.Zero(t, g.woken(conv), "no card yet")
		id := addEditRow(t, g.other, conv, card, "pending", editNow, time.Time{})
		require.NoError(t, g.r.checkCardWaits())
		require.NoError(t, g.r.checkCardWaits())
		assert.Equal(t, 1, g.woken(conv))
		assert.Equal(t, []int64{id}, approvalIDs(t, editFeed(t, g.d, conv, editNow).Messages...), "the read after the wake has the card")
	})
	t.Run("a second card wakes again", func(t *testing.T) {
		g := newEditRig(t)
		conv := watchingCards(t, g)
		first := addEditRow(t, g.other, conv, card, "pending", editNow, time.Time{})
		require.NoError(t, g.r.checkCardWaits())
		mustExec(t, g.other, `UPDATE agent_actions SET status = 'failed' WHERE id = ?`, first)
		addEditRow(t, g.other, conv, card, "pending", editNow, time.Time{})
		require.NoError(t, g.r.checkCardWaits())
		assert.Equal(t, 2, g.woken(conv))
	})
	t.Run("two readers of one chat: the older read decides, one wake", func(t *testing.T) {
		g := newEditRig(t)
		conv, _ := editAnswer(t, g.d, "partial")
		held := addEditRow(t, g.other, conv, card, "pending", editNow, time.Time{})
		older, newer := cardWatcher(t, g, conv, 0), cardWatcher(t, g, conv, held)
		require.NoError(t, g.r.checkCardWaits())
		require.NoError(t, g.r.checkCardWaits())
		assert.Equal(t, 1, g.woken(conv), "the reader that has not seen the card is told")
		next := addEditRow(t, g.other, conv, card, "pending", editNow, time.Time{})
		require.NoError(t, g.r.checkCardWaits())
		require.NoError(t, g.r.checkCardWaits())
		assert.Equal(t, 2, g.woken(conv))
		g.r.subMu.Lock()
		defer g.r.subMu.Unlock()
		assert.Equal(t, []int64{next, next}, []int64{older.cardWait.after, newer.cardWait.after})
	})
	t.Run("a settled card and another tool's do not wake", func(t *testing.T) {
		g := newEditRig(t)
		conv := watchingCards(t, g)
		addEditRow(t, g.other, conv, card, "failed", editNow, time.Time{})
		addEditRow(t, g.other, conv, "send_slack_message", "pending", editNow, time.Time{})
		require.NoError(t, g.r.checkCardWaits())
		assert.Zero(t, g.woken(conv))
	})
	t.Run("another chat's card does not wake", func(t *testing.T) {
		g := newEditRig(t)
		conv := watchingCards(t, g)
		addEditRow(t, g.other, newConversation(t, g.d), card, "pending", editNow, time.Time{})
		require.NoError(t, g.r.checkCardWaits())
		assert.Zero(t, g.woken(conv))
	})
	t.Run("a chat that does not ask is not read for", func(t *testing.T) {
		g := newEditRig(t)
		conv, _ := editAnswer(t, g.d, "partial")
		g.subscribed(t, conv)
		addEditRow(t, g.other, conv, card, "pending", editNow, time.Time{})
		require.NoError(t, g.read.Close())
		require.NoError(t, g.r.checkCardWaits(), "nothing read")
		assert.Zero(t, g.woken(conv))
	})
	t.Run("a failed read keeps it", func(t *testing.T) {
		g := newEditRig(t)
		conv := watchingCards(t, g)
		require.NoError(t, g.read.Close())
		require.Error(t, g.r.checkCardWaits())
		g.r.subMu.Lock()
		watched := len(g.r.watchedCardWaitsLocked())
		g.r.subMu.Unlock()
		assert.Equal(t, 1, watched)
		assert.Zero(t, g.woken(conv))
	})
}

// approvalIDs are the cards the messages carry as approval parts.
func approvalIDs(t *testing.T, msgs ...FeedMessage) []int64 {
	t.Helper()
	var ids []int64
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.Kind != PartApproval {
				continue
			}
			var card struct {
				ID int64 `json:"id"`
			}
			require.NoError(t, json.Unmarshal(p.Payload, &card))
			ids = append(ids, card.ID)
		}
	}
	return ids
}

// TestEngine_BrowserCardTicker: the main agent's browser_request starts the
// reader, the card another process files reaches the subscriber on the
// answer's message, and the call's end stops the reader.
func TestEngine_BrowserCardTicker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newRig(t, fakeOpts{block: true, text: "a"})
		var path string
		require.NoError(t, g.d.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path))
		other, err := db.Open(path)
		require.NoError(t, err)
		defer func() { _ = other.Close() }()
		ticking := func() bool { g.r.subMu.Lock(); defer g.r.subMu.Unlock(); return g.r.editRowsTicking }
		after := func(d time.Duration) { time.Sleep(d); synctest.Wait() }
		cards := func(rec *recorder) [][]int64 {
			var out [][]int64
			for _, s := range rec.of(EventSnapshot) {
				out = append(out, approvalIDs(t, s.ev.Snapshot.Messages...))
			}
			return out
		}

		conv := newConversation(t, g.d)
		st, err := g.r.Turn(context.Background(), turnReq(conv, "go", ""))
		require.NoError(t, err)
		synctest.Wait()
		rec := record(g.r.Subscribe(Target{Conversation: conv}, Client{Kind: "mac"}))
		after(2 * time.Second)
		assert.False(t, ticking(), "a turn that does not ask is not read for")

		p := g.f.all()[0]
		p.emit(chat.Event{Type: chat.EventToolStart, TurnID: st.TurnID, ID: "b1", Name: tools.BrowserRequestTool})
		after(2 * time.Second)
		assert.True(t, ticking())
		assert.Equal(t, [][]int64{nil}, cards(rec), "no card yet")

		// A changed action list goes out as a snapshot (subscribe.go).
		id := mustExec(t, other, `INSERT INTO agent_actions (tool, args_json, surface, conversation_id, turn_id, status, created_at)
			VALUES (?, '{"hosts":["example.com"],"reason":"read a page"}', 'main', ?, ?, 'pending', ?)`,
			db.BrowserGrantCardTool, conv, st.TurnID, dbStamp(time.Now()))
		after(2 * time.Second)
		assert.Equal(t, [][]int64{nil, {id}}, cards(rec))
		after(3 * time.Second)
		assert.Len(t, cards(rec), 2, "one card, one wake")
		assert.True(t, ticking(), "the call is still open")

		ok := false
		p.emit(chat.Event{Type: chat.EventToolEnd, TurnID: st.TurnID, ID: "b1", OK: &ok, Summary: "declined"})
		after(2 * time.Second)
		assert.False(t, ticking(), "the call ended")
		require.NoError(t, g.r.Close(context.Background()))
		<-rec.done
	})
}
