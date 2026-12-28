package watchman

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"watchtower/internal/db"
	"watchtower/internal/shellread"
)

// Words the exact rows take for data can be a command all the same: a shell
// alias, a git alias or another git setting that names a program, and the
// string env -S splits. recast writes out the text such a call may run. That
// text is searched for signs of an owner's action like every text nobody read
// as a command, and read again as a call of its own, for one shape in another;
// it is no reading of the shell.
type recast struct {
	r         PermissionAsk
	out       strings.Builder // what is searched
	outAway   strings.Builder // what is searched and runs in an unknown folder
	next      []recastText    // what is read again
	seen      map[string]bool
	hides     map[string]bool // whether a text hides its program
	left      int             // bytes still taken in
	unseen    bool            // the program of a part cannot be seen
	gitUnseen bool            // so for a setting or a variable that only git reads
	runsGit   bool            // the call runs git
	over      bool            // there is more of it than is looked at

	setters []shellCmd // the commands whose variables count
	vars    *callVars
	shell   map[string]string       // the aliases of the text being read
	git     map[string][]gitSetting // git's, by name in small letters
	moved   bool                    // an alias left the folder
}

// recastText is a text to read again. moved says its folder is not known.
type recastText struct {
	text  string
	moved bool
}

// gitSetting is a git alias's value and the command that gives it.
type gitSetting struct {
	value string
	from  shellCmd
	used  bool
}

const (
	// maxAliasDepth bounds aliases that name aliases.
	maxAliasDepth = 8
	// maxRecasts bounds one shape inside another, maxRecastTexts how many
	// texts are read again.
	maxRecasts     = 4
	maxRecastTexts = 2048
)

var (
	// aliasWord is a text's piece that may be an alias's name.
	aliasWord = regexp.MustCompile("[^\\s;|&()<>\"'`\\\\=$]+")
	// splitEscape is what env -S reads as a blank.
	splitEscape = regexp.MustCompile(`\\[_tnrfv]`)
	// folderOfProgram is a variable in front of a program's own name.
	folderOfProgram = regexp.MustCompile(`\$(?:\w+|\{\w+\})((?:/[\w.@+-]+)+)`)
	// leavesFolder is a text that changes the folder for the commands after it.
	leavesFolder = regexp.MustCompile(`(?:^|[;&|\n{])\s*(?:builtin\s+)?(?:cd|chdir|pushd|popd)(?:\s|$)`)
	// plainWord is a word that needs no quotes; a $ in one still counts.
	plainWord = regexp.MustCompile(`^[^\s"'\\;|&()<>{}#]+$`)
	// compoundWords stand in front of a command inside a shell's compound one.
	compoundWords = []string{"if", "then", "elif", "else", "while", "until", "do", "!", "{"}

	// gitProgram are git's settings whose value it runs, in small letters:
	// the closed list. Any other setting is data.
	gitProgram = regexp.MustCompile(`^(?:alias\..+` +
		`|core\.(?:pager|editor|sshcommand|fsmonitor|askpass|gitproxy|alternaterefscommand)|pager\..+|sequence\.editor` +
		`|interactive\.difffilter|diff\.external|diff\..+\.(?:command|textconv)|(?:difftool|mergetool|guitool|browser|man)\..+\.(?:cmd|path)` +
		`|merge\..+\.driver|filter\..+\.(?:clean|smudge|process)|credential\.(?:.+\.)?helper|gpg\.(?:.+\.)?program|gpg\.ssh\.defaultkeycommand` +
		`|remote\..+\.(?:uploadpack|receivepack)|uploadpack\.packobjectshook|submodule\..+\.update|tar\..+\.command|trailer\..+\.(?:cmd|command)` +
		`|sendemail\.(?:.+\.)?(?:sendmailcmd|smtpserver|tocmd|cccmd|headercmd)` +
		`|gc\.recentobjectshook|hook\..+\.command|imap\.tunnel|instaweb\.httpd)$`)
	// gitProgramVars are the variables git takes a program from.
	gitProgramVars = []string{"GIT_EXTERNAL_DIFF", "GIT_SSH", "GIT_SSH_COMMAND", "GIT_PAGER", "GIT_EDITOR", "GIT_SEQUENCE_EDITOR",
		"GIT_ASKPASS", "GIT_PROXY_COMMAND"}
	// commonProgramVars are those that other programs read too.
	commonProgramVars = []string{"PAGER", "EDITOR", "VISUAL"}
)

