package watchman

import (
	"regexp"
	"slices"
	"strings"
)

// RunsProgram reports a shell command that may run one of programs. A command
// in which namesAny finds none of them does not. One that names one is taken
// to run it unless it is written in a plain syntax (readMentions) and all of
// its commands are on a closed table (mentionRows) of commands that run
// nothing named in their words or input. Anything else counts as a run.
//
// Not seen: a name the shell or a program puts together; a copy, an alias or
// a file from an earlier call that starts it, a settings file of a listed
// command included; and what the listed commands run by themselves: tests,
// git's hooks, and the programs of git's settings.
func RunsProgram(command string, programs []string) bool {
	return len(programs) > 0 && namesAny(command, programs) && !onlyMentions(command)
}

// namesAny reports a text with one of names in it, quotes, backslashes and
// expansions that may be empty taken out (emptyExpansion). Of braces it knows
// only the lists that commands expands within its bounds: no range ({c..c}),
// none in an array, none in a long text. A longer name (name.rs, names) is
// another one.
func namesAny(text string, names []string) bool {
	var made strings.Builder
	made.WriteString(unquoted(text))
	made.WriteString("\n" + unquoted(emptyExpansion.ReplaceAllString(specialExpansion.ReplaceAllString(text, ""), "$1")))
	if len(text) <= maxCommandBytes && strings.Contains(text, "{") {
		for _, c := range commands(text) {
			made.WriteString("\n" + strings.Join(c.w, " "))
		}
	}
	all := strings.ToLower(made.String())
	return slices.ContainsFunc(names, func(name string) bool {
		for rest := all; ; {
			_, after, found := strings.Cut(rest, name)
			if !found || !longerName.MatchString(after) {
				return found
			}
			rest = after
		}
	})
}

// emptyExpansion is what specialExpansion leaves of the expansions that may be
// empty: $name, $(), an empty backquote pair, the $ in front of a quote, and a
// ${…} with a brace or one more ${…} in it. One nested deeper stays.
var emptyExpansion = regexp.MustCompile(`\$(?:[A-Za-z_][A-Za-z0-9_]*|\(\s*\)|\{[^}]*\}|(['"]))|` + "`\\s*`")

var longerName = regexp.MustCompile(`^(?:[a-z0-9_]|[.-][a-z0-9_])`)

// mentionRows are the commands that may stand in a call that only mentions a
// program, beside echo and printf (plainReader) and a filtered make
// test-swift. A row is held to its options as in plaincmd.go.
var mentionRows = map[string]optionSet{
	"rg": readers["rg"], "grep": readers["grep"], "cat": readers["cat"], "head": readers["head"], "tail": readers["tail"],
	"wc": readers["wc"], "ls": readers["ls"], "cd": readers["cd"], "true": readers["true"],
	"git grep": options(grepOptions),
	"git log":  repoCommands["git log"], "git diff": repoCommands["git diff"], "git show": repoCommands["git show"],
	"git status": repoCommands["git status"],
	// Neither may open the owner's editor, which reads a pipe as its keys.
	"git add":    options("-A -u -v -f -n -N --all --update --force --intent-to-add --dry-run"),
	"git commit": options("-a -s -q -n -m: -F: --all --signoff --quiet --no-verify --message --file --amend --no-edit --allow-empty"),
	// Without -coverprofile, which writes a file.
	"go test": options(goOptions, "-run -skip -bench -benchmem -count -timeout -short -failfast -json -list -parallel -shuffle -cover -covermode"),
	"cargo test": options(`-p: --package --workspace --lib --bin --bins --test --tests --doc --release --features --all-features
		--no-default-features --no-run --no-fail-fast -q --quiet -v --verbose -j: --jobs --locked --offline
		--nocapture --exact --ignored --include-ignored --skip --test-threads --show-output`),
}

