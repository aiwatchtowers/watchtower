package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLoadAIBucketsReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := []byte("ai:\n  provider: claude\n  model: sonnet\n  providers: {claude: {}}\n")
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.AI.Providers["claude"]; !ok {
		t.Fatal("explicit empty bucket disappeared")
	}
	got, _ := os.ReadFile(path)
	if string(got) != string(body) {
		t.Fatal("Load wrote config")
	}
	if err := os.WriteFile(path, []byte("ai:\n  providers: {unknown: {}}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("unknown empty bucket accepted")
	}
}

func TestAIConfigValidate_InvalidValueError(t *testing.T) {
	cases := []struct {
		name string
		cfg  AIConfig
		msg  string
	}{
		{"unknown preferred", AIConfig{Provider: "zz"}, `unknown AI provider "zz"`},
		{"unknown bucket", AIConfig{Provider: "claude", Providers: map[string]AIProviderConfig{"yy": {}}}, `unknown AI provider bucket "yy"`},
		{"unknown fallback", AIConfig{Provider: "claude", Fallback: AIFallbackConfig{Provider: "xx"}}, `unknown fallback provider "xx"`},
		{"fallback equals preferred", AIConfig{Provider: "claude", Fallback: AIFallbackConfig{Provider: "claude"}}, "fallback provider must differ from preferred provider"},
		{"fallback outside a pair", AIConfig{Provider: "claude", Fallback: AIFallbackConfig{Provider: "ollama"}}, "fallback provider must be claude or codex"},
		{"enabled without pair", AIConfig{Provider: "ollama", Fallback: AIFallbackConfig{Enabled: true}}, "enabled fallback requires a Claude/Codex pair"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			var invalid *InvalidValueError
			if !errors.As(err, &invalid) {
				t.Fatalf("Validate() = %v (%T), want *InvalidValueError", err, err)
			}
			if err.Error() != tc.msg {
				t.Fatalf("Validate() message = %q, want %q", err.Error(), tc.msg)
			}
		})
	}
	valid := AIConfig{Provider: "claude", Fallback: AIFallbackConfig{Enabled: true, Provider: "codex"}}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid pair rejected: %v", err)
	}
}

func TestValidate_LocalOnlyUnknownSourceIsRefused(t *testing.T) {
	// Refused with the switch off too: the tick would apply once it is on.
	for _, enabled := range []bool{true, false} {
		for _, source := range []string{"jira", "Slack", ""} {
			err := AIConfig{LocalOnly: LocalOnlyConfig{
				Enabled: enabled, Sources: []string{LocalOnlySlack, source}, Model: "local-model",
			}}.Validate()
			var invalid *InvalidValueError
			if !errors.As(err, &invalid) {
				t.Fatalf("enabled=%t source %q: Validate() = %v (%T), want *InvalidValueError", enabled, source, err, err)
			}
		}
	}
	valid := AIConfig{LocalOnly: LocalOnlyConfig{
		Enabled: true, Sources: []string{LocalOnlySlack, LocalOnlyEmail, LocalOnlyMeetings}, Model: "local-model",
	}}
	if err := valid.Validate(); err != nil {
		t.Fatalf("every known source: %v", err)
	}
}

func TestValidate_LocalOnlyEnabledWithoutModelIsRefused(t *testing.T) {
	for _, model := range []string{"", "  "} {
		err := AIConfig{LocalOnly: LocalOnlyConfig{Enabled: true, Model: model}}.Validate()
		var invalid *InvalidValueError
		if !errors.As(err, &invalid) {
			t.Fatalf("model %q: Validate() = %v (%T), want *InvalidValueError", model, err, err)
		}
	}
	off := AIConfig{LocalOnly: LocalOnlyConfig{Sources: []string{LocalOnlySlack}}}
	if err := off.Validate(); err != nil {
		t.Fatalf("switch off needs no model: %v", err)
	}
}

