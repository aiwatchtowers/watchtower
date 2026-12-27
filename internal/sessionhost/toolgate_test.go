package sessionhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"syscall"
	"testing"
	"time"
)

// gateLook is one answer of a fakeToolGate.
type gateLook struct {
	canSubmit, toolOpen bool
	err                 error
}

// fakeToolGate answers each look the host takes with what the test hands it,
// so no test waits on a clock. It is its own hold.
type fakeToolGate struct {
	asked  chan bool // idleOnly of a look
	looks  chan gateLook
	ended  chan int64
	opens  chan error // what each Open answers; nil when none is waiting
	closed chan struct{}
}

func newFakeToolGate() *fakeToolGate {
	return &fakeToolGate{asked: make(chan bool), looks: make(chan gateLook), ended: make(chan int64, 4),
		opens: make(chan error, 4), closed: make(chan struct{}, 4)}
}

func (g *fakeToolGate) Open(string, int64) (ToolHold, error) {
	select {
	case err := <-g.opens:
		return nil, err
	default:
		return g, nil
	}
}

func (g *fakeToolGate) CatchUp() error { return nil }

func (g *fakeToolGate) Close() { g.closed <- struct{}{} }

func (g *fakeToolGate) Look(ctx context.Context, _, _ time.Time, idleOnly bool) (bool, bool, error) {
	select {
	case g.asked <- idleOnly:
	case <-ctx.Done():
		return false, false, ctx.Err()
	}
	select {
	case l := <-g.looks:
		return l.canSubmit, l.toolOpen, l.err
	case <-ctx.Done():
		return false, false, ctx.Err()
	}
}

func (g *fakeToolGate) Ended(_ string, row int64, _ time.Time) error {
	g.ended <- row
	return nil
}

func (g *fakeToolGate) answer(l gateLook) (idleOnly bool) {
	idleOnly = <-g.asked
	g.looks <- l
	return idleOnly
}

// holdStub is a stub session whose launch names a database, with holds ended
// reported on done.
func holdStub(t *testing.T) (*stubSession, *fakeToolGate, <-chan string) {
	t.Helper()
	g := newFakeToolGate()
	done := make(chan string, 4)
	st := newStub(t, Options{ToolGate: g, holdEvery: time.Millisecond, lastLook: time.Minute,
		holdEnded: func(why string) { done <- why }}, "agy", rawEchoAgent)
	st.sess.database = "/work/watchtower.db"
	return st, g, done
}

func toolOpenCheck(context.Context) DeliverCheckReplyMsg {
	return DeliverCheckReplyMsg{Fresh: true, ToolOpen: true}
}

func wantHoldEnd(t *testing.T, done <-chan string, want string) {
	t.Helper()
	if got := <-done; got != want {
		t.Fatalf("the hold ended with %q, want %q", got, want)
	}
}

// wantClosedOnce: a hold closes its handle before it is reported over, once.
func wantClosedOnce(t *testing.T, g *fakeToolGate) {
	t.Helper()
	if n := len(g.closed); n != 1 {
		t.Fatalf("the hold's handle was closed %d times, want 1", n)
	}
}

// An answer that comes while a tool call is open is pasted at once and its
// Return held, as a permission prompt may be on screen; it goes once no call
// is open and the gates still pass. A look that fails keeps it held.
func TestProj12_AgyAnswerHeldWhileToolOpen(t *testing.T) {
	st, g, done := holdStub(t)
	cl := st.hub()
	wantOutcome(t, st.deliver(cl, st.req("answer"), toolOpenCheck), OutcomeTyped, TypedToolOpen)
	wantBytes(t, st.written(), paste("answer"), "while the call is open")

	if idleOnly := g.answer(gateLook{toolOpen: true}); idleOnly {
		t.Error("an answer's Return asks for an idle session")
	}
	g.answer(gateLook{err: errors.New("busy")})
	phone := st.req("phone")
	phone.HoldIfPromptText = true
	wantOutcome(t, st.deliver(cl, phone, noCheck(t)), OutcomeHeld, HeldPromptHasText)
	wantBytes(t, st.written(), nil, "still open, then unread")

	g.answer(gateLook{canSubmit: true})
	g.answer(gateLook{canSubmit: true}) // once more, right before the write
	wantHoldEnd(t, done, EventSubmitted)
	wantBytes(t, st.written(), []byte{0x0D}, "no call open")
	wantClosedOnce(t, g)
	if st.sess.promptHoldsText() {
		t.Fatal("a submitted line left the prompt holding text")
	}
}

