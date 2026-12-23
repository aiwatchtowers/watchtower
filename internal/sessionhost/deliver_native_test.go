package sessionhost

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/sessionagent"
)

// nativeScript is rawEchoAgent that also prints its run token, so a test
// can register the run's address the way its hook does.
const nativeScript = `stty raw -echo; printf '\033[?2004h'; printf 'ready<%s>' "$WATCHTOWER_RUN_TOKEN"; exec cat`

// fakeRoute is a run's own channel: it records each line and answers what
// the test set.
type fakeRoute struct {
	kind string

	mu        sync.Mutex
	lines     []string
	to        []string                                            // the conversation of each line's address
	send      func(ctx context.Context, text string) nativeResult // nil: nativeSent
	late      bool                                                // LateConfirmed's next answer
	lateAsked int
}

func (r *fakeRoute) Send(ctx context.Context, to RegisterRouteMsg, text string) (nativeResult, string) {
	r.mu.Lock()
	r.lines = append(r.lines, text)
	r.to = append(r.to, to.Conversation)
	f := r.send
	r.mu.Unlock()
	if f == nil {
		return nativeSent, ""
	}
	if res := f(ctx, text); res != nativeNotSent {
		return res, ""
	}
	return nativeNotSent, whyDialRefused
}

func (r *fakeRoute) LateConfirmed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lateAsked++
	late := r.late
	r.late = false
	return late
}

func (r *fakeRoute) answer(f func(ctx context.Context, text string) nativeResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.send = f
}

func (r *fakeRoute) answerAll(res nativeResult) {
	r.answer(func(context.Context, string) nativeResult { return res })
}

func (r *fakeRoute) setLate() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.late = true
}

func (r *fakeRoute) sent() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.lines)
}

func (r *fakeRoute) conversations() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.to)
}

func (r *fakeRoute) asked() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lateAsked
}

// routeLog is Options.newRoute: one fakeRoute per run that has a route kind.
type routeLog struct {
	mu     sync.Mutex
	routes []*fakeRoute
}

func (l *routeLog) make(kind string, _ func() (RegisterRouteMsg, bool), _ <-chan struct{}) lineRoute {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := &fakeRoute{kind: kind}
	l.routes = append(l.routes, r)
	return r
}

func (l *routeLog) all() []*fakeRoute {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.routes)
}

// fakeClock is Options.Now: time moves only when a test moves it.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// fakeTimer is one Options.after call; it fires only when the test fires it.
type fakeTimer struct {
	d  time.Duration
	ch chan time.Time
}

func (f fakeTimer) fire() { f.ch <- time.Time{} }

// timerLog is Options.after: each wait the host starts arrives on asked.
type timerLog struct{ asked chan fakeTimer }

func (l *timerLog) after(d time.Duration) <-chan time.Time {
	tm := fakeTimer{d: d, ch: make(chan time.Time, 1)}
	select {
	case l.asked <- tm:
	default:
		panic("timerLog: more waits than the test reads")
	}
	return tm.ch
}

// next is the host's next wait; it must be of d.
func (l *timerLog) next(t *testing.T, d time.Duration) fakeTimer {
	t.Helper()
	tm := <-l.asked
	if tm.d != d {
		t.Fatalf("the host waits %s, want %s", tm.d, d)
	}
	return tm
}

// drain forgets the waits started so far (re-checks answered at once).
func (l *timerLog) drain() {
	for {
		select {
		case <-l.asked:
		default:
			return
		}
	}
}

// nativeHost is a stub run of an agent with an own channel, registered for
// conversation.
type nativeHost struct {
	*stubSession
	routes       *routeLog
	clock        *fakeClock
	timers       *timerLog
	token        string
	addr         RegisterRouteMsg
	conversation string
}

func newNative(t *testing.T, agent string) *nativeHost {
	t.Helper()
	h := &nativeHost{
		routes: &routeLog{},
		clock:  &fakeClock{now: time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)},
		timers: &timerLog{asked: make(chan fakeTimer, 64)},
	}
	opts := Options{newRoute: h.routes.make, Now: h.clock.Now, after: h.timers.after}
	h.stubSession = newStub(t, opts, agent, nativeScript)
	h.started()
	return h
}

// started reads the new run's token and moves the PTY reader past it.
func (h *nativeHost) started() {
	h.t.Helper()
	r := h.waitRing(">")
	m := runTokenShape.FindSubmatchIndex(r)
	if m == nil {
		h.t.Fatal("the child's environment holds no run token")
	}
	h.token = string(r[m[2]:m[3]])
	h.from = m[1]
}

// register stores the run's address as its hook would.
func (h *nativeHost) register(conversation string) {
	h.t.Helper()
	m := claudeAddress(h.token, "a")
	if h.sess.agent == "codex" {
		m = RegisterRouteMsg{RunToken: h.token, Kind: sessionagent.RouteCodexAppServer, Socket: "/tmp/acme/c.sock"}
	}
	m.Conversation = conversation
	if err := h.hub().RegisterRoute(ctxT(h.t), m); err != nil {
		h.t.Fatal(err)
	}
	h.addr, h.conversation = m, conversation
}

func (h *nativeHost) route() *fakeRoute {
	h.t.Helper()
	rs := h.routes.all()
	if len(rs) == 0 {
		h.t.Fatal("the run has no route")
	}
	return rs[len(rs)-1]
}

