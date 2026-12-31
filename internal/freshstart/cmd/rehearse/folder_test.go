package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// noDatabase is what the refusals are tried on: a step that opened it would
// fail with another exit code than a refusal.
const noDatabase = "not a database"

// copyFolder makes a folder at path that checkFolder takes.
func copyFolder(t *testing.T, path string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(path, 0o700))
	for name, text := range map[string]string{databaseFile: noDatabase, markerFile: ""} {
		require.NoError(t, os.WriteFile(filepath.Join(path, name), []byte(text), 0o600))
	}
	return path
}

func requireRefused(t *testing.T, folder, live, why string) {
	t.Helper()
	_, err := checkFolder(folder, live)
	require.Error(t, err)
	assert.Contains(t, reason(err), why)
}

const isLive = "this is the live data"

func TestCheckFolder_TakesACopy(t *testing.T) {
	root := t.TempDir()
	live := filepath.Join(root, "live")
	require.NoError(t, os.MkdirAll(live, 0o700))
	folder := copyFolder(t, filepath.Join(root, "copy"))
	want, err := filepath.EvalSymlinks(folder)
	require.NoError(t, err)

	got, err := checkFolder(folder, live)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	link := filepath.Join(root, "link")
	require.NoError(t, os.Symlink(folder, link))
	got, err = checkFolder(link, live)
	require.NoError(t, err)
	assert.Equal(t, want, got, "the resolved folder is used, not the link")

	_, err = checkFolder(folder, filepath.Join(root, "no such folder"))
	require.NoError(t, err, "an account with no live data")
}

// Refusal 1: the live data under any name.
func TestCheckFolder_RefusesTheLiveData(t *testing.T) {
	root := t.TempDir()
	live := filepath.Join(root, "Live")
	workspace := copyFolder(t, filepath.Join(live, "acme"))
	copyFolder(t, live)
	copyFolder(t, root)

	requireRefused(t, workspace, live, isLive)
	requireRefused(t, live, live, isLive)
	requireRefused(t, filepath.Join(workspace, "..", "acme"), live, isLive)
	requireRefused(t, root, live, isLive) // the live data is inside it

	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(workspace, link))
	requireRefused(t, link, live, isLive)

	liveLink := filepath.Join(t.TempDir(), "live link")
	require.NoError(t, os.Symlink(live, liveLink))
	requireRefused(t, workspace, liveLink, isLive)
	requireRefused(t, root, liveLink, isLive)

	t.Run("another case", func(t *testing.T) {
		other := filepath.Join(root, "lIVE", "ACME")
		if _, err := os.Stat(other); err != nil {
			t.Skip("this volume tells cases apart")
		}
		requireRefused(t, other, live, isLive)
		requireRefused(t, workspace, filepath.Join(root, "LIVE"), isLive)
	})
	t.Run("the live folder cannot be looked at", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root looks at everything")
		}
		locked := filepath.Join(t.TempDir(), "locked")
		require.NoError(t, os.MkdirAll(filepath.Join(locked, "live"), 0o700))
		require.NoError(t, os.Chmod(locked, 0))
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
		folder := copyFolder(t, filepath.Join(t.TempDir(), "copy"))
		requireRefused(t, folder, filepath.Join(locked, "live"), "looking at the live data folder")
	})
}

// Refusal 1: a file of the folder that is a file of another folder too.
func TestCheckFolder_RefusesLinkedFiles(t *testing.T) {
	live := t.TempDir()
	other := filepath.Join(t.TempDir(), databaseFile)
	require.NoError(t, os.WriteFile(other, []byte(noDatabase), 0o600))
	for name, link := range map[string]func(from, to string) error{"symlink": os.Symlink, "hard link": os.Link} {
		for _, file := range []string{databaseFile, databaseFile + "-wal", markerFile, "last_briefing.txt"} {
			t.Run(name+" "+file, func(t *testing.T) {
				folder := copyFolder(t, filepath.Join(t.TempDir(), "copy"))
				path := filepath.Join(folder, file)
				if err := os.Remove(path); err != nil {
					require.ErrorIs(t, err, os.ErrNotExist)
				}
				require.NoError(t, link(other, path))
				requireRefused(t, folder, live, name)
			})
		}
	}
}

// Refusal 3, and a folder with no database.
func TestCheckFolder_RefusesWithoutMarkerOrDatabase(t *testing.T) {
	live := t.TempDir()
	folder := copyFolder(t, filepath.Join(t.TempDir(), "copy"))
	marker := filepath.Join(folder, markerFile)
	require.NoError(t, os.Remove(marker))
	requireRefused(t, folder, live, "there is no "+markerFile)
	require.NoError(t, os.Mkdir(marker, 0o700))
	requireRefused(t, folder, live, markerFile+" is not a regular file")

	folder = copyFolder(t, filepath.Join(t.TempDir(), "copy"))
	require.NoError(t, os.Remove(databaseIn(folder)))
	requireRefused(t, folder, live, databaseFile)
	require.NoError(t, os.Mkdir(databaseIn(folder), 0o700))
	requireRefused(t, folder, live, databaseFile+" is not a regular file")

	requireRefused(t, marker+" that is not there", live, "resolving the folder")
}

