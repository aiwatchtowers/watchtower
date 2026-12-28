package sessionhost

import (
	"bytes"
	"time"

	"watchtower/internal/sessionagent"
)

// Profile is how lines are typed into one agent's terminal prompt — the Go
// twin of WatchtowerCore's AgentInputProfile (spec 2026-10-12 §8). The text
// itself always goes as one bracketed paste (PastePayload); the profile holds
// what follows it and what the owner-draft tracker must know about the
// agent's composer.
type Profile struct {
	// Submit is the key pressed after the pause, as a write of its own.
	Submit []byte
	// Newline is the agent's own composer key that inserts a line break
	// instead of submitting, read as a draft; nil when the agent has none
	// beyond the ones IsSubmit knows for every agent.
	Newline []byte
	// PasteSettle is a hand-off's pause between its paste and its Return.
	PasteSettle time.Duration
	// SubmitSettle is the same pause for an ask's answer.
	SubmitSettle time.Duration
	// ExactDraft: the owner's Backspace is known to erase one typed rune,
	// so an erased draft frees the prompt (draftModel). The agent's own
	// fact (Claude Code and OpenCode have it); a shell's, an unknown
	// agent's and Codex's draft stays inexact after any key until a submit.
	ExactDraft bool
	// ReportsTools: the agent's hooks report its tool calls
	// (sessionagent.HookToolReporter), so the first Return takes a last look
	// at them too.
	ReportsTools bool
}

// ProfileFor returns the agent's profile: Return submits, the pauses are
// the same for every agent, and the newline key and exact Backspace are the
// agent's own (sessionagent.Adapter.ComposerNewline, ComposerExactBackspace). A shell or an unknown agent is
// typed into as Claude Code's, as TerminalCenter.inputProfile does.
func ProfileFor(agent string) Profile {
	p := Profile{Submit: []byte{0x0D}, PasteSettle: 150 * time.Millisecond, SubmitSettle: 500 * time.Millisecond}
	if a, ok := sessionagent.Of(agent); ok {
		p.Newline = a.ComposerNewline()
		p.ExactDraft = a.ComposerExactBackspace()
		if r, ok := a.(sessionagent.HookToolReporter); ok {
			p.ReportsTools = r.ReportsToolCalls()
		}
	}
	return p
}

// IsSubmit reports whether the owner's input submits the agent's prompt: it
// ends in the profile's Submit (a plain Return) that does not follow ESC
// (Option+Return), does not end in the profile's Newline, and whose last
// printable input before it — in this chunk or earlier ones
// (backslashBefore), escape sequences and paste brackets skipped — is not
// `\` (`\` then Return is a line break). Anything else is a draft, but for
// Shift+Tab (IsShiftTab), which leaves the prompt as it was. When
// unsure the input counts as a draft, which costs the owner a Return of
// their own, never a line submitted with theirs. Twin of
// TerminalCenter.isSubmit. The prompt state reads keys through the draft
// model (draft.go), byte by byte; this whole-chunk reading is kept as the
// rule the PROJ-12 guards pin (TestIsSubmitPerProfile,
// TestProj12_ShiftTabKeepsTheDraftState) and the model must agree with.
func IsSubmit(b []byte, backslashBefore bool, p Profile) bool {
	if len(p.Newline) > 0 && bytes.HasSuffix(b, p.Newline) {
		return false
	}
	if len(p.Submit) == 0 || !bytes.HasSuffix(b, p.Submit) {
		return false
	}
	body := b[:len(b)-len(p.Submit)]
	if len(body) > 0 && body[len(body)-1] == 0x1B {
		return false
	}
	return !EndsAfterBackslash(body, backslashBefore)
}

// IsShiftTab reports whether the owner's input is exactly Shift+Tab
// (`ESC [ Z`, the whole chunk). Claude Code and Codex read it as a mode
// switch, which neither puts text into the prompt nor takes any out, so the
// draft state stays as it was (#1748) — during a line's pause too, since
// the line stays whole. Esc and Ctrl+C are deliberately not exempt (asks
// #1256, #1261): Claude Code's cancel moves a queued follow-up message back
// into the prompt, so after them the prompt may hold the owner's text and
// an answer's Return would submit it with theirs. Every other key — cursor
// keys too (Up recalls history) — stays a draft by IsSubmit's rule. Under
// an extended keyboard protocol (kitty `CSI u`) Shift+Tab still reads as a
// draft, which fails safe. Twin of TerminalCenter.isShiftTab.
func IsShiftTab(b []byte) bool {
	return string(b) == "\x1b[Z"
}

// EndsAfterBackslash reports whether, after b, the last printable input is
// `\` with only escape sequences (CSI `ESC [ … final`, SS3 `ESC O x`,
// `ESC x`) since — paste brackets are CSI sequences too. A CR or LF ends the
// line and clears it; any other byte keeps it as it was (fail safe: a
// draft). Twin of TerminalCenter.endsAfterBackslash.
func EndsAfterBackslash(b []byte, backslashBefore bool) bool {
	pending := backslashBefore
	for i := 0; i < len(b); {
		c := b[i]
		i++
		switch {
		case c == 0x1B:
			i = escapeSequenceEnd(b, i)
		case c == 0x0D || c == 0x0A:
			pending = false
		case c >= 0x20 && c <= 0x7E || c >= 0x80:
			pending = c == '\\'
		}
	}
	return pending
}

// escapeSequenceEnd returns the index just past the escape sequence whose
// ESC came right before start.
func escapeSequenceEnd(b []byte, start int) int {
	if start >= len(b) {
		return start
	}
	i := start + 1
	switch b[start] {
	case '[':
		// Parameters and intermediates, then one final byte 0x40–0x7E.
		for i < len(b) && (b[i] < 0x40 || b[i] > 0x7E) {
			i++
		}
		if i == len(b) {
			return i
		}
		return i + 1
	case 'O':
		if i >= len(b) {
			return i
		}
		return i + 1
	default:
		return i
	}
}