// A phone line's Return needs what its own check needed: an idle session.
func TestProj12_HeldPhoneLineAsksForAnIdleSession(t *testing.T) {
	st, g, done := holdStub(t)
	r := st.req("phone")
	r.HoldIfPromptText = true
	wantOutcome(t, st.deliver(st.hub(), r, toolOpenCheck), OutcomeTyped, TypedToolOpen)
	if idleOnly := g.answer(gateLook{}); !idleOnly {
		t.Error("a phone line's Return does not ask for an idle session")
	}
	wantHoldEnd(t, done, EventLeftTyped)
	wantBytes(t, st.written(), paste("phone"), "the gates no longer pass")
	wantClosedOnce(t, g)
}

// What the owner does meanwhile cancels the Return: keys reach the line, and
// their Return may have answered the prompt the call waits at, so nobody
// knows whether it sent the line. A line pasted beside it and a dialog too.
func TestProj12_HeldReturnDropped(t *testing.T) {
	for name, do := range map[string]func(*testing.T, *stubSession, *Client){
		"the owner typed":        func(_ *testing.T, st *stubSession, _ *Client) { st.desktop.typeChunks([]byte("a")) },
		"the owner's own Return": func(_ *testing.T, st *stubSession, _ *Client) { st.desktop.typeChunks([]byte{0x0D}) },
		"another line beside it": func(t *testing.T, st *stubSession, cl *Client) {
			wantOutcome(t, st.deliver(cl, st.req("b"), noCheck(t)), OutcomeTyped, TypedBesideText)
		},
		"a dialog": func(_ *testing.T, st *stubSession, _ *Client) { st.hint(true) },
	} {
		t.Run(name, func(t *testing.T) {
			st, g, done := holdStub(t)
			cl := st.hub()
			wantOutcome(t, st.deliver(cl, st.req("answer"), toolOpenCheck), OutcomeTyped, TypedToolOpen)
			<-g.asked
			do(t, st, cl)
			st.written()
			g.looks <- gateLook{canSubmit: true}
			wantHoldEnd(t, done, EventLeftTyped)
			wantBytes(t, st.written(), nil, "no Return of ours")
			wantClosedOnce(t, g)
			if !st.sess.promptHoldsText() {
				t.Fatal("the line left typed does not hold the prompt")
			}
		})
	}
}

// Without a database to read, or for an answer the caller could not vouch
// for, the line is plainly left typed.
func TestProj12_ToolOpenWithoutAGateLeavesTheLineTyped(t *testing.T) {
	st := newStub(t, Options{}, "agy", rawEchoAgent)
	cl := st.hub()
	wantOutcome(t, st.deliver(cl, st.req("x"), toolOpenCheck), OutcomeTyped, TypedToolOpen)
	st.desktop.typeChunks([]byte{0x0D})
	wantBytes(t, st.written(), cat(paste("x"), []byte{0x0D}), "the owner's Return only")
	wantOutcome(t, st.deliver(cl, st.req("y"), nil), OutcomeSubmitted, "")
}

