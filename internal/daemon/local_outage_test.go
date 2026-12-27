package daemon

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness/localserver"
	_ "watchtower/internal/harness/ollama" // the server localserver.Registered finds
	"watchtower/internal/localonly"
	"watchtower/internal/policy/policytest"
)

func TestWatch_RunsWhileSyncIsPaused(t *testing.T) {
	policytest.Set(t, nil)
	const server, model = "http://localhost:11434", "local-model"
	synctest.Test(t, func(t *testing.T) {
		var row localonly.Outage
		watch := &localonly.OutageWatch{
			Settings: func() (config.AIConfig, error) {
				return config.AIConfig{OllamaURL: server, LocalOnly: config.LocalOnlyConfig{Model: model}}, nil
			},
			Allowed: func(config.AIConfig) bool { return true },
			Check: func(context.Context, string, string) (localserver.State, error) {
				return localserver.State{Reachable: true}, nil // without the model
			},
			Save: func(o localonly.Outage) error { row = o; return nil },
			Extend: func(o localonly.Outage, seen time.Time) (bool, error) {
				row.Seen = seen
				return true, nil
			},
			Clear: func(context.Context) error { row = localonly.Outage{}; return nil },
			Now:   time.Now,
			Logf:  t.Logf,
		}
		h := startLoop(t, loopOpts{setup: func(d *Daemon) {
			d.SetSyncPaused(func() bool { return true })
			d.SetLocalOutage(watch)
		}})
		time.Sleep(30*time.Minute + time.Second)
		synctest.Wait()
		requireNoCycle(t, h, "paused")
		assert.True(t, row.Open(time.Now(), server, model))
	})
}

// fakeOutageWatch has a row an earlier daemon left. Its run takes a second to
// end.
type fakeOutageWatch struct {
	row    bool
	events []string
}

func (w *fakeOutageWatch) Reset() {
	w.row = false
	w.events = append(w.events, "reset")
}

func (w *fakeOutageWatch) Run(ctx context.Context) {
	w.row = true
	<-ctx.Done()
	time.Sleep(time.Second) // a write that is still running
	w.events = append(w.events, "run ended")
}

// startRunner is an executor that reports how often the count had been reset
// when it started.
type startRunner struct {
	watch  *fakeOutageWatch
	resets chan int
}

func (r startRunner) Run(ctx context.Context) error {
	r.resets <- len(r.watch.events)
	<-ctx.Done()
	return nil
}

func (startRunner) Wake() {}

func TestDaemon_OldOutageIsGoneBeforeTheExecutorStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &fakeOutageWatch{row: true}
		exec := startRunner{watch: w, resets: make(chan int, 1)}
		startLoop(t, loopOpts{setup: func(d *Daemon) {
			d.SetAutomations(&gateRunner{}, exec)
			d.SetLocalOutage(w)
		}})
		assert.Equal(t, 1, <-exec.resets, "the executor started before the row was cleared")
	})
}

func TestDaemon_ShutdownWaitsForTheOutageWatchAndClears(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &fakeOutageWatch{row: true}
		h := startLoop(t, loopOpts{setup: func(d *Daemon) { d.SetLocalOutage(w) }})
		synctest.Wait()
		require.True(t, w.row)
		h.cancel()
		err := <-h.done
		assert.Equal(t, []string{"reset", "run ended", "reset"}, w.events)
		assert.False(t, w.row)
		h.done <- err // startLoop's cleanup reads it again
	})
}