// mentionRow reports a command, written directly, of the table. runs says that
// it may start files of the work folder, tests that it is a test run or a
// commit, whose output is its own report.
func mentionRow(w []string) (ok, runs, tests bool) {
	if w[0] == "echo" || w[0] == "printf" {
		return plainReader(w), false, false
	}
	if w[0] == "make" {
		return len(w) == 3 && w[1] == "test-swift" && makeFilter.MatchString(w[2]), true, true
	}
	key, args := tableKey(w)
	if w[0] == "cargo" && len(args) > 0 {
		key, args = "cargo "+args[0], args[1:]
	}
	if key == "git commit" && !slices.ContainsFunc(args[:slices.Index(append(slices.Clone(args), "--"), "--")], commitText.MatchString) {
		return false, true, true
	}
	known, ok := mentionRows[key]
	tests = key == "go test" || key == "cargo test" || key == "git commit"
	return ok && known.allow(args), tests || w[0] == "git", tests
}

// commitText is an option that gives a commit its message.
var commitText = regexp.MustCompile(`^(?:-[asqn]*[mF]|--(?:message|file)(?:=|$)|--no-edit$)`)

// onlyMentions reports a call of mentionRows alone, in the plain syntax of
// readMentions, none of which enters a .git folder or writes there. A file is
// written by a command that stands alone, or it is the log of a test run or a
// commit. A command that may start files of the work folder writes only what
// is named as a log, alone or not: it could start the file it has just written.
func onlyMentions(call string) bool {
	all, ok := readMentions(call)
	return ok && !slices.ContainsFunc(all, func(c mention) bool {
		known, runs, tests := mentionRow(c.words)
		return !known || gitDirWord(c.outs, false) || c.words[0] == "cd" && gitDirWord(c.words, false) || slices.ContainsFunc(c.outs, func(f string) bool {
			return f != "" && f != "/dev/null" && (len(all) > 1 && !tests || runs && !logName.MatchString(f))
		})
	})
}

var logName = regexp.MustCompile(`(?:^|[/._-])(?:log|txt|out)$`)

// mention is one simple command: its words, at least one, and the files it
// writes, "" for a redirect to another stream.
type mention struct{ words, outs []string }

// readMentions reads a call in the one syntax that a mention may have, and
// refuses any byte it has no rule for. Outside quotes these are plain words,
// ; && || | and newlines, 2>&1, >&2, a > or >> (2> too) to a plain name,
// and one heredoc with nothing in it for the shell. Quotes hold no expansion. All of
// it means the same to bash, zsh and dash, so no other reader is asked.
func readMentions(text string) (all []mention, ok bool) {
	if len(text) > maxCommandBytes || strings.ContainsAny(text, "\r\x00") {
		return nil, false
	}
	text += "\n"
	var (
		cur       mention
		word      strings.Builder
		inWord    bool
		joined    bool   // after | || &&: a command must follow
		doc       string // the heredoc's delimiter until its body is skipped
		bare, had bool   // the delimiter has no quotes; the call has had its heredoc
	)
	for i := 0; i < len(text); {
		rest := text[i:]
		ch, n := rest[0], 1
		switch {
		case !inWord && (ch == '>' || strings.HasPrefix(rest, "2>")):
			var file string
			if file, n = plainRedirect(rest); n == 0 {
				return nil, false
			}
			cur.outs = append(cur.outs, file)
		case !inWord && !had && strings.HasPrefix(rest, "<<"):
			m := plainDoc.FindStringSubmatch(rest[:min(len(rest), 80)])
			if m == nil || !pieceEnds(rest[len(m[0]):]) {
				return nil, false
			}
			doc, bare, had, n = m[1]+m[2]+m[3], m[3] != "", true, len(m[0])
		case plainByte(ch) || ch == '=' && word.Len() > 0:
			word.WriteByte(ch)
			inWord = true
		case ch == '\'' || ch == '"' || ch == '$':
			var value string
			value, n = plainQuoted(rest, len(cur.words) > 0 && cur.words[0] == "echo")
			if n == 0 || doc != "" && strings.Contains(rest[:n], "\n") {
				return nil, false
			}
			word.WriteString(value)
			inWord = true
		case strings.IndexByte(" \t\n;|&", ch) >= 0:
			if inWord {
				cur.words = append(cur.words, word.String())
				word.Reset()
				inWord = false
			}
			if ch == ' ' || ch == '\t' {
				break
			}
			if strings.HasPrefix(rest, "&&") || strings.HasPrefix(rest, "||") {
				n = 2
			} else if ch == '&' {
				return nil, false
			}
			if len(cur.words) > 0 {
				all, cur, joined = append(all, cur), mention{}, ch == '|' || ch == '&'
			} else if ch != '\n' || len(cur.outs) > 0 || doc != "" {
				return nil, false
			}
			if ch == '\n' && doc != "" {
				body, _, found := strings.Cut(rest, "\n"+doc+"\n")
				if !found || bare && strings.ContainsAny(body, "$`\\") {
					return nil, false
				}
				n, doc = len(body)+len(doc)+2, ""
			}
		default:
			return nil, false
		}
		i += n
	}
	return all, !joined && doc == ""
}

