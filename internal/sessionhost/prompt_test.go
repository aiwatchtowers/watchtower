package sessionhost

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// Go twins of the owner-input PROJ-12 guards in WatchtowerDesktop's
// TerminalCenterTests / TerminalCenterSubmitTests / AgentInputProfileTests:
// the same meaning, read off the host's prompt state instead of
// TerminalCenter's sets. The delivery outcomes they lead to are Task 13's
// (Deliver); these assert the state Deliver decides on.

// hostSession returns the server's session of (row, "r1").
func hostSession(t *testing.T, srv *Server, row int64) *session {
	t.Helper()
	sess := srv.lookup(row, "r1")
	if sess == nil {
		t.Fatalf("no session row %d", row)
	}
	return sess
}

// typeChunks sends each chunk as one Input frame, then waits until the host
// has handled them (a List answered after them on the same connection).
func (c *client) typeChunks(chunks ...[]byte) {
	c.t.Helper()
	for _, chunk := range chunks {
		c.send(Input, chunk)
	}
	c.expectNoError()
}

func (s *session) pause(begin bool) (ownerReturned bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if begin {
		s.prompt.beginPause()
		return false
	}
	return s.prompt.endPause()
}

func TestClaudeProfileBytesUnchanged(t *testing.T) {
	p := ProfileFor("claude")
	if !bytes.Equal(p.Submit, []byte{0x0D}) || p.Newline != nil ||
		p.PasteSettle != 150*time.Millisecond || p.SubmitSettle != 500*time.Millisecond {
		t.Fatalf("claude profile = %+v", p)
	}
	// A session with no agent (a shell) or an unknown one is typed into as
	// Claude Code's, as TerminalCenter.inputProfile does.
	for _, agent := range []string{"", "other"} {
		got := ProfileFor(agent)
		if !bytes.Equal(got.Submit, p.Submit) || got.Newline != nil || got.PasteSettle != p.PasteSettle ||
			got.SubmitSettle != p.SubmitSettle {
			t.Fatalf("ProfileFor(%q) = %+v, want claude's", agent, got)
		}
	}
}

func TestCodexProfileIsCRSubmitWithCtrlJNewline(t *testing.T) {
	p := ProfileFor("codex")
	if !bytes.Equal(p.Submit, []byte{0x0D}) || !bytes.Equal(p.Newline, []byte{0x0A}) ||
		p.PasteSettle != 150*time.Millisecond || p.SubmitSettle != 500*time.Millisecond {
		t.Fatalf("codex profile = %+v", p)
	}
}

// OpenCode's composer as captured on 2.5.1 (L0-6): CR submits, LF breaks
// the line, Backspace erases exactly one character.
func TestOpenCodeProfileIsCRSubmitWithLFNewlineAndExactBackspace(t *testing.T) {
	p := ProfileFor("opencode")
	if !bytes.Equal(p.Submit, []byte{0x0D}) || !bytes.Equal(p.Newline, []byte{0x0A}) || !p.ExactDraft ||
		p.PasteSettle != 150*time.Millisecond || p.SubmitSettle != 500*time.Millisecond {
		t.Fatalf("opencode profile = %+v", p)
	}
}

// Twin of testIsSubmitPerProfile: only a plain CR submits, under every
// profile; `\` then Return stays a draft in Codex too (fail safe).
func TestIsSubmitPerProfile(t *testing.T) {
	drafts := []struct {
		name string
		b    []byte
	}{
		{"Ctrl+J", []byte("a\n")},
		{"Option+Return", []byte("a\x1b\r")},
		{"kitty Shift+Return", []byte("a\x1b[13;2u")},
		{"backslash Return", []byte("a\\\r")},
		{"text", []byte("a")},
		{"Ctrl+C", []byte{0x03}},
		{"empty", nil},
	}
	for _, agent := range []string{"claude", "codex", "opencode", "agy", "copilot"} {
		p := ProfileFor(agent)
		for _, d := range drafts {
			if IsSubmit(d.b, false, p) {
				t.Errorf("%s: %s read as a submit", agent, d.name)
			}
		}
		if !IsSubmit([]byte("a\r"), false, p) || !IsSubmit([]byte{0x0D}, false, p) {
			t.Errorf("%s: a plain Return is not a submit", agent)
		}
		if IsSubmit([]byte{0x0D}, true, p) {
			t.Errorf("%s: a Return after a `\\` typed earlier read as a submit", agent)
		}
	}
}

