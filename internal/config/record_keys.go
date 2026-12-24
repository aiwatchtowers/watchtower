package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// ReadKeys reads the values config.yaml holds at paths, as the owner wrote
// them: each present path maps to the YAML text of its value (a scalar, a
// list or a whole section); an absent path is left out. Values are read
// raw, never through viper's defaults or a policy (POLICY-03: config.yaml
// keeps the owner's own values), and path segments match case-insensitively
// like viper. A missing file reads as empty. It is the always-on hub's
// config record source (Task 22): the primary publishes what it returns.
func ReadKeys(configPath string, paths []string) (map[string]string, error) {
	root, _, err := readConfigRoot(configPath)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(paths))
	for _, p := range paths {
		n := findYAMLPath(root, strings.Split(p, "."))
		if n == nil {
			continue
		}
		text, err := yamlText(n)
		if err != nil {
			return nil, fmt.Errorf("encoding config key %s: %w", p, err)
		}
		out[p] = text
	}
	return out, nil
}

// WriteKeys makes config.yaml hold exactly keys at paths: a path in keys
// gets its value (YAML text, as ReadKeys gives it), a path not in keys is
// removed so the default applies. Every other key, comment and the order of
// the file are kept (the patch touches only the nodes on each path). The
// file is rewritten, under the write lock and atomically, only when a value
// differs; changed says whether it was. A missing file is created (0600).
// A key in keys that is not one of paths is refused, so a record can never
// set a key its reader does not publish. The On This Mac Only marker follows
// what the written file says (withLocalOnlyMarker).
func WriteKeys(configPath string, paths []string, keys map[string]string) (changed bool, err error) {
	allowed := make(map[string]bool, len(paths))
	for _, p := range paths {
		allowed[p] = true
	}
	for k := range keys {
		if !allowed[k] {
			return false, fmt.Errorf("config key %s is not one the record carries", k)
		}
	}
	values := make(map[string]*yaml.Node, len(keys))
	for k, text := range keys {
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
			return false, fmt.Errorf("parsing the value of config key %s: %w", k, err)
		}
		if len(doc.Content) != 1 {
			return false, fmt.Errorf("the value of config key %s is not one YAML value", k)
		}
		values[k] = doc.Content[0]
	}
	err = WithWriteLock(configPath, func(lk *WriteLock) error {
		changed, err = writeKeysLocked(lk, configPath, paths, values)
		return err
	})
	return changed, err
}

// writeKeysLocked is WriteKeys for parsed values, under the write lock.
func writeKeysLocked(lk *WriteLock, configPath string, paths []string, values map[string]*yaml.Node) (changed bool, err error) {
	root, doc, err := readConfigRoot(configPath)
	if err != nil {
		return false, err
	}
	if hasYAMLAlias(root) {
		// An alias shares its anchor's node, so a set or delete through
		// one would change every key sharing it: expand them first.
		if root, err = materializeYAML(root); err != nil {
			return false, err
		}
		doc.Content[0] = root
	}
	for _, p := range paths {
		segs := strings.Split(p, ".")
		cur := findYAMLPath(root, segs)
		want, ok := values[p]
		switch {
		case !ok && cur == nil:
			continue
		case !ok:
			deleteYAMLPath(root, segs)
			pruneEmptyYAMLParents(root, segs)
			changed = true
			continue
		case cur != nil:
			a, aerr := yamlText(cur)
			b, berr := yamlText(want)
			if aerr == nil && berr == nil && a == b {
				continue
			}
		}
		setYAMLNode(root, segs, want)
		changed = true
	}
	if !changed {
		return false, nil
	}
	var buf strings.Builder
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return false, fmt.Errorf("encoding config: %w", err)
	}
	if err := enc.Close(); err != nil {
		return false, fmt.Errorf("encoding config: %w", err)
	}
	next := []byte(buf.String())
	if err := withLocalOnlyMarker(configPath, next, func() error { return writeFeatureMigrationConfigBytes(lk, next, configPath) }); err != nil {
		return false, err
	}
	return true, nil
}

