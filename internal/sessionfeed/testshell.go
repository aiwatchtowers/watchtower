package sessionfeed

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
	patched       bool // an apply_patch command is among them, its files known
}

var (
	heredocRe   = regexp.MustCompile(`(^|[^<])<<-?\s*\\?(?:'([^'\n]+)'|"([^"\n]+)"|([A-Za-z_]\w*))`)
	bodyStartRe = regexp.MustCompile(`^(?:(?:if|then|elif|else|while|until|do|!|\{)\s+)+`)
	assignRe    = regexp.MustCompile(`^[A-Za-z_]\w*=`)
	redirectRe  = regexp.MustCompile(`^(?:\d|&)?>>?\|?([^>&=].*)?$`)
	inPlaceRe   = regexp.MustCompile(`^(?:-[A-Za-z]*i|--in-place)`)
)

// readShell follows command from cwd. It knows cd, git -C and the like, the
// git commands that write the tree, sed -i, apply_patch, a > or a heredoc into
// a file, and an inline script that writes files.
func readShell(command, cwd string) shellFacts {
	var f shellFacts
	var outer []string // the directories around the open subshells
	at, started, inFirst := cwd, false, false
	command, bodies := cutHeredocs(command)
	for _, part := range shellread.SplitCommands(command) {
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
		for i, w := range words {
			if n, ok := strings.CutPrefix(w, "<<\x00"); ok {
				if n, err := strconv.Atoi(n); err == nil && n < len(bodies) {
					words[i] = "<<" + bodies[n]
				}
			}
		}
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
				paths := writes(at, words)
				f.patched = f.patched || words[0] == "apply_patch" && len(paths) > 0 && !slices.Contains(paths, "")
				if started && !inFirst {
					f.after = append(f.after, paths...)
				} else {
					f.before = append(f.before, paths...)
				}
			}
		}
		for ; closes > 0 && len(outer) > 0; closes-- {
			at, outer = outer[len(outer)-1], outer[:len(outer)-1]
		}
	}
	return f
}

// cutHeredocs takes the bodies of the heredocs out: they are text, not
// commands. <<E becomes <<, a NUL and the index of its body.
func cutHeredocs(command string) (rest string, bodies []string) {
	if !strings.Contains(command, "<<") {
		return command, nil
	}
	lines := strings.Split(command, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		next := i + 1
		out = append(out, heredocRe.ReplaceAllStringFunc(lines[i], func(open string) string {
			m := heredocRe.FindStringSubmatch(open)
			end := slices.IndexFunc(lines[next:], func(l string) bool { return strings.TrimLeft(l, "\t") == m[2]+m[3]+m[4] })
			if end < 0 {
				return open
			}
			bodies = append(bodies, strings.Join(lines[next:next+end], "\n"))
			next += end + 1
			return m[1] + "<<\x00" + strconv.Itoa(len(bodies)-1)
		}))
		i = next - 1
	}
	return strings.Join(out, "\n"), bodies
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

var (
	dryRunRe   = regexp.MustCompile(`^(?:--dry-run|-[dfiqxX]*n[a-zA-Z]*)$`)
	stagedRe   = regexp.MustCompile(`^(?:--staged|-W?S)$`)
	worktreeRe = regexp.MustCompile(`^(?:--worktree|-[a-zA-Z]*W[a-zA-Z]*)$`)
)

// gitWrites reports whether a git command changes the files of the tree.
func gitWrites(args []string) bool {
	if len(args) == 0 {
		return false
	}
	has := func(flag *regexp.Regexp) bool { return slices.ContainsFunc(args, flag.MatchString) }
	switch args[0] {
	case "merge", "rebase", "pull", "cherry-pick", "revert", "apply", "am":
		return true
	case "clean":
		return !has(dryRunRe)
	case "reset":
		return !slices.Contains(args, "--soft")
	case "restore":
		return !has(stagedRe) || has(worktreeRe)
	case "checkout", "switch": // a new branch where the tree stands changes nothing
		return len(args) != 3 || args[1] != "-b" && args[1] != "-c"
	case "stash":
		return len(args) == 1 || !slices.Contains([]string{"list", "show", "drop", "clear"}, args[1])
	}
	return false
}

var (
	interpreterRe = regexp.MustCompile(`^(?:python[\d.]*|node|perl|ruby)$`)
	scriptInRe    = regexp.MustCompile(`^-[a-zA-Z0-9]*[ce]$|^--eval$|^<<`) // an inline script follows, or is a heredoc
	perlInPlaceRe = regexp.MustCompile(`^-(?:[pnlaw]|0\d*)*i`)
	stdStreamRe   = regexp.MustCompile(`std(?:out|err)\.write\(`)
	scriptWriteRe = regexp.MustCompile(`\bopen\((?:[^()]|\([^()]*\))*,\s*(?:mode\s*=\s*)?["'][rbt]*[wa]|write_(?:text|bytes)\(|\.write\(|(?:write|append)File`)
)

// scriptWrites reports whether an interpreter's inline script plainly writes
// files; which ones is not read.
func scriptWrites(words []string) bool {
	name := filepath.Base(words[0])
	if !interpreterRe.MatchString(name) {
		return false
	}
	if (name == "perl" || name == "ruby") && slices.ContainsFunc(words[1:], perlInPlaceRe.MatchString) {
		return true
	}
	return slices.ContainsFunc(words[1:], scriptInRe.MatchString) &&
		scriptWriteRe.MatchString(stdStreamRe.ReplaceAllString(strings.Join(words[1:], "\n"), ""))
}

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
		if gitWrites(args) {
			out = append(out, at)
		}
	}
	if scriptWrites(words) {
		out = append(out, at)
	}
	if words[0] == "apply_patch" {
		out = append(out, patchFiles(strings.Join(words, "\n"), at)...)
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
