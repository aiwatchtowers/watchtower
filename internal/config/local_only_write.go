package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

// localOnlySourceIDs are the sources ai.local_only.sources accepts, in display
// order.
var localOnlySourceIDs = []string{LocalOnlySlack, LocalOnlyEmail, LocalOnlyMeetings}

// ErrConfigChanged refuses a write decided on bytes that are no longer the
// file's.
var ErrConfigChanged = errors.New("config.yaml changed in the meantime; nothing was written, try again")

// SaveLocalOnly writes next, the file with new On This Mac Only settings
// (RewriteLocalOnly), over the config file at path while it still
// holds read (a missing file holds nothing). last runs under the write lock
// just before the write and can still refuse it. The marker goes along
// (withLocalOnlyMarker).
func SaveLocalOnly(path string, read, next []byte, last func() error) error {
	return WithWriteLock(path, func(lk *WriteLock) error {
		now, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("reading config: %w", err)
		}
		if !bytes.Equal(now, read) {
			return ErrConfigChanged
		}
		if err := last(); err != nil {
			return err
		}
		return withLocalOnlyMarker(path, next, func() error { return writeFeatureMigrationConfigBytes(lk, next, path) })
	})
}

// RewriteLocalOnly returns a config.yaml's bytes with c as ai.local_only, in
// one section that spells every key (when_unavailable only when c has a word
// for it), and with ollamaURL, when given, as
// ai.ollama_url ("" drops the key). Without sayEnabled the file does not say
// enabled: a daemon that saw the switch on takes only a written off as off, so
// one that nobody chose must not appear. Every other spelling of these keys goes,
// so a file that LoadBytes refuses for its ai.local_only is repaired and none
// can override the new values. All else keeps its place, case and comments.
func RewriteLocalOnly(data []byte, c LocalOnlyConfig, sayEnabled bool, ollamaURL *string) ([]byte, error) {
	doc, comments, err := configDocument(data)
	if err != nil {
		return nil, err
	}
	root := doc.Content[0]
	dropYAMLKeys(root, func(key string) bool {
		return key == "ai.local_only" || strings.HasPrefix(key, "ai.local_only.") || (ollamaURL != nil && key == "ai.ollama_url")
	})
	ai, err := yamlSection(root, "ai")
	if err != nil {
		return nil, err
	}
	dropYAMLKeys(ai, func(key string) bool { return strings.HasPrefix(key, "local_only.") })
	section := yamlValue(ai, "local_only")
	if section == nil || section.Kind != yaml.MappingNode {
		section = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	}
	if sayEnabled {
		if err := setYAMLKey(section, "enabled", c.Enabled); err != nil {
			return nil, err
		}
	} else {
		dropYAMLKeys(section, func(key string) bool { return key == "enabled" })
	}
	for _, kv := range []struct {
		key   string
		value any
	}{
		{"sources", append([]string{}, c.Sources...)}, {"model", c.Model}, {"on_battery", c.OnBattery},
	} {
		if err := setYAMLKey(section, kv.key, kv.value); err != nil {
			return nil, err
		}
	}
	// Left out until the owner chooses, so no other change adds it to a file.
	if c.WhenUnavailable == "" {
		dropYAMLKeys(section, func(key string) bool { return key == "when_unavailable" })
	} else if err := setYAMLKey(section, "when_unavailable", c.WhenUnavailable); err != nil {
		return nil, err
	}
	putYAMLNode(ai, "local_only", section)
	switch {
	case ollamaURL == nil:
	case *ollamaURL == "":
		dropYAMLKeys(ai, func(key string) bool { return key == "ollama_url" })
	default:
		if err := setYAMLKey(ai, "ollama_url", *ollamaURL); err != nil {
			return nil, err
		}
	}

	var buf bytes.Buffer
	if len(comments) > 0 {
		buf.WriteString(strings.TrimRight(string(comments), "\n") + "\n")
	}
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("encoding config: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("encoding config: %w", err)
	}
	return buf.Bytes(), checkRewritten(buf.Bytes(), c)
}

// checkRewritten reads data as LoadBytes does and refuses it unless it says c.
func checkRewritten(data []byte, c LocalOnlyConfig) error {
	if err := CheckLocalOnlyUnambiguous(data); err != nil {
		return err
	}
	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(bytes.NewReader(data)); err != nil {
		return fmt.Errorf("reading the new config: %w", err)
	}
	got, err := unmarshalLocalOnly(v)
	if err != nil {
		return fmt.Errorf("reading the new config: %w", err)
	}
	if got.Enabled != c.Enabled || got.Model != c.Model || got.OnBattery != c.OnBattery ||
		got.WhenUnavailable != c.WhenUnavailable || !slices.Equal(got.Sources, c.Sources) {
		return errors.New("config.yaml sets ai.local_only in a way that cannot be rewritten: remove it from the file and try again")
	}
	return nil
}

// configDocument parses a config.yaml's only document; an empty one gets an
// empty mapping. comments is the whole of a file without keys: its comments
// hang on no node.
func configDocument(data []byte) (d *yaml.Node, comments []byte, err error) {
	var keys map[string]any // refuses a key written twice, which a node keeps
	if err := yaml.Unmarshal(data, &keys); err != nil {
		return nil, nil, fmt.Errorf("parsing config: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc, more yaml.Node
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, nil, fmt.Errorf("parsing config: %w", err)
	}
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		return nil, nil, errors.New("config.yaml holds more than one YAML document")
	}
	empty := []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	if len(doc.Content) == 0 {
		return &yaml.Node{Kind: yaml.DocumentNode, Content: empty}, data, nil
	}
	if doc.Content[0].Kind != yaml.MappingNode { // null
		doc.Content = empty
	}
	return &doc, nil, nil
}

