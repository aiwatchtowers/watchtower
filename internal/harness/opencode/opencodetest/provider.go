package opencodetest

import (
	"testing"

	"watchtower/internal/agentkind"
	"watchtower/internal/harness"
	"watchtower/internal/providers/caps"
)

// KnownProvider makes "opencode" a known AI provider for the test. Both
// launch paths ask the provider policy first (providers.Allowed), and the
// real module has no LLM row yet, so without this every start is refused as
// an unknown provider. Once the module has its LLM facet this helper goes.
func KnownProvider(t testing.TB) {
	t.Helper()
	registered := caps.RegistryView{
		IDs: func() []string {
			var ids []string
			for _, h := range harness.All() {
				if _, ok := harness.As[harness.LLM](h); ok {
					ids = append(ids, string(h.ID()))
				}
			}
			return ids
		},
		Row: func(id string) (caps.Capabilities, bool) {
			h, err := harness.Lookup(harness.ID(id))
			if err != nil {
				return caps.Capabilities{}, false
			}
			if _, ok := harness.As[harness.LLM](h); !ok {
				return caps.Capabilities{}, false
			}
			return h.Caps().LLM, true
		},
	}
	t.Cleanup(func() { caps.SetRegistryView(registered) })
	caps.SetRegistryView(caps.RegistryView{
		IDs: func() []string { return append(registered.IDs(), "opencode") },
		Row: func(id string) (caps.Capabilities, bool) {
			if id == "opencode" {
				return caps.Capabilities{Tools: caps.ToolsNone}, true
			}
			return registered.Row(id)
		},
	})
}

// Unguarded makes OpenCode, for the test, an agent whose tool calls nothing
// checks (agentkind.Descriptor.Unguarded): the refusals of Watchman for such
// an agent stay, and no shipped harness is one.
func Unguarded(t testing.TB) {
	t.Helper()
	prev := agentkind.Registry()
	t.Cleanup(func() { agentkind.SetView(func() []agentkind.Descriptor { return prev }) })
	marked := append([]agentkind.Descriptor(nil), prev...)
	for i := range marked {
		if marked[i].Kind == "opencode" {
			marked[i].Unguarded = true
		}
	}
	agentkind.SetView(func() []agentkind.Descriptor { return marked })
}
