package sessionhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Go twins of the PROJ-12 delivery guards (WatchtowerDesktop
// TerminalCenterTests / TerminalCenterSubmitTests), run against a real
// Server and real PTYs: the stub agent puts its terminal in raw mode, turns
// bracketed paste on and echoes every byte it is given, so the session's
// output ring is exactly what reached the PTY. The owner's typing comes as
// Input frames from an attached "Desktop" client; the hub delivers through a
// non-attaching Client.

const rawEchoAgent = `stty raw -echo; printf '\033[?2004h'; exec cat`

// testSettle is the pause the tests deliver with (fast, still a real sleep).
const testSettle = 60

// stubSession is one hosted stub agent with its attached Desktop pane.
type stubSession struct {
	t       *testing.T
	srv     *Server
	path    string
	desktop *client
	info    SessionInfo
	sess    *session
	from    int // ring offset up to which bytes were read
	marks   int
	pauses  *pauseLog
	exited  <-chan struct{} // a receive per recorded exit (Options.exitRecorded)
}

// pauseLog is the stub host's Options.settle: it records each delivery's
// settle pause instead of sleeping it.
type pauseLog struct {
	mu sync.Mutex
	ds []time.Duration
}

func (p *pauseLog) record(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ds = append(p.ds, d)
}

func (p *pauseLog) all() []time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]time.Duration(nil), p.ds...)
}

func newStub(t *testing.T, opts Options, agent, script string) *stubSession {
	t.Helper()
	pauses := &pauseLog{}
	if opts.settle == nil {
		opts.settle = pauses.record
	}
	var exited <-chan struct{}
	if opts.exitRecorded == nil {
		opts.exitRecorded, exited = exitsRecorded()
	}
	path, srv := startHost(t, opts)
	st := launchStub(t, srv, path, 1, agent, script)
	st.pauses, st.exited = pauses, exited
	return st
}

func launchStub(t *testing.T, srv *Server, path string, row int64, agent, script string) *stubSession {
	t.Helper()
	d := dial(t, path)
	info := d.launchAgent(row, agent, script)
	sess := srv.lookup(row, "r1")
	if sess == nil {
		t.Fatal("no session")
	}
	st := &stubSession{t: t, srv: srv, path: path, desktop: d, info: info, sess: sess}
	if strings.Contains(script, "2004h") {
		st.waitRing("\x1b[?2004h")
		st.from = len("\x1b[?2004h")
	} else {
		st.waitRing("ready")
		st.from = len("ready")
	}
	return st
}

// waitRing returns the ring once it holds want, woken by each output.
func (st *stubSession) waitRing(want string) []byte {
	st.t.Helper()
	for {
		st.sess.mu.Lock()
		r := st.sess.ring.Snapshot()
		if bytes.Contains(r, []byte(want)) {
			st.sess.mu.Unlock()
			return r
		}
		if st.sess.ringWritten == nil {
			st.sess.ringWritten = make(chan struct{})
		}
		written := st.sess.ringWritten
		st.sess.mu.Unlock()
		<-written
	}
}

// written returns the bytes the PTY was given since the last call: a marker
// written straight to the PTY after them (past the prompt state, like an
// InputTo) closes the segment once the stub echoed it.
func (st *stubSession) written() []byte {
	st.t.Helper()
	st.marks++
	mark := fmt.Sprintf("<mark%d>", st.marks)
	if _, err := st.sess.ptmx.Write([]byte(mark)); err != nil {
		st.t.Fatal(err)
	}
	r := st.waitRing(mark)
	end := bytes.Index(r, []byte(mark))
	seg := append([]byte(nil), r[st.from:end]...)
	st.from = end + len(mark)
	return seg
}

func (st *stubSession) hub() *Client {
	st.t.Helper()
	cl, err := Dial(ctxT(st.t), st.path)
	if err != nil {
		st.t.Fatal(err)
	}
	st.t.Cleanup(func() { _ = cl.Close() })
	return cl
}

func (st *stubSession) req(text string) DeliverReq {
	return DeliverReq{Row: st.info.Row, Run: st.info.Run, Launch: st.info.Launch, Text: text,
		SettleMs: testSettle, SubmitIf: true}
}

func (st *stubSession) deliver(cl *Client, r DeliverReq, check func(context.Context) DeliverCheckReplyMsg) DeliveredMsg {
	st.t.Helper()
	if check == nil {
		check = okCheck
	}
	out, err := cl.Deliver(ctxT(st.t), r, check)
	if err != nil {
		st.t.Fatal(err)
	}
	return out
}

func okCheck(context.Context) DeliverCheckReplyMsg {
	return DeliverCheckReplyMsg{Fresh: true, CanSubmit: true}
}

func noCheck(t *testing.T) func(context.Context) DeliverCheckReplyMsg {
	return func(context.Context) DeliverCheckReplyMsg {
		t.Error("re-check asked for a line that only pastes")
		return DeliverCheckReplyMsg{}
	}
}

func paste(s string) []byte { return PastePayload(s) }

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func wantOutcome(t *testing.T, got DeliveredMsg, outcome, reason string) {
	t.Helper()
	if got.Outcome != outcome || (reason != "" && got.Reason != reason) {
		t.Fatalf("delivered = %+v, want %s %s", got, outcome, reason)
	}
}

