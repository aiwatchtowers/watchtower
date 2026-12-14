package all

import (
	"slices"
	"testing"

	"watchtower/internal/harness"
)

// displayOrder is the registration (display) order the plan fixes for the
// modules phase 0 moves in (D7: today's order). Go runs the modules' init
// functions in dependency order, then by import path, so a module that
// imports more than another can register later than its path suggests;
// this pin catches that the moment it happens.
// copilot follows the last module in; the plan puts it after opencode and
// agy, which take their places before it when they move in.
var displayOrder = []harness.ID{"claude", "codex", "ollama", "copilot"}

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
