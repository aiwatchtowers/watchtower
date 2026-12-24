package host

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The held-status file says held only within the boot that wrote it and
// before its deadline; any doubt reads as not held.
func TestAOHReadHeldFailsClosed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, HeldFileName)
	boot := func(d time.Duration) func() (time.Duration, error) {
		return func() (time.Duration, error) { return d, nil }
	}
	id := func(s string) func() (string, error) { return func() (string, error) { return s, nil } }

	assert.False(t, readHeld(dir, "ws-a", boot(0), id("boot-1")), "no file")
	require.NoError(t, writeHeld(path, heldStatus{Held: true, Epoch: 3, UntilBootNS: int64(time.Minute), BootID: "boot-1", Workspace: "ws-a"}))
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

	assert.True(t, readHeld(dir, "ws-a", boot(time.Second), id("boot-1")))
	held, epoch := readHeldEpoch(dir, "ws-a", boot(time.Second), id("boot-1"))
	assert.True(t, held)
	assert.Equal(t, uint64(3), epoch, "the held lease's epoch")
	_, epoch = readHeldEpoch(dir, "ws-a", boot(time.Minute), id("boot-1"))
	assert.Zero(t, epoch, "no epoch past the deadline")
	assert.False(t, readHeld(dir, "ws-a", boot(time.Second), id("boot-2")), "another boot")
	assert.False(t, readHeld(dir, "ws-b", boot(time.Second), id("boot-1")), "another workspace")
	assert.False(t, readHeld(dir, "ws-a", boot(time.Minute), id("boot-1")), "at the deadline")
	assert.False(t, readHeld(dir, "ws-a", boot(2*time.Minute), id("boot-1")), "past the deadline")
	assert.False(t, readHeld(dir, "ws-a", func() (time.Duration, error) { return 0, errors.New("no clock") }, id("boot-1")))
	assert.False(t, readHeld(dir, "ws-a", boot(0), func() (string, error) { return "", errors.New("no id") }))
	assert.False(t, ReadHeld(dir, "ws-a"), "the real boot id is not boot-1")

	require.NoError(t, writeHeld(path, heldStatus{Held: false, Reason: ReasonHubOff}))
	assert.False(t, readHeld(dir, "ws-a", boot(0), id("boot-1")), "not held")
	require.NoError(t, os.WriteFile(path, []byte("{held"), 0o600))
	assert.False(t, readHeld(dir, "ws-a", boot(0), id("boot-1")), "damaged")
	require.NoError(t, writeHeld(path, heldStatus{Held: true, UntilBootNS: int64(time.Minute), Workspace: "ws-a"}))
	assert.False(t, readHeld(dir, "ws-a", boot(0), id("")), "no boot id in the file")
}

// The real boot id is readable on the platforms the runner ships on.
func TestAOHBootIDReadable(t *testing.T) {
	id, err := bootID()
	require.NoError(t, err)
	assert.NotEmpty(t, id)
}

// A state file of another zone or host, or a damaged one, is a fresh
// state; a state file is 0600.
func TestAOHStateFileBinding(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, StateFileName)
	f := &stateFile{path: path, syncDir: syncDir}
	st := loadState(path, "zone-1", "host-b")
	st.PullCursor = 7
	require.NoError(t, f.save(st))
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

	assert.Equal(t, uint64(7), loadState(path, "zone-1", "host-b").PullCursor)
	assert.Zero(t, loadState(path, "zone-2", "host-b").PullCursor, "another zone")
	assert.Zero(t, loadState(path, "zone-1", "host-c").PullCursor, "another host")
	require.NoError(t, os.WriteFile(path, []byte("[]"), 0o600))
	assert.Zero(t, loadState(path, "zone-1", "host-b").PullCursor, "damaged")

	f.syncDir = func(string) error { return errors.New("sync failed") }
	st.PullCursor = 8
	require.Error(t, f.save(st), "a failed dir sync is an error, saved again on the next change")
}