func wantBytes(t *testing.T, got, want []byte, what string) {
	t.Helper()
	if !bytes.Equal(got, want) {
		t.Fatalf("%s: written %q, want %q", what, got, want)
	}
}

// hint tells the host, on the attached pane's connection, whether a
// permission dialog is up (Desktop's PromptHint).
func (st *stubSession) hint(dialog bool) {
	st.t.Helper()
	st.desktop.send(PromptHint, PromptHintMsg{Row: st.info.Row, Run: st.info.Run, Dialog: dialog})
	st.desktop.expectNoError()
}

// relaunch kills the run, forgets it once it exited and launches the row
// again (run "r1" again, a new launch): a new run with an empty prompt.
func (st *stubSession) relaunch(agent string) *stubSession {
	st.t.Helper()
	_ = syscall.Kill(-st.info.Pid, syscall.SIGKILL)
	<-st.exited
	ctl := dial(st.t, st.path)
	ctl.send(Forget, AttachReq{Row: st.info.Row, Run: st.info.Run})
	ctl.expect(Forgot)
	next := launchStub(st.t, st.srv, st.path, st.info.Row, agent, rawEchoAgent)
	next.pauses, next.exited = st.pauses, st.exited
	return next
}

// pauseHook is an Options.inPause whose body a test sets once its stub is
// up (the owner typing during a delivery's pause).
type pauseHook struct{ during func() }

func (h *pauseHook) opts() Options {
	return Options{inPause: func() {
		if h.during != nil {
			h.during()
		}
	}}
}

// Twin of testAnAnswerLineIsPastedAsOneLineThenSubmittedWithItsOwnReturn:
// one bracketed paste with no control byte inside (a CR LF, an ESC, a tab
// and a newline dropped), then the Return alone, strictly after the pause.
func TestProj12_AnAnswerLineIsPastedAsOneLineThenSubmittedWithItsOwnReturn(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	line := "Ask #7 answered (choice: yes)\n— read it\twith get_ask 7"
	var atCheck []byte
	out := st.deliver(st.hub(), st.req(line+"\r\n\x1bmore"), func(context.Context) DeliverCheckReplyMsg {
		if got := st.pauses.all(); len(got) != 1 || got[0] != testSettle*time.Millisecond {
			t.Errorf("pauses before the re-check = %v, want one of %dms", got, testSettle)
		}
		atCheck = st.waitRing(string(pasteEnd))[st.from:] // the paste echoed
		return okCheck(context.Background())
	})
	wantOutcome(t, out, OutcomeSubmitted, "")
	one := "Ask #7 answered (choice: yes)— read itwith get_ask 7more"
	wantBytes(t, atCheck, paste(one), "before the Return")
	wantBytes(t, st.written(), cat(paste(one), []byte{0x0D}), "the delivery")
	if st.sess.promptHoldsText() {
		t.Fatal("a submitted line left the prompt holding text")
	}
}

// Twin of testOverTheOwnersDraftSubmitPromptOnlyPastes: over the owner's
// draft the line is only pasted; once the owner's Return sent it, a key
// into a permission dialog is no draft, so the next line gets its Return;
// a relaunch starts with an empty prompt even over a draft of the last run.
func TestProj12_OverTheOwnersDraftSubmitPromptOnlyPastes(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	cl := st.hub()
	st.desktop.typeChunks([]byte("half"))
	wantBytes(t, st.written(), []byte("half"), "the draft")

	out := st.deliver(cl, st.req("x"), noCheck(t))
	wantOutcome(t, out, OutcomeTyped, TypedBesideText)
	wantBytes(t, st.written(), paste("x"), "over the draft")

	st.desktop.typeChunks([]byte("more\r"))
	st.hint(true)
	st.desktop.typeChunks([]byte("2"))
	st.hint(false)
	wantBytes(t, st.written(), []byte("more\r2"), "the owner's Return, then a key into the dialog")
	wantOutcome(t, st.deliver(cl, st.req("y"), nil), OutcomeSubmitted, "")
	wantBytes(t, st.written(), cat(paste("y"), []byte{0x0D}), "after the owner's Return")

	st.desktop.typeChunks([]byte("z"))
	next := st.relaunch("claude")
	wantOutcome(t, next.deliver(next.hub(), next.req("w"), nil), OutcomeSubmitted, "")
	wantBytes(t, next.written(), cat(paste("w"), []byte{0x0D}), "a new run starts with an empty prompt")
}

// Twin of testTheOwnerTypingDuringThePauseStopsTheReturn: the owner types
// during the settle sleep itself (the host's pause seam), so the re-check
// finds a draft the Return would submit with the line.
func TestProj12_TheOwnerTypingDuringThePauseStopsTheReturn(t *testing.T) {
	var hook pauseHook
	st := newStub(t, hook.opts(), "claude", rawEchoAgent)
	hook.during = func() { st.desktop.typeChunks([]byte("a")) }
	out := st.deliver(st.hub(), st.req("x"), okCheck)
	wantOutcome(t, out, OutcomeTyped, TypedTextDuringPause)
	wantBytes(t, st.written(), cat(paste("x"), []byte("a")), "no Return over it")
	if !st.sess.promptHoldsText() {
		t.Fatal("the line left typed does not hold the prompt")
	}
}

