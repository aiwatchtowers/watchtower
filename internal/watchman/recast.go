package watchman

import (
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/db"
)

// Words the exact rows take for data can be a command all the same: a shell
// alias, a git alias or another git setting that names a program, and the
// string env -S splits. recast is the text of what such a call may run. It is
// searched for signs of an owner's action like every text nobody read as a
// command; it is no reading of the shell.
type recast struct {
	out     strings.Builder
	unseen  bool // the program of a part cannot be seen
	over    bool // there is more of it than is looked at
	aliases map[string]string
}

// maxAliasDepth bounds aliases that name aliases.
const maxAliasDepth = 8

var (
	// aliasWord is a text's piece that may be an alias's name.
	aliasWord = regexp.MustCompile("[^\\s;|&()<>\"'`\\\\=$]+")
	// splitEscape is what env -S reads as a blank.
	splitEscape = regexp.MustCompile(`\\[_tnrfv]`)
	// gitSettingVar is a variable git takes a setting's value from.
	gitSettingVar = regexp.MustCompile(`^GIT_CONFIG_(?:VALUE_\d+|PARAMETERS)$`)
)

// recastActions are the owner's limits the call's recast text shows a sign
// of. A text that cannot be seen into goes back when a hard-limit word is in
// the call.
func recastActions(r PermissionAsk, call callActions, extra []db.WatchmanExtraLimit) (found limitSet, onlyRm bool) {
	t := recast{aliases: map[string]string{}}
	cmds := r.read.cmds
	if call.plain { // a line of a message git or gh reads is text
		cmds = slices.DeleteFunc(slices.Clone(cmds), func(c shellCmd) bool { return c.body })
	}
	for _, c := range cmds {
		t.define(r, c)
	}
	last := ""
	for _, c := range cmds {
		if c.split != "" {
			t.add(r, c, splitEscape.ReplaceAllString(c.split, " "), "")
		}
		if len(t.aliases) > 0 && c.raw != last && !definesAlias(c) {
			last = c.raw // a mark and its command share one text
			if text := t.expand(c.raw, nil); text != c.raw {
				t.add(r, c, text, "")
			}
		}
		if c.w[0] == "git" {
			t.git(r, c)
		}
	}
	for name, values := range r.read.vars.values {
		if gitSettingVar.MatchString(name) {
			for _, v := range values {
				t.add(r, shellCmd{}, v[max(0, strings.Index(v, "!")):], "")
			}
		}
	}
	found, onlyRm = r.signsIn(t.out.String(), extra)
	if (t.unseen || t.over) && lenientLimitHit(r.Summary) {
		found.add(LimitUnreadable)
		onlyRm = false
	}
	return found, onlyRm
}

// add takes in a program with its words, and the arguments c gives it.
// Behind a cd or an option that leads out of the folder its relative paths
// cannot be placed, and xargs adds paths.
func (t *recast) add(r PermissionAsk, c shellCmd, program, args string) {
	program = strings.TrimLeft(program, "! ")
	if t.out.Len()+len(program)+len(args) > maxCommandBytes {
		t.over = true
		return
	}
	t.unseen = t.unseen || hidesProgram.MatchString(program)
	if c.elsewhere || c.cwd == cwdUnknown || c.cwd != "" && !r.inside(c.cwd, false) {
		t.out.WriteString("cd $ ; ")
	}
	t.out.WriteString(program + " " + args)
	if c.xargs {
		t.out.WriteString(" $")
	}
	t.out.WriteString("\n")
}

// aliasModifiers are the shell's words that may stand in front of alias.
var aliasModifiers = []string{"builtin", "noglob", "nocorrect"}

// definesAlias reports the shell's alias command.
func definesAlias(c shellCmd) bool {
	return c.w[0] == "alias" || slices.Contains(aliasModifiers, c.w[0]) && len(c.w) > 1 && c.w[1] == "alias"
}

// define takes in the aliases c defines. One for a file's ending (zsh's
// alias -s) runs without its name in sight.
func (t *recast) define(r PermissionAsk, c shellCmd) {
	if !definesAlias(c) {
		return
	}
	suffix := false
	for _, w := range c.w[1:] {
		name, value, ok := strings.Cut(w, "=")
		if !ok {
			suffix = suffix || strings.HasPrefix(w, "-") && strings.Contains(w, "s")
			continue
		}
		t.aliases[name] += "; " + value // every value it is given
		if suffix {
			t.add(r, c, value, "")
		}
	}
}

// expand is text with each alias in it, wherever it stands, replaced by its
// value: open are the aliases it is inside of, which the shell leaves alone.
func (t *recast) expand(text string, open []string) string {
	left := maxCommandBytes
	return aliasWord.ReplaceAllStringFunc(text, func(w string) string {
		value, ok := t.aliases[w]
		if !ok || slices.Contains(open, w) || t.over {
			return w
		}
		if len(open) < maxAliasDepth {
			value = t.expand(value, append(slices.Clip(open), w))
		} else {
			t.over = true
		}
		if left -= len(value); left < 0 {
			t.over = true
			return w
		}
		return value
	})
}

// git takes in the settings c gives git. An alias with ! in front is a
// program that gets the words behind it; one without is a command of git's,
// read as the call stands. Another setting's value may be a program too.
func (t *recast) git(r PermissionAsk, c shellCmd) {
	sub, elsewhere := gitGlobals(c.w)
	c.elsewhere = c.elsewhere || elsewhere
	args := strings.Join(c.w[min(sub+1, len(c.w)):], " ")
	set := func(key, value string) {
		if !setsAlias.MatchString(key) {
			t.add(r, c, value, "")
		} else if strings.HasPrefix(value, "!") {
			t.add(r, c, value, args)
		}
	}
	for i := 1; i < min(sub, len(c.w)); i++ {
		option, setting, attached := strings.Cut(c.w[i], "=")
		if !gitValuedGlobals[option] {
			continue
		}
		if !attached {
			i++
			setting = c.w[min(i, len(c.w)-1)]
		}
		key, value, _ := strings.Cut(setting, "=")
		switch option {
		case "-c":
			set(key, value)
		case "--config-env":
			values := r.read.vars.values[value]
			t.unseen = t.unseen || setsAlias.MatchString(key) && (len(values) == 0 || slices.Contains(values, overBudget))
			for _, v := range values {
				set(key, v)
			}
		}
	}
	if rest, ok := c.sub("git", "config"); ok {
		for _, w := range rest {
			if strings.HasPrefix(w, "!") {
				t.add(r, c, w, "")
			}
		}
	}
}
