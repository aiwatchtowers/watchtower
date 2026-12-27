package agy

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/devpack"
	"watchtower/internal/fsutil"
)

// trustFixture is a temporary HOME with agy's settings, the record's folder
// and one repository with one worktree, all with links resolved.
type trustFixture struct {
	t                *testing.T
	root             string
	settings, record string
	main, wt         string
}

func newTrustFixture(t *testing.T) trustFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	f := trustFixture{t: t, root: root,
		settings: filepath.Join(root, "home", ".gemini", "antigravity-cli", "settings.json"),
		record:   filepath.Join(root, "support", "agy-trust.json"),
		main:     filepath.Join(root, "acme"), wt: filepath.Join(root, "worktrees", "s1")}
	require.NoError(t, os.MkdirAll(filepath.Dir(f.settings), 0o755))
	f.repository(f.main)
	f.worktree(f.main, f.wt)
	return f
}

// repository makes a git repository with one commit at dir.
func (f trustFixture) repository(dir string) {
	f.t.Helper()
	f.git("init", "-q", dir)
	f.git("-C", dir, "commit", "-q", "--allow-empty", "-m", "x")
}

func (f trustFixture) worktree(main, dir string) {
	f.t.Helper()
	f.git("-C", main, "worktree", "add", "-q", "--detach", dir)
}

func (f trustFixture) git(args ...string) {
	f.t.Helper()
	out, err := exec.Command("git", append([]string{"-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)...).CombinedOutput()
	require.NoError(f.t, err, string(out))
}

func (f trustFixture) copy() error {
	return copyTrust(context.Background(), f.settings, f.record, f.wt, f.main)
}

func (f trustFixture) prune() []string {
	f.t.Helper()
	removed, err := pruneTrust(context.Background(), f.settings, f.record)
	require.NoError(f.t, err)
	return removed
}

// write stores settings with the given trusted folders between two keys whose
// bytes no JSON writer would produce again.
func (f trustFixture) write(trusted ...string) {
	f.t.Helper()
	require.NoError(f.t, os.WriteFile(f.settings, []byte(settingsText(trusted...)), 0o640))
}

func settingsText(trusted ...string) string {
	quoted := make([]string, len(trusted))
	for i, p := range trusted {
		quoted[i] = "\n    \"" + p + "\""
	}
	return "{\n  \"zeta\": {\"b\":1.50,  \"a\": \"\\u00e9 <x>\"},\n  \"trustedWorkspaces\": [" + strings.Join(quoted, ",") +
		"\n  ],\n  \"alpha\" : [ 1,2 ]\n}\n"
}

func (f trustFixture) text() string { return readText(f.t, f.settings) }

func readText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

func (f trustFixture) trusted() []string {
	f.t.Helper()
	var s struct {
		TrustedWorkspaces []string `json:"trustedWorkspaces"`
	}
	require.NoError(f.t, json.Unmarshal([]byte(f.text()), &s))
	return s.TrustedWorkspaces
}

func (f trustFixture) recorded() []trustEntry {
	f.t.Helper()
	b, err := os.ReadFile(f.record)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(f.t, err)
	var out []trustEntry
	require.NoError(f.t, json.Unmarshal(b, &out))
	return out
}

func TestAgyTrustCopied(t *testing.T) {
	f := newTrustFixture(t)
	f.write(f.main)
	require.NoError(t, f.copy())
	assert.Equal(t, settingsText(f.main, f.wt), f.text(), "one entry more, every other byte as it was")
	assert.Equal(t, []trustEntry{{Path: f.wt, Main: f.main}}, f.recorded())
	info, err := os.Stat(f.record)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	info, err = os.Stat(f.settings)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o640), info.Mode().Perm(), "the owner's mode is kept")

	first, err := os.Stat(f.settings)
	require.NoError(t, err)
	require.NoError(t, f.copy())
	second, err := os.Stat(f.settings)
	require.NoError(t, err)
	assert.True(t, os.SameFile(first, second), "a second launch writes nothing")
	assert.Len(t, f.recorded(), 1)
}

// Links in either path are resolved before they are compared and written.
func TestAgyTrustResolvesLinks(t *testing.T) {
	f := newTrustFixture(t)
	f.write(f.main)
	linkMain, linkWT := filepath.Join(f.root, "lm"), filepath.Join(f.root, "lw")
	require.NoError(t, os.Symlink(f.main, linkMain))
	require.NoError(t, os.Symlink(f.wt, linkWT))
	require.NoError(t, copyTrust(context.Background(), f.settings, f.record, linkWT, linkMain))
	assert.Equal(t, []string{f.main, f.wt}, f.trusted())
	assert.Equal(t, []trustEntry{{Path: f.wt, Main: f.main}}, f.recorded())
}

// A linked settings.json is written at its target, one written on one line
// stays on it, and an empty list is no trust.
func TestAgyTrustLinkedSettings(t *testing.T) {
	f := newTrustFixture(t)
	target := filepath.Join(f.root, "dotfiles.json")
	require.NoError(t, os.WriteFile(target, []byte(`{"trustedWorkspaces":["`+f.main+`"],"x":1}`), 0o600))
	require.NoError(t, os.Symlink(target, f.settings))
	require.NoError(t, f.copy())
	assert.Equal(t, `{"trustedWorkspaces":["`+f.main+`","`+f.wt+`"],"x":1}`, readText(t, target))
	info, err := os.Lstat(f.settings)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink, "the link stays a link")
}

