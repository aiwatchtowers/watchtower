package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

// legacyDigestOffFeatureKeys lists every non-core feature key that a legacy
// digest.enabled=false install relied on to mean "all AI off". digest.enabled
// itself is already false and is not repeated here.
var legacyDigestOffFeatureKeys = []string{
	"inbox.enabled",
	"streams.enabled",
	"tracks.enabled",
	"people.enabled",
	"ideas.enabled",
	"memory.enabled",
	"briefing.enabled",
	"day_plan.enabled",
	"targets.next_step.enabled",
	// Automations postdate the legacy switch and have had no switch of their
	// own since board #671, but an owner whose install means "all AI off"
	// must not get recipes running either. The key is written false only as
	// a durable signal for the daemon's one-time upgrade step
	// (cmd/automations_upgrade.go), which pauses every enabled recipe and
	// then removes the key; nothing else reads it. It has no in-memory
	// counterpart in ApplyLegacyDigestOff: the daemon passes
	// MigrateFeatureGates' result to that step directly.
	"automations.enabled",
}

// MigrateFeatureGates performs the one-time back-compat migration for
// installs that relied on digest.enabled=false as a de-facto "all AI off"
// switch, and stamps the features.migrated marker that makes that migration
// one-time. It is called on daemon start and before every `features`
// subcommand, and behaves as follows:
//
//   - The file is absent: nothing to migrate, nothing written, (false, nil).
//   - features.migrated is already set: (false, nil), and nothing is
//     written — the file stays byte-identical from here on, forever.
//   - digest.enabled is explicitly false and there is no marker: a real
//     legacy install. Every key in legacyDigestOffFeatureKeys is written
//     false alongside the marker, atomically; returns (true, nil).
//   - digest.enabled is true or absent and there is no marker: first
//     contact with a non-legacy install. The marker is written ALONE — no
//     feature key is touched — and it returns (false, nil).
//
// The returned bool is legacyDetected: the install carried the legacy
// signature. When err is nil that also means the mapping was written, so a
// caller wanting "the config on disk just changed" checks both. When err is
// non-nil it means the mapping is what the install NEEDS but could not be
// written — see ApplyLegacyDigestOff for the fail-closed counterpart. A
// failure to READ the file returns false: the install could not be
// classified at all, and config.Load would have failed on the same file
// before any caller got this far.
//
// That last case is why the marker is stamped on first contact rather than
// only alongside a real migration. digest.enabled=false is the legacy
// signature, but it is ALSO exactly what `features disable slack-digests`
// writes; without a marker already on the file the two are
// indistinguishable, so the owner's ordinary one-key disable read back as a
// legacy install and the next call — a read-only `features list`, or the
// daemon restarting right after the Desktop applied the change — cascaded
// nine features off. Stamping on first contact closes that window: by the
// time any product write can flip digest.enabled, the marker is already
// there.
//
// The pending check runs once without the lock (the common, nothing-to-do
// case writes nothing) and again inside WithWriteLock before the write. When
// the lock itself cannot be taken, legacy comes from the first read, so the
// fail-closed path still sees an install that needs the mapping.
func MigrateFeatureGates(configPath string) (bool, error) {
	pending, legacy, err := FeatureMigrationPending(configPath)
	if err != nil || !pending {
		return false, err
	}
	err = WithWriteLock(configPath, func(lk *WriteLock) error {
		var lockedErr error
		legacy, lockedErr = migrateFeatureGatesLocked(lk, configPath)
		return lockedErr
	})
	return legacy, err
}

func migrateFeatureGatesLocked(lk *WriteLock, configPath string) (bool, error) {
	pending, legacy, err := FeatureMigrationPending(configPath)
	if err != nil || !pending {
		return false, err
	}

	sets := map[string]bool{"features.migrated": true}
	if legacy {
		for _, key := range legacyDigestOffFeatureKeys {
			sets[key] = false
		}
	}

	// legacy is returned even when the write fails: "this install needs the
	// mapping and did not get it" is exactly the signal the daemon's
	// fail-closed path (ApplyLegacyDigestOff) keys on.
	return legacy, patchConfigYAML(lk, configPath, sets, nil)
}

