// Package shellread reads a shell command line the way Watchman's hard
// limits and the chat permission gate need: split into commands, words
// unquoted, shapes it cannot see into marked hidden.
package shellread

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// Command is one command of a line: its words with quotes removed, and
// whether its text holds shell syntax this reader does not follow.
type Command struct {
	Words  []string
	Hidden bool
}

// Part is one command of a line, as raw text (quotes kept), and the
// separator before it.
type Part struct{ Text, Sep string }

// Split reads line into its commands. ok is false for text that cannot be
// read (an unterminated quote).
func Split(line string) (parts []Command, ok bool) {
	for _, p := range SplitCommands(line) {
		words, wok := SplitWords(p.Text)
		if !wok {
			return nil, false
		}
		parts = append(parts, Command{Words: words, Hidden: HiddenText(p.Text)})
	}
	return parts, true
}

// extraWrappers are programs that run another command and are not in
// Wrappers (shells, eval, builtins that execute their operand).
var extraWrappers = []string{"sh", "bash", "zsh", "dash", "ksh", "fish", "eval", "env", "xargs", "sudo", "doas", "nohup", "time",
	"exec", "command", "builtin", "source", ".", "nice", "timeout", "caffeinate", "stdbuf", "xcrun", "setsid"}

func isWrapper(prog string) bool {
	_, ok := Wrappers[prog]
	return ok || slices.Contains(extraWrappers, prog)
}

var literalProgram = regexp.MustCompile(`^[A-Za-z0-9._/+-]+$`)

// plainText reports a line made only of literal characters: ASCII blanks
// only, no newline or backslash, and outside plain single quotes none of
// $ ` ( ) { } ; & | < > # ! * ? [ ] ~ (inside double quotes none of $ ` \).
func plainText(line string) bool {
	var quote byte
	for i := 0; i < len(line); i++ {
		ch := line[i]
		switch {
		case ch >= 0x80 || ch < 0x20 && ch != '\t', ch == 0x7f:
			return false // non-ASCII (Unicode blanks) or a control character, newline included
		case quote == '\'':
			if ch == '\'' {
				quote = 0
			}
		case ch == '\\' || ch == '$' || ch == '`':
			return false
		case quote == '"':
			if ch == '"' {
				quote = 0
			}
		case ch == '"' || ch == '\'':
			quote = ch
		case strings.IndexByte("(){};&|<>#!*?[]~", ch) >= 0:
			return false
		}
	}
	return quote == 0
}

// Simple reports a line that is exactly one plain command with a literal
// program word: an allowlist, so anything the reader cannot place is false.
func Simple(line string) (Command, bool) {
	if !plainText(line) {
		return Command{}, false
	}
	parts, ok := Split(line)
	if !ok || len(parts) != 1 || parts[0].Hidden || len(parts[0].Words) == 0 {
		return Command{}, false
	}
	c := parts[0]
	raw := strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == '\t' })
	if len(raw) == 0 || raw[0] != c.Words[0] || !literalProgram.MatchString(raw[0]) {
		return Command{}, false
	}
	for _, w := range raw { // zsh =cmd expansion; NAME= is refused by literalProgram
		if strings.HasPrefix(w, "=") {
			return Command{}, false
		}
	}
	// Case folded: on a case-insensitive volume BASH runs bash.
	if isWrapper(strings.ToLower(path.Base(raw[0]))) {
		return Command{}, false
	}
	return c, true
}

// Wrappers maps each wrapper program to the options that take an operand
// (the macOS BSD and GNU man pages together).
var Wrappers = map[string]map[string]bool{
	"sudo": {"-a": true, "-c": true, "-u": true, "-g": true, "-p": true, "-r": true, "-t": true, "-C": true, "-D": true, "-R": true, "-T": true, "-U": true,
		"--auth-type": true, "--login-class": true, "--user": true, "--group": true, "--prompt": true, "--role": true, "--type": true,
		"--close-from": true, "--chdir": true, "--chroot": true, "--command-timeout": true, "--other-user": true},
	"command": {},
	"time":    {"-f": true, "-o": true, "--format": true, "--output": true},
	"nohup":   {},
	"env": {"-a": true, "-u": true, "-C": true, "-S": true, "-L": true, "-P": true, "-U": true, "--argv0": true, "--unset": true, "--chdir": true,
		"--split-string": true},
	"exec": {"-a": true},
	"nice": {"-n": true, "--adjustment": true},
	// timeout's command follows a duration as well (stripWrappers).
	"timeout":    {"-s": true, "-k": true, "--signal": true, "--kill-after": true},
	"caffeinate": {"-t": true, "-w": true},
	"doas":       {"-a": true, "-u": true, "-C": true},
	"stdbuf":     {"-i": true, "-o": true, "-e": true, "--input": true, "--output": true, "--error": true},
	"xcrun":      {"--sdk": true, "-sdk": true, "--toolchain": true, "-toolchain": true},
	"xargs": {"-a": true, "-d": true, "-E": true, "-I": true, "-J": true, "-L": true, "-n": true, "-P": true, "-R": true, "-s": true, "-S": true,
		"--max-args": true, "--max-procs": true, "--max-chars": true, "--delimiter": true, "--arg-file": true, "--process-slot-var": true},
}

// compoundStarts are the first words of shell syntax this reader does not
// follow (subshells, groups, negation, the bodies of if/for/while).
var compoundStarts = map[string]bool{"(": true, "{": true, "!": true, "then": true, "do": true, "else": true, "elif": true, "function": true}

