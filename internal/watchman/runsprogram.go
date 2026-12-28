package watchman

import (
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/shellread"
)

// RunsProgram reports a shell command that may run one of programs. As for an
// rm in a text no row reads (rmSigns), a name in any place counts, quotes and
// backslashes inside it dropped. Only what the reader knows to read or print
// it is a mention: a search, a commit message, a test's name, a file's text
// (withoutMentions). A name that starts with -- is an option of any program.
//
// Not seen: a name the shell puts together (a pattern, a variable's part, an
// escape in $'…'), an alias or a copy under another name from an earlier call,
// a program that starts it from its own code or from a file, and text kept
// elsewhere and run later.
func RunsProgram(command string, programs []string) bool {
	command = goVariable(command)
	if !namesAny(command, programs) {
		return false
	}
	return len(command) > maxCommandBytes || namesAny(withoutMentions(plainHeredoc(command)), programs)
}

// namesAny reports a text that holds one of names as a word: no file with an
// extension (name.rs), no folder (name/x), no part of a longer name.
func namesAny(text string, names []string) bool {
	made := unquoted(text)
	if strings.Contains(text, "{") { // {name,a}, na{me,}
		for _, c := range commands(text) {
			made += "\n" + strings.Join(c.w, " ")
		}
	}
	made = strings.ToLower(made)
	return slices.ContainsFunc(names, func(name string) bool {
		for at := 0; ; {
			i := strings.Index(made[at:], name)
			if i < 0 {
				return false
			}
			from, to := at+i, at+i+len(name)
			if beforeName.MatchString(made[max(0, from-maxCluster):from]) && !longerName.MatchString(made[to:min(len(made), to+2)]) {
				return true
			}
			at = to
		}
	})
}

// maxCluster bounds the letters of an option a name may be attached to.
const maxCluster = 8

var (
	// beforeName is what may stand right before a program's name: no letter,
	// or the option it is attached to (-cname).
	beforeName = regexp.MustCompile(`(?:^|[^a-z0-9_.-]|(?:^|\s)-[a-z]+)$`)
	longerName = regexp.MustCompile(`^(?:[a-z0-9_/]|[.-][a-z0-9_])`)
)

// goVariable is text with $GO, a Makefile's or a script's name for the go
// tool, read as go when the call does not set it.
func goVariable(text string) string {
	if strings.Contains(text, "GO=") {
		return text
	}
	return goProgram.ReplaceAllString(text, "${1}go ")
}

var goProgram = regexp.MustCompile(`(^|[\n;&|][ \t]*)(?:\$GO|"\$GO"|\$\{GO\}|"\$\{GO\}")[ \t]+`)

// plainHeredoc is text with its one heredoc's delimiter in quotes when
// nothing in the body is for the shell: the same to a shell, and a form
// heredocBodies follows.
func plainHeredoc(text string) string {
	m := bareHeredoc.FindStringSubmatchIndex(text)
	if m == nil || strings.Count(text, "<<") != 1 {
		return text
	}
	word := text[m[2]:m[3]]
	_, body, _ := strings.Cut(text[m[3]:], "\n")
	if end := heredocEnd(body, word); end < 0 || strings.ContainsAny(body[:end], "$`\\") {
		return text
	}
	return text[:m[2]] + "'" + word + "'" + text[m[3]:]
}

var bareHeredoc = regexp.MustCompile(`<<[ \t]*([A-Za-z0-9_]+)(?:[ \t;&|>][^\n]*)?\n`)

var (
	// quoteUnclear is an expansion that may hold a quote; ownNames gives a
	// known program another meaning; lastWord is a word of an earlier command.
	quoteUnclear = regexp.MustCompile(`\$['"]|\$\{[^{}]*['"\\]`)
	ownNames     = regexp.MustCompile(`\(\s*\)|\b(?:alias|function|hash|enable)\b|\bPATH=`)
	lastWord     = regexp.MustCompile(`\$_\b|\$\{_\b`)
	// foundIn is a search whose output is a list or a variable's value.
	foundIn = regexp.MustCompile(`(\bin[ \t]+|\w=)"?\$\((?:rg|grep)[ \t][^()$` + "`" + `;|&<>\n]*\)"?`)
	// leading are the words of a compound command, and the settings that name
	// no program, in front of one.
	leading = regexp.MustCompile(`^\s*(?:(?:if|then|elif|else|while|until|do|time|!|(?:LC_ALL|LANG|RUST_LOG|RUST_BACKTRACE|CGO_ENABLED)=[\w.-]*)\s+)+`)
)

