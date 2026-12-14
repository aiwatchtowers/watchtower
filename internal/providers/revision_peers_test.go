package providers

import (
	"testing"

	"watchtower/internal/config"
)

// goldenDefaultRevision is RoutingRevision of revisionConfig with the
// default fallback list. It was the same before ai.fallback.peers existed:
// a config without the key must keep its revision, or every stored
// attempt would read as made under another routing config.
const goldenDefaultRevision = "11cd7d92f020b74ac7a11283dc9783a7c787b2e5b0f5be1020558e6266d753a4"

func revisionConfig(peers []string) *config.Config {
	cfg := &config.Config{ClaudePath: "/opt/claude"}
	cfg.AI.Provider = "claude"
	cfg.AI.OllamaURL = "http://localhost:11434"
	cfg.AI.ContextBudget = 150000
	cfg.AI.Workers = 4
	cfg.AI.Fallback = config.AIFallbackConfig{Enabled: true, Provider: "codex", Peers: peers}
	return cfg
}

// The default list — absent, empty or spelled out — gives one revision, the
// golden one; a custom list gives another.
func TestRoutingRevisionDefaultPeers(t *testing.T) {
	for _, peers := range [][]string{nil, {}, {"claude", "codex"}} {
		if got := RoutingRevision(revisionConfig(peers)); got != goldenDefaultRevision {
			t.Fatalf("peers %v: revision %s, want the golden %s", peers, got, goldenDefaultRevision)
		}
	}
	if RoutingRevision(revisionConfig([]string{"claude", "ollama"})) == goldenDefaultRevision {
		t.Fatal("a custom fallback list is omitted from the revision")
	}
}
