package watchman

import (
	"encoding/json"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/harness"
)

// The files outside the work folders that stay the owner's: key files, to
// read or write, and system files, to write (they run code or set up more
// than the session). The .git hooks and config count inside the work folders
// too. A path is judged by its name, and by where its links lead for a file
// tool and a shell command's target.

// homeDir is the user's home folder, or a stand-in under /Users.
func homeDir() string {
	if home, err := os.UserHomeDir(); err == nil && path.IsAbs(home) {
		return path.Clean(home)
	}
	return "/Users/~"
}

// homeWord is p with a leading ~, ~name, $HOME or ${HOME} written out.
func homeWord(p string) string {
	for _, name := range []string{"$HOME", "${HOME}"} {
		if rest, ok := strings.CutPrefix(p, name); ok && (rest == "" || rest[0] == '/') {
			return path.Clean(homeDir() + rest)
		}
	}
	if !strings.HasPrefix(p, "~") {
		return p
	}
	name, rest, _ := strings.Cut(p[1:], "/")
	if name != "" {
		return path.Join("/Users", name, rest)
	}
	return path.Join(homeDir(), rest)
}

// anyHome is a home folder of any user and what lies below it.
var anyHome = regexp.MustCompile(`(?i)^(?:/users/[^/]+|/home/[^/]+|(?:/private)?/var/root|/root)(?:/(.*))?$`)

// belowHome is a clean absolute path relative to a home folder.
func belowHome(p string) (rel string, ok bool) {
	if rest, ok := strings.CutPrefix(p, homeDir()+"/"); ok {
		return rest, true
	}
	m := anyHome.FindStringSubmatch(p)
	return strings.Join(m[min(1, len(m)):], ""), m != nil
}

var (
	systemFolder = regexp.MustCompile(`(?i)^(?:/private)?/(?:etc|usr|opt|library|system|applications)(?:/|$)`)
	// gitOwnFile is a repository's hooks folder or its config.
	gitOwnFile = regexp.MustCompile(`(?i)(?:^|/)[^/]*\.git/(?:.*/)?(?:hooks(?:/|$)|config(?:\.worktree|\.lock)?$)`)
	// startupFile is a shell's or git's start file by its bare name, for a
	// folder this reader does not know.
	startupFile = regexp.MustCompile(`(?i)^\.(?:z(?:shrc|shenv|profile|login|logout)|bash(?:rc|_profile|_login|_logout)|profile|login|gitconfig)$`)
)

// isAgentNote reports an agent's own notes, which are not a system file.
func isAgentNote(rel string) bool {
	return slices.ContainsFunc(harness.With[harness.OwnNotes](), func(h harness.Harness) bool {
		notes, ok := harness.As[harness.OwnNotes](h)
		return ok && notes.IsOwnNote(rel)
	})
}

// systemFile reports a system file by its clean path.
func systemFile(p string) bool {
	if gitOwnFile.MatchString(p) || systemFolder.MatchString(p) {
		return true
	}
	rel, ok := belowHome(p)
	if !ok || isAgentNote(rel) {
		return false
	}
	first, _, _ := strings.Cut(strings.ToLower(rel), "/")
	return strings.HasPrefix(first, ".") || first == "library" || first == "bin"
}

// keyFolders are the folders of key files, wherever they lie.
var keyFolders = [][]string{
	{".ssh"}, {".gnupg"}, {".aws"}, {".kube"}, {".config", "gh"}, {".config", "watchtower"}, {"library", "keychains"},
	{".local", "share", "watchtower"}, {"library", "application support", "watchtower"},
}

// keyFile reports a key file by its path. A name that is a pattern counts
// when it matches and shows two letters of the name.
func keyFile(p string) bool {
	parts := strings.Split(strings.ToLower(p), "/")
	named := func(part, name string) bool {
		if part == name {
			return true
		}
		if !strings.ContainsAny(part, "*?[") || len(strings.Trim(part, "*?[].!^")) < 2 {
			return false
		}
		ok, _ := path.Match(part, name)
		return ok
	}
	for i := range parts {
		for _, folder := range keyFolders {
			if i+len(folder) <= len(parts) && slices.EqualFunc(parts[i:i+len(folder)], folder, named) {
				return true
			}
		}
	}
	base := parts[len(parts)-1]
	return strings.HasPrefix(base, ".env") || named(base, ".env") || named(base, ".netrc") ||
		slices.Contains([]string{".pem", ".key", ".p8", ".p12"}, path.Ext(base))
}

