package docscheck

import (
	"bytes"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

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
// before `git add`, a build output never does.
func repoFiles(t *testing.T, root string) []string {
	t.Helper()
	deleted := map[string]bool{}
	for _, f := range gitFiles(t, root, "--deleted") {
		deleted[f] = true
	}
	var files []string
	dirs := map[string]bool{}
	for _, f := range gitFiles(t, root, "--cached", "--others", "--exclude-standard") {
		if !deleted[f] {
			files = append(files, f)
			for d := path.Dir(f); !dirs[d]; d = path.Dir(d) {
				dirs[d] = true
			}
		}
	}
	// `go test` caches a pass and sees only what this process opens, not what
	// git does: opening the folders makes a file added or removed count.
	for d := range dirs {
		if _, err := os.ReadDir(filepath.Join(root, d)); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func gitFiles(t *testing.T, root string, args ...string) []string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root, "ls-files", "-z"}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-files: %v: %s", err, stderr.String())
	}
	return strings.FieldsFunc(string(out), func(r rune) bool { return r == 0 })
}