func (h *nativeHost) nreq(text string) DeliverReq {
	r := h.req(text)
	r.AllowNative, r.Conversation = true, h.conversation
	return r
}

// relaunchNative starts the row's next run and registers it.
func (h *nativeHost) relaunchNative() {
	h.t.Helper()
	_ = syscall.Kill(-h.info.Pid, syscall.SIGKILL)
	<-h.exited
	ctl := dial(h.t, h.path)
	ctl.send(Forget, AttachReq{Row: h.info.Row, Run: h.info.Run})
	ctl.expect(Forgot)
	next := launchStub(h.t, h.srv, h.path, h.info.Row, h.sess.agent, nativeScript)
	next.pauses, next.exited = h.pauses, h.exited
	h.stubSession = next
	h.started()
	h.register("conversation-next")
}

func wantLines(t *testing.T, r *fakeRoute, want ...string) {
	t.Helper()
	if got := r.sent(); !slices.Equal(got, want) {
		t.Fatalf("lines on the route = %q, want %q", got, want)
	}
}

// countingCheck answers every re-check fresh and allowed, and counts them.
type countingCheck struct {
	mu sync.Mutex
	n  int
}

func (c *countingCheck) check(context.Context) DeliverCheckReplyMsg {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	return DeliverCheckReplyMsg{Fresh: true, CanSubmit: true}
}

func (c *countingCheck) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// --- Step 1: order and the owner's draft ---

// P7: the own channel leaves the owner's draft where it is: not one byte on
// the PTY, a phone line (HoldIfPromptText) included.
func TestNativeDeliverLeavesTheDraft(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	h.desktop.typeChunks([]byte("half a thought"))
	wantBytes(t, h.written(), []byte("half a thought"), "the draft")
	cl := h.hub()

	wantOutcome(t, h.deliver(cl, h.nreq("from the hub"), nil), OutcomeSubmitted, "")
	phone := h.nreq("from the phone")
	phone.HoldIfPromptText = true
	wantOutcome(t, h.deliver(cl, phone, nil), OutcomeSubmitted, "")

	wantBytes(t, h.written(), nil, "after both lines")
	wantLines(t, h.route(), "from the hub", "from the phone")
}

// The route is given PasteText's cleaned text, without the paste brackets.
func TestNativeGetsTheCleanedText(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	wantOutcome(t, h.deliver(h.hub(), h.nreq("one\r\ntwo\x1b[31m"), nil), OutcomeSubmitted, "")
	wantLines(t, h.route(), PasteText("one\r\ntwo\x1b[31m", false, false))
	wantBytes(t, h.written(), nil, "the PTY")
}

// P8: a permission dialog holds the line before the route is called, both
// the one the pane reported and the one the re-check names. A dialog that
// comes up during the re-check is seen by the last look before Send.
func TestProj12_NativeHoldsAtAPermissionDialog(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	cl := h.hub()

	h.hint(true)
	wantOutcome(t, h.deliver(cl, h.nreq("answer"), noCheck(t)), OutcomeHeld, HeldDialog)
	h.hint(false)
	answers := func(context.Context) DeliverCheckReplyMsg {
		return DeliverCheckReplyMsg{Fresh: true, CanSubmit: true, AnswersDialog: true}
	}
	wantOutcome(t, h.deliver(cl, h.nreq("answer"), answers), OutcomeHeld, HeldDialog)
	// The pane reports the dialog while the re-check is out.
	during := func(context.Context) DeliverCheckReplyMsg {
		h.hint(true)
		return okCheck(context.Background())
	}
	wantOutcome(t, h.deliver(cl, h.nreq("answer"), during), OutcomeHeld, HeldDialog)

	wantLines(t, h.route())
	wantBytes(t, h.written(), nil, "the PTY")
}

// P24: a line that must not be submitted is pasted as today, without its
// Return, and never goes to the route.
func TestNativeNeedsSubmitIf(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	r := h.nreq("hand-off")
	r.SubmitIf = false
	wantOutcome(t, h.deliver(h.hub(), r, noCheck(t)), OutcomeTyped, TypedNoSubmit)
	wantBytes(t, h.written(), paste("hand-off"), "pasted, no Return")
	wantLines(t, h.route())
}

// P24: a re-check that refuses, or does not come, holds the line: nothing
// on the route or the PTY. Silence ends at CheckTimeout (5 s).
func TestNativeRecheckRefusedOrSilentWritesNothing(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	cl := h.hub()

	stale := func(context.Context) DeliverCheckReplyMsg { return DeliverCheckReplyMsg{CanSubmit: true} }
	wantOutcome(t, h.deliver(cl, h.nreq("a"), stale), OutcomeHeld, TypedCheckFailed)
	refused := func(context.Context) DeliverCheckReplyMsg { return DeliverCheckReplyMsg{Fresh: true} }
	wantOutcome(t, h.deliver(cl, h.nreq("b"), refused), OutcomeHeld, TypedCannotSubmit)
	h.timers.drain()

	raw := dial(t, h.path)
	r := h.nreq("c")
	r.ID = "silent"
	raw.send(Deliver, r)
	raw.expect(DeliverCheck)
	h.timers.next(t, CheckTimeout).fire()
	var out DeliveredMsg
	if err := json.Unmarshal(raw.expect(Delivered), &out); err != nil {
		t.Fatal(err)
	}
	wantOutcome(t, out, OutcomeHeld, TypedCheckFailed)

	wantLines(t, h.route())
	wantBytes(t, h.written(), nil, "the PTY")
}