// Twin of testALineLeftWithoutItsReturnKeepsTheNextFromSubmittingIt: a line
// the host left without its Return keeps the next from submitting it; a
// Return into a permission dialog (a real PromptHint) leaves it there; the
// owner's own Return empties the prompt, and so does a relaunch.
func TestProj12_ALineLeftWithoutItsReturnKeepsTheNextFromSubmittingIt(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	cl := st.hub()
	first := st.req("a")
	first.SubmitIf = false
	wantOutcome(t, st.deliver(cl, first, noCheck(t)), OutcomeTyped, TypedNoSubmit)

	st.hint(true)
	st.desktop.typeChunks([]byte{0x0D})
	st.hint(false)
	wantOutcome(t, st.deliver(cl, st.req("b"), noCheck(t)), OutcomeTyped, TypedBesideText)
	wantBytes(t, st.written(), cat(paste("a"), []byte{0x0D}, paste("b")), "the dialog's Return only, none of ours")

	st.desktop.typeChunks([]byte{0x0D})
	wantOutcome(t, st.deliver(cl, st.req("c"), nil), OutcomeSubmitted, "")
	wantBytes(t, st.written(), cat([]byte{0x0D}, paste("c"), []byte{0x0D}), "after the owner's Return")

	left := st.req("d")
	left.SubmitIf = false
	wantOutcome(t, st.deliver(cl, left, noCheck(t)), OutcomeTyped, TypedNoSubmit)
	next := st.relaunch("claude")
	wantOutcome(t, next.deliver(next.hub(), next.req("e"), nil), OutcomeSubmitted, "")
	wantBytes(t, next.written(), cat(paste("e"), []byte{0x0D}), "a new run starts with an empty prompt")
}

// Twin of testAFailedRefreshAfterThePauseStopsTheReturn.
func TestProj12_AFailedRefreshAfterThePauseStopsTheReturn(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	out := st.deliver(st.hub(), st.req("answer"), func(context.Context) DeliverCheckReplyMsg {
		return DeliverCheckReplyMsg{Fresh: false, CanSubmit: true}
	})
	wantOutcome(t, out, OutcomeTyped, TypedCheckFailed)
	wantBytes(t, st.written(), paste("answer"), "no Return after a failed read")
	if !st.sess.promptHoldsText() {
		t.Fatal("the line left typed does not hold the prompt")
	}
}

// Twin of testWithoutBracketedPasteTheLineIsCopiedNotTyped: the host types
// nothing (the hub turns no_paste_mode into copied or cannot_type).
func TestProj12_WithoutBracketedPasteTheLineIsNotTyped(t *testing.T) {
	st := newStub(t, Options{}, "claude", `stty raw -echo; printf 'ready'; exec cat`)
	out := st.deliver(st.hub(), st.req("answer"), noCheck(t))
	wantOutcome(t, out, OutcomeNoPasteMode, "")
	wantBytes(t, st.written(), nil, "without bracketed paste")
	if st.sess.promptHoldsText() {
		t.Fatal("a line never typed marked the prompt")
	}
}

// Twin of testARelaunchDuringThePauseGetsNoReturn (Review Focus 3): the row
// is relaunched under the same run between paste and Return; the new run
// gets nothing.
func TestProj12_ARelaunchDuringThePauseGetsNoReturn(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	var next *stubSession
	out := st.deliver(st.hub(), st.req("answer"), func(context.Context) DeliverCheckReplyMsg {
		_ = syscall.Kill(-st.info.Pid, syscall.SIGKILL)
		<-st.exited
		ctl := dial(t, st.path)
		ctl.send(Forget, AttachReq{Row: 1, Run: "r1"})
		ctl.expect(Forgot)
		next = launchStub(t, st.srv, st.path, 1, "claude", rawEchoAgent)
		return okCheck(context.Background())
	})
	wantOutcome(t, out, OutcomeNoSession, "")
	if next.info.Launch == st.info.Launch {
		t.Fatalf("relaunch kept launch %d", next.info.Launch)
	}
	wantBytes(t, next.written(), nil, "the new run")
	if next.sess.promptHoldsText() {
		t.Fatal("the new run's prompt holds text")
	}
}