func TestAgyTrustOnlyFromATrustedMain(t *testing.T) {
	f := newTrustFixture(t)
	for name, trusted := range map[string][]string{
		"empty list": nil, "a parent of it": {f.root}, "a folder below it": {filepath.Join(f.main, "sub")},
	} {
		t.Run(name, func(t *testing.T) {
			f.write(trusted...)
			before := f.text()
			require.NoError(t, f.copy())
			assert.Equal(t, before, f.text())
			assert.Empty(t, f.recorded())
		})
	}
	f.write(f.main)
	require.NoError(t, copyTrust(context.Background(), f.settings, f.record, f.main, ""), "not a linked worktree")
	assert.Equal(t, settingsText(f.main), f.text())
}

// Only git's own record of a worktree, inside the repository, makes a folder
// that repository's: a folder cannot claim it by itself.
func TestAgyTrustForgedWorktreeLink(t *testing.T) {
	f := newTrustFixture(t)
	realTree := filepath.Join(f.root, "real")
	f.worktree(f.main, realTree)
	put := func(path, text string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	}
	forged := map[string]func(dir string){
		"names the repository": func(dir string) { put(filepath.Join(dir, ".git"), "gitdir: "+f.main+"/.git\n") },
		"names another worktree's record": func(dir string) {
			put(filepath.Join(dir, ".git"), "gitdir: "+f.main+"/.git/worktrees/real\n")
		},
		"brings a record of its own": func(dir string) {
			admin := filepath.Join(dir, "admin")
			put(filepath.Join(dir, ".git"), "gitdir: "+admin+"\n")
			put(filepath.Join(admin, "gitdir"), filepath.Join(dir, ".git")+"\n")
			put(filepath.Join(admin, "commondir"), f.main+"/.git\n")
		},
	}
	for name, forge := range forged {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(f.root, "forged", strings.ReplaceAll(name, " ", "-"))
			forge(dir)
			main, _ := devpack.MainCheckout(dir)
			assert.Empty(t, main)
			f.write(f.main)
			require.NoError(t, copyTrust(context.Background(), f.settings, f.record, dir, main))
			assert.Equal(t, settingsText(f.main), f.text())
			assert.Empty(t, f.recorded())
		})
	}
	main, linked := devpack.MainCheckout(realTree)
	require.True(t, linked)
	require.NoError(t, copyTrust(context.Background(), f.settings, f.record, realTree, main))
	assert.Equal(t, []string{f.main, realTree}, f.trusted(), "a real worktree is")
}

