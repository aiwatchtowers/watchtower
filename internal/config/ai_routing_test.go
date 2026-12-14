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

// A custom ai.fallback.peers list (F3): a disabled fallback whose provider is
// outside the list loads; an enabled one is refused with the list named. The
// default list (absent, empty or spelled out) keeps today's refusals.
func TestAIConfigValidate_CustomPeers(t *testing.T) {
	custom := []string{"claude", "ollama"}
	off := AIConfig{Provider: "claude", Fallback: AIFallbackConfig{Provider: "codex", Peers: custom}}
	if err := off.Validate(); err != nil {
		t.Fatalf("disabled fallback outside a custom list refused: %v", err)
	}
	on := off
	on.Fallback.Enabled = true
	if err := on.Validate(); err == nil || err.Error() != "fallback provider must be claude or ollama" {
		t.Fatalf("enabled fallback outside a custom list: %v", err)
	}
	three := AIConfig{Provider: "claude", Fallback: AIFallbackConfig{Enabled: true, Peers: []string{"claude", "codex", "ollama"}}}
	if err := three.Validate(); err == nil || err.Error() != "enabled fallback requires a Claude/Codex/Ollama pair" {
		t.Fatalf("enabled fallback without a reserve under a three-entry list: %v", err)
	}
	for _, peers := range [][]string{nil, {}, {"claude", "codex"}} {
		c := AIConfig{Provider: "claude", Fallback: AIFallbackConfig{Provider: "ollama", Peers: peers}}
		if err := c.Validate(); err == nil || err.Error() != "fallback provider must be claude or codex" {
			t.Fatalf("peers %v: disabled fallback outside the default list = %v, want today's refusal", peers, err)
		}
	}

	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "ai:\n  provider: claude\n  fallback:\n    enabled: false\n    provider: codex\n    peers: [claude, ollama]\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load with a disabled fallback outside a custom list: %v", err)
	}
	if got := cfg.AI.Fallback.PeerList(); !slices.Equal(got, custom) {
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
