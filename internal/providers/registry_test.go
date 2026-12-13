package providers

import (
	"testing"

	"watchtower/internal/config"
)

func cfgWith(provider, legacy, light, strong string) *config.Config {
	return &config.Config{AI: config.AIConfig{
		Provider: provider,
		Model:    legacy,
		Models:   config.AIModels{Light: light, Strong: strong},
	}}
}

func TestResolveModelsFor(t *testing.T) {
	tests := []struct {
		name                  string
		cfg                   *config.Config
		provider              string
		wantLight, wantStrong string
	}{
		{
			name:     "claude defaults are aliases",
			cfg:      cfgWith("claude", "", "", ""),
			provider: "claude", wantLight: "haiku", wantStrong: "opus",
		},
		{
			name:     "config overrides win over defaults",
			cfg:      cfgWith("claude", "", "sonnet", "sonnet"),
			provider: "claude", wantLight: "sonnet", wantStrong: "sonnet",
		},
		{
			name:     "pinned full claude ids resolve to their family alias",
			cfg:      cfgWith("claude", "", "claude-haiku-4-5-20251001", "claude-opus-4-6"),
			provider: "claude", wantLight: "haiku", wantStrong: "opus",
		},
		{
			name:     "legacy ai.model fills strong only",
			cfg:      cfgWith("claude", "claude-sonnet-4-5", "", ""),
			provider: "claude", wantLight: "haiku", wantStrong: "sonnet",
		},
		{
			name:     "legacy ai.model equal to the retired seeded default is unset",
			cfg:      cfgWith("claude", config.DefaultAIModel, "", ""),
			provider: "claude", wantLight: "haiku", wantStrong: "opus",
		},
		{
			name:     "models.strong beats legacy ai.model",
			cfg:      cfgWith("claude", "claude-opus-4-6", "", "sonnet"),
			provider: "claude", wantLight: "haiku", wantStrong: "sonnet",
		},
		{
			name:     "retired codex pins resolve to the tier defaults",
			cfg:      cfgWith("codex", "", "gpt-5.4-mini", "gpt-5.5"),
			provider: "codex", wantLight: "gpt-5.6-luna", wantStrong: "gpt-5.6-sol",
		},
		{
			name:     "current codex pins stay",
			cfg:      cfgWith("codex", "", "gpt-6-luna", "gpt-6.1-sol"),
			provider: "codex", wantLight: "gpt-6-luna", wantStrong: "gpt-6.1-sol",
		},
		{
			name:     "gpt-5.6 codex pins are current and stay",
			cfg:      cfgWith("codex", "", "gpt-5.6-luna", "gpt-5.6-sol"),
			provider: "codex", wantLight: "gpt-5.6-luna", wantStrong: "gpt-5.6-sol",
		},
		{
			name:     "bare gpt-5 and gpt-5-codex pins are retired",
			cfg:      cfgWith("codex", "", "gpt-5", "gpt-5.3-codex"),
			provider: "codex", wantLight: "gpt-5.6-luna", wantStrong: "gpt-5.6-sol",
		},
		{
			name:     "codex defaults",
			cfg:      cfgWith("codex", "", "", ""),
			provider: "codex", wantLight: "gpt-5.6-luna", wantStrong: "gpt-5.6-sol",
		},
		{
			name:     "codex ignores carried-over claude seeded default",
			cfg:      cfgWith("codex", config.DefaultAIModel, "", ""),
			provider: "codex", wantLight: "gpt-5.6-luna", wantStrong: "gpt-5.6-sol",
		},
		{
			name:     "ollama single model configures both tiers",
			cfg:      cfgWith("ollama", "", "", "llama4:70b"),
			provider: "ollama", wantLight: "llama4:70b", wantStrong: "llama4:70b",
		},
		{
			name:     "ollama unconfigured resolves to empty, never an invented literal",
			cfg:      cfgWith("ollama", "", "", ""),
			provider: "ollama", wantLight: "", wantStrong: "",
		},
		{
			name:     "config overrides never leak into a non-active provider",
			cfg:      cfgWith("claude", "", "claude-haiku-4-5-20251001", "claude-opus-4-6"),
			provider: "codex", wantLight: "gpt-5.6-luna", wantStrong: "gpt-5.6-sol",
		},
		{
			name:     "legacy ai.model never leaks into a non-active provider",
			cfg:      cfgWith("claude", "claude-opus-4-6", "", ""),
			provider: "ollama", wantLight: "", wantStrong: "",
		},
		{
			name:     "ollama explicit light stays",
			cfg:      cfgWith("ollama", "", "qwen3:8b", "llama4:70b"),
			provider: "ollama", wantLight: "qwen3:8b", wantStrong: "llama4:70b",
		},
		{
			name:     "unknown provider resolves as claude",
			cfg:      cfgWith("whatever", "", "", ""),
			provider: "whatever", wantLight: "haiku", wantStrong: "opus",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			light, strong := ResolveModelsFor(tt.cfg, tt.provider)
			if light != tt.wantLight || strong != tt.wantStrong {
				t.Fatalf("ResolveModelsFor() = (%q, %q), want (%q, %q)", light, strong, tt.wantLight, tt.wantStrong)
			}
		})
	}
}

