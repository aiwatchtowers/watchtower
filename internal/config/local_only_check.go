package config

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// CheckLocalOnlyUnambiguous refuses a config.yaml's bytes that spell
// ai.local_only in any way but one `local_only:` section under one `ai:`,
// without regard to case. Viper folds keys that differ in case into one and
// takes a dotted key for the nested one, so a second spelling could switch
// the protection off without a word. A file that does not name local_only
// passes, whatever else it repeats. aiconsent.CheckUnambiguous guards
// ai.background_runs the same way; it is not shared, because this package
// would then depend on aiconsent's Slack and policy imports.
func CheckLocalOnlyUnambiguous(data []byte) error {
	var root map[string]any
	if err := yaml.Unmarshal(data, &root); err != nil {
		return fmt.Errorf("parsing config: %w", err)
	}
	var ais, sections []any
	for k, v := range root {
		switch key := strings.ToLower(k); {
		case key == "ai":
			ais = append(ais, v)
		case key == "ai.local_only", strings.HasPrefix(key, "ai.local_only."):
			return misspelledLocalOnly(k)
		}
	}
	for _, ai := range ais {
		for k, v := range yamlMap(ai) {
			switch key := strings.ToLower(k); {
			case key == "local_only":
				sections = append(sections, v)
			case strings.HasPrefix(key, "local_only."):
				return misspelledLocalOnly("ai." + k)
			}
		}
	}
	if len(sections) == 0 {
		return nil
	}
	if len(ais) > 1 {
		return misspelledLocalOnly("ai")
	}
	if len(sections) > 1 {
		return misspelledLocalOnly("ai.local_only")
	}
	seen := map[string]bool{}
	for k := range yamlMap(sections[0]) {
		key := strings.ToLower(k)
		if seen[key] {
			return misspelledLocalOnly("ai.local_only." + key)
		}
		seen[key] = true
	}
	return nil
}

// LocalOnlySpelled reports which keys of ai.local_only a config.yaml's bytes
// give a value. A file that is empty, cut or without the section decodes to
// the switch being off, or to no ticked sources, without saying so. It is for
// bytes that LoadBytes accepted: any others spell nothing.
func LocalOnlySpelled(data []byte) (enabled, sources bool) {
	var root map[string]any
	if yaml.Unmarshal(data, &root) != nil {
		return false, false
	}
	for k, v := range yamlMap(fold(yamlMap(fold(root)["ai"]))["local_only"]) {
		switch strings.ToLower(k) {
		case "enabled":
			enabled = v != nil
		case "sources":
			// An empty text or mapping decodes to no sources as well.
			switch v := v.(type) {
			case []any:
				sources = true
			case string:
				sources = v != ""
			}
		}
	}
	return enabled, sources
}

// fold returns m with its keys in lower case, as viper reads them.
func fold(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[strings.ToLower(k)] = v
	}
	return out
}

func misspelledLocalOnly(key string) error {
	return invalidValue("config.yaml sets %q twice or as a dotted key: write it once, as \"ai:\" with \"local_only:\" under it", key)
}

// yamlMap returns a decoded YAML mapping with string keys. One non-string key
// (`1: x`) makes yaml decode the whole mapping as map[any]any. Any other value
// is nil.
func yamlMap(v any) map[string]any {
	switch m := v.(type) {
	case map[string]any:
		return m
	case map[any]any:
		out := make(map[string]any, len(m))
		for k, v := range m {
			out[fmt.Sprint(k)] = v
		}
		return out
	}
	return nil
}
