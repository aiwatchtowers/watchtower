package journal

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// scrubValue applies a Scrub rule to a shipped JSON column (TableSpec.Scrub).
// It fails closed: a value that does not parse as a JSON array ships as
// "[]", so a malformed column never carries what the rule would have
// dropped. NULL stays NULL. An unknown rule is an error: Pack refuses the
// row rather than ship it unscrubbed.
func scrubValue(rule string, v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	var raw []byte
	switch x := v.(type) {
	case string:
		raw = []byte(x)
	case []byte:
		raw = x
	default:
		return "[]", nil
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		return "[]", nil //nolint:nilerr // fail closed: a malformed value ships empty
	}
	var keep func(map[string]any) bool
	switch {
	case strings.HasPrefix(rule, "@drop_attention_sources:"):
		drop := strings.Split(strings.TrimPrefix(rule, "@drop_attention_sources:"), ",")
		keep = func(it map[string]any) bool {
			st, _ := it["source_type"].(string)
			return !slices.Contains(drop, st)
		}
	case rule == "@drop_workbench_automation_notes":
		// A what_happened item without a digest_id came from an automation
		// note; the recipe behind it is not recorded, so every such item goes.
		keep = func(it map[string]any) bool {
			id, ok := it["digest_id"].(float64)
			return ok && id != 0
		}
	default:
		return nil, fmt.Errorf("aoh journal: unknown scrub rule %q", rule)
	}
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		if keep(it) {
			out = append(out, it)
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("aoh journal: scrub %s: %w", rule, err)
	}
	return string(b), nil
}
