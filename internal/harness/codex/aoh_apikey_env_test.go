package codex

import (
	"errors"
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

func TestAOHStoredKeyReachesCodexChild(t *testing.T) {
	storeAOHTestKey(t, "codex", "sk-codex-test") // leak-check:allow
	t.Setenv("CODEX_API_KEY", "stale")
	if got := lastEnv(codexChildEnv(), "CODEX_API_KEY"); got != "sk-codex-test" {
		t.Fatalf("generator child key %q", got)
	}
	c := NewClient("m", "", "")
	if got := lastEnv(c.childEnviron(nil), "CODEX_API_KEY"); got != "sk-codex-test" {
		t.Fatalf("client child key %q", got)
	}
	c.SetChildEnv([]string{"HOME=/nowhere"})
	if got := lastEnv(c.childEnviron(nil), "CODEX_API_KEY"); got != "" {
		t.Fatalf("replaced env got key %q", got)
	}
}

// TestAOHStatusOnlyTurnFailureHasHostReason: a turn.failed with only an
// HTTP status still reaches TerminalFailure, so the host reason is named.
func TestAOHStatusOnlyTurnFailureHasHostReason(t *testing.T) {
	for status, want := range map[int]string{403: providers.ReasonRouteRefused, 401: providers.ReasonLoginExpired} {
		got, ok := providers.HostReason(eventTurnError("m", &CodexError{Message: "refused", Status: status}))
		if !ok || got != want {
			t.Fatalf("status %d: reason %q, %v; want %q", status, got, ok, want)
		}
	}
	// A message that already types the failure keeps its category.
	quota := eventTurnError("m", &CodexError{Message: "You've hit your usage limit. Try again later.", Status: 429})
	if failureCategory(quota) != providers.Quota {
		t.Fatalf("usage limit with 429 lost Quota: %v", quota)
	}
	model := eventTurnError("m", &CodexError{Message: "The model x does not exist or you do not have access to it.", Status: 403})
	if failureCategory(model) != providers.Model {
		t.Fatalf("refused model with 403 lost Model: %v", model)
	}
	if r, ok := providers.HostReason(model); ok {
		t.Fatalf("refused model got host reason %q", r)
	}
}

func failureCategory(err error) providers.ErrorCategory {
	var f *providers.Failure
	if !errors.As(err, &f) {
		return providers.Unknown
	}
	return f.Category
}
