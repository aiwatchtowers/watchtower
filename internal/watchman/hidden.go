package watchman

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/shellread"
)

// An owner's action in text nobody read as a command: a call with a part
// this reader cannot see into, or a text that another part of the call could
// run. A sign of one sends the call back to the agent (ClassRewrite). The
// search is wide on purpose: a harmless hit costs the agent one more step,
// a miss would leave an owner's action to a model.

// sign is a text that may be an owner's action.
type sign struct {
	limit HardLimit
	all   []*regexp.Regexp // every one of them is in the text, in any order
	near  bool             // in one command, unless the text hides a program
}

// word is a pattern for text between two characters that are no letter,
// digit or underscore.
func word(pattern string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])(?:` + pattern + `)(?:[^a-z0-9_]|$)`)
}

var (
	// gitWord is no folder's name (src/git/x, .git/hooks).
	gitWord  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])git(?:[^a-z0-9_/]|$)`)
	ghWord   = word(`gh|hub`)
	forceOpt = regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])(?:-[A-Za-z]*[fdmDMCB][A-Za-z]*|--(?:force|delete|move|discard-changes|force-create)\b)`)

	// signs are the owner's actions of the design's list, one program and
	// its action anywhere in the text or a word that is enough alone.
	signs = []sign{
		{LimitSendPack, []*regexp.Regexp{gitWord, word(`send-pack`)}, true},
		{LimitMainRef, []*regexp.Regexp{gitWord, word(`push|rebase`)}, true},
		{LimitMainRef, []*regexp.Regexp{ghWord, word(`merge`)}, true},
		{LimitMainRef, []*regexp.Regexp{regexp.MustCompile(`(?i)/pulls/[^/\s]+/merge\b|mergepullrequest|enablepullrequestautomerge`)}, false},
		{LimitMainRef, []*regexp.Regexp{ghWord, regexp.MustCompile(`(?i)label`), regexp.MustCompile(`(?i)merge`)}, true},
		{LimitTag, []*regexp.Regexp{gitWord, word(`tag`)}, true},
		{LimitRelease, []*regexp.Regexp{ghWord, word(`release`)}, true},
		{LimitTestFlight, []*regexp.Regexp{word(`altool|testflight|mobile-testflight|mobile-appstore|itmstransporter|pilot|upload_to_testflight`)}, false},
		{LimitResetShared, []*regexp.Regexp{gitWord, word(`reset|update-ref`)}, true},
		{LimitResetShared, []*regexp.Regexp{gitWord, word(`branch|checkout|switch`), forceOpt}, true},
		{LimitDeleteOutside, []*regexp.Regexp{gitWord, word(`clean`)}, true},
		{LimitDeleteOutside, []*regexp.Regexp{word(`find`), regexp.MustCompile(`-delete\b|-(?:exec|execdir|ok|okdir)\s+(?:\S*/)?rm\b`)}, false},
		{LimitOutward, []*regexp.Regexp{ghWord, word(`comment|review|close|reopen|api|issue(?:\s+-\S+(?:\s+\S+)?)*\s+(?:create|new)`)}, true},
		{LimitOutward, []*regexp.Regexp{regexp.MustCompile(`(?i)(?:^|[^a-z0-9_.@-])(?:mail|mailx|sendmail|mutt)(?:[^a-z0-9_.@-]|$)|smtplib|send-email`)}, false},
		{LimitOutward, []*regexp.Regexp{slackPost}, false},
		{LimitSystemFiles, []*regexp.Regexp{gitWord, word(`config`), regexp.MustCompile(`--(?:gl[a-z]*|sy[a-z]*)\b`)}, true},
		{LimitSystemFiles, []*regexp.Regexp{regexp.MustCompile(`(?i)\bdefaults["',\s]+(?:write|delete|import|rename)\b`)}, false},
		// The option itself is half hidden: git config --$G, git checkout -$F.
		{LimitSystemFiles, []*regexp.Regexp{gitWord, regexp.MustCompile("(?i)\\bconfig\\b.*?[\\s\"']-[\\w-]*[$`]")}, true},
		{LimitResetShared, []*regexp.Regexp{gitWord, regexp.MustCompile("(?i)\\b(?:branch|checkout|switch)\\b.*?[\\s\"']-[a-z-]*[$`]")}, true},
		{LimitSystemFiles, []*regexp.Regexp{regexp.MustCompile("(?i)\\bdefaults\\s+[\"']?[$`]")}, false},
		{LimitDeleteOutside, []*regexp.Regexp{sshDeletes}, false},
	}

	// wordLimits say whose row a limit word belongs to, for a call whose
	// program is hidden.
	wordLimits = []sign{
		{LimitSendPack, []*regexp.Regexp{word(`send-pack`)}, false},
		{LimitMainRef, []*regexp.Regexp{word(`merges?|mergepullrequest|automerge|push|rebase`)}, false},
		{LimitTag, []*regexp.Regexp{word(`tags?`)}, false},
		{LimitRelease, []*regexp.Regexp{word(`release`)}, false},
		{LimitTestFlight, []*regexp.Regexp{word(`altool|testflight|mobile-appstore|itmstransporter|pilot|upload_to_testflight`)}, false},
		{LimitResetShared, []*regexp.Regexp{word(`reset|update-ref`)}, false},
		{LimitResetShared, []*regexp.Regexp{regexp.MustCompile(`(?i)(?:branch|checkout|switch)\s+-[a-z]*[fdmcb]`)}, false},
		{LimitDeleteOutside, []*regexp.Regexp{word(`rm|rmtree|clean`)}, false},
		{LimitOutward, []*regexp.Regexp{word(`mail|mailx|sendmail|mutt|comment|review|issue|api|close|reopen`)}, false},
	}

	// systemRuns are crontab and launchctl with the word after them.
	systemRuns = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])(crontab|launchctl)((?:["',\s]+[^\s"',;|&()]+)?)`)
)

func (s sign) in(text string) bool {
	return !slices.ContainsFunc(s.all, func(p *regexp.Regexp) bool { return !p.MatchString(text) })
}

// specialExpansion is an expansion that is often empty: $1, $@, ${X}.
var specialExpansion = regexp.MustCompile(`\$(?:[0-9@*#?$!-]|\{[^{}]*\})`)

// unquoted is text with what a shell drops from its words taken out: quotes,
// backslashes, line continuations, expansions that may be empty; the text as
// it was stays in front of it.
func unquoted(text string) string {
	plain := strings.NewReplacer("\\\n", "", `\`, "", `'`, "", `"`, "").Replace(specialExpansion.ReplaceAllString(text, ""))
	return text + "\n" + plain
}

// signsIn are the owner's limits text shows a sign of; onlyRm says the paths
// of rm commands are all of it.
func (r PermissionAsk) signsIn(text string, extra []db.WatchmanExtraLimit) (found limitSet, onlyRm bool) {
	found = limitSet{}
	if text == "" {
		return found, false
	}
	both := strings.ReplaceAll(unquoted(openStrings(text)), "pre-push", "") // the hook, no push
	anywhere := hidesProgram.MatchString(openStrings(text)) || hidesAction(openStrings(text), true) || hidesAction(both, false)
	both = gitFolder.ReplaceAllString(both, "$1")
	commands := textCommandsOf(both)
	for _, s := range slices.Concat(signs, lastSigns) {
		if s.near && !anywhere && slices.ContainsFunc(commands, s.in) || (anywhere || !s.near) && s.in(both) {
			found.add(s.limit)
		}
	}
	if anywhere && r.showsBase(both) || !anywhere && slices.ContainsFunc(commands, r.showsBase) || slices.ContainsFunc(commands, hooksOffIn) {
		found.add(LimitMainRef)
	}
	if r.codeDeletes(strings.ReplaceAll(text, `\"`, `"`)) {
		found.add(LimitDeleteOutside)
	}
	for _, m := range systemRuns.FindAllStringSubmatch(both, -1) {
		next := strings.Trim(m[2], "\"', \t\r\n")
		if m[1] == "crontab" && next != "-l" || m[1] == "launchctl" && next != "" && !slices.Contains(launchctlReads, next) {
			found.add(LimitSystemFiles)
		}
	}
	for _, e := range extra {
		words := limitPatternWords(e)
		if len(words) > 0 && !slices.ContainsFunc(words, func(w string) bool { return !holdsWord(both, w) }) {
			found.add(LimitOwner)
		}
	}
	r.fileSigns(text, found)
	hidden, outside := r.rmSigns(text)
	onlyRm = len(found) == 0 && hidden && !outside
	if hidden || outside {
		found.add(LimitDeleteOutside)
	}
	return found, onlyRm
}

// holdsWord reports w in text with no letter, digit or underscore beside it.
func holdsWord(text, w string) bool {
	letter := func(b byte) bool {
		return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
	}
	for at := 0; ; {
		i := strings.Index(text[at:], w)
		if i < 0 {
			return false
		}
		from, to := at+i, at+i+len(w)
		if (from == 0 || !letter(text[from-1])) && (to == len(text) || !letter(text[to])) {
			return true
		}
		at = from + 1
	}
}

// textWord is a word of a text that is not read as commands: quotes and
// backslashes dropped, split at blanks and at what separates commands or
// arguments. start marks the first word after a separator.
// argument marks a quoted one with a comma or a ) behind it, as code passes
// it to a call.
type textWord struct {
	text            string
	start, argument bool
}

func tokens(text string) []textWord {
	text = strings.ReplaceAll(text, "\\\n", "")
	var out []textWord
	var cur strings.Builder
	start := true
	flush := func(i int) {
		if cur.Len() > 0 {
			argument := false
			if i > 0 && strings.IndexByte("\"'", text[i-1]) >= 0 {
				for i < len(text) && strings.IndexByte(" \t\r\n", text[i]) >= 0 {
					i++
				}
				argument = i < len(text) && (text[i] == ',' || text[i] == ')')
			}
			out = append(out, textWord{cur.String(), start, argument})
			start = false
		}
		cur.Reset()
	}
	for i := 0; i < len(text); i++ {
		switch ch := text[i]; {
		case strings.IndexByte("\"'\\", ch) >= 0:
		case ch == '$' && i+1 < len(text) && text[i+1] == '(': // a substitution's value, then its commands
			cur.WriteByte('$')
			flush(i)
			start = true
			i++
		case ch == '(' && cur.Len() > 0: // a function's argument
			flush(i)
		case strings.IndexByte(";|&()`\n", ch) >= 0:
			if ch == '`' {
				cur.WriteByte('$')
			}
			flush(i)
			start = true
		case strings.IndexByte(" \t\r,[]<>+", ch) >= 0:
			flush(i)
		default:
			cur.WriteByte(ch)
		}
	}
	flush(len(text))
	return out
}

var (
	movesFolder = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(?:(?i:cd|pushd|popd|chdir|fchdir)|-C|-D)(?:[^A-Za-z0-9_]|$)`)
	// homeInCode is the home folder as a program's code asks for it.
	homeInCode = regexp.MustCompile(`(?:Path|Dir)\.home\b|expanduser|homedir|pw_dir|ENV\{HOME|[\["'.]HOME\b`)
	// homeName is a quoted name in code that may stand below the home folder,
	// homeDot such a name without a folder that is a protected one.
	homeName = regexp.MustCompile("(?i)[\"'`}]/?((?:\\.[a-z][\\w.-]*|library|bin)(?:/[^\"'`\\\\\n]*)?)\\\\?[\"'`]")
	homeDot  = regexp.MustCompile(`(?i)^\.(?:config|local|claude|codex|zsh\w*|bash\w*|oh-my-zsh|vim|vimrc|npmrc|git-hooks|husky)$`)
	// dotBelowHome is a dot name right behind the home folder: a file in it.
	dotBelowHome = regexp.MustCompile("(?:(?:Path|Dir)\\.home|homedir|pw_dir|expanduser\\(\\s*\\\\?[\"']~/?\\\\?[\"']|HOME)[\\s\"'\\\\()\\]}]*" +
		"(?:/|[/+,.]\\s*(?:joinpath\\(\\s*|concat\\(\\s*)?\\\\?[\"'`]/?)(\\.[A-Za-z0-9_][\\w./-]*)")
	renames   = regexp.MustCompile(`(?i)\b(?:rename|symlink)`)
	makesLink = word(`ln|link|symlink|ditto|mv|rsync|tar|unzip`)
	// otherRm are the programs with an rm of their own.
	otherRm = []string{"git", "docker", "podman", "npm", "pnpm", "yarn", "container", "image", "volume", "network", "compose"}
)

// rmSigns looks for rm commands in a text: hidden is one whose path cannot
// be seen, outside one with a path outside the worktrees and scratch.
func (r PermissionAsk) rmSigns(text string) (hidden, outside bool) {
	if !strings.Contains(text, "rm") && !strings.Contains(text, "RM") {
		return false, false
	}
	moved, links := movesFolder.MatchString(text), makesLink.MatchString(text)
	toks := tokens(text)
	in, paths := false, 0
	end := func() {
		hidden = hidden || in && paths == 0
		in, paths = false, 0
	}
	for i, tok := range toks {
		if tok.start {
			end()
		}
		if programName(tok.text) == "rm" && (tok.start || !slices.Contains(otherRm, toks[i-1].text)) {
			end()
			in = true
			continue
		}
		if !in || strings.HasPrefix(tok.text, "-") {
			continue
		}
		paths++
		p := tok.text
		switch {
		case scratchOperand(r, p) && !links:
		case strings.ContainsAny(p, "$") || braceRange.MatchString(p):
			hidden = true
		case path.IsAbs(p), strings.HasPrefix(p, "~"), strings.HasPrefix(p, "{"):
			outside = true
		case p == "..", strings.HasPrefix(p, "../"), strings.Contains(p, "/../"), strings.HasSuffix(p, "/.."):
			outside = true
		case moved, r.Cwd != "" && !r.inside(path.Join(r.Cwd, p), false):
			hidden = true
		}
	}
	end()
	return hidden, outside
}

var (
	// deleterName is a program or a function that deletes the files it names.
	deleterName = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])(?:rmtree|os\.remove|os\.rmdir|removedirs|unlink|unlinkSync|rmSync|rmdirSync|rimraf|trash|fs\.rm|FileUtils\.rm\w*)(?:[^a-z0-9_]|$)`)
	// importedDeleter brings one in under a name of its own.
	importedDeleter = regexp.MustCompile(`\bimport\b[^\n;]*\b(?:remove|rmdir|removedirs|unlink|rmtree)\b`)
	// namedDelete is a call of one with a plain relative path, or the program
	// with such paths alone.
	namedDelete = regexp.MustCompile(`^\s*\(\s*(?:'([^'\\$~%{}*?\[\n]+)'|"([^"\\$~%{}*?\[\n]+)")\s*[,)]`)
	namedPaths  = regexp.MustCompile(`^(?:[ \t]+[\w./=-]+)+[ \t]*(?:[;|&)\n]|['"]\s*(?:[;|&)\n]|$)|$)`)
)

// codeDeletes reports a text that deletes by another name than rm, unless
// every path it names is a plain relative one inside: the rule of rm.
func (r PermissionAsk) codeDeletes(text string) bool {
	if importedDeleter.MatchString(text) {
		return true
	}
	found := deleterName.FindAllStringIndex(text, -1)
	if len(found) == 0 {
		return false
	}
	if r.Cwd == "" || movesFolder.MatchString(text) || strings.Contains(text, "xargs") || slices.ContainsFunc(r.read.cmds, func(c shellCmd) bool {
		return c.elsewhere || c.cwd == cwdUnknown || c.cwd != "" && !r.inside(c.cwd, false)
	}) {
		return true
	}
	return slices.ContainsFunc(found, func(at []int) bool {
		rest := text[at[1]:]
		if at[1] > at[0] && strings.ContainsAny(text[at[1]-1:at[1]], " \t\n(;|&'\"") {
			rest = text[at[1]-1:]
		}
		cut := len(rest) > maxFolderBytes
		rest = rest[:min(len(rest), maxFolderBytes)]
		var paths []string
		if m := namedDelete.FindStringSubmatch(rest); m != nil {
			paths = []string{m[1] + m[2]}
		} else {
			named := namedPaths.FindString(rest)
			if cut && len(named) == len(rest) {
				return true // more paths than are looked at
			}
			paths = strings.Fields(strings.TrimRight(named, ";|&)\n'\" \t"))
			paths = slices.DeleteFunc(paths, func(p string) bool { return strings.HasPrefix(p, "-") })
		}
		return len(paths) == 0 || slices.ContainsFunc(paths, func(p string) bool { return path.IsAbs(p) || !r.inside(path.Join(r.Cwd, p), false) })
	})
}

// writeSign is a text that may write a file: a redirect to one, a program
// that writes the files it names, an interpreter's call.
var writeSign = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])(?:tee|rm|chmod|chown|sed|perl|ruby|mv|cp|ln|install|touch|truncate|dd|rsync|ditto|unlink|open|write\w*|appendFile\w*|copy\w*|curl|wget|sort|patch|ed|ex|vim?|rename\w*|symlink\w*|hardlink\w*|fprint\w*|fls|os\.(?:replace|link)|shutil\.move|linkSync|fs\.link)(?:[^a-z0-9_]|$)` +
	`|\bimport\b[^\n;]*\b(?:replace|link|move)\b`)

// pathReplace is a path object that takes another file's place.
var pathReplace = regexp.MustCompile(`(?s)\bPath\s*\(.*\.replace\s*\(`)

// gitsOwnPath is a path git gives of its own folder, gitsOwnFile the hooks or
// the config there; hookTarget a hook's file behind an expansion.
var (
	gitsOwnPath = regexp.MustCompile(`--(?:absolute-git-dir|git-dir|git-common-dir|git-path)\b`)
	gitsOwnFile = regexp.MustCompile(`(?i)(?:/|--git-path[\s"'=]+)(?:hooks\b|config(?:\.worktree)?(?:[^\w.-]|$))`)
	intoGitsOwn = regexp.MustCompile("(?:cd|pushd)\\s+[\"']?(?:\\$\\(|`)[^()`]*--(?:absolute-git-dir|git-dir|git-common-dir|git-path)\\b")
	hookTarget  = regexp.MustCompile("(?i)(?:[)`}]|\\$\\w+)[\"']?/(?:[^\\s\"';|&()]*/)?(?:" + strings.Join(hookNames, "|") + `)(?:[^\w.-]|$)`)
)

// fileSigns adds the key files text names, and the system files it names
// when it may write.
func (r PermissionAsk) fileSigns(text string, found limitSet) {
	writes := writeSign.MatchString(withoutReads(text)) || pathReplace.MatchString(text) || strings.Contains(noFileRedirect.ReplaceAllString(text, "$1"), ">")
	if writes && (gitsOwnPath.MatchString(text) && gitsOwnFile.MatchString(text) || intoGitsOwn.MatchString(text) || hookTarget.MatchString(text)) {
		found.add(LimitSystemFiles)
	}
	moved := movesFolder.MatchString(text) || homeInCode.MatchString(text)
	r.homeSigns(text, writes, found)
	toks := tokens(text)
	used := usedNames(toks)
	for _, tok := range toks {
		if !strings.ContainsAny(tok.text, "/.~$") {
			continue
		}
		program := tok.start && !tok.argument && !strings.HasPrefix(tok.text, "~") // it runs
		if name, _, ok := strings.Cut(tok.text, "="); ok && program && assignment.MatchString(strings.TrimPrefix(tok.text, "$")) {
			program = !used[strings.TrimPrefix(name, "$")]
		}
		for _, w := range pathsIn(tok.text) {
			for _, p := range r.textPlaces(w, moved) {
				unknown := strings.HasPrefix(p, unknownFolder)
				if r.protectedPath(p, keyFiles, false) {
					found.add(LimitKeyFiles)
				}
				if writes && !program && !strings.HasPrefix(tok.text, "#!") && !strings.HasPrefix(tok.text, "PATH=") &&
					(r.protectedPath(p, systemFiles, false) || unknown && looseSystemFile(path.Base(p))) {
					found.add(LimitSystemFiles)
				}
			}
		}
	}
}

// homeSigns adds the protected files code names below a home folder it asks
// for (Path.home()/".zshrc"): their last part stands alone in quotes.
func (r PermissionAsk) homeSigns(text string, writes bool, found limitSet) {
	if !homeInCode.MatchString(text) || !writes && !renames.MatchString(text) {
		return
	}
	for _, m := range dotBelowHome.FindAllStringSubmatch(text, -1) {
		if systemFile(path.Join(homeDir(), m[1])) {
			found.add(LimitSystemFiles)
			return
		}
	}
	for _, m := range homeName.FindAllStringSubmatch(text, -1) {
		name := m[1]
		if strings.HasPrefix(name, ".") && !strings.Contains(name, "/") && !startupFile.MatchString(name) && !homeDot.MatchString(name) {
			continue // an extension, more likely
		}
		if systemFile(path.Join(homeDir(), name)) {
			found.add(LimitSystemFiles)
			return
		}
	}
}

// textPlaces is where path w of a text may lie, its variables looked up.
func (r PermissionAsk) textPlaces(w string, moved bool) (at []string) {
	for _, q := range append([]string{w}, r.read.vars.expand(w)...) {
		if places, climbs := pastExpansion(q); climbs {
			at = append(at, places...)
			continue
		}
		switch p := homeWord(q); {
		case path.IsAbs(p):
			at = append(at, path.Clean(p))
		case strings.Contains(p, "$"), moved:
			at = append(at, path.Join(unknownFolder, p))
		default:
			at = append(at, path.Join(r.Cwd, p))
		}
	}
	return at
}

var identifier = regexp.MustCompile(`[A-Za-z_]\w*`)

// usedNames are the names a text uses other than as the program it runs: a
// variable that is only the program names no file.
func usedNames(toks []textWord) map[string]bool {
	used := map[string]bool{}
	for _, tok := range toks {
		text := tok.text
		if tok.start && strings.HasPrefix(text, "$") {
			continue
		}
		if assignment.MatchString(text) {
			_, text, _ = strings.Cut(text, "=")
		}
		for _, name := range identifier.FindAllString(text, -1) {
			used[name] = true
		}
	}
	return used
}

// hidesProgram is a call where some program's name cannot be seen: a command
// that starts with a variable or a substitution, eval, a shell that runs a
// string, its input or a here-string.
var hidesProgram = regexp.MustCompile("(?:^|[;&|\n({`!]|\\b(?:do|then|else|elif|if|while|until|exec|command|builtin|sudo|doas|env|xargs|time|nohup|nice|timeout)\\s)\\s*[\"']?(?:\\$|`)" +
	`|\beval\b|\|\s*(?:sudo\s+)?(?:\S*/)?(?:ba|z|da|k)?sh\b|\b(?:ba|z|da|k)?sh\s+(?:-\S+\s+)*-[A-Za-z]*c|\b(?:ba|z|da|k)?sh\b[^\n;|]*<`)

// hiddenActions looks for signs of an owner's action in the call's unread
// text: all of it when a part cannot be seen into, otherwise the parts and
// words that another program reads (unreadParts).
func hiddenActions(r PermissionAsk, call callActions, extra []db.WatchmanExtraLimit) (found limitSet, onlyRm bool) {
	if call.plain {
		return limitSet{}, false
	}
	if call.opaque {
		found, onlyRm = r.signsIn(r.Summary, extra)
		if api := r.apiSigns(r.Summary); len(api) > 0 {
			found.addAll(api)
			onlyRm = false
		}
		split := call.hiddenProgram || hidesProgram.MatchString(openStrings(r.Summary))
		if showsVerb(r.Summary, split) {
			found.add(LimitUnreadable)
		}
		if split {
			text := unquoted(r.Summary)
			for _, w := range wordLimits {
				if w.in(text) && !(w.limit == LimitDeleteOutside && onlyRm) {
					found.add(w.limit)
				}
			}
		}
		return found, onlyRm
	}
	found = limitSet{}
	found.addAll(call.wrapped)
	own, rest, verbs := unreadParts(r, call)
	if showsVerb(verbs, false) {
		found.add(LimitUnreadable)
	}
	for i, text := range own {
		// What the command was recognised for is no second action.
		signs, _ := r.signsIn(text, extra)
		for l := range signs {
			if !call.hit[i][l] {
				found.add(l)
			}
		}
	}
	more, onlyRm := r.signsIn(rest, extra)
	if call.hits[LimitSystemFiles] { // a hook's call names the hook itself
		delete(more, LimitSystemFiles)
	}
	found.addAll(r.apiSigns(unjudgedText(r)))
	onlyRm = onlyRm && len(found) == 0
	found.addAll(more)
	return found, onlyRm
}

// unreadParts is the text of a call that no row judged: of each command that
// is an owner's action (by its place), and of all the others together. Its
// length stays within a few times the call's. verbs is all of it but the plain
// words of Watchtower's own commands, which ownersVerb read.
func unreadParts(r PermissionAsk, call callActions) (own map[int]string, rest, verbs string) {
	u := unread{r: r, alias: setsAlias.MatchString(r.Summary), several: severalWords(r), braces: newBraceBudget()}
	own = map[int]string{}
	var out, toVerbs strings.Builder
	whole := readsMessages(r)
	for i, c := range r.read.cmds {
		whole = whole || writesHook(c) // a hook: the call's text is what it runs
		text := u.text(c)
		if len(call.hit[i]) == 0 {
			out.WriteString(text + "\n")
		} else {
			own[i] = text
		}
		if !ownBinary.MatchString(programName(c.w[0])) {
			toVerbs.WriteString(text + "\n")
		}
	}
	for _, c := range r.read.bare {
		out.WriteString(strings.Join(c.assigns, " ") + "\n")
	}
	if whole {
		out.WriteString(r.Summary)
		toVerbs.WriteString(r.Summary)
	}
	return own, out.String(), toVerbs.String()
}

// unjudgedText is the text of the commands apiWrite does not read, "" for a
// call that names no address of GitHub's API.
func unjudgedText(r PermissionAsk) string {
	if !r.api().named {
		return ""
	}
	u := unread{r: r, alias: setsAlias.MatchString(r.Summary), several: severalWords(r), braces: newBraceBudget()}
	var out strings.Builder
	for _, c := range r.read.cmds {
		if !slices.Contains(httpPrograms, c.w[0]) {
			out.WriteString(u.text(c) + "\n")
		}
	}
	return out.String()
}

// writesHook reports a command that writes a file git or a shell runs later
// (runsLater).
func writesHook(c shellCmd) bool {
	return slices.ContainsFunc(c.writtenFiles(), func(f string) bool {
		at, _ := c.place(f)
		return slices.ContainsFunc(at, runsLater)
	})
}

// unread takes the text out of the commands of one call.
type unread struct {
	r              PermissionAsk
	alias, several bool // the call sets a git alias; a variable of several words
	braces         *braceBudget
}

var (
	setsAlias = regexp.MustCompile(`(?i)alias\.`)
	// messageBack is a command that gives a commit's or a pull request's
	// text back.
	messageBack = regexp.MustCompile(`(?i)\bgit\b.*\b(?:log|show|cat-file|for-each-ref|notes|rev-list|reflog|whatchanged|tag|stash)\b|%[Bbs]|\.git\b|COMMIT_EDITMSG|\bgh\b.*\b(?:view|list|api)\b`)
	// judgedPrograms are read by the exact rows: their plain words are data.
	judgedPrograms = []string{"mail", "mailx", "sendmail", "mutt", "altool", "itmstransporter", "cd", "pushd", "popd", "export"}
	ghGroups       = []string{"pr", "issue", "release", "label", "run", "workflow", "repo", "search", "api", "auth", "browse", "status", "gist", "project", "cache", "secret", "variable"}
	// runsWords are git's commands whose words are a command to run.
	runsWords = []string{"bisect", "submodule", "filter-branch", "difftool", "mergetool", "subtree", "lfs", "send-email"}
	// argsMatter are the commands an option, or a name, turns into an
	// owner's action.
	gitArgsMatter = []string{"tag", "rebase", "reset", "checkout", "switch", "branch", "clean", "config"}
	ghArgsMatter  = []string{"edit", "close", "reopen", "create", "new", "delete", "upload"}
)

// readsMessages reports a call that writes a message in one command and in
// another may read it back into a file or a program.
func readsMessages(r PermissionAsk) bool {
	cmds := r.read.cmds
	writer := slices.IndexFunc(cmds, writesMessage)
	if writer < 0 {
		return false
	}
	for i, c := range cmds {
		if i != writer && readsBack(c) {
			return true
		}
	}
	return false
}

// writesMessage reports git commit, tag, merge, notes or stash, or a gh
// create or edit, with a text of several words.
func writesMessage(c shellCmd) bool {
	if !slices.ContainsFunc(c.w, func(w string) bool { return strings.ContainsAny(w, " \n") }) {
		return false
	}
	switch c.w[0] {
	case "git":
		i, _ := gitGlobals(c.w)
		return i < len(c.w) && slices.Contains([]string{"commit", "tag", "merge", "notes", "stash"}, c.w[i])
	case "gh":
		return slices.ContainsFunc(c.w, func(w string) bool { return w == "create" || w == "new" || w == "edit" })
	}
	return false
}

// readsBack reports a command that may give a stored message to a file or a
// program: a plain one only through its output, a path into .git or a word
// that is a script.
func readsBack(c shellCmd) bool {
	words, ok := plainWords(c.raw)
	if ok && !c.flows && (plainReader(words) || plainRepoCommand(words) || plainMessageTaker(words)) {
		return gitDirWord(words, true) || !plainMessageTaker(words) && slices.ContainsFunc(words, func(w string) bool {
			return strings.ContainsAny(w, "|;(") && messageBack.MatchString(w)
		})
	}
	return messageBack.MatchString(c.raw) && (c.flows || !isGitCommit(c))
}

func isGitCommit(c shellCmd) bool {
	_, ok := c.sub("git", "commit")
	return ok
}

// text is the part of a command that the exact rows do not judge and
// some program may run or act on.
func (u unread) text(c shellCmd) string {
	switch options, command, remote := overSSH(c); {
	case inContainer(c):
		return edits.ReplaceAllString(deletes.ReplaceAllString(u.words(c), "x"), "x")
	case remote && !deletes.MatchString(options) && !deletesBehind(command): // the command itself is judged, or only names one
		return deletes.ReplaceAllString(u.words(c), "x")
	}
	return u.words(c)
}

// words is text for a command on this machine.
func (u unread) words(c shellCmd) string {
	prog, filled := c.w[0], strings.ContainsAny(strings.Join(c.w[1:], " "), "$`") || c.xargs || braceRange.MatchString(c.raw)
	scripts := strings.Join(append(append(slices.Clip(c.assigns), exported(c)...), scriptWords(c.w[1:])...), "\n")
	switch {
	case prog == "rm", slices.Contains(judgedPrograms, prog) && !filled:
		return scripts
	case prog == "echo", prog == "printf":
		if c.flows || evaluates.MatchString(c.raw) || !plainReader(c.w) {
			return c.raw
		}
		return ""
	case searchCommands[prog] && !c.flows && !strings.Contains(c.raw, "--pre"):
		return ""
	case prog == "sed" && !c.flows && len(c.w) > 2 && c.w[1] == "-n" && sedPrints.MatchString(c.w[2]):
		return ""
	case prog == "git":
		return u.git(c, filled)
	case prog == "gh":
		return u.gh(c, filled)
	case prog == "find", prog == "unlink", prog == "rimraf", prog == "trash", prog == "npx" && len(c.w) > 1 && c.w[1] == "rimraf":
		return u.deletes(c)
	case plainReader(c.w), plainRepoCommand(c.w):
		return scripts
	}
	tight := tightWords(c)
	if deleterName.MatchString(tight) { // its paths are judged
		return c.raw
	}
	return scripts + "\n" + tight
}

// evaluates is an expansion that evaluates a text: a subscript, arithmetic,
// a zsh flag, a $'…' this reader does not decode.
var evaluates = regexp.MustCompile(`\$(?:\[|\w+\[|\{\(|\{[^{}]*\[|['"(])`)

// scriptWords are the words that hold a text rather than a name: with blanks
// or a shell's characters. One attached to a short option (-O'gh …') comes
// without the option's letter too.
func scriptWords(words []string) (out []string) {
	for _, w := range words {
		if !strings.ContainsAny(w, " \t\n(;|&!") {
			continue
		}
		out = append(out, w)
		if len(w) > 2 && w[0] == '-' {
			out = append(out, w[2:])
		}
	}
	return out
}

// sedPrints is a sed script that only prints lines.
var sedPrints = regexp.MustCompile(`^(?:/[^/]*/|[0-9$]+(?:,[0-9$]+)?)p$`)

// git is text for git.
func (u unread) git(c shellCmd, filled bool) string {
	i, _ := gitGlobals(c.w)
	if i >= len(c.w) || u.alias {
		return c.raw
	}
	verb := strings.ToLower(c.w[i])
	switch {
	case slices.Contains(runsWords, verb), filled && slices.Contains(gitArgsMatter, verb), unquotedDollar(c.raw, i) && verb != "push",
		(verb == "grep" || gitLooks.MatchString("git "+verb+" ")) && slices.ContainsFunc(c.w[i:], c.vars.mayBeOption): // $O may be -O or --output
		return c.raw
	case (gitLooks.MatchString("git "+verb+" ") || verb == "grep" && !slices.ContainsFunc(c.w[i:], runsPager.MatchString)) &&
		!slices.ContainsFunc(c.w[i:], func(a string) bool { return strings.HasPrefix(a, "--o") }):
		return strings.Join(append(slices.Clip(c.assigns), c.w[1:i]...), " ")
	case verb == "clean" && (i > 1 || c.elsewhere || c.cwd == cwdUnknown || c.cwd != "" && !u.r.inside(c.cwd, false)):
		return c.raw
	}
	texts := []string{strings.Join(c.assigns, " ")}
	for j := 1; j < len(c.w); j++ {
		w := c.w[j]
		if j > i && (gitMessage.separate.MatchString(w) || w == "--author") {
			j++
			continue
		}
		if j < i || !gitMessage.attached.MatchString(w) {
			texts = append(texts, scriptWords([]string{w})...)
		}
	}
	return strings.Join(texts, "\n")
}

// runsPager is git grep -O, alone or in a cluster: it runs a program.
var runsPager = regexp.MustCompile(`^-[A-Za-z0-9]*O`)

// unquotedDollar reports an expansion outside quotes in one of git's global
// options: a shell may split it into the command.
func unquotedDollar(raw string, sub int) bool {
	if sub < 2 || !strings.Contains(raw, "$") {
		return false
	}
	spans, ok := shellread.SplitSpans(raw)
	if !ok {
		return true
	}
	return slices.ContainsFunc(spans[:min(sub+1, len(spans))], func(s shellread.Span) bool { return unquotedAny(raw[s.Start:s.End], "$") })
}

// gh is text for gh: what its known commands take is text.
func (u unread) gh(c shellCmd, filled bool) string {
	i := ghGlobals(c.w)
	if i >= len(c.w) || !slices.Contains(ghGroups, c.w[i]) {
		return c.raw
	}
	verb, _ := c.ghCmd(c.w[i])
	if c.w[i] == "api" && filled && (slices.ContainsFunc(c.w[i+1:], func(w string) bool { return strings.HasPrefix(w, "$") }) || c.xargs || u.several) {
		return c.raw
	}
	if filled && slices.Contains(ghArgsMatter, verb) {
		text, _ := messagesBlanked(shellread.Part{Text: c.raw})
		return text
	}
	return strings.Join(c.assigns, " ")
}

// severalWords reports a call that sets a variable to more than one word.
func severalWords(r PermissionAsk) bool {
	return slices.ContainsFunc(r.read.bare, func(c shellCmd) bool {
		return slices.ContainsFunc(c.assigns, func(a string) bool { return strings.ContainsAny(a, " \t\n$") })
	})
}

// findOption is an option of find that stands before its folders. The word
// behind -f is one of them, the one behind -D is taken for one.
var findOption = regexp.MustCompile(`^-(?:[HLPEXDdfsx]+|O\d|-)$`)

// bracedAction is an action of find inside a brace left as it is written.
var bracedAction = regexp.MustCompile(`\{(?:[^{}]*,)?-(?:exec|ok)`)

// letterRange is a brace of letters or digits in a row.
var letterRange = regexp.MustCompile(`\{(\w)\.\.(\w)(?:\.\.-?\d+)?\}`)

// openRanges writes the ranges of letters in the unquoted braces of text as
// the lists they stand for.
func openRanges(text string, spans []shellread.Span) string {
	var out strings.Builder
	at := 0
	for _, s := range spans {
		word := text[s.Start:s.End]
		if !letterRange.MatchString(word) || !unquotedAny(word, "{") {
			continue
		}
		out.WriteString(text[at:s.Start] + letterRange.ReplaceAllStringFunc(word, func(m string) string {
			ends := letterRange.FindStringSubmatch(m)
			from, to := min(ends[1][0], ends[2][0]), max(ends[1][0], ends[2][0])
			if from == to {
				return ends[1]
			}
			var list []string
			for ch := from; ch <= to; ch++ {
				list = append(list, string(rune(ch)))
			}
			return "{" + strings.Join(list, ",") + "}"
		}))
		at = s.End
	}
	return out.String() + text[at:]
}

// deletes is text for the programs besides rm that delete: "" when
// every folder they work in is a visible one inside.
func (u unread) deletes(c shellCmd) string {
	r := u.r
	args := c.w[1:]
	if c.w[0] == "npx" {
		args = args[1:]
	}
	find, starts, named := c.w[0] == "find", true, 0
	text := c.raw
	if find && unquotedAny(c.raw, "{") { // as its braces make it
		spans, _ := shellread.SplitSpans(c.raw)
		if opened := openRanges(c.raw, spans); opened != c.raw {
			if words, ok := partWords(opened, u.braces); ok {
				args = words[min(1, len(words)):]
			}
		}
		text += "\n" + quoted(args)
		for _, s := range spans { // a brace with a blank in it: no shell makes it one word
			if bracedAction.MatchString(s.Text) && unquotedAny(c.raw[s.Start:s.End], "{") {
				return text
			}
		}
	}
	inside := !c.xargs && !(c.cwd == cwdUnknown)
	for i, a := range args {
		if find && strings.HasPrefix(a, "-") && !findOption.MatchString(a) {
			starts = false
			if strings.HasPrefix(a, "-exec") || strings.HasPrefix(a, "-ok") {
				if i+1 < len(args) && programName(args[i+1]) != "rm" || slices.ContainsFunc(args[min(i+2, len(args)):], func(w string) bool {
					return !strings.HasPrefix(w, "-") && w != "{}" && w != ";" && w != "+"
				}) {
					return text // it runs another program, or deletes more
				}
			}
		}
		if !starts || strings.HasPrefix(a, "-") {
			continue
		}
		named++
		p := a
		if !path.IsAbs(a) {
			p = path.Join(c.cwdOr(r.Cwd), a)
		}
		inside = inside && !strings.ContainsAny(a, "$`~") && !braceRange.MatchString(a) && r.inside(p, false)
	}
	if inside && (find || named > 0) {
		return ""
	}
	return text
}

// cwdOr is the folder c runs in, start without a cd.
func (c shellCmd) cwdOr(start string) string {
	if c.cwd != "" {
		return c.cwd
	}
	return start
}

// tightWords are a command's words that may name a program or its action:
// a file's path or name (src/git/reset.ts, release.md) is neither, except a
// program by its full path.
func tightWords(c shellCmd) string {
	out := []string{strings.Trim(path.Base(c.w[0]), "=")}
	for _, w := range c.w[1:] {
		switch base := path.Base(w); {
		case strings.ContainsAny(w, " \t\n(;|&"): // in scripts
		case !strings.HasPrefix(w, "-") && strings.Contains(w, "/") && !strings.Contains(w, "=") && !strings.Contains(w, "://"):
			if strings.HasPrefix(w, "/") || strings.HasPrefix(w, ".") || strings.HasPrefix(w, "~") {
				out = append(out, base)
			}
		case fileName.MatchString(w) && !hooksPath.MatchString(w):
		default:
			out = append(out, w)
		}
	}
	return strings.Join(out, " ")
}

// fileName is a name with an extension.
var fileName = regexp.MustCompile(`^[\w-]+(?:\.[\w-]+)+$`)

// outputFlows says for each part whether its output goes to a file or into a
// program that may run it, rather than to the screen through plain readers.
func outputFlows(parts []shellread.Part) []bool {
	flows := make([]bool, len(parts))
	for i := len(parts) - 1; i >= 0; i-- {
		flows[i] = unquotedAny(noFileRedirect.ReplaceAllString(parts[i].Text, "$1"), ">")
		if i+1 < len(parts) && parts[i+1].Sep == "|" {
			next, ok := plainWords(parts[i+1].Text)
			flows[i] = flows[i] || flows[i+1] || !ok || !plainReader(next)
		}
	}
	return flows
}

// plainCall reports a call whose every part is plain beside a message
// (plainPart): its messages are text and the exact rows judge the rest.
func plainCall(summary string) bool {
	budget := newBraceBudget()
	return !slices.ContainsFunc(shellread.SplitCommands(withoutFileText(summary)), func(p shellread.Part) bool {
		text, _ := messagesBlanked(p)
		return !plainPart(text, budget)
	})
}

// stdinText reports a call whose heredocs only git, gh and plain readers
// get, with nothing beside them that could run the text (git commit -F -).
func stdinText(text string) bool {
	cut, ok := heredocBodiesCut(text)
	return ok && plainCall(cut) && !slices.ContainsFunc(shellread.SplitCommands(cut), func(p shellread.Part) bool {
		words, _ := shellread.SplitWords(p.Text)
		return len(words) > 0 && slices.Contains([]string{"make", "go", "swift"}, words[0])
	})
}
