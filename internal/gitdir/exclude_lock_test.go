package gitdir

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLockExclude_CreatesInfoDirAndSerializes(t *testing.T) {
	common := filepath.Join(tempDir(t), ".git")

	unlock, err := LockExclude(t.Context(), common)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(common, "info", "watchtower-exclude.lock"))

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = LockExclude(cancelled, common)
	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "waiting for the exclude lock: ")

	unlock()
	unlock3, err := LockExclude(t.Context(), common)
	require.NoError(t, err)
	unlock3()
	assert.FileExists(t, filepath.Join(common, "info", "watchtower-exclude.lock"), "the lock file is left in place")
}

// A wait already under way gives up when its ctx is cancelled. Whether the
// pre-check or the wait catches the cancel, the error is the same.
func TestLockExclude_CancelWhileWaiting(t *testing.T) {
	common := filepath.Join(tempDir(t), ".git")
	unlock, err := LockExclude(t.Context(), common)
	require.NoError(t, err)
	defer unlock()

	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(started)
		u, err := LockExclude(ctx, common)
		if u != nil {
			u()
		}
		done <- err
	}()
	<-started
	cancel()
	err = <-done
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, "waiting for the exclude lock: context canceled", err.Error())
}
