package sessionhost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"
)

// gateLook is one answer of a fakeToolGate.
type gateLook struct {
	canSubmit, toolOpen bool
	err                 error
}

// fakeToolGate answers each look the host takes with what the test hands it,
// so no test waits on a clock.
type fakeToolGate struct {
	asked chan bool // idleOnly of a look
	looks chan gateLook
	ended chan int64
}

func newFakeToolGate() *fakeToolGate {
	return &fakeToolGate{asked: make(chan bool), looks: make(chan gateLook), ended: make(chan int64, 4)}
}

func (g *fakeToolGate) Look(ctx context.Context, _ string, _ int64, _, _ time.Time, idleOnly bool) (bool, bool, error) {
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
	st := newStub(t, Options{ToolGate: g, holdEvery: time.Millisecond, holdEnded: func(why string) { done <- why }}, "agy", rawEchoAgent)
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
	wantHoldEnd(t, done, EventSubmitted)
	wantBytes(t, st.written(), []byte{0x0D}, "no call open")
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
	if row := <-g.ended; row != 7 {
		t.Fatalf("ended row %d, want 7", row)
	}
	<-exited
}
