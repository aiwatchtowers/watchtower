package watchman

import (
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/shellread"
)

// The commands this reader knows in full (readInFull): a closed table of
// program, verb and options. What is not in it — a program, a verb, an
// option, an option before a gh verb — is not read in full, so the merge
// word search looks at the call. A missing row costs a false stop; a wrong
// one lets a merge through: add only what runs none of its words.

// optionSet is a command's known options, true for a one-letter option that
// takes a value (the rest of its cluster is then the value).
type optionSet map[string]bool

// options reads a list of options: "-n:" takes a value, "-#" is any digit.
// A long name matches whole, so a shortened one (git push --e=…) is unknown.
func options(list ...string) optionSet {
	set := optionSet{}
	for _, name := range strings.Fields(strings.Join(list, " ")) {
		if name == "-#" {
			for d := '0'; d <= '9'; d++ {
				set["-"+string(d)] = false
			}
			continue
		}
		opt, valued := strings.CutSuffix(name, ":")
		set[opt] = valued
	}
	return set
}

// allow reports args with known options only. Every word that starts with a
// dash is held to the list, also one that is an option's value.
func (o optionSet) allow(args []string) bool {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") || a == "-" || a == "--" {
			continue
		}
		name, _, _ := strings.Cut(a, "=")
		if _, ok := o[name]; ok {
			continue
		}
		if strings.HasPrefix(a, "--") {
			return false
		}
		for _, letter := range a[1:] {
			valued, ok := o["-"+string(letter)]
			if !ok {
				return false
			}
			if valued {
				break
			}
		}
	}
	return true
}

const (
	gitLookOptions = `-# -n: -p -q -s -u -w -b -z -M -C -G: -S: -L: -i -E -F -U: --oneline --stat --shortstat --numstat --raw --summary
		--name-only --name-status --cached --staged --graph --all --decorate --grep --author --since --until --after --before --format
		--pretty --merges --no-merges --first-parent --reverse --follow --patch --no-patch --check --color --no-color --word-diff
		--max-count --date --abbrev-commit --diff-filter --quiet --exit-code --no-ext-diff --no-textconv --topo-order`
	ghLookOptions = `-R: --repo -q: --jq -t: --template --json -L: --limit -s: --state -c --comments -a: --assignee -A: --author -l: --label
		-S: --search -B: --base -H: --head -b: --branch -d --draft -w --web --required --watch --log --log-failed --name-only --patch -v --verbose`
	ghWriteOptions = `-R: --repo -t: --title -b: --body -F: --body-file -B: --base -H: --head -a: --assignee -r: --reviewer -l: --label
		-m: --milestone -d --draft -f --fill --fill-first --fill-verbose --dry-run --no-maintainer-edit --add-label --remove-label
		--add-reviewer --remove-reviewer --add-assignee --remove-assignee -n: --notes -c: --comment --delete-branch --undo`
)

// readers only read and print: none runs a word, its input or a file, and
// none writes a file other than by a redirect. echo and printf are apart
// (plainReader).
var readers = map[string]optionSet{
	"cd": {}, "true": {}, "false": {}, "sleep": {}, "dirname": {},
	"pwd":      options("-P -L"),
	"ls":       options("-1 -a -A -l -h -t -r -R -d -F -S -G -p -o -g -i -s --color"),
	"mkdir":    options("-p -v -m:"),
	"cat":      options("-n -b -e -t -u -v -s -A"),
	"head":     options("-# -n: -c: -q -v --lines --bytes"),
	"tail":     options("-# -n: -c: -q -v -r -f -F --lines --bytes"),
	"wc":       options("-l -w -c -m"),
	"cut":      options("-d: -f: -c: -b: -s"),
	"tr":       options("-d -s -c -C"),
	"basename": options("-a -s:"),
	"grep":     options(grepOptions),
	"egrep":    options(grepOptions),
	"fgrep":    options(grepOptions),
	"rg": options(`-# -i -s -S -v -n -N -l -c -o -w -x -F -P -U -u -H -q -A: -B: -C: -e: -g: -t: -T: -m: -r: --glob --type --files
		--hidden --no-ignore --files-with-matches --count --no-heading --line-number`),
	"jq": options("-r -c -n -s -e -M -C -S -a -j --arg --argjson --raw-output --slurp --compact-output"),
	// -f, -F and --input send a body and -H can carry a method override.
	"gh api": options("-X: --method -q: --jq -t: --template --hostname --paginate --slurp -i --include --cache --silent --verbose"),
}