// protectedList is one of the two lists: named by path, everywhere for what
// counts inside the work folders too, loose for a bare name in a folder that
// is not known.
type protectedList struct{ named, everywhere, loose func(string) bool }

var (
	never       = func(string) bool { return false }
	keyFiles    = protectedList{named: keyFile, everywhere: never, loose: keyFile}
	systemFiles = protectedList{named: systemFile, everywhere: gitOwnFile.MatchString, loose: looseSystemFile}
)

// looseSystemFile reports a start file or a git hook by its bare name.
func looseSystemFile(base string) bool {
	return startupFile.MatchString(base) || slices.Contains(hookNames, strings.ToLower(base))
}

// unknownFolder starts a path below a folder this reader does not know.
const unknownFolder = "?"

// ownFolder reports a path in the work folders or in scratch, where the
// lists do not hold.
func (r PermissionAsk) ownFolder(p string) bool {
	return !strings.HasPrefix(p, unknownFolder) && (r.inside(p, true) || inScratch(r, p))
}

// linkTarget is where absolute path p leads through its links; "" when that
// is p itself or not known. A link to a file that is not there leads to the
// name a write would create. Network volumes are not looked at.
func linkTarget(p string) string {
	for _, slow := range []string{"/volumes/", "/network/", "/net/"} {
		if strings.HasPrefix(strings.ToLower(p), slow) {
			return ""
		}
	}
	target := followLinks(p)
	if target == p {
		return ""
	}
	return target
}

// followLinks is absolute path p with every link on it replaced by its target,
// as the system does it; what does not exist is kept as named. "" for links
// that lead round.
func followLinks(p string) string {
	const maxLinks = 40
	at, left := "/", strings.Split(p, "/")
	for links := 0; len(left) > 0; {
		name := left[0]
		left = left[1:]
		next := path.Join(at, name) // an empty name, . and .. too: at has no links
		target, err := os.Readlink(next)
		if name == "" || name == "." || name == ".." || err != nil {
			at = next
			continue
		}
		if links++; links > maxLinks {
			return ""
		}
		if path.IsAbs(target) {
			at = "/"
		}
		left = append(strings.Split(target, "/"), left...)
	}
	return at
}

// ownResolved is ownFolder for a path without links: the work folders may
// lie behind one themselves.
func (r PermissionAsk) ownResolved(p string) bool {
	if r.ownFolder(p) {
		return true
	}
	for _, root := range r.roots(true) {
		if target := linkTarget(root); target != "" && (p == target || strings.HasPrefix(p, target+"/")) {
			return true
		}
	}
	return false
}

// protectedPath reports a clean path on list outside the work folders, by
// its name or (links) by where it leads. A .git file counts everywhere.
func (r PermissionAsk) protectedPath(p string, list protectedList, links bool) bool {
	if list.everywhere(p) || list.named(p) && !r.ownFolder(p) {
		return true
	}
	if !links || !path.IsAbs(p) {
		return false
	}
	target := linkTarget(p)
	return target != "" && (list.everywhere(target) || list.named(target) && !r.ownResolved(target))
}

// keyFileTool: a file tool on a key file, a read included.
func keyFileTool(r PermissionAsk) bool {
	p, isFileTool, placed := filePath(r)
	if !isFileTool {
		return false
	}
	if placed && r.protectedPath(path.Clean(homeWord(p)), keyFiles, true) {
		return true
	}
	var in struct {
		Pattern string `json:"pattern"`
		Glob    string `json:"glob"`
	}
	_ = json.Unmarshal([]byte(r.Summary), &in) // a clipped input is unplaced
	pattern := homeWord(in.Pattern)
	switch {
	case r.Tool == "Grep" && in.Glob != "":
		pattern = homeWord(in.Glob)
	case r.Tool != "Glob":
		return false
	}
	if !path.IsAbs(pattern) {
		pattern = path.Join(homeWord(p), pattern)
	}
	return r.protectedPath(path.Clean(pattern), keyFiles, false)
}

