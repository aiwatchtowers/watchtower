package watchmanact

import (
	"regexp"
	"strings"
)

// withoutDescription is a stored shell command without the description the
// permission-wait hook puts below it, each line a "# " comment: nothing runs
// it. The row does not say where the command ends, and a quote, an expansion
// or a heredoc still open there makes such a line a part of the command. So
// the text stays whole unless what is left of it is complete
// (completeCommand) and the lines below hold nothing that could end or start
// shell text.
func withoutDescription(summary string) string {
	command := summary
	for {
		at := strings.LastIndexByte(command, '\n')
		if at < 0 || !strings.HasPrefix(command[at+1:], "# ") {
			break
		}
		command = command[:at]
	}
	if strings.ContainsAny(summary[len(command):], "});&|'\"$`\\") || !completeCommand(command) {
		return summary
	}
	return command
}

// heredocOpener is a heredoc's << with a plain or quoted delimiter and the end
// of that word.
var heredocOpener = regexp.MustCompile(`^<<(-?)[ \t]*(?:'(\w+)'|"(\w+)"|\\?(\w+))(?:[\s;&|)>]|$)`)

// completeCommand reports a shell text that ends outside every quote,
// expansion, parenthesis, heredoc and continued line. It follows them itself
// and says no to any form it is not sure of ($'…', a quote inside ${…}, a
// case pattern's lone parenthesis).
func completeCommand(text string) bool {
	r := openReader{text: text}
	for r.at < len(text) {
		if !r.step() {
			return false
		}
	}
	return len(r.open) == 0 && len(r.heredocs) == 0
}

// openReader is completeCommand's place in the text.
type openReader struct {
	text string
	at   int
	// open are the enclosing openers, the innermost last: a double quote, a
	// parenthesis, a backquote, or { for ${.
	open     []byte
	heredocs []heredoc // begun on this line, their bodies below it
}

type heredoc struct {
	delim string
	tabs  bool // <<- strips the tabs in front of the closing line
	plain bool // no quotes: a backslash at a line's end joins the next one
}

func (r *openReader) in() byte {
	if len(r.open) == 0 {
		return 0
	}
	return r.open[len(r.open)-1]
}

func (r *openReader) enter(opener byte, width int) bool {
	r.open = append(r.open, opener)
	r.at += width
	return true
}

func (r *openReader) leave() bool {
	r.open = r.open[:len(r.open)-1]
	r.at++
	return true
}

// step reads one element; false = not sure where it ends.
func (r *openReader) step() bool {
	ch, rest, in := r.text[r.at], r.text[r.at:], r.in()
	switch {
	case ch == '\\':
		r.at += 2
		if len(rest) > 2 && rest[2] == '#' {
			r.at++                 // in the middle of a word, no comment
			return rest[1] != '\n' // it may or may not start one there
		}
		return len(rest) > 1
	case strings.HasPrefix(rest, "$("):
		return r.enter('(', 2)
	case strings.HasPrefix(rest, "${"):
		return r.enter('{', 2)
	case ch == '`' && in == '`':
		return r.leave()
	case ch == '`':
		return !strings.Contains(string(r.open), "`") && r.enter('`', 1)
	case ch == '\n' && len(r.heredocs) > 0:
		return in != '"' && in != '{' && r.skipHeredocs()
	case in == '"' && ch == '"', in == '{' && ch == '}', in == '(' && ch == ')':
		return r.leave()
	case in == '{':
		r.at++
		return ch != '"' && ch != '\''
	case in == '"':
		r.at++
		return true
	case ch == '"':
		return r.enter('"', 1)
	case ch == '\'':
		end := strings.IndexByte(rest[1:], '\'')
		dollar := r.at > 0 && r.text[r.at-1] == '$'
		r.at += end + 2
		return end >= 0 && !dollar
	case ch == '(':
		return r.enter('(', 1)
	case ch == ')':
		return false
	case ch == '#':
		return r.comment()
	case strings.HasPrefix(rest, "<<<"):
		r.at += 3
		return true
	case strings.HasPrefix(rest, "<<"):
		return r.heredoc(rest)
	}
	r.at++
	return true
}

// comment skips a # that starts a word, with its line.
func (r *openReader) comment() bool {
	if r.at > 0 {
		switch before := r.text[r.at-1]; {
		case strings.IndexByte("`)<>", before) >= 0:
			return false // a word's start or its middle
		case strings.IndexByte(" \t\r\n;&|(", before) < 0:
			r.at++
			return true
		}
	}
	if nl := strings.IndexByte(r.text[r.at:], '\n'); nl >= 0 {
		r.at += nl
	} else {
		r.at = len(r.text)
	}
	return true
}

func (r *openReader) heredoc(rest string) bool {
	m := heredocOpener.FindStringSubmatch(rest)
	if m == nil {
		return false
	}
	r.heredocs = append(r.heredocs, heredoc{delim: m[2] + m[3] + m[4], tabs: m[1] != "", plain: m[4] != ""})
	word := strings.TrimRight(m[0], " \t\r\n;&|)>")
	r.at += len(word)
	return true
}

// skipHeredocs goes from the end of a line behind the closing lines of the
// heredocs it began.
func (r *openReader) skipHeredocs() bool {
	for _, h := range r.heredocs {
		for closed := false; !closed; {
			nl := strings.IndexByte(r.text[r.at:], '\n')
			if nl < 0 {
				return false
			}
			r.at += nl + 1
			line, _, _ := strings.Cut(r.text[r.at:], "\n")
			if h.tabs {
				line = strings.TrimLeft(line, "\t")
			}
			if h.plain && strings.HasSuffix(line, "\\") {
				return false
			}
			closed = line == h.delim
		}
	}
	r.heredocs = nil
	// The closing line itself is no command.
	if nl := strings.IndexByte(r.text[r.at:], '\n'); nl >= 0 {
		r.at += nl
	} else {
		r.at = len(r.text)
	}
	return true
}