const grepOptions = `-# -i -v -n -r -R -l -L -c -o -E -F -G -P -w -x -q -s -h -H -a -I -A: -B: -C: -e: -m: -f:
	--include --exclude --exclude-dir --color --count --line-number --ignore-case --files-with-matches`

// repoCommands run none of their words but may run a file of the work
// folder (a git hook, a test): they are plain only while the call writes no
// file.
var repoCommands = map[string]optionSet{
	"git add":    options("-A -u -p -v -f -n -N --all --update --patch --force --intent-to-add --dry-run"),
	"git status": options("-s -b -u -v -z --short --branch --porcelain --untracked-files --ignored"),
	"git log":    options(gitLookOptions), "git show": options(gitLookOptions), "git diff": options(gitLookOptions),
	"git commit": options(`-a -m: -s -q -v -n -F: --all --message --file --signoff --quiet --amend --no-edit --allow-empty --no-verify
		--author --date --fixup`),
	"git tag": options("-# -n -i -l -a -d -m: --sort --format --column --no-column --list --contains --merged --no-merged --points-at"),
	"git merge": options(`-m: -q -v -n -X: --message --quiet --no-ff --ff --ff-only --no-commit --no-edit --squash --stat --abort
		--continue --quit --no-verify`),
	"git merge-base": options("-a --all --is-ancestor --fork-point --octopus"),
	"git merge-tree": options("--write-tree --name-only"),
	"git fetch":      options("-a -p -P -t -n -f -q -v --all --prune --tags --no-tags --force --quiet --depth --dry-run --unshallow"),
	"git pull":       options("-q -v -r -p --quiet --rebase --no-rebase --ff --ff-only --no-ff --no-edit --prune --tags --autostash"),
	"git push": options(`-u -q -v -n -f -d --set-upstream --quiet --dry-run --force --force-with-lease --tags --follow-tags --delete
		--no-verify --porcelain --all`),
	"git checkout":    options("-b: -B: -f -q -t --track --quiet --force --ours --theirs --detach"),
	"git switch":      options("-c: -C: -f -q -d -t --create --quiet --detach --track --discard-changes"),
	"git restore":     options("-s: -S -W -q -p --staged --worktree --source --quiet"),
	"git branch":      options("-a -r -v -d -D -m -M -f -l -q -u: --all --remotes --list --show-current --merged --no-merged --contains --sort --format --delete --set-upstream-to"),
	"git rev-parse":   options("-q --abbrev-ref --short --verify --show-toplevel --git-dir --git-common-dir --is-inside-work-tree --symbolic-full-name"),
	"git rev-list":    options("-# -n: --count --max-count --all --merges --no-merges --left-right --first-parent"),
	"git ls-files":    options("-m -o -d -s -u -z -c --others --modified --deleted --cached --exclude-standard --error-unmatch"),
	"git blame":       options("-L: -w -s -M -C --porcelain"),
	"git cherry-pick": options("-x -n -m: --continue --abort --skip --no-commit"),
	"git revert":      options("-n -m: --continue --abort --no-edit --no-commit"),
	"git describe":    options("--tags --always --abbrev --all --long --exact-match --match --dirty"),
	"git shortlog":    options("-s -n -e"),

	"gh pr create": options(ghWriteOptions), "gh pr edit": options(ghWriteOptions), "gh pr ready": options(ghWriteOptions),
	"gh pr close": options(ghWriteOptions), "gh pr reopen": options(ghWriteOptions), "gh pr comment": options(ghWriteOptions),
	"gh pr checkout":  options("-R: --repo -b: --branch -f --force --detach"),
	"gh issue create": options(ghWriteOptions), "gh issue edit": options(ghWriteOptions), "gh issue close": options(ghWriteOptions),
	"gh issue reopen": options(ghWriteOptions), "gh issue comment": options(ghWriteOptions),
	"gh label create": options("-R: --repo -c: --color -d: --description -f --force"),

	// go takes --flag as -flag (tableKey rewrites it).
	"go test":     options(goOptions, "-run -skip -bench -benchmem -count -timeout -short -failfast -json -list -parallel -shuffle -cover -covermode -coverprofile"),
	"go build":    options(goOptions),
	"go vet":      options(goOptions),
	"gofmt":       options("-l -d -s"),
	"make":        {},
	"swift build": swiftOptions,
	"swift test":  swiftOptions,
}

