package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
)

// script runs bash with args and returns its output and exit code.
func script(t *testing.T, args ...string) (string, int) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the scripts are for macOS")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/bash", args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit, string(out))
	}
	return string(out), cmd.ProcessState.ExitCode()
}

// function calls a function of run.sh.
func function(t *testing.T, name string, args ...string) (string, int) {
	t.Helper()
	return script(t, append([]string{"-c", `source ./run.sh; "$@"`, "test", name}, args...)...)
}

func TestRunScript_ComparesWithTheLiveData(t *testing.T) {
	root := resolvedTemp(t)
	live := filepath.Join(root, "live")
	require.NoError(t, os.MkdirAll(filepath.Join(live, "acme"), 0o700))
	folder := copyFolder(t, filepath.Join(root, "elsewhere", "copy"))

	out, code := function(t, "apart_from_live", live, folder)
	assert.Equal(t, 0, code, out)

	for name, target := range map[string]string{
		"the copy":        folder,
		"a parent":        filepath.Dir(folder),
		"the database":    databaseIn(folder),
		"a hidden parent": filepath.Dir(folder),
	} {
		t.Run(name, func(t *testing.T) {
			link := filepath.Join(live, "linked")
			if name == "a hidden parent" {
				link = filepath.Join(live, ".linked")
			}
			require.NoError(t, os.Symlink(target, link))
			defer os.Remove(link)
			out, code := function(t, "apart_from_live", live, folder)
			assert.Equal(t, 2, code)
			assert.Contains(t, out, "the copy is the live data")
		})
	}
	t.Run("the database of a workspace", func(t *testing.T) {
		link := filepath.Join(live, "acme", databaseFile)
		require.NoError(t, os.Symlink(databaseIn(folder), link))
		defer os.Remove(link)
		_, code := function(t, "apart_from_live", live, folder)
		assert.Equal(t, 2, code)
	})
	t.Run("a copy inside", func(t *testing.T) {
		_, code := function(t, "apart_from_live", live, copyFolder(t, filepath.Join(live, "inside")))
		assert.Equal(t, 2, code)
	})
	t.Run("a list that cannot be read", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root reads everything")
		}
		locked := filepath.Join(root, "locked")
		require.NoError(t, os.Mkdir(locked, 0o300))
		out, code := function(t, "apart_from_live", locked, folder)
		assert.Equal(t, 2, code)
		assert.Contains(t, out, "cannot be listed")
	})
}

func TestRunScript_StopsOnAPathThatIsNotThere(t *testing.T) {
	dir := resolvedTemp(t)
	file := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	out, code := function(t, "resolved", "the folder", dir)
	assert.Equal(t, 0, code)
	assert.Equal(t, dir+"\n", out)
	for _, path := range []string{"", file, filepath.Join(dir, "none"), filepath.Join(dir, "none", "none")} {
		out, code := function(t, "resolved", "the folder", path)
		assert.Equal(t, 2, code, path)
		assert.Contains(t, out, "stopped: the folder")
	}
}

// Wrong calls stop before any path is resolved.
func TestRunScript_RefusesWrongCalls(t *testing.T) {
	for _, args := range [][]string{{}, {"warm"}, {"-b", "warm"}, {"pristine", "probe"}, {"-b", "pristine", "probe"}, {"../x", "probe"}, {"", "probe"}} {
		out, code := script(t, append([]string{"./run.sh"}, args...)...)
		assert.Equal(t, 2, code, args)
		assert.Contains(t, out, "stopped: ")
	}
}

// The script cannot ask the config package for the name of the live folder.
func TestRunScript_NamesTheLiveFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root, err := config.DataRoot()
	require.NoError(t, err)
	name, err := filepath.Rel(home, root)
	require.NoError(t, err)
	text, err := os.ReadFile("run.sh")
	require.NoError(t, err)
	assert.Contains(t, string(text), `"$home/`+name+`"`)
}

// Only what is refused before anything is read or signed.
func TestSignScript_RefusesWrongCalls(t *testing.T) {
	for _, args := range [][]string{{}, {"abc123"}, {"main", "run.sh"}, {"abc123", "run.sh"}} {
		out, code := script(t, append([]string{"./sign.sh"}, args...)...)
		assert.Equal(t, 1, code, args)
		assert.Contains(t, out, "NOT SIGNED: ")
	}
}
