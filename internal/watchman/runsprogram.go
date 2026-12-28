package watchman

import (
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/shellread"
)

// RunsProgram reports a shell command that may run one of programs. A command
// that names none of them does not. One that does is taken to run it unless
// every command of the call is on a closed table (mentionRows) of commands
// that run nothing named in their words or input. One command that is not, or
// anything this reader does not follow, and the whole call counts as a run.
//
// Not seen: a name the shell or a program puts together, a copy or an alias
// from an earlier call, a file that starts it, and what the table's commands
// run by themselves: tests, git's hooks, and the programs of git's settings.
func RunsProgram(command string, programs []string) bool {
	return len(programs) > 0 && namesAny(command, programs) && !onlyMentions(command)
}

// namesAny reports a text with one of names in it, quotes, backslashes and
// expansions that may be empty taken out, and braces expanded in a text of
// ordinary length. A longer name (name.rs, names) is another one.
func namesAny(text string, names []string) bool {
	var made strings.Builder
	made.WriteString(unquoted(text))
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
	"go test":    repoCommands["go test"],
	"cargo test": options(`-p: --package --workspace --lib --bin --bins --test --tests --doc --release --features --all-features
		--no-default-features --no-run --no-fail-fast -q --quiet -v --verbose -j: --jobs --locked --offline
		--nocapture --exact --ignored --include-ignored --skip --test-threads --show-output`),
}

// mentionRow reports a command, written directly, of the table. runs says that
// it may start files of the work folder, logs that what it prints is its own
// report, so a log of it is no file that another command starts.
func mentionRow(w []string) (ok, runs, logs bool) {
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
	logs = key == "go test" || key == "cargo test" || key == "git commit"
	return ok && known.allow(args), logs || w[0] == "git", logs
}

// commitText is an option that gives a commit its message.
var commitText = regexp.MustCompile(`^(?:-[asqn]*[mF]|--(?:message|file)(?:=|$)|--no-edit$)`)

// onlyMentions reports a call of mentionRows alone, all of its words literal.
// Its pipes, heredocs and redirects then lead to no program that could run a
// text, but for a file one command writes and another one starts: a test, a
// hook. So beside a command that may start one only a log is written.
func onlyMentions(call string) bool {
	if len(call) > maxCommandBytes || strings.ContainsAny(call, "\r\x00") {
		return false
	}
	text := plainHeredoc(call)
	if cut, ok := heredocBodiesCut(text); ok {
		text = cut
	} else if unquotedHeredoc(text) {
		return false
	}
	runners, writers, runningWriters := 0, 0, 0
	for _, p := range shellread.SplitCommands(text) {
		if strings.TrimSpace(p.Text) == "" {
			continue
		}
		part := p.Text
		if echoes.MatchString(part) {
			part = exitCode.ReplaceAllString(part, "0$1")
		}
		if shellread.HiddenText(part) || unquotedAny(part, "()") || !literalText(part) {
			return false
		}
		outs, _, rest := redirects(part)
		words, ok := shellread.SplitWords(rest)
		if !ok || len(words) == 0 {
			return false
		}
		outs, written := shellread.SplitWords(strings.Join(outs, " "))
		ok, runs, logs := mentionRow(words)
		if !ok || !written || gitDirWord(outs, false) || words[0] == "cd" && gitDirWord(words, false) {
			return false
		}
		if runs {
			runners++
		}
		if slices.ContainsFunc(outs, func(f string) bool { return f != "/dev/null" && !(logs && logName.MatchString(f)) }) {
			writers++
			if runs {
				runningWriters++
			}
		}
	}
	return writers == 0 || runners == 0 || writers == 1 && runners == 1 && runningWriters == 1
}

var (
	echoes = regexp.MustCompile(`^\s*echo\s`)
	// exitCode is $? with nothing after it that zsh reads as a part of it.
	exitCode = regexp.MustCompile(`\$\?(["\s]|$)`)
	logName  = regexp.MustCompile(`(?:^|[/._-])(?:log|txt|out)$`)
)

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