// Twin of testClaudeCodeLineBreakKeysLeaveTheDraft: Claude Code's line-break
// keys end with CR or LF but do not submit — the owner's multi-line draft
// stays, so the prompt holds text.
func TestClaudeCodeLineBreakKeysLeaveTheDraft(t *testing.T) {
	path, srv := startHost(t, Options{})
	shapes := []struct {
		name   string
		chunks []string
	}{
		{"Option+Return (ESC CR)", []string{"fix", "\x1b\r"}},
		{"backslash, then Return", []string{"fix\\", "\r"}},
		{"backslash and Return in one chunk", []string{"fix\\\r"}},
		{"Ctrl+J (LF)", []string{"fix", "\n"}},
		{"Shift+Return, kitty protocol", []string{"fix", "\x1b[13;2u"}},
		{"Shift+Return, modifyOtherKeys", []string{"fix", "\x1b[27;2;13~"}},
		{"a pasted backslash, then Return", []string{"\x1b[200~fix\\\x1b[201~", "\r"}},
		{"backslash, cursor keys, then Return", []string{"fix\\", "\x1b[D\x1b[C", "\r"}},
		{"backslash, an SS3 cursor key and Return in one chunk", []string{"fix\\\x1bOD\r"}},
	}
	for i, shape := range shapes {
		row := int64(i + 1)
		a := dial(t, path)
		a.launchAgent(row, "claude", `exec cat`)
		a.typeChunks(byteChunks(shape.chunks)...)
		if !hostSession(t, srv, row).promptHoldsText() {
			t.Errorf("%s: no draft", shape.name)
		}
	}

	row := int64(len(shapes) + 1)
	a := dial(t, path)
	a.launchAgent(row, "claude", `exec cat`)
	sess := hostSession(t, srv, row)
	a.typeChunks([]byte("fix\r"))
	if sess.promptHoldsText() {
		t.Fatal("a plain Return submits the draft")
	}
	a.typeChunks([]byte("a\\"), []byte("b"), []byte{0x0D})
	if sess.promptHoldsText() {
		t.Fatal("a backslash followed by text no longer escapes the Return")
	}
}

func byteChunks(chunks []string) [][]byte {
	out := make([][]byte, len(chunks))
	for i, c := range chunks {
		out[i] = []byte(c)
	}
	return out
}

// Twin of testTheOwnersReturnDuringThePauseSkipsOurs: the owner's own
// submitting Return during a line's pause sent it (with whatever they typed
// before), so Deliver must send no second Return; text typed after it is the
// owner's own draft. A Return into a permission dialog sends nothing of the
// line, and `\` then Return is a line break, not a submit.
func TestTheOwnersReturnDuringThePauseSkipsOurs(t *testing.T) {
	path, srv := startHost(t, Options{})
	a := dial(t, path)
	a.launchAgent(1, "claude", `exec cat`)
	sess := hostSession(t, srv, 1)

	for _, c := range []struct {
		name  string
		input string
	}{{"a bare Return", "\r"}, {"text, then Return", "and this\r"}} {
		sess.pause(true)
		a.typeChunks([]byte(c.input))
		if !sess.pause(false) {
			t.Errorf("%s: the owner's Return during the pause not seen", c.name)
		}
		if sess.promptHoldsText() {
			t.Errorf("%s: the prompt still holds text after the owner sent it", c.name)
		}
	}

	sess.pause(true)
	a.typeChunks([]byte{0x0D}, []byte("next"))
	if !sess.pause(false) {
		t.Fatal("the owner's Return then text: the Return not seen")
	}
	if !sess.promptHoldsText() {
		t.Fatal("the text typed after the Return is a draft a later Return of ours would submit")
	}
	a.typeChunks([]byte{0x0D})

	b := dial(t, path)
	b.send(PromptHint, PromptHintMsg{Row: 1, Run: "r1", Dialog: true})
	b.expectNoError()
	sess.pause(true)
	a.typeChunks([]byte{0x0D})
	b.send(PromptHint, PromptHintMsg{Row: 1, Run: "r1", Dialog: false})
	b.expectNoError()
	if sess.pause(false) {
		t.Fatal("a Return into the permission dialog counted as sending the line")
	}

	sess.pause(true)
	a.typeChunks([]byte("a\\\r"))
	if sess.pause(false) {
		t.Fatal("`\\` then Return counted as sending the line")
	}
	if !sess.promptHoldsText() {
		t.Fatal("`\\` then Return left no draft")
	}

	// Through Deliver, the owner typing inside the settle sleep: their
	// "text⏎" sent the line, so no second Return of ours; a Return into a
	// dialog leaves ours to come; `\` then Return leaves the line typed.
	var hook pauseHook
	st := newStub(t, hook.opts(), "claude", rawEchoAgent)
	cl := st.hub()
	hook.during = func() { st.desktop.typeChunks([]byte("and this\r")) }
	wantOutcome(t, st.deliver(cl, st.req("x"), okCheck), OutcomeSubmitted, "")
	wantBytes(t, st.written(), cat(paste("x"), []byte("and this\r")), "no second Return of ours")

	st.hint(true)
	hook.during = func() {
		st.desktop.typeChunks([]byte{0x0D})
		st.hint(false)
	}
	wantOutcome(t, st.deliver(cl, st.req("z"), okCheck), OutcomeSubmitted, "")
	wantBytes(t, st.written(), cat(paste("z"), []byte{0x0D}, []byte{0x0D}),
		"the dialog's Return, then ours")

	hook.during = func() { st.desktop.typeChunks([]byte("a\\\r")) }
	wantOutcome(t, st.deliver(cl, st.req("w"), okCheck), OutcomeTyped, TypedTextDuringPause)
	wantBytes(t, st.written(), cat(paste("w"), []byte("a\\\r")), "no Return of ours")
}