// withoutMentions is text without what only reads or prints a name. All of it
// comes back when a quote, a heredoc or a program's name may mean something
// else than this reader takes it for.
func withoutMentions(text string) string {
	if strings.Contains(text, "\r") || quoteUnclear.MatchString(text) && unquotedAny(text, "$") || ownNames.MatchString(text) || lastWord.MatchString(text) {
		return text
	}
	if _, _, followed := heredocBodies(text); !followed && unquotedHeredoc(text) {
		return text
	}
	if found := foundIn.ReplaceAllString(text, "${1}x"); !strings.Contains(text, "--pre") && !hidesProgram.MatchString(found) {
		text = found
	}
	segments := heredocSegments(text)
	if slices.ContainsFunc(segments, func(s segment) bool { return !s.body && sendsOutput(s.text) }) {
		return text
	}
	if !slices.ContainsFunc(segments, func(s segment) bool { return !s.body && !onlyReads(s.text) }) {
		return "" // nothing in the call runs what it prints or writes
	}
	var out strings.Builder
	line := "" // the commands before a body
	for _, s := range segments {
		if s.body {
			if !readsBody(line, s.text) {
				out.WriteString(s.text + "\n")
			}
			continue
		}
		line = s.text
		parts := shellread.SplitCommands(line)
		for i := range parts {
			out.WriteString(unmentioned(parts, i) + "\n")
		}
	}
	return out.String()
}

// sendsOutput reports a line that sends what other commands print to a file or
// a program: at the end of a compound command, or with exec for the rest.
func sendsOutput(line string) bool {
	parts := shellread.SplitCommands(line)
	for i, p := range parts {
		text := leading.ReplaceAllString(p.Text, "")
		if blockEnd.MatchString(text) && passedOn(parts, i) || execWord.MatchString(text) && unquotedAny(text, "<>") {
			return true
		}
	}
	return false
}

var (
	blockEnd = regexp.MustCompile(`^\s*(?:(?:done|fi|esac)\b|[})])`)
	execWord = regexp.MustCompile(`^\s*(?:(?:command|builtin)\s+)*exec\b`)
)

// unmentioned is what command i of a line has to say but its mentions.
func unmentioned(parts []shellread.Part, i int) string {
	text := leading.ReplaceAllString(parts[i].Text, "")
	if passedOn(parts, i) {
		return text
	}
	words, ok := readableWords(text)
	if ok {
		if inner, isShell, _ := shellInner(words); isShell && inner != "" {
			return withoutMentions(plainHeredoc(inner))
		}
		if mentions(words) {
			return ""
		}
	}
	text, _ = messagesBlanked(shellread.Part{Text: text})
	return text
}

// readableWords are the words of a command, its wrappers (timeout 5) taken
// off; ok is false when a part of it is another command.
func readableWords(text string) (words []string, ok bool) {
	if shellread.HiddenText(text) || unquotedAny(text, "(") {
		return nil, false
	}
	if words, ok = shellread.SplitWords(text); !ok {
		return nil, false
	}
	if len(words) > 1 && words[0] == "command" && (words[1] == "-v" || words[1] == "-V") {
		return []string{"which"}, true // it only looks the names up
	}
	var c shellCmd
	words = stripWrappers(words, &c)
	return words, len(words) > 0 && len(c.assigns) == 0 && !c.xargs
}

// onlyReads reports a line whose every command reads, prints or commits.
func onlyReads(line string) bool {
	return !slices.ContainsFunc(shellread.SplitCommands(line), func(p shellread.Part) bool {
		if strings.TrimSpace(p.Text) == "" {
			return false
		}
		text, _ := messagesBlanked(p)
		words, ok := readableWords(text)
		return !ok || !mentions(words) || slices.Contains(runsFiles, words[0]) || gitDirWord(words, true)
	})
}