// FeatureMigrationPending is MigrateFeatureGates' read half: it reads the
// config with a fresh viper and writes nothing. pending is true when the
// features.migrated marker is absent (the next MigrateFeatureGates call
// would write the file); legacy is true when that write would also apply the
// digest.enabled=false mapping. A missing file is (false, false, nil); a
// file that cannot be read is an error.
func FeatureMigrationPending(configPath string) (pending, legacy bool, err error) {
	v := viper.New()
	v.SetConfigFile(configPath)
	v.SetConfigType("yaml")

	if err := v.ReadInConfig(); err != nil {
		// Missing config file is not an error here — nothing to migrate.
		var configNotFound viper.ConfigFileNotFoundError
		if errors.As(err, &configNotFound) || os.IsNotExist(err) {
			return false, false, nil
		}
		return false, false, fmt.Errorf("reading config: %w", err)
	}

	if v.IsSet("features.migrated") {
		return false, false, nil
	}
	return true, v.IsSet("digest.enabled") && !v.GetBool("digest.enabled"), nil
}

// ApplyLegacyDigestOff applies the legacy digest.enabled=false mapping to an
// already-loaded config IN MEMORY, for the current process only — the
// fail-closed counterpart to MigrateFeatureGates' on-disk write, for when
// that write fails on an install that still needs it. Without it the daemon
// would come up honoring the raw config, which for a legacy install means
// nine AI features ON for an owner who believes everything is off — and
// tokens spent to prove it. Nothing is persisted: the next start retries the
// real migration.
//
// The field list mirrors legacyDigestOffFeatureKeys one-for-one — except
// automations.enabled, the upgrade step's signal with no config field — and
// is kept in lockstep by TestApplyLegacyDigestOff_MatchesOnDiskMigration.
// digest.enabled itself is already false on such a config — that is the
// signature — so it is not repeated here.
func ApplyLegacyDigestOff(cfg *Config) {
	cfg.Inbox.Enabled = false
	cfg.Streams.Enabled = false
	cfg.Tracks.Enabled = false
	cfg.People.Enabled = false
	cfg.Ideas.Enabled = false
	cfg.Memory.Enabled = false
	cfg.Briefing.Enabled = false
	cfg.DayPlan.Enabled = false
	cfg.Targets.NextStep.Enabled = false
}

// patchConfigYAML sets each dotted key in sets to its bool value by editing
// the parsed YAML document node-by-node, rather than round-tripping through
// viper's WriteConfigAs (the previous approach). WriteConfigAs re-serializes
// the ENTIRE file from viper's internal map, which lowercases every key —
// including user-supplied ones like `workspaces.<Team>` — dropping comments
// and reordering keys along the way. GetActiveWorkspace's read-side
// lowercase fallback (config.go) independently covers the specific
// "workspace not found" symptom either way — viper lowercases nested map
// keys on every read regardless of what the file's bytes say — but this
// patch still matters on its own: no unforced rewrite of a file the owner
// may hand-edit or keep under version control. Only the mapping nodes on
// the path to each target key are touched or created here — every sibling
// (the workspaces block, comments, key order, casing) is left exactly as
// parsed.
//
// Each key in deletes is removed from the document; deletions are applied
// after the sets, so a key named by both ends up absent. The caller holds
// the write lock and made its decisions from a read inside it.
func patchConfigYAML(lk *WriteLock, configPath string, sets map[string]bool, deletes []string) error {
	return patchConfigYAMLWith(lk, configPath, func(root *yaml.Node) error {
		for key, value := range sets {
			if err := setYAMLPath(root, strings.Split(key, "."), value); err != nil {
				return err
			}
		}
		for _, key := range deletes {
			deleteYAMLPath(root, strings.Split(key, "."))
		}
		return nil
	})
}

// patchConfigYAMLWith re-reads configPath, lets edit change the root
// mapping node and writes the result through lk, leaving every node edit
// does not touch as parsed. An error from edit writes nothing.
func patchConfigYAMLWith(lk *WriteLock, configPath string, edit func(root *yaml.Node) error) error {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("reading config: %w", err)
	}

	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parsing config: %w", err)
	}
	if len(doc.Content) == 0 {
		doc.Kind = yaml.DocumentNode
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return fmt.Errorf("config root at %s is not a mapping", configPath)
	}

	if err := edit(root); err != nil {
		return err
	}

	var buf strings.Builder
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return fmt.Errorf("encoding config: %w", err)
	}
	if err := enc.Close(); err != nil {
		return fmt.Errorf("encoding config: %w", err)
	}

	return writeFeatureMigrationConfigBytes(lk, []byte(buf.String()), configPath)
}