// Step 1: a line for another run is no_session before anything; a run that
// ends during the re-check is no_session too, and the route is not called.
func TestNativeWrongRunIsNoSession(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	cl := h.hub()

	r := h.nreq("answer")
	r.Run = "r9"
	wantOutcome(t, h.deliver(cl, r, noCheck(t)), OutcomeNoSession, "")
	first := h.route()
	during := func(context.Context) DeliverCheckReplyMsg {
		h.relaunch("claude")
		return okCheck(context.Background())
	}
	wantOutcome(t, h.deliver(cl, h.nreq("answer"), during), OutcomeNoSession, "")
	wantLines(t, first)
}

// A /clear re-registers the run for another conversation while the re-check
// is out: the screen is not the one checked, so the line is held, nothing on
// the route or the PTY. The same conversation registered again still sends.
func TestNativeReRegistrationDuringTheRecheckHolds(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	cl := h.hub()

	cleared := func(context.Context) DeliverCheckReplyMsg {
		h.register("conversation-b")
		return okCheck(context.Background())
	}
	wantOutcome(t, h.deliver(cl, h.nreq("for a"), cleared), OutcomeHeld, TypedCheckFailed)
	wantLines(t, h.route())
	wantBytes(t, h.written(), nil, "the PTY")

	again := func(context.Context) DeliverCheckReplyMsg {
		h.register("conversation-b")
		return okCheck(context.Background())
	}
	wantOutcome(t, h.deliver(cl, h.nreq("for b"), again), OutcomeSubmitted, "")
	wantLines(t, h.route(), "for b")
}

// A /clear that registers another conversation after the last look and
// before the write does not move the line: Send writes to the address that
// was checked.
func TestNativeWriteGoesToTheCheckedAddress(t *testing.T) {
	h := newNative(t, "codex")
	h.register("thread-a")
	h.route().answer(func(context.Context, string) nativeResult {
		h.register("thread-b") // lands after stillFor, before the write
		return nativeSent
	})
	wantOutcome(t, h.deliver(h.hub(), h.nreq("for a"), nil), OutcomeSubmitted, "")
	if got := h.route().conversations(); !slices.Equal(got, []string{"thread-a"}) {
		t.Fatalf("the line went to %q, want thread-a", got)
	}
	if a, _ := h.sess.routeAddress(); a.Conversation != "thread-b" {
		t.Fatalf("registered %q, want thread-b", a.Conversation)
	}
}

// The real Codex route: a /clear registers thread-b once the route has
// dialled (after the last look) and before turn/start is written; the turn
// still goes to thread-a, the conversation that was checked.
func TestNativeCodexWritesTheCheckedThread(t *testing.T) {
	var h *nativeHost
	// The /clear's registration, made on the peer's goroutine: no Fatal
	// there, and a client and an address set up on the test's.
	var reg *Client
	var threadB RegisterRouteMsg
	f := newCodex(t, func(p *codexPeer) {
		p.read() // initialize: Send is past every look
		if err := reg.RegisterRoute(context.Background(), threadB); err != nil {
			t.Errorf("register thread-b: %v", err)
		}
		p.send(codexInitOK)
		p.read() // initialized
		p.read() // turn/start
		p.send(codexTurnOK)
	})
	h = &nativeHost{
		routes: &routeLog{},
		clock:  &fakeClock{now: time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)},
		timers: &timerLog{asked: make(chan fakeTimer, 64)},
	}
	realRoute := func(string, func() (RegisterRouteMsg, bool), <-chan struct{}) lineRoute { return f.route }
	h.stubSession = newStub(t, Options{newRoute: realRoute, Now: h.clock.Now, after: h.timers.after}, "codex", nativeScript)
	h.started()
	h.register("thread-a")
	reg = h.hub()
	threadB = RegisterRouteMsg{RunToken: h.token, Kind: sessionagent.RouteCodexAppServer, Socket: "/tmp/acme/c.sock", Conversation: "thread-b"}

	wantOutcome(t, h.deliver(h.hub(), h.nreq("for a"), nil), OutcomeSubmitted, "")
	// Ending the client's side ends the peer's reading too, so the wait for
	// it is bounded even if the route kept its connection open.
	_ = f.conn.Close()
	<-f.peer.gone
	if got := f.peer.methods(); got != "initialize initialized turn/start" {
		t.Fatalf("client sent %q", got)
	}
	params, _ := f.peer.got[2]["params"].(map[string]any)
	if got := params["threadId"]; got != "thread-a" {
		t.Fatalf("turn/start threadId = %v, want thread-a", got)
	}
	if a, _ := h.sess.routeAddress(); a.Conversation != "thread-b" {
		t.Fatalf("registered %q, want thread-b", a.Conversation)
	}
	wantBytes(t, h.written(), nil, "the PTY")
}