// Twin of testTheOwnersReturnDuringThePauseOverADialogOrAFailedReadLeavesTheLineTyped:
// the owner's Return in the pause sent the line only when the re-check is
// fresh and shows no dialog; otherwise the line counts as still typed.
func TestProj12_TheOwnersReturnDuringThePauseOverADialogOrAFailedReadLeavesTheLineTyped(t *testing.T) {
	cases := []struct {
		name    string
		reply   DeliverCheckReplyMsg
		outcome string
		reason  string
	}{
		{"a permission prompt", DeliverCheckReplyMsg{Fresh: true, AnswersDialog: true}, OutcomeTyped, TypedOwnerReturnDialog},
		{"a failed read", DeliverCheckReplyMsg{Fresh: false, CanSubmit: true}, OutcomeTyped, TypedCheckFailed},
		// Whatever the caller's other condition: the owner's Return sent it.
		{"control: sent by the owner", DeliverCheckReplyMsg{Fresh: true, CanSubmit: false}, OutcomeSubmitted, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newStub(t, Options{}, "claude", rawEchoAgent)
			cl := st.hub()
			out := st.deliver(cl, st.req("x"), func(context.Context) DeliverCheckReplyMsg {
				st.desktop.typeChunks([]byte{0x0D})
				return tc.reply
			})
			wantOutcome(t, out, tc.outcome, tc.reason)
			wantBytes(t, st.written(), cat(paste("x"), []byte{0x0D}), "the owner's Return only")
			held := st.deliver(cl, DeliverReq{Row: 1, Run: "r1", Launch: st.info.Launch, Text: "next",
				SettleMs: testSettle, SubmitIf: true, HoldIfPromptText: true}, nil)
			if tc.outcome == OutcomeTyped {
				wantOutcome(t, held, OutcomeHeld, HeldPromptHasText)
			} else {
				wantOutcome(t, held, OutcomeSubmitted, "")
			}
		})
	}
}

// Twin of testCodexSubmitIsBracketedPasteThenCR.
func TestProj12_CodexSubmitIsBracketedPasteThenCR(t *testing.T) {
	st := newStub(t, Options{}, "codex", rawEchoAgent)
	r := st.req("Fix the flaky test")
	r.SettleMs = 0 // the profile's pasteSettle
	out := st.deliver(st.hub(), r, func(context.Context) DeliverCheckReplyMsg {
		if got := st.pauses.all(); len(got) != 1 || got[0] != ProfileFor("codex").PasteSettle {
			t.Errorf("pauses before the re-check = %v, want one of codex's pasteSettle", got)
		}
		return okCheck(context.Background())
	})
	wantOutcome(t, out, OutcomeSubmitted, "")
	wantBytes(t, st.written(), cat(paste("Fix the flaky test"), []byte{0x0D}), "codex")
}

// Twin of testCodexMultilineAnswerOnePrompt: a hand-off keeps its line
// breaks inside one paste and goes as one prompt; an answer's are dropped.
func TestProj12_CodexMultilineAnswerOnePrompt(t *testing.T) {
	st := newStub(t, Options{}, "codex", rawEchoAgent)
	cl := st.hub()
	handOff := st.req("first\nsecond\r\nthird")
	handOff.KeepLineBreaks = true
	wantOutcome(t, st.deliver(cl, handOff, nil), OutcomeSubmitted, "")
	wantOutcome(t, st.deliver(cl, st.req("line one\nline two"), nil), OutcomeSubmitted, "")
	wantBytes(t, st.written(),
		cat(paste("first\nsecond\nthird"), []byte{0x0D}, paste("line oneline two"), []byte{0x0D}), "codex")
}

// A multi-line text goes to OpenCode as one bracketed paste and one Return.
// This proves the bytes the host writes. That OpenCode takes them as one
// message is assumed: L0-6 captured typed bytes, no bracketed paste.
func TestOpenCodeMultilineLineIsOneMessage(t *testing.T) {
	st := newStub(t, Options{}, "opencode", rawEchoAgent)
	r := st.phoneReq("first\nsecond\r\nthird")
	r.KeepLineBreaks = true
	wantOutcome(t, st.deliver(st.hub(), r, nil), OutcomeSubmitted, "")
	wantBytes(t, st.written(), cat(paste("first\nsecond\nthird"), []byte{0x0D}), "opencode")
}

// A queued message never submits or clears the owner's OpenCode draft,
// however it was typed: it is held, nothing written, until the owner sent
// or erased the draft.
func TestOpenCodeDraftIsNeverSubmittedOrCleared(t *testing.T) {
	drafts := []struct {
		name  string
		keys  []string
		holds bool
	}{
		{"typed", []string{"a", "b"}, true},
		{"multi-line", []string{"a", "\n", "b"}, true},
		{"multi-line, Ctrl+U clears its last line only", []string{"a", "\n", "b", "\x15"}, true},
		{"Backspace takes one", []string{"a", "b", "\x7f"}, true},
		{"erased", []string{"a", "b", "\x7f", "\x7f"}, false},
		{"sent by the owner", []string{"a", "\x1b\r", "b", "\r"}, false},
	}
	for _, d := range drafts {
		t.Run(d.name, func(t *testing.T) {
			st := newStub(t, Options{}, "opencode", rawEchoAgent)
			for _, k := range d.keys {
				st.desktop.typeChunks([]byte(k))
			}
			typed := []byte(strings.Join(d.keys, ""))
			wantBytes(t, st.written(), typed, "the owner's keys")
			cl := st.hub()
			if d.holds {
				wantOutcome(t, st.deliver(cl, st.phoneReq("queued"), noCheck(t)), OutcomeHeld, HeldPromptHasText)
				wantBytes(t, st.written(), nil, "over the draft")
				st.desktop.typeChunks([]byte{0x0D})
				wantBytes(t, st.written(), []byte{0x0D}, "the owner's Return")
			}
			wantOutcome(t, st.deliver(cl, st.phoneReq("queued"), nil), OutcomeSubmitted, "")
			wantBytes(t, st.written(), cat(paste("queued"), []byte{0x0D}), "the empty prompt")
		})
	}
}

