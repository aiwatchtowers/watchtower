package inboxfeed

import (
	"fmt"
	"strings"
)

// The personal-target tools of the full chats and `watchtower mcp --targets`
// (internal/tools):
// their cards name every target as "#id text" from the stored args' titles,
// one line per change, never clipped (Swift
// ChatAgentAction.personalTargetTools, approvedAsShownTools).
const (
	toolCreatePersonalTargets = "create_personal_targets"
	toolUpdatePersonalTarget  = "update_personal_target"
	toolDeletePersonalTarget  = "delete_personal_target"
)

// personalTargetFields are the fields an update or a created item may set
// besides its text and parent, in the order a card lists them; a quoted
// field is free text.
var personalTargetFields = []struct {
	key    string
	quoted bool
}{{"status", false}, {"priority", false}, {"due", false}, {"tags", false}, {"intent", true}}

// personalTargetLines are the three personal-target tools' card lines
// (ActionSummaryLines.personalTargetSummaryLines is the Swift twin): one per
// created item, the update's changes on one line, the delete with what
// happens to its sub-targets, then "Reason: …". Read from the stored args
// only — titles (`{"<id>": text}`), was (an update's old values) and
// children are what NormalizeBound pinned at propose time; client is the
// Approve all group's header, not a card line.
func personalTargetLines(tool string, args map[string]any) ([]string, bool) {
	titles, _ := args["titles"].(map[string]any)
	name := func(id any) string {
		s, _ := stringValue(id)
		if t, ok := stringValue(titles[s]); ok && t != "" {
			return "#" + s + " " + t
		}
		return "#" + s
	}
	var lines []string
	switch tool {
	case toolCreatePersonalTargets:
		lines = createTargetLines(args, name)
	case toolUpdatePersonalTarget:
		lines = []string{updateTargetLine(args, name)}
	case toolDeletePersonalTarget:
		lines = []string{deleteTargetLine(args, name)}
	default:
		return nil, false
	}
	if reason, ok := stringValue(args["reason"]); ok && reason != "" {
		lines = append(lines, "Reason: "+reason)
	}
	return lines, true
}

// createTargetLines: `Create "Hiring" at top level, with #12 Offer letter
// moved into it`, under `#40 Hiring` (parent_id) or `"Team"` (parent_key, an
// earlier item's text), then the item's other fields.
func createTargetLines(args map[string]any, name func(any) string) []string {
	items, _ := args["items"].([]any)
	byKey := map[string]string{}
	var lines []string
	for _, v := range items {
		item, _ := v.(map[string]any)
		text, _ := stringValue(item["text"])
		if key, ok := stringValue(item["key"]); ok && key != "" {
			byKey[key] = text
		}
		line := "Create " + quoted(text)
		parentID, _ := stringValue(item["parent_id"])
		parentKey, keyed := stringValue(item["parent_key"])
		switch {
		case parentID != "" && parentID != "0":
			line += " under " + name(item["parent_id"])
		case keyed:
			parent, ok := byKey[parentKey]
			if !ok {
				parent = parentKey
			}
			line += " under " + quoted(parent)
		default:
			line += " at top level"
		}
		if moves, _ := item["move_ids"].([]any); len(moves) > 0 {
			named := make([]string, len(moves))
			for i, id := range moves {
				named[i] = name(id)
			}
			line += ", with " + strings.Join(named, ", ") + " moved into it"
		}
		for _, f := range personalTargetFields {
			if v, ok := item[f.key]; ok {
				line += "; " + f.key + " " + fieldValue(v, f.quoted)
			}
		}
		lines = append(lines, line)
	}
	return lines
}

