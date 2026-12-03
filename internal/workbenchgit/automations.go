package workbenchgit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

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
// block holds its line (devpack, read from the file) and the pattern git
// says decides the directory (`check-ignore -v`), plus the recipe paths in
// the index, staged for removal and untracked. Outside a work tree it is
// not_git and no git process runs. Without git the State is our line's
// alone (local or git) and the error wraps ErrGitMissing, so a caller can
// still show and change the setting; any other failure is returned as is.
func ReadFolderAutomations(ctx context.Context, o Options) (FolderAutomations, error) {
	fa := FolderAutomations{State: AutomationsNotGit, Tracked: []string{}, StagedRemoval: []string{}, Untracked: []string{}}
	folder, err := filepath.Abs(o.Folder)
	if err != nil {
		return fa, err
	}
	if _, _, found, err := gitdir.FindWorkTree(folder); err != nil || !found {
		return fa, err
	}
	ours, err := devpack.HasOwnGitExclude(o.Folder, devpack.AutomationsExcludeLine)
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
	source, ignoring, err := r.automationsVerdict(ctx)
	if err != nil {
		return fa, err
	}
	switch {
	case ours && !ignoring:
		fa.State, fa.IgnoredBy = AutomationsOverridden, source
	case !ours && ignoring:
		fa.State, fa.IgnoredBy = AutomationsIgnoredElsewhere, source
	}
	lists := []struct {
		dst  *[]string
		args []string
	}{
		{&fa.Tracked, []string{"ls-files", "-z", "--", automationsDir}},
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
	return fa, nil
}

// verdictLine is one `check-ignore -v --non-matching` line:
// "<source>:<line>:<pattern>\t<path>", "::\t<path>" when nothing matches.
var verdictLine = regexp.MustCompile(`^(.*?):([0-9]*):(.*)\t`)

// automationsVerdict asks git which pattern decides the recipe directory
// (`check-ignore -v --non-matching --no-index`): source is it as
// "source:line:pattern" ("" when none matches), ignoring whether git
// ignores the directory. The probe names the directory with its slash,
// which git judges as a directory whether or not it exists — but then
// reports only a pattern that ignores it, never a negation that un-ignores
// it. So the same call also names the directory without the slash, which
// git judges as what is on disk: when the directory exists and is not
// ignored, that line names the deciding negation.
func (r *repo) automationsVerdict(ctx context.Context) (source string, ignoring bool, err error) {
	out, code, err := r.run(ctx, "check-ignore", "-v", "--non-matching", "--no-index", "--",
		automationsDir, strings.TrimSuffix(automationsDir, "/"))
	if err != nil && code != 1 { // 1: nothing ignored, the verdict is still printed
		return "", false, err
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	var m [2][]string
	for i := range m {
		if len(lines) == len(m) {
			m[i] = verdictLine.FindStringSubmatch(lines[i])
		}
		if m[i] == nil {
			return "", false, fmt.Errorf("git check-ignore: unexpected output %q", out)
		}
	}
	dir, onDisk := m[0], m[1]
	switch {
	case dir[1] != "" || dir[2] != "":
		return dir[1] + ":" + dir[2] + ":" + dir[3], !strings.HasPrefix(dir[3], "!"), nil
	case strings.HasPrefix(onDisk[3], "!"):
		return onDisk[1] + ":" + onDisk[2] + ":" + onDisk[3], false, nil
	}
	return "", false, nil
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