// readsBody reports commands, up to a heredoc's body, that take it for text.
func readsBody(line, body string) bool {
	parts := shellread.SplitCommands(strings.TrimSuffix(line, "\n"))
	at := slices.IndexFunc(parts, func(p shellread.Part) bool { return unquotedHeredoc(p.Text) })
	if at < 0 || passedOn(parts, at) {
		return false
	}
	words, ok := readableWords(parts[at].Text)
	return ok && (mentions(words) && !slices.Contains(runsFiles, words[0]) || words[0] == "psql" && !strings.ContainsAny(body, "\\"))
}

// passedOn reports command i of a line whose output goes to a file, or on to
// a program that may run it.
func passedOn(parts []shellread.Part, i int) bool {
	if unquotedAny(noFileRedirect.ReplaceAllString(parts[i].Text, "$1"), ">") {
		return true
	}
	if words, ok := readableWords(parts[i].Text); ok && words[0] == "tee" {
		return true
	}
	if i+1 == len(parts) || parts[i+1].Sep != "|" {
		return false
	}
	words, ok := readableWords(strings.TrimPrefix(strings.TrimSpace(parts[i+1].Text), "xargs "))
	return !ok || !mentions(words) || slices.Contains(runsFiles, words[0]) || passedOn(parts, i+1)
}

var (
	// runsFiles are the known programs that run files of the work folder.
	runsFiles = []string{"go", "make", "swift", "cargo", "pytest"}
	// namesFiles take names of files or programs and run none.
	namesFiles = []string{"which", "type", "whereis", "tee", "rm", "chmod", "touch", "stat", "file", "diff", "uniq", "column", "nl"}
	cargoVerbs = []string{"test", "nextest", "bench", "check", "build", "clippy"}
	// plainSed and plainAwk are scripts that run no program.
	plainSed = regexp.MustCompile(`^(?:s[/|#,][^;\n]*[/|#,][gpI0-9]*|/[^;\n]*/[dp]|[0-9,$]+[dp])$`)
	plainAwk = regexp.MustCompile(`^[^|]*$`)
)

// mentions reports a command, written directly, that takes every name among
// its words for text, a file or a test.
func mentions(w []string) bool {
	has := func(prefixes ...string) bool {
		return slices.ContainsFunc(w[1:], func(a string) bool {
			return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(a, p) })
		})
	}
	scripts := func(known *regexp.Regexp) bool { // its first word that is no option
		i := slices.IndexFunc(w[1:], func(a string) bool { return a != "" && !strings.HasPrefix(a, "-") })
		return i >= 0 && known.MatchString(w[1+i])
	}
	if w[0] == "git" && len(w) > 3 && w[1] == "-C" {
		w = append([]string{"git"}, w[3:]...)
	}
	switch prog := w[0]; {
	case searchCommands[prog]:
		return !has("--pre", "--hostname-bin")
	case slices.Contains(namesFiles, prog), plainReader(w), plainRepoCommand(w), plainMessageTaker(w):
		return true
	case prog == "git":
		return len(w) > 1 && w[1] == "grep" && !has("--o") && !slices.ContainsFunc(w[1:], runsPager.MatchString)
	case prog == "test", prog == "[": // an index in a word is run
		return !slices.ContainsFunc(w, func(a string) bool { return strings.ContainsAny(a, "$`[") && a != "[" })
	case prog == "cargo":
		return len(w) > 1 && slices.Contains(cargoVerbs, w[1]) && !has("--config")
	case prog == "pytest":
		return true
	case prog == "sort":
		return !has("--comp")
	case prog == "find":
		return !has("-exec", "-ok", "-fprint")
	case prog == "sed":
		return !has("-f", "-e", "--f", "--e") && scripts(plainSed)
	case prog == "awk":
		return !has("-f", "-e", "--") && scripts(plainAwk) && !slices.ContainsFunc(w, func(a string) bool { return strings.Contains(a, "system") })
	}
	return false
}
