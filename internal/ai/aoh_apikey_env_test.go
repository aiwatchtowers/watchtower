package ai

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

// TestAOHStoredKeyReachesClaudeChild: the stored key wins over an inherited
// value in the child env; a replaced env (a probe, agent()'s allowlist) gets
// no key.
func TestAOHStoredKeyReachesClaudeChild(t *testing.T) {
	storeAOHTestKey(t, "claude", "sk-ai-test") // leak-check:allow
	t.Setenv("ANTHROPIC_API_KEY", "stale")
	c := NewClient("m", "", "")
	if got := lastEnv(c.childEnviron(), "ANTHROPIC_API_KEY"); got != "sk-ai-test" {
		t.Fatalf("child key %q", got)
	}
	c.SetChildEnv([]string{"HOME=/nowhere"})
	if got := lastEnv(c.childEnviron(), "ANTHROPIC_API_KEY"); got != "" {
		t.Fatalf("replaced env got key %q", got)
	}
}
