package config

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/viper"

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
		if !inAnyPair(reserve) {
			return invalidValue("fallback provider must be claude or codex")
		}
	}
	if a.Fallback.Enabled && (reserve == "" || !caps.Pairs(preferred, reserve)) {
		return invalidValue("enabled fallback requires a Claude/Codex pair")
	}
	return a.LocalOnly.validate()
}

// AIRoutingInFile reads the provider and its reserve as a config.yaml's bytes
// write them, where LoadBytes lets the environment override them. Only these
// two fields are filled.
func AIRoutingInFile(data []byte) (AIConfig, error) {
	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(bytes.NewReader(data)); err != nil {
		return AIConfig{}, fmt.Errorf("reading config: %w", err)
	}
	ai := AIConfig{Provider: v.GetString("ai.provider")}
	if err := v.UnmarshalKey("ai.fallback", &ai.Fallback); err != nil {
		return AIConfig{}, fmt.Errorf("unmarshaling ai.fallback: %w", err)
	}
	return ai, ai.Validate()
}

// validate refuses an unknown source even with the switch off: it would
// protect nothing once the switch is on.
func (c LocalOnlyConfig) validate() error {
	for _, source := range c.Sources {
		switch source {
		case LocalOnlySlack, LocalOnlyEmail, LocalOnlyMeetings:
		default:
			return invalidValue("unknown ai.local_only source %q", source)
		}
	}
	if c.Enabled && strings.TrimSpace(c.Model) == "" {
		return invalidValue("enabled ai.local_only requires a model")
	}
	return nil
}

// inAnyPair reports whether id has a fallback reserve peer (the capability
// table's reserve_peer).
func inAnyPair(id string) bool {
	c, ok := caps.For(id)
	return ok && c.ReservePeer != ""
}

var knownAIProviders = []string{"claude", "codex", "ollama"}

// KnownAIProvider validates IDs without the registry's historical display fallback.
func KnownAIProvider(id string) bool { return slices.Contains(knownAIProviders, id) }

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
