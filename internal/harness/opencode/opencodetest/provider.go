package opencodetest

import (
	"testing"

	"watchtower/internal/agentkind"
)

// Unguarded makes OpenCode, for the test, an agent whose tool calls nothing
// checks (harness.Caps.Unguarded). No shipped harness is one; the refusals
// kept for the next one are tested on an agent that can really be launched.
func Unguarded(t testing.TB) {
	t.Helper()
	prev := agentkind.Registry()
	t.Cleanup(agentkind.KeepView())
	marked := append([]agentkind.Descriptor(nil), prev...)
	for i := range marked {
		if marked[i].Kind == "opencode" {
			marked[i].Unguarded = true
		}
	}
	agentkind.SetView(func() []agentkind.Descriptor { return marked })
}
