package agy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/digest"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

const rootFlags = "--gemini-dir .local/share/watchtower/.agy-home/gemini --app-data-dir .local/share/watchtower/.agy-home/data"

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	require.NoError(t, err)
	return info.Mode()
}

func TestAgyPrivateRoot(t *testing.T) {
	// ready is a home whose private root is there with the mode.
	ready := func(t *testing.T, perm os.FileMode) (home, root string) {
		t.Helper()
		home = t.TempDir()
		root = filepath.Join(home, privateHome)
		require.NoError(t, os.MkdirAll(root, 0o700))
		require.NoError(t, os.Chmod(root, perm))
		return home, root
	}
	t.Run("made", func(t *testing.T) {
		home := t.TempDir()
		root, args, err := privateRoot([]string{"HOME=/nowhere", "HOME=" + home}) // the last one counts
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(home, privateHome), root)
		assert.Equal(t, rootFlags, strings.Join(args, " "))
		assert.Equal(t, os.ModeDir|0o700, mode(t, root))
	})
	t.Run("a wrong mode is narrowed", func(t *testing.T) {
		home, root := ready(t, 0o755)
		require.NoError(t, os.Mkdir(filepath.Join(root, dataFolder), 0o755))
		_, _, err := privateRoot([]string{"HOME=" + home})
		require.NoError(t, err)
		assert.Equal(t, os.ModeDir|0o700, mode(t, root))
		assert.Equal(t, os.ModeDir|0o700, mode(t, filepath.Join(root, dataFolder)))
	})
	t.Run("what a killed run left is used again", func(t *testing.T) {
		home, root := ready(t, 0o700)
		left := filepath.Join(root, dataFolder, "conversation")
		require.NoError(t, os.Mkdir(filepath.Dir(left), 0o700))
		require.NoError(t, os.WriteFile(left, []byte("half"), 0o600))
		_, _, err := privateRoot([]string{"HOME=" + home})
		require.NoError(t, err)
		assert.Equal(t, "half", string(readFile(t, left)))
	})
	t.Run("many creators at once", func(t *testing.T) {
		home := t.TempDir()
		start := make(chan struct{})
		errs := make([]error, 16)
		var all sync.WaitGroup
		for i := range errs {
			all.Go(func() {
				<-start
				_, _, errs[i] = privateRoot([]string{"HOME=" + home})
			})
		}
		close(start)
		all.Wait()
		require.NoError(t, errors.Join(errs...))
		assert.Equal(t, os.ModeDir|0o700, mode(t, filepath.Join(home, privateHome)))
	})
	t.Run("a link is not followed", func(t *testing.T) {
		for _, name := range []string{"", geminiFolder, dataFolder} {
			home, root := ready(t, 0o700)
			theirs := filepath.Join(home, ".gemini")
			require.NoError(t, os.Mkdir(theirs, 0o755))
			at := filepath.Join(root, name)
			if name == "" {
				require.NoError(t, os.Remove(root))
			}
			require.NoError(t, os.Symlink(theirs, at))
			_, _, err := privateRoot([]string{"HOME=" + home})
			require.Error(t, err, "link at %q", name)
			assert.Equal(t, os.ModeDir|0o755, mode(t, theirs), "the owner's folder is untouched")
		}
	})
	t.Run("no usable home", func(t *testing.T) {
		for _, env := range [][]string{nil, {"HOME="}, {"HOME=here"}} {
			_, _, err := privateRoot(env)
			assert.Error(t, err)
		}
	})
}

// callers are the two kinds of call; each runs one on f.
var callers = map[string]func(t *testing.T, f *fakeAgy) error{
	"batch": func(t *testing.T, f *fakeAgy) error {
		_, _, _, err := NewGenerator("", "", f.cfg).Generate(ctxFor(t), "system", "user", "")
		return err
	},
	"chat": func(t *testing.T, f *fakeAgy) error {
		_, _, err := NewClient("", "x.db", f.cfg).QuerySync(ctxFor(t), "system", "user", "")
		return err
	},
}

// No call runs on the owner's normal root, chat or background: without the
// private one it fails, typed, and is not tried again.
func TestAgyIsolatedRootRequired(t *testing.T) {
	for name, call := range callers {
		t.Run(name, func(t *testing.T) {
			t.Run("used", func(t *testing.T) {
				f := newFakeAgy(t)
				require.NoError(t, call(t, f))
				assert.Equal(t, []string{"acp " + rootFlags}, f.launches(t))
				assert.NoDirExists(t, filepath.Join(f.home, ".gemini"))
			})
			t.Run("cannot be made", func(t *testing.T) {
				f := newFakeAgy(t)
				theirs := filepath.Join(f.home, ".gemini")
				require.NoError(t, os.Mkdir(theirs, 0o700))
				root := filepath.Join(f.home, privateHome)
				require.NoError(t, os.MkdirAll(filepath.Dir(root), 0o700))
				require.NoError(t, os.Symlink(theirs, root))
				err := call(t, f)
				assert.Equal(t, providers.Capability, failureOf(t, err).Category)
				require.ErrorIs(t, err, ErrIsolationUnavailable)
				assert.ErrorIs(t, err, digest.ErrAICall)
				assert.NotContains(t, err.Error(), f.home)
				assert.Empty(t, f.launches(t))
			})
			t.Run("refused by agy", func(t *testing.T) {
				f := newFakeAgy(t, refusesRoot)
				err := call(t, f)
				assert.Equal(t, providers.Transport, failureOf(t, err).Category)
				require.ErrorIs(t, err, ErrTransportCrashed)
				assert.Contains(t, logredact.Full(err), "must not be absolute", "the owner sees why")
				assert.NotContains(t, err.Error(), "must not be absolute")
				assert.Equal(t, []string{"acp " + rootFlags}, f.launches(t), "one start, on the private root")
			})
		})
	}
}

// The words for a Mac where agy cannot be kept apart.
func TestAgyBackgroundRoleRefusedWithoutIsolation(t *testing.T) {
	f := newFakeAgy(t)
	t.Setenv("HOME", "")
	err := callers["batch"](t, f)
	assert.Equal(t, providers.Capability, failureOf(t, err).Category)
	assert.Contains(t, err.Error(), "Antigravity can't run background tasks on this Mac")
	assert.Contains(t, callers["chat"](t, f).Error(), "Antigravity can't run on this Mac")
	assert.Empty(t, f.launches(t))
}
