package watchman

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// callVars are the values a call gives its shell variables, to see where a
// path like $F or $D/.zshrc leads. What the shell really has at that point is
// not known, so such a path is one that may be meant, never a sure one.
type callVars struct {
	values map[string][]string
	budget int  // expansions left for the call
	option bool // a value may be an option: it starts with -
}

const (
	maxVarValues  = 16
	maxExpansions = 4096
	// overBudget stands for a path this reader stopped expanding: a
	// protected one, so that the call goes back to the agent.
	overBudget = "/etc/?"
)

// defaultValue is ${NAME:-value} and its like, which may be value.
var defaultValue = regexp.MustCompile(`\$\{\w+:?[-=+]([^{}]*)\}`)

var variable = regexp.MustCompile(`\$(?:\{(\w+)\}|(\w+))`)

// readVars collects the variables the commands of a call set.
func readVars(cmds ...[]shellCmd) *callVars {
	v := &callVars{values: map[string][]string{}, budget: maxExpansions}
	for _, list := range cmds {
		for _, c := range list {
			for _, a := range append(slices.Clip(c.assigns), exported(c)...) {
				name, value, _ := strings.Cut(a, "=")
				if base, more := strings.CutSuffix(name, "+"); more {
					name = base
					if had := v.values[name]; len(had) > 0 {
						value = had[len(had)-1] + value
					}
				}
				if len(value) > maxFolderBytes || len(v.values[name]) >= maxVarValues {
					value = overBudget
				}
				v.option = v.option || strings.HasPrefix(value, "-")
				if !slices.Contains(v.values[name], value) {
					v.values[name] = append(v.values[name], value)
				}
			}
		}
	}
	return v
}

// mayBeOption reports a word that starts with an expansion which this call may
// have made an option.
func (v *callVars) mayBeOption(w string) bool {
	return strings.HasPrefix(w, "$") && (v != nil && v.option || strings.HasPrefix(defaultValue.ReplaceAllString(w, "$1"), "-"))
}

// expand are the paths word p may stand for, apart from itself.
func (v *callVars) expand(p string) (out []string) {
	if !strings.Contains(p, "$") {
		return nil
	}
	open := []string{p}
	if q := defaultValue.ReplaceAllString(p, "$1"); q != p {
		open = append(open, q)
	}
	if v == nil || len(v.values) == 0 {
		return open[1:] // no variable of the call to look up
	}
	for depth := 0; len(open) > 0; depth++ {
		var next []string
		for _, q := range open {
			at := slices.IndexFunc(variable.FindAllStringSubmatchIndex(q, 8), func(m []int) bool { return v.values[varName(q, m)] != nil })
			if at < 0 {
				if q != p {
					out = append(out, q)
				}
				if d := defaultValue.ReplaceAllString(q, "$1"); d != q {
					out = append(out, d)
				}
				continue
			}
			m := variable.FindAllStringSubmatchIndex(q, 8)[at]
			for _, value := range v.values[varName(q, m)] {
				if v.budget--; v.budget < 0 || depth > 8 || len(q)+len(value) > maxFolderBytes {
					return append(out, overBudget)
				}
				next = append(next, q[:m[0]]+value+q[m[1]:])
			}
		}
		open = next
	}
	return out
}

func varName(q string, m []int) string {
	if m[2] >= 0 {
		return q[m[2]:m[3]]
	}
	return q[m[4]:m[5]]
}

// pastExpansion places a path that climbs with .. behind an expansion
// ($X/../y): only what follows the last .. is known of it, below a folder
// that is not, or below the root.
func pastExpansion(p string) (at []string, climbs bool) {
	i := strings.IndexAny(p, "$`")
	if i < 0 || !strings.Contains(p[i:]+"/", "/../") {
		return nil, false
	}
	rest := p[strings.LastIndex(p+"/", "/../")+3:]
	return []string{path.Join(unknownFolder, rest), path.Join("/", rest)}, true
}