// yamlSection is the mapping under key, created when absent or empty.
func yamlSection(m *yaml.Node, key string) (*yaml.Node, error) {
	n := 0
	for i := 0; i+1 < len(m.Content); i += 2 {
		if strings.EqualFold(m.Content[i].Value, key) {
			n++
		}
	}
	if n > 1 {
		return nil, misspelledLocalOnly(key)
	}
	section := yamlValue(m, key)
	if section == nil || section.Tag == "!!null" {
		section = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		putYAMLNode(m, key, section)
	}
	if section.Kind != yaml.MappingNode {
		return nil, invalidValue("config.yaml: %q is not a section with keys of its own", key)
	}
	return section, nil
}

// yamlValue is the value of the first key that matches without regard to case.
func yamlValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if strings.EqualFold(m.Content[i].Value, key) {
			return m.Content[i+1]
		}
	}
	return nil
}

func setYAMLKey(m *yaml.Node, key string, value any) error {
	var n yaml.Node
	if err := n.Encode(value); err != nil {
		return fmt.Errorf("encoding %s: %w", key, err)
	}
	if old := yamlValue(m, key); old != nil {
		n.LineComment = old.LineComment
	}
	putYAMLNode(m, key, &n)
	return nil
}

// putYAMLNode puts value where the first spelling of key stands and drops the
// others; a new key goes to the end. An existing "ai" keeps its case.
func putYAMLNode(m *yaml.Node, key string, value *yaml.Node) {
	kept := make([]*yaml.Node, 0, len(m.Content)+2)
	found := false
	for i := 0; i+1 < len(m.Content); i += 2 {
		name, old := m.Content[i], m.Content[i+1]
		if !strings.EqualFold(name.Value, key) {
			kept = append(kept, name, old)
			continue
		}
		if !found {
			found = true
			if key != "ai" {
				name.Value = key
			}
			kept = append(kept, name, value)
		}
	}
	if !found {
		kept = append(kept, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
	}
	m.Content = kept
}

// dropYAMLKeys removes the keys, given in lower case, that drop reports.
func dropYAMLKeys(m *yaml.Node, drop func(key string) bool) {
	kept := make([]*yaml.Node, 0, len(m.Content))
	for i := 0; i+1 < len(m.Content); i += 2 {
		if !drop(strings.ToLower(m.Content[i].Value)) {
			kept = append(kept, m.Content[i], m.Content[i+1])
		}
	}
	m.Content = kept
}

// SalvageLocalOnly reads what it can of ai.local_only from bytes LoadBytes
// refuses, over all its spellings: every known source any of them ticks, and
// the values they agree on. said: they say whether the switch is on. clean is
// false when they are there and do not say it, or cannot be read.
func SalvageLocalOnly(data []byte) (c LocalOnlyConfig, said, clean bool) {
	var root map[string]any
	if yaml.Unmarshal(data, &root) != nil {
		return c, false, false
	}
	values := map[string][]any{}
	sections := 0
	section := func(v any) {
		sections++
		for k, v := range yamlMap(v) {
			values[strings.ToLower(k)] = append(values[strings.ToLower(k)], v)
		}
	}
	dotted := func(key string, v any) {
		sections++
		values[key] = append(values[key], v)
	}
	for k, v := range root {
		key := strings.ToLower(k)
		if rest, ok := strings.CutPrefix(key, "ai.local_only."); ok {
			dotted(rest, v)
		} else if key == "ai.local_only" {
			section(v)
		}
		if key != "ai" {
			continue
		}
		for k, v := range yamlMap(v) {
			key := strings.ToLower(k)
			if rest, ok := strings.CutPrefix(key, "local_only."); ok {
				dotted(rest, v)
			} else if key == "local_only" {
				section(v)
			}
		}
	}

	for _, id := range localOnlySourceIDs {
		if slices.ContainsFunc(values["sources"], func(v any) bool { return ticks(v, id) }) {
			c.Sources = append(c.Sources, id)
		}
	}
	if model, ok := agreed(values["model"]); ok {
		c.Model = strings.TrimSpace(model)
	}
	battery, ok := agreedBool(values["on_battery"])
	c.OnBattery = ok && battery
	if word, ok := agreed(values["when_unavailable"]); ok && word == LocalOnlyCloud {
		c.WhenUnavailable = word // any other word waits, as an absent one does
	}
	c.Enabled, said = agreedBool(values["enabled"])
	return c, said, said || sections == 0
}

// ticks: a list, or one text with commas, as the loader reads it too.
func ticks(v any, source string) bool {
	if text, ok := v.(string); ok {
		return slices.Contains(strings.Split(text, ","), source)
	}
	list, ok := v.([]any)
	return ok && slices.Contains(list, any(source))
}

// agreed is the one text all values have; false for none, or for two.
func agreed(values []any) (string, bool) {
	if len(values) == 0 {
		return "", false
	}
	first := fmt.Sprint(values[0])
	for _, v := range values {
		if v == nil || fmt.Sprint(v) != first {
			return "", false
		}
	}
	return first, true
}

func agreedBool(values []any) (value, ok bool) {
	text, ok := agreed(values)
	if !ok {
		return false, false
	}
	value, err := strconv.ParseBool(text)
	return value, err == nil
}
