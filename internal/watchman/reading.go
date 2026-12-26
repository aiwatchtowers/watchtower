package watchman

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/shellread"
)

// What the guard reads as text and not as a command: the value of a message
// option, the body of a quoted heredoc written to a file, and a merge word
// in a call whose every part is known. Each exemption holds only when no
// other part of the same call could run the text, and every list here is an
// allowlist: a shape or program that is not on it keeps the whole text in
// the scan (a false stop, never a pass).

// unsafeQuoting reports text a shell may quote differently from this
// reader: $'…' and $"…", an expansion in ${…} (it may hold a quote), a
// carriage return (a blank here, a letter to a shell).
func unsafeQuoting(text string) bool {
	return strings.Contains(text, "$'") || strings.Contains(text, `$"`) || strings.Contains(text, "${") || strings.Contains(text, "\r")
}

// unquotedHeredoc reports a << outside quotes: what follows the line is a
// body, which this reader would take for commands and quotes.
func unquotedHeredoc(text string) bool {
	return strings.Contains(text, "<<") && unquotedAny(text, "<")
}

// gitDirWord reports a word with a .git folder in its path: a file there can
// be a hook or a setting that runs a program, or hold a commit's message.
// With globs (a shell expands the words) a pattern that matches the name
// counts too, and one this reader cannot follow. A part that is only *
// matches no name with a dot in front.
func gitDirWord(words []string, globs bool) bool {
	return slices.ContainsFunc(words, func(w string) bool {
		return slices.ContainsFunc(strings.FieldsFunc(w, func(r rune) bool { return strings.ContainsRune("/<>=", r) }),
			func(p string) bool {
				if !globs {
					return strings.EqualFold(p, ".git")
				}
				if strings.Trim(p, "*") == "" {
					return false
				}
				if strings.Contains(p, "[:") {
					return true
				}
				match, err := path.Match(strings.ToLower(p), ".git")
				return match || err != nil
			})
	})
}

// besideFileText are the programs that may stand beside a heredoc written
// to a file. git, make and go are not among them: each can run a file of
// the work folder (a hook, a Makefile, a test).
var besideFileText = []string{"cd", "ls", "pwd", "true", "echo", "mkdir"}

// fileTarget is a literal file name, bare or in quotes: no expansion, no
// glob, no process substitution.
const fileTarget = `(?:[A-Za-z0-9_./@%+,:-][A-Za-z0-9_./@%+,:=-]*|"[A-Za-z0-9_./@%+,:= -]+"|'[A-Za-z0-9_./@%+,:= -]+')`

// catToFile and teeToFile are a heredoc's command with its << marker taken
// out: cat with one output file, tee with files and its copy left or
// dropped.
var (
	catToFile = regexp.MustCompile(`^\s*cat\s*>>?\s*` + fileTarget + `\s*$`)
	teeToFile = regexp.MustCompile(`^\s*tee(?:\s+-a)?(?:\s+` + fileTarget + `)+\s*(?:>\s*/dev/null\s*)?$`)
	toDevNull = regexp.MustCompile(`>\s*/dev/null\s*$`)
)

// writesHeredocToFile reports a part (its << marker taken out) that writes
// the heredoc to an ordinary file and does nothing else.
func writesHeredocToFile(text string) bool {
	return (catToFile.MatchString(text) || teeToFile.MatchString(text)) && !strings.Contains(toDevNull.ReplaceAllString(text, ""), "/dev/")
}

// withoutFileText returns summary without the bodies of its quoted heredocs
// that cat or tee write to a file. It takes them out only when every
// heredoc of the call is one and every other part is on besideFileText;
// otherwise the text comes back as it is.
func withoutFileText(summary string) string {
	text, ok := heredocBodiesCut(summary)
	if !ok || unsafeQuoting(text) {
		return summary
	}
	for _, p := range shellread.SplitCommands(text) {
		if strings.TrimSpace(p.Text) == "" {
			continue
		}
		words, ok := shellread.SplitWords(p.Text)
		if !ok || len(words) == 0 || gitDirWord(words, true) {
			return summary
		}
		if writesHeredocToFile(p.Text) {
			continue
		}
		if shellread.HiddenText(p.Text) || unquotedAny(p.Text, "(<>") || !literalText(p.Text) || !slices.Contains(besideFileText, words[0]) {
			return summary
		}
	}
	return text
}

// heredocMarker is a heredoc's << with a quoted delimiter and the end of
// that word.
var heredocMarker = regexp.MustCompile(`^<<[ \t]*(?:'([A-Za-z0-9_]+)'|"([A-Za-z0-9_]+)"|\\([A-Za-z0-9_]+))(?:[ \t\n;&|>]|$)`)

