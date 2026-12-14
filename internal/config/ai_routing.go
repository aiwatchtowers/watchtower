package config

import (
	"fmt"
	"slices"
	"strings"

	"watchtower/internal/providers/caps"
)

// InvalidValueError is the error AIConfig.Validate returns for a value it
// rejects. Its message is the same text the plain errors it replaced carried;
// the type lets a caller (watchtower diagnostics) tell "the config holds an
// invalid value" from "the config could not be read" without parsing text.
type InvalidValueError struct{ Msg string }

func (e *InvalidValueError) Error() string { return e.Msg }

func invalidValue(format string, args ...any) error {
	return &InvalidValueError{Msg: fmt.Sprintf(format, args...)}
}

// Validate checks configuration, never policy: reading a managed installation
// must preserve the owner's values even when policy currently forbids them.
// Every error it returns is an *InvalidValueError.
func (a AIConfig) Validate() error {
	preferred := a.ConfiguredProviderID()
	if preferred == "" {
		preferred = DefaultAIProvider
	}
	if !KnownAIProvider(preferred) {
		return invalidValue("unknown AI provider %q", preferred)
	}
	for id := range a.Providers {
		if !KnownAIProvider(id) {
			return invalidValue("unknown AI provider bucket %q", id)
		}
	}
	reserve := a.Fallback.Provider
	if reserve != "" {
		if !KnownAIProvider(reserve) {
			return invalidValue("unknown fallback provider %q", reserve)
		}
		if reserve == preferred {
			return invalidValue("fallback provider must differ from preferred provider")
		}
	}
	// A custom ai.fallback.peers never fails Load on the pair or on its
	// entries: until harness Task 10 the Desktop's picker writes pairs from
	// the default list, and every reader (the Desktop's included) must keep
	// loading the file. FallbackPeersProblem reports such a list
	// (diagnostics), the router refuses a pair it does not hold (no
	// fallback), and `config set ai.fallback.peers` refuses unknown entries.
	if a.Fallback.customPeers() {
		return nil
	}
	peers := DefaultFallbackPeers
	if reserve != "" {
		if _, ok := caps.Peer(peers, reserve); !ok {
			return invalidValue("fallback provider must be %s", joinPeers(peers, " or ", strings.ToLower))
		}
	}
	if a.Fallback.Enabled && (reserve == "" || !caps.PairsIn(peers, preferred, reserve)) {
		return invalidValue("enabled fallback requires a %s pair", FallbackPairName(peers))
	}
	return nil
}

// FallbackPeersProblem reports a custom fallback list (one other than
// DefaultFallbackPeers) that Validate accepted but routing cannot use: an
// entry that is no known provider, or an enabled fallback whose preferred
// ("" = the default provider) and reserve are no pair under the list. The
// default list is Validate's to refuse, so it never has a problem here.
func FallbackPeersProblem(peers []string, preferred, reserve string, enabled bool) bool {
	if len(peers) == 0 || slices.Equal(peers, DefaultFallbackPeers) {
		return false
	}
	if len(UnknownFallbackPeers(peers)) > 0 {
		return true
	}
	if preferred == "" {
		preferred = DefaultAIProvider
	}
	return enabled && (reserve == "" || !caps.PairsIn(peers, preferred, reserve))
}

// UnknownFallbackPeers is the entries of a fallback list that name no
// known provider, in list order.
func UnknownFallbackPeers(peers []string) []string {
	var out []string
	for _, id := range peers {
		if !KnownAIProvider(id) {
			out = append(out, id)
		}
	}
	return out
}

// customPeers reports whether ai.fallback.peers names a list other than
// DefaultFallbackPeers.
func (f AIFallbackConfig) customPeers() bool {
	return !slices.Equal(f.PeerList(), DefaultFallbackPeers)
}

// FallbackPairName names a fallback list in an error: "Claude/Codex" for the
// default list (nil or empty included), as the text read before
// ai.fallback.peers.
func FallbackPairName(peers []string) string {
	if len(peers) == 0 {
		peers = DefaultFallbackPeers
	}
	return joinPeers(peers, "/", titleWord)
}

// joinPeers names the effective fallback list in an error: the default
// list reads "claude or codex" / "Claude/Codex" exactly as before; a
// longer list ends ", x or y" with sep " or ".
func joinPeers(peers []string, sep string, word func(string) string) string {
	words := make([]string, len(peers))
	for i, p := range peers {
		words[i] = word(p)
	}
	if sep == " or " && len(words) > 2 {
		return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
	}
	return strings.Join(words, sep)
}

func titleWord(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// KnownAIProvider validates IDs without the registry's historical display
// fallback: a capability-table row or a registered LLM harness module.
func KnownAIProvider(id string) bool { return caps.Known(id) }

// PreserveEmptyModelBuckets retains YAML `provider: {}` entries that Viper's
// leaf-key unmarshaller otherwise drops. Their presence means Default.
func (a *AIConfig) PreserveEmptyModelBuckets(raw map[string]any) {
	for id := range raw {
		if a.Providers == nil {
			a.Providers = make(map[string]AIProviderConfig)
		}
		if _, ok := a.Providers[id]; !ok {
			a.Providers[id] = AIProviderConfig{}
		}
	}
}
