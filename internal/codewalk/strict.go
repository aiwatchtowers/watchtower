package codewalk

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"watchtower/internal/gitbin"
)

// The strict file set is what a caller may show of a folder to someone who
// must never see its ignored, hidden or outside files. Names come from git
// or the directory walk by path; every check and open goes through the
// folder's os.Root, so a file swapped meanwhile cannot lead outside it.

var (
	// ErrOutside: the path, or a link in it, leaves the folder.
	ErrOutside = errors.New("outside the folder")
	// ErrGit: the folder is in a repository and git is missing or failed.
	ErrGit = errors.New("git could not list this folder")
	// ErrFolderIgnored: the folder's repository ignores all of it.
	ErrFolderIgnored = errors.New("this folder is ignored by its git repository, so its files are not shown")
	// ErrNotListed: the path is there, but StrictFiles does not list it.
	ErrNotListed = errors.New("not one of the folder's files: it is hidden, ignored by git, or in another repository")
)

// maxLinks is how many links one path may go through (a loop never ends).
const maxLinks = 40

// StrictFiles is Files with no fallback: ErrGit or ErrFolderIgnored ends
// it. It lists no path through a link, no hidden name (in any letter case)
// and nothing in a nested repository. Checks go through root. Names come from
// the folder at root's path: the caller compares it with root (os.SameFile)
// before and after the call and drops the result if they differ.
func StrictFiles(ctx context.Context, root *os.Root) iter.Seq2[File, error] {
	return strictFiles(ctx, root, gitbin.Locate)
}

func strictFiles(ctx context.Context, root *os.Root, locateGit func() (string, bool)) iter.Seq2[File, error] {
	return func(yield func(File, error) bool) {
		names, err := strictNames(ctx, root, locateGit)
		if err != nil {
			yield(File{}, err)
			return
		}
		s := newStrictSet(root)
		seen := map[string]bool{} // git names an unmerged file once per version
		for rel := range names {
			if ctx.Err() != nil {
				break
			}
			if seen[rel] {
				continue
			}
			seen[rel] = true
			f, err := s.check(rel)
			if err != nil {
				continue // gone, unreadable or not to be listed, as in Files
			}
			if !yield(f, nil) {
				return
			}
		}
		// The walk ends early, without an error, on a cancel.
		if err := ctx.Err(); err != nil {
			yield(File{}, err)
		}
	}
}

// StrictResolve is the listed file that rel names, links resolved: its real
// path relative to root, with "/". Errors: ErrOutside, ErrNotListed, ErrGit,
// ErrFolderIgnored, fs.ErrNotExist, and ErrSkipped for a path git names, or a
// folder holding one, that is no text file; otherwise ErrNotListed. Outside a
// repository ErrSkipped is for any path without a hidden name that is no text
// file. Any other error is a failed read. Another spelling of a listed path
// (letter case, Unicode normalisation) is not listed. The caller compares the
// folder at root's path with root as for StrictFiles.
func StrictResolve(ctx context.Context, root *os.Root, rel string) (string, error) {
	return strictResolve(ctx, root, rel, gitbin.Locate)
}

func strictResolve(ctx context.Context, root *os.Root, rel string, locateGit func() (string, bool)) (string, error) {
	realRel, err := resolveLinks(root, rel)
	if err != nil {
		return "", err
	}
	s := newStrictSet(root)
	if err := s.checkWay(realRel); err != nil {
		return "", err
	}
	// Before the content: an ignored file must not answer that it is binary.
	if err := checkMember(ctx, root, realRel, locateGit); err != nil {
		return "", err
	}
	if _, err := s.check(realRel); err != nil {
		return "", err
	}
	return realRel, nil
}

// StrictMissing is rel, cleaned, when nothing is there and StrictResolve
// could list a file that was: no hidden name, no link or nested repository on
// what is left of its way, and not ignored. It does not tell that there ever
// was one. Errors are as StrictResolve's, with ErrNotListed for a path that
// is there. The caller compares the folder with root as for StrictFiles.
func StrictMissing(ctx context.Context, root *os.Root, rel string) (string, error) {
	return strictMissing(ctx, root, rel, gitbin.Locate)
}