// gitRuns reports a git setting whose value is a program, or whose key hides
// which setting it is. A setting's middle part is a free name.
func gitRuns(key string) bool {
	section, rest, _ := strings.Cut(key, ".")
	return strings.ContainsAny(section+rest[strings.LastIndex(rest, ".")+1:], "$`") || gitProgram.MatchString(strings.ToLower(key))
}

// recastActions are the owner's limits the call's recast text shows a sign
// of. A text that cannot be seen into goes back when a hard-limit word is in
// the call.
func recastActions(r PermissionAsk, call callActions, extra []db.WatchmanExtraLimit) (found limitSet, onlyRm bool) {
	t := recast{r: r, seen: map[string]bool{}, hides: map[string]bool{}, left: maxCommandBytes, git: map[string][]gitSetting{}}
	cmds, bare := r.read.cmds, r.read.bare
	if call.plain { // a line of a message git or gh reads is text
		body := func(c shellCmd) bool { return c.body }
		cmds, bare = slices.DeleteFunc(slices.Clone(cmds), body), slices.DeleteFunc(slices.Clone(bare), body)
	}
	t.level(cmds, bare)
	verb, finds := false, unread{r: r, braces: newBraceBudget()}
	for depth := 0; len(t.next) > 0 && !t.over; depth++ {
		texts := t.next
		t.next = nil
		cmds, bare = nil, nil
		for _, again := range texts {
			read := readCall(again.text, r.Cwd)
			for _, c := range read.cmds {
				verb = verb || ownersVerb(c)
				t.unseen = t.unseen || hiddenShape(c, "|")
				if c.w[0] == "find" { // no row reads this one
					t.out.WriteString(finds.deletes(c) + "\n")
				}
				c.elsewhere = c.elsewhere || again.moved
				cmds = append(cmds, c)
			}
			bare = append(bare, read.bare...)
		}
		t.level(cmds, bare)
		t.over = t.over || depth == maxRecasts && len(t.next) > 0
	}
	found, onlyRm = r.signsIn(t.out.String(), extra)
	if away, awayRm := r.signsIn(t.outAway.String(), extra); len(away) > 0 {
		onlyRm = awayRm && (onlyRm || len(found) == 0)
		found.addAll(away)
	}
	if verb || (t.unseen || t.gitUnseen && t.runsGit || t.over) && lenientLimitHit(r.Summary) {
		found.add(LimitUnreadable)
	}
	return found, onlyRm
}

// level takes in what the commands of one text may run.
func (t *recast) level(cmds, bare []shellCmd) {
	cmds = compoundOpened(cmds)
	t.setters = slices.Concat(t.setters, bare, cmds)
	t.vars = readVars(t.setters)
	t.shell, t.moved = map[string]string{}, false
	for _, c := range cmds {
		t.define(c)
		if c.w[0] == "git" {
			t.runsGit = true
			t.gitSettings(c)
		}
	}
	unseen := t.unseen
	t.gitVariables()
	t.unseen, t.gitUnseen = unseen, t.gitUnseen || t.unseen
	for _, name := range commonProgramVars {
		for _, v := range t.vars.values[name] {
			t.set(shellCmd{}, "core.pager", v)
		}
	}
	t.unseen = unseen // a value out of sight is an everyday one here
	last := ""
	for _, c := range cmds {
		if c.split != "" {
			t.add(c, "env "+splitEscape.ReplaceAllString(c.split, " "), "")
		}
		if len(t.shell) > 0 && c.raw != last && !definesAlias(c) {
			last = c.raw // a mark and its command share one text
			if text := t.expand(c.raw, nil); text != c.raw {
				t.add(c, text, "")
				t.moved = t.moved || leavesFolder.MatchString(text)
			} else if t.moved && namesDelete(c.raw) {
				c.cwd = cwdUnknown
				t.add(c, c.raw, "")
			}
		}
		switch c.w[0] {
		case "git":
			t.useGitAlias(c)
		case "find":
			t.found(c)
		}
	}
	unseen = t.unseen
	for _, name := range slices.Sorted(maps.Keys(t.git)) {
		for i := range t.git[name] {
			if s := &t.git[name][i]; !s.used {
				s.used = true
				t.add(s.from, s.value, "")
			}
		}
	}
	t.unseen, t.gitUnseen = unseen, t.gitUnseen || t.unseen
}

