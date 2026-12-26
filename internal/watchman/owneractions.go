package watchman

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/db"
)

// OwnerCall is a stopped call for a reader that has to say in words what it
// does (internal/watchmanblock).
type OwnerCall struct {
	// Class is Classify's answer. Actions and Others are empty for any other
	// class than ClassOwner and ClassPass.
	Class Class
	// Actions are the commands that are an owner's action, in their order; a
	// tool other than Bash is one action.
	Actions []OwnerAction
	// Others are the other commands, a cd left out.
	Others []OtherCommand
	// Merges: a command merges a pull request, whatever the class.
	Merges bool
}

// OtherCommand is a command that is no owner's action. Words is empty for
// one that only sets variables. Harmless: it is on the closed list of
// commands that need no word to the owner (harmless.go).
type OtherCommand struct {
	Words    []string
	Harmless bool
	At       int // its place among the call's commands
	// Fixed and Dir as in OwnerAction.
	Fixed bool
	Dir   string
}

// OwnerAction is one command that is an owner's action, or the call of one
// tool (Words is then its name alone).
type OwnerAction struct {
	Limits []HardLimit
	// Words are the command's words without its wrappers, assignments and
	// redirects, the program by its base name; empty for a part that runs no
	// program. git's -C into the project is left out too.
	Words []string
	// Fixed: the shell can neither add a word nor change one outside quotes.
	Fixed bool
	// Assigned: NAME=value words stand in front of the command.
	Assigned bool
	Env      []string // those words
	At       int      // its place among the call's commands
	// Dir is the folder the command works in, by the cd before it and git's
	// -C; "" when it cannot be told.
	Dir string
	// Here: the command works on the branch the call started on.
	Here bool
	// InProject: the command runs in the project's folders.
	InProject bool
	// Merges: it merges a pull request, by name or by an API path. A label
	// that asks a bot for a merge is not one.
	Merges bool
	// Writes: its output goes to a file.
	Writes bool
	// Deletes are the paths outside the project an rm names; DeletesMore
	// says it names others too.
	Deletes     []string
	DeletesMore bool
	// KeyFiles and SystemFiles are the paths that hit those limits, as far as
	// they are named.
	KeyFiles, SystemFiles []string
}

// ReadOwnerCall reads the owner's actions of a call, with Classify's own
// table.
func ReadOwnerCall(r PermissionAsk, extra []db.WatchmanExtraLimit) OwnerCall {
	r = r.readOnce()
	verdict := Classify(r, extra)
	call := OwnerCall{Class: verdict.Class, Merges: !isBash(r) && mergeTool(r.Tool)}
	if isBash(r) {
		call.Merges = slices.ContainsFunc(r.read.cmds, func(c shellCmd) bool { return isPRMerge(c) || mergesByArgument(c) })
	}
	switch {
	case verdict.Class != ClassOwner && verdict.Class != ClassPass:
		return call
	case !isBash(r):
		if verdict.Class == ClassOwner {
			call.Actions = []OwnerAction{toolAction(r, verdict.Limits)}
		}
		return call
	}
	hits, place, moved := readActions(r, extra).hit, rmReader(r), false
	for i, c := range r.read.cmds {
		here := !moved
		moved = moved || movesContext(c)
		if len(hits[i]) == 0 {
			call.Others = append(call.Others, OtherCommand{Words: c.w, Harmless: r.harmless(c, here && c.cwd == ""), At: i,
				Fixed: !unquotedAny(c.raw, "$`{*?["), Dir: c.folder()})
			continue
		}
		a := r.ownerAction(c, hits[i], here, place)
		a.At = i
		call.Actions = append(call.Actions, a)
	}
	for _, c := range r.read.bare {
		if sure, maybe := r.keyFileUse(c); sure || maybe {
			call.Actions = append(call.Actions, OwnerAction{Limits: []HardLimit{LimitKeyFiles}})
		}
		if len(c.w) == 0 || len(c.assigns) > 0 || len(c.fileWords().outs) > 0 { // more than a cd
			call.Others = append(call.Others, OtherCommand{})
		}
	}
	return call
}

// redirectNumber is the number in front of a redirect (2>&1), which
// redirects leaves behind as a word.
var redirectNumber = regexp.MustCompile(`(^|\s)\d+([<>])`)

