package caps

import (
	"slices"
	"sync/atomic"
)

// RegistryView is the harness registry's LLM modules, handed down by
// internal/harness at init: this package is a leaf below config, policy and
// db, so the registry is installed here instead of imported (the same
// pattern as agentkind.SetView and providers.SetCapsView).
type RegistryView struct {
	// IDs is every registered module with the LLM facet, in registration
	// order.
	IDs func() []string
	// Row is the registered module's transport row; false when id is no
	// registered LLM module.
	Row func(id string) (Capabilities, bool)
}

var view atomic.Pointer[RegistryView]

// SetRegistryView installs the harness registry's LLM modules.
// internal/harness calls it once, from its init.
func SetRegistryView(v RegistryView) { view.Store(&v) }

func loadView() *RegistryView {
	v := view.Load()
	if v == nil || v.IDs == nil || v.Row == nil {
		return nil
	}
	return v
}

// Row is id's transport row: the registered module's when one has that id,
// else the table's. False for an id neither knows.
func Row(id string) (Capabilities, bool) {
	if v := loadView(); v != nil {
		if c, ok := v.Row(id); ok {
			return c, true
		}
	}
	return For(id)
}

// Known reports whether id is an AI provider this binary knows: a table row
// or a registered LLM module. It replaces the hand-written "claude, codex or
// ollama" lists of config, policy, routing and the chat store.
func Known(id string) bool {
	_, ok := Row(id)
	return ok
}

// KnownIDs is every known AI provider id, sorted.
func KnownIDs() []string {
	out := IDs()
	if v := loadView(); v != nil {
		for _, id := range v.IDs() {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	slices.Sort(out)
	return out
}

// Reserves reports whether id may take part in a fallback pair: a known
// provider with the LLM facet that reports a subscription quota (the
// failure a fallback reacts to).
func Reserves(id string) bool {
	c, ok := Row(id)
	return ok && c.Quota
}

// Peer is the reserve the fallback list peers gives cur: the first entry
// other than cur that may reserve. False when cur is not in the list, may
// not reserve itself, or no other entry may. Entries that are unknown or
// without a quota are skipped, never mapped to another provider.
func Peer(peers []string, cur string) (string, bool) { return PeerBy(peers, cur, Reserves) }

// PeerBy is Peer with the reserve rule given: the harness registry passes
// its own (a module with the LLM facet and Caps.Quota) so a registry built
// in a test answers the same way the program's does.
func PeerBy(peers []string, cur string, reserves func(string) bool) (string, bool) {
	if !slices.Contains(peers, cur) || !reserves(cur) {
		return "", false
	}
	for _, id := range peers {
		if id != cur && reserves(id) {
			return id, true
		}
	}
	return "", false
}

// PairsIn reports whether preferred and reserve form a fallback pair under
// the list peers: two different entries that may both reserve.
func PairsIn(peers []string, preferred, reserve string) bool {
	return preferred != reserve &&
		slices.Contains(peers, preferred) && slices.Contains(peers, reserve) &&
		Reserves(preferred) && Reserves(reserve)
}
