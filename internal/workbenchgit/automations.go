package workbenchgit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"watchtower/internal/devpack"
	"watchtower/internal/gitbin"
	"watchtower/internal/gitdir"
)

// AutomationsState is where a bench folder's automation recipes
// (.watchtower/automations/) live as far as git is concerned (#2596).
type AutomationsState string

const (
	// AutomationsGit: no ignore rule covers the recipe directory.
	AutomationsGit AutomationsState = "git"
	// AutomationsLocal: our exclude block holds the folder's line and git
	// ignores the directory.
	AutomationsLocal AutomationsState = "local"
	// AutomationsOverridden: our block holds the line, but git does not
	// ignore the directory (a negation un-ignores it).
	AutomationsOverridden AutomationsState = "overridden"
	// AutomationsIgnoredElsewhere: our line is absent and a rule that is not
	// ours ignores the directory.
	AutomationsIgnoredElsewhere AutomationsState = "ignored_elsewhere"
	// AutomationsNotGit: the folder is not inside a git work tree.
	AutomationsNotGit AutomationsState = "not_git"
)

// ErrGitMissing means no git binary was found, so only our own exclude line could
// be read. It is gitbin.ErrUnavailable, the package's existing sentinel.
var ErrGitMissing = gitbin.ErrUnavailable

// errNotIgnored refuses an untrack while git does not ignore the recipes:
// the files would show up as untracked and invite re-adding.
var errNotIgnored = errors.New("the automations folder is not ignored by git")

// automationsDir is the recipe directory, relative to the bench folder.
const automationsDir = ".watchtower/automations/"

// FolderAutomations is a bench folder's recipe directory as git sees it.
type FolderAutomations struct {
	State AutomationsState
	// IgnoredBy is check-ignore's "source:line:pattern" of the deciding
	// pattern; "" unless State is overridden or ignored_elsewhere.
	IgnoredBy string
	// Tracked are the recipe paths in the index, folder-relative; never nil.
	Tracked []string
	// StagedRemoval are the recipe paths whose removal is staged,
	// folder-relative; never nil.
	StagedRemoval []string
	// Untracked are the recipes git status would show as new
	// (`ls-files --others --exclude-standard`), folder-relative; never nil.
	Untracked []string
}

// ReadFolderAutomations reads the state of o.Folder's recipe directory
// (spec §1 of the workbench-automations-local design): whether our exclude
// block holds its line (devpack, read from the file) and whether git
// ignores the directory and every recipe in it (`check-ignore -v`), plus the
// recipe paths in the index, staged for removal and untracked. Outside a
// work tree — a folder inside a git dir included — it is not_git and no git
// process runs. With an error, the State is meaningful only when
// errors.Is(err, ErrGitMissing): then it is our line's alone (local or git),
// so a caller can still show and change the setting.
func ReadFolderAutomations(ctx context.Context, o Options) (FolderAutomations, error) {
	fa := FolderAutomations{State: AutomationsNotGit, Tracked: []string{}, StagedRemoval: []string{}, Untracked: []string{}}
	folder, err := filepath.Abs(o.Folder)
	if err != nil {
		return fa, err
	}
	_, gitDir, found, err := gitdir.FindWorkTree(folder)
	if err != nil || !found || within(folder, filepath.Clean(gitDir)) {
		return fa, err
	}
	ours, err := devpack.HasOwnGitExclude(folder, devpack.AutomationsExcludeLine)
	if err != nil {
		return fa, fmt.Errorf("reading the folder's exclude block: %w", err)
	}
	fa.State = AutomationsGit
	if ours {
		fa.State = AutomationsLocal
	}
	r, err := open(o)
	if errors.Is(err, gitbin.ErrUnavailable) {
		return fa, fmt.Errorf("reading the automations folder's git state: %w", ErrGitMissing)
	}
	if err != nil {
		return fa, err
	}
	lists := []struct {
		dst  *[]string
		args []string
	}{
		{&fa.Tracked, []string{"ls-files", "-z", "--deduplicate", "--", automationsDir}},
		{&fa.Untracked, []string{"ls-files", "-z", "--others", "--exclude-standard", "--", automationsDir}},
		// --relative: diff prints paths from the top otherwise; --no-renames:
		// a removal paired with an added copy still reads as a removal.
		{&fa.StagedRemoval, []string{"diff", "--cached", "--name-only", "-z", "--relative", "--no-renames", "--diff-filter=D", "--", automationsDir}},
	}
	for _, l := range lists {
		out, err := r.git(ctx, l.args...)
		if err != nil {
			return fa, err
		}
		*l.dst = splitNUL(out)
	}
	// A removal whose file is gone too (a plain `git rm`) is no recipe kept
	// on this Mac.
	kept := []string{}
	for _, p := range fa.StagedRemoval {
		_, err := os.Lstat(filepath.Join(folder, filepath.FromSlash(p)))
		switch {
		case err == nil:
			kept = append(kept, p)
		case !gone(err):
			return fa, err
		}
	}
	fa.StagedRemoval = kept
	// ls-files skips a directory it cannot read with only a warning: an empty
	// untracked list is trusted only when the recipe directory can be read.
	if len(fa.Untracked) == 0 {
		if err := readableDir(filepath.Join(folder, filepath.FromSlash(automationsDir))); err != nil {
			return fa, fmt.Errorf("reading the recipes: %w", err)
		}
	}
	source, ignoring, err := r.automationsVerdict(ctx, fa.Tracked, fa.Untracked)
	if err != nil {
		return fa, err
	}
	switch {
	case ours && !ignoring:
		fa.State, fa.IgnoredBy = AutomationsOverridden, source
	case !ours && ignoring:
		fa.State, fa.IgnoredBy = AutomationsIgnoredElsewhere, source
	}
	return fa, nil
}

