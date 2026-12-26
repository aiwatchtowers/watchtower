package chat

import (
	"strings"
	"testing"

	"watchtower/internal/providers"
)

// storeAOHTestKey stores a fake key for provider in a fresh HOME's data root.
func storeAOHTestKey(t *testing.T, provider, key string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	dir, err := providers.APIKeyDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := providers.WriteAPIKey(dir, provider, []byte(key)); err != nil {
		t.Fatal(err)
	}
}

// lastEnv is the value of name in env, the last entry winning ("" if unset).
func lastEnv(env []string, name string) string {
	v := ""
	for _, kv := range env {
		if k, val, ok := strings.Cut(kv, "="); ok && k == name {
			v = val
		}
	}
	return v
}

// TestAOHStoredKeyReachesChatChild: the chat child gets the stored key, and
// claude.ai mode counts it as an API key (off), as for an inherited one.
func TestAOHStoredKeyReachesChatChild(t *testing.T) {
	storeAOHTestKey(t, "claude", "sk-chat-test") // leak-check:allow
	t.Setenv("ANTHROPIC_API_KEY", "")
	if got := lastEnv(claudeEnv(ClaudeOptions{}), "ANTHROPIC_API_KEY"); got != "sk-chat-test" {
		t.Fatalf("child key %q", got)
	}
	if on, _ := ClaudeAIAvailability([]string{}, "claude", "main"); on {
		t.Fatal("claude.ai mode stayed on with a stored API key")
	}
}
