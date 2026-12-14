package harness

import (
	"watchtower/internal/config"
	"watchtower/internal/providers/caps"
)

// ReservePeer is the harness the routing config's fallback list
// (ai.fallback.peers, default config.DefaultFallbackPeers = claude, codex)
// gives cur as a reserve: the first other entry that is a registered module
// with the LLM facet and Caps.Quota. An entry that is unknown, has no LLM
// facet or no quota is skipped. "" is the default provider. False when cur
// is unknown (P1: never mapped to Claude), not in the list, may not reserve
// itself, or no other entry may — so a newly registered harness is never a
// reserve until the owner lists it.
//
// It lives here, not in internal/providers, because providers sits below
// harness; providers.ReservePeer gives the same answer by id.
func ReservePeer(cur ID, cfg *config.Config) (Harness, bool) {
	return global.reservePeer(cur, cfg)
}

func (r *registry) reservePeer(cur ID, cfg *config.Config) (Harness, bool) {
	if cur == "" {
		cur = ID(config.DefaultAIProvider)
	}
	peers := config.DefaultFallbackPeers
	if cfg != nil {
		peers = cfg.AI.Fallback.PeerList()
	}
	id, ok := caps.PeerBy(peers, string(cur), r.reserves)
	if !ok {
		return nil, false
	}
	h, err := r.lookup(ID(id))
	return h, err == nil
}

// reserves reports whether id is a registered module that may stand in for
// another: the LLM facet and a subscription quota (the failure a fallback
// reacts to).
func (r *registry) reserves(id string) bool {
	for _, e := range r.entries() {
		if e.h.ID() == ID(id) {
			_, llm := As[LLM](e.h)
			return llm && e.caps.Quota
		}
	}
	return false
}

// llmIDs is every registered module with the LLM facet, in registration
// order.
func (r *registry) llmIDs() []string {
	var out []string
	for _, e := range r.entries() {
		if _, ok := As[LLM](e.h); ok {
			out = append(out, string(e.h.ID()))
		}
	}
	return out
}