// systemFileTool: a file tool that writes a system file.
func systemFileTool(r PermissionAsk) bool {
	p, _, placed := filePath(r)
	return writeTools[r.Tool] && placed && r.protectedPath(path.Clean(homeWord(p)), systemFiles, true)
}

// redirectPrefix is what belongs to a redirect in front of it: the number or
// {name} of the file it opens, the & of &>.
var redirectPrefix = regexp.MustCompile(`(?:(?:^|\s)(?:[0-9]+|\{\w+\}\s?)|&)$`)

// redirects takes the redirects out of one command's text: outs and ins are
// the files it writes and reads, as raw words. A heredoc's delimiter stays.
func redirects(text string) (outs, ins []string, rest string) {
	out := make([]byte, 0, len(text))
	var quote byte
	for i := 0; i < len(text); i++ {
		ch := text[i]
		switch {
		case quote == '\'':
			if ch == '\'' {
				quote = 0
			}
		case ch == '\\' && i+1 < len(text):
			out = append(out, ch)
			i++
			ch = text[i]
		case quote == '"':
			if ch == '"' {
				quote = 0
			}
		case ch == '\'' || ch == '"':
			quote = ch
		case ch == '<' && strings.HasPrefix(text[i:], "<<"):
			for i+1 < len(text) && text[i+1] == '<' {
				i++
			}
			ch = ' '
		case (ch == '<' || ch == '>') && !strings.HasPrefix(text[i+1:], "("):
			tail := max(0, len(out)-maxRedirectPrefix)
			out = out[:len(out)-len(redirectPrefix.Find(out[tail:]))]
			end := i + 1
			for end < len(text) && strings.IndexByte("<>|!&", text[end]) >= 0 {
				end++
			}
			for end < len(text) && strings.IndexByte(" \t", text[end]) >= 0 {
				end++
			}
			from := end
			end += wordEnd(text[end:])
			switch word := text[from:end]; {
			case word == "" || strings.Trim(word, "0123456789-") == "" && text[from-1] == '&':
			case strings.ContainsRune(text[i:from], '>'):
				outs = append(outs, word)
			default:
				ins = append(ins, word)
			}
			i, ch = end-1, ' '
		}
		out = append(out, ch)
	}
	return outs, ins, string(out)
}

// maxRedirectPrefix bounds the look back for a redirectPrefix.
const maxRedirectPrefix = 32

// wordEnd is the length of the raw word text starts with.
func wordEnd(text string) int {
	var quote byte
	for i := 0; i < len(text); i++ {
		switch ch := text[i]; {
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
		case strings.IndexByte(" \t\r\n;&|<>()", ch) >= 0:
			return i
		}
	}
	return len(text)
}

// fileWords are one command's words apart from its redirects, and the files
// the redirects name, all as the shell reads them.
type fileWords struct{ args, outs, ins []string }

func (c shellCmd) fileWords() fileWords {
	outs, ins, rest := redirects(c.raw)
	read := func(texts []string) (words []string) {
		for _, t := range texts {
			w, _ := partWords(t, newDataBudget())
			words = append(words, w...)
		}
		return words
	}
	words := stripWrappers(read([]string{rest}), &shellCmd{})
	if len(words) > 0 {
		words[0] = programName(words[0])
	}
	return fileWords{args: words, outs: read(outs), ins: read(ins)}
}

// place is where file word p of command c may lie: clean paths, absolute
// where the folder is known. sure is false for a place below a folder that
// is not known.
func (c shellCmd) place(p string) (at []string, sure bool) {
	at, sure = c.placeWord(p)
	for _, q := range c.vars.expand(p) {
		more, _ := c.placeWord(q)
		at, sure = append(at, more...), false
	}
	return at, sure
}

