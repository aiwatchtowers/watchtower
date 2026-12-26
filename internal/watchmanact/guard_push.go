package watchmanact

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// GuardPush and GuardRef are db.GuardPush and db.GuardRef: what a stopped push
// would do.
type (
	GuardPush = db.GuardPush
	GuardRef  = db.GuardRef
)

// ErrPushNotAlone is ReadGuardPush's answer to a call with two pushes, or with
// a git command before the push that may change what it sends: the commit the
// owner would be asked about is not known yet.
var ErrPushNotAlone = errors.New("the push does not stand alone")

// ErrPushUnnamed is ReadGuardPush's answer to a push that names no remote or
// no branch.
var ErrPushUnnamed = errors.New("the push names no remote or no branch")

var (
	// plainRef is a branch or tag name, or a full ref.
	plainRef = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./+@-]*$`)
	// revision is a commit as git push takes one: a name, HEAD~2, v1^.
	revision   = regexp.MustCompile(`^[A-Za-z0-9_@][A-Za-z0-9_./+@~^-]*$`)
	remoteName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	objectID   = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// quietPush are the options of git push that change nothing about its refs.
// One this file does not know makes the push unreadable, and so does a trial
// run: a yes to it would let the real push through.
var quietPush = []string{"-u", "--set-upstream", "-q", "--quiet", "-v", "--verbose", "--progress", "--no-progress", "--porcelain", "--atomic"}

// forcePush are the options that let a push replace what is on the server.
var forcePush = []string{"-f", "--force", "--force-with-lease", "--force-if-includes"}

// shortFlags is a group of git push's short options without a value (-fu).
var shortFlags = regexp.MustCompile(`^-[ufqvd]{2,}$`)

// keepsRefs are the git commands that move no branch or tag.
var keepsRefs = []string{"status", "log", "show", "diff", "add", "rev-parse", "rev-list", "merge-base", "ls-files", "blame", "describe", "shortlog"}

// ReadGuardPush reads what the push in the owner's stopped call r would do: the
// worktree and remote it works with, and the commit each ref would get. nil is
// a call without such a push. It asks the local repository only, in the folder
// the push works in (dir where the call names none); so a name only the remote
// knows is an error, as is every form it does not read exactly: the call then
// goes back to the agent with what to change (ErrPushUnnamed, ErrPushNotAlone,
// any other error: watchman.WhyPushForm).
func ReadGuardPush(ctx context.Context, run RunFunc, dir string, r watchman.PermissionAsk) (*GuardPush, error) {
	r.Cwd = cmp.Or(r.Cwd, dir)
	call := watchman.ReadOwnerCall(r, nil)
	var push *guardCommand
	for _, a := range call.Actions {
		switch sub, git := gitCommand(a.Words); {
		case git && sub == "" && slices.Contains(a.Words, "push"):
			return nil, errors.New("the push has options before it")
		case sub != "push":
		case push != nil:
			return nil, ErrPushNotAlone
		default:
			push = &guardCommand{words: a.Words, at: a.At, fixed: a.Fixed, dir: a.Dir}
		}
	}
	if push == nil {
		return nil, nil
	}
	return push.read(ctx, run, call)
}

// ReadPlainPush is ReadGuardPush for a call whose text shows no owner's action:
// what its one push would do. Only git knows that a name is a tag. nil for a
// call with no push or with several.
func ReadPlainPush(ctx context.Context, run RunFunc, dir string, r watchman.PermissionAsk) (*GuardPush, error) {
	r.Cwd = cmp.Or(r.Cwd, dir)
	call := watchman.ReadOwnerCall(r, nil)
	var push *guardCommand
	for _, c := range call.Others {
		if sub, _ := gitCommand(c.Words); sub != "push" {
			continue
		}
		if push != nil {
			return nil, nil
		}
		push = &guardCommand{words: c.Words, at: c.At, fixed: c.Fixed, dir: c.Dir}
	}
	if push == nil || len(call.Actions) > 0 {
		return nil, nil
	}
	return push.read(ctx, run, call)
}

// PushStandsAlone reports a call that does nothing beside its one push but
// harmless commands: such a call may run again when the push did not go out.
func PushStandsAlone(r watchman.PermissionAsk, extra []db.WatchmanExtraLimit) bool {
	call := watchman.ReadOwnerCall(r, extra)
	rest := make([][]string, 0, len(call.Actions)+len(call.Others))
	for _, a := range call.Actions {
		if a.Assigned || a.Writes {
			return false
		}
		rest = append(rest, a.Words)
	}
	for _, c := range call.Others {
		if !c.Harmless {
			rest = append(rest, c.Words)
		}
	}
	if len(rest) != 1 {
		return false
	}
	sub, _ := gitCommand(rest[0])
	return sub == "push"
}

// OwnersPushLimit is the limit of a push only git can tell is the owner's: one
// that sends or deletes a tag, or deletes a branch. "" for any other.
func OwnersPushLimit(p *GuardPush) watchman.HardLimit {
	limit := watchman.HardLimit("")
	for _, r := range p.Refs {
		switch {
		case strings.HasPrefix(r.Ref, "refs/tags/"):
			return watchman.LimitTag
		case r.Commit == db.NoCommit:
			limit = watchman.LimitForcePush
		}
	}
	return limit
}

// guardCommand is a git push of a call, and its place in it.
type guardCommand struct {
	words []string
	at    int
	fixed bool
	dir   string
}

// setsGit reports a command that changes what the git commands after it work
// with (export GIT_DIR=…).
func setsGit(words []string) bool {
	return slices.ContainsFunc(words, func(w string) bool { return strings.HasPrefix(w, "GIT_") }) &&
		slices.Contains([]string{"export", "declare", "typeset", "readonly", "unset"}, words[0])
}

func (push guardCommand) read(ctx context.Context, run RunFunc, call watchman.OwnerCall) (*GuardPush, error) {
	if slices.ContainsFunc(call.Others, func(c watchman.OtherCommand) bool { return c.At < push.at && setsGit(c.Words) }) {
		return nil, errors.New("the call sets git's own variables")
	}
	mayMove := func(words []string, at int) bool {
		sub, git := gitCommand(words)
		return at < push.at && (git && !slices.Contains(keepsRefs, sub) || len(words) > 0 && words[0] == "gh" && slices.Contains(words, "checkout"))
	}
	if slices.ContainsFunc(call.Others, func(c watchman.OtherCommand) bool { return mayMove(c.Words, c.At) }) ||
		slices.ContainsFunc(call.Actions, func(a watchman.OwnerAction) bool { return mayMove(a.Words, a.At) }) {
		return nil, ErrPushNotAlone
	}
	if push.dir == "" || !push.fixed {
		return nil, errors.New("the folder or the words of the push are not known")
	}
	args, err := readPushArgs(push.words[slices.Index(push.words, "push")+1:])
	if err != nil {
		return nil, err
	}
	return args.resolve(ctx, run, push.dir)
}

// gitCommand is the git command of words, "" for one behind options other than
// -C; git is false for another program.
func gitCommand(words []string) (sub string, git bool) {
	if len(words) == 0 || words[0] != "git" {
		return "", false
	}
	rest := words[1:]
	if len(rest) > 1 && rest[0] == "-C" {
		rest = rest[2:]
	}
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return "", true
	}
	return rest[0], true
}

// pushArgs is a read git push: the remote and what it names.
type pushArgs struct {
	remote                       string
	specs                        []pushSpec
	tags, followTags, everything bool
	forced                       bool // every ref of it
}

// pushSpec is one refspec; an empty from is a deletion, an empty to the ref
// from is.
type pushSpec struct {
	from, to string
	forced   bool
}

func readPushArgs(words []string) (a pushArgs, err error) {
	var pos []string
	deletes := false
	var opts []string
	for _, w := range words {
		if shortFlags.MatchString(w) {
			for _, o := range w[1:] {
				opts = append(opts, "-"+string(o))
			}
			continue
		}
		opts = append(opts, w)
	}
	for _, w := range opts {
		name, _, _ := strings.Cut(w, "=")
		switch {
		case !strings.HasPrefix(w, "-"):
			pos = append(pos, w)
		case w == "--tags":
			a.tags = true
		case w == "--follow-tags":
			a.followTags = true
		case w == "--all", w == "--branches":
			a.everything = true
		case w == "-d", w == "--delete":
			deletes = true
		case slices.Contains(forcePush, w), name == "--force-with-lease":
			a.forced = true
		case slices.Contains(quietPush, w):
		default:
			return a, fmt.Errorf("the push has the option %s", name)
		}
	}
	if len(pos) == 0 {
		return a, ErrPushUnnamed
	}
	if !remoteName.MatchString(pos[0]) {
		return a, errors.New("the push goes to an address")
	}
	a.remote = pos[0]
	for i := 1; i < len(pos); i++ {
		spec, plus := strings.CutPrefix(pos[i], "+")
		from, to, mapped := strings.Cut(spec, ":")
		switch {
		case spec == "tag" && i+1 < len(pos):
			i++
			from, to = "refs/tags/"+pos[i], ""
			if deletes {
				from, to = "", from
			}
		case deletes && !mapped:
			from, to = "", from
		case deletes, mapped && to == "":
			return a, fmt.Errorf("the push names %q", pos[i])
		}
		if from != "" && !revision.MatchString(from) || to != "" && !plainRef.MatchString(to) || from == "" && to == "" {
			return a, fmt.Errorf("the push names %q", pos[i])
		}
		a.specs = append(a.specs, pushSpec{from: from, to: to, forced: (plus || a.forced) && from != ""})
	}
	if len(a.specs) == 0 && !a.tags && !a.everything {
		return a, ErrPushUnnamed
	}
	return a, nil
}

// localRef is a ref of the local repository.
type localRef struct{ commit, kind string }

// resolve asks the repository of dir what the push would send.
func (a pushArgs) resolve(ctx context.Context, run RunFunc, dir string) (*GuardPush, error) {
	git := func(args ...string) (string, error) {
		out, err := run(ctx, dir, "git", args...)
		return strings.TrimSpace(string(out)), err
	}
	gitDir, err := git("rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, fmt.Errorf("reading the git dir of the push: %w", err)
	}
	if gitDir, err = filepath.EvalSymlinks(gitDir); err != nil {
		return nil, fmt.Errorf("reading the git dir of the push: %w", err)
	}
	list, err := git("remote", "get-url", "--push", "--all", a.remote)
	if err != nil {
		return nil, fmt.Errorf("reading the remote of the push: %w", err)
	}
	var addresses []string // git sends to each, and runs its hook each time
	for _, address := range strings.Split(list, "\n") {
		if address == "" {
			return nil, fmt.Errorf("the remote %s has no address", a.remote)
		}
		addresses = append(addresses, PushAddress(address))
	}
	slices.Sort(addresses)
	list, err = git("for-each-ref", "--format=%(objectname) %(objecttype) %(refname)", "refs/heads", "refs/tags", "refs/remotes/"+a.remote)
	if err != nil {
		return nil, fmt.Errorf("reading the branches of the push: %w", err)
	}
	known := map[string]localRef{}
	for _, line := range strings.Split(list, "\n") {
		if f := strings.SplitN(line, " ", 3); len(f) == 3 {
			known[f[2]] = localRef{commit: f[0], kind: f[1]}
		}
	}
	push := &GuardPush{Remote: a.remote, URLs: addresses, GitDir: gitDir}
	for name, ref := range known {
		if a.tags && strings.HasPrefix(name, "refs/tags/") || a.everything && strings.HasPrefix(name, "refs/heads/") {
			push.Refs = append(push.Refs, GuardRef{Ref: name, Commit: ref.commit, Forced: a.forced})
		}
	}
	for _, spec := range a.specs {
		ref, err := spec.resolve(a.remote, known, git)
		if err != nil {
			return nil, err
		}
		ref.Forced = spec.forced
		if !slices.Contains(push.Refs, ref) {
			if slices.ContainsFunc(push.Refs, func(r GuardRef) bool { return r.Ref == ref.Ref }) {
				return nil, fmt.Errorf("the push names %s twice", ref.Ref)
			}
			push.Refs = append(push.Refs, ref)
		} else if !a.tags && !a.everything {
			return nil, fmt.Errorf("the push names %s twice", ref.Ref)
		}
	}
	if a.followTags {
		if err := addFollowedTags(push, known, git); err != nil {
			return nil, err
		}
	}
	if len(push.Refs) == 0 {
		return nil, errors.New("the push has nothing to send")
	}
	slices.SortFunc(push.Refs, func(x, y GuardRef) int { return cmp.Compare(x.Ref, y.Ref) })
	return push, nil
}

// addFollowedTags adds the annotated tags on what the push sends.
func addFollowedTags(p *GuardPush, known map[string]localRef, git func(...string) (string, error)) error {
	for _, ref := range slices.Clone(p.Refs) {
		if ref.Commit == db.NoCommit {
			continue
		}
		list, err := git("for-each-ref", "--merged="+ref.Commit, "--format=%(refname)", "refs/tags")
		if err != nil {
			return fmt.Errorf("reading the tags of the push: %w", err)
		}
		for _, name := range strings.Fields(list) {
			if known[name].kind == "tag" && !slices.ContainsFunc(p.Refs, func(r GuardRef) bool { return r.Ref == name }) {
				p.Refs = append(p.Refs, GuardRef{Ref: name, Commit: known[name].commit, Forced: ref.Forced})
			}
		}
	}
	return nil
}

// resolve is the full ref s sends to and what it sends. A short name that may
// be a branch as well as a tag is an error: git asks the remote which.
func (s pushSpec) resolve(remote string, known map[string]localRef, git func(...string) (string, error)) (GuardRef, error) {
	has := func(ref string) bool { _, ok := known[ref]; return ok }
	branch := func(name string) bool { return has("refs/heads/"+name) || has("refs/remotes/"+remote+"/"+name) }
	tag := func(name string) bool { return has("refs/tags/" + name) }
	if s.from == "" {
		switch {
		case strings.HasPrefix(s.to, "refs/"):
			return GuardRef{Ref: s.to, Commit: db.NoCommit}, nil
		case branch(s.to) && !tag(s.to):
			return GuardRef{Ref: "refs/heads/" + s.to, Commit: db.NoCommit}, nil
		case tag(s.to) && !branch(s.to):
			return GuardRef{Ref: "refs/tags/" + s.to, Commit: db.NoCommit}, nil
		}
		return GuardRef{}, fmt.Errorf("%s is no branch or tag known here", s.to)
	}
	var source string // the ref from is, "" for a commit
	switch isBranch, isTag := has("refs/heads/"+s.from), tag(s.from); {
	case s.from == "HEAD" || s.from == "@":
		source, _ = git("symbolic-ref", "--quiet", "HEAD") // none: a detached HEAD
	case has(s.from):
		source = s.from
	case isBranch && isTag:
		return GuardRef{}, fmt.Errorf("%s is a branch and a tag", s.from)
	case isBranch:
		source = "refs/heads/" + s.from
	case isTag:
		source = "refs/tags/" + s.from
	}
	commit := known[source].commit
	if commit == "" {
		var err error
		if commit, err = git("rev-parse", "--verify", "--quiet", "--end-of-options", s.from); err != nil {
			return GuardRef{}, fmt.Errorf("reading %s: %w", s.from, err)
		}
	}
	if !objectID.MatchString(commit) {
		return GuardRef{}, fmt.Errorf("%s is no commit", s.from)
	}
	to := cmp.Or(s.to, source)
	switch fromTag := strings.HasPrefix(source, "refs/tags/"); {
	case strings.HasPrefix(to, "refs/"):
	case to == "":
		return GuardRef{}, fmt.Errorf("the push of %s names no branch", s.from)
	case strings.HasPrefix(to, "heads/"), strings.HasPrefix(to, "tags/"), fromTag && branch(to), !fromTag && tag(to):
		return GuardRef{}, fmt.Errorf("%s may be a branch or a tag", to)
	case fromTag:
		to = "refs/tags/" + to
	default:
		to = "refs/heads/" + to
	}
	return GuardRef{Ref: to, Commit: commit}, nil
}

// PushAddress is a remote's address as GuardPush keeps it: a hash, since the
// address can hold a password.
func PushAddress(url string) string {
	sum := sha256.Sum256([]byte(url))
	return hex.EncodeToString(sum[:])
}

// ParsePushRefs reads the lines git gives its pre-push hook, "<local ref>
// <local object> <remote ref> <remote object>" each; old are the remote
// objects. A line of another shape is an error.
func ParsePushRefs(text string) (refs []GuardRef, old []string, err error) {
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		f := strings.Split(line, " ")
		if len(f) != 4 || slices.Contains(f, "") {
			return nil, nil, errors.New("the push has a line that cannot be read")
		}
		ref := GuardRef{Ref: f[2], Commit: f[1]}
		if strings.Trim(ref.Commit, "0") == "" {
			ref.Commit = db.NoCommit
		}
		refs, old = append(refs, ref), append(old, f[3])
	}
	return refs, old, nil
}

// MarkForced marks the refs of a push that would replace what the server has
// (old, from ParsePushRefs): a tag that is there, and a branch whose commit is
// not in what it gets, or is not known here.
func MarkForced(ctx context.Context, run RunFunc, gitDir string, refs []GuardRef, old []string) {
	for i, r := range refs {
		if r.Commit == db.NoCommit || strings.Trim(old[i], "0") == "" {
			continue
		}
		refs[i].Forced = true
		if !strings.HasPrefix(r.Ref, "refs/tags/") && objectID.MatchString(old[i]) && objectID.MatchString(r.Commit) {
			_, err := run(ctx, gitDir, "git", "--git-dir="+gitDir, "merge-base", "--is-ancestor", old[i], r.Commit)
			refs[i].Forced = err != nil
		}
	}
}