func strictMissing(ctx context.Context, root *os.Root, rel string, locateGit func() (string, bool)) (string, error) {
	if !filepath.IsLocal(filepath.FromSlash(rel)) {
		return "", ErrOutside
	}
	rel = path.Clean(filepath.ToSlash(rel))
	if rel == "." || hasHiddenName(rel) {
		return "", ErrNotListed
	}
	if err := newStrictSet(root).checkDir(path.Dir(rel)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if _, err := root.Lstat(filepath.FromSlash(rel)); err == nil {
		return "", ErrNotListed
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	w, bin, err := strictRepository(root, locateGit)
	if err != nil {
		return "", err
	}
	if bin == "" {
		return rel, nil
	}
	in, _ := checkIgnoreInput([]string{rel})
	ignored, err := gitCheckIgnore(ctx, bin, w.realRoot, in)
	if err != nil {
		return "", strictGitError(ctx, err)
	}
	if len(ignored) > 0 {
		return "", ErrNotListed
	}
	return rel, nil
}

// OpenText opens rel through root without blocking and checks the open
// handle: regular, at most MaxSearchBytes, no NUL in the first 8 KB, else
// ErrSkipped. The handle stands at offset 0. It does not ask whether rel is
// listed, and follows a link that stays inside root.
func OpenText(root *os.Root, rel string) (*os.File, fs.FileInfo, error) {
	f, err := root.OpenFile(filepath.FromSlash(rel), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := statText(f)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// statText is the open file's info, or ErrSkipped when it is not a text
// file the walk lists.
func statText(f *os.File) (fs.FileInfo, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !listable(info) {
		return nil, ErrSkipped
	}
	binary, err := headHasNUL(f)
	if err != nil {
		return nil, err
	}
	if binary {
		return nil, ErrSkipped
	}
	return info, nil
}

// strictSet holds the checks that need no git, the same for a listed name
// and a resolved path.
type strictSet struct {
	root *os.Root
	// dirs is checkDir's answer for each folder already checked.
	dirs map[string]error
}

func newStrictSet(root *os.Root) *strictSet {
	return &strictSet{root: root, dirs: map[string]error{}}
}

// check is the text file at rel, reached through no link, no hidden name
// and no nested repository.
func (s *strictSet) check(rel string) (File, error) {
	if err := s.checkWay(rel); err != nil {
		return File{}, err
	}
	f, opened, err := OpenText(s.root, rel)
	if err != nil {
		return File{}, err
	}
	defer f.Close()
	named, err := s.root.Lstat(filepath.FromSlash(rel))
	if err != nil {
		return File{}, err
	}
	if !os.SameFile(named, opened) {
		return File{}, ErrNotListed // rel is a link
	}
	return File{Rel: rel, Size: opened.Size()}, nil
}

// checkWay refuses rel for its names or a folder on its way.
func (s *strictSet) checkWay(rel string) error {
	if hasHiddenName(rel) {
		return ErrNotListed
	}
	return s.checkDir(path.Dir(rel))
}

// checkDir refuses a folder below root that is, or is under, a link or
// another repository.
func (s *strictSet) checkDir(dir string) error {
	if dir == "." {
		return nil
	}
	if err, done := s.dirs[dir]; done {
		return err
	}
	err := s.checkDir(path.Dir(dir))
	if err == nil {
		err = s.checkOneDir(dir)
	}
	s.dirs[dir] = err
	return err
}

func (s *strictSet) checkOneDir(dir string) error {
	info, err := s.root.Lstat(filepath.FromSlash(dir))
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return ErrNotListed
	}
	_, err = s.root.Lstat(filepath.Join(filepath.FromSlash(dir), ".git"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return ErrNotListed
}

// hasHiddenName reports whether a component of rel is one of hiddenNames
// in any letter case: on a case-insensitive disk .GIT is .git.
func hasHiddenName(rel string) bool {
	for name := range strings.SplitSeq(rel, "/") {
		for hidden := range hiddenNames {
			if strings.EqualFold(name, hidden) {
				return true
			}
		}
	}
	return false
}

// strictRepository is the folder's real path and, when it is in a
// repository, the git to ask; bin is "" outside one.
func strictRepository(root *os.Root, locateGit func() (string, bool)) (w *walker, bin string, err error) {
	abs, err := filepath.Abs(root.Name())
	if err != nil {
		return nil, "", fmt.Errorf("reading folder: %w", err)
	}
	if w, err = newWalker(abs); err != nil {
		return nil, "", err
	}
	// The real path: the parents of a link are not the folder's.
	if !gitbin.InsideRepository(w.realRoot) {
		return w, "", nil
	}
	bin, ok := locateGit()
	if !ok {
		return nil, "", fmt.Errorf("%w: %w", ErrGit, gitbin.ErrUnavailable)
	}
	return w, bin, nil
}

// strictNames are the names to check: git's in a repository, the directory
// walk's elsewhere.
func strictNames(ctx context.Context, root *os.Root, locateGit func() (string, bool)) (iter.Seq[string], error) {
	w, bin, err := strictRepository(root, locateGit)
	if err != nil {
		return nil, err
	}
	if bin == "" {
		return w.walkNames(ctx), nil
	}
	names, err := strictGitNames(ctx, bin, w.realRoot)
	if err != nil {
		return nil, err
	}
	return slices.Values(names), nil
}

// wholeIndex is a pathspec that matches nothing: git never lists .git. It
// shares no folder with any other pathspec, and that makes ls-files use the
// whole index. Otherwise git first drops the entries outside the folder all
// pathspecs share, and with them the ignore rules a sparse checkout keeps
// only in the index and the tracked names in another letter case.
const wholeIndex = ":(top,literal).git"

// strictLsFiles is gitListFiles for one pathspec, judged by the whole index.
func strictLsFiles(ctx context.Context, bin, dir, pathspec string) ([]string, error) {
	return gitListFiles(ctx, bin, dir, pathspec, wholeIndex)
}

// strictGitNames is git's list of the folder. An empty one is an answer
// unless the repository ignores the folder itself.
func strictGitNames(ctx context.Context, bin, dir string) ([]string, error) {
	names, err := strictLsFiles(ctx, bin, dir, ".")
	if err != nil {
		return nil, strictGitError(ctx, err)
	}
	if len(names) > 0 {
		return names, nil
	}
	ignored, err := folderIgnored(ctx, bin, dir)
	if err != nil {
		return nil, err
	}
	if ignored {
		return nil, ErrFolderIgnored
	}
	return nil, nil
}

// folderIgnored reports whether the repository ignores the folder itself.
func folderIgnored(ctx context.Context, bin, dir string) (bool, error) {
	folder, _ := checkIgnoreInput(nil)
	ignored, err := gitCheckIgnore(ctx, bin, dir, folder)
	if err != nil {
		return false, strictGitError(ctx, err)
	}
	return len(ignored) > 0, nil
}

// strictGitError is ErrGit with its cause, or ctx's error when that is what
// ended git.
func strictGitError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("%w: %w", ErrGit, err)
}

// checkMember reports whether strictNames would name rel, a path without
// links, in exactly this spelling: nil or the reason it would not.
func checkMember(ctx context.Context, root *os.Root, rel string, locateGit func() (string, bool)) error {
	w, bin, err := strictRepository(root, locateGit)
	if err != nil {
		return err
	}
	onDisk, err := spelledAsOnDisk(root, rel)
	if err != nil {
		return err
	}
	if bin == "" {
		if !onDisk {
			return ErrNotListed
		}
		return nil
	}
	// Asked for one path, git repeats an untracked file's folders as the
	// question spells them, and in another spelling may miss the rule that
	// ignores them. Such a path must be in the whole list, which git builds
	// from the disk's names; a tracked name may differ from the disk's.
	if !onDisk {
		names, err := strictGitNames(ctx, bin, w.realRoot)
		if err != nil {
			return err
		}
		return checkNamed(names, rel)
	}
	names, err := strictLsFiles(ctx, bin, w.realRoot, ":(literal)"+rel)
	if err != nil {
		return strictGitError(ctx, err)
	}
	refused := checkNamed(names, rel)
	if !errors.Is(refused, ErrNotListed) {
		return refused
	}
	// The whole folder may be refused, which is the better reason.
	ignored, err := folderIgnored(ctx, bin, w.realRoot)
	if err != nil {
		return err
	}
	if ignored {
		if _, err := strictGitNames(ctx, bin, w.realRoot); err != nil {
			return err
		}
	}
	return refused
}

// checkNamed is nil when names holds rel, ErrSkipped when it only holds
// files under rel, and ErrNotListed otherwise.
func checkNamed(names []string, rel string) error {
	if slices.Contains(names, rel) {
		return nil
	}
	if slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(name, rel+"/") }) {
		return ErrSkipped
	}
	return ErrNotListed
}

// spelledAsOnDisk reports whether each folder on rel's way holds the next
// component byte for byte: a disk may find a name in another letter case or
// Unicode normalisation too.
func spelledAsOnDisk(root *os.Root, rel string) (bool, error) {
	dir := "."
	for name := range strings.SplitSeq(rel, "/") {
		names, err := readNames(root, dir)
		if err != nil {
			return false, err
		}
		if !slices.Contains(names, name) {
			return false, nil
		}
		dir = path.Join(dir, name)
	}
	return true, nil
}

func readNames(root *os.Root, dir string) ([]string, error) {
	// Without blocking, should a pipe have taken the folder's place.
	d, err := root.OpenFile(filepath.FromSlash(dir), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return d.Readdirnames(-1)
}

// resolveLinks is rel with every link and ".." resolved through root. It
// leaves the folder at no step: a link out and back in is ErrOutside too.
func resolveLinks(root *os.Root, rel string) (string, error) {
	if path.IsAbs(rel) {
		return "", ErrOutside
	}
	todo := strings.Split(rel, "/")
	var at []string
	for links := 0; len(todo) > 0; {
		name := todo[0]
		todo = todo[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			if len(at) == 0 {
				return "", ErrOutside
			}
			at = at[:len(at)-1]
			continue
		}
		at = append(at, name)
		here := filepath.Join(at...)
		info, err := root.Lstat(here)
		if err != nil {
			return "", resolveError(err)
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		if links++; links > maxLinks {
			return "", fmt.Errorf("%w: too many links", ErrNotListed)
		}
		target, err := root.Readlink(here)
		if err != nil {
			return "", resolveError(err)
		}
		at = at[:len(at)-1]
		if filepath.IsAbs(target) {
			if target, err = belowRoot(root, target); err != nil {
				return "", err
			}
			at = nil
		}
		todo = append(strings.Split(filepath.ToSlash(target), "/"), todo...)
	}
	if len(at) == 0 {
		return "", ErrOutside // the folder itself
	}
	return path.Join(at...), nil
}

// resolveError is the answer for a component that cannot be looked at. A
// path below a file and a name no file can have are not there.
func resolveError(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENAMETOOLONG) {
		return fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	}
	return fmt.Errorf("%w: %w", ErrNotListed, err)
}

// belowRoot is the part of target, an absolute link's, that follows the
// folder, however target names the folder; ErrOutside when it does not go
// through it.
func belowRoot(root *os.Root, target string) (string, error) {
	folder, err := root.Stat(".")
	if err != nil {
		return "", fmt.Errorf("reading folder: %w", err)
	}
	for i := 1; i <= len(target); i++ {
		if i < len(target) && target[i] != filepath.Separator {
			continue
		}
		info, err := os.Stat(target[:i])
		if err != nil {
			return "", ErrOutside
		}
		if os.SameFile(info, folder) {
			return target[i:], nil
		}
	}
	return "", ErrOutside
}
