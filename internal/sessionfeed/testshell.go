package sessionfeed

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/shellread"
)

// shellFacts is what one shell call shows of a test run and of the tree it
// wrote.
type shellFacts struct {
	runs bool
	dir  string // where its runners worked; "" = not told, or not one place
	// before are the paths written up to the first runner, its own pipeline
	// included, after those written later. A command without a runner has
	// them all in before.
	before, after []string
}

var (
	heredocRe   = regexp.MustCompile(`(?:^|[^<])<<-?\s*\\?(?:'([^'\n]+)'|"([^"\n]+)"|([A-Za-z_]\w*))`)
	bodyStartRe = regexp.MustCompile(`^(?:(?:if|then|elif|else|while|until|do|!|\{)\s+)+`)
	assignRe    = regexp.MustCompile(`^[A-Za-z_]\w*=`)
	redirectRe  = regexp.MustCompile(`^(?:\d|&)?>>?\|?([^>&=].*)?$`)
	inPlaceRe   = regexp.MustCompile(`^(?:-[A-Za-z]*i|--in-place)`)
)

// readShell follows command from cwd. It knows cd, git -C and the like, the
// git commands that write the tree, sed -i, and a > or a heredoc into a file.
func readShell(command, cwd string) shellFacts {
	var f shellFacts
	var outer []string // the directories around the open subshells
	at, started, inFirst := cwd, false, false
	for _, part := range shellread.SplitCommands(dropHeredocs(command)) {
		if part.Sep != "|" {
			inFirst = false
		}
		text := strings.TrimSpace(part.Text)
		for {
			text = bodyStartRe.ReplaceAllString(text, "")
			rest, ok := strings.CutPrefix(text, "(")
			if !ok {
				break
			}
			outer, text = append(outer, at), strings.TrimSpace(rest)
		}
		closes := 0
		for strings.HasSuffix(text, ")") && strings.Count(text, ")") > strings.Count(text, "(") {
			text = strings.TrimSpace(strings.TrimSuffix(text, ")"))
			closes++
		}
		words, readable := shellread.SplitWords(text)
		words = program(words)
		if m := testRunRe.FindStringIndex(text); m != nil && m[0] == 0 {
			dir := ""
			if readable {
				dir = flagDir(at, words)
			}
			if !started {
				f.runs, f.dir, started, inFirst = true, dir, true, true
			} else if dir != f.dir {
				f.dir = ""
			}
		}
		if len(words) > 0 {
			switch words[0] {
			case "cd", "pushd":
				at = cdTarget(at, words[1:])
			case "popd":
				at = ""
			default:
				if started && !inFirst {
					f.after = append(f.after, writes(at, words)...)
				} else {
					f.before = append(f.before, writes(at, words)...)
				}
			}
		}
		for ; closes > 0 && len(outer) > 0; closes-- {
			at, outer = outer[len(outer)-1], outer[:len(outer)-1]
		}
	}
	return f
}

// dropHeredocs takes the bodies of the heredocs out: they are text, not
// commands.
func dropHeredocs(command string) string {
	if !strings.Contains(command, "<<") {
		return command
	}
	lines := strings.Split(command, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		out = append(out, lines[i])
		for _, m := range heredocRe.FindAllStringSubmatch(lines[i], -1) {
			end := slices.IndexFunc(lines[i+1:], func(l string) bool { return strings.TrimLeft(l, "\t") == m[1]+m[2]+m[3] })
			if end >= 0 {
				i += end + 1
			}
		}
	}
	return strings.Join(out, "\n")
}

// program drops the assignments and wrappers in front of a command's program.
func program(words []string) []string {
	for len(words) > 0 {
		switch w := words[0]; {
		case assignRe.MatchString(w), w == "env", w == "time", w == "command", w == "sudo", w == "nohup":
			words = words[1:]
		case w == "timeout" && len(words) > 1:
			words = words[2:]
		default:
			return words
		}
	}
	return nil
}

