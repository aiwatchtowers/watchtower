// Package shellread reads a shell command line the way Watchman's hard
// limits and the chat permission gate need: split into commands, words
// unquoted, shapes it cannot see into marked hidden.
package shellread

import (
	"path"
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

// wrapperWords are programs that run another command or a string as a
// command: a rule over their text would cover what they run.
var wrapperWords = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true,
	"eval": true, "env": true, "xargs": true, "sudo": true, "doas": true,
	"nohup": true, "time": true, "exec": true, "command": true,
}

// Simple reports a line that is exactly one plain command: no separator,
// redirection, subshell, substitution, background job, leading assignment
// or wrapper. Anything else returns false.
func Simple(line string) (Command, bool) {
	line = strings.TrimSpace(line)
	parts, ok := Split(line)
	if !ok || len(parts) != 1 {
		return Command{}, false
	}
	c := parts[0]
	if c.Hidden || len(c.Words) == 0 || redirects(line) {
		return Command{}, false
	}
	first := c.Words[0]
	if i := strings.Index(first, "="); i > 0 && !strings.ContainsAny(first[:i], "/-") {
		return Command{}, false
	}
	if wrapperWords[path.Base(first)] {
		return Command{}, false
	}
	return c, true
}

// redirects reports an unquoted, unescaped < or > (a redirection or a
// process substitution).
func redirects(text string) bool {
	var quote byte
	for i := 0; i < len(text); i++ {
		ch := text[i]
		switch {
		case quote == '\'':
			if ch == '\'' {
				quote = 0
			}
		case ch == '\\':
			i++
		case quote == '"':
			if ch == '"' {
				quote = 0
			}
		case ch == '\'' || ch == '"':
			quote = ch
		case ch == '<' || ch == '>':
			return true
		}
	}
	return false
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
	var cur strings.Builder
	var quote byte
	has := false
	flush := func() {
		if has || cur.Len() > 0 {
			words = append(words, cur.String())
		}
		cur.Reset()
		has = false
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
				cur.WriteByte(text[i])
				has = true
			}
		case quote == '"':
			if ch == '"' {
				quote = 0
			} else {
				cur.WriteByte(ch)
			}
		case ch == '"' || ch == '\'':
			quote, has = ch, true
		case ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n':
			flush()
		default:
			cur.WriteByte(ch)
		}
	}
	if quote != 0 {
		return nil, false
	}
	flush()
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
		case ch == '&':
			switch {
			case i+1 < len(text) && text[i+1] == '&':
				i++
			case i+1 < len(text) && text[i+1] == '>', i > 0 && (text[i-1] == '>' || text[i-1] == '<'):
			default:
				return true
			}
		}
	}
	return false
}
