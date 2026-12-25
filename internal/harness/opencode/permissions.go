package opencode

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// askActions are what a session asks about when the owner set no rules (P14:
// OpenCode's own default allows them).
var askActions = []string{"shell", "edit", "write"}

// v1Actions are the exact first-version names OpenCode 2.5.1 reads as another
// action (its config loader maps a "tools" or "permission" key this way
// before any matching); every other name is an action pattern as it is.
var v1Actions = map[string]string{
	"bash": "shell", "write": "edit", "patch": "edit", "apply_patch": "edit",
	"task":                        "subagent",
	"experimental_image_generate": "generate_image", "experimental_video_generate": "generate_video",
}

// addDefaultAsk puts the default question in front of docs' rules when the
// owner set none ("tools", "permission" and "permissions" all missing), or
// when OpenCode would skip some of them; then a line says so. The last
// matching rule wins, so in front of the owner's it weakens none. OpenCode
// reads a file's "tools" and "permission" before its "permissions": for an
// action the first file rules there, no question is added.
func addDefaultAsk(docs []document) (notices []string) {
	set, broken := false, false
	var ruled []string // the names the first file's v1 keys rule
	note := func(line string) {
		broken = true
		if !slices.Contains(notices, line) {
			notices = append(notices, line)
		}
	}
	bad := func(key string) {
		note(`"` + key + `" in your OpenCode config is not in the form OpenCode reads, so this session starts without it.`)
	}
	badRule := func(key string) {
		note(`A rule in "` + key + `" in your OpenCode config is not in the form OpenCode reads, so this session starts without that rule.`)
	}
	for i, d := range docs {
		if raw, ok := d.cfg.get("permissions"); ok {
			set = true
			if rules, ok := parseList(raw); !ok {
				bad("permissions")
				docs[i].cfg = d.cfg.set("permissions", listJSON(nil))
			} else if slices.ContainsFunc(rules, func(r json.RawMessage) bool { return !validRule(r) }) {
				badRule("permissions") // it stays: OpenCode skips it alone
			}
		}
		var names []string
		if raw, ok := d.cfg.get("tools"); ok {
			set = true
			o, off := parseObject(raw)
			if off >= 0 {
				bad("tools")
			}
			for _, m := range o {
				if v := string(m.raw); v == "true" || v == "false" {
					names = append(names, m.key)
				} else {
					badRule("tools")
				}
			}
		}
		if raw, ok := d.cfg.get("permission"); ok {
			set = true
			o, off := parseObject(raw)
			switch {
			case validEffect(raw):
				names = append(names, "*")
			case off >= 0:
				bad("permission")
			}
			for _, m := range o {
				patterns, off := parseObject(m.raw)
				if off >= 0 {
					patterns = object{{"*", m.raw}}
				}
				for _, p := range patterns {
					if validEffect(p.raw) {
						names = append(names, m.key)
					} else {
						badRule("permission")
					}
				}
			}
		}
		if i == 0 {
			ruled = names
		}
	}
	if set && !broken {
		return nil
	}
	var rules []json.RawMessage
	for _, a := range askActions {
		if !slices.ContainsFunc(ruled, func(n string) bool { return rules1(n, a) }) {
			rules = append(rules, object{{"action", quoteJSON(a)}, {"resource", quoteJSON("*")}, {"effect", quoteJSON("ask")}}.raw())
		}
	}
	raw, _ := docs[0].cfg.get("permissions")
	owners, _ := parseList(raw)
	docs[0].cfg = docs[0].cfg.set("permissions", listJSON(append(rules, owners...)))
	return notices
}

func validRule(raw json.RawMessage) bool {
	o, off := parseObject(raw)
	if off >= 0 {
		return false
	}
	for _, key := range []string{"action", "resource"} {
		var s string
		if v, ok := o.get(key); !ok || json.Unmarshal(v, &s) != nil {
			return false
		}
	}
	effect, _ := o.get("effect")
	return validEffect(effect)
}

func validEffect(raw json.RawMessage) bool {
	var s string
	return json.Unmarshal(raw, &s) == nil && slices.Contains([]string{"allow", "ask", "deny"}, s)
}

// rules1 reports whether the first version's key n (a tool name, or a
// pattern such as "sh*" or "*") rules action, the way OpenCode 2.5.1 matches
// it: an exact v1 name is mapped first (v1Actions), then only "*" (any run)
// and "?" (one character) are wildcards, everything else ("[" and "]"
// included) is literal, and case counts.
func rules1(n, action string) bool {
	if a, ok := v1Actions[n]; ok {
		n = a
	}
	var re strings.Builder
	re.WriteString("(?s)^")
	for _, r := range n {
		switch r {
		case '*':
			re.WriteString(".*")
		case '?':
			re.WriteString(".")
		default:
			re.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	re.WriteString("$")
	return regexp.MustCompile(re.String()).MatchString(action)
}