// The process's exit ends its open calls in the launch's database, and a hold
// with it.
func TestAgyToolWindowClosedByExit(t *testing.T) {
	g := newFakeToolGate()
	recorded, exited := exitsRecorded()
	done := make(chan string, 1)
	path, srv := startHost(t, Options{ToolGate: g, holdEvery: time.Millisecond,
		holdEnded: func(why string) { done <- why }, exitRecorded: recorded})
	d := dial(t, path)
	d.send(Launch, LaunchReq{Row: 7, Run: "r1", Executable: "/bin/sh", Args: []string{"-c", rawEchoAgent}, Agent: "agy",
		Env: []string{"PATH=/usr/bin:/bin"}, Cwd: os.TempDir(), Cols: 80, Rows: 24,
		Watch: &WatchSpec{Agent: "agy", Database: "/work/watchtower.db"}})
	var info SessionInfo
	if err := json.Unmarshal(d.expect(Launched), &info); err != nil {
		t.Fatal(err)
	}
	st := &stubSession{t: t, srv: srv, path: path, desktop: d, info: info, sess: srv.lookup(7, "r1"), exited: exited}
	st.waitRing("\x1b[?2004h")
	wantOutcome(t, st.deliver(st.hub(), st.req("x"), toolOpenCheck), OutcomeTyped, TypedToolOpen)
	<-g.asked
	if err := killGroup(info.Pid, 9); err != nil {
		t.Fatal(err)
	}
	wantHoldEnd(t, done, "")
	wantClosedOnce(t, g)
	if row := <-g.ended; row != 7 {
		t.Fatalf("ended row %d, want 7", row)
	}
	<-exited
}

// A tool call that opened after the look is seen by the one taken right
// before the write; that look failing or running out of time keeps the hold
// too, and the owner's keys wait for no longer than it.
func TestProj12_HeldReturnLooksAgainBeforeTheWrite(t *testing.T) {
	st, g, done := holdStub(t)
	wantOutcome(t, st.deliver(st.hub(), st.req("answer"), toolOpenCheck), OutcomeTyped, TypedToolOpen)
	st.written()
	g.answer(gateLook{canSubmit: true})
	g.answer(gateLook{toolOpen: true})
	g.answer(gateLook{canSubmit: true})
	g.answer(gateLook{err: errors.New("busy")})
	<-g.asked // the next tick: both kept the hold
	wantBytes(t, st.written(), nil, "a call opened since the look, then an unread one")
	g.looks <- gateLook{canSubmit: true}
	g.answer(gateLook{}) // the gates no longer pass
	wantHoldEnd(t, done, EventLeftTyped)
	wantBytes(t, st.written(), nil, "dropped at the last look")
}

func TestProj12_LastLookIsBounded(t *testing.T) {
	g := newFakeToolGate()
	done := make(chan string, 1)
	st := newStub(t, Options{ToolGate: g, holdEvery: time.Millisecond, lastLook: time.Millisecond,
		holdEnded: func(why string) { done <- why }}, "agy", rawEchoAgent)
	st.sess.database = "/work/watchtower.db"
	wantOutcome(t, st.deliver(st.hub(), st.req("answer"), toolOpenCheck), OutcomeTyped, TypedToolOpen)
	st.written()
	g.answer(gateLook{canSubmit: true})
	<-g.asked // the last look, or the next tick's when that one had no time to ask
	st.desktop.typeChunks([]byte("a"))
	g.answerUntil(done, gateLook{toolOpen: true})
	wantBytes(t, st.written(), []byte("a"), "the owner's keys went through, no Return of ours")
}

// answerUntil answers every look with l until the hold is over.
func (g *fakeToolGate) answerUntil(done <-chan string, l gateLook) {
	for {
		select {
		case <-g.asked:
		case g.looks <- l:
		case <-done:
			return
		}
	}
}

// A database that does not open keeps the Return held; a file older than the
// column gives it up.
func TestProj12_HeldReturnWhenTheDatabaseDoesNotOpen(t *testing.T) {
	st, g, done := holdStub(t)
	g.opens <- errors.New("locked")
	wantOutcome(t, st.deliver(st.hub(), st.req("answer"), toolOpenCheck), OutcomeTyped, TypedToolOpen)
	g.answer(gateLook{canSubmit: true})
	g.answer(gateLook{canSubmit: true})
	wantHoldEnd(t, done, EventSubmitted)

	st, g, done = holdStub(t)
	g.opens <- nil // no hold: the file has no column to read
	wantOutcome(t, st.deliver(st.hub(), st.req("answer"), toolOpenCheck), OutcomeTyped, TypedToolOpen)
	wantHoldEnd(t, done, EventLeftTyped)
}

