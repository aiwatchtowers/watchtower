package watchman

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// The base of a pull request says where a merge lands: one the owner let
// merge could be pointed at main afterwards. So gh pr edit --base is his when
// the base is a branch others build on, or is not to be seen.

var (
	// prEditValued are the options of gh pr edit, its base aside, that take
	// the next word.
	prEditValued = regexp.MustCompile(`^(?:--(?:title|body|body-file|milestone|repo|(?:add|remove)-(?:assignee|label|project|reviewer))|-[tbFmR])$`)
	prEditWords  = []*regexp.Regexp{ghWord, word(`edit`)}
	// baseInText is the option in a text, what stands behind it and its value.
	baseInText = regexp.MustCompile(`(?:^|[^\w-])(?:--base\b|-B)([ \t"'\x60=,\\]*)([^\s"'\x60,;|&()]*)`)
)

// ownersBase reports a base that is not plainly a branch of the agent's own.
func (r PermissionAsk) ownersBase(base string) bool {
	return base == "" || madeWord(base) || strings.ContainsAny(base, "{}=") || strings.HasPrefix(base, "-") ||
		r.Branch != nil && r.Branch.Shared == nil || r.isShared(base)
}

// toolMovesBase is movesBase for the GitHub connector's update_pull_request. A
// base that is not named, or is empty, stays. With the shared branches unknown,
// as in gh pr edit, every other is the owner's; so is an input nobody can read.
func (r PermissionAsk) toolMovesBase() bool {
	server, name, ok := trackerTool(r.Tool)
	if !ok || !strings.Contains(server, "github") || strings.ToLower(name) != "update_pull_request" {
		return false
	}
	input := r.Input
	if input == nil {
		input = json.RawMessage(r.Summary)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) != nil {
		return true
	}
	raw, named := fields["base"]
	var base *string
	if !named || json.Unmarshal(raw, &base) == nil && (base == nil || *base == "") {
		return false
	}
	return base == nil || r.Branch == nil || r.ownersBase(*base)
}

// movesBase reports a gh pr edit that gives a pull request such a base.
// hidden says it only may: an option the shell makes, words from stdin.
func (r PermissionAsk) movesBase(c shellCmd) (moves, hidden bool) {
	if verb, ok := c.ghCmd("pr"); !ok || verb != "edit" {
		return false, false
	}
	if c.xargs {
		return true, true
	}
	args, _ := c.sub("gh", "pr")
	for i := 0; i < len(args); i++ {
		w := args[i]
		name, value, attached := strings.Cut(w, "=")
		short := strings.HasPrefix(w, "-B")
		switch {
		case prEditValued.MatchString(name):
			if !attached {
				i++
			}
			continue
		case short && w != "-B":
			value = strings.TrimPrefix(w[2:], "=")
		case (short || name == "--base") && !attached:
			i++
			value = ""
			if i < len(args) {
				value = args[i]
			}
		case name == "--base":
		case strings.HasPrefix(w, "--") && madeWord(name), c.vars.mayBeOption(w):
			return true, true
		default:
			continue
		}
		if r.ownersBase(value) {
			return true, false
		}
	}
	return false, false
}

// showsBase is movesBase for a text that is not read as commands. Behind a
// comma the value is a program's own, seen or not.
func (r PermissionAsk) showsBase(text string) bool {
	return sign{all: prEditWords}.in(text) && slices.ContainsFunc(baseInText.FindAllStringSubmatch(text, -1), func(m []string) bool {
		return strings.Contains(m[1], ",") || r.ownersBase(m[2])
	})
}
