package providers

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"watchtower/internal/config"

	"github.com/spf13/viper"
)

// MigrateModelBuckets captures the original configured provider's effective
// models before a writer changes ai.provider. Existing buckets, including an
// explicitly empty bucket, win. Legacy fields remain for older readers.
func MigrateModelBuckets(v *viper.Viper) error {
	var cfg config.Config
	if err := v.Unmarshal(&cfg); err != nil {
		return err
	}
	if cfg.AI.Provider == "" {
		cfg.AI.Provider = config.DefaultAIProvider
	}
	cfg.AI.PreserveEmptyModelBuckets(v.GetStringMap("ai.providers"))
	if err := cfg.AI.Validate(); err != nil {
		return err
	}
	for id, bucket := range cfg.AI.Providers {
		v.Set("ai.providers."+id+".models.light", bucket.Models.Light)
		v.Set("ai.providers."+id+".models.strong", bucket.Models.Strong)
	}
	id := cfg.AI.Provider
	if bucket, exists := cfg.AI.Providers[id]; exists {
		v.Set("ai.providers."+id+".models.light", bucket.Models.Light)
		v.Set("ai.providers."+id+".models.strong", bucket.Models.Strong)
		return nil
	}
	light, strong := ResolveModelsFor(&cfg, id)
	// Preserve Default as an empty override instead of pinning today's defaults.
	if cfg.AI.Models.Light == "" {
		light = ""
	}
	if cfg.AI.Models.Strong == "" && (cfg.AI.Model == "" || cfg.AI.Model == config.DefaultAIModel) {
		strong = ""
	}
	v.Set("ai.providers."+id+".models.light", light)
	v.Set("ai.providers."+id+".models.strong", strong)
	return nil
}

// RoutingRevision identifies normalized routing inputs, not daemon application.
// Equivalent legacy and migrated settings produce the same revision.
func RoutingRevision(cfg *config.Config) string {
	type models struct{ Light, Strong string }
	buckets := map[string]models{}
	// AgentPaths are the pinned binaries of such providers; the others' have
	// fields of their own.
	var paths map[string]string
	for _, p := range All() {
		l, s := ResolveModelsFor(cfg, p.ID)
		// A provider added after revisions were stored counts only in a config
		// that uses it, so every other config keeps its revision.
		if p.RevisionWhenUsed && l == p.DefaultLight && s == p.DefaultStrong &&
			!slices.Contains(append([]string{cfg.AI.ConfiguredProviderID(), cfg.AI.Fallback.Provider}, cfg.AI.Fallback.PeerList()...), p.ID) {
			continue
		}
		buckets[p.ID] = models{l, s}
		if path := cfg.AgentPath(p.ID); p.RevisionWhenUsed && path != "" {
			if paths == nil {
				paths = map[string]string{}
			}
			paths[p.ID] = path
		}
	}
	preferred := cfg.AI.ConfiguredProviderID()
	if preferred == "" {
		preferred = config.DefaultAIProvider
	}
	// Left out at its defaults, so the revision stays the one computed before
	// the setting existed and an upgrade alone reloads nothing.
	// when_unavailable is left out in the same way while it waits.
	var localOnly *config.LocalOnlyConfig
	c := cfg.AI.LocalOnly
	if !c.SendsWhenUnavailable() {
		c.WhenUnavailable = ""
	}
	if c.Enabled || len(c.Sources) > 0 || c.Model != "" || c.OnBattery || c.WhenUnavailable != "" {
		localOnly = &c
	}
	// FallbackPeers is set only for a list other than the default, so the
	// revision of every config without ai.fallback.peers stays what it was.
	var peers []string
	if l := cfg.AI.Fallback.PeerList(); !slices.Equal(l, config.DefaultFallbackPeers) {
		peers = l
	}
	payload := struct {
		Preferred                        string
		Fallback                         config.AIFallbackConfig
		Models                           map[string]models
		ClaudePath, CodexPath, OllamaURL string
		ContextBudget, Workers           int
		LocalOnly                        *config.LocalOnlyConfig `json:",omitempty"`
		FallbackPeers                    []string                `json:",omitempty"`
		AgentPaths                       map[string]string       `json:",omitempty"`
	}{preferred, cfg.AI.Fallback, buckets, cfg.ClaudePath, cfg.CodexPath, cfg.AI.OllamaURL, cfg.AI.ContextBudget, cfg.AI.Workers, localOnly, peers, paths}
	data, _ := json.Marshal(payload)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
