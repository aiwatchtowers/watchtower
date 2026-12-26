package watchman

import (
	"regexp"
	"slices"
	"strings"
)

var (
	openCall  = regexp.MustCompile(`(?:([\w)\]"'])\s*\.\s*)?\bopen\(`)
	openOwner = regexp.MustCompile(`(?:^|[^\w.])(?:io|codecs|gzip|bz2|lzma|fs|File)\s*\.\s*open\($`)
	readMode  = regexp.MustCompile(`^["'][rbtU]+["']$`)
	keyword   = regexp.MustCompile(`^(\w+)\s*=[^=]`)
)

// maxOpenArgs bounds the arguments of one open( that are read.
const maxOpenArgs = 512

// withoutReads is code with each open( that only reads renamed: one with no
// mode, or a literal mode without w, a, x or +. A mode that cannot be seen
// may write.
func withoutReads(text string) string {
	if !strings.Contains(text, "open(") {
		return text
	}
	var out strings.Builder
	at := 0
	for _, m := range openCall.FindAllStringIndex(text, -1) {
		args, ok := callArgs(text[m[1]:min(len(text), m[1]+maxOpenArgs)])
		// Path(p).open(mode) names no file; io.open(p, mode) and open(p, mode) do.
		mode := 1
		if strings.Contains(text[m[0]:m[1]], ".") && !openOwner.MatchString(text[max(0, m[1]-24):m[1]]) {
			mode = 0
		}
		if ok && readsOnly(args, mode) {
			out.WriteString(text[at:m[1]-len("open(")] + "read(")
			at = m[1]
		}
	}
	return out.String() + text[at:]
}

// readsOnly judges the arguments of an open whose mode is argument number
// mode.
func readsOnly(args []string, mode int) bool {
	return !slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "*") }) &&
		!slices.ContainsFunc(args, func(a string) bool {
			i := slices.Index(args, a)
			if k := keyword.FindStringSubmatch(a); k != nil {
				return k[1] == "mode" && !readMode.MatchString(strings.TrimSpace(a[strings.Index(a, "=")+1:]))
			}
			return i == mode && !readMode.MatchString(a)
		})
}

// callArgs splits what follows a ( into the call's arguments; ok is false
// without its ).
func callArgs(text string) (args []string, ok bool) {
	text = strings.ReplaceAll(text, `\`, "") // quotes escaped for the shell
	depth, from := 0, 0
	var quote byte
	add := func(to int) {
		if a := strings.TrimSpace(text[from:to]); a != "" {
			args = append(args, a)
		}
		from = to + 1
	}
	for i := 0; i < len(text); i++ {
		switch ch := text[i]; {
		case quote != 0:
			if ch == quote {
				quote = 0
			}
		case ch == '"' || ch == '\'' || ch == '`':
			quote = ch
		case strings.IndexByte("([{", ch) >= 0:
			depth++
		case ch == ')' && depth == 0:
			add(i)
			return args, true
		case strings.IndexByte(")]}", ch) >= 0:
			depth--
		case ch == ',' && depth == 0:
			add(i)
		}
	}
	return nil, false
}