func TestAgyTrustUnreadableSettings(t *testing.T) {
	for name, text := range map[string]string{
		"broken": `{"trustedWorkspaces": ["MAIN"`, "more after the object": `{"trustedWorkspaces": ["MAIN"]} {}`,
		"not an object": `["MAIN"]`, "list of numbers": `{"trustedWorkspaces": [1, 2]}`,
		"a number beside it": `{"trustedWorkspaces": ["MAIN", 2]}`, "no list": `{"trustedWorkspaces": "MAIN"}`,
		"null": `{"trustedWorkspaces": null}`, "the key twice": `{"trustedWorkspaces": ["MAIN"], "trustedWorkspaces": ["MAIN"]}`,
		"empty": "",
	} {
		t.Run(name, func(t *testing.T) {
			f := newTrustFixture(t)
			text := strings.ReplaceAll(text, "MAIN", f.main)
			require.NoError(t, os.WriteFile(f.settings, []byte(text), 0o600))
			assert.Error(t, f.copy())
			assert.Equal(t, text, f.text())
			assert.Empty(t, f.recorded())
			require.NoError(t, os.MkdirAll(filepath.Dir(f.record), 0o700))
			record := `[{"path":"` + f.wt + `","main":"` + f.main + `"}]`
			require.NoError(t, os.WriteFile(f.record, []byte(record), 0o600))
			_, err := pruneTrust(context.Background(), f.settings, f.record)
			assert.Error(t, err)
			assert.Equal(t, text, f.text())
			assert.Equal(t, record, readText(t, f.record))
		})
	}
	t.Run("missing", func(t *testing.T) {
		f := newTrustFixture(t)
		assert.Error(t, f.copy())
		assert.NoFileExists(t, f.settings)
		assert.Empty(t, f.recorded())
	})
	t.Run("read-only folder", func(t *testing.T) {
		f := newTrustFixture(t)
		f.write(f.main)
		dir := filepath.Dir(f.settings)
		require.NoError(t, os.Chmod(dir, 0o500))
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		assert.Error(t, f.copy())
		assert.Equal(t, settingsText(f.main), f.text())
		assert.Empty(t, f.recorded(), "nothing was added, so nothing is recorded")
	})
	t.Run("read-only file", func(t *testing.T) {
		f := newTrustFixture(t)
		f.write(f.main)
		require.NoError(t, os.Chmod(f.settings, 0o400))
		assert.Error(t, f.copy())
		assert.Equal(t, settingsText(f.main), f.text())
	})
}

