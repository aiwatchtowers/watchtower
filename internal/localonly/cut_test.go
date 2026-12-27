package localonly

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness/localserver"
)

// A caller's own time that runs out while the model works at the prompt can be
// told from a stop, but only by who asks: to others it is a plain cancel.
func TestCutAsTimeout(t *testing.T) {
	for _, tc := range []struct {
		name          string
		cause         error
		locked, loads bool
		timedOut      bool
	}{
		{name: "the caller's time is up", cause: context.DeadlineExceeded, timedOut: true},
		{name: "a stop"},
		{name: "a stop with a reason", cause: errors.New("moved to another host")},
		{name: "after a wait for the lock", cause: context.DeadlineExceeded, locked: true},
		{name: "while the model loads", cause: context.DeadlineExceeded, loads: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, config.LocalOnlySlack)
			r.local.on = slow(9 * time.Minute)
			if tc.loads {
				r.d.CheckLocal = func(ctx context.Context, _, _ string) (localserver.State, error) {
					<-ctx.Done()
					return localserver.State{Installed: true, OnThisMac: true}, ctx.Err()
				}
			}
			g := r.wrap()
			synctest.Test(t, func(t *testing.T) {
				if tc.locked {
					unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
					require.NoError(t, err)
					time.AfterFunc(time.Minute, unlock)
				}
				ctx, cancel := context.WithCancelCause(background("reactioncmd.command"))
				time.AfterFunc(2*time.Minute, func() { cancel(tc.cause) })
				_, err := call(digest.WithReplySchema(ctx, textSchema()), g)
				assert.ErrorIs(t, err, context.Canceled)
				assert.False(t, IsItemError(err))

				var item *ItemError
				if got := CutAsTimeout(err); tc.timedOut {
					require.ErrorAs(t, got, &item)
					assert.Equal(t, TimedOut, item.Kind)
					assert.True(t, item.Sent)
				} else {
					assert.Equal(t, err, got)
				}
			})
		})
	}
	assert.NoError(t, CutAsTimeout(nil))
}