// A registration flip A -> B -> A: the address chosen for A's line is
// refused unless it is A's, even when the live registration is A again.
func TestStillForRefusesAnotherConversationsAddress(t *testing.T) {
	a := RegisterRouteMsg{Socket: "/tmp/acme/c.sock", Conversation: "thread-a"}
	b := a
	b.Conversation = "thread-b"
	s := &session{}
	s.native.addr = &a
	if out, ok := s.stillFor(b, "thread-a"); ok || out.Outcome != OutcomeHeld || out.Reason != TypedCheckFailed {
		t.Fatalf("stillFor(B's address) = %+v, %v, want held/check_failed", out, ok)
	}
	if _, ok := s.stillFor(a, "thread-a"); !ok {
		t.Fatal("stillFor(A's address) refused")
	}
}

// A flip that starts right after A's address was chosen (B registers) and
// ends during the re-check (A again): the line goes to A, whose address was
// read in the same look as the check of its conversation. An address read
// in a second look would be B's, which shares A's socket, and the line
// would go to thread-b.
func TestNativeFlipBackDuringTheRecheckSendsToTheChecked(t *testing.T) {
	h := &nativeHost{
		routes: &routeLog{},
		clock:  &fakeClock{now: time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)},
		timers: &timerLog{asked: make(chan fakeTimer, 64)},
	}
	// chose runs on the host's delivery goroutine: no Fatal there, and a
	// client and an address set up on the test's.
	var reg *Client
	var threadB RegisterRouteMsg
	var flips atomic.Int32
	chose := func() {
		flips.Add(1)
		if err := reg.RegisterRoute(context.Background(), threadB); err != nil {
			t.Errorf("register thread-b: %v", err)
		}
	}
	h.stubSession = newStub(t, Options{newRoute: h.routes.make, Now: h.clock.Now, after: h.timers.after, chose: chose}, "codex", nativeScript)
	h.started()
	h.register("thread-a")
	reg = h.hub()
	threadB = h.addr
	threadB.Conversation = "thread-b"
	back := func(context.Context) DeliverCheckReplyMsg {
		h.register("thread-a")
		return okCheck(context.Background())
	}
	wantOutcome(t, h.deliver(h.hub(), h.nreq("for a"), back), OutcomeSubmitted, "")
	if n := flips.Load(); n != 1 {
		t.Fatalf("the address was chosen %d times, want 1", n)
	}
	if got := h.route().conversations(); !slices.Equal(got, []string{"thread-a"}) {
		t.Fatalf("the line went to %q, want thread-a", got)
	}
}

// A run reaped between current() and the last look is no_session, not a
// hold that would be tried again (the address is gone with the run).
func TestStillForEndedRunIsNoSession(t *testing.T) {
	for _, s := range []*session{{exited: true}, {reaped: true}} {
		out, ok := s.stillFor(RegisterRouteMsg{Socket: "/tmp/acme/c.sock"}, "thread-a")
		if ok || out.Outcome != OutcomeNoSession {
			t.Fatalf("stillFor = %+v, %v, want no_session", out, ok)
		}
	}
}

// A refusal from a run that ended during the send is no_session, also past
// nativePasteBy: a stopped run is not held to be tried again.
func TestNativeNotSentFromAnEndedRunIsNoSession(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	h.route().answer(func(ctx context.Context, _ string) nativeResult {
		_ = syscall.Kill(-h.info.Pid, syscall.SIGKILL)
		<-ctx.Done() // the run's end
		h.clock.advance(nativePasteBy + time.Millisecond)
		return nativeNotSent
	})
	wantOutcome(t, h.deliver(h.hub(), h.nreq("late"), nil), OutcomeNoSession, "")
	<-h.exited
	wantLines(t, h.route(), "late")
}

// The agent exits after the line went out: the run's end stops the wait for
// the confirmation, the answer is unknown and nothing is pasted.
func TestNativeAgentExitAfterWriteIsUnknown(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	h.route().answer(func(ctx context.Context, _ string) nativeResult {
		_ = syscall.Kill(-h.info.Pid, syscall.SIGKILL)
		<-ctx.Done() // the run's end, nothing else, ends it
		return nativeUnknown
	})
	wantOutcome(t, h.deliver(h.hub(), h.nreq("answer"), nil), DeliverUnknown, "")
	<-h.exited
	wantLines(t, h.route(), "answer")
}

// runDone closes once the run is reaped (it ends a kept Codex connection).
func TestNativeRunDoneClosesWhenTheRunEnds(t *testing.T) {
	h := newNative(t, "codex")
	done := h.sess.native.runDone
	select {
	case <-done:
		t.Fatal("runDone is closed while the run is up")
	default:
	}
	_ = syscall.Kill(-h.info.Pid, syscall.SIGKILL)
	<-h.exited // recorded after the reap
	select {
	case <-done:
	default:
		t.Fatal("runDone is open after the run was reaped")
	}
}