// under is path from dir, as a file tool names it; "" when neither tells.
func under(dir, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, path)
}

// shellPath is under for a shell word; "" when the shell would expand it.
func shellPath(dir, word string) string {
	if word == "~" || strings.HasPrefix(word, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		return filepath.Join(home, word[1:])
	}
	if strings.HasPrefix(word, "~") || strings.ContainsAny(word, "$`*?{") {
		return ""
	}
	return under(dir, word)
}

func cdTarget(at string, args []string) string {
	for _, a := range args {
		switch {
		case a == "-":
			return ""
		case strings.HasPrefix(a, "-"), a == "":
		default:
			return shellPath(at, a)
		}
	}
	return shellPath(at, "~")
}

// flagDir is the directory a program is told to work in, else at.
func flagDir(at string, words []string) string {
	for i, w := range words {
		for _, flag := range []string{"-C", "--directory", "--prefix", "--package-path", "--project-directory"} {
			if v, ok := strings.CutPrefix(w, flag+"="); ok {
				return shellPath(at, v)
			}
			if w == flag && i+1 < len(words) {
				return shellPath(at, words[i+1])
			}
		}
	}
	return at
}

var gitWrites = map[string]bool{"merge": true, "rebase": true, "pull": true, "cherry-pick": true, "revert": true,
	"reset": true, "apply": true, "stash": true}

// writes are the paths one command plainly writes.
func writes(at string, words []string) []string {
	var out []string
	if filepath.Base(words[0]) == "git" {
		args := words[1:]
		for len(args) > 0 && strings.HasPrefix(args[0], "-") {
			if (args[0] == "-C" || args[0] == "-c") && len(args) > 1 {
				if args[0] == "-C" {
					at = shellPath(at, args[1])
				}
				args = args[1:]
			}
			args = args[1:]
		}
		if len(args) > 0 && gitWrites[args[0]] && (args[0] != "stash" || len(args) > 1 && (args[1] == "pop" || args[1] == "apply")) {
			out = append(out, at)
		}
	}
	if i := slices.IndexFunc(words, func(w string) bool { return w == "sed" || w == "gsed" }); i >= 0 && slices.ContainsFunc(words[i+1:], inPlaceRe.MatchString) {
		out = append(out, sedFiles(at, words[i+1:])...)
	}
	heredoc := slices.ContainsFunc(words, func(w string) bool { return strings.HasPrefix(w, "<<") })
	for i, w := range words {
		if m := redirectRe.FindStringSubmatch(w); m != nil {
			if m[1] == "" && i+1 < len(words) {
				m[1] = words[i+1]
			}
			if m[1] != "" {
				out = append(out, shellPath(at, m[1]))
			}
		}
		if i > 0 && words[0] == "tee" && heredoc && !strings.HasPrefix(w, "-") && !strings.ContainsAny(w, "<>") {
			out = append(out, shellPath(at, w))
		}
	}
	return out
}

// sedFiles are the files a sed -i edits; the directory itself when they are
// not named (find -exec, xargs, a pattern).
func sedFiles(at string, args []string) []string {
	var out []string
	script := false // given by -e or -f
	var plain []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-e", a == "-f":
			script = true
			i++
		case a == "", a == ";", a == "+", strings.HasPrefix(a, "-"):
		case strings.HasPrefix(a, ">"), strings.HasPrefix(a, "2>"), strings.HasPrefix(a, "<"):
			i = len(args)
		default:
			plain = append(plain, a)
		}
	}
	if !script && len(plain) > 0 {
		plain = plain[1:]
	}
	for _, p := range plain {
		path := shellPath(at, p)
		if path == "" && !strings.EqualFold(filepath.Ext(p), ".md") {
			path = at
		}
		out = append(out, path)
	}
	if len(plain) == 0 {
		out = append(out, at)
	}
	return out
}