// segment is a stretch of a call: commands, or the body of a heredoc. data
// marks a body that only dataReaders get.
type segment struct {
	text       string
	body, data bool
}

// dataReaders take a heredoc as data or as a program of their own language:
// no shell reads it, so its braces are not expanded.
var dataReaders = []string{"cat", "tee", "python", "python3", "node", "ruby", "perl", "jq", "git", "gh"}

// heredocSegments splits text at the bodies of its quoted heredocs, each
// read apart: a quote in a body is not closed by the commands after it. The
// closing lines are dropped. Text whose heredocs heredocBodies does not
// follow is one segment.
func heredocSegments(text string) []segment {
	_, bodies, ok := heredocBodies(text)
	if !ok {
		return []segment{{text: text}}
	}
	var out []segment
	at := 0
	for _, b := range bodies {
		line := text[at:b.from]
		out = append(out, segment{text: line}, segment{text: text[b.from:b.to], body: true, data: feedsDataReaders(line)})
		at = b.end
	}
	return append(out, segment{text: text[at:]})
}

// feedsDataReaders reports commands (up to a heredoc's body) that give it to
// dataReaders only: the command with the last << and those its output is
// piped into.
func feedsDataReaders(commands string) bool {
	parts := shellread.SplitCommands(strings.TrimSuffix(commands, "\n"))
	at := len(parts) - 1
	for at >= 0 && !unquotedHeredoc(parts[at].Text) {
		at--
	}
	if at < 0 {
		return false
	}
	for i, p := range parts[at:] {
		if i > 0 && p.Sep != "|" {
			break
		}
		words, ok := shellread.SplitWords(p.Text)
		if !ok || len(words) == 0 || shellread.HiddenText(p.Text) || unquotedAny(p.Text, "(") || !slices.Contains(dataReaders, words[0]) {
			return false
		}
	}
	return true
}

// heredocBodiesCut cuts every heredoc of text: the << marker becomes a
// blank and the body goes, with its closing line. ok is false when there is
// none, or one is of another form (an unquoted delimiter, <<-, <<<, two on
// a line, no closing line). It follows quotes and comments as
// shellread.SplitCommands does.
func heredocBodiesCut(text string) (cut string, ok bool) {
	cut, _, ok = heredocBodies(text)
	return cut, ok
}

// heredocBody is a body's place: text[from:to], and end after its closing
// line.
type heredocBody struct{ from, to, end int }

// heredocBodies is heredocBodiesCut with the place of each body.
func heredocBodies(text string) (cut string, bodies []heredocBody, ok bool) {
	var out strings.Builder
	var quote byte
	delim, found := "", false
	wordStart := true
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if quote == 0 && ch == '#' && wordStart {
			nl := strings.IndexByte(text[i:], '\n')
			if nl < 0 {
				out.WriteString(text[i:])
				break
			}
			out.WriteString(text[i : i+nl])
			i += nl
			ch = '\n'
		}
		if quote != '\'' && ch == '\\' && i+1 < len(text) {
			out.WriteString(text[i : i+2])
			i++
			if quote == 0 && text[i] != '\n' { // a continuation leaves wordStart
				wordStart = false
			}
			continue
		}
		wordStart = quote == 0 && strings.IndexByte(" \t\r\n;&|()", ch) >= 0
		switch {
		case ch == '\n' && delim != "":
			if quote != 0 { // the body's place is not certain
				return "", nil, false
			}
			end := heredocEnd(text[i+1:], delim)
			if end < 0 {
				return "", nil, false
			}
			bodies = append(bodies, heredocBody{from: i + 1, to: i + 1 + end - len(delim), end: i + 1 + end})
			i += end
			delim, found = "", true
		case quote != 0:
			if ch == quote {
				quote = 0
			}
		case ch == '\'' || ch == '"':
			quote = ch
		case strings.HasPrefix(text[i:], "<<"):
			m := heredocMarker.FindStringSubmatch(text[i:])
			if m == nil || delim != "" {
				return "", nil, false
			}
			delim = m[1] + m[2] + m[3]
			marker := strings.TrimRight(m[0], " \t\n;&|>")
			out.WriteByte(' ')
			i += len(marker) - 1
			wordStart = false
			continue
		}
		out.WriteByte(ch)
	}
	return out.String(), bodies, found && delim == "" && quote == 0
}