// Twin of the dialog half of testOverTheOwnersDraftSubmitPromptOnlyPastes and
// testALineLeftWithoutItsReturnKeepsTheNextFromSubmittingIt: keys answering a
// permission dialog (PromptHint{Dialog: true}) change nothing — no draft from
// a key, no submit from a Return.
func TestADialogKeyIsNoDraft(t *testing.T) {
	path, srv := startHost(t, Options{})
	a := dial(t, path)
	a.launchAgent(1, "claude", `exec cat`)
	sess := hostSession(t, srv, 1)
	b := dial(t, path)
	hint := func(dialog bool) {
		b.send(PromptHint, PromptHintMsg{Row: 1, Run: "r1", Dialog: dialog})
		b.expectNoError()
	}

	hint(true)
	a.typeChunks([]byte("2"))
	if sess.promptHoldsText() {
		t.Fatal("a key into the permission dialog left a draft")
	}
	a.typeChunks([]byte("\\"))
	hint(false)
	a.typeChunks([]byte{0x0D})
	if sess.promptHoldsText() {
		t.Fatal("a `\\` into the dialog turned the owner's next Return into a line break")
	}

	a.typeChunks([]byte("half"))
	hint(true)
	a.typeChunks([]byte{0x0D})
	if !sess.promptHoldsText() {
		t.Fatal("the dialog's Return emptied the prompt")
	}
	hint(false)
	a.typeChunks([]byte{0x0D})
	if sess.promptHoldsText() {
		t.Fatal("the owner's Return did not empty the prompt")
	}
}

// Twin of testCodexDraftTrackingUsesCodexNewline: the owner's Ctrl+J line
// break in Codex's composer is a draft; their plain Return submits it.
func TestCodexDraftTrackingUsesCodexNewline(t *testing.T) {
	path, srv := startHost(t, Options{})
	a := dial(t, path)
	a.launchAgent(1, "codex", `exec cat`)
	sess := hostSession(t, srv, 1)

	a.typeChunks([]byte("half\n"))
	if !sess.promptHoldsText() {
		t.Fatal("Codex's Ctrl+J left no draft")
	}
	a.typeChunks([]byte{0x0D})
	if sess.promptHoldsText() {
		t.Fatal("a plain Return did not submit Codex's draft")
	}

	// Through Deliver, under the codex profile: over the Ctrl+J draft the
	// line is only pasted; after the owner's plain Return the next line
	// gets its CR.
	st := newStub(t, Options{}, "codex", rawEchoAgent)
	cl := st.hub()
	st.desktop.typeChunks([]byte("half\n"))
	wantOutcome(t, st.deliver(cl, st.req("x"), noCheck(t)), OutcomeTyped, TypedBesideText)
	st.desktop.typeChunks([]byte{0x0D})
	wantOutcome(t, st.deliver(cl, st.req("y"), nil), OutcomeSubmitted, "")
	wantBytes(t, st.written(), cat([]byte("half\n"), paste("x"), []byte{0x0D}, paste("y"), []byte{0x0D}),
		"one CR of the owner's, then the next line's own")
}

