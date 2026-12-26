package harness

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"watchtower/internal/config"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
)

// fake is a test module: a bare harness with the caps it is given.
type fake struct {
	id   ID
	caps Caps
}

func (f fake) ID() ID { return f.id }
func (f fake) Info() Info {
	return Info{Label: string(f.id) + "-cli", DisplayName: "Fake " + string(f.id)}
}
func (f fake) Caps() Caps   { return f.caps }
func (f fake) Setup() Setup { return nil }

// fakeLLM is a test module with the LLM facet.
type fakeLLM struct{ fake }

func (fakeLLM) ClassifyFailure(error) providers.Failure { return providers.Failure{} }

// fakeSession is a test module with the SessionAgent facet.
type fakeSession struct{ fake }

func (fakeSession) Normalize([]byte) (Event, error)  { return Event{}, nil }
func (fakeSession) ComposerNewline() []byte          { return nil }
func (fakeSession) ComposerExactBackspace() bool     { return false }
func (fakeSession) NotFoundReason() string           { return "" }
func (fakeSession) NotFoundMessage() string          { return "" }
func (fakeSession) StoresTranscriptPath() bool       { return false }
func (fakeSession) LegacyHookCommands() []LegacyHook { return nil }

var llmCaps = Caps{LLM: caps.Capabilities{Tools: caps.ToolsNone}}

func mustPanic(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r := recover()
		if r == nil {
			t.Fatalf("no panic, want one naming %q", want)
		}
		if msg, _ := r.(string); !strings.Contains(msg, want) {
			t.Fatalf("panic %v, want one naming %q", r, want)
		}
	}()
	f()
}

func TestHARNESS01_RegisterRejectsDuplicate(t *testing.T) {
	r := newRegistry()
	r.register(fake{id: "alpha"})
	mustPanic(t, "duplicate", func() { r.register(fake{id: "alpha"}) })
	if got := len(r.all()); got != 1 {
		t.Fatalf("registry holds %d modules after the refused duplicate, want 1", got)
	}
}

func TestHARNESS01_RegisterRejectsBadID(t *testing.T) {
	for _, id := range []ID{"", "Claude", "a", ID(strings.Repeat("a", 33)), "9lives", "has_underscore", "has space", "shell"} {
		t.Run(string(id), func(t *testing.T) {
			r := newRegistry()
			mustPanic(t, "bad id", func() { r.register(fake{id: id}) })
		})
	}
	// The edges the pattern allows.
	r := newRegistry()
	r.register(fake{id: "ab"})
	r.register(fake{id: ID("a" + strings.Repeat("b", 31))})
	r.register(fake{id: "open-code2"})
}

func TestHARNESS01_RegisterRejectsCapsFacetMismatch(t *testing.T) {
	gatedLLM := llmCaps.LLM
	gatedLLM.ChatGate = true
	cases := []struct {
		name string
		h    Harness
		want string
	}{
		{"llm caps without the LLM facet", fake{id: "alpha", caps: llmCaps}, "Caps.LLM is set"},
		{"LLM facet without llm caps", fakeLLM{fake{id: "alpha"}}, "implements LLM but Caps.LLM is zero"},
		{"session caps without the SessionAgent facet",
			fake{id: "alpha", caps: Caps{Session: SessionCaps{IdleSignal: true}}}, "Caps.Session is set"},
		{"SessionAgent facet without session caps", fakeSession{fake{id: "alpha"}}, "implements SessionAgent but Caps.Session is zero"},
		{"launch via CLI without the SessionAgent facet",
			fake{id: "alpha", caps: Caps{LaunchViaCLI: true}}, "Caps.LaunchViaCLI is set but the module does not implement SessionAgent"},
		{"quota without the LLM facet", fake{id: "alpha", caps: Caps{Quota: true}}, "Caps.Quota is set but the module does not implement LLM"},
		{"quota that disagrees with the LLM row", fakeLLM{fake{id: "alpha", caps: Caps{LLM: llmCaps.LLM, Quota: true}}},
			"Caps.Quota disagrees with Caps.LLM.Quota"},
		{"a native route without NativeLines",
			fakeSession{fake{id: "alpha", caps: Caps{Session: SessionCaps{NativeRoute: "socket"}}}}, "NativeLines implemented is false"},
		{"a chat gate without GatedChild", fakeLLM{fake{id: "alpha", caps: Caps{LLM: gatedLLM}}}, "GatedChild implemented is false"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRegistry()
			mustPanic(t, c.want, func() { r.register(c.h) })
		})
	}
	// Matching caps and facets register.
	r := newRegistry()
	quota := llmCaps.LLM
	quota.Quota = true
	r.register(fakeLLM{fake{id: "alpha", caps: Caps{LLM: quota, Quota: true}}})
	r.register(fakeSession{fake{id: "beta", caps: Caps{Session: SessionCaps{IdleSignal: true}, LaunchViaCLI: true}}})
	r.register(fake{id: "gamma"})
}