const goOptions = "-v -x -race -tags -trimpath -p"

// swiftOptions are the options swiftArgs reads. The others can load a
// plugin or name a tool (-Xswiftc, --toolset).
var swiftOptions = options("-c --configuration --filter --package-path")

// swiftValues are the values each of swiftOptions takes: a plain word, so
// that it is no option, no expansion and no quote.
var swiftValues = map[string]*regexp.Regexp{
	"-c":              regexp.MustCompile(`^(?:debug|release)$`),
	"--configuration": regexp.MustCompile(`^(?:debug|release)$`),
	"--filter":        regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.|/-]*$`),
	"--package-path":  regexp.MustCompile(`^[A-Za-z0-9_./][A-Za-z0-9_./-]*$`),
}

// swiftArgs reports swift build or test arguments of known options with
// plain values only.
func swiftArgs(args []string) bool {
	for i := 0; i < len(args); i++ {
		name, value, attached := strings.Cut(args[i], "=")
		if !attached {
			i++
			if i == len(args) {
				return false
			}
			value = args[i]
		}
		if known := swiftValues[name]; known == nil || !known.MatchString(value) {
			return false
		}
	}
	return true
}

// makeFilter is the one variable a make line may set: the Makefile puts it
// in single quotes after swift test --filter.
var makeFilter = regexp.MustCompile(`^FILTER=[A-Za-z0-9_][A-Za-z0-9_.|-]*$`)

// makeArgs reports a make line of targets only, none named after a merge,
// or test-swift with its FILTER.
func makeArgs(args []string) bool {
	targets := slices.DeleteFunc(slices.Clone(args), makeFilter.MatchString)
	if len(targets) < len(args) && !slices.Equal(targets, []string{"test-swift"}) {
		return false
	}
	return !slices.ContainsFunc(targets, func(a string) bool {
		return strings.Contains(a, "=") || strings.Contains(strings.ToLower(a), "merge")
	})
}

func init() {
	look := options(ghLookOptions)
	for group, verbs := range map[string][]string{
		"pr": {"view", "list", "status", "checks", "diff"}, "issue": {"view", "list", "status"}, "run": {"view", "list", "watch"},
		"repo": {"view", "list"}, "release": {"view", "list"}, "workflow": {"view", "list"}, "label": {"list"},
		"search": {"prs", "issues", "repos", "code", "commits"},
	} {
		for _, verb := range verbs {
			readers["gh "+group+" "+verb] = look
		}
	}
}

// tableKey splits a command, written directly, into its row of the table
// and the words after it. gh's group and verb must be its first words, with
// nothing but the repository (-R x, --repo x) before them: gh takes the
// word after any other option for its value.
func tableKey(w []string) (key string, args []string) {
	verbs := 0
	args = w[1:]
	switch w[0] {
	case "git", "go", "swift":
		verbs = 1
	case "gh":
		for len(args) > 0 && strings.HasPrefix(args[0], "-") {
			switch {
			case (args[0] == "-R" || args[0] == "--repo") && len(args) > 1:
				args = args[2:]
			case strings.HasPrefix(args[0], "--repo="):
				args = args[1:]
			default:
				return "", nil
			}
		}
		verbs = 2
		if len(args) > 0 && args[0] == "api" {
			verbs = 1
		}
	}
	if len(args) < verbs {
		return "", nil
	}
	key = strings.Join(append([]string{w[0]}, args[:verbs]...), " ")
	args = args[verbs:]
	if w[0] == "go" {
		args = slices.Clone(args)
		for i, a := range args {
			if strings.HasPrefix(a, "--") {
				args[i] = a[1:]
			}
		}
	}
	return key, args
}

// plainFormat is a printf format of plain characters, %s, %b, %% and the
// escapes \n \t \r \\: a shell may evaluate the operand of a number (%d, a *
// width) as arithmetic, which runs a substitution even from single quotes,
// and zsh reads an escaped % (\u0025) as one.
var plainFormat = regexp.MustCompile(`^(?:[^%\\]|%[sb%]|\\[ntr\\])*$`)

// plainReader reports a command, written directly, of the readers table; of
// echo every word is text, and printf takes a plainFormat.
func plainReader(w []string) bool {
	switch w[0] {
	case "echo":
		return true
	case "printf":
		return len(w) > 1 && !strings.HasPrefix(w[1], "-") && plainFormat.MatchString(w[1])
	}
	key, args := tableKey(w)
	known, ok := readers[key]
	return ok && known.allow(args) && (key != "gh api" || !ghAPIWrite(args))
}

// plainRepoCommand reports a command, written directly, of the repoCommands
// table. A remote helper address (ext::…) runs a program, and a make target
// is a program of the repository: one named after a merge may merge.
func plainRepoCommand(w []string) bool {
	key, args := tableKey(w)
	known, ok := repoCommands[key]
	if !ok || !known.allow(args) {
		return false
	}
	switch key {
	case "git fetch", "git pull", "git push":
		return !slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, "::") })
	case "make":
		return makeArgs(args)
	case "swift build", "swift test":
		return swiftArgs(args)
	}
	return true
}

// literalText reports a part whose words a shell passes on as they are
// written: outside quotes no brace, glob (zsh's ^ and # too) or ~, no word
// that starts with = (zsh), and no $ outside single quotes.
func literalText(text string) bool {
	if gitLooks.MatchString(text) {
		text = withoutParents(text)
	}
	return !unquotedAny(text, "{}*?[]~^#") && !expandsVariable(text) && !leadingEquals.MatchString(text)
}

// gitLooks are the git commands whose words may end in a parentCommit
// (HEAD^, HEAD~2, main^..feat): in the middle of a word, with a name in
// front, it is a letter to a shell. zsh with extendedglob reads a pattern
// there, which finds only a file that starts with that name.
var (
	gitLooks     = regexp.MustCompile(`^\s*git\s+(?:diff|log|show|rev-parse|rev-list|merge-base|describe|blame|cherry-pick|revert)\s`)
	parentCommit = regexp.MustCompile(`([A-Za-z0-9_/.-])(?:[\^~][0-9]*)+(\s|\.\.|$)`)
)

// withoutParents drops the parentCommit endings of a git command's words. An
// option keeps its own: there a shell's pattern may find a file named like
// another option.
func withoutParents(text string) string {
	spans, ok := shellread.SplitSpans(text)
	if !ok {
		return text
	}
	var out strings.Builder
	end := 0
	for _, s := range spans {
		out.WriteString(text[end:s.Start])
		word := text[s.Start:s.End]
		if !strings.HasPrefix(s.Text, "-") {
			word = parentCommit.ReplaceAllString(word, "$1$2")
		}
		out.WriteString(word)
		end = s.End
	}
	return out.String() + text[end:]
}

var leadingEquals = regexp.MustCompile(`(?:^|\s)=`)

// expandsVariable reports a $ outside single quotes, not escaped.
func expandsVariable(text string) bool {
	var quote byte
	for i := 0; i < len(text); i++ {
		switch ch := text[i]; {
		case quote == '\'':
			if ch == '\'' {
				quote = 0
			}
		case ch == '\\':
			i++
		case ch == '$':
			return true
		case ch == '"' && quote == '"':
			quote = 0
		case quote == 0 && (ch == '"' || ch == '\''):
			quote = ch
		}
	}
	return false
}

// Bounds of brace expansion: the words the braces of one call make, how deep
// they nest and how long a braced word is. Past one of them the call cannot
// be read. Together they keep the work small next to the call's length.
const (
	maxBraceWords = 256
	maxBraceDepth = 8
	maxBraceBytes = 4096
)

// braceBudget is what is left of maxBraceWords in one call. A data budget
// is for text no shell expands: past it a word is read as written, not
// refused.
type braceBudget struct {
	words int
	data  bool
}

func newBraceBudget() *braceBudget { return &braceBudget{words: maxBraceWords} }
func newDataBudget() *braceBudget  { return &braceBudget{words: maxBraceWords, data: true} }

// take takes n words from the budget; once it is overdrawn nothing is left.
func (b *braceBudget) take(n int) bool {
	if n > b.words {
		b.words = 0
		return false
	}
	b.words -= n
	return true
}

// braceChar is one byte of a word and whether a quote or \ made it literal.
type braceChar struct {
	b      byte
	quoted bool
}

// expandBraces is the raw word (its quotes kept) as the shell's brace
// expansion makes it, quotes removed: x{a,b} is xa and xb. A range ({1..3})
// stays as it is. ok is false past the budget or the other bounds.
func (b *braceBudget) expandBraces(raw string) (words []string, ok bool) {
	var chars []braceChar
	var quote byte
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		switch {
		case quote != 0 && ch == quote:
			quote = 0
		case quote == '\'':
			chars = append(chars, braceChar{ch, true})
		case ch == '\\' && i+1 < len(raw) && (quote == 0 || strings.IndexByte("\"\\$`\n", raw[i+1]) >= 0):
			i++
			if raw[i] != '\n' {
				chars = append(chars, braceChar{raw[i], true})
			}
		case quote == 0 && (ch == '"' || ch == '\''):
			quote = ch
		default:
			chars = append(chars, braceChar{ch, quote != 0})
		}
	}
	commas, depth, deepest := 0, 0, 0
	for _, c := range chars {
		switch {
		case c.quoted:
		case c.b == '{':
			depth++
			deepest = max(deepest, depth)
		case c.b == '}' && depth > 0:
			depth--
		case c.b == ',' && depth > 0:
			commas++
		}
	}
	if commas == 0 { // nothing to expand
		return []string{charText(chars)}, true
	}
	// Each comma makes at least one word more.
	if deepest > maxBraceDepth || len(chars) > maxBraceBytes || commas >= b.words {
		b.words = 0
		return nil, false
	}
	words, ok = expandChars(chars)
	return words, ok && b.take(len(words))
}