// setYAMLPath finds or creates the mapping node at path within root and sets
// its final segment to a bool scalar, preserving the casing of every key
// already present and leaving every node off the path untouched. A node on
// the path that cannot hold a key (setYAMLScalar's false) is an error, so
// patchConfigYAML writes nothing rather than drop the set.
func setYAMLPath(root *yaml.Node, path []string, value bool) error {
	if !setYAMLScalar(root, path, "!!bool", boolYAML(value)) {
		return fmt.Errorf("config key %s: a node on its path is not a mapping; nothing was written", strings.Join(path, "."))
	}
	return nil
}

// setYAMLScalar is setYAMLPath for a scalar of any tag. A null node on the
// way (`agents:` with no value) becomes a mapping; any other non-mapping
// node on the way is left alone and setYAMLScalar reports false — it never
// writes into a node it cannot hold a key.
func setYAMLScalar(root *yaml.Node, path []string, tag, value string) bool {
	node := root
	for i, seg := range path {
		last := i == len(path)-1
		if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
			node.Kind, node.Tag, node.Value, node.Style = yaml.MappingNode, "!!map", "", 0
		}
		if node.Kind != yaml.MappingNode {
			return false
		}

		var valNode *yaml.Node
		for j := 0; j+1 < len(node.Content); j += 2 {
			// Viper reads keys case-insensitively; match the same way.
			if strings.EqualFold(node.Content[j].Value, seg) {
				valNode = node.Content[j+1]
				break
			}
		}

		if valNode == nil {
			keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: seg}
			if last {
				valNode = &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value}
			} else {
				valNode = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			}
			node.Content = append(node.Content, keyNode, valNode)
		} else if last {
			valNode.Kind = yaml.ScalarNode
			valNode.Tag = tag
			valNode.Value = value
			valNode.Content = nil
		}

		node = valNode
	}
	return true
}

// deleteYAMLPath removes the key/value pair named by path's last segment
// from the mapping it lives in, leaving every node off the path exactly as
// parsed — the deletion counterpart of setYAMLPath. A path segment that is
// absent, or that names a node which is not a mapping, is a no-op: the
// caller is describing a key that this document does not have.
func deleteYAMLPath(root *yaml.Node, path []string) {
	node := root
	for i, seg := range path {
		if node.Kind != yaml.MappingNode {
			return
		}
		idx := -1
		for j := 0; j+1 < len(node.Content); j += 2 {
			if strings.EqualFold(node.Content[j].Value, seg) {
				idx = j
				break
			}
		}
		if idx < 0 {
			return
		}
		if i == len(path)-1 {
			node.Content = append(node.Content[:idx], node.Content[idx+2:]...)
			return
		}
		node = node.Content[idx+1]
	}
}

func boolYAML(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// writeFeatureMigrationConfigBytes writes raw config bytes to a temp file
// with 0o600 permissions, then atomically renames it into place. Unexported
// copy of cmd/config.go's writeConfigAtomic — internal/config cannot import
// cmd, so this small helper is duplicated here rather than shared; cmd's
// version is left as-is. It refuses a path lk does not cover.
func writeFeatureMigrationConfigBytes(lk *WriteLock, data []byte, configPath string) error {
	if !lk.Covers(configPath) {
		return fmt.Errorf("writing config %s: %w", configPath, ErrWriteNotLocked)
	}
	dir := filepath.Dir(configPath)

	oldMask := syscall.Umask(0o077)
	tmp, err := os.CreateTemp(dir, ".watchtower-config-*.yaml")
	syscall.Umask(oldMask)
	if err != nil {
		return fmt.Errorf("creating temp config file: %w", err)
	}
	tmpPath := tmp.Name()

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("writing config: %w", err)
	}
	tmp.Close()

	if err := os.Chmod(tmpPath, 0o600); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("setting config file permissions: %w", err)
	}

	if err := os.Rename(tmpPath, configPath); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("renaming config file: %w", err)
	}
	return nil
}
