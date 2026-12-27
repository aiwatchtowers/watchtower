package digest

import (
	"strings"
	"testing"

	"watchtower/internal/harness/claude"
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

func TestAOHStoredKeyReachesClaudeGeneratorChild(t *testing.T) {
	storeAOHTestKey(t, "claude", "sk-digest-test") // leak-check:allow
	t.Setenv("ANTHROPIC_API_KEY", "stale")
	if got := lastEnv(claude.ChildEnv(nil, "CLAUDECODE"), "ANTHROPIC_API_KEY"); got != "sk-digest-test" {
		t.Fatalf("child key %q", got)
	}
}
