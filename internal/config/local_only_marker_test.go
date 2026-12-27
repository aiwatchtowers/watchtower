package config

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	markerOn  = "ai:\n  local_only:\n    enabled: true\n    model: m\n    sources: [slack]\n"
	markerOff = "ai:\n  local_only:\n    enabled: false\n    model: m\n    sources: [slack]\n"
)

func markerFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	return path
}

func proceed() error { return nil }

func TestKeepLocalOnlyMarker_WritesAnEmptyPrivateFileOnce(t *testing.T) {
	path := markerFile(t, markerOn)
	assert.False(t, LocalOnlyMarked(path))
	require.NoError(t, KeepLocalOnlyMarker(path))
	assert.True(t, LocalOnlyMarked(path))
	info, err := os.Stat(localOnlyMarker(path))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	assert.Zero(t, info.Size(), "it names no data")

	// A marker that is there costs no write and no lock.
	require.NoError(t, os.Remove(path+".lock"))
	require.NoError(t, KeepLocalOnlyMarker(path))
	assert.NoFileExists(t, path+".lock")
}

// A reader that read "on" before somebody turned the switch off looks at the
// file again under the lock, so it does not bring the marker back.
func TestKeepLocalOnlyMarker_AReaderLateByAnOffWritesNothing(t *testing.T) {
	for name, body := range map[string]string{"off": markerOff, "no section": "ai:\n", "not YAML": "ai: [broken\n"} {
		t.Run(name, func(t *testing.T) {
			path := markerFile(t, body)
			require.NoError(t, KeepLocalOnlyMarker(path))
			assert.False(t, LocalOnlyMarked(path))
		})
	}
	t.Run("missing", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, KeepLocalOnlyMarker(path))
		assert.False(t, LocalOnlyMarked(path))
	})
}

// A read never waits for a writer, and never fails one of its own process.
func TestKeepLocalOnlyMarker_LeavesItToTheNextReadWhileSomebodyWrites(t *testing.T) {
	path := markerFile(t, markerOn)
	require.NoError(t, WithWriteLock(path, func(*WriteLock) error {
		require.NoError(t, KeepLocalOnlyMarker(path))
		assert.False(t, LocalOnlyMarked(path))
		return nil
	}))
	require.NoError(t, KeepLocalOnlyMarker(path))
	assert.True(t, LocalOnlyMarked(path))
}

func TestSaveLocalOnly_KeepsTheMarkerInStep(t *testing.T) {
	path := markerFile(t, "")
	require.NoError(t, SaveLocalOnly(path, nil, []byte(markerOn), func() error {
		assert.False(t, LocalOnlyMarked(path), "nothing before the last word")
		return nil
	}))
	assert.True(t, LocalOnlyMarked(path))
	noSwitch := []byte("ai:\n  local_only:\n    model: m\n")
	require.NoError(t, SaveLocalOnly(path, []byte(markerOn), noSwitch, proceed))
	assert.True(t, LocalOnlyMarked(path), "only a written off removes it")
	require.NoError(t, SaveLocalOnly(path, noSwitch, []byte(markerOff), proceed))
	assert.False(t, LocalOnlyMarked(path))
}

func TestSaveLocalOnly_ARefusedOnLeavesNoMarker(t *testing.T) {
	path := markerFile(t, "")
	stop := errors.New("stop")
	require.ErrorIs(t, SaveLocalOnly(path, nil, []byte(markerOn), func() error { return stop }), stop)
	require.ErrorIs(t, SaveLocalOnly(path, []byte("old: 1\n"), []byte(markerOn), proceed), ErrConfigChanged)
	assert.False(t, LocalOnlyMarked(path))
}

// The marker goes first: without it nothing is turned on. And when the
// settings cannot be written after it, it does not stay for a switch that was
// never on.
func TestSaveLocalOnly_OnNeedsBothFiles(t *testing.T) {
	t.Run("no marker", func(t *testing.T) {
		path := markerFile(t, "")
		dir := filepath.Dir(path)
		require.NoError(t, os.WriteFile(path+".lock", nil, 0o600))
		require.NoError(t, os.Chmod(dir, 0o500)) // a folder nothing can be written to
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		require.ErrorContains(t, SaveLocalOnly(path, nil, []byte(markerOn), proceed), "marker")
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Empty(t, got)
	})
	t.Run("no settings", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		err := SaveLocalOnly(path, nil, []byte(markerOn), func() error {
			return os.Mkdir(path, 0o700) // the rename over it fails
		})
		require.Error(t, err)
		assert.False(t, LocalOnlyMarked(path))
	})
}

// Readers and a writer at once: after the last write the marker says what the
// file says.
func TestLocalOnlyMarker_OnAndOffAtOnce(t *testing.T) {
	path := markerFile(t, markerOff)
	done := make(chan struct{})
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
					assert.NoError(t, KeepLocalOnlyMarker(path))
				}
			}
		})
	}
	for range 50 {
		require.NoError(t, SaveLocalOnly(path, []byte(markerOff), []byte(markerOn), proceed))
		require.True(t, LocalOnlyMarked(path))
		require.NoError(t, SaveLocalOnly(path, []byte(markerOn), []byte(markerOff), proceed))
		require.False(t, LocalOnlyMarked(path))
	}
	close(done)
	readers.Wait()
	assert.False(t, LocalOnlyMarked(path))
}
