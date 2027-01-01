package docscheck

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"watchtower/internal/gittest"
)

func TestMain(m *testing.M) {
	gittest.DisableBackgroundGit()
	os.Exit(m.Run())
}

// TestRepoDocs runs every rule over this checkout.
func TestRepoDocs(t *testing.T) {
	root := repoRoot(t)
	found, err := NewRepo(os.DirFS(root), repoFiles(t, root)).Check()
	if err != nil {
		t.Errorf("the check could not do its work:\n%v", err)
	}
	left, stale := Apply(found, slices.Concat(exemptions, knownContractFailures))
	for _, f := range left {
		t.Error(f)
	}
	for _, e := range stale {
		t.Errorf("exemptions_test.go: nothing is wrong with %s in %s any more; remove the entry", e.Target, e.File)
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		up := filepath.Dir(dir)
		if up == dir {
			t.Fatal("no go.mod above the test's folder")
		}
		dir = up
	}
}

// repoFiles lists the files Git tracks or would track: a new note counts
// before `git add`, a build output never does. Only regular files: not one
// deleted but still in the index, a nested repository or a linked folder.
func repoFiles(t *testing.T, root string) []string {
	t.Helper()
	cmd := exec.Command("git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-files: %v: %s", err, stderr.String())
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		info, err := os.Lstat(filepath.Join(root, f))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		if err == nil && info.Mode().IsRegular() {
			files = append(files, f)
		}
	}
	return files
}

func TestRepoFilesKeepsOnlyRegularFiles(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q", root}, {"init", "-q", filepath.Join(root, "nested")}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "a.md"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nested", filepath.Join(root, "node_modules")); err != nil {
		t.Fatal(err)
	}
	if got := repoFiles(t, root); !slices.Equal(got, []string{"a.md"}) {
		t.Errorf("files = %q, want only a.md", got)
	}
}