// Review Focus 1: the owner types in one client's pane (attached, Input
// frames) while another client — the hub — is about to deliver into the
// same session without attaching. The host sees the draft, so Task 13's
// Deliver leaves the line typed (or held for a phone line).
func TestDeliverWhileOwnerTypesInAnotherClientLeavesTyped(t *testing.T) {
	path, srv := startHost(t, Options{})
	a := dial(t, path)
	info := a.launchAgent(1, "claude", `exec cat`)
	a.typeChunks([]byte("a"), []byte("b"), []byte("c"))

	b := dial(t, path)
	b.expectNoError()
	if !hostSession(t, srv, 1).promptHoldsText() {
		t.Fatal("the owner's draft typed in client A is not seen by a delivery from client B")
	}
	// B never attached: A keeps its pane and its echo.
	if got := b.list(); len(got) != 1 || got[0].Launch != info.Launch {
		t.Fatalf("list = %+v", got)
	}
	a.send(Input, []byte("z"))
	a.outputUntil(func(s string) bool { return strings.Contains(s, "z") })
}

// InputTo is not the owner's typing (the phone's Interrupt sends its Esc
// that way, as Desktop writes it past ownerInput today), so it never touches
// the prompt state; an attached pane's Input keystroke still leaves a draft.
func TestInputToDoesNotCreateADraft(t *testing.T) {
	path, srv := startHost(t, Options{})
	a := dial(t, path)
	info := a.launchAgent(1, "claude", `exec cat`)
	sess := hostSession(t, srv, 1)
	b := dial(t, path)

	b.send(InputTo, InputToReq{Row: 1, Run: "r1", Launch: info.Launch, Data: []byte{0x1B}})
	b.expectNoError()
	if sess.promptHoldsText() {
		t.Fatal("an InputTo Esc left a draft")
	}
	b.send(InputTo, InputToReq{Row: 1, Run: "r1", Launch: info.Launch, Data: []byte("\x1b[I")})
	b.expectNoError()
	if sess.promptHoldsText() {
		t.Fatal("an InputTo focus report left a draft")
	}
	a.typeChunks([]byte("x"))
	if !sess.promptHoldsText() {
		t.Fatal("an Input keystroke left no draft")
	}
	b.send(InputTo, InputToReq{Row: 1, Run: "r1", Launch: info.Launch, Data: []byte{0x0D}})
	b.expectNoError()
	if !sess.promptHoldsText() {
		t.Fatal("an InputTo Return cleared the owner's draft")
	}
}

// A line left typed (Task 13: pasted, no Return) holds the prompt until the
// owner's submitting Return; other keys and a dialog's Return keep it.
func TestALineLeftTypedHoldsUntilTheOwnersReturn(t *testing.T) {
	var p promptState
	prof := ProfileFor("claude")
	p.leaveTyped()
	if !p.holdsText() || !p.leftTyped {
		t.Fatal("a line left typed does not hold the prompt")
	}
	p.ownerInput([]byte("x"), prof)
	p.dialog = true
	p.ownerInput([]byte{0x0D}, prof)
	p.dialog = false
	if !p.holdsText() || !p.leftTyped {
		t.Fatal("a key or a dialog's Return cleared the line left typed")
	}
	p.ownerInput([]byte{0x0D}, prof)
	if p.holdsText() || p.leftTyped {
		t.Fatal("the owner's Return did not send the line left typed")
	}

	// A pending Return holds the prompt for its pause only.
	p.beginPause()
	if !p.holdsText() {
		t.Fatal("a line in its pause does not hold the prompt")
	}
	if p.endPause() || p.holdsText() || p.pendingReturn || p.ownerReturnInPause {
		t.Fatal("the pause did not end clean")
	}
}

// The host reads bracketed-paste mode (2004) from the output it rings.
func TestBracketedPasteModeFollowsTheOutput(t *testing.T) {
	path, srv := startHost(t, Options{})
	a := dial(t, path)
	a.launchAgent(1, "claude", `printf 'ready\033[?2004h'; read x; printf 'off\033[?2004l'; exec cat`)
	sess := hostSession(t, srv, 1)
	a.outputUntil(func(s string) bool { return strings.Contains(s, "\x1b[?2004h") })
	if !sess.bracketedPaste() {
		t.Fatal("bracketed paste on in the output, off in the host")
	}
	a.send(Input, []byte("go\r"))
	a.outputUntil(func(s string) bool { return strings.Contains(s, "\x1b[?2004l") })
	if sess.bracketedPaste() {
		t.Fatal("bracketed paste off in the output, on in the host")
	}
}