// The pane and the requester are told that the Return goes by itself, and
// the pane when it was given up: only then does the owner press it.
func TestProj12_HeldReturnIsToldAndGivenUp(t *testing.T) {
	st, g, done := holdStub(t)
	got := st.deliver(st.hub(), st.req("answer"), toolOpenCheck)
	if !got.ReturnHeld {
		t.Fatalf("Delivered = %+v, want return_held", got)
	}
	if e := st.nextLeftTyped(); e.ID != got.ID || !e.ReturnHeld {
		t.Fatalf("event = %+v, want the held Return of %q", e, got.ID)
	}
	<-g.asked
	st.desktop.typeChunks([]byte("a"))
	st.written()
	g.looks <- gateLook{toolOpen: true}
	wantHoldEnd(t, done, EventLeftTyped)
	if e := st.nextLeftTyped(); e.ID != got.ID || e.ReturnHeld || !e.BesideText {
		t.Fatalf("event = %+v, want %q given up beside the owner's text", e, got.ID)
	}
}

func TestProj12_ToolOpenWithoutAGatePromisesNoReturn(t *testing.T) {
	st := newStub(t, Options{}, "agy", rawEchoAgent)
	if got := st.deliver(st.hub(), st.req("x"), toolOpenCheck); got.ReturnHeld {
		t.Fatalf("Delivered = %+v, want no return_held", got)
	}
	if e := st.nextLeftTyped(); e.ReturnHeld {
		t.Fatalf("event = %+v, want no return_held", e)
	}
}

// nextLeftTyped reads the pane's events up to the next EventLeftTyped.
func (st *stubSession) nextLeftTyped() DeliveryEventMsg {
	st.t.Helper()
	for {
		if e := st.desktop.events(1)[0]; e.Kind == EventLeftTyped {
			return e
		}
	}
}

// A call that opens in the pause after the paste is seen by a look right
// before the first Return: it is held, as when the check itself saw one. So
// is one whose look failed, or whose database did not open.
func TestProj12_FirstReturnLooksAgainBeforeTheWrite(t *testing.T) {
	for name, tc := range map[string]struct {
		open error
		look gateLook
	}{
		"a call opened":              {look: gateLook{toolOpen: true}},
		"not read":                   {look: gateLook{err: errors.New("busy")}},
		"the database does not open": {open: errors.New("locked")},
	} {
		t.Run(name, func(t *testing.T) {
			st, g, done := holdStub(t)
			if tc.open != nil {
				g.opens <- tc.open
			}
			got := make(chan DeliveredMsg, 1)
			cl := st.hub()
			go func() { got <- st.deliver(cl, st.req("answer"), okCheck) }()
			if tc.open == nil {
				g.answer(tc.look)
			}
			m := <-got
			wantOutcome(t, m, OutcomeTyped, TypedToolOpen)
			if !m.ReturnHeld {
				t.Fatal("the line's Return is not said to be held")
			}
			wantBytes(t, st.written(), paste("answer"), "no Return yet")
			g.answer(gateLook{toolOpen: true})
			g.answer(gateLook{canSubmit: true})
			g.answer(gateLook{canSubmit: true})
			wantHoldEnd(t, done, EventSubmitted)
			wantBytes(t, st.written(), []byte{0x0D}, "the call closed")
		})
	}
}

// The look passes, and the Return goes at once; it finds the gates shut, and
// the line is left typed.
func TestProj12_FirstReturnAfterItsLook(t *testing.T) {
	for want, l := range map[string]gateLook{OutcomeSubmitted: {canSubmit: true}, OutcomeTyped: {}} {
		st, g, _ := holdStub(t)
		got := make(chan DeliveredMsg, 1)
		cl := st.hub()
		go func() { got <- st.deliver(cl, st.req("answer"), okCheck) }()
		g.answer(l)
		m := <-got
		if m.Outcome != want || m.ReturnHeld {
			t.Fatalf("look %+v: got %+v, want %s", l, m, want)
		}
		wantClosedOnce(t, g)
	}
}

