package all

import (
	"errors"
	"slices"
	"testing"

	"watchtower/internal/harness"
)

// displayOrder is the registration (display) order the plan fixes for the
// modules phase 0 moves in (D7: today's order). Go runs the modules' init
// functions in dependency order, then by import path, so a module that
// imports more than another can register later than its path suggests;
// this pin catches that the moment it happens.
// copilot follows opencode; the plan puts agy between them when it moves in.
var displayOrder = []harness.ID{"claude", "codex", "ollama", "opencode", "copilot"}

func TestAll_RegistersInDisplayOrder(t *testing.T) {
	var got []harness.ID
	for _, h := range harness.All() {
		got = append(got, h.ID())
	}
	var want []harness.ID
	for _, id := range displayOrder {
		if slices.Contains(got, id) {
			want = append(want, id)
		}
	}
	if !slices.Contains(got, "ollama") {
		t.Fatalf("harness.All() = %v: the ollama module is not registered", got)
	}
	if !slices.Equal(got[:len(want)], want) {
		t.Fatalf("harness.All() = %v, want %v first, in that order", got, want)
	}
}

// The session id of an OpenCode session is the app's (AppSessionID), so a
// terminal_sessions row of it needs one, like Claude's.
func TestValidKind_OpenCodeNeedsItsSessionID(t *testing.T) {
	if err := validKind("opencode", "ses_example"); err != nil {
		t.Errorf("validKind(opencode, id) = %v, want it accepted", err)
	}
	if err := validKind("opencode", ""); !errors.Is(err, errAppSessionIDMissing) {
		t.Errorf("validKind(opencode, no id) = %v, want %v", err, errAppSessionIDMissing)
	}
}

// Only Claude Code draws a dialog of its own (#3700): the same tool name in
// another agent's hook input, in Claude Code's shape or in camelCase, marks
// nothing, so its sessions never store a terminal dialog.
func TestAll_OnlyClaudeDrawsATerminalDialog(t *testing.T) {
	const tool = "mcp__computer-use__request_access"
	agents := 0
	for _, h := range harness.All() {
		a, ok := harness.As[harness.SessionAgent](h)
		if !ok {
			continue
		}
		agents++
		for _, raw := range []string{
			`{"hook_event_name":"PreToolUse","session_id":"s","tool_use_id":"t","tool_name":"` + tool + `"}`,
			`{"sessionId":"s","toolCallId":"t","toolName":"` + tool + `","toolArgs":{}}`,
			`{"event":"tool.execute.before","session_id":"s","payload":{"tool":"` + tool + `","sessionID":"s","id":"t","input":{}}}`,
		} {
			ev, err := a.Normalize([]byte(raw))
			if err == nil && ev.DrawsDialog && h.ID() != "claude" {
				t.Errorf("%s says %s draws a dialog", h.ID(), raw)
			}
		}
	}
	if agents < 2 {
		t.Fatalf("%d session agents registered", agents)
	}
}