// heredocEnd is the length of body up to and with its closing line delim
// (not the newline after it), -1 without one.
func heredocEnd(body, delim string) int {
	for at := 0; at <= len(body); {
		line, _, more := strings.Cut(body[at:], "\n")
		if line == delim {
			return at + len(line)
		}
		if !more {
			break
		}
		at += len(line) + 1
	}
	return -1
}

// messageOption is one command's message options: the long and short names
// whose value is text, and the attached forms.
type messageOption struct{ separate, attached *regexp.Regexp }

func messageOptionOf(short string, long ...string) messageOption {
	names := strings.Join(long, "|")
	return messageOption{
		separate: regexp.MustCompile(`^(?:--(?:` + names + `)|` + short + `)$`),
		attached: regexp.MustCompile(`^(?:--(?:` + names + `)=|` + short + `)`),
	}
}

var (
	gitMessage   = messageOptionOf(`-[asvqneiopzf]*m`, "message")
	ghMessage    = messageOptionOf(`-[tb]`, "title", "body")
	ghReleaseMsg = messageOptionOf(`-[tn]`, "title", "notes")
)

// messagesBlanked returns part's text with the message values of a plain
// message taker (plainMessageTaker) blanked to "", each found by its place
// among the words; ok is false when there is none.
func messagesBlanked(part shellread.Part) (text string, ok bool) {
	spans, ok := shellread.SplitSpans(part.Text)
	if !ok {
		return part.Text, false
	}
	words := make([]string, len(spans))
	for i, s := range spans {
		words[i] = s.Text
	}
	if !plainMessageTaker(words) {
		return part.Text, false
	}
	first, opt := 2, gitMessage
	if words[0] == "gh" {
		first, opt = 3, ghMessage
		if words[1] == "release" {
			opt = ghReleaseMsg
		}
	}
	var out strings.Builder
	at, blanked := 0, false
	blank := func(from, to int) {
		out.WriteString(part.Text[at:from])
		out.WriteString(`""`)
		at, blanked = to, true
	}
	for i := first; i < len(spans) && words[i] != "--"; i++ {
		s := spans[i]
		raw := part.Text[s.Start:s.End]
		if opt.separate.MatchString(raw) {
			i++
			if i < len(spans) && literalValue(part.Text[spans[i].Start:spans[i].End], words[i]) {
				blank(spans[i].Start, spans[i].End)
			}
			continue
		}
		if n := len(opt.attached.FindString(raw)); n > 0 && literalValue(raw[n:], s.Text[n:]) {
			blank(s.Start+n, s.End)
		}
	}
	out.WriteString(part.Text[at:])
	return out.String(), blanked
}

// catOfFile is "$(cat <path>)" with one literal path: a shell neither splits
// nor runs what the file holds.
var catOfFile = regexp.MustCompile(`^"\$\(cat ([\w./@%+,:~][\w./@%+,:=~-]*|'[\w./@%+,:= -]+')\)"$`)

// catsAsText puts a text of the same length in the place of each catOfFile
// that is the value of a message option of git commit or tag, or gh pr, issue
// or release. A key file stays: reading it is the owner's.
func catsAsText(summary string) string {
	if !strings.Contains(summary, `"$(cat `) {
		return summary
	}
	var out strings.Builder
	rest := summary
	for _, p := range shellread.SplitCommands(summary) {
		at := strings.Index(rest, p.Text)
		if at < 0 {
			return summary
		}
		out.WriteString(rest[:at])
		out.WriteString(catsInPart(p.Text))
		rest = rest[at+len(p.Text):]
	}
	return out.String() + rest
}

func catsInPart(text string) string {
	spans, ok := shellread.SplitSpans(text)
	if !ok || unsafeQuoting(text) {
		return text
	}
	words := make([]string, len(spans))
	for i, s := range spans {
		words[i] = s.Text
	}
	first, opt := textOptions(words)
	if first == 0 {
		return text
	}
	var out strings.Builder
	at := 0
	for i := first; i < len(spans) && words[i] != "--"; i++ {
		from, to := spans[i].Start, spans[i].End
		if opt.separate.MatchString(text[from:to]) {
			if i++; i == len(spans) {
				break
			}
			from, to = spans[i].Start, spans[i].End
		} else {
			from += len(opt.attached.FindString(text[from:to]))
			if from == spans[i].Start {
				continue
			}
		}
		m := catOfFile.FindStringSubmatch(text[from:to])
		if m == nil || keyFile(path.Clean(homeWord(strings.Trim(m[1], "'")))) {
			continue
		}
		out.WriteString(text[at:from] + `"a ` + strings.Repeat("a", to-from-4) + `"`)
		at = to
	}
	return out.String() + text[at:]
}