// Refusal 2: $HOME does not move the live data.
func TestLiveRoot_IsNotFromHOME(t *testing.T) {
	want, err := liveRoot()
	require.NoError(t, err)
	t.Setenv("HOME", t.TempDir())
	got, err := liveRoot()
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.False(t, strings.HasPrefix(got, os.Getenv("HOME")))
}

// answer puts the test's answers in place of the kernel's and of the account's
// live data folder.
func answer(t *testing.T, sandbox func(operation, path string) int, live string) {
	t.Helper()
	oldSandbox, oldLive := askSandbox, askLive
	t.Cleanup(func() { askSandbox, askLive = oldSandbox, oldLive })
	askSandbox = sandbox
	askLive = func() (string, error) { return live, nil }
}

// refusedRun runs the tool, expects a refusal and the same files in folder
// after it, and returns what it said.
func refusedRun(t *testing.T, folder string, args ...string) string {
	t.Helper()
	names := func() (all []string) {
		entries, err := os.ReadDir(folder)
		require.NoError(t, err)
		for _, e := range entries {
			all = append(all, e.Name())
		}
		return all
	}
	before := names()
	var out, errOut bytes.Buffer
	require.Equal(t, exitRefused, run(args, &out, &errOut), errOut.String())
	assert.Empty(t, out.String())
	assert.Equal(t, before, names())
	return errOut.String()
}

// No sandbox, no run, and no path is looked at before it is asked.
func TestRun_RefusesWithoutASandbox(t *testing.T) {
	folder := copyFolder(t, filepath.Join(t.TempDir(), "copy"))
	for _, says := range []int{0, -1} {
		answer(t, func(string, string) int { return says }, t.TempDir())
		askLive = func() (string, error) { t.Error("a path was looked at"); return "", nil }
		assert.Contains(t, refusedRun(t, folder, folder, "probe"), "outside a sandbox")
		assert.Contains(t, refusedRun(t, folder), "outside a sandbox")
	}
}

func everythingDenied(string, string) int { return 1 }

// A sandbox that allows one of the things, or gives no answer to it, is not
// the tool's.
func TestRun_RefusesAnotherSandbox(t *testing.T) {
	live := t.TempDir()
	folder := copyFolder(t, filepath.Join(t.TempDir(), "copy"))
	home, err := homeOfAccount()
	require.NoError(t, err)
	for _, loose := range [][2]string{
		{"file-read-data", live},
		{"file-read-data", filepath.Join(home, ".config", "watchtower")},
		{"file-write-create", filepath.Join(filepath.Dir(folder), "beside-the-copy")},
		{"network-outbound", ""},
	} {
		for _, says := range []int{0, -1} {
			answer(t, func(operation, path string) int {
				if [2]string{operation, path} == loose {
					return says
				}
				return 1
			}, live)
			assert.Contains(t, refusedRun(t, folder, folder, "probe"), loose[0])
		}
	}
}

// Refusal 4, and what else is wrong with a call. Nothing is opened: the folder
// has the same files after it.
func TestRun_Refuses(t *testing.T) {
	live := t.TempDir()
	answer(t, everythingDenied, live)
	folder := copyFolder(t, filepath.Join(t.TempDir(), "copy"))
	call := func(args ...string) string {
		t.Helper()
		return refusedRun(t, folder, args...)
	}

	unmarked := copyFolder(t, filepath.Join(t.TempDir(), "copy"))
	require.NoError(t, os.Remove(filepath.Join(unmarked, markerFile)))
	inLive := copyFolder(t, filepath.Join(live, "acme"))
	for step := range steps {
		assert.Contains(t, refusedRun(t, unmarked, unmarked, step), "there is no "+markerFile)
		assert.Contains(t, refusedRun(t, inLive, inLive, step), isLive)
	}

	assert.Contains(t, call(), "usage")
	assert.Contains(t, call(folder), "usage")
	assert.Contains(t, call(folder, "sync"), "no such step")
	assert.Contains(t, call(folder, "Clear"), "no such step")
	assert.Contains(t, call(folder, "clear", "--force"), "takes no arguments")
	for _, value := range []string{"/elsewhere/config.yaml", ""} {
		t.Setenv(configPathEnv, value)
		assert.Contains(t, call(folder, "probe"), configPathEnv+" is set")
	}
}