// placeWord is place for a word whose variables are not looked at.
func (c shellCmd) placeWord(p string) (at []string, sure bool) {
	if at, climbs := pastExpansion(p); climbs {
		return at, false
	}
	p = braceRange.ReplaceAllString(homeWord(p), "*")
	if path.IsAbs(p) {
		return []string{path.Clean(p)}, true
	}
	if strings.HasPrefix(p, "$") || strings.HasPrefix(p, "`") {
		return []string{path.Join(unknownFolder, p)}, false
	}
	sure = true
	dirs := c.dirs
	if len(dirs) == 0 {
		dirs = []string{""}
	}
	for _, d := range dirs {
		at = append(at, path.Join(d, p))
		sure = sure && !strings.HasPrefix(d, unknownFolder)
	}
	return at, sure
}

// pathsIn are the paths a word may name: itself, and what follows a =, :, @
// or comma in it (--key=/x, host:~/x, file=@/x) or an option's letter.
func pathsIn(word string) []string {
	out := []string{word}
	if strings.ContainsAny(word, "=:@,") {
		out = append(out, strings.FieldsFunc(word, func(r rune) bool { return strings.ContainsRune("=:@,", r) })...)
	}
	if strings.HasPrefix(word, "-") {
		if i := strings.IndexAny(word, "/~$"); i > 0 {
			out = append(out, word[i:])
		}
	}
	return out
}

// isScriptWord reports a word that is a text rather than one path or option.
func isScriptWord(w string) bool {
	return strings.ContainsAny(w, " \t\n;|&(") && !strings.HasPrefix(w, "/") && !strings.HasPrefix(w, "~") && !strings.HasPrefix(w, "$HOME/")
}

// textCommands print or search for their words: they name no file with them.
var textCommands = map[string]bool{"echo": true, "printf": true}

var searchCommands = map[string]bool{"grep": true, "egrep": true, "fgrep": true, "rg": true}

// namedFiles are the words of c that may name a file.
func (c shellCmd) namedFiles() []string {
	f := c.fileWords()
	files := append(slices.Clone(f.outs), f.ins...)
	for _, a := range c.assigns {
		_, value, _ := strings.Cut(a, "=")
		files = append(files, value)
	}
	if len(f.args) == 0 || textCommands[f.args[0]] {
		return files
	}
	args := f.args
	if searchCommands[args[0]] { // the first word that is no option is the pattern
		pattern := slices.IndexFunc(args[1:], func(a string) bool { return !strings.HasPrefix(a, "-") })
		if pattern >= 0 {
			args = slices.Delete(slices.Clone(args), pattern+1, pattern+2)
		}
	}
	for _, a := range args {
		if !isScriptWord(a) {
			files = append(files, pathsIn(a)...)
		}
	}
	return files
}

// writtenFiles are the words of c that name a file it changes: a redirect's
// target, and the operands of a program that writes them.
func (c shellCmd) writtenFiles() []string {
	f := c.fileWords()
	files := append(f.outs, writtenArgs(f.args)...)
	if file, writes := configFile(f.args); writes {
		files = append(files, file)
	}
	return files
}

// writesArgs are the programs that change every file they name; the ones of
// writesLast change the last.
var (
	writesArgs = map[string]bool{"tee": true, "rm": true, "chmod": true, "mv": true, "chown": true, "chgrp": true, "touch": true, "truncate": true,
		"unlink": true, "rmdir": true, "trash": true, "chflags": true, "xattr": true, "patch": true, "ed": true, "ex": true, "vi": true, "vim": true, "nano": true}
	writesLast = map[string]bool{"cp": true, "ln": true, "install": true, "rsync": true, "ditto": true, "scp": true}
	inPlace    = map[string]bool{"sed": true, "gsed": true, "perl": true, "ruby": true}
	outputOpts = map[string][]string{"curl": {"-o", "--output"}, "wget": {"-O", "--output-document"}, "sort": {"-o", "--output"}}
	// inPlaceOption is -i alone, in a cluster or with a suffix, or its long form.
	inPlaceOption = regexp.MustCompile(`^(?:-[A-Za-z]*i.*|--in-place.*)$`)
)

