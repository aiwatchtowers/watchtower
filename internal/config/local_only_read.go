package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"gopkg.in/yaml.v3"
)

var (
	errLocalOnlyNotSaid = errors.New("the config file does not say whether it is on")
	// "sources: []" is nothing ticked; no list at all is a damaged file.
	errLocalOnlyNoSources = errors.New("the config file says it is on and names no sources")
)

// ReadLocalOnly reads the AI settings for On This Mac Only from the config
// file as it is now. Everything is judged by one read of the file. An error
// means that nothing says whether raw text may leave this Mac. wasOn: the
// caller knows that the switch was on (LocalOnlyMarked), so a file that does
// not say otherwise is an error too. said: the file says on or off.
func ReadLocalOnly(path string, wasOn bool) (ai AIConfig, said bool, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if !wasOn && errors.Is(err, fs.ErrNotExist) {
			return AIConfig{}, false, nil // no config file: the switch was never on
		}
		return AIConfig{}, false, err
	}
	cfg, err := LoadBytes(raw)
	if err != nil {
		if !wasOn && !bytes.Contains(bytes.ToLower(raw), []byte("local_only")) {
			return AIConfig{}, false, nil // broken elsewhere: this feature holds nothing up
		}
		return AIConfig{}, false, err
	}
	enabled, sources := LocalOnlySpelled(raw)
	switch {
	case wasOn && !enabled:
		return AIConfig{}, false, errLocalOnlyNotSaid
	case cfg.AI.LocalOnly.Enabled && !sources:
		return AIConfig{}, false, errLocalOnlyNoSources
	}
	return cfg.AI, enabled, nil
}

// The config.yaml paths of On This Mac Only that travel to the always-on host.
// on_battery is about the power of the machine it stands on, so each host
// keeps its own.
const (
	localOnlyEnabledPath = "ai.local_only.enabled"
	localOnlySourcesPath = "ai.local_only.sources"
	localOnlyModelPath   = "ai.local_only.model"
)

// LocalOnlyKeyPaths are the paths LocalOnlyKeys gives.
var LocalOnlyKeyPaths = []string{localOnlyEnabledPath, localOnlySourcesPath, localOnlyModelPath}

// LocalOnlyKeys reads the setting as WriteKeys takes it: all of
// LocalOnlyKeyPaths, or none when the switch was never used here. A setting
// that is damaged or lost is an error, never none.
func LocalOnlyKeys(configPath string) (map[string]string, error) {
	ai, said, err := ReadLocalOnly(configPath, LocalOnlyMarked(configPath))
	if err != nil {
		return nil, fmt.Errorf("reading the On This Mac Only setting: %w", err)
	}
	if !said {
		return nil, nil
	}
	out := make(map[string]string, len(LocalOnlyKeyPaths))
	for path, value := range map[string]any{
		localOnlyEnabledPath: ai.LocalOnly.Enabled,
		localOnlySourcesPath: append([]string{}, ai.LocalOnly.Sources...),
		localOnlyModelPath:   ai.LocalOnly.Model,
	} {
		var n yaml.Node
		if err := n.Encode(value); err != nil {
			return nil, fmt.Errorf("encoding %s: %w", path, err)
		}
		if out[path], err = yamlText(&n); err != nil {
			return nil, fmt.Errorf("encoding %s: %w", path, err)
		}
	}
	return out, nil
}

// WriteLocalOnlyKeys puts keys (LocalOnlyKeys of another host) into
// config.yaml, and the marker in step with them. Keys that do not say on or off
// change nothing: silence never lowers the protection. When the switch is
// to go on and the file cannot be written, the marker is left behind, so a
// file that does not say off itself holds everything.
func WriteLocalOnlyKeys(configPath string, keys map[string]string) (changed bool, err error) {
	enabled, said := keys[localOnlyEnabledPath]
	if !said {
		return false, nil
	}
	changed, err = WriteKeys(configPath, LocalOnlyKeyPaths, keys)
	if err != nil && enabled == "true" {
		// Without the write lock, which may be what failed: a marker that an
		// off in another process just removed holds nothing while the file
		// says off.
		return false, errors.Join(err, createLocalOnlyMarker(localOnlyMarker(configPath)))
	}
	return changed, err
}
