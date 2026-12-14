package providers

import (
	"testing"

	"watchtower/internal/config"
	"watchtower/internal/providers/caps"
)

// withThirdQuotaLLM installs a registry view with one more LLM module,
// "third", that has a subscription quota (this package's tests have no
// harness registry).
func withThirdQuotaLLM(t *testing.T) {
	t.Helper()
	row := caps.Capabilities{Tools: caps.ToolsNone, Quota: true}
	caps.SetRegistryView(caps.RegistryView{
		IDs: func() []string { return []string{"claude", "codex", "ollama", "third"} },
		Row: func(id string) (caps.Capabilities, bool) {
			if id == "third" {
				return row, true
			}
			return caps.For(id)
		},
	})
	t.Cleanup(func() { caps.SetRegistryView(caps.RegistryView{}) })
}

func TestCatalogPeer(t *testing.T) {
	withThirdQuotaLLM(t)
	cfgWith := func(reserve string, peers ...string) *config.Config {
		cfg := &config.Config{}
		cfg.AI.Provider = "claude"
		cfg.AI.Fallback.Enabled = true
		cfg.AI.Fallback.Provider = reserve
		cfg.AI.Fallback.Peers = peers
		return cfg
	}
	all := func(string) bool { return true }
	wiredOnly := func(id string) bool { return id != "third" }

	// The default list gives today's table peers, whatever the reserve.
	for _, cfg := range []*config.Config{nil, cfgWith("codex"), cfgWith(""), cfgWith("codex", "claude", "codex")} {
		for cur, want := range map[string]string{"claude": "codex", "codex": "claude", "ollama": ""} {
			if got := CatalogPeer(cur, cfg, all); got != want {
				t.Errorf("default list: CatalogPeer(%s) = %q, want %q", cur, got, want)
			}
		}
	}
	// An unavailable (unwired) entry ahead in the list is skipped.
	cfg := cfgWith("third", "third", "claude", "codex")
	if got := CatalogPeer("claude", cfg, wiredOnly); got != "codex" {
		t.Errorf("[third claude codex], third unwired: claude shows %q, want codex", got)
	}
	if got := CatalogPeer("codex", cfg, wiredOnly); got != "claude" {
		t.Errorf("[third claude codex], third unwired: codex shows %q, want claude", got)
	}
	// The configured reserve wins over list order when it pairs and runs.
	cfg = cfgWith("third", "claude", "codex", "third")
	if got := CatalogPeer("claude", cfg, all); got != "third" {
		t.Errorf("[claude codex third], reserve third: claude shows %q, want third", got)
	}
	if got := CatalogPeer("third", cfg, all); got != "claude" {
		t.Errorf("[claude codex third], reserve third: third shows %q, want claude", got)
	}
	// Outside the list: nothing.
	if got := CatalogPeer("codex", cfgWith("third", "claude", "third"), all); got != "" {
		t.Errorf("codex outside the list shows %q", got)
	}
}