var plainDoc = regexp.MustCompile(`^<<(?:'([A-Za-z0-9_]+)'|"([A-Za-z0-9_]+)"|([A-Za-z0-9_]+))`)

func plainByte(ch byte) bool {
	return ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || strings.IndexByte("_./-,:@%+", ch) >= 0
}

// pieceEnds reports the end of a word or a redirect before rest.
func pieceEnds(rest string) bool { return strings.IndexByte(" \t\n;|&", rest[0]) >= 0 }

// plainRedirect reads the redirect that text starts with: the file it writes,
// "" for one to another stream, and its length, 0 for any other form.
func plainRedirect(text string) (file string, n int) {
	for _, stream := range []string{"2>&1", ">&2"} {
		if rest, ok := strings.CutPrefix(text, stream); ok && pieceEnds(rest) {
			return "", len(stream)
		}
	}
	name := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(text, "2"), ">"), ">")
	name = strings.TrimLeft(name, " \t")
	rest := strings.TrimLeftFunc(name, func(r rune) bool { return r < 0x80 && plainByte(byte(r)) && !strings.ContainsRune(",:@%+", r) })
	if len(rest) == len(name) || !pieceEnds(rest) {
		return "", 0
	}
	return name[:len(name)-len(rest)], len(text) - len(rest)
}

// plainQuoted reads the quoted text, or the $? of an echo, that text starts
// with: what the command gets of it, and its length, 0 for any other form.
func plainQuoted(text string, echo bool) (value string, n int) {
	if text[0] == '\'' {
		value, _, closed := strings.Cut(text[1:], "'")
		if !closed {
			return "", 0
		}
		return value, len(value) + 2
	}
	var got strings.Builder
	for i := strings.Index(text[:1], `"`) + 1; i < len(text); i++ {
		switch ch := text[i]; {
		case ch == '"':
			return got.String(), i + 1
		case ch == '$':
			// zsh would read a [ or a : after it as a part of it.
			if !echo || !strings.HasPrefix(text[i:], "$?") || i+2 < len(text) && strings.IndexByte("\" \t\n;", text[i+2]) < 0 {
				return "", 0
			}
			got.WriteByte('0')
			if i++; text[0] == '$' {
				return got.String(), 2
			}
		case ch == '`', ch == '\\' && strings.HasPrefix(text[i:], "\\\n"):
			return "", 0
		default:
			if ch == '\\' && i+1 < len(text) {
				i++
				if strings.IndexByte("\"\\$`", text[i]) < 0 {
					got.WriteByte('\\')
				}
			}
			got.WriteByte(text[i])
		}
	}
	return "", 0
}
