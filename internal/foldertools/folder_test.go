package foldertools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"watchtower/internal/chatsandbox"
	"watchtower/internal/gitbin"
)

func write(t *testing.T, dir, rel, text string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	must(t, os.MkdirAll(filepath.Dir(p), 0o755))
	must(t, os.WriteFile(p, []byte(text), 0o600))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// plainDir is a temporary folder outside any repository.
func plainDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if gitbin.InsideRepository(dir) {
		t.Skip("the temp dir is inside a repository")
	}
	return dir
}

// gitInit makes dir a repository and returns its git.
func gitInit(t *testing.T, dir string) func(args ...string) {
	t.Helper()
	bin, ok := gitbin.Locate()
	if !ok {
		t.Skip("no git binary")
	}
	git := func(args ...string) {
		c := exec.Command(bin, args...)
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "-q")
	return git
}

// openFolder opens dir with the given secret paths in place of the real
// home's.
func openFolder(t *testing.T, dir string, secrets ...string) *Folder {
	t.Helper()
	f, err := Open(dir)
	must(t, err)
	t.Cleanup(func() { must(t, f.Close()) })
	var list []chatsandbox.SecretPath
	for _, p := range secrets {
		list = append(list, chatsandbox.SecretPath{Path: p, Kind: chatsandbox.GateDenied})
	}
	f.secrets = func() []chatsandbox.SecretPath { return list }
	return f
}

// onSecrets runs do during a call, when it asks for the secret list for the
// nth time: first before anything is read, then at the recheck.
func onSecrets(f *Folder, nth int, do func()) {
	asked := 0
	f.secrets = func() []chatsandbox.SecretPath {
		if asked++; asked == nth {
			do()
		}
		return nil
	}
}

// answer is one tool's result as the model gets it, or its error.
func answer[A, R any](call func(context.Context, A) (R, error), args A) (string, error) {
	r, err := call(context.Background(), args)
	if err != nil {
		return "", err
	}
	return encode(r)
}

// threeTools runs each tool: a list, a search for "needle", a read of rel.
func threeTools(f *Folder, rel string) map[string]func() (string, error) {
	return map[string]func() (string, error){
		ToolList:   func() (string, error) { return answer(f.list, listArgs{}) },
		ToolSearch: func() (string, error) { return answer(f.search, searchArgs{Query: "needle"}) },
		ToolRead:   func() (string, error) { return answer(f.read, readArgs{Path: rel}) },
	}
}

func wantError(t *testing.T, what string, err error, text string) {
	t.Helper()
	if err == nil || err.Error() != text {
		t.Errorf("%s: err = %v, want %q", what, err, text)
	}
}

// replaceDir puts another folder with the given files at dir's path and
// returns what puts the old one back.
func replaceDir(t *testing.T, dir string, files map[string]string) (restore func()) {
	t.Helper()
	must(t, os.Rename(dir, dir+".old"))
	must(t, os.Mkdir(dir, 0o755))
	for rel, text := range files {
		write(t, dir, rel, text)
	}
	return func() {
		must(t, os.Rename(dir, dir+".new"))
		must(t, os.Rename(dir+".old", dir))
	}
}

func TestOpen_Refuses(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "file", "x")
	t.Chdir(dir)
	must(t, os.Mkdir("sub", 0o755))
	for _, path := range []string{"", "sub", ".", filepath.Join(dir, "missing"), filepath.Join(dir, "file")} {
		if f, err := Open(path); err == nil {
			must(t, f.Close())
			t.Errorf("Open(%q) succeeded", path)
		}
	}
}

// Git, the listing and the handle must agree on what a path with ".." after
// a link names.
func TestOpen_DotDotAfterLink(t *testing.T) {
	base, elsewhere := plainDir(t), plainDir(t)
	write(t, base, "here.txt", "needle\n")
	write(t, elsewhere, "there.txt", "needle\n")
	must(t, os.Mkdir(filepath.Join(elsewhere, "sub"), 0o755))
	must(t, os.Symlink(filepath.Join(elsewhere, "sub"), filepath.Join(base, "link")))
	f := openFolder(t, base+"/link/..")
	got, err := f.list(context.Background(), listArgs{})
	if want := []string{"here.txt"}; err != nil || !slices.Equal(paths(got), want) {
		t.Errorf("list = %q, %v; want %q", paths(got), err, want)
	}
}