// The profile is data and nothing of a half-typed line is kept: OpenCode
// restarted mid-typing starts with an empty prompt, and the next line goes.
func TestOpenCodeRestartMidTypingKeepsNothing(t *testing.T) {
	st := newStub(t, Options{}, "opencode", rawEchoAgent)
	st.desktop.typeChunks([]byte("half"), []byte{0x0A})
	wantOutcome(t, st.deliver(st.hub(), st.phoneReq("x"), noCheck(t)), OutcomeHeld, HeldPromptHasText)
	next := st.relaunch("opencode")
	wantOutcome(t, next.deliver(next.hub(), next.phoneReq("x"), nil), OutcomeSubmitted, "")
	wantBytes(t, next.written(), cat(paste("x"), []byte{0x0D}), "a new run starts with an empty prompt")
}

// Twin of testALineIntoARelaunchedRunDuringAnOldPauseIsSubmitted (Go hub
// phase 3, Task 7): the row is relaunched while an older line waits out its
// pause; a line into the new run, sent before that pause ends, is submitted
// with its own Return — the new run's prompt held nothing — and the old
// line gets no Return.
func TestALineIntoARelaunchedRunDuringAnOldPauseIsSubmitted(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	var next *stubSession
	var second DeliveredMsg
	out := st.deliver(st.hub(), st.req("x"), func(context.Context) DeliverCheckReplyMsg {
		next = st.relaunch("claude")
		second = next.deliver(next.hub(), next.req("y"), nil)
		return okCheck(context.Background())
	})
	wantOutcome(t, out, OutcomeNoSession, "")
	wantOutcome(t, second, OutcomeSubmitted, "")
	wantBytes(t, next.written(), cat(paste("y"), []byte{0x0D}), "the new run: its own line and one Return")
}

// Go twin (the host's half) of OwnerAsksViewModelTests::
// testProj12_OverTheOwnersHalfTypedTextTheLineIsOnlyPasted: an answer over
// the owner's half-typed text is only pasted; then, while the app holds the
// next answer at a permission prompt, the owner's key into the dialog
// leaves no draft but the text typed after it does, so the held answer —
// delivered once the prompt is answered — is only pasted too. The app's
// half (the hold, the typed note) stays in the Swift guard.
func TestProj12_OverTheOwnersHalfTypedTextTheLineIsOnlyPasted(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	cl := st.hub()
	st.desktop.typeChunks([]byte("fix the"))
	wantOutcome(t, st.deliver(cl, st.req("first"), noCheck(t)), OutcomeTyped, TypedBesideText)
	wantBytes(t, st.written(), cat([]byte("fix the"), paste("first")), "the paste, no Return")

	st.desktop.typeChunks([]byte{0x0D})
	st.hint(true)
	st.desktop.typeChunks([]byte("1"))
	st.hint(false)
	st.desktop.typeChunks([]byte("next step"))
	wantOutcome(t, st.deliver(cl, st.req("second"), noCheck(t)), OutcomeTyped, TypedBesideText)
	wantBytes(t, st.written(), cat([]byte("\r1next step"), paste("second")), "pasted over the new draft, no Return")
}

func (st *stubSession) phoneReq(text string) DeliverReq {
	r := st.req(text)
	r.HoldIfPromptText = true
	return r
}

func TestHoldIfPromptTextHoldsOverAnOwnerDraft(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	st.desktop.typeChunks([]byte("a"), []byte("b"), []byte("c"))
	wantBytes(t, st.written(), []byte("abc"), "the draft")
	out := st.deliver(st.hub(), st.phoneReq("from the phone"), noCheck(t))
	wantOutcome(t, out, OutcomeHeld, HeldPromptHasText)
	wantBytes(t, st.written(), nil, "after the draft")
}

func TestHoldIfPromptTextHoldsOverAPendingReturn(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	second := st.hub()
	var during DeliveredMsg
	out := st.deliver(st.hub(), st.req("answer"), func(context.Context) DeliverCheckReplyMsg {
		during = st.deliver(second, st.phoneReq("from the phone"), noCheck(t))
		return okCheck(context.Background())
	})
	wantOutcome(t, during, OutcomeHeld, HeldPromptHasText)
	wantOutcome(t, out, OutcomeSubmitted, "")
	wantBytes(t, st.written(), cat(paste("answer"), []byte{0x0D}), "only the first line")
}

func TestHoldIfPromptTextHoldsOverALineLeftTyped(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	cl := st.hub()
	first := st.req("hand-off")
	first.SubmitIf = false
	wantOutcome(t, st.deliver(cl, first, noCheck(t)), OutcomeTyped, TypedNoSubmit)
	wantOutcome(t, st.deliver(cl, st.phoneReq("from the phone"), noCheck(t)), OutcomeHeld, HeldPromptHasText)
	wantBytes(t, st.written(), paste("hand-off"), "only the first line")

	// The owner's Return sends the line left typed; the next goes.
	st.desktop.typeChunks([]byte{0x0D})
	wantOutcome(t, st.deliver(cl, st.phoneReq("now"), nil), OutcomeSubmitted, "")
}

