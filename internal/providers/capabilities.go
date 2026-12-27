package providers

import (
	"slices"
	"strings"

	"watchtower/internal/config"
	"watchtower/internal/providers/caps"
)

// Capabilities is what a provider's transport offers (spec §3.3); the
// table is internal/providers/caps. Consumers read it, never a name.
type Capabilities = caps.Capabilities

// CapsFor is provider id's capabilities; false for an unknown id.
func CapsFor(id string) (Capabilities, bool) {
	p, ok := Lookup(id)
	return p.Caps, ok
}

// CapsOf is the capabilities of a provider id as a config holds it: "" is
// the default provider (claude, as ByID), an unknown id the zero row (it
// takes nothing). The one lookup for a site that does not check ok.
func CapsOf(id string) Capabilities {
	if id == "" {
		id = rows()[0].ID
	}
	c, _ := CapsFor(id)
	return c
}

// RunsChild reports whether provider id's transport is a CLI child (the
// routed tool path and the automation agent() runner build only those).
func RunsChild(id string) bool {
	for _, p := range rows() {
		if p.ID == id {
			return p.Kind == "cli"
		}
	}
	return false
}

// TakesTicked reports whether data ticked in On This Mac Only may be sent to
// provider id once the owner allowed sending: only the default fallback pair,
// which the setting names to the owner. "" is the default provider.
func TakesTicked(id string) bool {
	if id == "" {
		id = rows()[0].ID
	}
	return slices.Contains(config.DefaultFallbackPeers, id)
}

// ChildNames is the display names of the providers that run an MCP child
// (RunsChild), as text: "A, B or C".
func ChildNames() string { return Names(func(p Provider) bool { return p.Kind == "cli" }) }

// Names is the display names of the providers keep holds for, as text: "A,
// B or C".
func Names(keep func(Provider) bool) string {
	var names []string
	for _, p := range rows() {
		if keep(p) {
			names = append(names, p.DisplayName)
		}
	}
	if last := len(names) - 1; last > 0 {
		return strings.Join(names[:last], ", ") + " or " + names[last]
	}
	return strings.Join(names, "")
}

// PairsFor reports whether preferred and reserve form a fallback pair under
// the fallback list peers — the routing config's effective
// ai.fallback.peers (config.AIFallbackConfig.PeerList); nil or empty = the
// default list. "" is the default provider.
func PairsFor(peers []string, preferred, reserve string) bool {
	if preferred == "" {
		preferred = rows()[0].ID
	}
	if len(peers) == 0 {
		peers = config.DefaultFallbackPeers
	}
	return caps.PairsIn(peers, preferred, reserve)
}

// Satisfies reports whether c offers what profile needs: a batch call
// anything, an image call image input, a read-only review folder reading,
// a tool preflight the watchtower tools. An unknown profile is refused.
// (A method on the caps type would need the profile type in the leaf.)
func Satisfies(c Capabilities, profile InvocationProfile) bool {
	switch profile {
	case BatchText:
		return true
	case Image:
		return c.Images
	case ReviewReadonly:
		return c.ReadsFolder()
	case ToolPreflight:
		return c.HasTools()
	}
	return false
}