func TestFolderTools01_ForbiddenFiles(t *testing.T) {
	const notListed = "not one of the folder's files: it is hidden, ignored by git, or in another repository"
	const secret = "a credentials file, which is never shown"
	outside := plainDir(t)
	write(t, outside, "out.txt", "needle outside\n")
	dir := plainDir(t)
	git := gitInit(t, dir)
	write(t, dir, ".gitignore", "ignored.txt\nignored/\n")
	write(t, dir, "ok.txt", "needle ok\n")
	write(t, dir, "ignored.txt", "needle ignored\n")
	write(t, dir, "ignored/in.txt", "needle ignored\n")
	write(t, dir, "node_modules/h.js", "needle hidden\n")
	write(t, dir, "creds/token", "needle secret\n")
	write(t, dir, "nested/n.txt", "needle nested\n")
	gitInit(t, filepath.Join(dir, "nested"))
	for link, target := range map[string]string{
		"l-ok": "ok.txt", "l-ignored": "ignored.txt", "l-ignored-dir": "ignored", "l-hidden": "node_modules/h.js",
		"l-secret": "creds/token", "l-out": filepath.Join(outside, "out.txt"), "l-out-dir": outside,
	} {
		must(t, os.Symlink(target, filepath.Join(dir, link)))
	}
	git("add", "-f", "node_modules/h.js", "creds/token")

	resolved, err := filepath.EvalSymlinks(dir)
	must(t, err)
	refused := map[string]string{
		"ignored.txt": notListed, "ignored/in.txt": notListed, "l-ignored": notListed, "l-ignored-dir/in.txt": notListed,
		"node_modules/h.js": notListed, "l-hidden": notListed, ".git/config": notListed, "nested/n.txt": notListed,
		"creds/token": secret, "l-secret": secret, "creds/../creds/token": secret,
		"l-out": "outside the folder", "l-out-dir/out.txt": "outside the folder", "../x": "outside the folder",
		filepath.Join(dir, "ok.txt"): "outside the folder", ".": "outside the folder",
		"missing.txt": "no such file in the folder",
		"nested":      "not a text file of at most 5 MB",
		"creds":       "not a text file of at most 5 MB",
		"":            "path is empty",
	}
	// The secret may be known by either spelling of the folder.
	for _, spelling := range []string{dir, resolved} {
		f := openFolder(t, dir, filepath.Join(spelling, "creds", "token"))
		listed, err := f.list(context.Background(), listArgs{})
		if want := []string{".gitignore", "ok.txt"}; err != nil || !slices.Equal(paths(listed), want) {
			t.Errorf("folder_list = %q, %v; want %q", paths(listed), err, want)
		}
		found, err := f.search(context.Background(), searchArgs{Query: "needle"})
		if want := []string{"ok.txt:1:needle ok"}; err != nil || !slices.Equal(rows(found), want) {
			t.Errorf("folder_search = %q, %v; want %q", rows(found), err, want)
		}
		for rel, text := range refused {
			_, err := answer(f.read, readArgs{Path: rel})
			wantError(t, fmt.Sprintf("folder_read(%q)", rel), err, text)
		}
		got, err := f.read(context.Background(), readArgs{Path: "l-ok"})
		if err != nil || got.Path != "ok.txt" || got.Text != "1\tneedle ok" {
			t.Errorf("folder_read(l-ok) = %+v, %v", got, err)
		}
	}
}

// The list Open sets up: the account's own, and where its links lead now.
// Only names are looked at, also in the real home, which it always covers.
func TestFolderTools01_AccountSecrets(t *testing.T) {
	home := plainDir(t)
	t.Setenv("HOME", home)
	write(t, home, "ok.txt", "needle ok\n")
	write(t, home, ".netrc", "needle secret\n")
	must(t, os.Mkdir(filepath.Join(home, ".ssh"), 0o700))
	must(t, os.Symlink("../ok.txt", filepath.Join(home, ".ssh", "config")))
	write(t, home, "dotfiles/aws/credentials", "needle secret\n")
	f, err := Open(home)
	must(t, err)
	t.Cleanup(func() { must(t, f.Close()) })
	// Linked after the start: the list is asked for on each call.
	must(t, os.Symlink("dotfiles/aws", filepath.Join(home, ".aws")))
	listed, err := f.list(context.Background(), listArgs{})
	if want := []string{"ok.txt"}; err != nil || !slices.Equal(paths(listed), want) {
		t.Errorf("list = %q, %v; want %q", paths(listed), err, want)
	}
	for _, rel := range []string{".netrc", ".ssh/config", ".aws/credentials", "dotfiles/aws/credentials"} {
		_, err := answer(f.read, readArgs{Path: rel})
		wantError(t, rel, err, "a credentials file, which is never shown")
	}
}