// An unreadable record: nothing is removed and nothing added.
func TestAgyTrustUnreadableRecord(t *testing.T) {
	for name, text := range map[string]string{
		"broken": `[{"path":`, "another shape": `{"path":"/a"}`, "no path": `[{"main":"/a"}]`, "relative": `[{"path":"a","main":"/a"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newTrustFixture(t)
			f.write(f.main)
			require.NoError(t, os.MkdirAll(filepath.Dir(f.record), 0o700))
			require.NoError(t, os.WriteFile(f.record, []byte(text), 0o600))
			assert.Error(t, f.copy())
			_, err := pruneTrust(context.Background(), f.settings, f.record)
			assert.Error(t, err)
			assert.Equal(t, settingsText(f.main), f.text())
			assert.Equal(t, text, readText(t, f.record))
		})
	}
}

// A crash after the record and before settings.json leaves a record without
// an entry: the next launch writes the entry, a cleanup drops the record.
func TestAgyTrustCrashBetweenWrites(t *testing.T) {
	crash := func(t *testing.T) trustFixture {
		f := newTrustFixture(t)
		f.write(f.main)
		hookTrust(t, func(int) { panic("crash") })
		assert.Panics(t, func() { _ = f.copy() })
		beforeTrustRename = func(int) {}
		assert.Equal(t, settingsText(f.main), f.text())
		require.Len(t, f.recorded(), 1, "the record comes first")
		return f
	}
	t.Run("next launch", func(t *testing.T) {
		f := crash(t)
		require.NoError(t, f.copy())
		assert.Equal(t, []string{f.main, f.wt}, f.trusted())
		assert.Len(t, f.recorded(), 1)
	})
	t.Run("next cleanup", func(t *testing.T) {
		f := crash(t)
		assert.Empty(t, f.prune())
		assert.Empty(t, f.recorded())
		assert.Equal(t, settingsText(f.main), f.text())
	})
	t.Run("a cleanup cut short is finished by the next", func(t *testing.T) {
		f := newTrustFixture(t)
		f.write(f.main)
		require.NoError(t, f.copy())
		require.NoError(t, os.RemoveAll(f.wt))
		hookTrust(t, func(int) { panic("crash") })
		assert.Panics(t, func() { _, _ = pruneTrust(context.Background(), f.settings, f.record) })
		beforeTrustRename = func(int) {}
		require.Len(t, f.recorded(), 1)
		assert.Equal(t, []string{f.wt}, f.prune())
		assert.Equal(t, settingsText(f.main), f.text())
	})
}

// hookTrust runs fn right before each comparison that precedes the rename.
func hookTrust(t *testing.T, fn func(attempt int)) {
	old := beforeTrustRename
	beforeTrustRename = fn
	t.Cleanup(func() { beforeTrustRename = old })
}

func TestAgyTrustSettingsChangedMeanwhile(t *testing.T) {
	t.Run("once", func(t *testing.T) {
		f := newTrustFixture(t)
		f.write(f.main)
		hookTrust(t, func(attempt int) {
			if attempt == 0 {
				f.write(f.main, "/opt/other")
			}
		})
		require.NoError(t, f.copy())
		assert.Equal(t, settingsText(f.main, "/opt/other", f.wt), f.text())
	})
	t.Run("twice", func(t *testing.T) {
		f := newTrustFixture(t)
		f.write(f.main)
		hookTrust(t, func(attempt int) { f.write(f.main, "/opt/other"+strings.Repeat("x", attempt)) })
		assert.Error(t, f.copy())
		assert.Equal(t, settingsText(f.main, "/opt/otherx"), f.text(), "the other writer's bytes stay")
		assert.Empty(t, f.recorded())
		left, err := filepath.Glob(filepath.Join(filepath.Dir(f.settings), "*tmp*"))
		require.NoError(t, err)
		assert.Empty(t, left)
	})
	t.Run("the main folder's trust went meanwhile", func(t *testing.T) {
		f := newTrustFixture(t)
		f.write(f.main)
		hookTrust(t, func(int) { f.write("/opt/other") })
		require.NoError(t, f.copy())
		assert.Equal(t, settingsText("/opt/other"), f.text())
		assert.Empty(t, f.recorded())
	})
	t.Run("the owner trusted the worktree meanwhile", func(t *testing.T) {
		f := newTrustFixture(t)
		f.write(f.main)
		hookTrust(t, func(int) { f.write(f.main, f.wt) })
		require.NoError(t, f.copy())
		assert.Empty(t, f.recorded(), "that entry is the owner's")
	})
}

func TestAgyTrustRemovedWithItsWorktree(t *testing.T) {
	f := newTrustFixture(t)
	f.write(f.main)
	require.NoError(t, f.copy())
	assert.Empty(t, f.prune(), "the worktree is there")
	assert.Len(t, f.recorded(), 1)
	require.NoError(t, os.RemoveAll(f.wt))
	assert.Equal(t, []string{f.wt}, f.prune())
	assert.Equal(t, settingsText(f.main), f.text(), "byte for byte what the owner had")
	assert.Empty(t, f.recorded())
}

func TestAgyTrustKeepsOwnerEntry(t *testing.T) {
	f := newTrustFixture(t)
	f.write(f.main, f.wt)
	require.NoError(t, f.copy())
	assert.Empty(t, f.recorded(), "the owner's entry is not ours")
	require.NoError(t, os.RemoveAll(f.wt))
	assert.Empty(t, f.prune())
	assert.Equal(t, settingsText(f.main, f.wt), f.text())
}

// Both folders gone at once is a volume that is not mounted.
func TestAgyTrustKeepsUnmounted(t *testing.T) {
	f := newTrustFixture(t)
	f.write(f.main)
	require.NoError(t, f.copy())
	require.NoError(t, os.RemoveAll(f.wt))
	require.NoError(t, os.RemoveAll(f.main))
	assert.Empty(t, f.prune())
	assert.Equal(t, settingsText(f.main, f.wt), f.text())
	assert.Len(t, f.recorded(), 1)
}

// A removed worktree's path that something else took before a prune is not
// covered by the trust of the repository it belonged to.
func TestAgyTrustGoesWhenItsPathIsReused(t *testing.T) {
	for name, reuse := range map[string]func(f trustFixture){
		"another repository": func(f trustFixture) { f.repository(f.wt) },
		"another repository's worktree": func(f trustFixture) {
			other := filepath.Join(f.root, "other")
			f.repository(other)
			f.worktree(other, f.wt)
		},
		"a plain folder": func(f trustFixture) { require.NoError(f.t, os.MkdirAll(f.wt, 0o755)) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newTrustFixture(t)
			f.write(f.main)
			require.NoError(t, f.copy())
			f.git("-C", f.main, "worktree", "remove", f.wt)
			reuse(f)
			assert.Equal(t, []string{f.wt}, f.prune())
			assert.Equal(t, settingsText(f.main), f.text())
			assert.Empty(t, f.recorded())
		})
		t.Run(name+", trusted by the owner", func(t *testing.T) {
			f := newTrustFixture(t)
			f.write(f.main, f.wt)
			require.NoError(t, f.copy())
			f.git("-C", f.main, "worktree", "remove", f.wt)
			reuse(f)
			assert.Empty(t, f.prune())
			assert.Equal(t, settingsText(f.main, f.wt), f.text())
		})
	}
}

// Whether a recorded path is still a worktree is only known while its
// repository can be read: without it, and when the path itself cannot be
// looked at, the entry stays.
func TestAgyTrustKeptWhileTheRepositoryIsUnavailable(t *testing.T) {
	for name, hide := range map[string]func(f trustFixture){
		"the repository folder is gone": func(f trustFixture) { require.NoError(f.t, os.Rename(f.main, f.main+"-away")) },
		"an empty mount point": func(f trustFixture) {
			require.NoError(f.t, os.Rename(f.main, f.main+"-away"))
			require.NoError(f.t, os.Mkdir(f.main, 0o755))
		},
		"an empty mount point, the worktree gone too": func(f trustFixture) {
			require.NoError(f.t, os.RemoveAll(f.wt))
			require.NoError(f.t, os.Rename(f.main, f.main+"-away"))
			require.NoError(f.t, os.Mkdir(f.main, 0o755))
		},
		"the repository cannot be read":    func(f trustFixture) { f.lock(filepath.Join(f.main, ".git")) },
		"its worktree list cannot be read": func(f trustFixture) { f.lock(filepath.Join(f.main, ".git", "worktrees")) },
		"the worktree cannot be read":      func(f trustFixture) { f.lock(f.wt) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newTrustFixture(t)
			f.write(f.main)
			require.NoError(t, f.copy())
			hide(f)
			assert.Empty(t, f.prune())
			assert.Equal(t, settingsText(f.main, f.wt), f.text())
			assert.Len(t, f.recorded(), 1)
		})
	}
}

// lock takes every permission off dir until the test ends.
func (f trustFixture) lock(dir string) {
	f.t.Helper()
	require.NoError(f.t, os.Chmod(dir, 0))
	f.t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

func TestAgyTrustRevokedWithMain(t *testing.T) {
	f := newTrustFixture(t)
	f.write(f.main)
	require.NoError(t, f.copy())
	f.write("/opt/other", f.wt, "/opt/owner")
	assert.Equal(t, []string{f.wt}, f.prune())
	assert.Equal(t, settingsText("/opt/other", "/opt/owner"), f.text())
	assert.Empty(t, f.recorded())
	assert.DirExists(t, f.wt)
}

func TestAgyTrustTwoWorkspaces(t *testing.T) {
	f := newTrustFixture(t)
	f.write(f.main)
	other := filepath.Join(f.root, "worktrees", "s2")
	f.worktree(f.main, other)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, wt := range []string{f.wt, other} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = copyTrust(context.Background(), f.settings, f.record, wt, f.main)
		}()
	}
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	assert.ElementsMatch(t, []string{f.main, f.wt, other}, f.trusted())
	assert.ElementsMatch(t, []trustEntry{{f.wt, f.main}, {other, f.main}}, f.recorded())

	t.Run("a held lock", func(t *testing.T) {
		f := newTrustFixture(t)
		f.write(f.main)
		require.NoError(t, os.MkdirAll(filepath.Dir(f.record), 0o700))
		unlock, err := fsutil.LockFile(context.Background(), filepath.Join(filepath.Dir(f.record), "agy-trust.lock"))
		require.NoError(t, err)
		defer unlock()
		old := trustLockWait
		trustLockWait = time.Nanosecond
		t.Cleanup(func() { trustLockWait = old })
		assert.ErrorIs(t, f.copy(), context.DeadlineExceeded)
		assert.Equal(t, settingsText(f.main), f.text())
		assert.Empty(t, f.recorded())
	})
}