func TestHARNESS01_AllKeepsOrder(t *testing.T) {
	r := newRegistry()
	for _, id := range []ID{"zulu", "alpha", "mike"} {
		r.register(fake{id: id})
	}
	var got []string
	for _, h := range r.all() {
		got = append(got, string(h.ID()))
	}
	if strings.Join(got, ",") != "zulu,alpha,mike" {
		t.Fatalf("all() = %v, want registration order zulu,alpha,mike", got)
	}
	// All hands out a copy: a caller cannot reorder the registry.
	r.all()[0] = fake{id: "xray"}
	if r.all()[0].ID() != "zulu" {
		t.Fatal("all() returned the registry's own slice")
	}
}

func TestHARNESS01_WithAndAsFindFacets(t *testing.T) {
	r := newRegistry()
	r.register(fakeSession{fake{id: "alpha", caps: Caps{Session: SessionCaps{IdleSignal: true}}}})
	r.register(fake{id: "beta"})
	r.register(fakeLLM{fake{id: "gamma", caps: llmCaps}})
	r.register(fakeLLM{fake{id: "delta", caps: llmCaps}})
	var got []string
	for _, h := range with[LLM](r) {
		got = append(got, string(h.ID()))
	}
	if strings.Join(got, ",") != "gamma,delta" {
		t.Fatalf("with[LLM] = %v, want gamma,delta in registration order", got)
	}
	h, _ := r.lookup("beta")
	if _, ok := As[LLM](h); ok {
		t.Fatal("As[LLM] found the facet on a module without it")
	}
	h, _ = r.lookup("gamma")
	if _, ok := As[LLM](h); !ok {
		t.Fatal("As[LLM] missed the facet")
	}
}

func TestHARNESS02_UnknownIDNeverFallsBack(t *testing.T) {
	r := newRegistry()
	r.register(fake{id: "alpha"})
	r.register(fake{id: "beta"})

	if _, err := r.lookup("nope"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("lookup(nope) err = %v, want ErrUnknown", err)
	}
	if _, err := r.lookup(""); !errors.Is(err, ErrUnknown) {
		t.Fatalf("lookup(\"\") err = %v, want ErrUnknown (only Resolve maps the empty id)", err)
	}

	cfg := &config.Config{}
	cfg.Workbench.DefaultAgent = "beta"
	h, err := r.resolve("", cfg)
	if err != nil || h.ID() != "beta" {
		t.Fatalf("resolve(\"\", default beta) = %v, %v; want beta", h, err)
	}
	h, err = r.resolve("nope", cfg)
	if !errors.Is(err, ErrUnknown) || h != nil {
		t.Fatalf("resolve(nope) = %v, %v; want nil, ErrUnknown — never the default or the first module", h, err)
	}
	if !strings.Contains(err.Error(), `"nope"`) {
		t.Fatalf("resolve(nope) err %q does not name the id", err)
	}
	// A default naming a module this build lacks is unknown too.
	cfg.Workbench.DefaultAgent = "gone"
	if _, err := r.resolve("", cfg); !errors.Is(err, ErrUnknown) {
		t.Fatalf("resolve(\"\", default gone) err = %v, want ErrUnknown", err)
	}
}

func TestHARNESS02_EmptyIDWithoutConfiguredDefault(t *testing.T) {
	r := newRegistry()
	r.register(fake{id: "alpha"})
	// An old config with no default_agent and a nil config both read as the
	// built-in default, which this registry does not hold: unknown, never
	// the first module.
	for _, cfg := range []*config.Config{nil, {}} {
		h, err := r.resolve("", cfg)
		if !errors.Is(err, ErrUnknown) || h != nil {
			t.Fatalf("resolve(\"\", %v) = %v, %v; want nil, ErrUnknown", cfg, h, err)
		}
		if !strings.Contains(err.Error(), `"`+string(DefaultID)+`"`) {
			t.Fatalf("err %q does not name the built-in default", err)
		}
	}
}

func ids(hs []Harness) []ID {
	out := make([]ID, len(hs))
	for i, h := range hs {
		out[i] = h.ID()
	}
	return out
}

// Go runs the modules' init functions in dependency order, so the
// registration order is not the display order; Order fixes it after every
// module registered.
func TestHARNESS01_OrderPutsNamedModulesFirst(t *testing.T) {
	r := newRegistry()
	for _, id := range []ID{"delta", "ollama", "codex", "beta"} {
		r.register(fake{id: id})
	}
	// "claude" is not registered in this build: a named id with no module
	// is skipped, not an error.
	r.order([]ID{"claude", "codex", "ollama"})
	want := []ID{"codex", "ollama", "delta", "beta"}
	if got := ids(r.all()); !slices.Equal(got, want) {
		t.Fatalf("all() after order = %v, want %v", got, want)
	}
	// The views and Lookup read the same list.
	var kinds []ID
	for _, e := range r.entries() {
		kinds = append(kinds, e.h.ID())
	}
	if !slices.Equal(kinds, want) {
		t.Fatalf("entries() after order = %v, want %v", kinds, want)
	}
	if _, err := r.lookup("beta"); err != nil {
		t.Fatalf("lookup after order: %v", err)
	}
}

func TestHARNESS01_OrderRejectsDuplicate(t *testing.T) {
	r := newRegistry()
	r.register(fake{id: "codex"})
	mustPanic(t, "duplicate", func() { r.order([]ID{"codex", "codex"}) })
	mustPanic(t, "bad id", func() { r.order([]ID{"Codex"}) })
}
