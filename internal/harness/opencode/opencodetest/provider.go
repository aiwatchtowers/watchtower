package opencodetest

import (
	"testing"

	"watchtower/internal/agentkind"
)

// Guarded makes OpenCode, for the test, an agent Watchman may take. The
// module is Unguarded until Normalize maps its tools, and that refusal comes
// before the plugin gate (watchmangoal.Enforced), which a real session thus
// never reaches; the tests of the gate need an agent that does.
func Guarded(t testing.TB) {
	t.Helper()
	prev := agentkind.Registry()
	t.Cleanup(func() { agentkind.SetView(func() []agentkind.Descriptor { return prev }) })
	marked := append([]agentkind.Descriptor(nil), prev...)
	for i := range marked {
		if marked[i].Kind == "opencode" {
			marked[i].Unguarded = false
		}
	}
	agentkind.SetView(func() []agentkind.Descriptor { return marked })
}