// The Desktop composer's behaviour: beside the owner's draft a line is
// pasted and left typed, with no Return, and the pane hears it shares the
// prompt.
func TestWithoutHoldIfPromptTextALineBesideTheDraftIsTyped(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	st.desktop.typeChunks([]byte("abc"))
	wantBytes(t, st.written(), []byte("abc"), "the draft")
	out := st.deliver(st.hub(), st.req("composer line"), noCheck(t))
	wantOutcome(t, out, OutcomeTyped, TypedBesideText)
	wantBytes(t, st.written(), paste("composer line"), "beside the draft")
	evs := st.desktop.events(2)
	if evs[0].Kind != EventPasted || evs[1].Kind != EventLeftTyped || !evs[1].BesideText {
		t.Fatalf("events = %+v, want pasted then left_typed beside text", evs)
	}
}

// #1743: the Desktop pane sends its terminal's own replies (a window focus
// change's ESC[O / ESC[I, a device-attributes answer) and the app's own bytes
// as InputTo on its attached connection, so they never read as the owner's
// draft and an answer's Return still goes. Sent as Input they would hold it.
func TestProj12_TerminalRepliesAsInputToKeepTheAnswersReturn(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	cl := st.hub()
	replies := []byte("\x1b[O\x1b[I\x1b[?1;2c")
	st.desktop.send(InputTo, InputToReq{Row: 1, Run: "r1", Launch: st.info.Launch, Data: replies})
	st.desktop.expectNoError()
	wantBytes(t, st.written(), replies, "the replies")
	out := st.deliver(cl, st.req("Ask #7 answered"), nil)
	wantOutcome(t, out, OutcomeSubmitted, "")
	wantBytes(t, st.written(), cat(paste("Ask #7 answered"), []byte{0x0D}), "the answer and its Return")

	// The same bytes as the pane's Input are the owner's keys: a draft.
	st.desktop.typeChunks(replies)
	wantBytes(t, st.written(), replies, "the replies as Input")
	wantOutcome(t, st.deliver(cl, st.req("next"), noCheck(t)), OutcomeTyped, TypedBesideText)
}

// #1748 (asks #1256, #1261): the owner's Shift+Tab (a mode switch) puts no
// text into the prompt, so the next answer still gets its own Return — after
// the key and when it comes during the answer's pause. Esc and Ctrl+C stay
// drafts: Claude Code's cancel moves a queued follow-up message back into
// the prompt, and an answer's Return must not submit it with the answer.
func TestProj12_ShiftTabKeepsTheAnswersReturn(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	cl := st.hub()
	st.desktop.typeChunks([]byte("\x1b[Z"))
	wantBytes(t, st.written(), []byte("\x1b[Z"), "Shift+Tab")
	wantOutcome(t, st.deliver(cl, st.req("Ask #7 answered"), nil), OutcomeSubmitted, "")
	wantBytes(t, st.written(), cat(paste("Ask #7 answered"), []byte{0x0D}), "the answer and its Return")

	st.desktop.typeChunks([]byte("half"), []byte("\x1b[Z"))
	wantBytes(t, st.written(), []byte("half\x1b[Z"), "a draft, then Shift+Tab")
	wantOutcome(t, st.deliver(cl, st.req("next"), noCheck(t)), OutcomeTyped, TypedBesideText)

	var hook pauseHook
	ps := newStub(t, hook.opts(), "claude", rawEchoAgent)
	hook.during = func() { ps.desktop.typeChunks([]byte("\x1b[Z")) }
	wantOutcome(t, ps.deliver(ps.hub(), ps.req("x"), okCheck), OutcomeSubmitted, "")
	wantBytes(t, ps.written(), cat(paste("x"), []byte("\x1b[Z"), []byte{0x0D}), "the line, Shift+Tab, our Return")

	for _, key := range [][]byte{{0x1B}, {0x03}} {
		ks := newStub(t, Options{}, "claude", rawEchoAgent)
		ks.desktop.typeChunks(key)
		wantBytes(t, ks.written(), key, "the key")
		wantOutcome(t, ks.deliver(ks.hub(), ks.req("Ask #7 answered"), noCheck(t)), OutcomeTyped, TypedBesideText)
	}
}

