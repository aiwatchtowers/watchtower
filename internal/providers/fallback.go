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

func fallbackPeers(cfg *config.Config) []string {
	if cfg == nil {
		return config.DefaultFallbackPeers
	}
	return cfg.AI.Fallback.PeerList()
}
