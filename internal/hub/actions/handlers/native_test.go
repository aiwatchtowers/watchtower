package handlers

import (
	"context"
	"database/sql"
	"sync"
	"testing"

	"watchtower/internal/asks"
	"watchtower/internal/db"
)

// Native delivery (#3436) through the hub: an answer whose confirmation
// never came is its own echo, the phone's lines always paste, and a blocked
// native answer never holds the state lane's pass.

// TestAskAnswerUnknownIsKeptAndEchoed: unknown is echoed, kept for a re-run
// (no second line) and the ask stays answered with line_unknown set (P25).
func TestAskAnswerUnknownIsKeptAndEchoed(t *testing.T) {
	e := newEnv(t)
	s := e.seedAsk(asks.KindQuestion, questions)
	e.port.start(s.session)
	e.hooksReport(s.session, "waiting")
	e.port.result = DeliverResult{Outcome: DeliverUnknown}
	req := e.answerAction(s, yes)

	wantDelivery(t, e.h.askAnswer(context.Background(), req), deliveryUnknown)
	wantDelivery(t, e.h.askAnswer(context.Background(), req), deliveryUnknown)
	if n := len(e.port.lines()); n != 1 {
		t.Fatalf("lines = %d, want one", n)
	}
	if !e.port.lines()[0].AllowNative {
		t.Fatal("the answer line went without AllowNative")
	}
	if st, _ := e.stored(s.ask); st != "answered" {
		t.Fatalf("status = %s, want answered", st)
	}
	var unknown int
	if err := e.db.QueryRow(`SELECT line_unknown FROM owner_asks WHERE id = ?`, s.ask).Scan(&unknown); err != nil {
		t.Fatal(err)
	}
	if unknown != 1 {
		t.Fatalf("line_unknown = %d, want 1", unknown)
	}
}

// TestPhoneLinesNeverGoNative: the phone's typed line, its wrap-up line and
// a held line retried by the lane all paste (P17).
func TestPhoneLinesNeverGoNative(t *testing.T) {
	le := newLineEnv(t)
	sid := le.liveSession()
	le.setState(sid, "stopped")
	le.send(le.h, le.input(sid, "Rebase onto main"))
	settled(le.h)
	wrap := le.liveSession() // a second line into sid waits for a hook
	le.setState(wrap, "stopped")
	le.send(le.h, le.finish(wrap))
	settled(le.h)
	held := le.liveSession()
	le.setState(held, "running")
	le.send(le.h, le.input(held, "After a hold"))
	le.setState(held, "stopped")
	le.h.RetryHeld(context.Background())
	settled(le.h)
	le.h.WaitAnswerer()

	lines := le.port.lines()
	if len(lines) != 3 {
		t.Fatalf("lines = %q, want three", le.pastes())
	}
	for _, l := range lines {
		if l.AllowNative {
			t.Fatalf("phone line %q carries AllowNative", l.Text)
		}
	}
}

// TestBlockedAnswerDoesNotStopTheStateLane: the lane's pass (RetryHeld)
// returns while a held answer's native delivery is blocked, and a held phone
// line of another session is typed in it; a pass during the retry gives one
// more retry after it, never two at a time; WaitAnswerer ends with it (P23).
func TestBlockedAnswerDoesNotStopTheStateLane(t *testing.T) {
	le := newLineEnv(t)
	answered := le.liveSession()
	le.setState(answered, "needs_approval")
	ask := le.ask(db.OwnerAsk{WorkbenchID: le.wb, SessionID: sql.NullInt64{Int64: answered, Valid: true},
		Kind: asks.KindQuestion, Payload: questions})
	req := le.request("ask_answer", id(ask), map[string]any{"workbench_id": le.wb, "answer": yes})
	wantDelivery(t, le.h.askAnswer(context.Background(), req), deliveryHeld)

	phone := le.liveSession()
	le.setState(phone, "running")
	le.send(le.h, le.input(phone, "Typed meanwhile"))

	var mu sync.Mutex
	inside, most, native := 0, 0, 0
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	le.port.onDeliver = func(r DeliverRequest) {
		if !r.AllowNative {
			return
		}
		mu.Lock()
		native++
		inside++
		most = max(most, inside)
		first := native == 1
		mu.Unlock()
		le.port.mu.Lock()
		if first {
			// The agent was busy: held, tried again by the next retry.
			le.port.result = DeliverResult{Outcome: DeliverHeld, Reason: "native_busy"}
		} else {
			le.port.result = DeliverResult{Outcome: DeliverSubmitted}
		}
		le.port.mu.Unlock()
		if first {
			entered <- struct{}{}
			<-release
		}
		mu.Lock()
		inside--
		mu.Unlock()
	}
	le.setState(answered, "stopped")
	le.setState(phone, "stopped")

	le.h.RetryHeld(context.Background())
	<-entered
	settled(le.h)
	// The blocked answer is recorded once its Deliver returns.
	if got := le.pastes(); len(got) != 1 || got[0] != "Typed meanwhile" {
		t.Fatalf("pastes = %q, want the phone line typed while the answer is blocked", got)
	}
	le.h.RetryHeld(context.Background()) // during the blocked retry
	close(release)
	le.h.WaitAnswerer()

	mu.Lock()
	defer mu.Unlock()
	if native != 2 || most != 1 {
		t.Fatalf("native tries = %d (at most %d at a time), want 2, one at a time", native, most)
	}
}