// Without a usable channel the line takes the paste with every rule it has
// today: a run without an address, a line of another conversation (R9) or
// of none, and a shell, which has no route at all.
func TestNativeWithoutARoutePastes(t *testing.T) {
	h := newNative(t, "claude")
	cl := h.hub()
	wantOutcome(t, h.deliver(cl, h.nreq("no address"), nil), OutcomeSubmitted, "")
	wantBytes(t, h.written(), cat(paste("no address"), []byte{0x0D}), "pasted and submitted")

	h.register("conversation-a")
	for _, conv := range []string{"conversation-b", ""} {
		r := h.nreq("other conversation")
		r.Conversation = conv
		wantOutcome(t, h.deliver(cl, r, nil), OutcomeSubmitted, "")
		wantBytes(t, h.written(), cat(paste("other conversation"), []byte{0x0D}), "conversation "+conv)
	}

	// A draft holds a phone line as today.
	h.desktop.typeChunks([]byte("draft"))
	wantBytes(t, h.written(), []byte("draft"), "the draft")
	phone := h.nreq("from the phone")
	phone.Conversation, phone.HoldIfPromptText = "conversation-b", true
	wantOutcome(t, h.deliver(cl, phone, noCheck(t)), OutcomeHeld, HeldPromptHasText)
	wantBytes(t, h.written(), nil, "over the draft")
	wantLines(t, h.route())

	shell := launchStub(t, h.srv, h.path, 2, "", rawEchoAgent)
	if shell.sess.native.route != nil {
		t.Fatal("a shell has a route")
	}
	r := shell.req("to the shell")
	r.AllowNative, r.Conversation = true, "conversation-a"
	wantOutcome(t, shell.deliver(cl, r, nil), OutcomeSubmitted, "")
	wantBytes(t, shell.written(), cat(paste("to the shell"), []byte{0x0D}), "the shell")
	if n := len(h.routes.all()); n != 1 {
		t.Fatalf("%d routes made, want the claude run's alone", n)
	}
}

// --- Step 2: results and one line at a time ---

// P5, P10: an unconfirmed line is never pasted; the channel is off, so the
// next line pastes until the first one shows up.
func TestNativeUnknownIsNeverPasted(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	h.route().answerAll(nativeUnknown)
	cl := h.hub()
	wantOutcome(t, h.deliver(cl, h.nreq("first"), nil), DeliverUnknown, "")
	wantBytes(t, h.written(), nil, "after unknown")

	wantOutcome(t, h.deliver(cl, h.nreq("second"), nil), OutcomeSubmitted, "")
	wantBytes(t, h.written(), cat(paste("second"), []byte{0x0D}), "the next line")
	wantLines(t, h.route(), "first")
	if n := h.route().asked(); n != 1 {
		t.Fatalf("LateConfirmed asked %d times, want once", n)
	}
}

// A refusal pastes: the caller is asked again under the same delivery id,
// and the paste keeps its rules (a draft holds a phone line).
func TestNativeNotSentPastes(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	h.route().answerAll(nativeNotSent)
	cl := h.hub()

	var checks countingCheck
	wantOutcome(t, h.deliver(cl, h.nreq("refused"), checks.check), OutcomeSubmitted, "")
	if checks.count() != 2 {
		t.Fatalf("re-checks = %d, want the route's and the paste's", checks.count())
	}
	wantBytes(t, h.written(), cat(paste("refused"), []byte{0x0D}), "the paste")

	h.desktop.typeChunks([]byte("draft"))
	wantBytes(t, h.written(), []byte("draft"), "the draft")
	phone := h.nreq("from the phone")
	phone.HoldIfPromptText = true
	wantOutcome(t, h.deliver(cl, phone, nil), OutcomeHeld, HeldPromptHasText)
	wantBytes(t, h.written(), nil, "over the draft")
	wantLines(t, h.route(), "refused", "from the phone")
}

// C4: a dialog that comes up while the route refuses the line holds the
// paste that follows, also for a line that would paste beside a dialog
// (HoldIfPromptText false): not one byte goes into the dialog.
func TestProj12_NativeRefusalHoldsAtADialogRaisedDuringSend(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	entered, release := make(chan struct{}), make(chan struct{})
	h.route().answer(func(context.Context, string) nativeResult {
		close(entered)
		<-release
		return nativeNotSent
	})
	raw := dial(t, h.path)
	r := h.nreq("refused")
	r.ID = "dialog"
	if r.HoldIfPromptText {
		t.Fatal("the line must be one that pastes beside a dialog")
	}
	raw.send(Deliver, r)
	raw.expect(DeliverCheck)
	raw.send(DeliverCheckReply, DeliverCheckReplyMsg{ID: "dialog", Fresh: true, CanSubmit: true})
	<-entered
	h.hint(true) // the host has the dialog before the route answers
	close(release)
	var out DeliveredMsg
	if err := json.Unmarshal(raw.expect(Delivered), &out); err != nil {
		t.Fatal(err)
	}
	wantOutcome(t, out, OutcomeHeld, HeldDialog)
	wantBytes(t, h.written(), nil, "the dialog")
	wantLines(t, h.route(), "refused")
}

// A second reply to the route's re-check never answers the paste's.
func TestNativeNotSentPasteIgnoresAStaleReply(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	entered, release := make(chan struct{}), make(chan struct{})
	h.route().answer(func(context.Context, string) nativeResult {
		close(entered)
		<-release
		return nativeNotSent
	})
	raw := dial(t, h.path)
	r := h.nreq("refused")
	r.ID = "twice"
	raw.send(Deliver, r)
	raw.expect(DeliverCheck)
	raw.send(DeliverCheckReply, DeliverCheckReplyMsg{ID: "twice", Fresh: true, CanSubmit: true})
	<-entered
	raw.send(DeliverCheckReply, DeliverCheckReplyMsg{ID: "twice", Fresh: true, CanSubmit: true})
	raw.expectNoError() // the host has read the extra reply
	close(release)
	raw.expect(DeliverCheck) // the paste's
	raw.send(DeliverCheckReply, DeliverCheckReplyMsg{ID: "twice", Fresh: true})
	var out DeliveredMsg
	if err := json.Unmarshal(raw.expect(Delivered), &out); err != nil {
		t.Fatal(err)
	}
	wantOutcome(t, out, OutcomeTyped, TypedCannotSubmit)
	wantBytes(t, h.written(), paste("refused"), "pasted, no Return")
}

