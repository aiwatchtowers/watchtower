package workbenchgit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"watchtower/internal/gitbin"
)

// The git half of the automation recipes that commit themselves (spec
// 2026-12-27 §3): read origin's main, build a commit of one recipe file on
// top of it, push that commit with the owner's hooks and credentials. Until
// the push lands nothing of the folder changes — not its index, files,
// branch or HEAD.

const (
	// defaultPushTimeout bounds a push, its pre-push hook included.
	defaultPushTimeout = 5 * time.Minute
	// pushDetailLimit caps PushOutcome.Detail, in characters.
	pushDetailLimit = 2000
	// unmergedIndex is RecipeVersions.Index of a file in conflict: it is no
	// blob id, so it equals no version of the file.
	unmergedIndex = "unmerged"

	heads       = "refs/heads/"
	originHeads = "refs/remotes/" + Remote + "/"
)

var (
	// ErrNoDefaultBranch: origin names no default branch (an empty
	// repository, a detached HEAD).
	ErrNoDefaultBranch = errors.New("origin has no default branch")
	// ErrForkPushURL: origin pushes to another repository than it fetches
	// from, so a push would not reach the main that was read.
	ErrForkPushURL = errors.New("origin pushes to a different repository than it fetches from")
	// ErrNotRegularFile: the recipe's path holds a symlink, a folder or a
	// submodule, on main, in HEAD or on disk.
	ErrNotRegularFile = errors.New("the recipe is not a regular file")
)

// MainRef is origin's default branch and its commit.
type MainRef struct{ Branch, Commit string }

// ownerPushKey marks a context whose git calls all run as the owner's own
// push does (gitbin.ExecOwnerPush): the repository's hooks and the owner's
// credential helpers stay, no prompt.
type ownerPushKey struct{}

func withOwnerPush(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerPushKey{}, true)
}

func isOwnerPush(ctx context.Context) bool {
	v, _ := ctx.Value(ownerPushKey{}).(bool)
	return v
}

// ownerPushArgs keeps a fetch off origin/HEAD, which git 2.48 and later
// would create or move, and off the repository's hooks: only the push runs
// those.
func ownerPushArgs(args []string) []string {
	if len(args) == 0 || args[0] != "fetch" {
		return args
	}
	return append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "remote." + Remote + ".followRemoteHEAD=never"}, args...)
}

// indexFileKey carries the private index file a call works on.
type indexFileKey struct{}

func withIndexFile(ctx context.Context, path string) context.Context {
	return context.WithValue(ctx, indexFileKey{}, path)
}

func indexEnv(ctx context.Context) []string {
	path, ok := ctx.Value(indexFileKey{}).(string)
	if !ok {
		return nil
	}
	return []string{"GIT_INDEX_FILE=" + path}
}

// openRecipe is open for the recipe calls: what git prints loses the user
// and token of every address, so none reaches an error or a stored detail.
func openRecipe(o Options) (*repo, error) {
	r, err := open(o)
	if err != nil {
		return nil, err
	}
	run := r.o.Run
	r.o.Run = func(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, int, error) {
		out, code, err := run(ctx, dir, stdin, name, args...)
		var re *runError
		if errors.As(err, &re) {
			re.stderr = withoutUserinfo(re.stderr)
		}
		return out, code, err
	}
	return r, nil
}

var urlUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s]*@`)

func withoutUserinfo(text string) string { return urlUserinfo.ReplaceAllString(text, "$1") }

// openTop opens the folder's repository for calls from its top level.
func openTop(ctx context.Context, o Options) (*repo, paths, error) {
	r, err := openRecipe(o)
	if err != nil {
		return nil, paths{}, err
	}
	p, err := r.locatePaths(ctx)
	if err != nil {
		return nil, paths{}, err
	}
	top := &repo{o: r.o, bin: r.bin}
	top.o.Folder = p.topLevel
	return top, p, nil
}

// recipePath is rel, a path below the bench folder, from the top level.
func recipePath(ctx context.Context, o Options, rel string) (string, error) {
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("the recipe path %q leaves the folder", rel)
	}
	r, err := openRecipe(o)
	if err != nil {
		return "", err
	}
	prefix, err := r.git(ctx, "rev-parse", "--show-prefix")
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(filepath.Join(strings.TrimSuffix(string(prefix), "\n"), rel)), nil
}

// FetchMain asks origin for its default branch's name and fetches that
// branch into its remote-tracking ref. origin/HEAD, which the coach reads,
// is never written.
func FetchMain(ctx context.Context, o Options) (MainRef, error) {
	ctx = gitbin.WithProcessGroup(ctx)
	r, p, err := openTop(ctx, o)
	if err != nil {
		return MainRef{}, err
	}
	if err := checkPushURL(ctx, r); err != nil {
		return MainRef{}, err
	}
	branch, err := defaultBranch(ctx, o, r)
	if err != nil {
		return MainRef{}, err
	}
	if err := fetchBranchRef(ctx, o, r, p, branch); err != nil {
		return MainRef{}, err
	}
	main, ok, err := trackedBranch(ctx, r, branch)
	if err == nil && !ok {
		err = fmt.Errorf("%s%s is missing after its fetch", originHeads, branch)
	}
	return main, err
}

// checkPushURL is ErrForkPushURL unless every address origin pushes to is
// the repository it fetches from. The addresses stay out of the error: one
// may hold a token.
func checkPushURL(ctx context.Context, r *repo) error {
	from, err := r.git(ctx, "remote", "get-url", Remote)
	if err != nil {
		return err
	}
	urls, err := pushURLs(ctx, r)
	if err != nil {
		return err
	}
	for _, to := range urls {
		if !samePushTarget(strings.TrimSuffix(string(from), "\n"), to) {
			return ErrForkPushURL
		}
	}
	return nil
}

// samePushTarget is sameRepository, but two addresses of one scheme on
// different ports are two servers.
func samePushTarget(from, to string) bool {
	fromScheme, fromPort := schemePort(from)
	toScheme, toPort := schemePort(to)
	return sameRepository(from, to) && (fromScheme != toScheme || fromPort == toPort)
}

// schemePort is an address's scheme and port, the scheme's own port when it
// names none. An scp-like address is ssh.
func schemePort(raw string) (scheme, port string) {
	if !strings.Contains(raw, "://") {
		return "ssh", "22"
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", ""
	}
	if port = u.Port(); port == "" {
		port = map[string]string{"https": "443", "http": "80", "ssh": "22", "git": "9418"}[u.Scheme]
	}
	return u.Scheme, port
}

// defaultBranch is the branch origin's HEAD names, asked over the network.
func defaultBranch(ctx context.Context, o Options, r *repo) (string, error) {
	nctx, cancel := context.WithTimeout(withOwnerPush(ctx), budget(o))
	defer cancel()
	out, err := r.git(nctx, "ls-remote", "--symref", Remote, "HEAD")
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(out)) {
		ref, isRef := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "ref: "+heads)
		branch, isHead := strings.CutSuffix(ref, "\tHEAD")
		if !isRef || !isHead {
			continue
		}
		_, code, err := r.run(ctx, "check-ref-format", heads+branch)
		if code == 1 { // the server sent a name git would not take
			return "", ErrNoDefaultBranch
		}
		return branch, err
	}
	return "", ErrNoDefaultBranch
}

// fetchBranchRef fetches one branch into its remote-tracking ref, under the
// worktree lock for the reason fetchBase gives, and no other: an empty
// --refmap keeps the owner's own remote.origin.fetch mappings out of it.
func fetchBranchRef(ctx context.Context, o Options, r *repo, p paths, branch string) error {
	unlock, err := LockWorktrees(ctx, p.commonDir)
	if err != nil {
		return err
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(withOwnerPush(ctx), budget(o))
	defer cancel()
	_, err = r.git(ctx, "fetch", "--quiet", "--no-write-fetch-head", "--no-tags", "--no-recurse-submodules",
		"--no-auto-maintenance", "--refmap=", Remote, "+"+heads+branch+":"+originHeads+branch)
	return err
}

// trackedBranch is origin's branch as last fetched; false when it has no
// remote-tracking ref.
func trackedBranch(ctx context.Context, r *repo, branch string) (MainRef, bool, error) {
	ref := originHeads + branch
	out, err := r.git(ctx, "for-each-ref", "--format=%(refname) %(objectname)", ref)
	if err != nil {
		return MainRef{}, false, err
	}
	for line := range strings.Lines(string(out)) { // the pattern also matches refs below ref/
		if commit, ok := strings.CutPrefix(line, ref+" "); ok {
			return MainRef{Branch: branch, Commit: strings.TrimSpace(commit)}, true, nil
		}
	}
	return MainRef{}, false, nil
}

// LocalMain is main without the network: the first of remembered (the name
// the server gave last), origin/HEAD, main and master that has a
// remote-tracking ref. false when none has.
func LocalMain(ctx context.Context, o Options, remembered string) (MainRef, bool, error) {
	ctx = gitbin.WithProcessGroup(ctx)
	r, err := openRecipe(o)
	if err != nil {
		return MainRef{}, false, err
	}
	out, code, err := r.run(ctx, "symbolic-ref", "--quiet", originHeads+"HEAD")
	if err != nil && code != 1 { // 1: there is none
		return MainRef{}, false, err
	}
	head, _ := strings.CutPrefix(strings.TrimSpace(string(out)), originHeads)
	for _, branch := range []string{remembered, head, "main", "master"} {
		if branch == "" {
			continue
		}
		if main, ok, err := trackedBranch(ctx, r, branch); ok || err != nil {
			return main, ok, err
		}
	}
	return MainRef{}, false, nil
}

// RecipeVersions are the blob ids of one recipe file, "" where there is no
// file. An index entry in conflict has an id no blob has.
type RecipeVersions struct {
	Main, Head, Index, File string
	// HeadCommit is "" with an unborn HEAD.
	HeadCommit string
	// OnMain: HEAD is the branch main.Branch.
	OnMain bool
}

// ReadRecipeVersions reads every version of the file rel, relative to the
// folder. ErrNotRegularFile when one of them is not a regular file.
func ReadRecipeVersions(ctx context.Context, o Options, rel string, main MainRef) (RecipeVersions, error) {
	ctx = gitbin.WithProcessGroup(ctx)
	v, err := readRecipeVersions(ctx, o, rel, main)
	if err != nil {
		return RecipeVersions{}, err
	}
	return v, nil
}

func readRecipeVersions(ctx context.Context, o Options, rel string, main MainRef) (v RecipeVersions, err error) {
	r, _, err := openTop(ctx, o)
	if err != nil {
		return v, err
	}
	path, err := recipePath(ctx, o, rel)
	if err != nil {
		return v, err
	}
	if err := readHead(ctx, r, main, &v); err != nil {
		return v, err
	}
	for _, at := range []struct {
		commit string
		blob   *string
	}{{main.Commit, &v.Main}, {v.HeadCommit, &v.Head}} {
		if at.commit == "" {
			continue
		}
		if _, *at.blob, err = recipeAt(ctx, r, at.commit, path); err != nil {
			return v, err
		}
	}
	if v.Index, err = indexBlob(ctx, r, path); err != nil {
		return v, err
	}
	v.File, err = fileBlob(ctx, r, filepath.Join(o.Folder, rel))
	return v, err
}

// readHead fills in where HEAD is relative to main.
func readHead(ctx context.Context, r *repo, main MainRef, v *RecipeVersions) error {
	out, code, err := r.run(ctx, "symbolic-ref", "--quiet", "HEAD")
	if err != nil && code != 1 { // 1: detached
		return err
	}
	v.OnMain = strings.TrimSpace(string(out)) == heads+main.Branch
	v.HeadCommit, err = headCommit(ctx, r)
	return err
}

// mergeBase is the last commit two commits share, "" for no common history.
func mergeBase(ctx context.Context, r *repo, a, b string) (string, error) {
	out, code, err := r.run(ctx, noReplace, "merge-base", a, b)
	if code == 1 {
		return "", nil
	}
	return strings.TrimSpace(string(out)), err
}

// RecipeBase is what the folder was built on at one of its commits: the
// recipe's blob there and in that commit's merge base with main, "" where
// there is no file.
type RecipeBase struct {
	Own, Merge  string
	MergeCommit string // "" with no common history
}

// ReadRecipeBase reads the file rel at base. A base the repository does not
// have, or "", is the zero RecipeBase, not an error: nothing is known of it.
func ReadRecipeBase(ctx context.Context, o Options, rel, base string, main MainRef) (b RecipeBase, err error) {
	ctx = gitbin.WithProcessGroup(ctx)
	r, _, err := openTop(ctx, o)
	if err != nil {
		return b, err
	}
	if ok, err := haveCommits(ctx, r, base); !ok || err != nil {
		return b, err
	}
	path, err := recipePath(ctx, o, rel)
	if err != nil {
		return b, err
	}
	merge, err := mergeBase(ctx, r, base, main.Commit)
	if err != nil {
		return b, err
	}
	var own, shared string
	if _, own, err = recipeAt(ctx, r, base, path); err == nil && merge != "" {
		_, shared, err = recipeAt(ctx, r, merge, path)
	}
	if err != nil {
		return b, err
	}
	return RecipeBase{Own: own, Merge: shared, MergeCommit: merge}, nil
}

// haveCommits reports whether the repository has each of ids, a full commit id.
func haveCommits(ctx context.Context, r *repo, ids ...string) (bool, error) {
	for _, id := range ids {
		if !shaPattern.MatchString(id) {
			return false, nil
		}
	}
	out, _, err := r.o.Run(ctx, r.o.Folder, []byte(strings.Join(ids, "\n")+"\n"), r.bin, noReplace, "cat-file", "--batch-check=%(objecttype)")
	return err == nil && string(out) == strings.Repeat("commit\n", len(ids)), err
}

// HeadCommit is the commit HEAD names, "" while the branch has none.
func HeadCommit(ctx context.Context, o Options) (string, error) {
	r, err := openRecipe(o)
	if err != nil {
		return "", err
	}
	return headCommit(gitbin.WithProcessGroup(ctx), r)
}

func headCommit(ctx context.Context, r *repo) (string, error) {
	out, code, err := r.run(ctx, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if code == 1 { // unborn
		return "", nil
	}
	return strings.TrimSpace(string(out)), err
}

// recipeAt is the mode and blob of path in a commit, "" for no file.
func recipeAt(ctx context.Context, r *repo, commit, path string) (mode, blob string, err error) {
	out, err := r.readObject(ctx, "--literal-pathspecs", "ls-tree", "--full-tree", "-z", commit, "--", path)
	if err != nil || len(out) == 0 {
		return "", "", err
	}
	entry, _, _ := strings.Cut(string(out), "\t") // <mode> <type> <id>\t<path>
	f := strings.Fields(entry)
	if len(f) != 3 {
		return "", "", fmt.Errorf("git ls-tree: unexpected output %q", out)
	}
	if !regularMode(f[0]) {
		return "", "", fmt.Errorf("%w: %s has mode %s in %s", ErrNotRegularFile, path, f[0], commit)
	}
	return f[0], f[2], nil
}

func regularMode(mode string) bool { return mode == "100644" || mode == "100755" }

func indexBlob(ctx context.Context, r *repo, path string) (string, error) {
	e, err := indexEntry(ctx, r, path)
	if err == nil && e.mode != "" && !regularMode(e.mode) {
		return "", fmt.Errorf("%w: %s has mode %s in the index", ErrNotRegularFile, path, e.mode)
	}
	return e.blob, err
}

func fileBlob(ctx context.Context, r *repo, file string) (string, error) {
	info, err := os.Lstat(file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	case err != nil:
		return "", err
	case !info.Mode().IsRegular():
		return "", fmt.Errorf("%w: %s on disk", ErrNotRegularFile, filepath.Base(file))
	}
	text, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	return hashBlob(ctx, r, text)
}

// hashBlob is text's blob id, its bytes as they are: no filter and no line
// ending conversion. args adds "-w" to store it.
func hashBlob(ctx context.Context, r *repo, text []byte, args ...string) (string, error) {
	args = append(append([]string{"hash-object"}, args...), "--no-filters", "--stdin")
	out, _, err := r.o.Run(ctx, r.o.Folder, text, r.bin, args...)
	return strings.TrimSpace(string(out)), err
}

// RecipeBlobID is the blob id text has in the folder's repository; nothing
// is stored.
func RecipeBlobID(ctx context.Context, o Options, text []byte) (string, error) {
	r, err := openRecipe(o)
	if err != nil {
		return "", err
	}
	return hashBlob(gitbin.WithProcessGroup(ctx), r, text)
}

// ErrNotOnThisMac is a read under WithoutLazyFetch of an object that a
// partial clone left on origin.
var ErrNotOnThisMac = errors.New("not on this Mac")

// localReadsKey marks a context whose reads must stay on this Mac.
type localReadsKey struct{}

// WithoutLazyFetch keeps ctx's reads off the network: in a partial clone git
// would else fetch the objects a read asks for.
func WithoutLazyFetch(ctx context.Context) context.Context {
	return context.WithValue(ctx, localReadsKey{}, true)
}

func isWithoutLazyFetch(ctx context.Context) bool {
	v, _ := ctx.Value(localReadsKey{}).(bool)
	return v
}

// readEnv is what a read of ctx adds to git's environment.
func readEnv(ctx context.Context) []string {
	env := indexEnv(ctx)
	if isWithoutLazyFetch(ctx) {
		// An older git knows only the second one.
		env = append(env, "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	}
	return env
}

// noReplace is git's option to read objects as they are. A replace ref
// (`git replace`) is this Mac's own view: with it a read of main shows, and a
// commit built on main holds, what origin does not have.
const noReplace = "--no-replace-objects"

// readObject is a git call that reads objects of a commit, without replace
// refs. git says a missing
// one in several ways, all of them as a failure.
func (r *repo) readObject(ctx context.Context, args ...string) ([]byte, error) {
	out, code, err := r.run(ctx, append([]string{noReplace}, args...)...)
	if code > 0 && isWithoutLazyFetch(ctx) {
		err = fmt.Errorf("%w: %w", ErrNotOnThisMac, err)
	}
	return out, err
}

// RecipeOnMain is rel's blob and bytes in main's commit, "" and nil for no
// file.
func RecipeOnMain(ctx context.Context, o Options, rel string, main MainRef) (blob string, text []byte, err error) {
	ctx = gitbin.WithProcessGroup(ctx)
	r, _, err := openTop(ctx, o)
	if err != nil {
		return "", nil, err
	}
	path, err := recipePath(ctx, o, rel)
	if err != nil {
		return "", nil, err
	}
	if _, blob, err = recipeAt(ctx, r, main.Commit, path); err != nil || blob == "" {
		return "", nil, err
	}
	text, err = r.readObject(ctx, "cat-file", "blob", blob)
	return blob, text, err
}

// BringRecipe makes sure that main's text of rel is on this Mac: a partial
// clone's fetch leaves it on origin. It asks origin as the owner's push does.
func BringRecipe(ctx context.Context, o Options, rel string, main MainRef) error {
	ctx, cancel := context.WithTimeout(withOwnerPush(ctx), budget(o))
	defer cancel()
	_, _, err := RecipeOnMain(ctx, o, rel, main)
	return err
}

// IsAncestor reports whether commit is of or one of its ancestors. A commit
// the repository does not have is false, not an error.
func IsAncestor(ctx context.Context, o Options, commit, of string) (bool, error) {
	ctx = gitbin.WithProcessGroup(ctx)
	r, err := openRecipe(o)
	if err != nil {
		return false, err
	}
	if ok, err := haveCommits(ctx, r, commit, of); !ok || err != nil {
		return false, err
	}
	_, code, err := r.run(ctx, noReplace, "merge-base", "--is-ancestor", commit, of)
	if code == 1 {
		return false, nil
	}
	return err == nil, err
}

// RecipeCommit is one change of one recipe file on top of Main.
type RecipeCommit struct {
	Rel, Slug string // Rel is relative to the folder
	Delete    bool
	Text      []byte
	Main      MainRef
}

// BuildRecipeCommit makes the commit of c in the object store, through an
// index file of its own; no ref names it. blob is the file's id, "" for a
// delete. A change main already holds makes an empty commit: the caller
// compares the blobs first.
func BuildRecipeCommit(ctx context.Context, o Options, c RecipeCommit) (commit, blob string, err error) {
	ctx = gitbin.WithProcessGroup(ctx)
	r, p, err := openTop(ctx, o)
	if err != nil {
		return "", "", err
	}
	path, err := recipePath(ctx, o, c.Rel)
	if err != nil {
		return "", "", err
	}
	mode, old, err := recipeAt(ctx, r, c.Main.Commit, path)
	if err != nil {
		return "", "", err
	}
	if err := makeScratch(o.Scratch); err != nil {
		return "", "", err
	}
	index := recipeScratch(o.Scratch, "recipe-index", p.commonDir)
	if err := removeIndex(index); err != nil { // a killed run's leftover
		return "", "", err
	}
	defer func() { err = errors.Join(err, removeIndex(index)) }()
	tree, blob, err := recipeTree(withIndexFile(ctx, index), r, c, path, mode)
	if err != nil {
		return "", "", err
	}
	// Without an identity git would make one up from the login and host name.
	out, err := r.git(ctx, "-c", "user.useConfigOnly=true", "commit-tree", tree, "-p", c.Main.Commit, "-m", recipeMessage(c, old != ""))
	return strings.TrimSpace(string(out)), blob, err
}

func recipeMessage(c RecipeCommit, onMain bool) string {
	verb := "add"
	switch {
	case c.Delete:
		verb = "delete"
	case onMain:
		verb = "update"
	}
	return "automations: " + verb + " " + c.Slug
}

// recipeTree is main's tree with c applied; ctx carries the index file it
// is put together in. mode is the file's on main, "" when it is not there.
func recipeTree(ctx context.Context, r *repo, c RecipeCommit, path, mode string) (tree, blob string, err error) {
	if _, err := r.git(ctx, noReplace, "read-tree", c.Main.Commit); err != nil {
		return "", "", err
	}
	change := []string{"update-index", "--force-remove", "--", path}
	if !c.Delete {
		if blob, err = hashBlob(ctx, r, c.Text, "-w"); err != nil {
			return "", "", err
		}
		if mode == "" {
			mode = "100644"
		}
		change = []string{"update-index", "--add", "--cacheinfo", mode + "," + blob + "," + path}
	}
	if _, err := r.git(ctx, change...); err != nil {
		return "", "", err
	}
	out, err := r.git(ctx, "write-tree")
	return strings.TrimSpace(string(out)), blob, err
}

func makeScratch(dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("Options.Scratch must be an absolute path")
	}
	return os.MkdirAll(dir, 0o700)
}

// recipeScratch is a repository's own path of one kind below scratch: the
// same on every run, so each run removes what a killed one left.
func recipeScratch(scratch, kind, commonDir string) string {
	if resolved, err := filepath.EvalSymlinks(commonDir); err == nil {
		commonDir = resolved
	}
	sum := sha256.Sum256([]byte(commonDir))
	return filepath.Join(scratch, kind+"-"+hex.EncodeToString(sum[:8]))
}

func removeIndex(index string) error {
	for _, name := range []string{index, index + ".lock"} {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// PushVerdict is how a push ended.
type PushVerdict string

const (
	PushOK            PushVerdict = "ok"
	PushRaced         PushVerdict = "raced"          // main moved, or somebody else is pushing
	PushRemoteRefused PushVerdict = "remote_refused" // a protected branch, a server hook
	PushHookRefused   PushVerdict = "hook_refused"   // the folder's pre-push hook
	PushTimedOut      PushVerdict = "timed_out"
	PushUnreachable   PushVerdict = "unreachable" // no connection to origin, or it broke
	PushFailed        PushVerdict = "failed"
)

// PushOutcome is a verdict with the last lines git or the hook printed, at
// most 2000 characters.
type PushOutcome struct {
	Verdict PushVerdict
	Detail  string
}

// PushRecipeCommit pushes commit to main.Branch of origin, never forced, as
// the owner's own push from the folder would run: its pre-push hook, its
// credentials, no prompt. commit must be one commit on top of main, and git
// is told to push only while origin's branch still is main.Commit: with both,
// every accepted push is a fast-forward by one commit, and one onto a main
// that was reset meanwhile is refused (PushRaced).
//
// A hook main has and the folder's branch does not runs from a scratch
// checkout of main; when that cannot be made, or it cannot be told whether
// main has one, nothing is pushed. An error means no push was tried, or ctx
// ended during it.
func PushRecipeCommit(ctx context.Context, o Options, commit string, main MainRef) (PushOutcome, error) {
	if !shaPattern.MatchString(commit) || !shaPattern.MatchString(main.Commit) || main.Branch == "" {
		return PushOutcome{}, errors.New("a push needs a commit and main")
	}
	ctx = gitbin.WithProcessGroup(ctx)
	r, p, err := openTop(ctx, o)
	if err != nil {
		return PushOutcome{}, err
	}
	if err := builtOnMainAlone(ctx, r, commit, main); err != nil {
		return PushOutcome{}, err
	}
	if err := makeScratch(o.Scratch); err != nil {
		return PushOutcome{}, err
	}
	scratch := recipeScratch(o.Scratch, "recipe-main", p.commonDir)
	if _, err := os.Lstat(scratch); err == nil { // a killed run's leftover
		removeScratch(ctx, o, r, p, scratch)
	}
	hook, err := hookOnlyOnMain(ctx, r, p, main)
	if err != nil {
		return PushOutcome{}, fmt.Errorf("looking for the pre-push hook: %w", err)
	}
	if hook == "" {
		return pushCommit(ctx, o, r, nil, commit, main)
	}
	defer removeScratch(ctx, o, r, p, scratch)
	if err := checkOutMain(ctx, o, r, p, scratch, main); err != nil {
		return PushOutcome{}, fmt.Errorf("checking out main for its pre-push hook: %w", err)
	}
	s := &repo{o: r.o, bin: r.bin}
	s.o.Folder = scratch
	config, err := scratchConfig(ctx, r, s, hook)
	if err != nil {
		return PushOutcome{}, err
	}
	return pushCommit(ctx, o, s, config, commit, main)
}

// ClearLeftCheckout removes the checkout of main that a killed push of the
// folder's repository left in o.Scratch. One left half-added fails every fetch
// of the repository (TestWorktreeLock_FetchFailsOnAHalfAddedWorktree), so it
// goes before the first one. A push that still runs uses the same checkout:
// the caller holds the lock that allows one push at a time.
func ClearLeftCheckout(ctx context.Context, o Options) error {
	ctx = gitbin.WithProcessGroup(ctx)
	r, p, err := openTop(ctx, o)
	if err != nil {
		return err
	}
	scratch := recipeScratch(o.Scratch, "recipe-main", p.commonDir)
	if _, err := os.Lstat(scratch); err == nil || len(registrations(p, scratch)) > 0 {
		removeScratch(ctx, o, r, p, scratch)
	}
	return nil
}

// builtOnMainAlone refuses a commit whose parents are not exactly
// main.Commit. It reads the commit as it is sent, without replace refs.
func builtOnMainAlone(ctx context.Context, r *repo, commit string, main MainRef) error {
	raw, err := r.git(ctx, noReplace, "cat-file", "commit", commit)
	if err != nil {
		return err
	}
	header, _, _ := strings.Cut(string(raw), "\n\n")
	var parents []string
	for line := range strings.Lines(header) {
		if id, ok := strings.CutPrefix(line, "parent "); ok {
			parents = append(parents, strings.TrimSpace(id))
		}
	}
	if len(parents) != 1 || parents[0] != main.Commit {
		return fmt.Errorf("%s is not one commit on top of %s", commit, main.Commit)
	}
	return nil
}

// pushContext is ctx with the push limit.
func pushContext(ctx context.Context, o Options) (context.Context, context.CancelFunc) {
	if o.PushContext != nil {
		return o.PushContext(ctx)
	}
	return context.WithTimeout(ctx, defaultPushTimeout)
}

// checkOutMain adds a detached worktree of main at dir, the whole tree even
// when the folder's checkout is sparse. The add runs no hook.
func checkOutMain(ctx context.Context, o Options, r *repo, p paths, dir string, main MainRef) error {
	ctx, cancel := pushContext(ctx, o)
	defer cancel()
	ctx = gitbin.WithProcessGroup(ctx)
	unlock, err := LockWorktrees(ctx, p.commonDir)
	if err != nil {
		return err
	}
	defer unlock()
	clearScratch(ctx, r, p, dir)
	_, err = r.git(ctx, "-c", "core.sparseCheckout=false", "worktree", "add", "--detach", dir, main.Commit)
	return err
}

func pushCommit(ctx context.Context, o Options, r *repo, config []string, commit string, main MainRef) (PushOutcome, error) {
	if o.BeforePush != nil {
		if err := o.BeforePush(ctx); err != nil {
			return PushOutcome{}, err
		}
	}
	pctx, cancel := pushContext(ctx, o)
	defer cancel()
	ref := heads + main.Branch
	refspec := commit + ":" + ref
	args := append(config, "push", "--porcelain", "--no-follow-tags", "--no-recurse-submodules",
		"--force-with-lease="+ref+":"+main.Commit, Remote, refspec)
	out, code, err := r.run(withOwnerPush(gitbin.WithProcessGroup(pctx)), args...)
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		// ErrWaitDelay: git exited 0, a process its hook left still had the output.
		return PushOutcome{Verdict: PushOK}, nil
	case ctx.Err() != nil:
		return PushOutcome{}, err
	case pctx.Err() != nil:
		return PushOutcome{Verdict: PushTimedOut}, nil
	}
	var exited *exec.ExitError
	if !errors.As(err, &exited) { // git did not start: this Mac's trouble, no answer
		return PushOutcome{}, err
	}
	return refusedPush(string(out), code, err, refspec), nil
}

// refusedPush reads a push that exited non-zero.
func refusedPush(out string, code int, err error, refspec string) PushOutcome {
	res := PushOutcome{Verdict: PushFailed}
	var re *runError
	if errors.As(err, &re) {
		res.Detail = withoutGitLines(re.stderr)
	}
	fallback := err.Error()
	if summary, ok := refLine(out, refspec); ok {
		res.Verdict, fallback = refVerdict(summary), summary
	} else if code == 1 && !endsInTransport(res.Detail) {
		res.Verdict, fallback = PushHookRefused, out // the hook's own stdout
	}
	if res.Verdict == PushFailed && re != nil && connectionFailed(re.stderr, res.Detail) {
		res.Verdict = PushUnreachable
	}
	if res.Detail == "" {
		res.Detail = withoutUserinfo(withoutGitLines(fallback))
	}
	if d := []rune(res.Detail); len(d) > pushDetailLimit {
		res.Detail = string(d[len(d)-pushDetailLimit:])
	}
	return res
}

// connectionFailed: origin was not reached, or the connection broke. An HTTP
// status is an answer of the server, whatever git says after it.
func connectionFailed(stderr, detail string) bool {
	own := withoutRemoteLines(stderr)
	if strings.Contains(own, "RPC failed; HTTP ") {
		return false
	}
	return endsInTransport(detail) || containsAny(own, networkFailures)
}

// withoutRemoteLines drops what the server said: its own trouble with
// another host is not ours with it.
func withoutRemoteLines(text string) string {
	var own strings.Builder
	for line := range strings.Lines(text) {
		if !strings.HasPrefix(line, "remote:") {
			own.WriteString(line)
		}
	}
	return own.String()
}

// endsInTransport: the last line git printed says that the connection broke
// after the hook had passed; git exits 1 without a ref line then too.
func endsInTransport(detail string) bool {
	last := strings.ToLower(detail[strings.LastIndex(detail, "\n")+1:])
	return strings.HasPrefix(last, "send-pack: unexpected disconnect") ||
		strings.HasPrefix(last, "fatal: the remote end hung up unexpectedly")
}

// refLine is the summary of the porcelain line `!\t<refspec>\t<summary>`
// about this very push: a hook may print lines that only look like one.
func refLine(out, refspec string) (string, bool) {
	for line := range strings.Lines(out) {
		if summary, ok := strings.CutPrefix(line, "!\t"+refspec+"\t"); ok {
			return strings.TrimSpace(summary), true
		}
	}
	return "", false
}

// refLockReasons are the words servers give a push that lost the race for
// the ref itself.
var refLockReasons = []string{"cannot lock ref", "failed to lock", "failed to update ref",
	"incorrect old value provided", "reference already exists"}

func refVerdict(summary string) PushVerdict {
	reason, remote := strings.CutPrefix(summary, "[remote rejected]")
	switch {
	case strings.HasPrefix(summary, "[rejected]"), remote && containsAny(reason, refLockReasons):
		return PushRaced
	case remote:
		return PushRemoteRefused
	}
	return PushFailed
}

func containsAny(s string, words []string) bool {
	s = strings.ToLower(s)
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// withoutGitLines drops what git itself prints after a refused push: its
// "failed to push" line and the hints below it. A hook's own lines above
// stay, an "error:" one included.
func withoutGitLines(text string) string {
	lines := strings.Split(strings.TrimRight(text, " \t\r\n"), "\n")
	for i := range lines { // git pads each "remote:" line with spaces
		lines[i] = strings.TrimRight(lines[i], " \t\r")
	}
	n := len(lines)
	for n > 0 && (lines[n-1] == "" || strings.HasPrefix(lines[n-1], "hint:")) {
		n--
	}
	if n > 0 && strings.HasPrefix(lines[n-1], "error: failed to push some refs to ") {
		n--
	}
	return strings.TrimRight(strings.Join(lines[:n], "\n"), "\n")
}

// networkFailures are git's, curl's and ssh's words for a host that was not
// reached. A refused login is none of them.
var networkFailures = []string{
	"could not resolve", "couldn't resolve", "temporary failure in name resolution", "nodename nor servname",
	"failed to connect to", "couldn't connect to server", "could not connect to server", "unable to connect to",
	"connection refused", "connection timed out", "connection reset", "connection closed by",
	"operation timed out", "timed out after", "ssl connection timeout", "network is unreachable", "no route to host",
	"network is down", "recv failure", "send failure",
}

// IsNetworkError reports whether err is a git call that did not reach
// origin, or ran over its budget; trying again later can help.
func IsNetworkError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTimeout) {
		return true
	}
	var re *runError
	return errors.As(err, &re) && containsAny(re.stderr, networkFailures)
}