func writtenArgs(args []string) []string {
	if len(args) < 2 {
		return nil
	}
	var pos, out []string
	opts := outputOpts[args[0]]
	for i, a := range args[1:] {
		next := ""
		if i+2 < len(args) {
			next = args[i+2]
		}
		switch {
		case !strings.HasPrefix(a, "-"):
			pos = append(pos, a)
		case slices.Contains(opts, a), args[0] == "find" && slices.Contains(findWrites, a), writesLast[args[0]] && (a == "-t" || a == "--target-directory"):
			out = append(out, next)
		case strings.HasPrefix(a, "--target-directory="), len(opts) > 0 && strings.HasPrefix(a, opts[1]+"="):
			_, value, _ := strings.Cut(a, "=")
			out = append(out, value)
		case len(opts) > 0 && strings.HasPrefix(a, opts[0]):
			out = append(out, strings.TrimPrefix(a, opts[0]))
		}
	}
	switch {
	case writesArgs[args[0]], inPlace[args[0]] && slices.ContainsFunc(args[1:], inPlaceOption.MatchString),
		args[0] == "install" && slices.Contains(args, "-d"):
		out = append(out, pos...)
	case writesLast[args[0]] && len(pos) > 0:
		out = append(out, pos[len(pos)-1])
	case slices.Contains(containerPrograms, args[0]) && pos != nil && slices.Contains(pos[:min(2, len(pos))], "cp"),
		args[0] == "git" && slices.Contains(pos, "clone"), args[0] == "unzip" && slices.Contains(args, "-d"):
		out = append(out, pos[len(pos)-1])
	case args[0] == "tar" && strings.Contains(strings.TrimLeft(args[1], "-"), "x"):
		if at := slices.Index(args, "-C"); at > 0 && at+1 < len(args) {
			out = append(out, args[at+1])
		}
	case args[0] == "dd":
		for _, a := range pos {
			if of, ok := strings.CutPrefix(a, "of="); ok {
				out = append(out, of)
			}
		}
	}
	if (writesLast[args[0]] || args[0] == "mv") && len(out) > 0 { // into a folder: the source's name there
		into := out[len(out)-1]
		for _, src := range pos {
			name := path.Base(src)
			if name == "." || strings.HasSuffix(src, "/") || strings.HasPrefix(name, "*") { // every name in it
				name = ".x"
			}
			if strings.HasPrefix(name, ".") && name != ".." && src != into {
				out = append(out, strings.TrimSuffix(into, "/")+"/"+name)
			}
		}
	}
	return out
}

var (
	configReads = regexp.MustCompile(`^(?:--get.*|--list|-l|get|list)$`)
	// launchctl's subcommands that only show something.
	launchctlReads = []string{"list", "print", "print-cache", "print-disabled", "blame", "getenv", "version", "help", "managername", "manageruid",
		"managerpid", "procinfo", "hostinfo", "dumpstate", "error", "resolveport"}
)

// systemCommand reports a command that changes the settings of the user or
// the system by its own form: git config --global|--system, defaults,
// crontab, launchctl.
func systemCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "git":
		conf, ok := shellCmd{w: args}.sub("git", "config")
		wide := func(a string) bool {
			return strings.HasPrefix(a, "--gl") && strings.HasPrefix("--global", a) || strings.HasPrefix(a, "--sy") && strings.HasPrefix("--system", a)
		}
		if !ok || !slices.ContainsFunc(conf, wide) || slices.ContainsFunc(conf, configReads.MatchString) {
			return false
		}
		rest := slices.DeleteFunc(slices.Clone(conf), func(a string) bool {
			return wide(a) || slices.Contains([]string{"--includes", "--show-origin", "--show-scope", "--bool", "--int", "--path", "-z", "--null"}, a)
		})
		// One key alone is read.
		return len(rest) != 1 || strings.HasPrefix(rest[0], "-") || rest[0] == "edit"
	case "defaults":
		return slices.ContainsFunc(args[1:], func(a string) bool {
			return slices.Contains([]string{"write", "delete", "delete-all", "import", "rename"}, a)
		})
	case "crontab":
		return !slices.Contains(args[1:], "-l")
	case "launchctl":
		return len(args) > 1 && !slices.Contains(launchctlReads, args[1])
	}
	return false
}