// Review Focus 2: the requesting connection never answers the re-check.
// No Return follows, the pending Return clears, and the line counts as left
// typed for the next delivery.
func TestDeliverCheckTimeoutLeavesLineTyped(t *testing.T) {
	if NewServer(Options{}).opts.checkTimeout != CheckTimeout {
		t.Fatal("the default re-check timeout is not CheckTimeout")
	}
	st := newStub(t, Options{checkTimeout: 200 * time.Millisecond}, "claude", rawEchoAgent)
	raw := dial(t, st.path)
	r := st.req("answer")
	r.ID = "x1"
	raw.send(Deliver, r)
	var check DeliverCheckMsg
	if err := json.Unmarshal(raw.expect(DeliverCheck), &check); err != nil || check.ID != "x1" {
		t.Fatalf("check = %+v (%v)", check, err)
	}
	if !st.sess.promptHoldsText() {
		t.Fatal("no pending Return during the pause")
	}
	var out DeliveredMsg
	if err := json.Unmarshal(raw.expect(Delivered), &out); err != nil {
		t.Fatal(err)
	}
	if out.ID != "x1" {
		t.Fatalf("delivered id = %q", out.ID)
	}
	wantOutcome(t, out, OutcomeTyped, TypedCheckFailed)
	// A late answer is dropped.
	raw.send(DeliverCheckReply, DeliverCheckReplyMsg{ID: "x1", Fresh: true, CanSubmit: true})
	raw.expectNoError()
	wantBytes(t, st.written(), paste("answer"), "no Return without the re-check")
	st.sess.mu.Lock()
	pending, left := st.sess.prompt.pendingReturn, st.sess.prompt.leftTyped
	st.sess.mu.Unlock()
	if pending || !left {
		t.Fatalf("pendingReturn = %v, leftTyped = %v; want false, true", pending, left)
	}
	wantOutcome(t, st.deliver(st.hub(), st.phoneReq("next"), noCheck(t)), OutcomeHeld, HeldPromptHasText)
}

// The hub crashes during the pause: its connection drops, no Return
// follows and the pending Return clears.
func TestADroppedRequesterDuringThePauseLeavesTheLineTyped(t *testing.T) {
	finished := make(chan struct{}, 1)
	st := newStub(t, Options{delivered: func() { finished <- struct{}{} }}, "claude", rawEchoAgent)
	raw := dial(t, st.path)
	r := st.req("answer")
	r.ID = "x1"
	raw.send(Deliver, r)
	raw.expect(DeliverCheck)
	_ = raw.nc.Close()
	<-finished // the delivery ended, its outcome sent nowhere
	st.sess.mu.Lock()
	pending, left := st.sess.prompt.pendingReturn, st.sess.prompt.leftTyped
	st.sess.mu.Unlock()
	if pending || !left {
		t.Fatalf("pendingReturn = %v, leftTyped = %v; want false, true", pending, left)
	}
	wantBytes(t, st.written(), paste("answer"), "no Return after the hub dropped")
}