// A custom ai.fallback.peers list (F3): a disabled fallback whose provider is
// outside the list loads; an enabled one is refused with the list named. The
// default list (absent, empty or spelled out) keeps today's refusals.
func TestAIConfigValidate_CustomPeers(t *testing.T) {
	custom := []string{"claude", "ollama"}
	off := AIConfig{Provider: "claude", Fallback: AIFallbackConfig{Provider: "codex", Peers: custom}}
	if err := off.Validate(); err != nil {
		t.Fatalf("disabled fallback outside a custom list refused: %v", err)
	}
	// The Desktop's picker writes default-list pairs until Task 10: under a
	// custom list an enabled pair the list does not hold, or an unknown
	// entry, still loads; FallbackPeersProblem reports it.
	on := off
	on.Fallback.Enabled = true
	if err := on.Validate(); err != nil {
		t.Fatalf("enabled fallback outside a custom list refused: %v", err)
	}
	if !FallbackPeersProblem(on.Fallback.Peers, "claude", "codex", true) {
		t.Fatal("enabled pair outside the custom list: no problem reported")
	}
	if FallbackPeersProblem(on.Fallback.Peers, "claude", "codex", false) {
		t.Fatal("disabled fallback reported as a problem")
	}
	three := AIConfig{Provider: "claude", Fallback: AIFallbackConfig{Enabled: true, Peers: []string{"claude", "codex", "ollama"}}}
	if err := three.Validate(); err != nil {
		t.Fatalf("enabled fallback without a reserve under a three-entry list: %v", err)
	}
	if !FallbackPeersProblem(three.Fallback.Peers, "claude", "", true) {
		t.Fatal("enabled fallback without a reserve: no problem reported")
	}
	unknown := AIConfig{Provider: "claude", Fallback: AIFallbackConfig{Peers: []string{"claude", "gemini"}}}
	if err := unknown.Validate(); err != nil {
		t.Fatalf("unknown entry in a custom list refused: %v", err)
	}
	if !FallbackPeersProblem(unknown.Fallback.Peers, "claude", "", false) {
		t.Fatal("unknown entry: no problem reported")
	}
	if got := UnknownFallbackPeers([]string{"claude", "gemini", "codex", "x"}); !slices.Equal(got, []string{"gemini", "x"}) {
		t.Fatalf("UnknownFallbackPeers = %v", got)
	}
	if FallbackPeersProblem([]string{"claude", "codex", "ollama"}, "", "codex", true) {
		t.Fatal("a pair the custom list holds reported as a problem")
	}

	// The default list (absent, empty or spelled out) refuses as today,
	// with today's texts, and never reports a list problem.
	for _, peers := range [][]string{nil, {}, {"claude", "codex"}} {
		c := AIConfig{Provider: "claude", Fallback: AIFallbackConfig{Provider: "ollama", Peers: peers}}
		if err := c.Validate(); err == nil || err.Error() != "fallback provider must be claude or codex" {
			t.Fatalf("peers %v: disabled fallback outside the default list = %v, want today's refusal", peers, err)
		}
		e := AIConfig{Provider: "claude", Fallback: AIFallbackConfig{Enabled: true, Peers: peers}}
		if err := e.Validate(); err == nil || err.Error() != "enabled fallback requires a Claude/Codex pair" {
			t.Fatalf("peers %v: enabled fallback without a reserve = %v, want today's refusal", peers, err)
		}
		if FallbackPeersProblem(peers, "claude", "", true) {
			t.Fatalf("peers %v: the default list reported a problem", peers)
		}
	}

	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "ai:\n  provider: claude\n  fallback:\n    enabled: true\n    provider: codex\n    peers: [claude, ollama]\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load with an enabled fallback outside a custom list: %v", err)
	}
	if got := cfg.AI.Fallback.PeerList(); !slices.Equal(got, custom) {
		t.Fatalf("PeerList = %v", got)
	}
}

// WATCHTOWER_AI_FALLBACK_PEERS sets the list even when the file holds no
// ai.fallback.peers.
func TestLoadFallbackPeersEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("ai:\n  provider: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WATCHTOWER_AI_FALLBACK_PEERS", "claude,ollama")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.AI.Fallback.PeerList(); !slices.Equal(got, []string{"claude", "ollama"}) {
		t.Fatalf("PeerList = %v", got)
	}
}

// `config set ai.fallback.peers claude,codex` stores a string; Load decodes
// it into the list.
func TestLoadFallbackPeersString(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("ai:\n  fallback:\n    peers: \"claude,ollama\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.AI.Fallback.PeerList(); !slices.Equal(got, []string{"claude", "ollama"}) {
		t.Fatalf("PeerList = %v", got)
	}
}

// A pair a custom list breaks is fallback off; under the default list
// FallbackOn is exactly Fallback.Enabled (Validate refuses a bad pair).
func TestAIConfigFallbackOn(t *testing.T) {
	for _, tc := range []struct {
		name      string
		peers     []string
		preferred string
		reserve   string
		enabled   bool
		on        bool
	}{
		{"default list on", nil, "claude", "codex", true, true},
		{"default list, bad pair, still enabled", nil, "claude", "", true, true},
		{"default list off", []string{"claude", "codex"}, "claude", "codex", false, false},
		{"custom list holds the pair", []string{"claude", "codex", "ollama"}, "claude", "codex", true, true},
		{"custom list drops the reserve", []string{"claude"}, "claude", "codex", true, false},
		{"custom list, no reserve", []string{"claude", "codex", "ollama"}, "ollama", "", true, false},
		{"custom list, default preferred", []string{"claude", "codex", "ollama"}, "", "codex", true, true},
		{"custom list off", []string{"claude"}, "claude", "codex", false, false},
	} {
		a := AIConfig{Provider: tc.preferred, Fallback: AIFallbackConfig{Enabled: tc.enabled, Provider: tc.reserve, Peers: tc.peers}}
		if got := a.FallbackOn(); got != tc.on {
			t.Errorf("%s: FallbackOn = %v, want %v", tc.name, got, tc.on)
		}
		if broken := a.FallbackPairBroken(); broken != (tc.enabled && !tc.on) {
			t.Errorf("%s: FallbackPairBroken = %v", tc.name, broken)
		}
	}
}

// "claude, codex" (a space after the comma) is the default list: trimmed,
// so FallbackOn equals Enabled and the routing stays the default one.
func TestLoadFallbackPeersEnvSpaces(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("ai:\n  provider: claude\n  fallback:\n    enabled: true\n    provider: codex\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WATCHTOWER_AI_FALLBACK_PEERS", "claude, codex")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.AI.Fallback.PeerList(); !slices.Equal(got, DefaultFallbackPeers) {
		t.Fatalf("PeerList = %q, want the default list", got)
	}
	if !cfg.AI.FallbackOn() || cfg.AI.FallbackOn() != cfg.AI.Fallback.Enabled {
		t.Fatalf("FallbackOn = %v, Enabled = %v", cfg.AI.FallbackOn(), cfg.AI.Fallback.Enabled)
	}
	if got := (AIFallbackConfig{Peers: []string{" ", ""}}).PeerList(); !slices.Equal(got, DefaultFallbackPeers) {
		t.Fatalf("blank entries: PeerList = %q", got)
	}
}