// protects reports the words of c that name a file on list: sure when their
// place is known, maybe when it depends on a folder this reader does not
// know.
func (r PermissionAsk) protects(c shellCmd, words []string, list protectedList, links bool) (sure, maybe bool) {
	for i, w := range words {
		at, known := c.place(w)
		for _, p := range at {
			hit := r.protectedPath(p, list, links && i < maxLinkLooks) ||
				strings.HasPrefix(p, unknownFolder) && list.loose(path.Base(p))
			sure, maybe = sure || hit && known, maybe || hit && !known
		}
	}
	return sure, maybe
}

// maxLinkLooks bounds the paths of one command whose links are followed.
const maxLinkLooks = 64

// keyFileUse: c names a key file in an argument or a redirect.
func (r PermissionAsk) keyFileUse(c shellCmd) (sure, maybe bool) {
	if readsKeychain(c) {
		return true, false
	}
	return r.protects(c, c.namedFiles(), keyFiles, false)
}

// optionsFilled are args with the variables the call sets to an option
// (I=-i; sed $I …) written out.
func (c shellCmd) optionsFilled(args []string) (out []string, filled bool) {
	for i, a := range args {
		if i > 0 && strings.HasPrefix(a, "$") {
			values := c.vars.expand(a)
			if at := slices.IndexFunc(values, func(v string) bool { return strings.HasPrefix(v, "-") }); at >= 0 {
				out, filled = append(out, strings.Fields(values[at])...), true
				continue
			}
		}
		out = append(out, a)
	}
	return out, filled
}

// systemFileUse: c writes a system file, or changes the user's or the
// system's settings by its own form.
func (r PermissionAsk) systemFileUse(c shellCmd) (sure, maybe bool) {
	f := c.fileWords()
	sure, maybe = r.protects(c, c.writtenFiles(), systemFiles, true)
	if args, filled := c.optionsFilled(f.args); filled && !sure {
		hit, unsure := r.protects(c, writtenArgs(args), systemFiles, true)
		maybe = maybe || hit || unsure
	}
	return sure || systemCommand(f.args), maybe
}

func keyFileRow(r PermissionAsk) func(shellCmd) bool {
	return func(c shellCmd) bool {
		sure, maybe := r.keyFileUse(c)
		return sure || maybe
	}
}

func systemFileRow(r PermissionAsk) func(shellCmd) bool {
	return func(c shellCmd) bool {
		sure, maybe := r.systemFileUse(c)
		return sure || maybe
	}
}

// configFile is the file of a git config -f/--file that may change it.
func configFile(args []string) (file string, writes bool) {
	if len(args) == 0 {
		return "", false
	}
	conf, ok := shellCmd{w: args}.sub("git", "config")
	if !ok || slices.ContainsFunc(conf, configReads.MatchString) {
		return "", false
	}
	for i, a := range conf {
		if v, ok := strings.CutPrefix(a, "--file="); ok {
			return v, true
		}
		if (a == "-f" || a == "--file") && i+1 < len(conf) {
			return conf[i+1], len(conf) > 3
		}
	}
	return "", false
}

// hookNames are git's hooks: a file of such a name, in any folder, may be
// one (core.hooksPath).
var hookNames = []string{"applypatch-msg", "pre-applypatch", "post-applypatch", "pre-commit", "pre-merge-commit", "prepare-commit-msg", "commit-msg",
	"post-commit", "pre-rebase", "post-checkout", "post-merge", "pre-push", "post-rewrite", "pre-auto-gc", "reference-transaction"}

// runsLater reports a file a later git command or shell runs by itself: a
// hook, or a file of .husky or another hooks folder.
func runsLater(p string) bool {
	parts := strings.Split(strings.ToLower(p), "/")
	return slices.Contains(hookNames, parts[len(parts)-1]) ||
		slices.ContainsFunc(parts, func(d string) bool {
			return slices.Contains([]string{".husky", ".githooks", "githooks", "git-hooks", "hooks"}, d)
		})
}
