package config

import (
	"errors"
	"fmt"
	"maps"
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
	// pathSet is whether the file has agents.<id>.path at all: an explicit
	// "" is present and wins (look the binary up on PATH) over a legacy
	// key. Load sets it; a Config built in code counts a non-empty Path as
	// present.
	pathSet bool
}

// legacyAgentPathKeys are the top-level keys that held an agent's binary
// path before agents.<id>.path, by id: "<id>_path". They are compat data
// (P3): still read when the new key is absent, never written or removed by
// the Desktop or the daemon.
var legacyAgentPathKeys = map[string]string{"claude": "claude_path", "codex": "codex_path"}

// AgentPathKey is the key of id's binary path: agents.<id>.path. The
// registry row's setup.path_key carries it to the Desktop.
func AgentPathKey(id string) string { return "agents." + id + ".path" }

// LegacyAgentPathKey is the top-level key that held id's path before
// agents.<id>.path ("" for an id that never had one); the row's
// setup.legacy_path_key.
func LegacyAgentPathKey(id string) string { return legacyAgentPathKeys[id] }

// AgentIDForLegacyPathKey is the agent id whose legacy path key is key
// (case-insensitive, as viper reads keys): "claude" for claude_path; ""
// when key is no legacy path key.
func AgentIDForLegacyPathKey(key string) string {
	for id, legacy := range legacyAgentPathKeys {
		if strings.EqualFold(key, legacy) {
			return id
		}
	}
	return ""
}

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
// agents.<id>.path when the file has it (an explicit "" included), else the
// legacy key (claude_path, codex_path); "" when neither is set.
//
// Precedence: when both keys are present the new key wins, whichever was
// written last — a YAML file keeps no write order. Every writer of the path
// writes the new key (the Desktop's settings and onboarding, `config set`
// under either spelling, the daemon's start-up copy), so a later edit always
// lands on the key that wins; the legacy key is read only while the new one
// is absent.
func (c *Config) AgentPath(id string) string {
	if c == nil {
		return ""
	}
	if a, ok := c.Agents[id]; ok && (a.pathSet || a.Path != "") {
		return a.Path
	}
	if f := c.legacyAgentPath(id); f != nil {
		return *f
	}
	return ""
}

// markAgentPaths records which agents.<id>.path keys v's file holds, so an
// explicit "" counts as present.
func (c *Config) markAgentPaths(v *viper.Viper) {
	for id, a := range c.Agents {
		a.pathSet = v.InConfig(AgentPathKey(id))
		c.Agents[id] = a
	}
}

// foldAgentPaths makes the legacy fields hold the effective path, so every
// reader of ClaudePath/CodexPath (and providers.RoutingRevision) sees the
// value AgentPath gives.
func (c *Config) foldAgentPaths() {
	for _, id := range slices.Sorted(maps.Keys(legacyAgentPathKeys)) {
		if f := c.legacyAgentPath(id); f != nil {
			*f = c.AgentPath(id)
		}
	}
}

// IsAgentPathKey reports whether key is agents.<id>.path for some id.
func IsAgentPathKey(key string) bool {
	parts := strings.Split(strings.ToLower(key), ".")
	return len(parts) == 3 && parts[0] == "agents" && parts[1] != "" && parts[2] == "path"
}

// AgentPathParentError is why key (an agents.<id>.path key) cannot be set
// in the file v read: agents or agents.<id> is there and neither a mapping
// nor null, so a write would replace the owner's node (the migration skips
// such a file for the same reason). Nil for any other key.
func AgentPathParentError(v *viper.Viper, key string) error {
	if !IsAgentPathKey(key) {
		return nil
	}
	parts := strings.Split(strings.ToLower(key), ".")
	for _, parent := range []string{parts[0], parts[0] + "." + parts[1]} {
		if a := v.Get(parent); a != nil {
			if _, ok := a.(map[string]any); !ok {
				return fmt.Errorf("config key %s: %s is not a mapping; nothing was written", key, parent)
			}
		}
	}
	return nil
}