// compoundOpened is cmds with a command behind then, do and the like read
// without that word.
func compoundOpened(cmds []shellCmd) []shellCmd {
	if !slices.ContainsFunc(cmds, func(c shellCmd) bool { return slices.Contains(compoundWords, c.w[0]) }) {
		return cmds
	}
	var out []shellCmd
	for _, c := range cmds {
		if !slices.Contains(compoundWords, c.w[0]) {
			out = append(out, c)
			continue
		}
		text := strings.TrimSpace(c.raw)
		for {
			i := strings.IndexAny(text+" ", " \t\n")
			if !slices.Contains(compoundWords, text[:i]) {
				break
			}
			text = strings.TrimSpace(text[i:])
		}
		for _, inner := range readCall(text, "").cmds {
			inner.cwd = c.cwd
			out = append(out, inner)
		}
	}
	return out
}

// add takes in a program with its words, and the arguments c gives it.
// Behind a cd or an option that leads out of the folder its relative paths
// cannot be placed, and xargs adds paths.
func (t *recast) add(c shellCmd, program, args string) {
	program = strings.TrimLeft(program, "!") + " " + args
	if c.xargs {
		program += " $"
	}
	hides, known := t.hides[program]
	if !known {
		hides = strings.Contains(program, overBudget) || hidesProgram.MatchString(folderOfProgram.ReplaceAllString(program, ".$1"))
		t.hides[program] = hides
	}
	t.unseen = t.unseen || hides
	if moved := t.away(c); t.again(program, moved) {
		t.search(program, moved)
	}
}

// search takes in a text to look for signs in; moved holds for it alone.
func (t *recast) search(text string, moved bool) {
	if moved {
		t.outAway.WriteString("cd $ ; " + text + "\n")
	} else {
		t.out.WriteString(text + "\n")
	}
}

// away reports a command whose folder is not known to be the session's.
func (t *recast) away(c shellCmd) bool {
	return c.elsewhere || c.cwd == cwdUnknown || c.cwd != "" && !t.r.inside(c.cwd, false)
}

// again marks a text to read once more; false for one already taken in, or
// past the bound.
func (t *recast) again(text string, moved bool) bool {
	key := text
	if moved {
		key = "cd $ ; " + text
	}
	if t.seen[key] || t.over {
		return false
	}
	t.seen[key] = true
	if t.left -= len(text); t.left < 0 || len(t.next) >= maxRecastTexts {
		t.over = true
		return false
	}
	t.next = append(t.next, recastText{text, moved})
	return true
}

// values are what a word may stand for: itself when no variable of the call
// is in it.
func (t *recast) values(word string) []string {
	if out := t.vars.expand(word); len(out) > 0 {
		return out
	}
	return []string{word}
}

// quoted joins words into a text that reads as the same words.
func quoted(words []string) string {
	out := make([]string, len(words))
	for i, w := range words {
		if !plainWord.MatchString(w) {
			w = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(w) + `"`
		}
		out[i] = w
	}
	return strings.Join(out, " ")
}

// aliasModifiers are the shell's words that may stand in front of alias.
var aliasModifiers = []string{"builtin", "noglob", "nocorrect"}

// definesAlias reports the shell's alias command.
func definesAlias(c shellCmd) bool {
	return c.w[0] == "alias" || slices.Contains(aliasModifiers, c.w[0]) && len(c.w) > 1 && c.w[1] == "alias"
}

