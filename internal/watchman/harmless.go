package watchman

import (
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/shellread"
)

// The commands a question may leave out beside an owner's action: a closed
// list of ones that read, build, test, commit or push the call's own branch.
// Any other command is shown to the owner.

// harmlessRepo are the repository commands of the list, each with the options
// that keep it harmless. Those with none here take what plainRepoCommand
// takes.
var harmlessRepo = map[string]optionSet{
	"git status": nil, "git log": nil, "git show": nil, "git diff": nil, "git merge-base": nil, "git rev-parse": nil,
	"git rev-list": nil, "git ls-files": nil, "git blame": nil, "git describe": nil, "git shortlog": nil,
	"go build": nil, "go vet": nil, "gofmt": nil, "swift build": nil, "swift test": nil, "make": nil,
	"git add":    options("-A -u -v -n -N --all --update --intent-to-add --dry-run"), // -f adds ignored files
	"go test":    options(goOptions, "-run -skip -bench -benchmem -count -timeout -short -failfast -json -list -parallel -shuffle -cover -covermode"),
	"git commit": options("-a -m: -s -q -v --all --message --signoff --quiet"),
	"git fetch":  options("-a -q -v --all --quiet --no-tags"),
	"git push":   options("-u -q -v --set-upstream --quiet --porcelain"),
	"git branch": options("-a -r -v --all --remotes --list --show-current"),
}

var (
	// harmlessTarget is a make target that builds, tests or checks.
	harmlessTarget = regexp.MustCompile(`^(?:build|tests?|lint|vet|check|fmt|typecheck)(?:-(?:all|diff|go|swift|unit|race|short))?$`)
	// otherFolder is a word, or an option's value, that may lie outside the
	// folder the command runs in.
	otherFolder = regexp.MustCompile(`^(?:-[^=]*=)?(?:/|~|\.\.(?:/|$))|/\.\.(?:/|$)`)
)

// harmless reports a command of the list, written directly and with literal
// words. here: it works on the branch the call started on.
func (r PermissionAsk) harmless(c shellCmd, here bool) bool {
	if len(c.w) == 0 || len(c.assigns) > 0 || c.xargs || c.elsewhere || c.chdir || c.flows || c.body || c.inner {
		return false
	}
	// A commit's message is text, whatever it says.
	text, _ := messagesBlanked(shellread.Part{Text: c.raw})
	words, ok := plainWords(text)
	if !ok || !literalText(text) || gitDirWord(words, false) {
		return false
	}
	c.raw = redirectNumber.ReplaceAllString(text, "$1$2")
	w := c.fileWords().args
	if len(w) == 0 || w[0] != words[0] { // behind a wrapper, or a program named by its path
		return false
	}
	if plainReader(w) {
		return true
	}
	key, args := tableKey(w)
	only, listed := harmlessRepo[key]
	if !listed || !plainRepoCommand(w) || only != nil && !only.allow(args) {
		return false
	}
	names := slices.DeleteFunc(slices.Clone(args), func(a string) bool { return strings.HasPrefix(a, "-") })
	switch key {
	case "make":
		return len(names) > 0 && !slices.ContainsFunc(names, func(a string) bool { return !harmlessTarget.MatchString(a) && !makeFilter.MatchString(a) })
	case "go test", "go build", "go vet", "swift build", "swift test": // they run its code
		return !slices.ContainsFunc(args, otherFolder.MatchString)
	case "git branch":
		return len(names) == 0
	case "git fetch": // a refspec moves a branch here
		return !slices.ContainsFunc(names, func(a string) bool { return strings.ContainsAny(a, ":+") })
	case "git push":
		return here && r.pushesOwnBranch(names)
	}
	return true
}

// pushesOwnBranch reports the words of a push that sends the branch the call
// started on, by its name or without one, to origin, and that is not the
// default one.
func (r PermissionAsk) pushesOwnBranch(names []string) bool {
	if r.Branch == nil || r.Branch.Current == "" || r.Branch.Current == "HEAD" || isDefaultBranch(r.Branch.Current) {
		return false
	}
	return len(names) == 0 || names[0] == "origin" &&
		(len(names) == 1 || len(names) == 2 && (names[1] == "HEAD" || names[1] == r.Branch.Current))
}
