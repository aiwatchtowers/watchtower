package providers

import (
	"watchtower/internal/config"
	"watchtower/internal/providers/caps"
)

// ReservePeer is the provider the routing config's fallback list
// (ai.fallback.peers, default config.DefaultFallbackPeers) gives cur as a
// reserve: the first other entry with the LLM facet and a subscription
// quota. "" is the default provider. False when cur is not in the list or
// no other entry may reserve; an unknown id is never mapped to Claude. The
// harness-typed form is harness.ReservePeer (providers sits below harness).
func ReservePeer(cur string, cfg *config.Config) (string, bool) {
	if cur == "" {
		cur = config.DefaultAIProvider
	}
	return caps.Peer(fallbackPeers(cfg), cur)
}

// CatalogPeer is the reserve a provider list (`ai models --json`, the
// chat's routing catalog) shows for cur under cfg's fallback list: the
// configured reserve (ai.fallback.provider) when it pairs with cur and is
// available, else the first available entry that pairs with cur, in list
// order; "" when none does. available says whether this build can run the
// id for the caller (wired, and for the chat allowed by policy): an
// unwired module in the list is skipped, never shown. Under the default
// list it gives each provider today's peer (claude ↔ codex, ollama none).
func CatalogPeer(cur string, cfg *config.Config, available func(string) bool) string {
	peers := fallbackPeers(cfg)
	if cfg != nil {
		if r := cfg.AI.Fallback.Provider; r != "" && available(r) && PairsFor(peers, cur, r) {
			return r
		}
	}
	for _, id := range peers {
		if available(id) && PairsFor(peers, cur, id) {
			return id
		}
	}
	return ""
}

// Wired reports whether this build has a transport for id (a provider
// registry row). A registered harness module without one is known to the
// config but never runs (transport.Unwired).
func Wired(id string) bool {
	_, ok := Lookup(id)
	return ok
}

func fallbackPeers(cfg *config.Config) []string {
	if cfg == nil {
		return config.DefaultFallbackPeers
	}
	return cfg.AI.Fallback.PeerList()
}