func TestByID(t *testing.T) {
	if got := ByID("codex").ID; got != "codex" {
		t.Errorf("ByID(codex).ID = %q", got)
	}
	if got := ByID("").ID; got != "claude" {
		t.Errorf("ByID(\"\").ID = %q, want claude fallback", got)
	}
	if got := ByID("ollama"); !got.LiveModels || got.Kind != "http" {
		t.Errorf("ByID(ollama) = %+v, want http kind with live models", got)
	}
}

func TestAllIsACopy(t *testing.T) {
	a := All()
	a[0].ID = "mutated"
	if All()[0].ID != "claude" {
		t.Fatal("All() must return a copy, not the registry backing array")
	}
}

// Lookup finds only a registered id; ByID's claude fallback is not a match.
func TestLookup_ExactIDOnly(t *testing.T) {
	for _, id := range IDs() {
		if p, ok := Lookup(id); !ok || p.ID != id {
			t.Errorf("Lookup(%q) = %q, %v; want the row", id, p.ID, ok)
		}
	}
	for _, id := range []string{"", "unknown"} {
		if _, ok := Lookup(id); ok {
			t.Errorf("Lookup(%q) found a row; want none", id)
		}
	}
}

// Only a CLI provider can run on the owner's own plan, and a plan row is
// complete: the consent text prints every field.
func TestRegistry_SubscriptionRowsComplete(t *testing.T) {
	for _, p := range All() {
		s := p.Subscription
		if s == (Subscription{}) {
			continue
		}
		if p.Kind != "cli" {
			t.Errorf("%s: a subscription on a %s provider", p.ID, p.Kind)
		}
		if s.AgentName == "" || s.Plan == "" || s.Usage == "" || s.Limit == "" {
			t.Errorf("%s: incomplete subscription %+v", p.ID, s)
		}
	}
}

// The harness registry's caps view replaces a provider's row when it
// answers for that id, in CapsFor, CapsOf, ByID and All; an unset view or a
// false answer leaves the caps table. Pairs reads the table only (see its
// comment).
func TestSetCapsView_OverlaysRows(t *testing.T) {
	t.Cleanup(func() { SetCapsView(nil) })
	first := IDs()[0]
	table, _ := CapsFor(first)
	module := table
	module.Images = !table.Images
	SetCapsView(func(id string) (Capabilities, bool) {
		c := module
		c.ReservePeer = "not-a-peer" // the table's peer must win
		return c, id == first
	})
	if c, _ := CapsFor(first); c != module {
		t.Fatalf("CapsFor(%s) = %+v, want the module's row", first, c)
	}
	if CapsOf("") != module || ByID(first).Caps != module || All()[0].Caps != module {
		t.Fatal("CapsOf, ByID or All read past the view")
	}
	for _, p := range All()[1:] {
		if c, _ := CapsFor(p.ID); c != p.Caps {
			t.Fatalf("CapsFor(%s) disagrees with All()", p.ID)
		}
	}
	SetCapsView(nil)
	if c, _ := CapsFor(first); c != table {
		t.Fatal("an unset view did not restore the table's row")
	}
}
