package sessionstart

import (
	"bytes"
	"context"
	"errors"
	"log"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
)

// TestSubSession_StartRefreshesSidecar: a sub-session of a session handed to
// Watchman gets his sidecar and git hooks once its folder is chosen and before
// its agent runs. A failure there is named in the log and the start goes on.
func TestSubSession_StartRefreshesSidecar(t *testing.T) {
	var logMu sync.Mutex
	var logged bytes.Buffer
	prev := log.Writer()
	log.SetOutput(writerFunc(func(p []byte) (int, error) {
		logMu.Lock()
		defer logMu.Unlock()
		return logged.Write(p)
	}))
	t.Cleanup(func() { log.SetOutput(prev) })
	for _, c := range []struct {
		name  string
		armed bool
		child bool
		// handOver is a restart's hand-over, which arms the new session itself
		// when armed is set.
		handOver bool
		onGoal   bool // it starts on a target that is handed to Watchman
		place    string
		broken   string // a table the read of the cover needs, gone
		fail     error
		want     bool
	}{
		{name: "a covered sub-session", armed: true, child: true, place: "folder", want: true},
		{name: "in a worktree of its own", armed: true, child: true, place: "worktree", want: true},
		{name: "the install fails", armed: true, child: true, place: "folder", fail: errors.New("the hooks could not be written"), want: true},
		{name: "the cover cannot be read", armed: true, child: true, place: "folder", broken: "watchman_arming"},
		{name: "its parent is not handed over", child: true, place: "folder"},
		{name: "a session without a parent", armed: true, place: "folder"},
		{name: "a root session handed over as it starts", handOver: true, armed: true, place: "folder", want: true},
		{name: "a root session on a goal handed to Watchman", onGoal: true, place: "folder", want: true},
		{name: "a root session whose hand-over leaves it to the owner", handOver: true, place: "folder"},
	} {
		t.Run(c.name, func(t *testing.T) {
			logMu.Lock()
			logged.Reset()
			logMu.Unlock()
			w := newWorld(t)
			w.installHome()
			parent := w.begin(handlers.StartRequest{Workbench: w.wb})
			if c.armed {
				_, err := w.db.ArmWatchman(db.WatchmanArming{Scope: "session", RefID: parent, ArmedAt: time.Now(), ArmedBy: "cli"})
				require.NoError(t, err)
			}
			r := handlers.StartRequest{Workbench: w.wb}
			if c.child {
				r.ParentSessionID = parent
			}
			if c.onGoal {
				tid := w.target("Ship it")
				w.armTarget(tid)
				r.Target = ptr(tid)
			}
			id := w.begin(r)
			var guarded []string
			d := w.deps()
			d.GuardFolder = func(ctx context.Context, folder string) error {
				_, bounded := ctx.Deadline()
				assert.True(t, bounded, "it runs under the placement lock")
				assert.Empty(t, w.list(), "before its agent is launched")
				assert.Equal(t, folder, w.row(id).folder, "after its folder is chosen")
				guarded = append(guarded, folder)
				return c.fail
			}
			if c.broken != "" {
				_, err := w.db.Exec(`ALTER TABLE ` + c.broken + ` RENAME TO gone`)
				require.NoError(t, err)
			}
			ctx := context.Background()
			if c.handOver {
				ctx = WithHandOver(ctx, func(_ context.Context, newID int64) error {
					assert.Empty(t, guarded, "the guard follows the hand-over")
					if !c.armed {
						return nil
					}
					_, err := w.db.ArmWatchman(db.WatchmanArming{Scope: "session", RefID: newID, ArmedAt: time.Now(), ArmedBy: "cli"})
					return err
				})
			}
			err := Finish(ctx, d, id, c.place, "", false)
			if c.broken == "" {
				require.NoError(t, err)
				w.launched(id)
			}
			assert.Equal(t, c.want, len(guarded) == 1, "%v", guarded)
			logMu.Lock()
			defer logMu.Unlock()
			named := bytes.Contains(logged.Bytes(), []byte("Watchman's guard was not put in its folder"))
			assert.Equal(t, c.fail != nil || c.broken != "", named, logged.String())
		})
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