// ignoreVerdict is one `check-ignore -v --non-matching` answer.
type ignoreVerdict struct {
	source, line, pattern string
}

func (v ignoreVerdict) matched() bool  { return v.source != "" || v.line != "" }
func (v ignoreVerdict) negation() bool { return strings.HasPrefix(v.pattern, "!") }
func (v ignoreVerdict) String() string { return v.source + ":" + v.line + ":" + v.pattern }

// checkIgnore runs `check-ignore -v --non-matching --no-index --stdin -z` on
// paths (folder-relative) and returns git's verdict for each, in order.
func (r *repo) checkIgnore(ctx context.Context, paths []string) ([]ignoreVerdict, error) {
	stdin := []byte(strings.Join(paths, "\x00") + "\x00")
	out, code, err := r.o.Run(ctx, r.o.Folder, stdin, r.bin,
		"check-ignore", "-v", "--non-matching", "--no-index", "--stdin", "-z")
	if err != nil && code != 1 { // 1: nothing ignored, the verdicts are still printed
		return nil, err
	}
	// -z: source NUL line NUL pattern NUL path NUL, per path.
	f := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(f) != 4*len(paths) {
		return nil, fmt.Errorf("git check-ignore: unexpected output %q", out)
	}
	v := make([]ignoreVerdict, len(paths))
	for i := range v {
		v[i] = ignoreVerdict{source: f[4*i], line: f[4*i+1], pattern: f[4*i+2]}
	}
	return v, nil
}

// automationsVerdict tells whether git ignores the recipe directory and
// every recipe in it: source is the deciding pattern as
// "source:line:pattern" — the ignoring one, or the negation that
// un-ignores — "" when none is known.
//
// The directory is probed with its slash, which git judges as a directory
// whether or not it exists — but then reports only a pattern that ignores
// it, never a negation. So it is probed without the slash too, which git
// judges as what is on disk: when the directory exists and is not ignored,
// that answer names the deciding negation. An ignored directory still
// counts as not ignored when one of its recipes is not (`dir/*` with a
// `!dir/release.md`): an untracked one git status shows, or a tracked one
// the probe finds un-ignored. Both lists are probed (git's own spelling), so
// a re-including negation is named.
//
// A link or a file at the directory's place is one entry to git: it never
// descends into a link (and refuses the slash probe as "beyond a symbolic
// link"), and the slash probe would judge a file as the directory it is not.
// So only the entry itself is judged, and a directory-only pattern such as
// our line does not ignore it.
func (r *repo) automationsVerdict(ctx context.Context, tracked, untracked []string) (source string, ignoring bool, err error) {
	bare := strings.TrimSuffix(automationsDir, "/")
	if st, err := os.Lstat(filepath.Join(r.o.Folder, filepath.FromSlash(bare))); err == nil && !st.IsDir() {
		v, err := r.checkIgnore(ctx, []string{bare})
		if err != nil || !v[0].matched() {
			return "", false, err
		}
		return v[0].String(), !v[0].negation(), nil
	}
	v, err := r.checkIgnore(ctx, []string{automationsDir, bare})
	if err != nil {
		return "", false, err
	}
	dir, onDisk := v[0], v[1]
	switch {
	case !dir.matched() && onDisk.negation():
		return onDisk.String(), false, nil
	case !dir.matched():
		return "", false, nil
	case dir.negation():
		return dir.String(), false, nil
	}
	paths := append(slices.Clone(tracked), untracked...)
	if len(paths) == 0 {
		return dir.String(), true, nil
	}
	fv, err := r.checkIgnore(ctx, paths)
	if err != nil {
		return "", false, err
	}
	ignoring = len(untracked) == 0 // an untracked recipe is one git status shows
	for _, f := range fv {
		if f.negation() {
			return f.String(), false, nil
		}
		if !f.matched() {
			ignoring = false
		}
	}
	if !ignoring {
		return "", false, nil
	}
	return dir.String(), true, nil
}

// readableDir: dir is absent (a parent may be a file), is not a real
// directory (a link or a file: git does not descend into a link, so there is
// nothing to read and nothing is read through it), or its entries can be
// listed.
func readableDir(dir string) error {
	st, err := os.Lstat(dir)
	if gone(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Readdirnames(1); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// UntrackAutomations stages the removal of o.Folder's tracked recipes from
// the index (`git rm --cached`), keeping the files on disk; it never
// commits. It is refused unless git ignores the recipe directory (local or
// ignored_elsewhere), and does nothing when no recipe is tracked.
func UntrackAutomations(ctx context.Context, o Options) error {
	fa, err := ReadFolderAutomations(ctx, o)
	if err != nil {
		return err
	}
	switch fa.State {
	case AutomationsLocal, AutomationsIgnoredElsewhere:
	case AutomationsNotGit:
		return errNotRepository
	default:
		return errNotIgnored
	}
	if len(fa.Tracked) == 0 {
		return nil
	}
	r, err := open(o)
	if err != nil {
		return err
	}
	_, err = r.git(ctx, "rm", "--cached", "-r", "--quiet", "--", automationsDir)
	return err
}

// gone: err says nothing is at the path — absent, or a parent is a file now.
func gone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// splitNUL splits git's -z output into its entries; never nil.
func splitNUL(out []byte) []string {
	paths := []string{}
	for p := range bytes.SplitSeq(out, []byte{0}) {
		if len(p) > 0 {
			paths = append(paths, string(p))
		}
	}
	return paths
}
