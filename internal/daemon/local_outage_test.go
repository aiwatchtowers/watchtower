package daemon

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/localonly"
	"watchtower/internal/ollama"
	"watchtower/internal/policy/policytest"
)

func TestWatch_RunsWhileSyncIsPaused(t *testing.T) {
	policytest.Set(t, nil)
	synctest.Test(t, func(t *testing.T) {
		var row localonly.Outage
		saved := false
		watch := &localonly.OutageWatch{
			Settings: func() (config.AIConfig, error) { return config.AIConfig{}, nil },
			Allowed:  func(config.AIConfig) bool { return true },
			Check: func(context.Context, string, string) (ollama.State, error) {
				return ollama.State{Reachable: true}, nil // without the model
			},
			Load:  func() (localonly.Outage, bool, error) { return row, saved, nil },
			Save:  func(o localonly.Outage) error { row, saved = o, true; return nil },
			Clear: func() error { saved = false; return nil },
			Now:   time.Now,
			Logf:  t.Logf,
		}
		h := startLoop(t, loopOpts{setup: func(d *Daemon) {
			d.SetSyncPaused(func() bool { return true })
			d.SetLocalOutage(watch.Run)
		}})
		time.Sleep(30*time.Minute + time.Second)
		synctest.Wait()
		requireNoCycle(t, h, "paused")
		assert.True(t, row.Open(time.Now()))
	})
}

func TestDaemon_ShutdownWaitsForTheOutageWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, ended := false, false
		h := startLoop(t, loopOpts{setup: func(d *Daemon) {
			d.SetLocalOutage(func(ctx context.Context) {
				started = true
				<-ctx.Done()
				time.Sleep(time.Second) // a write that is still running
				ended = true
			})
		}})
		synctest.Wait()
		require.True(t, started)
		h.cancel()
		err := <-h.done
		assert.True(t, ended, "Run returned before the watch did")
		h.done <- err // startLoop's cleanup reads it again
	})
}
