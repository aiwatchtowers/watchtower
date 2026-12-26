package cmd

import (
	"os"
	"path/filepath"
	"testing"
)

// shortTempDir is a temp dir short enough for unix socket paths (darwin's
// t.TempDir is too long), symlinks resolved, removed at the end.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "wt-")
	if err != nil {
		t.Fatal(err)
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
