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

// openFolder opens dir with the given secret paths and no home's.
func openFolder(t *testing.T, dir string, secrets ...string) *Folder {
	t.Helper()
	f, err := openWith(dir, nil)
	must(t, err)
	t.Cleanup(func() { must(t, f.Close()) })
	var list []chatsandbox.SecretPath
	for _, p := range secrets {
		list = append(list, chatsandbox.SecretPath{Path: p, Kind: chatsandbox.GateDenied})
	}
	f.secrets = func([]string) []chatsandbox.SecretPath { return list }
	return f
}

// onSecrets runs do during a call, when it asks for the secret list for the
// nth time: first before anything is read, then at the recheck.
func onSecrets(f *Folder, nth int, do func()) {
	asked := 0
	f.secrets = func([]string) []chatsandbox.SecretPath {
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

// The list Open sets up: the home's own, and where its links lead now.
func TestFolderTools01_AccountSecrets(t *testing.T) {
	home := plainDir(t)
	write(t, home, "ok.txt", "needle ok\n")
	write(t, home, ".netrc", "needle secret\n")
	must(t, os.Mkdir(filepath.Join(home, ".ssh"), 0o700))
	write(t, home, "dotfiles/ssh-config", "needle secret\n")
	must(t, os.Symlink("../dotfiles/ssh-config", filepath.Join(home, ".ssh", "config")))
	write(t, home, "dotfiles/aws/credentials", "needle secret\n")
	f := openInHome(t, home, home)
	// Linked after the start: the list is asked for on each call.
	must(t, os.Symlink("dotfiles/aws", filepath.Join(home, ".aws")))
	wantOnlyOK(t, f, ".netrc", ".ssh/config", ".aws/credentials", "dotfiles/aws/credentials", "dotfiles/ssh-config")
}

// openInHome opens dir with the credentials of a fake home.
func openInHome(t *testing.T, dir, home string) *Folder {
	t.Helper()
	f, err := openWith(dir, []string{home})
	must(t, err)
	t.Cleanup(func() { must(t, f.Close()) })
	return f
}

// wantOnlyOK checks that list and search show ok.txt alone, and that read
// calls each of secrets a credentials file.
func wantOnlyOK(t *testing.T, f *Folder, secrets ...string) {
	t.Helper()
	listed, err := f.list(context.Background(), listArgs{})
	if want := []string{"ok.txt"}; err != nil || !slices.Equal(paths(listed), want) {
		t.Errorf("list = %q, %v; want %q", paths(listed), err, want)
	}
	found, err := f.search(context.Background(), searchArgs{Query: "needle"})
	if want := []string{"ok.txt:1:needle ok"}; err != nil || !slices.Equal(rows(found), want) {
		t.Errorf("search = %q, %v; want %q", rows(found), err, want)
	}
	for _, rel := range secrets {
		_, err := answer(f.read, readArgs{Path: rel})
		wantError(t, rel, err, "a credentials file, which is never shown")
	}
}

// A dotfiles repository often holds the credential itself and leaves a link
// to it in the home.
func TestFolderTools01_CredentialThatIsALink(t *testing.T) {
	home, dir := plainDir(t), plainDir(t)
	write(t, dir, "ok.txt", "needle ok\n")
	write(t, dir, "awscreds", "needle secret\n")
	write(t, dir, "creds.json", "needle secret\n")
	must(t, os.Mkdir(filepath.Join(home, ".aws"), 0o700))
	must(t, os.Mkdir(filepath.Join(home, ".claude"), 0o700))
	f := openInHome(t, dir, home)
	must(t, os.Symlink(filepath.Join(dir, "awscreds"), filepath.Join(home, ".aws", "credentials")))
	must(t, os.Symlink(filepath.Join(dir, "creds.json"), filepath.Join(home, ".claude", ".credentials.json")))
	wantOnlyOK(t, f, "awscreds", "creds.json")
}

// Only a folder's real path may open ~/Documents for the search for links.
func TestFolderTools01_LinkedFolderInDocuments(t *testing.T) {
	home := plainDir(t)
	dir := filepath.Join(home, "Documents", "proj")
	write(t, dir, "ok.txt", "needle ok\n")
	write(t, dir, "keys/id", "needle secret\n")
	write(t, dir, "awscreds", "needle secret\n")
	must(t, os.Symlink(filepath.Join(dir, "keys"), filepath.Join(home, ".ssh")))
	must(t, os.Mkdir(filepath.Join(home, ".aws"), 0o700))
	must(t, os.Symlink(filepath.Join(dir, "awscreds"), filepath.Join(home, ".aws", "credentials")))
	link := filepath.Join(home, "link")
	must(t, os.Symlink(dir, link))
	for _, spelling := range []string{dir, link} {
		wantOnlyOK(t, openInHome(t, spelling, home), "keys/id", "awscreds")
	}
}

// A folder opened through a link in ~/Documents: the credential's link may
// use that spelling, which only the folder as opened allows to follow.
func TestFolderTools01_OpenedThroughDocuments(t *testing.T) {
	home, dir := plainDir(t), plainDir(t)
	write(t, dir, "ok.txt", "needle ok\n")
	write(t, dir, "awscreds", "needle secret\n")
	write(t, dir, "netrc", "needle secret\n")
	opened := filepath.Join(home, "Documents", "proj")
	must(t, os.Mkdir(filepath.Dir(opened), 0o700))
	must(t, os.Symlink(dir, opened))
	must(t, os.Mkdir(filepath.Join(home, ".aws"), 0o700))
	must(t, os.Symlink(filepath.Join(opened, "awscreds"), filepath.Join(home, ".aws", "credentials")))
	must(t, os.Symlink(filepath.Join(opened, "netrc"), filepath.Join(home, ".netrc")))
	wantOnlyOK(t, openInHome(t, opened, home), "awscreds", "netrc")
}

// macOS shows a home's files below /System/Volumes/Data too, and a link may
// spell them so.
func TestFolderTools01_LinkThroughTheDataVolume(t *testing.T) {
	for _, under := range []string{"Documents/proj", "work/proj"} {
		for _, volume := range []string{"/System/Volumes/Data", "/system/volumes/data"} {
			t.Run(under+volume, func(t *testing.T) {
				// Resolved: the data volume has no /var link.
				home, err := filepath.EvalSymlinks(plainDir(t))
				must(t, err)
				dir := filepath.Join(home, under)
				write(t, dir, "ok.txt", "needle ok\n")
				write(t, dir, "awscreds", "needle secret\n")
				write(t, dir, "netrc", "needle secret\n")
				if !sameFile(dir, volume+dir) {
					t.Skip("no such spelling of the folder here")
				}
				must(t, os.Mkdir(filepath.Join(home, ".aws"), 0o700))
				must(t, os.Symlink(volume+filepath.Join(dir, "awscreds"), filepath.Join(home, ".aws", "credentials")))
				must(t, os.Symlink(volume+filepath.Join(dir, "netrc"), filepath.Join(home, ".netrc")))
				wantOnlyOK(t, openInHome(t, dir, home), "awscreds", "netrc")
			})
		}
	}
}

func sameFile(a, b string) bool {
	x, errA := os.Stat(a)
	y, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(x, y)
}

// Open itself hides the account's credentials. The homes are compared as
// names; only a fake one is looked into.
func TestFolderTools01_OpenHidesTheAccountsSecrets(t *testing.T) {
	if got, want := accountHomes(), chatsandbox.AccountHomes(); len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("Open's homes = %d, want the account's %d", len(got), len(want))
	}
	home, dir := plainDir(t), plainDir(t)
	defer func(homes func() []string) { accountHomes = homes }(accountHomes)
	accountHomes = func() []string { return []string{home} }
	write(t, dir, "ok.txt", "needle ok\n")
	write(t, dir, "netrc", "needle secret\n")
	must(t, os.Symlink(filepath.Join(dir, "netrc"), filepath.Join(home, ".netrc")))
	f, err := Open(dir)
	must(t, err)
	defer func() { must(t, f.Close()) }()
	wantOnlyOK(t, f, "netrc")
}

// Whether a credential is text must not show, neither by its own path nor
// through a link.
func TestFolderTools01_BinaryCredential(t *testing.T) {
	dir := plainDir(t)
	write(t, dir, "ok.txt", "needle ok\n")
	write(t, dir, "creds/text", "needle\n")
	write(t, dir, "creds/binary", "needle\x00")
	must(t, os.Symlink("creds/text", filepath.Join(dir, "l-text")))
	must(t, os.Symlink("creds/binary", filepath.Join(dir, "l-binary")))
	f := openFolder(t, dir, filepath.Join(dir, "creds"))
	wantOnlyOK(t, f, "creds/text", "creds/binary", "creds/missing", "l-text", "l-binary")
	_, err := answer(f.read, readArgs{Path: "../" + filepath.Base(dir) + "/creds/text"})
	wantError(t, "a way out and back", err, "outside the folder")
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
