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

// The views init installs read the program's registry: a module registered
// there shows up in agentkind's kinds and in its provider's caps row, with
// the rows it declared at Register.
func TestViews_InitInstallsViewsOverTheGlobalRegistry(t *testing.T) {
	saved := global
	global = newRegistry()
	t.Cleanup(func() { global = saved })

	first := providers.IDs()[0]
	row, _ := caps.For(first)
	row.Images = !row.Images
	row.ChatGate = false // the fake implements no GatedChild
	global.register(fakeLLM{fake{id: ID(first), caps: Caps{LLM: row, Quota: row.Quota}}})
	global.register(fakeSession{fake{id: "newagent", caps: Caps{Session: SessionCaps{IdleSignal: true}}}})

	if !agentkind.IsAgent("newagent") {
		t.Fatalf("agentkind.Names() = %v, want the registered session module", agentkind.Names())
	}
	if c, _ := providers.CapsFor(first); c != row {
		t.Fatalf("providers.CapsFor(%s) = %+v, want the module's row", first, c)
	}
}

// shifty answers its first Info and Caps calls with one row and every later
// call with another: the views must serve the rows of Register.
type shifty struct {
	fakeSession
	calls *int
}

func (s shifty) Info() Info {
	*s.calls++
	if *s.calls > 2 {
		return Info{Label: "changed"}
	}
	return s.fakeSession.Info()
}

func (s shifty) Caps() Caps {
	*s.calls++
	if *s.calls > 2 {
		return Caps{}
	}
	return s.fakeSession.Caps()
}

func TestViews_ServeTheRowsOfRegister(t *testing.T) {
	r := newRegistry()
	calls := 0
	r.register(shifty{fakeSession{fake{id: "alpha", caps: Caps{Session: SessionCaps{IdleSignal: true}}}}, &calls})
	after := calls
	kinds := r.sessionKinds()
	if len(kinds) != 1 || kinds[0].Label != "alpha-cli" {
		t.Fatalf("sessionKinds = %+v, want the row declared at Register", kinds)
	}
	if calls != after {
		t.Fatalf("the view called the module %d times after Register, want 0", calls-after)
	}
}
