package harness

import (
	"testing"

	"watchtower/internal/agentkind"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
)

func TestViews_SessionKindsAndLLMCapsFromModules(t *testing.T) {
	r := newRegistry()
	r.register(fakeSession{fake{id: "alpha", caps: Caps{Session: SessionCaps{IdleSignal: true}}}})
	r.register(fakeLLM{fake{id: "beta", caps: llmCaps}})
	r.register(fake{id: "gamma"})

	kinds := r.sessionKinds()
	if len(kinds) != 1 || kinds[0] != (agentkind.Descriptor{Kind: "alpha", Label: "alpha-cli", DisplayName: "Fake alpha"}) {
		t.Fatalf("sessionKinds = %+v, want only alpha's row", kinds)
	}
	if c, ok := r.llmCaps("beta"); !ok || c != llmCaps.LLM {
		t.Fatalf("llmCaps(beta) = %+v, %v; want the module's row", c, ok)
	}
	for _, id := range []string{"alpha", "gamma", "nope", ""} {
		if _, ok := r.llmCaps(id); ok {
			t.Errorf("llmCaps(%q) answered for a module without the LLM facet", id)
		}
	}
}

// With no module registered (this task's state) the views installed at
// init leave agentkind's and providers' tables exactly as they were.
func TestViews_NoModuleKeepsTables(t *testing.T) {
	if len(All()) != 0 {
		t.Skip("modules are registered in this binary")
	}
	if got := agentkind.Names(); len(got) != 2 || got[0] != string(agentkind.Claude) || got[1] != string(agentkind.Codex) {
		t.Fatalf("agentkind.Names() = %v under the view, want the table", got)
	}
	for _, p := range providers.All() {
		want, _ := caps.For(p.ID)
		if p.Caps != want {
			t.Errorf("provider %s caps %+v under the view, want the table's %+v", p.ID, p.Caps, want)
		}
	}
}