// Nobody answers the look: it ends, and the Return is held.
func TestProj12_FirstReturnsLookIsBounded(t *testing.T) {
	st := unansweredLook(t)
	wantOutcome(t, st.deliver(st.hub(), st.req("answer"), okCheck), OutcomeTyped, TypedToolOpen)
}

func unansweredLook(t *testing.T) *stubSession {
	t.Helper()
	done := make(chan string, 1)
	st := newStub(t, Options{ToolGate: newFakeToolGate(), holdEvery: time.Hour, lastLook: time.Millisecond,
		holdEnded: func(why string) { done <- why }}, "agy", rawEchoAgent)
	st.sess.database = "/work/watchtower.db"
	return st
}

// A line that is never held (a goal's: nothing would ask again whether the
// session is still the goal's) stays typed when the look right before the
// Return does not clear, whatever the reason, and when the check itself saw
// the call.
func TestProj12_NeverHeldLineStaysTyped(t *testing.T) {
	check := func(t *testing.T, st *stubSession, m DeliveredMsg, done <-chan string) {
		t.Helper()
		wantOutcome(t, m, OutcomeTyped, TypedToolOpen)
		if m.ReturnHeld {
			t.Fatal("the Return is held")
		}
		wantBytes(t, st.written(), paste("goal line"), "no Return")
		select {
		case why := <-done:
			t.Fatalf("a hold ended: %s", why)
		default:
		}
		st.sess.mu.Lock()
		defer st.sess.mu.Unlock()
		if !st.sess.prompt.holdsText() {
			t.Fatal("the line is not in the prompt for the next delivery")
		}
	}
	line := func(st *stubSession) DeliverReq {
		r := st.req("goal line")
		r.NeverHold = true
		return r
	}
	for name, tc := range map[string]struct {
		open error
		look gateLook
	}{
		"a call opened":              {look: gateLook{toolOpen: true}},
		"not read":                   {look: gateLook{err: errors.New("busy")}},
		"the database does not open": {open: errors.New("locked")},
	} {
		t.Run(name, func(t *testing.T) {
			st, g, done := holdStub(t)
			if tc.open != nil {
				g.opens <- tc.open
			}
			got := make(chan DeliveredMsg, 1)
			cl := st.hub()
			go func() { got <- st.deliver(cl, line(st), okCheck) }()
			if tc.open == nil {
				g.answer(tc.look)
			}
			check(t, st, <-got, done)
		})
	}
	t.Run("the look has no answer in time", func(t *testing.T) {
		st := unansweredLook(t)
		check(t, st, st.deliver(st.hub(), line(st), okCheck), nil)
	})
	t.Run("the check saw the call", func(t *testing.T) {
		st, _, done := holdStub(t)
		check(t, st, st.deliver(st.hub(), line(st), toolOpenCheck), done)
	})
	t.Run("the look clears", func(t *testing.T) {
		st, g, _ := holdStub(t)
		got := make(chan DeliveredMsg, 1)
		cl := st.hub()
		go func() { got <- st.deliver(cl, line(st), okCheck) }()
		g.answer(gateLook{canSubmit: true})
		wantOutcome(t, <-got, OutcomeSubmitted, "")
	})
}

// never_hold is absent unless set, and a host that does not know it (one from
// before it: DeliverReq without the field) still takes the request.
func TestDeliverReqNeverHoldIsOptional(t *testing.T) {
	if b := encode(DeliverReq{ID: "1"}); bytes.Contains(b, []byte("never_hold")) {
		t.Fatalf("sent for every line: %s", b)
	}
	var old struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(encode(DeliverReq{ID: "1", Text: "goal line", NeverHold: true}), &old); err != nil || old.Text != "goal line" {
		t.Fatalf("an older host reads %+v, %v", old, err)
	}
}

// An agent whose hooks report no tool calls is not looked at again.
func TestProj12_NoLookForAnAgentWithoutReportedTools(t *testing.T) {
	g := newFakeToolGate()
	g.opens <- errors.New("not to be opened")
	st := newStub(t, Options{ToolGate: g}, "claude", rawEchoAgent)
	st.sess.database = "/work/watchtower.db"
	wantOutcome(t, st.deliver(st.hub(), st.req("answer"), okCheck), OutcomeSubmitted, "")
	if len(g.opens) != 1 {
		t.Fatal("the database was opened")
	}
}