// P22: a refusal later than 10 s after the request is held (the paste's own
// waits would run past the app's limit) and switches the channel off, so the
// next try pastes; a refusal at 9 s pastes, done within 20 s.
func TestNativeSlowRefusal(t *testing.T) {
	if nativePasteBy+MaxSettle+CheckTimeout > 20*time.Second {
		t.Fatal("a paste after a refusal at nativePasteBy can end past 20 s")
	}
	h := newNative(t, "claude")
	h.register("conversation-a")
	cl := h.hub()

	h.route().answer(func(context.Context, string) nativeResult {
		h.clock.advance(nativePasteBy + time.Millisecond)
		return nativeNotSent
	})
	wantOutcome(t, h.deliver(cl, h.nreq("slow"), nil), OutcomeHeld, HeldNativeSlow)
	wantBytes(t, h.written(), nil, "after a slow refusal")
	wantOutcome(t, h.deliver(cl, h.nreq("slow"), nil), OutcomeSubmitted, "")
	wantBytes(t, h.written(), cat(paste("slow"), []byte{0x0D}), "the next try")
	wantLines(t, h.route(), "slow")

	h2 := newNative(t, "claude")
	h2.register("conversation-a")
	h2.route().answer(func(context.Context, string) nativeResult {
		h2.clock.advance(9 * time.Second)
		return nativeNotSent
	})
	start := h2.clock.Now()
	wantOutcome(t, h2.deliver(h2.hub(), h2.nreq("in time"), nil), OutcomeSubmitted, "")
	wantBytes(t, h2.written(), cat(paste("in time"), []byte{0x0D}), "pasted at 9 s")
	if took := h2.clock.Now().Sub(start); took > 20*time.Second {
		t.Fatalf("done after %s", took)
	}
}

// P9: one line at a time on the channel: a second line waits at most 5 s
// and is held native_busy, while a paste and the owner's keys pass at once
// (no PTY lock is held during the send).
func TestNativeOneAtATime(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	entered, release := make(chan struct{}), make(chan struct{})
	h.route().answer(func(context.Context, string) nativeResult {
		entered <- struct{}{}
		<-release
		return nativeSent
	})
	first := make(chan DeliveredMsg, 1)
	firstCl := h.hub()
	go func() {
		out, err := firstCl.Deliver(ctxT(t), h.nreq("first"), okCheck)
		if err != nil {
			t.Error(err)
		}
		first <- out
	}()
	<-entered
	h.timers.drain() // the first line's re-check

	second := make(chan DeliveredMsg, 1)
	secondCl := h.hub()
	go func() {
		out, err := secondCl.Deliver(ctxT(t), h.nreq("second"), noCheck(t))
		if err != nil {
			t.Error(err)
		}
		second <- out
	}()
	h.timers.next(t, nativeTurnWait).fire()
	wantOutcome(t, <-second, OutcomeHeld, HeldNativeBusy)

	wantOutcome(t, h.deliver(h.hub(), h.req("pasted"), nil), OutcomeSubmitted, "")
	h.desktop.typeChunks([]byte("k"))
	wantBytes(t, h.written(), cat(paste("pasted"), []byte{0x0D}, []byte("k")), "beside a line on the channel")

	close(release)
	wantOutcome(t, <-first, OutcomeSubmitted, "")
	wantLines(t, h.route(), "first")
}

// P22: the longest way, 5 s for the turn, 5 s for the re-check and the
// confirmation at 14 s, still ends submitted; HostLongestNative is that
// way's bound and sits below the app's limit (testdata/native_limits.json).
func TestNativeLongestWaysEndInTime(t *testing.T) {
	if nativeTurnWait != 5*time.Second || CheckTimeout != 5*time.Second || claudeSendLimit != 15*time.Second {
		t.Fatal("the waits changed: check the limits file and the app's timeout")
	}
	if codexAnswerLimit > claudeSendLimit {
		t.Fatal("codex's answer limit is past claude's")
	}
	if HostLongestNative != 25*time.Second {
		t.Fatalf("HostLongestNative = %s", HostLongestNative)
	}
	raw, err := os.ReadFile(filepath.Join("testdata", "native_limits.json"))
	if err != nil {
		t.Fatal(err)
	}
	var limits struct {
		HostLongestMs int64 `json:"host_longest_ms"`
		AppTimeoutMs  int64 `json:"app_timeout_ms"`
	}
	if err := json.Unmarshal(raw, &limits); err != nil {
		t.Fatal(err)
	}
	if limits.HostLongestMs != HostLongestNative.Milliseconds() || limits.AppTimeoutMs <= limits.HostLongestMs {
		t.Fatalf("native_limits.json = %+v, want host %d below the app's", limits, HostLongestNative.Milliseconds())
	}

	h := newNative(t, "claude")
	h.register("conversation-a")
	entered, release := make(chan struct{}), make(chan struct{})
	h.route().answer(func(_ context.Context, text string) nativeResult {
		if text == "first" {
			entered <- struct{}{}
			<-release
			return nativeSent
		}
		h.clock.advance(claudeSendLimit - time.Second)
		return nativeSent
	})
	first := make(chan DeliveredMsg, 1)
	firstCl := h.hub()
	go func() {
		out, _ := firstCl.Deliver(ctxT(t), h.nreq("first"), okCheck)
		first <- out
	}()
	<-entered
	h.timers.drain()

	start := h.clock.Now()
	second := make(chan DeliveredMsg, 1)
	secondCl := h.hub()
	slowCheck := func(context.Context) DeliverCheckReplyMsg {
		h.clock.advance(CheckTimeout - time.Millisecond)
		return okCheck(context.Background())
	}
	go func() {
		out, _ := secondCl.Deliver(ctxT(t), h.nreq("second"), slowCheck)
		second <- out
	}()
	h.timers.next(t, nativeTurnWait) // not fired: the turn frees just before
	h.clock.advance(nativeTurnWait - time.Millisecond)
	close(release)
	wantOutcome(t, <-first, OutcomeSubmitted, "")
	wantOutcome(t, <-second, OutcomeSubmitted, "")
	if took := h.clock.Now().Sub(start); took > HostLongestNative {
		t.Fatalf("the longest way took %s, past %s", took, HostLongestNative)
	}
	wantLines(t, h.route(), "first", "second")
	wantBytes(t, h.written(), nil, "the PTY")
}

