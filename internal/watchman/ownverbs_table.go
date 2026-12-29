package watchman

import (
	"regexp"
	"slices"
	"strings"
)

// ownCommand is a command of Watchtower outside the watchman, actions and
// background AI groups that refuses to run under an agent (cmd's
// refuseUnderAgent and requireOwner). TestWATCHMAN01_EveryOwnersVerbIsKnown
// fails on one that is missing here.
type ownCommand struct {
	path string
	// flags are the options that make it the owner's, as --name or, for one
	// value alone, --name=start-of-value; none: it always is.
	flags []string
	// unless is an argument with which it is not.
	unless string
}

var ownCommands = []ownCommand{
	{path: "ai local pull"}, {path: "ai local set"}, {path: "ai query", flags: []string{"--compose=watchman_goal"}},
	{path: "aoh accept"}, {path: "aoh link"}, {path: "aoh unlink"},
	{path: "automations auto", unless: "off"}, {path: "automations confirm"}, {path: "automations delete"}, {path: "automations enable"},
	{path: "automations preview"}, {path: "automations push"}, {path: "automations push-resolve"}, {path: "automations reply"}, {path: "automations reset"},
	{path: "automations save", flags: []string{"--confirm-hash", "--path=builtin:"}},
	{path: "automations session-ended"}, {path: "automations session-launched"}, {path: "automations upgrade-builtins"},
	{path: "browser connect-grant"}, {path: "browser disable"}, {path: "browser enable"},
	{path: "coach accept"}, {path: "coach decline"}, {path: "coach rollback"}, {path: "coach run"}, {path: "coach sync-prs"},
	{path: "db encrypt", flags: []string{"--restore-plaintext"}},
	{path: "db key recovery create"}, {path: "db key recovery forget"}, {path: "db key recovery unlock"},
	{path: "db plaintext-copies", flags: []string{"--delete"}}, {path: "db shell", flags: []string{"--write"}}, {path: "db start-fresh"},
	{path: "features enable"},
	{path: "hub adopt"}, {path: "hub allow"}, {path: "hub desktop heartbeat"}, {path: "hub disable"}, {path: "hub enable"}, {path: "hub keychain-probe"},
	{path: "hub name"}, {path: "hub pair"}, {path: "hub recording claim"}, {path: "hub recording discard"}, {path: "hub recording finish"},
	{path: "hub recording list"}, {path: "hub recording progress"}, {path: "hub recordings"}, {path: "hub unlink"},
	{path: "inbox folders create"}, {path: "inbox folders delete"}, {path: "inbox folders move"}, {path: "inbox folders route"}, {path: "inbox folders update"},
	{path: "service install"}, {path: "service uninstall"},
	{path: "tracks enable"}, {path: "tracks instruction"}, {path: "tracks start"},
	{path: "workbench folder automations", flags: []string{"--push"}},
	{path: "workbench methodology", flags: []string{"--ask-guard", "--finish-check"}},
	{path: "workbench review approve"}, {path: "workbench review lessons accept"}, {path: "workbench review lessons dismiss"},
	{path: "workbench review lessons propose"}, {path: "workbench review revert-hunk"}, {path: "workbench review send"},
	{path: "workbench session resume"}, {path: "workbench session-target"},
	{path: "workbench spec-review add-finding"}, {path: "workbench spec-review question"},
	{path: "workbench wakes off"}, {path: "workbench wakes on"},
	{path: "workbench worktree-cleanup", flags: []string{"--add", "--mode", "--off", "--on", "--remove"}},
}

// ownGroups are the first words of ownCommands.
var ownGroups = func() []string {
	var out []string
	for _, o := range ownCommands {
		if group, _, _ := strings.Cut(o.path, " "); !slices.Contains(out, group) {
			out = append(out, group)
		}
	}
	return out
}()

// ownCall is the arguments of a command that may be one of ownCommands.
type ownCall struct {
	args  []string
	made  bool      // a word the shell makes may be any of the path
	xargs bool      // more words come from stdin
	vars  *callVars // the call's variables
}