// SplitCommands splits a command line on ; && || | and newlines outside
// quotes. A comment (a # at the start of a word, outside quotes) is dropped
// up to its newline first, so a quote or separator inside it counts for
// nothing. Quotes and backslashes are kept for SplitWords.
func SplitCommands(line string) []Part {
	var out []Part
	var cur strings.Builder
	sep := ""
	var quote byte
	wordStart := true // the previous byte ended a word, outside quotes
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if quote == 0 && ch == '#' && wordStart {
			nl := strings.IndexByte(line[i:], '\n')
			if nl < 0 {
				break
			}
			i += nl // the comment's newline
			ch = '\n'
		}
		// A backslash-newline outside quotes is a line continuation: it
		// leaves wordStart as it was.
		if quote == 0 && ch == '\\' && i+1 < len(line) && line[i+1] == '\n' {
			cur.WriteString("\\\n")
			i++
			continue
		}
		wordStart = quote == 0 && strings.IndexByte(" \t\r\n;&|()", ch) >= 0
		switch {
		case quote == '\'':
			if ch == '\'' {
				quote = 0
			}
		case ch == '\\' && i+1 < len(line):
			cur.WriteByte(ch)
			i++
			ch = line[i]
		case quote == '"':
			if ch == '"' {
				quote = 0
			}
		case ch == '\'' || ch == '"':
			quote = ch
		default:
			next := ""
			switch {
			case strings.HasPrefix(line[i:], "&&"):
				next = "&&"
			case strings.HasPrefix(line[i:], "||"):
				next = "||"
			case ch == ';' || ch == '|' || ch == '\n':
				next = line[i : i+1]
			}
			if next != "" {
				out = append(out, Part{cur.String(), sep})
				cur.Reset()
				sep = next
				i += len(next) - 1
				continue
			}
		}
		cur.WriteByte(ch)
	}
	return append(out, Part{cur.String(), sep})
}

// SplitWords splits a command on blanks the way a POSIX shell does: quotes
// are removed, outside quotes \x is a literal x, inside double quotes \
// escapes only " \ $ and backtick, inside single quotes nothing escapes.
// ok is false for an unterminated quote: the command cannot be read.
func SplitWords(text string) (words []string, ok bool) {
	spans, ok := SplitSpans(text)
	for _, s := range spans {
		words = append(words, s.Text)
	}
	return words, ok
}

// Span is one word as SplitWords reads it and its place in the raw text:
// text[Start:End] holds the word with its quotes.
type Span struct {
	Text       string
	Start, End int
}

// SplitSpans is SplitWords with each word's place in text.
func SplitSpans(text string) (words []Span, ok bool) {
	var cur strings.Builder
	var quote byte
	start := -1 // the word's first byte; -1 between words
	begin := func(i int) {
		if start < 0 {
			start = i
		}
	}
	flush := func(end int) {
		if start >= 0 {
			words = append(words, Span{cur.String(), start, end})
		}
		cur.Reset()
		start = -1
	}
	for i := 0; i < len(text); i++ {
		ch := text[i]
		switch {
		case quote == '\'':
			if ch == '\'' {
				quote = 0
			} else {
				cur.WriteByte(ch)
			}
		case ch == '\\' && i+1 < len(text) && (quote == 0 || strings.IndexByte("\"\\$`\n", text[i+1]) >= 0):
			i++
			if text[i] != '\n' { // backslash-newline is a line continuation
				begin(i - 1)
				cur.WriteByte(text[i])
			}
		case quote == '"':
			if ch == '"' {
				quote = 0
			} else {
				cur.WriteByte(ch)
			}
		case ch == '"' || ch == '\'':
			begin(i)
			quote = ch
		case ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n':
			flush(i)
		default:
			begin(i)
			cur.WriteByte(ch)
		}
	}
	if quote != 0 {
		return nil, false
	}
	flush(len(text))
	return words, true
}

// HiddenText reports shell syntax in one command's raw text (quotes kept)
// that this reader does not follow: a compound start (a subshell, a group,
// negation, an if/for/while body) as the first word, or — outside single
// quotes, where everything is literal — a command substitution ($( or a
// backtick, also inside double quotes), a here-string <<< or a lone &
// sending a job to the background (not &&, 2>&1, &> or >&2, and not inside
// any quotes). It reads the text before the wrappers are stripped, so an
// assignment's substitution (x=$(...)) is seen too.
func HiddenText(text string) bool {
	if f := strings.Fields(text); len(f) > 0 && (compoundStarts[f[0]] || strings.HasPrefix(f[0], "(") ||
		strings.Contains(f[0], "()") || (len(f) > 1 && strings.HasPrefix(f[1], "()"))) {
		return true // a subshell, a group, a body, a function definition
	}
	var quote byte
	redirect := -1 // where the last > or < is that is neither quoted nor escaped
	for i := 0; i < len(text); i++ {
		ch := text[i]
		switch {
		case quote == '\'':
			if ch == '\'' {
				quote = 0
			}
			continue
		case ch == '\\':
			i++ // escaped: literal
			continue
		case ch == '`' || (ch == '$' && i+1 < len(text) && text[i+1] == '('):
			return true
		case quote == '"':
			if ch == '"' {
				quote = 0
			}
			continue
		case ch == '\'' || ch == '"':
			quote = ch
			continue
		case strings.HasPrefix(text[i:], "<<<"):
			return true
		case ch == '>' || ch == '<':
			redirect = i
		case ch == '&':
			switch {
			case i+1 < len(text) && text[i+1] == '&':
				i++
			case i+1 < len(text) && text[i+1] == '>', redirect >= 0 && redirect == i-1:
			default:
				return true
			}
		}
	}
	return false
}