// --- Step 3: the channel comes back only by a late confirmation ---

// lineUnknown sends one line that ends unknown and checks it reached the
// route once.
func (h *nativeHost) lineUnknown() {
	h.t.Helper()
	h.route().answerAll(nativeUnknown)
	wantOutcome(h.t, h.deliver(h.hub(), h.nreq("first"), nil), DeliverUnknown, "")
	h.route().answer(nil)
}

// P10: a new registration (a /clear) does not turn a switched-off channel
// back on.
func TestReRegistrationKeepsASwitchedOffRouteOff(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	h.lineUnknown()
	h.register("conversation-b")
	wantOutcome(t, h.deliver(h.hub(), h.nreq("second"), nil), OutcomeSubmitted, "")
	wantBytes(t, h.written(), cat(paste("second"), []byte{0x0D}), "pasted")
	wantLines(t, h.route(), "first")
}

// lateTurnsOn: once the route confirms the unknown line late, the next line
// takes the channel again; the first line went once.
func lateTurnsOn(t *testing.T, agent string) {
	h := newNative(t, agent)
	h.register("conversation-a")
	if h.route().kind != sessionagent.CapsOf(agent).NativeRoute {
		t.Fatalf("route kind %q for %s", h.route().kind, agent)
	}
	h.lineUnknown()
	cl := h.hub()
	wantOutcome(t, h.deliver(cl, h.nreq("second"), nil), OutcomeSubmitted, "")
	wantBytes(t, h.written(), cat(paste("second"), []byte{0x0D}), "pasted while unconfirmed")

	h.route().setLate()
	wantOutcome(t, h.deliver(cl, h.nreq("third"), nil), OutcomeSubmitted, "")
	wantBytes(t, h.written(), nil, "the channel is back")
	wantLines(t, h.route(), "first", "third")
	if n := h.route().asked(); n != 2 {
		t.Fatalf("LateConfirmed asked %d times, want 2", n)
	}
}

func TestLateClaudeRecordTurnsTheRouteOn(t *testing.T) { lateTurnsOn(t, "claude") }

func TestLateCodexAnswerTurnsTheRouteOn(t *testing.T) { lateTurnsOn(t, "codex") }

// A broken Codex connection never confirms: every later line of the run
// pastes, and the route is asked each time, never sent to.
func TestBrokenCodexConnectionLeavesTheRouteOff(t *testing.T) {
	h := newNative(t, "codex")
	h.register("thread-a")
	h.lineUnknown()
	cl := h.hub()
	for _, line := range []string{"second", "third"} {
		wantOutcome(t, h.deliver(cl, h.nreq(line), nil), OutcomeSubmitted, "")
		wantBytes(t, h.written(), cat(paste(line), []byte{0x0D}), line)
	}
	wantLines(t, h.route(), "first")
	if n := h.route().asked(); n != 2 {
		t.Fatalf("LateConfirmed asked %d times, want 2", n)
	}
}

// A slow refusal is not undone by a late answer; the next run has its own
// channel again.
func TestSlowRefusalLastsUntilRestart(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	h.route().answer(func(context.Context, string) nativeResult {
		h.clock.advance(nativePasteBy + time.Millisecond)
		return nativeNotSent
	})
	cl := h.hub()
	wantOutcome(t, h.deliver(cl, h.nreq("first"), nil), OutcomeHeld, HeldNativeSlow)
	h.route().answer(nil)
	h.route().setLate()
	wantOutcome(t, h.deliver(cl, h.nreq("second"), nil), OutcomeSubmitted, "")
	wantBytes(t, h.written(), cat(paste("second"), []byte{0x0D}), "pasted after a slow refusal")
	wantLines(t, h.route(), "first")
	if n := h.route().asked(); n != 0 {
		t.Fatalf("LateConfirmed asked %d times for a slow refusal", n)
	}

	old := h.route()
	h.relaunchNative()
	if h.route() == old {
		t.Fatal("the next run kept the old route")
	}
	wantOutcome(t, h.deliver(cl, h.nreq("next run"), nil), OutcomeSubmitted, "")
	wantBytes(t, h.written(), nil, "the next run's channel")
	wantLines(t, h.route(), "next run")
	wantLines(t, old, "first")
}