func TestFolderTools01_FolderReplaced(t *testing.T) {
	const moved = "the folder was moved or replaced"
	// The old folder ignores hidden.txt; the new one has no such rule.
	newFolder := func(t *testing.T) (string, *Folder) {
		dir := filepath.Join(plainDir(t), "folder")
		must(t, os.Mkdir(dir, 0o755))
		gitInit(t, dir)
		write(t, dir, ".gitignore", "hidden.txt\n")
		write(t, dir, "hidden.txt", "needle ignored\n")
		return dir, openFolder(t, dir)
	}
	other := map[string]string{"hidden.txt": "needle new\n"}
	for _, tool := range []string{ToolList, ToolSearch, ToolRead} {
		t.Run(tool+" before the call", func(t *testing.T) {
			dir, f := newFolder(t)
			restore := replaceDir(t, dir, other)
			// Put back while the call runs: a call must not start at all.
			onSecrets(f, 1, restore)
			got, err := threeTools(f, "hidden.txt")[tool]()
			wantError(t, got, err, moved)
		})
		t.Run(tool+" during the call", func(t *testing.T) {
			dir, f := newFolder(t)
			onSecrets(f, 1, func() { replaceDir(t, dir, other) })
			got, err := threeTools(f, "hidden.txt")[tool]()
			wantError(t, got, err, moved)
		})
		t.Run(tool+" folder gone", func(t *testing.T) {
			dir, f := newFolder(t)
			must(t, os.Rename(dir, dir+".old"))
			got, err := threeTools(f, "hidden.txt")[tool]()
			wantError(t, got, err, moved)
		})
	}
}

// The folder may be named through a link and lie below a repository's top.
func TestFolder_ThroughLinkBelowRepository(t *testing.T) {
	base := plainDir(t)
	repo := filepath.Join(base, "repo")
	write(t, repo, ".gitignore", "*.log\n")
	write(t, repo, "top.txt", "needle top\n")
	write(t, repo, "sub/w[1]/a*.txt", "needle one\n")
	write(t, repo, "sub/w[1]/a b é.txt", "needle two\n")
	write(t, repo, "sub/x.log", "needle ignored\n")
	gitInit(t, repo)
	link := filepath.Join(base, "link")
	must(t, os.Symlink(filepath.Join(repo, "sub"), link))
	f := openFolder(t, link)
	got, err := f.list(context.Background(), listArgs{})
	want := []string{"w[1]/a b é.txt", "w[1]/a*.txt"}
	if err != nil || !slices.Equal(paths(got), want) {
		t.Fatalf("list = %q, %v; want %q", paths(got), err, want)
	}
	for i, text := range []string{"1\tneedle two", "1\tneedle one"} {
		if r, err := f.read(context.Background(), readArgs{Path: want[i]}); err != nil || r.Text != text {
			t.Errorf("read(%q) = %+v, %v; want %q", want[i], r, err, text)
		}
	}
	must(t, os.Remove(link))
	must(t, os.Symlink(repo, link))
	_, err = f.list(context.Background(), listArgs{})
	wantError(t, "link leads elsewhere", err, "the folder was moved or replaced")
}

// A failure has a fixed text: its cause can name local paths.
func TestErrors_NameNoLocalPath(t *testing.T) {
	broken := plainDir(t)
	write(t, broken, ".git", "gitdir: "+filepath.Join(broken, "gone")+"\n")
	write(t, broken, "a.txt", "needle\n")
	ignored := plainDir(t)
	gitInit(t, ignored)
	write(t, ignored, ".gitignore", "sub/\n")
	write(t, ignored, "sub/a.txt", "needle\n")
	for dir, text := range map[string]string{
		broken:                        "git could not list this folder",
		filepath.Join(ignored, "sub"): "this folder is ignored by its git repository, so its files are not shown",
	} {
		for tool, call := range threeTools(openFolder(t, dir), "a.txt") {
			_, err := call()
			wantError(t, tool, err, text)
		}
	}
	cause := fmt.Errorf("listing %s: %w", broken, os.ErrPermission)
	wantError(t, "an unknown failure", publicError(cause), "the folder could not be read")
}

func TestCall_Canceled(t *testing.T) {
	dir := plainDir(t)
	write(t, dir, "a.txt", "needle\n")
	f := openFolder(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.list(ctx, listArgs{}); !errors.Is(err, context.Canceled) {
		t.Errorf("list err = %v", err)
	}
	if _, err := f.search(ctx, searchArgs{Query: "needle"}); !errors.Is(err, context.Canceled) {
		t.Errorf("search err = %v", err)
	}
}

// exactly returns the text of n copies of c that makes size(text) equal to
// MaxResultBytes.
func exactly(t *testing.T, c string, size func(pad string) int) string {
	t.Helper()
	pad := strings.Repeat(c, MaxResultBytes-size(""))
	if got := size(pad); got != MaxResultBytes {
		t.Fatalf("the fixture's size is %d, want %d", got, MaxResultBytes)
	}
	return pad
}

func sizeOf(t *testing.T, v any) int {
	t.Helper()
	text, err := encode(v)
	must(t, err)
	return len(text)
}
