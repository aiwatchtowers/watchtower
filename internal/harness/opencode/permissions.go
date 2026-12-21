package opencode

import (
	"encoding/json"
	"path"
	"slices"
)

// askActions are what a session asks about when the owner set no rules (P14:
// OpenCode's own default allows them), with the names of the first version's
// tools that OpenCode reads as the same action.
var askActions = []struct {
	action string
	v1     []string
}{
	{"shell", []string{"shell", "bash"}},
	{"edit", []string{"edit", "write", "patch", "apply_patch"}},
	{"write", []string{"edit", "write", "patch", "apply_patch"}},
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
		if !slices.ContainsFunc(ruled, func(n string) bool { return rules1(n, a.action, a.v1) }) {
			rules = append(rules, object{{"action", quoteJSON(a.action)}, {"resource", quoteJSON("*")}, {"effect", quoteJSON("ask")}}.raw())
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

// rules1 reports whether the first version's name pattern n (a tool name, or
// a glob such as "ba*" or "*") names action or one of its v1 names.
func rules1(n, action string, v1 []string) bool {
	for _, name := range append([]string{action}, v1...) {
		if ok, err := path.Match(n, name); err == nil && ok {
			return true
		}
	}
	return false
}