// textOptions are the message options of a command and where its arguments
// start, 0 when it takes none.
func textOptions(words []string) (first int, opt messageOption) {
	if len(words) == 0 {
		return 0, opt
	}
	switch words[0] {
	case "git":
		if i, _ := gitGlobals(words); i < len(words) && (words[i] == "commit" || words[i] == "tag") {
			return i + 1, gitMessage
		}
	case "gh":
		if len(words) < 3 || !slices.Contains([]string{"create", "new", "edit", "comment", "review", "merge"}, words[2]) {
			return 0, opt
		}
		switch words[1] {
		case "pr", "issue":
			return 3, ghMessage
		case "release":
			return 3, ghReleaseMsg
		}
	}
	return 0, opt
}

// literalValue reports a quoted value a shell passes on as it is: one
// single-quoted string, one double-quoted string without $ and backticks,
// or the quoted heredoc idiom (isQuotedHeredocCat). text is raw read.
func literalValue(raw, text string) bool {
	if len(raw) < 2 || raw[0] != raw[len(raw)-1] {
		return false
	}
	inner := raw[1 : len(raw)-1]
	switch raw[0] {
	case '\'':
		return !strings.Contains(inner, "'")
	case '"':
		if inner == text && isQuotedHeredocCat(text) {
			return true
		}
		for i := 0; i < len(inner); i++ {
			switch inner[i] {
			case '\\':
				i++
				if i == len(inner) { // the closing quote is escaped
					return false
				}
			case '"', '$', '`':
				return false
			}
		}
		return true
	}
	return false
}

// noFileRedirect are the redirects that write no file.
var noFileRedirect = regexp.MustCompile(`(?:[0-9]?>&[0-9]|(?:[0-9]|&)?>\s*/dev/null)(\s|$)`)

// readInFull reports a Bash call this reader knows in full: every part is a
// plain reader or a plain repository command (plaincmd.go) of literal words
// (literalText), and none can run a text of the call — neither directly nor
// from a file the call writes.
func readInFull(summary string) bool {
	writes, repo := false, false
	for _, p := range shellread.SplitCommands(withoutFileText(summary)) {
		if strings.TrimSpace(p.Text) == "" {
			continue
		}
		words, ok := plainWords(p.Text)
		if !ok || !literalText(p.Text) {
			return false
		}
		if text, blanked := messagesBlanked(p); blanked { // a message value is no option
			if words, ok = shellread.SplitWords(text); !ok {
				return false
			}
		}
		if gitDirWord(words, false) { // a commit's message is in a file there, and so are the hooks
			return false
		}
		if unquotedAny(noFileRedirect.ReplaceAllString(p.Text, "$1"), ">") || writesHeredocToFile(p.Text) {
			writes = true
		}
		switch {
		case plainReader(words), writesHeredocToFile(p.Text):
		case plainRepoCommand(words):
			repo = true
		default:
			return false
		}
	}
	return !writes || !repo
}

// plainWords splits one part into its words; ok is false when it holds
// syntax this reader does not follow.
func plainWords(text string) (words []string, ok bool) {
	if shellread.HiddenText(text) || unquotedAny(text, "(") || unquotedHeredoc(text) || unsafeQuoting(text) {
		return nil, false
	}
	words, ok = shellread.SplitWords(text)
	return words, ok && len(words) > 0
}

// tagNeutral are git tag's options that only shape a list; tagList the ones
// that make it one, whatever names follow; tagValued take the next word.
var (
	tagNeutral = regexp.MustCompile(`^(?:-[in][0-9in]*|--(?:ignore-case|no-column|(?:column|color|sort|format)(?:=.*)?))$`)
	tagList    = regexp.MustCompile(`^(?:-[iln][0-9iln]*|-v|--(?:list|verify|(?:contains|no-contains|points-at|merged|no-merged)(?:=.*)?))$`)
	tagValued  = []string{"--sort", "--format"}
)

// tagListing reports git tag arguments that only list. Any option it does
// not know makes or deletes a tag, and so does a name without an option of
// tagList. literal says the words are the shell's (literalText): without
// it the value of an option could expand into a name.
func tagListing(args []string, literal bool) bool {
	lists, names := false, false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case slices.Contains(tagValued, a):
			i++
			if i == len(args) {
				return false
			}
		case tagNeutral.MatchString(a):
		case tagList.MatchString(a):
			lists = true
		case strings.HasPrefix(a, "-"):
			return false
		default:
			names = true
		}
	}
	return lists || literal && !names
}