// --- Step 4: compatibility ---

// P11: against a host that does not announce native_line the request goes
// without allow_native, so the old host's paste is what the caller expects.
func TestClientDropsAllowNativeForAnOldHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clientEnd, hostEnd := net.Pipe()
		got := make(chan []byte, 1)
		go func() {
			defer func() { _ = hostEnd.Close() }()
			if _, _, err := ReadFrame(hostEnd); err != nil {
				return
			}
			hello := HelloMsg{Version: ProtocolVersion, Pid: 1, Features: []string{FeaturePromptState, FeatureRowGuard}}
			if WriteFrame(hostEnd, HelloOK, encode(hello)) != nil {
				return
			}
			_, p, err := ReadFrame(hostEnd)
			if err != nil {
				return
			}
			got <- p
			var r DeliverReq
			_ = json.Unmarshal(p, &r)
			_ = WriteFrame(hostEnd, Delivered, encode(DeliveredMsg{ID: r.ID, Outcome: OutcomeSubmitted}))
		}()
		cl, err := NewClient(t.Context(), clientEnd)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cl.Close() }()
		if cl.Supports(FeatureNativeLine) {
			t.Fatal("an old host supports native_line")
		}
		r := DeliverReq{Row: 1, Run: "r1", Launch: 1, Text: "answer", SubmitIf: true, AllowNative: true, Conversation: "conversation-a"}
		if _, err := cl.Deliver(t.Context(), r, okCheck); err != nil {
			t.Fatal(err)
		}
		if p := <-got; bytes.Contains(p, []byte("allow_native")) {
			t.Fatalf("request to an old host = %s", p)
		}
	})
}

// P11: a request without allow_native pastes, a registered route or not.
func TestRequestWithoutAllowNativePastes(t *testing.T) {
	h := newNative(t, "claude")
	h.register("conversation-a")
	r := h.req("old caller")
	r.Conversation = "conversation-a"
	wantOutcome(t, h.deliver(h.hub(), r, nil), OutcomeSubmitted, "")
	wantBytes(t, h.written(), cat(paste("old caller"), []byte{0x0D}), "pasted")
	wantLines(t, h.route())
}

func TestHostAnnouncesNativeLine(t *testing.T) {
	cl, err := Dial(ctxT(t), startServer(t, Options{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cl.Close() })
	if !cl.Supports(FeatureNativeLine) {
		t.Fatalf("features = %v, want %q", cl.Features(), FeatureNativeLine)
	}
}

// A host started on a relative socket hands its runs the absolute path:
// they call back from their own folder.
func TestRelativeSocketIsMadeAbsolute(t *testing.T) {
	dir := filepath.Dir(socketPath(t))
	t.Chdir(dir)
	l, err := Listen("h.sock")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv := NewServer(Options{})
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, l) }()
	t.Cleanup(func() { cancel(); <-done })
	c := dial(t, "h.sock") // Serve set the path before it accepted
	_ = c.nc.Close()
	srv.mu.Lock()
	got := srv.socket
	srv.mu.Unlock()
	want, err := filepath.Abs("h.sock")
	if err != nil {
		t.Fatal(err)
	}
	if got != want || !strings.HasPrefix(got, "/") {
		t.Fatalf("socket = %q, want %q", got, want)
	}
}

// The host's native log lines carry a reason code for a refusal and never
// the run token or the channel's secret.
func TestNativeLogsCarryAReasonAndNoToken(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	h := &nativeHost{
		routes: &routeLog{},
		clock:  &fakeClock{now: time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)},
		timers: &timerLog{asked: make(chan fakeTimer, 64)},
	}
	logf := func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, fmt.Sprintf(f, a...))
	}
	h.stubSession = newStub(t, Options{newRoute: h.routes.make, Now: h.clock.Now, after: h.timers.after, Logf: logf}, "claude", nativeScript)
	h.started()
	h.register("conversation-a")
	cl := h.hub()

	h.route().answerAll(nativeNotSent)
	wantOutcome(t, h.deliver(cl, h.nreq("refused"), nil), OutcomeSubmitted, "")
	h.route().answer(func(context.Context, string) nativeResult {
		h.clock.advance(nativePasteBy + time.Millisecond)
		return nativeNotSent
	})
	wantOutcome(t, h.deliver(cl, h.nreq("slow"), nil), OutcomeHeld, HeldNativeSlow)

	mu.Lock()
	defer mu.Unlock()
	all := strings.Join(seen, "\n")
	for _, want := range []string{"native_not_sent (" + whyDialRefused + ")", "native_slow (" + whyDialRefused + ")"} {
		if !strings.Contains(all, want) {
			t.Errorf("no log line with %q in:\n%s", want, all)
		}
	}
	for i, s := range seen {
		for _, secret := range []string{h.token, h.addr.Secret} {
			if secret != "" && strings.Contains(s, secret) {
				t.Errorf("log line %d carries the run token or the secret", i)
			}
		}
	}
}