// updateTargetLine: only the fields the update changes, "; "-joined, each
// with its old value from was — `Rename #14 "Q1 stuff" → "Q1 planning";
// status todo → done`, `Move #12 Offer letter under #40 Hiring`, or `Change
// #14 Q1 stuff: priority medium → high` when it neither renames nor moves.
// was holds every field the update names, so a field whose old value equals
// the new one is left out; with nothing left the line says "no change". A
// parent_id of 0 (or null) moves it to the top level.
func updateTargetLine(args map[string]any, name func(any) string) string {
	was, _ := args["was"].(map[string]any)
	// changed: the update sets key to a value other than its old one; old
	// is that value, hasOld whether was carries it.
	changed := func(key string) (v, old any, hasOld, ok bool) {
		v, ok = args[key]
		old, hasOld = was[key]
		if ok && hasOld {
			ok = !sameFieldValue(v, old)
		}
		return v, old, hasOld, ok
	}
	target := name(args["target_id"])
	var parts []string
	text, oldText, hasOldText, renamed := changed("text")
	if renamed {
		old := ""
		if hasOldText {
			old = " " + fieldValue(oldText, true)
		}
		id, _ := stringValue(args["target_id"])
		parts = append(parts, "Rename #"+id+old+" → "+fieldValue(text, true))
	}
	if parent, _, _, ok := changed("parent_id"); ok {
		where := "to the top level"
		if id, ok := stringValue(parent); ok && id != "0" {
			where = "under " + name(parent)
		}
		if renamed {
			parts = append(parts, "move "+where)
		} else {
			parts = append(parts, "Move "+target+" "+where)
		}
	}
	var changes []string
	for _, f := range personalTargetFields {
		v, old, hasOld, ok := changed(f.key)
		if !ok {
			continue
		}
		change := f.key + " "
		if hasOld {
			change += fieldValue(old, f.quoted) + " "
		}
		changes = append(changes, change+"→ "+fieldValue(v, f.quoted))
	}
	switch {
	case len(parts) > 0:
		return strings.Join(append(parts, changes...), "; ")
	case len(changes) > 0:
		return "Change " + target + ": " + strings.Join(changes, "; ")
	}
	return "Change " + target + ": no change"
}

// sameFieldValue reports whether a field's new and old values are one: two
// lists element by element (so ["a","b"] and ["a, b"] differ, though both
// read "a, b"), anything else by its text.
func sameFieldValue(v, old any) bool {
	nl, newIsList := v.([]any)
	ol, oldIsList := old.([]any)
	if newIsList || oldIsList {
		if !newIsList || !oldIsList || len(nl) != len(ol) {
			return false
		}
		for i := range nl {
			if !sameFieldValue(nl[i], ol[i]) {
				return false
			}
		}
		return true
	}
	a, _ := stringValue(v)
	b, _ := stringValue(old)
	return a == b
}

// deleteTargetLine: `Delete #15 Old idea and its 2 Watchman chats — its 2
// sub-targets (#16, #17) move to the top level`, from the chats and
// children NormalizeBound recorded.
func deleteTargetLine(args map[string]any, name func(any) string) string {
	line := "Delete " + name(args["target_id"])
	if n, _ := stringValue(args["chats"]); n == "1" {
		line += " and its Watchman chat"
	} else if n != "" && n != "0" {
		line += " and its " + n + " Watchman chats"
	}
	children, _ := args["children"].([]any)
	if len(children) == 0 {
		return line
	}
	ids := make([]string, len(children))
	for i, c := range children {
		s, _ := stringValue(c)
		ids[i] = "#" + s
	}
	if len(children) == 1 {
		return line + " — its 1 sub-target (" + ids[0] + ") moves to the top level"
	}
	return line + fmt.Sprintf(" — its %d sub-targets (%s) move to the top level", len(children), strings.Join(ids, ", "))
}

// fieldValue is a field's value on a card: free text in straight quotes, any
// other value as is, an empty one as "none".
func fieldValue(v any, isText bool) string {
	s, _ := stringValue(v)
	if isText {
		return quoted(s)
	}
	if s == "" {
		return "none"
	}
	return s
}

func quoted(s string) string { return `"` + s + `"` }