// charText is chars as a string.
func charText(chars []braceChar) string {
	out := make([]byte, len(chars))
	for i, c := range chars {
		out[i] = c.b
	}
	return string(out)
}

// expandChars expands the first brace list of chars and what follows it.
func expandChars(chars []braceChar) (words []string, ok bool) {
	is := func(i int, b byte) bool { return chars[i].b == b && !chars[i].quoted }
	// ends[i] is the } that closes the { at i.
	ends := make(map[int]int)
	commas := make(map[int][]int)
	var open []int
	for i := range chars {
		switch {
		case is(i, '{'):
			open = append(open, i)
		case is(i, ',') && len(open) > 0:
			commas[open[len(open)-1]] = append(commas[open[len(open)-1]], i)
		case is(i, '}') && len(open) > 0:
			ends[open[len(open)-1]] = i
			open = open[:len(open)-1]
		}
	}
	for i := range chars {
		end, closed := ends[i]
		if !closed || len(commas[i]) == 0 || i > 0 && is(i-1, '$') {
			continue
		}
		tails, ok := expandChars(chars[end+1:])
		if !ok {
			return nil, false
		}
		from := i + 1
		for _, to := range append(commas[i], end) {
			heads, ok := expandChars(chars[from:to])
			if !ok || len(words)+len(heads)*len(tails) > maxBraceWords {
				return nil, false
			}
			for _, h := range heads {
				for _, t := range tails {
					words = append(words, charText(chars[:i])+h+t)
				}
			}
			from = to + 1
		}
		return words, true
	}
	return []string{charText(chars)}, true
}
