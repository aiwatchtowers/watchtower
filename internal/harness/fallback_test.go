package harness

import (
	"testing"

	"watchtower/internal/config"
	"watchtower/internal/providers/caps"
)

// quotaLLM is an LLM module that reports a subscription quota.
func quotaLLM(id ID) fakeLLM {
	row := caps.Capabilities{Tools: caps.ToolsNone, Quota: true}
	return fakeLLM{fake{id: id, caps: Caps{LLM: row, Quota: true}}}
}

func fallbackRegistry() *registry {
	r := newRegistry()
	r.register(quotaLLM("claude"))
	r.register(quotaLLM("codex"))
	r.register(quotaLLM("third"))
	r.register(fakeLLM{fake{id: "noquota", caps: llmCaps}})
	r.register(fakeSession{fake{id: "sessiononly", caps: Caps{Session: SessionCaps{IdleSignal: true}}}})
	// OpenCode with an LLM facet: it reports no plan quota.
	r.register(fakeLLM{fake{id: "opencode", caps: llmCaps}})
	return r
}

func reserveOf(t *testing.T, r *registry, cur ID, cfg *config.Config) ID {
	t.Helper()
	h, ok := r.reservePeer(cur, cfg)
	if !ok {
		return ""
	}
	return h.ID()
}

func withPeers(peers ...string) *config.Config {
	cfg := &config.Config{}
	cfg.AI.Fallback.Peers = peers
	return cfg
}

// A registered third LLM harness with a quota is never a reserve under the
// default list; listing it in ai.fallback.peers makes it one; an entry
// without the LLM facet or without a quota is skipped.
func TestFallbackDefaultPairOnly(t *testing.T) {
	r := fallbackRegistry()

	for _, cfg := range []*config.Config{nil, {}, withPeers()} {
		if got := reserveOf(t, r, "claude", cfg); got != "codex" {
			t.Errorf("default list: reserve of claude = %q, want codex", got)
		}
		if got := reserveOf(t, r, "codex", cfg); got != "claude" {
			t.Errorf("default list: reserve of codex = %q, want claude", got)
		}
		if got := reserveOf(t, r, "", cfg); got != "codex" {
			t.Errorf("default list: reserve of the default provider = %q, want codex", got)
		}
		if got := reserveOf(t, r, "third", cfg); got != "" {
			t.Errorf("default list: third has reserve %q, want none", got)
		}
	}

	listed := withPeers("third", "claude")
	if got := reserveOf(t, r, "third", listed); got != "claude" {
		t.Errorf("listed: reserve of third = %q, want claude", got)
	}
	if got := reserveOf(t, r, "claude", listed); got != "third" {
		t.Errorf("listed: reserve of claude = %q, want third", got)
	}
	if got := reserveOf(t, r, "codex", listed); got != "" {
		t.Errorf("listed: codex is not in the list, got reserve %q", got)
	}

	// OpenCode is never a reserve and has none: not under the default list,
	// not when the owner lists it.
	if got := reserveOf(t, r, "opencode", nil); got != "" {
		t.Errorf("default list: opencode has reserve %q, want none", got)
	}
	withOpenCode := withPeers("claude", "opencode", "codex")
	if got := reserveOf(t, r, "claude", withOpenCode); got != "codex" {
		t.Errorf("opencode listed: reserve of claude = %q, want codex", got)
	}
	if got := reserveOf(t, r, "opencode", withOpenCode); got != "" {
		t.Errorf("opencode listed: opencode has reserve %q, want none", got)
	}
	if got := reserveOf(t, r, "claude", withPeers("claude", "opencode")); got != "" {
		t.Errorf("opencode the only peer: reserve of claude = %q, want none", got)
	}

	skips := withPeers("claude", "sessiononly", "noquota", "ghost", "codex")
	if got := reserveOf(t, r, "claude", skips); got != "codex" {
		t.Errorf("skips: reserve of claude = %q, want codex past the ineligible entries", got)
	}
	for _, cur := range []ID{"sessiononly", "noquota", "ghost"} {
		if got := reserveOf(t, r, cur, skips); got != "" {
			t.Errorf("skips: ineligible %s got reserve %q", cur, got)
		}
	}
	if got := reserveOf(t, r, "claude", withPeers("claude", "noquota")); got != "" {
		t.Errorf("no eligible peer: reserve of claude = %q, want none", got)
	}
}

// An unknown id is never mapped to Claude (P1): neither as the current
// provider nor as a reserve, and with no module registered there is no pair.
func TestReservePeerUnknownNeverClaude(t *testing.T) {
	r := fallbackRegistry()
	if _, err := r.lookup("ghost"); err == nil {
		t.Fatal("ghost must be unknown")
	}
	if got := reserveOf(t, r, "ghost", withPeers("ghost", "claude")); got != "" {
		t.Errorf("unknown current: got reserve %q", got)
	}
	if got := reserveOf(t, newRegistry(), "claude", nil); got != "" {
		t.Errorf("empty registry: got reserve %q", got)
	}
}

// The program's registry is the one ReservePeer and the caps view read: a
// module registered in it is a known provider and reserves under a list
// that names it.
func TestReservePeer_ReadsGlobalRegistry(t *testing.T) {
	saved := global
	global = fallbackRegistry()
	t.Cleanup(func() { global = saved })

	if h, ok := ReservePeer("third", withPeers("third", "codex")); !ok || h.ID() != "codex" {
		t.Fatalf("ReservePeer(third) = %v, %v; want codex", h, ok)
	}
	if !caps.Known("third") || caps.Known("sessiononly") {
		t.Fatalf("caps.Known: third %v, sessiononly %v; want the LLM modules only", caps.Known("third"), caps.Known("sessiononly"))
	}
	if peer, ok := caps.Peer([]string{"third", "codex"}, "third"); !ok || peer != "codex" {
		t.Fatalf("caps.Peer over the view = %q, %v; want codex", peer, ok)
	}
	if caps.PairsIn(config.DefaultFallbackPeers, "claude", "third") {
		t.Fatal("third pairs with claude under the default list")
	}
}