// readConfigRoot parses config.yaml into its document and root mapping; a
// missing or empty file is an empty mapping.
func readConfigRoot(configPath string) (root, doc *yaml.Node, err error) {
	raw, err := os.ReadFile(configPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fmt.Errorf("reading config: %w", err)
	}
	doc = &yaml.Node{}
	if err := yaml.Unmarshal(raw, doc); err != nil {
		return nil, nil, fmt.Errorf("parsing config: %w", err)
	}
	if len(doc.Content) == 0 {
		doc.Kind = yaml.DocumentNode
		doc.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	root = doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, nil, fmt.Errorf("config root at %s is not a mapping", configPath)
	}
	return root, doc, nil
}

// findYAMLPath is the value node at path, matched case-insensitively; nil
// when absent.
func findYAMLPath(root *yaml.Node, path []string) *yaml.Node {
	node := root
	for _, seg := range path {
		if node.Kind != yaml.MappingNode {
			return nil
		}
		var next *yaml.Node
		for j := 0; j+1 < len(node.Content); j += 2 {
			if strings.EqualFold(node.Content[j].Value, seg) {
				next = node.Content[j+1]
				break
			}
		}
		if next == nil {
			return nil
		}
		for next.Kind == yaml.AliasNode && next.Alias != nil {
			next = next.Alias
		}
		node = next
	}
	return node
}

func hasYAMLAlias(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode {
		return true
	}
	for _, c := range n.Content {
		if hasYAMLAlias(c) {
			return true
		}
	}
	return false
}

// maxExpandedYAMLNodes caps what materializeYAML builds: an alias bomb
// (anchors aliasing anchors) in a hand-edited file is refused, not expanded.
const maxExpandedYAMLNodes = 100_000

// errYAMLAliases refuses a config.yaml whose aliases cannot be expanded.
var errYAMLAliases = errors.New("config.yaml has a recursive or oversized YAML alias")

// materializeYAML is a deep copy of n with every alias replaced by a copy
// of what it names, so writing into it never changes the anchored node
// another key shares. An alias inside the node it names, or an expansion
// past maxExpandedYAMLNodes, is errYAMLAliases.
func materializeYAML(n *yaml.Node) (*yaml.Node, error) {
	budget := maxExpandedYAMLNodes
	return materializeYAMLNode(n, map[*yaml.Node]bool{}, &budget)
}

func materializeYAMLNode(n *yaml.Node, open map[*yaml.Node]bool, budget *int) (*yaml.Node, error) {
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	if *budget--; *budget < 0 || open[n] {
		return nil, errYAMLAliases
	}
	open[n] = true
	defer delete(open, n)
	c := *n
	c.Anchor = ""
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, ch := range n.Content {
		m, err := materializeYAMLNode(ch, open, budget)
		if err != nil {
			return nil, err
		}
		c.Content[i] = m
	}
	return &c, nil
}

// setYAMLNode puts value at path, creating the mappings on the way (a
// scalar on the way is replaced by a mapping) and keeping the casing of
// every key already there.
func setYAMLNode(root *yaml.Node, path []string, value *yaml.Node) {
	node := root
	for i, seg := range path {
		last := i == len(path)-1
		if node.Kind != yaml.MappingNode {
			*node = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		}
		idx := -1
		for j := 0; j+1 < len(node.Content); j += 2 {
			if strings.EqualFold(node.Content[j].Value, seg) {
				idx = j
				break
			}
		}
		if idx < 0 {
			var v *yaml.Node
			if last {
				v = value
			} else {
				v = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			}
			node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: seg}, v)
			node = v
			continue
		}
		if last {
			node.Content[idx+1] = value
			return
		}
		node = node.Content[idx+1]
	}
}

// pruneEmptyYAMLParents removes the mappings on path, deepest first, that
// a deletion left empty, so removing the last key of a section removes the
// section rather than leaving "section: {}" behind.
func pruneEmptyYAMLParents(root *yaml.Node, path []string) {
	for n := len(path) - 1; n > 0; n-- {
		parent := findYAMLPath(root, path[:n])
		if parent == nil || parent.Kind != yaml.MappingNode || len(parent.Content) > 0 {
			return
		}
		deleteYAMLPath(root, path[:n])
	}
}

// yamlText is n's value as YAML text, comments left out, so two values
// compare equal when they hold the same data.
func yamlText(n *yaml.Node) (string, error) {
	var v any
	if err := n.Decode(&v); err != nil {
		return "", err
	}
	b, err := yaml.Marshal(v)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(string(b), "\n"), nil
}
