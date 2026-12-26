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

// A provider added after revisions were stored leaves the golden revision
// alone until the config uses it: as the main one, the reserve, a peer, or by
// its own models.
func TestRoutingRevisionLateProvider(t *testing.T) {
	for _, p := range All() {
		if !p.RevisionWhenUsed {
			continue
		}
		seen := map[string]string{goldenDefaultRevision: "unused"}
		for name, set := range map[string]func(*config.Config){
			"main":    func(c *config.Config) { c.AI.Provider = p.ID },
			"reserve": func(c *config.Config) { c.AI.Fallback.Provider = p.ID },
			"peer":    func(c *config.Config) { c.AI.Fallback.Peers = []string{"claude", p.ID} },
			"models": func(c *config.Config) {
				c.AI.Providers = map[string]config.AIProviderConfig{p.ID: {Models: config.AIModels{Light: "m1"}}}
			},
			"path": func(c *config.Config) {
				c.AI.Provider = p.ID
				c.Agents = map[string]config.AgentConfig{p.ID: {Path: "/opt/pinned"}}
			},
		} {
			cfg := revisionConfig(nil)
			set(cfg)
			got := RoutingRevision(cfg)
			if was, dup := seen[got]; dup {
				t.Errorf("%s: %s has the revision of %s", p.ID, name, was)
			}
			seen[got] = name
		}
		// The path of a provider nobody uses changes nothing.
		idle := revisionConfig(nil)
		idle.Agents = map[string]config.AgentConfig{p.ID: {Path: "/opt/pinned"}}
		if got := RoutingRevision(idle); got != goldenDefaultRevision {
			t.Errorf("%s: the path of an unused provider changed the revision", p.ID)
		}
	}
}

// agents.opencode.path is part of the revision while OpenCode serves a call,
// as the main provider, the reserve or a peer; a config that does not use it
// keeps its revision whatever the path.
func TestRoutingRevisionOpenCodePath(t *testing.T) {
	const id = "opencode"
	at := func(use func(*config.Config), path string) string {
		cfg := revisionConfig(nil)
		use(cfg)
		if path != "" {
			cfg.Agents = map[string]config.AgentConfig{id: {Path: path}}
		}
		return RoutingRevision(cfg)
	}
	for name, use := range map[string]func(*config.Config){
		"main":    func(c *config.Config) { c.AI.Provider = id },
		"reserve": func(c *config.Config) { c.AI.Fallback.Provider = id },
		"peer":    func(c *config.Config) { c.AI.Fallback.Peers = []string{"claude", id} },
	} {
		found, first, second := at(use, ""), at(use, "/opt/one/opencode"), at(use, "/opt/two/opencode")
		if found == first || first == second || found == second {
			t.Errorf("%s: a changed path kept the revision: %s, %s, %s", name, found, first, second)
		}
	}
	for name, use := range map[string]func(*config.Config){
		"default": func(*config.Config) {},
		"codex":   func(c *config.Config) { c.AI.Provider = "codex" },
		"copilot": func(c *config.Config) { c.AI.Fallback.Peers = []string{"claude", "copilot"} },
	} {
		if at(use, "") != at(use, "/opt/one/opencode") {
			t.Errorf("%s: the path of an unused OpenCode changed the revision", name)
		}
	}
}