func (r PermissionAsk) ownerAction(c shellCmd, hits limitSet, here bool, place func(shellCmd) rmPlaces) OwnerAction {
	bare := c
	bare.raw = redirectNumber.ReplaceAllString(c.raw, "$1$2")
	files := bare.fileWords()
	a := OwnerAction{
		Limits: hits.verdict(ClassOwner, "").Limits, Words: files.args,
		Fixed: !unquotedAny(c.raw, "$`{*?["), Assigned: len(c.assigns) > 0, Env: c.assigns, Dir: c.folder(),
		InProject: !c.elsewhere && (c.cwd == "" || c.cwd != cwdUnknown && r.inside(c.cwd, true)),
		Merges:    isPRMerge(c) || mergesByArgument(c),
		Writes:    slices.ContainsFunc(files.outs, func(f string) bool { return f != "/dev/null" }),
	}
	a.Here = here && a.InProject && c.cwd == ""
	if len(a.Words) > 0 && a.Words[0] == "git" {
		if sub, _ := gitGlobals(a.Words); sub > 1 {
			a.Here = false
			if a.InProject = a.InProject && sub == 3 && a.Words[1] == "-C" && r.inside(a.Words[2], true); a.InProject {
				a.Words = slices.Concat(a.Words[:1], a.Words[sub:])
			}
		}
	}
	if len(files.args) > 0 && files.args[0] == "rm" {
		for _, w := range files.args[1:] {
			if strings.HasPrefix(w, "-") {
				continue
			}
			one := c
			one.raw = "rm '" + strings.ReplaceAll(w, "'", `'\''`) + "'"
			if at, _ := c.place(w); place(one) == (rmPlaces{outside: true}) && len(at) > 0 {
				a.Deletes = append(a.Deletes, at[0])
			} else {
				a.DeletesMore = true
			}
		}
	}
	a.KeyFiles = r.pathsOn(c, c.namedFiles(), keyFiles, false)
	a.SystemFiles = r.pathsOn(c, c.writtenFiles(), systemFiles, true)
	return a
}

// folder is the folder c works in, "" when it cannot be told.
func (c shellCmd) folder() string {
	if c.elsewhere || c.chdir || len(c.dirs) == 0 || !path.IsAbs(c.dirs[0]) {
		return ""
	}
	dir := c.dirs[0]
	if c.w[0] != "git" {
		return dir
	}
	switch sub, _ := gitGlobals(c.w); {
	case sub == 1:
		return dir
	case sub == 3 && c.w[1] == "-C" && !strings.ContainsAny(c.w[2], "$`*?["):
		if to := homeWord(c.w[2]); path.IsAbs(to) {
			return path.Clean(to)
		}
		return path.Join(dir, c.w[2])
	}
	return ""
}

// pathsOn are the paths of words that lie on list, where their place is
// known (protects says whether there are any).
func (r PermissionAsk) pathsOn(c shellCmd, words []string, list protectedList, links bool) (out []string) {
	for _, w := range words {
		at, sure := c.place(w)
		for _, p := range at {
			if sure && !slices.Contains(out, p) && r.protectedPath(p, list, links) {
				out = append(out, p)
			}
		}
	}
	return out
}

// toolAction is the call of a tool other than Bash.
func toolAction(r PermissionAsk, limits []HardLimit) OwnerAction {
	a := OwnerAction{Limits: limits, Words: []string{r.Tool}, Fixed: true, Here: true, InProject: true, Merges: mergeTool(r.Tool)}
	p, _, placed := filePath(r)
	if !placed || r.Tool == "Glob" { // a Glob's file may be in its pattern
		return a
	}
	p = path.Clean(homeWord(p))
	if slices.Contains(limits, LimitKeyFiles) {
		a.KeyFiles = []string{p}
	}
	if slices.Contains(limits, LimitSystemFiles) {
		a.SystemFiles = []string{p}
	}
	return a
}

// mergeTool reports a tool that merges a pull request, or tells the server to
// merge it later, by the words of its name. "merge request" is a noun, which
// merges nothing.
func mergeTool(tool string) bool {
	if i := strings.LastIndex(tool, "__"); i >= 0 {
		tool = tool[i+2:]
	}
	words := nameWords(tool)
	for i, w := range words {
		switch {
		case w == "merge" && i+1 < len(words) && (words[i+1] == "request" || words[i+1] == "requests"):
			if words[0] == "accept" {
				return true
			}
		case slices.Contains([]string{"merge", "automerge", "mergepr", "mergepullrequest", "mergemergerequest"}, w):
			return words[0] != "disable"
		}
	}
	return false
}