// pendingAgentPaths is the migration's read half over a viper that read the
// file: agents.<id>.path → the legacy value, for every id whose legacy key
// is set in the file and whose new key is absent (an explicit "" is
// present). Nil when agents (or agents.<id>) is present but neither a
// mapping nor null: the migration never rewrites a node it cannot read. A
// null `agents:` reads as absent and the write turns it into a mapping.
func pendingAgentPaths(v *viper.Viper) map[string]string {
	if a := v.Get("agents"); a != nil {
		if _, ok := a.(map[string]any); !ok {
			return nil
		}
	}
	var sets map[string]string
	for _, id := range slices.Sorted(maps.Keys(legacyAgentPathKeys)) {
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
		if v.InConfig(AgentPathKey(id)) {
			continue
		}
		if sets == nil {
			sets = map[string]string{}
		}
		sets[AgentPathKey(id)] = old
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

// ErrAgentPathsShared reports that a node on the way to agents.<id>.path is shared
// through a YAML merge key (`<<`), an alias or an anchor, so a write there
// could not keep what the file means (a literal agents map would shadow an
// inherited one, or change every alias of it). MigrateAgentPaths then
// writes nothing; the legacy key is still read.
var ErrAgentPathsShared = errors.New("agents in config.yaml come through a YAML merge key, alias or anchor; nothing was written")

// agentPathsBeforeWrite is a test seam: it runs inside the lock after the
// re-read and before the write; an error stops the write there, as a
// process killed at that point would.
var agentPathsBeforeWrite func() error

// MigrateAgentPaths copies claude_path/codex_path into agents.<id>.path
// (spec 2026-12-13-harness-modules, Config). It returns whether it wrote.
//
// The daemon runs it once per start (cmd migrateAgentPathsAtStart). It is
// safe only because every editor writes agents.<id>.path too (Task 10): were
// an editor still writing the legacy key, the copied new key would win over
// that later edit and hide it.
//
// Writers of config.yaml agents.* and of the legacy keys: the Desktop's
// settings and onboarding (agents.<id>.path only, ConfigFileLock.swift),
// `watchtower config set` (agents.<id>.path under either spelling; the
// legacy key is never written), and this migration. All take the one config write lock (WithWriteLock on
// <config>.lock) and re-read the file inside it, changing only their own
// keys, so no writer loses another's key. Who wins a race on the path
// itself: the migration only fills an absent agents.<id>.path from the
// legacy key and never overwrites one, so an explicit write — before or
// after it — wins; the legacy key is kept (P3), never deleted.
//
// Load never writes (a read-only command such as `ai routing-status` must
// leave config.yaml byte-identical): it folds the legacy value in memory
// (foldAgentPaths), so an unmigrated file reads the same.
//
// The pending check runs once without the lock (the usual nothing-to-do
// case takes no lock) and again inside it. A process killed between the
// re-read and the write leaves the file as it was (the write is an atomic
// rename); the next run migrates again. It reports true only when every
// pending key was written. A merge key, alias or anchor on the way to a
// pending key writes nothing and returns ErrAgentPathsShared, which the
// daemon logs once per start.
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
		keys := slices.Sorted(maps.Keys(sets))
		err = patchConfigYAMLWith(lk, configPath, func(root *yaml.Node) error {
			for _, key := range keys {
				if parts := strings.Split(key, "."); yamlPathShared(root, parts[:len(parts)-1]) {
					return fmt.Errorf("config %s: %w", configPath, ErrAgentPathsShared)
				}
			}
			for _, key := range keys {
				if !setYAMLScalar(root, strings.Split(key, "."), "!!str", sets[key]) {
					return fmt.Errorf("config %s: %s is not a mapping; nothing was written", configPath, key)
				}
			}
			return nil
		})
		wrote = err == nil
		return err
	})
	return wrote, err
}

// yamlPathShared reports whether a node from root down the mapping keys of
// path is an alias, carries an anchor, or is a mapping with a merge key (a
// key yaml.v3 tags !!merge, a plain `<<`; a quoted "<<" is a string): one
// MigrateAgentPaths cannot write into without changing what another part
// of the file reads (ErrAgentPathsShared). Merges are never resolved here.
func yamlPathShared(root *yaml.Node, path []string) bool {
	node := root
	for i := 0; ; i++ {
		if node.Kind == yaml.AliasNode || node.Anchor != "" {
			return true
		}
		if node.Kind != yaml.MappingNode {
			return false
		}
		var next *yaml.Node
		for j := 0; j+1 < len(node.Content); j += 2 {
			key := node.Content[j]
			if key.Tag == "!!merge" {
				return true
			}
			if i < len(path) && next == nil && strings.EqualFold(key.Value, path[i]) {
				next = node.Content[j+1]
			}
		}
		if next == nil {
			return false
		}
		node = next
	}
}
