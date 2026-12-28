package watchman

import (
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/shellread"
)

// RunsProgram reports a shell command that runs one of programs, by its base
// name, at any depth this reader follows; a name that starts with -- is an
// option that counts as the first argument of any program. A command that only
// mentions a name (a search, a commit message, a file's text) does not run it.
// A part that cannot be read runs it when the name stands where a program may.
// Not seen: a program that starts another from its own code or from a file.
func RunsProgram(command string, programs []string) bool {
	if !namesAny(command, programs) {
		return false
	}
	text := withoutDataHeredocs(command)
	return slices.ContainsFunc(readCall(text, "").cmds, func(c shellCmd) bool {
		if c.w[0] == hiddenMark || c.w[0] == unresolved {
			return hiddenRuns(c.raw, text, programs)
		}
		if asksForProgram.MatchString(c.raw) {
			return false
		}
		for i, w := range c.w {
			ran := i == 0 || slices.Contains([]string{"-exec", "-execdir", "-ok", "-okdir"}, c.w[i-1])
			if ran && slices.Contains(programs, programName(w)) || i == 1 && strings.HasPrefix(w, "--") && slices.Contains(programs, w) {
				return true
			}
		}
		spans, ok := shellread.SplitSpans(c.raw)
		return ok && commandStarts(c.raw, spans, programs) // <(name), ! name, a case's name
	})
}

// asksForProgram is command -v <name>, which runs nothing.
var asksForProgram = regexp.MustCompile(`^\s*command\s+-[vV]\b`)

// namesAny reports a text that holds one of names, also with quotes or
// backslashes inside it.
func namesAny(text string, names []string) bool {
	text = strings.ToLower(unquoted(text))
	return slices.ContainsFunc(names, func(n string) bool { return strings.Contains(text, n) })
}

// hiddenRuns is RunsProgram for one command, raw, of the call text that the
// reader cannot see into.
func hiddenRuns(raw, text string, programs []string) bool {
	spans, ok := shellread.SplitSpans(raw)
	if !ok {
		return namesAny(raw, programs)
	}
	words := make([]string, len(spans))
	for i, s := range spans {
		words[i] = s.Text
	}
	for len(words) > 0 && slices.Contains(startWords, words[0]) {
		words = words[1:]
	}
	words = stripWrappers(words, &shellCmd{})
	if len(words) == 0 {
		return commandStarts(raw, spans, programs) // assignments alone
	}
	program := programName(strings.TrimLeft(words[0], "({"))
	switch {
	case shells[program], program == "eval", strings.HasPrefix(program, "$"):
		return namesAny(text, programs) // the program or its commands may come from any part
	case program == unresolved, program == "source", program == ".":
		return namesAny(raw, programs)
	}
	return commandStarts(raw, spans, programs)
}

// commandStarts reports one of programs where a command of raw may start. What
// a quoted word holds in front of its first substitution is text.
func commandStarts(raw string, spans []shellread.Span, programs []string) bool {
	var out strings.Builder
	at := 0
	for _, s := range spans {
		w := raw[s.Start:s.End]
		out.WriteString(raw[at:s.Start])
		at = s.End
		switch from := substitution.FindStringIndex(w); {
		case !strings.ContainsAny(w, `"'`) || !strings.ContainsAny(w, " \t\n;|&(){}`"):
			out.WriteString(escapedOperator.ReplaceAllString(w, "_"))
		case from != nil && !messageHeredoc(s.Text):
			out.WriteString(w[from[0]:])
		default:
			out.WriteString("text")
		}
	}
	out.WriteString(raw[at:])
	for _, m := range runStart.FindAllStringSubmatch(out.String(), -1) {
		if name := programName(strings.NewReplacer(`"`, "", `'`, "", `\`, "").Replace(m[1])); slices.Contains(programs, name) {
			return true
		}
	}
	return false
}

var (
	substitution    = regexp.MustCompile("\\$\\(|`")
	escapedOperator = regexp.MustCompile(`\\[;|&(){}]`)
	// runStart is a word where a shell may look for a program, behind the
	// words that may stand in front of one, a case's pattern included.
	runStart = regexp.MustCompile("(?:^(?:[^()]*\\))?|[\\n;|&({`])\\s*" +
		`(?:(?:!|coproc|do|then|else|elif|if|while|until|time|exec|command|builtin|nohup|sudo|env|xargs|\w+=[^\s;|&()]*|\d*(?:<|>>?)[ \t]*[^\s;|&()<>]+)[ \t]+(?:-p[ \t]+)?)*` +
		"([^\\s;|&(){}<>`]+)")
	// catHeredoc is the start of a word that is a heredoc's text.
	catHeredoc = regexp.MustCompile(`^\$\(cat <<-?[ \t]*(?:(\w+)|'(\w+)'|"(\w+)")[ \t]*\n`)
)

// messageHeredoc reports a word that is exactly $(cat <<D …) whose text runs
// nothing: the usual form of a long commit message.
func messageHeredoc(word string) bool {
	if isQuotedHeredocCat(word) {
		return true
	}
	m := catHeredoc.FindStringSubmatch(word)
	if m == nil {
		return false
	}
	body, after, found := cutHeredoc(word[len(m[0]):], m[1]+m[2]+m[3])
	return found && strings.TrimSpace(after) == ")" && (m[1] == "" || !substitution.MatchString(body))
}

// cutHeredoc cuts text at the first line that is the delimiter alone; tabs in
// front of it (<<-) do not count.
func cutHeredoc(text, delimiter string) (body, after string, found bool) {
	for at := 0; at < len(text); {
		line, _, _ := strings.Cut(text[at:], "\n")
		next := min(at+len(line)+1, len(text))
		if strings.TrimLeft(line, "\t") == delimiter {
			return text[:at], text[next:], true
		}
		at = next
	}
	return "", "", false
}

// heredocLine is a line with one heredoc.
var heredocLine = regexp.MustCompile(`^[^\n]*?<<-?[ \t]*(?:(\w+)|'(\w+)'|"(\w+)")`)

// withoutDataHeredocs is text without the bodies of its heredocs that only
// dataReaders get and in which a shell runs nothing.
func withoutDataHeredocs(text string) string {
	var out strings.Builder
	from := 0 // where the commands not yet written start
	for at := 0; at < len(text); {
		line, _, more := strings.Cut(text[at:], "\n")
		next := at + len(line) + 1
		if !more {
			break
		}
		m := heredocLine.FindStringSubmatch(line)
		if m == nil || strings.Count(line, "<<") != 1 || !feedsDataReaders(text[from:next]) {
			at = next
			continue
		}
		body, after, found := cutHeredoc(text[next:], m[1]+m[2]+m[3])
		if !found || m[1] != "" && substitution.MatchString(body) {
			break
		}
		out.WriteString(strings.Replace(text[from:next], "<<", " ", 1))
		from = len(text) - len(after)
		at = from
	}
	return out.String() + text[from:]
}
