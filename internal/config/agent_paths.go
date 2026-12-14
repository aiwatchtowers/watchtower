package config

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

// AgentConfig is one harness's settings under agents.<id> in config.yaml.
type AgentConfig struct {
	// Path is the harness binary the owner pinned (agents.<id>.path); ""
	// = look it up on PATH.
	Path string `mapstructure:"path"`
}

// legacyAgentPathKeys are the top-level keys that held an agent's binary
// path before agents.<id>.path. They are compat data (P3): still read when
// the new key is absent, still written next to it, never removed.
var legacyAgentPathKeys = map[string]string{"claude": "claude_path", "codex": "codex_path"}

// agentPathKey is the new key of id's binary path.
func agentPathKey(id string) string { return "agents." + id + ".path" }

// legacyAgentPath is the field holding id's legacy path key; nil for an id
// that never had one.
func (c *Config) legacyAgentPath(id string) *string {
	switch legacyAgentPathKeys[id] {
	case "claude_path":
		return &c.ClaudePath
	case "codex_path":
		return &c.CodexPath
	}
	return nil
}

// AgentPath is the binary path the owner pinned for harness id:
// agents.<id>.path when set, else the legacy key (claude_path, codex_path);
// "" when neither is set. The new key wins when both are present.
func (c *Config) AgentPath(id string) string {
	if c == nil {
		return ""
	}
	if p := c.Agents[id].Path; p != "" {
		return p
	}
	if f := c.legacyAgentPath(id); f != nil {
		return *f
	}
	return ""
}

// foldAgentPaths makes the legacy fields hold the effective path, so every
// reader of ClaudePath/CodexPath (and providers.RoutingRevision) sees the
// value AgentPath gives.
func (c *Config) foldAgentPaths() {
	for id := range legacyAgentPathKeys {
		if f := c.legacyAgentPath(id); f != nil {
			*f = c.AgentPath(id)
		}
	}
}

// AgentPathAliases is the other spelling of an agent path key, for a writer
// (`config set`) that must keep both in step: claude_path ↔
// agents.claude.path. Empty for any other key.
func AgentPathAliases(key string) []string {
	key = strings.ToLower(key)
	for id, legacy := range legacyAgentPathKeys {
		switch key {
		case legacy:
			return []string{agentPathKey(id)}
		case agentPathKey(id):
			return []string{legacy}
		}
	}
	return nil
}

// IsAgentPathKey reports whether key is agents.<id>.path for some id.
func IsAgentPathKey(key string) bool {
	parts := strings.Split(strings.ToLower(key), ".")
	return len(parts) == 3 && parts[0] == "agents" && parts[1] != "" && parts[2] == "path"
}

// pendingAgentPaths is the migration's read half over a viper that read the
// file: agents.<id>.path → the legacy value, for every id whose legacy key
// is set in the file and whose new key is absent or empty. Nil when agents
// (or agents.<id>) is present but not a mapping: the migration never
// rewrites a node it cannot read.
func pendingAgentPaths(v *viper.Viper) map[string]string {
	if a := v.Get("agents"); a != nil {
		if _, ok := a.(map[string]any); !ok {
			return nil
		}
	}
	var sets map[string]string
	ids := make([]string, 0, len(legacyAgentPathKeys))
	for id := range legacyAgentPathKeys {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if !v.InConfig(legacyAgentPathKeys[id]) {
			continue
		}
		old, ok := v.Get(legacyAgentPathKeys[id]).(string)
		if !ok || old == "" {
			continue
		}
		if a := v.Get("agents." + id); a != nil {
			if _, ok := a.(map[string]any); !ok {
				continue
			}
		}
		if cur, _ := v.Get(agentPathKey(id)).(string); cur != "" {
			continue
		}
		if sets == nil {
			sets = map[string]string{}
		}
		sets[agentPathKey(id)] = old
	}
	return sets
}

func readAgentPaths(configPath string) (map[string]string, error) {
	v := viper.New()
	v.SetConfigFile(configPath)
	v.SetConfigType("yaml")
	if err := v.ReadInConfig(); err != nil {
		var notFound viper.ConfigFileNotFoundError
		if errors.As(err, &notFound) || os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading config: %w", err)
	}
	return pendingAgentPaths(v), nil
}

// agentPathsBeforeWrite is a test seam: it runs inside the lock after the
// re-read and before the write; an error stops the write there, as a
// process killed at that point would.
var agentPathsBeforeWrite func() error

// MigrateAgentPaths copies claude_path/codex_path into agents.<id>.path
// (spec 2026-12-13-harness-modules, Config). It returns whether it wrote.
//
// Writers of config.yaml agents.* and of the legacy keys: the Desktop's
// settings and onboarding (claude_path/codex_path, ConfigFileLock.swift),
// `watchtower config set` (either spelling; it writes both), and this
// migration. All take the one config write lock (WithWriteLock on
// <config>.lock) and re-read the file inside it, changing only their own
// keys, so no writer loses another's key. Who wins a race on the path
// itself: the migration only fills an absent agents.<id>.path from the
// legacy key and never overwrites one, so an explicit write — before or
// after it — wins; the legacy key is kept (P3), never deleted.
//
// Load never writes (a read-only command such as `ai routing-status` must
// leave config.yaml byte-identical): it folds the legacy value in memory
// (foldAgentPaths), so an unmigrated file reads the same. The daemon start
// runs this migration, next to the other config migrations.
//
// The pending check runs once without the lock (the usual nothing-to-do
// case takes no lock) and again inside it. A process killed between the
// re-read and the write leaves the file as it was (the write is an atomic
// rename); the next daemon start migrates again.
func MigrateAgentPaths(configPath string) (bool, error) {
	sets, err := readAgentPaths(configPath)
	if err != nil || len(sets) == 0 {
		return false, err
	}
	wrote := false
	err = WithWriteLock(configPath, func(lk *WriteLock) error {
		sets, err := readAgentPaths(configPath)
		if err != nil || len(sets) == 0 {
			return err
		}
		if agentPathsBeforeWrite != nil {
			if err := agentPathsBeforeWrite(); err != nil {
				return err
			}
		}
		err = patchConfigYAMLWith(lk, configPath, func(root *yaml.Node) {
			for key, value := range sets {
				setYAMLScalar(root, strings.Split(key, "."), "!!str", value)
			}
		})
		wrote = err == nil
		return err
	})
	return wrote, err
}