// exitDuringSubmit is a stub host whose run is killed while a delivery's
// Return is being written. The write returns once the host waits for it
// (`waiting`) or has recorded the exit; with graceOver, only after the latter.
func exitDuringSubmit(t *testing.T, opts Options, graceOver <-chan time.Time) (st *stubSession, waiting <-chan struct{}) {
	t.Helper()
	pid := make(chan int, 1)
	recorded, exited := exitsRecorded()
	asked := make(chan struct{}, 1)
	opts.exitRecorded = recorded
	opts.after = func(d time.Duration) <-chan time.Time {
		if d != exitWriteGrace {
			return time.After(d)
		}
		asked <- struct{}{}
		return graceOver
	}
	opts.submitWrite = func() error {
		if err := killGroup(<-pid, syscall.SIGKILL); err != nil {
			t.Error(err)
		}
		if graceOver != nil {
			<-exited // the write stays stuck until the exit is recorded without it
			return nil
		}
		select {
		case <-asked:
		case <-exited:
		}
		return nil
	}
	st = newStub(t, opts, "agy", rawEchoAgent)
	st.sess.database = "/work/watchtower.db"
	pid <- st.info.Pid
	return st, asked
}

// untilExit reads the pane's delivery events up to its Exit.
func (st *stubSession) untilExit() (kinds []string) {
	st.t.Helper()
	for {
		ft, p := st.desktop.read()
		if ft == Exit {
			return kinds
		}
		if ft != DeliveryEvent {
			continue
		}
		var e DeliveryEventMsg
		if err := json.Unmarshal(p, &e); err != nil {
			st.t.Fatal(err)
		}
		kinds = append(kinds, e.Kind)
	}
}

// A run that ends right as a line's Return is written: the pane hears that it
// was sent before it hears of the exit, or it would read the line as not sent
// and offer to send it again.
func TestProj12_ExitNeverOvertakesTheSubmittedEvent(t *testing.T) {
	t.Run("held Return", func(t *testing.T) {
		g := newFakeToolGate()
		done := make(chan string, 4)
		st, _ := exitDuringSubmit(t, Options{ToolGate: g, holdEvery: time.Millisecond, lastLook: time.Minute,
			holdEnded: func(why string) { done <- why }}, nil)
		wantOutcome(t, st.deliver(st.hub(), st.req("answer"), toolOpenCheck), OutcomeTyped, TypedToolOpen)
		g.answer(gateLook{canSubmit: true})
		g.answer(gateLook{canSubmit: true})
		wantHoldEnd(t, done, EventSubmitted)
		if kinds := st.untilExit(); len(kinds) == 0 || kinds[len(kinds)-1] != EventSubmitted {
			t.Fatalf("events before the Exit = %v, want the submitted one last", kinds)
		}
	})
	t.Run("first Return", func(t *testing.T) {
		st, _ := exitDuringSubmit(t, Options{}, nil)
		wantOutcome(t, st.deliver(st.hub(), st.req("answer"), okCheck), OutcomeSubmitted, "")
		if kinds := st.untilExit(); len(kinds) == 0 || kinds[len(kinds)-1] != EventSubmitted {
			t.Fatalf("events before the Exit = %v, want the submitted one last", kinds)
		}
	})
}

// A write that never returns does not keep the exit from the pane.
func TestExitIsToldPastAStuckWrite(t *testing.T) {
	over := make(chan time.Time)
	close(over)
	st, waiting := exitDuringSubmit(t, Options{}, over)
	cl := st.hub()
	delivered := make(chan struct{})
	go func() {
		defer close(delivered)
		_, _ = cl.Deliver(ctxT(t), st.req("answer"), okCheck)
	}()
	st.untilExit()
	select {
	case <-waiting:
	default:
		t.Error("the exit did not wait for the write at all")
	}
	<-delivered
}