// events reads n DeliveryEvent frames, skipping Output.
func (c *client) events(n int) []DeliveryEventMsg {
	c.t.Helper()
	var out []DeliveryEventMsg
	for len(out) < n {
		var ev DeliveryEventMsg
		if err := json.Unmarshal(c.expect(DeliveryEvent), &ev); err != nil {
			c.t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

func TestDeliveryEventsReachAttachedClients(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	cl := st.hub()
	wantOutcome(t, st.deliver(cl, st.req("one"), nil), OutcomeSubmitted, "")
	evs := st.desktop.events(2)
	if evs[0] != (DeliveryEventMsg{Row: 1, Run: "r1", Kind: EventPasted}) ||
		evs[1] != (DeliveryEventMsg{Row: 1, Run: "r1", Kind: EventSubmitted}) {
		t.Fatalf("events = %+v, want pasted then submitted", evs)
	}
	two := st.req("two")
	two.ID = "mine-2"
	two.SubmitIf = false
	wantOutcome(t, st.deliver(cl, two, noCheck(t)), OutcomeTyped, TypedNoSubmit)
	evs = st.desktop.events(2)
	no := false
	if evs[0].Kind != EventPasted || !reflect.DeepEqual(evs[1], DeliveryEventMsg{
		Row: 1, Run: "r1", Kind: EventLeftTyped, ID: "mine-2", EndsInBackslash: &no,
	}) {
		t.Fatalf("events = %+v, want pasted then left_typed (not beside text) naming the delivery", evs)
	}
}

// T6 carried item 0a': a left_typed event names its delivery (the
// requester's id) and whether the line left typed ends in `\`, so the
// pane's mirror applies the line's `\` at the event, whoever sent the line;
// the left_typed of a line whose re-check said no Return (it had a pause, so
// no `\`) says false.
func TestLeftTypedEventCarriesTheDeliveryAndTheLinesBackslash(t *testing.T) {
	for _, tc := range []struct {
		id, text string
		submitIf bool
		check    func(context.Context) DeliverCheckReplyMsg
		reason   string
		want     bool
	}{
		{"a", `x\`, true, noCheck(t), TypedEndsInBackslash, true},
		{"b", "y", false, noCheck(t), TypedNoSubmit, false},
		{"c", "z", true, func(context.Context) DeliverCheckReplyMsg {
			return DeliverCheckReplyMsg{Fresh: true, CanSubmit: false}
		}, TypedCannotSubmit, false},
	} {
		st := newStub(t, Options{}, "claude", rawEchoAgent)
		cl := st.hub()
		r := st.req(tc.text)
		r.ID, r.SubmitIf = tc.id, tc.submitIf
		out := st.deliver(cl, r, tc.check)
		if out.Outcome != OutcomeTyped || out.Reason != tc.reason {
			t.Fatalf("%s: outcome %+v, want typed (%s)", tc.id, out, tc.reason)
		}
		evs := st.desktop.events(2)
		ev := evs[1]
		if ev.Kind != EventLeftTyped || ev.ID != tc.id || ev.EndsInBackslash == nil || *ev.EndsInBackslash != tc.want {
			t.Fatalf("%s: left_typed = %+v, want id %q ends_in_backslash %v", tc.id, ev, tc.id, tc.want)
		}
	}
	// On the wire: both fields only with left_typed.
	raw, err := json.Marshal(DeliveryEventMsg{Row: 1, Run: "r", Kind: EventPasted})
	if err != nil || string(raw) != `{"row":1,"run":"r","kind":"pasted"}` {
		t.Fatalf("pasted event = %s (%v)", raw, err)
	}
}

func TestDeliverNeverAttaches(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	raw := dial(t, st.path)
	r := st.req("hello")
	r.ID = "x1"
	raw.send(Deliver, r)
	raw.expect(DeliverCheck)
	raw.send(DeliverCheckReply, DeliverCheckReplyMsg{ID: "x1", Fresh: true, CanSubmit: true})
	var out DeliveredMsg
	if err := json.Unmarshal(raw.expect(Delivered), &out); err != nil {
		t.Fatal(err)
	}
	wantOutcome(t, out, OutcomeSubmitted, "")

	// The delivering connection is bound to nothing: Input is refused.
	raw.send(Input, []byte("x"))
	if msg := errMsg(t, raw.expect(Error)); !strings.Contains(msg, "not attached") {
		t.Fatalf("input after deliver = %q, want not attached", msg)
	}
	// The pane keeps its session: its Input still reaches the PTY and it
	// was never told it was taken over (expectNoError fails on an Error).
	st.desktop.typeChunks([]byte("z"))
	wantBytes(t, st.written(), cat(paste("hello"), []byte{0x0D}, []byte("z")), "pane input after deliver")
	st.srv.mu.Lock()
	bound := 0
	for c := range st.srv.conns {
		if c.bound {
			bound++
		}
	}
	st.srv.mu.Unlock()
	if bound != 1 {
		t.Fatalf("%d bound connections, want only the pane", bound)
	}
}

func TestDeliverToNoSession(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	cl := st.hub()
	wrongLaunch := st.req("x")
	wrongLaunch.Launch++
	wantOutcome(t, st.deliver(cl, wrongLaunch, noCheck(t)), OutcomeNoSession, "")
	unknown := st.req("x")
	unknown.Row = 99
	wantOutcome(t, st.deliver(cl, unknown, noCheck(t)), OutcomeNoSession, "")
	wantBytes(t, st.written(), nil, "no session")
}

// A line that cleans to nothing is refused: no empty paste, no Return.
func TestDeliverRefusesTextThatCleansToNothing(t *testing.T) {
	st := newStub(t, Options{}, "claude", rawEchoAgent)
	cl := st.hub()
	_, err := cl.Deliver(ctxT(t), st.req("\n\r\x1b"), noCheck(t))
	var he *HostError
	if !errors.As(err, &he) || !strings.Contains(he.Message, "empty text") {
		t.Fatalf("deliver empty = %v, want the empty-text refusal", err)
	}
	wantBytes(t, st.written(), nil, "empty text")
	if st.sess.promptHoldsText() {
		t.Fatal("a refused line marked the prompt")
	}
	// The Client stays usable after the refusal.
	wantOutcome(t, st.deliver(cl, st.req("after"), nil), OutcomeSubmitted, "")
}

func TestSettleIsClampedToMaxSettle(t *testing.T) {
	prof := ProfileFor("claude")
	cases := map[int]time.Duration{
		0:                                 prof.PasteSettle,
		-5:                                prof.PasteSettle,
		500:                               500 * time.Millisecond,
		int(MaxSettle / time.Millisecond): MaxSettle,
		1 << 30:                           MaxSettle,
	}
	for ms, want := range cases {
		if got := settleFor(ms, prof); got != want {
			t.Errorf("settleFor(%d) = %v, want %v", ms, got, want)
		}
	}
}

// A reply sent before the host asked its DeliverCheck is no answer to it:
// a pre-answered Fresh/CanSubmit gets no Return.
func TestACheckReplyBeforeTheCheckIsIgnored(t *testing.T) {
	// The pause holds until the early reply was handled: the host reads a
	// connection's frames in order, so the Listed after it says so.
	release := make(chan struct{})
	st := newStub(t, Options{checkTimeout: 200 * time.Millisecond, settle: func(time.Duration) { <-release }}, "claude", rawEchoAgent)
	raw := dial(t, st.path)
	r := st.req("answer")
	r.ID = "x1"
	raw.send(Deliver, r)
	raw.send(DeliverCheckReply, DeliverCheckReplyMsg{ID: "x1", Fresh: true, CanSubmit: true})
	raw.send(List, nil)
	raw.expect(Listed)
	close(release)
	raw.expect(DeliverCheck) // asked, never answered after it
	var out DeliveredMsg
	if err := json.Unmarshal(raw.expect(Delivered), &out); err != nil {
		t.Fatal(err)
	}
	wantOutcome(t, out, OutcomeTyped, TypedCheckFailed)
	wantBytes(t, st.written(), paste("answer"), "no Return on a pre-answer")
}