// owners reports a call of one of ownCommands.
func (c ownCall) owners() bool {
	return slices.ContainsFunc(ownCommands, func(o ownCommand) bool {
		rest, ok, cut := c.behind(strings.Fields(o.path))
		switch {
		case cut:
			return c.xargs
		case !ok:
			return false
		case o.unless != "":
			return !slices.Contains(rest, o.unless) || slices.Contains(rest, "on")
		case len(o.flags) == 0 || c.xargs:
			return true
		}
		return slices.ContainsFunc(o.flags, func(flag string) bool { return c.gives(rest, flag) })
	})
}

// behind is what follows a command's path in the arguments. Options may stand
// between its words, each with a value. cut says the arguments end inside it.
func (c ownCall) behind(path []string) (rest []string, ok, cut bool) {
	k, option := 0, false
	for i, w := range c.args {
		switch {
		case strings.HasPrefix(w, "-"):
			option = !strings.Contains(w, "=")
			continue
		case w == path[k], c.made && !option && madeWord(w):
			if k++; k == len(path) {
				return c.args[i+1:], true, false
			}
		case !option:
			return nil, false, false
		}
		option = false
	}
	return nil, false, true
}

// gives reports an option among args, or in a variable of the call that
// stands there.
func (c ownCall) gives(args []string, flag string) bool {
	name, start, valued := strings.Cut(flag, "=")
	for i, w := range args {
		if madeWord(w) && slices.ContainsFunc(c.vars.expand(w), func(v string) bool { return strings.Contains(" "+v, " "+name) }) {
			return true
		}
		given, value, attached := strings.Cut(w, "=")
		if given != name {
			continue
		}
		if !attached && i+1 < len(args) {
			value = args[i+1]
		}
		if !valued || strings.HasPrefix(value, start) || madeWord(value) {
			return true
		}
	}
	return false
}

var (
	// ownSigns are ownCommands in a text that names Watchtower.
	ownSigns = func() []*regexp.Regexp {
		var plain []string
		var out []*regexp.Regexp
		for _, o := range ownCommands {
			path := strings.ReplaceAll(o.path, " ", verbGap)
			if len(o.flags) == 0 {
				plain = append(plain, path)
				continue
			}
			for _, flag := range o.flags {
				name, start, _ := strings.Cut(flag, "=")
				out = append(out, regexp.MustCompile(`(?s)(?:^|[^\w./-])`+path+`\b.*`+name+`(?:["'\x60,=\s\\]+(?:`+start+`|[$\x60{])|["'\x60]*$)`))
			}
		}
		return append(out, regexp.MustCompile(`(?:^|[^\w./-])(?:`+strings.Join(plain, "|")+`)(?:[^\w-]|$)`),
			regexp.MustCompile(`(?i:watchtower)[\w.-]*`+verbGap+`(?:`+strings.Join(ownGroups, "|")+`)["'\s]+[$\x60{]`))
	}()
	// ownSplit are the words of each, for a call whose program is hidden.
	ownSplit = func() (out [][]*regexp.Regexp) {
		for _, o := range ownCommands {
			var all []*regexp.Regexp
			for _, w := range strings.Fields(o.path) {
				all = append(all, verbWord(w))
			}
			if len(o.flags) == 0 {
				out = append(out, all)
			}
			for _, flag := range o.flags {
				name, _, _ := strings.Cut(flag, "=")
				out = append(out, append(slices.Clip(all), verbWord(name)))
			}
		}
		return out
	}()
)

// showsOwn is showsVerb for ownCommands. Their names are common words, so
// they count only in a text that names Watchtower.
func showsOwn(text string, split bool) bool {
	if !ownWord.MatchString(text) {
		return false
	}
	return slices.ContainsFunc(ownSigns, func(p *regexp.Regexp) bool { return p.MatchString(text) }) ||
		split && slices.ContainsFunc(ownSplit, func(all []*regexp.Regexp) bool { return sign{all: all}.in(text) })
}