// #1748 (asks #1256, #1261): a chunk that is exactly Shift+Tab (a mode
// switch) puts no text into the prompt and takes none out, so it leaves the
// draft state as it was — no draft over an empty prompt, still one over a
// draft, and none during a line's pause — under both profiles. Twin of
// TerminalCenterTests' testProj12_ShiftTabKeepsTheAnswersReturn (Codex:
// TerminalCenterSubmitTests' testProj12_CodexShiftTabKeepsTheDraftState).
func TestProj12_ShiftTabKeepsTheDraftState(t *testing.T) {
	shiftTab := []byte("\x1b[Z")
	for _, agent := range []string{"claude", "codex"} {
		prof := ProfileFor(agent)
		if !IsShiftTab(shiftTab) {
			t.Fatalf("%s: ESC [ Z is not Shift+Tab", agent)
		}
		var p promptState
		p.ownerInput(shiftTab, prof)
		if p.holdsText() {
			t.Errorf("%s: Shift+Tab alone left a draft", agent)
		}

		p = promptState{}
		p.ownerInput([]byte("half"), prof)
		p.ownerInput(shiftTab, prof)
		if !p.draft.holdsText() {
			t.Errorf("%s: Shift+Tab cleared the owner's draft", agent)
		}

		p = promptState{}
		p.leaveTyped()
		p.ownerInput(shiftTab, prof)
		if !p.draft.holdsText() || !p.leftTyped {
			t.Errorf("%s: Shift+Tab cleared a line left typed", agent)
		}

		// After `\` the key keeps the Return a line break, as
		// EndsAfterBackslash reads it.
		p = promptState{}
		p.ownerInput([]byte("a\\"), prof)
		p.ownerInput(shiftTab, prof)
		if !p.draft.backslash {
			t.Errorf("%s: Shift+Tab after `\\` dropped the pending backslash", agent)
		}
		p.ownerInput([]byte{0x0D}, prof)
		if !p.draft.holdsText() {
			t.Errorf("%s: `\\`, Shift+Tab, Return read as a submit", agent)
		}

		// During a line's pause the line stays whole: no owner Return, no
		// draft, so the line still gets its Return.
		p = promptState{}
		p.beginPause()
		p.ownerInput(shiftTab, prof)
		if p.endPause() || p.draft.holdsText() {
			t.Errorf("%s: Shift+Tab during the pause changed the line's Return", agent)
		}
	}
}

// #1748 (asks #1256, #1261): Esc and Ctrl+C stay drafts. Claude Code's
// cancel moves a queued follow-up message back into the prompt, so after
// either key the prompt may hold the owner's text; an answer's Return must
// not submit it. Option+key, cursor keys and Shift+Tab followed by text in
// the same chunk stay drafts too, under both profiles and during a pause.
func TestProj12_EscAndCtrlCStayDrafts(t *testing.T) {
	drafts := []struct {
		name string
		b    []byte
	}{
		{"Esc (pops a queued message into the prompt)", []byte{0x1B}},
		{"Ctrl+C (pops a queued message into the prompt)", []byte{0x03}},
		{"two Escs in one chunk", []byte{0x1B, 0x1B}},
		{"Option+a (ESC a)", []byte("\x1ba")},
		{"Up arrow", []byte("\x1b[A")},
		{"Shift+Tab, then text", []byte("\x1b[Za")},
	}
	for _, agent := range []string{"claude", "codex"} {
		prof := ProfileFor(agent)
		for _, d := range drafts {
			if IsShiftTab(d.b) {
				t.Errorf("%s: %s read as Shift+Tab", agent, d.name)
			}
			var p promptState
			p.ownerInput(d.b, prof)
			if !p.draft.holdsText() {
				t.Errorf("%s: %s left no draft", agent, d.name)
			}

			p = promptState{}
			p.beginPause()
			p.ownerInput(d.b, prof)
			if p.endPause() || !p.draft.holdsText() {
				t.Errorf("%s: %s during the pause left no draft", agent, d.name)
			}
		}
	}
}