// define takes in the aliases c defines. One for a file's ending (zsh's
// alias -s) runs without its name in sight.
func (t *recast) define(c shellCmd) {
	if !definesAlias(c) {
		return
	}
	suffix := false
	for _, word := range c.w[1:] {
		for _, w := range t.values(word) {
			name, value, ok := strings.Cut(w, "=")
			t.unseen = t.unseen || strings.ContainsAny(name, "$`") || w == overBudget
			if !ok {
				suffix = suffix || strings.HasPrefix(w, "-") && strings.Contains(w, "s")
				continue
			}
			t.shell[name] += "; " + value // every value it is given
			if suffix {
				t.add(c, value, "")
			}
		}
	}
}

// expand is text with each alias in it, wherever it stands, replaced by its
// value: open are the aliases it is inside of, which the shell leaves alone.
func (t *recast) expand(text string, open []string) string {
	left := maxCommandBytes
	return aliasWord.ReplaceAllStringFunc(text, func(w string) string {
		value, ok := t.shell[w]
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

// gitSettings takes in the settings git command c gives or writes down.
func (t *recast) gitSettings(c shellCmd) {
	sub, elsewhere := gitGlobals(c.w)
	c.elsewhere = c.elsewhere || elsewhere
	for i := 1; i < min(sub, len(c.w)); i++ {
		option, setting, attached := strings.Cut(c.w[i], "=")
		if !gitValuedGlobals[option] {
			continue
		}
		if !attached {
			i++
			setting = c.w[min(i, len(c.w)-1)]
		}
		switch option {
		case "-c":
			t.setting(c, setting)
		case "--config-env":
			key, name, _ := strings.Cut(setting, "=")
			t.set(c, key, "$"+name)
		}
	}
	if rest, ok := c.sub("git", "config"); ok {
		words := writtenConfig(rest)
		for i := 0; i+1 < len(words); i++ {
			for _, key := range t.values(words[i]) {
				t.set(c, key, words[i+1])
			}
		}
	}
}

var (
	// configNoWrite are the words that make a git config no write of a value.
	configNoWrite = []string{"get", "unset", "rename-section", "remove-section", "--get", "--get-all", "--get-regexp", "--get-urlmatch",
		"--get-color", "--get-colorbool", "--unset", "--unset-all", "--rename-section", "--remove-section"}
	// configValued are its options with a value behind them, configFlags those
	// without one that may stand before a read.
	configValued = []string{"-f", "--file", "--blob", "--type", "--default", "--comment", "--value", "--url"}
	configFlags  = []string{"--global", "--local", "--system", "--worktree", "-z", "--null", "--show-origin", "--show-scope",
		"--name-only", "--includes", "--no-includes", "--bool", "--int", "--path", "--all"}
)

// writtenConfig are the words of a git config that writes, without its options:
// the key and the value stand side by side. A read has none. Git takes an
// option cut short, so one not known here may have a value behind it: then
// every other word counts, and nothing makes the call a read.
func writtenConfig(args []string) (words []string) {
	for i := 0; i < len(args); i++ {
		w := args[i]
		option := strings.HasPrefix(w, "-")
		switch {
		case w == "--":
			return append(words, args[i+1:]...)
		case (i == 0 || option) && slices.Contains(configNoWrite, w):
			return nil
		case slices.Contains(configValued, w):
			i++
		case !option:
			words = append(words, w)
		case !strings.Contains(w, "=") && !slices.Contains(configFlags, w):
			return slices.DeleteFunc(slices.Clone(args), func(w string) bool { return strings.HasPrefix(w, "-") })
		}
	}
	return words
}

// gitVariables takes in the settings and programs git finds in the call's
// variables.
func (t *recast) gitVariables() {
	for _, name := range gitProgramVars {
		for _, v := range t.vars.values[name] {
			t.set(shellCmd{}, "core.pager", v)
		}
	}
	for _, v := range t.vars.values["GIT_CONFIG_PARAMETERS"] {
		words, _ := shellread.SplitWords(v) // git refuses one it cannot split
		for _, w := range words {
			t.setting(shellCmd{}, w)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(t.vars.values)) {
		n, ok := strings.CutPrefix(name, "GIT_CONFIG_VALUE_")
		if !ok {
			continue
		}
		keys := t.vars.values["GIT_CONFIG_KEY_"+n]
		if len(keys) == 0 {
			keys = []string{"$"} // set out of sight
		}
		for _, key := range keys {
			for _, v := range t.vars.values[name] {
				t.set(shellCmd{}, key, v)
			}
		}
	}
}

// setting takes in one key=value word.
func (t *recast) setting(c shellCmd, word string) {
	for _, s := range t.values(word) {
		key, value, ok := strings.Cut(s, "=")
		t.unseen = t.unseen || !ok && strings.ContainsAny(key, "$`") || s == overBudget
		t.set(c, key, value)
	}
}

// set takes in a git setting when git runs its value. An alias waits for the
// command that uses it.
func (t *recast) set(c shellCmd, key, value string) {
	if !gitRuns(key) {
		return
	}
	section, name, _ := strings.Cut(strings.ToLower(key), ".")
	for _, v := range t.values(value) {
		if section != "alias" {
			t.add(c, v, "")
			continue
		}
		t.unseen = t.unseen || strings.HasPrefix(v, "$") || v == overBudget
		if strings.ContainsAny(name, "$`") {
			name = "$"
		}
		if !slices.ContainsFunc(t.git[name], func(s gitSetting) bool { return s.value == v }) {
			// One without a ! in front is a command of git's, which other rows read.
			t.git[name] = append(t.git[name], gitSetting{value: v, from: c, used: !strings.HasPrefix(v, "!")})
		}
	}
}

// useGitAlias takes in the alias git command c runs, with its arguments. One
// with ! in front is a program.
func (t *recast) useGitAlias(c shellCmd) {
	sub, elsewhere := gitGlobals(c.w)
	if sub >= len(c.w) || len(t.git) == 0 {
		return
	}
	c.elsewhere = c.elsewhere || elsewhere
	args := quoted(c.w[sub+1:])
	names := []string{strings.ToLower(c.w[sub]), "$"}
	for _, name := range names {
		for i := range t.git[name] {
			if t.over {
				return
			}
			s := &t.git[name][i]
			s.used = true
			if first, _, _ := strings.Cut(s.value, " "); strings.HasPrefix(s.value, "!") {
				t.add(c, s.value, args)
			} else if first != name { // git leaves its own commands alone
				t.again("git "+s.value+" "+args, c.elsewhere)
			}
		}
	}
}

// found marks the commands find runs to read again.
func (t *recast) found(c shellCmd) {
	away := t.away(c)
	inside := sync.OnceValue(func() bool { return t.searchesInside(c) })
	for i := 1; i < len(c.w); i++ {
		if !slices.Contains([]string{"-exec", "-execdir", "-ok", "-okdir"}, c.w[i]) {
			continue
		}
		moved := away || strings.HasSuffix(c.w[i], "dir") && !inside()
		words := c.w[i+1:]
		if end := slices.IndexFunc(words, func(w string) bool { return w == ";" || w == "+" }); end >= 0 {
			words = words[:end]
		}
		i += len(words)
		if text := quoted(words); t.again(text, moved) && moved {
			t.search(text, true)
		}
	}
}

// searchesInside reports a find whose folders are all in sight and inside:
// -execdir runs its program in them. Without one it is the current folder.
func (t *recast) searchesInside(c shellCmd) bool {
	inside := func(p string) bool {
		if strings.ContainsAny(p, "$`~{") {
			return false
		}
		if !path.IsAbs(p) {
			p = path.Join(c.cwdOr(t.r.Cwd), p)
		}
		return t.r.inside(p, false)
	}
	named := false
	for _, w := range c.w[1:] {
		if findOption.MatchString(w) {
			continue
		}
		if strings.HasPrefix(w, "-") {
			if strings.ContainsAny(w, "/.$~`{") { // -f with its folder in one word
				return false
			}
			break
		}
		if !inside(w) {
			return false
		}
		named = true
	}
	return named || inside(".")
}
