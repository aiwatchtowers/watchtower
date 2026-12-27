package localsetup

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/fsutil"
	"watchtower/internal/harness/localserver"
	_ "watchtower/internal/harness/ollama" // the server localserver.Registered finds
)

// meanwhile runs do once inside the next Run, after it has read the state and
// before it asks for the lock.
func (r *pullRig) meanwhile(do func()) {
	machine, once := r.p.Machine, sync.Once{}
	r.p.Machine = func() (Machine, error) {
		once.Do(do)
		return machine()
	}
}

// held takes the lock as another process does.
func (r *pullRig) held() (unlock func()) {
	r.t.Helper()
	unlock, ok, err := fsutil.TryLockFile(pullLock(r.p.Dir))
	require.NoError(r.t, err)
	require.True(r.t, ok)
	return sync.OnceFunc(unlock)
}

// disk gives the next Run a disk with free GB; set changes it while it runs.
func (r *pullRig) disk(free int64) (set func(int64)) {
	var now atomic.Int64
	now.Store(free)
	r.p.Machine = func() (Machine, error) { return Machine{MemoryGB: 64, FreeBytes: now.Load() * gb}, nil }
	return now.Store
}

// look holds the lock as a look at the state does, for as long as the test says.
func (r *pullRig) look() (done func()) {
	r.t.Helper()
	f, err := os.OpenFile(pullLock(r.p.Dir), os.O_CREATE|os.O_RDONLY, 0o600)
	require.NoError(r.t, err)
	require.NoError(r.t, syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB))
	return sync.OnceFunc(func() { _ = f.Close() })
}

func TestReadPull_TwoLooksAtOnce(t *testing.T) {
	r := newPullRig(t)
	st := r.save(PullState{State: PullRunning, Done: 7, Total: 100})
	defer r.look()()
	got, live, ok := ReadPull(r.p.Dir)
	assert.True(t, ok)
	assert.Equal(t, st, got)
	assert.False(t, live, "nobody works on it")
}

func TestPull_ALookIsNoOtherDownload(t *testing.T) {
	r := newPullRig(t)
	done := r.look()
	time.AfterFunc(pullPatience/5, done)
	st := r.run()
	assert.NotEmpty(t, st.ID, "it began its own and followed nobody")
	r.finishes(r.request())
}

func TestPull_CancelledBetweenTheLookAndTheLock(t *testing.T) {
	for name, cancel := range map[string]func(*pullRig, PullState){
		"the state says so": func(r *pullRig, st PullState) {
			st.State = PullCancelled
			r.save(st)
		},
		"only the request is there": func(r *pullRig, st PullState) {
			require.NoError(r.t, askCancel(r.p.Dir, st.ID))
		},
		"while this one waits for the lock": func(r *pullRig, st PullState) {
			unlock := r.held()
			go func() {
				st.State = PullCancelled
				_ = writePullFile(r.p.Dir, st)
				unlock()
			}()
		},
		"by the command": func(r *pullRig, _ PullState) {
			st, err := r.p.Cancel(context.Background())
			require.NoError(r.t, err)
			require.Equal(r.t, PullCancelled, st.State)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPullRig(t)
			old := r.save(PullState{State: PullRunning, Done: 7, Total: 100})
			r.meanwhile(func() { cancel(r, old) })
			st := r.run()
			assert.Equal(t, PullCancelled, st.State)
			assert.Equal(t, old.ID, r.result().ID)
			assert.Zero(t, r.asked.Load())
		})
	}
}

// The other process has the lock but has not written its own state yet: what
// the file says is not its result.
func TestPull_WaitsForTheStateOfTheOther(t *testing.T) {
	for name, old := range map[string]*PullState{
		"no state": nil, "an old failure": {State: PullFailed}, "an old success": {State: PullDone},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPullRig(t)
			if old != nil {
				r.save(*old)
			}
			unlock := r.held()
			defer unlock()
			unknown := PullState{Model: museTag, State: PullRunning}
			assert.Equal(t, unknown, r.run())
			assert.Equal(t, unknown, r.tick(time.Second))
			now := r.save(PullState{State: PullRunning, Done: 7, Total: 100})
			assert.Equal(t, now, r.tick(time.Second))
			now.State = PullDone
			r.save(now)
			assert.Equal(t, now, r.tick(time.Second))
			unlock()
			assert.Equal(t, now, r.result())
			assert.Zero(t, r.asked.Load())
		})
	}
	t.Run("it ends without one", func(t *testing.T) {
		r := newPullRig(t)
		old := r.save(PullState{State: PullFailed})
		unlock := r.held()
		r.run()
		unlock()
		assert.NotEqual(t, old.ID, r.tick(time.Second).ID)
		r.finishes(r.request())
	})
}

// follow is a second process beside a download of 7 bytes; unlock ends the first.
func follow(t *testing.T) (r *pullRig, st PullState, unlock func()) {
	t.Helper()
	r = newPullRig(t)
	st = r.save(PullState{State: PullRunning, Done: 7, Total: 100})
	unlock = r.held()
	t.Cleanup(unlock)
	return r, st, unlock
}

func TestPull_PolicyAtATakeover(t *testing.T) {
	r, st, unlock := follow(t)
	require.Equal(t, st, r.run())
	r.forbid()
	unlock()
	assert.Equal(t, PullFailed, r.tick(time.Second).State)
	r.failed(PullPolicy, "Local AI is turned off by your organization")
	assert.Zero(t, r.asked.Load())
}

func TestPull_AFollowerNeedsNoDiskUntilItTakesOver(t *testing.T) {
	r, st, unlock := follow(t)
	r.disk(12)
	require.Equal(t, st, r.run())
	require.Equal(t, st, r.tick(time.Second))
	unlock()
	assert.Equal(t, st.ID, r.tick(time.Second).ID)
	r.failed(PullServer, "Muse Glimmer 1.5 needs 29 GB of free space, and this Mac has 12 GB.")
	assert.Zero(t, r.asked.Load())
}

func TestPull_AnotherDownloadComesBeforeTheDisk(t *testing.T) {
	r, st, _ := follow(t)
	st.Model = qwenTag
	r.save(st)
	r.disk(12)
	_, err := r.p.Run(context.Background(), muse(t), func(PullState) { t.Error("a refusal gives no state") })
	require.EqualError(t, err, "Qwen 4 35B is already downloading")
}

// What an earlier try brought may be gone from Ollama; only its own numbers
// say how much is still to come.
func TestPull_DiskByOllamasNumbers(t *testing.T) {
	stopped := PullState{State: PullRunning, Done: 9 * gb, Total: 19 * gb}
	t.Run("the old bytes are gone", func(t *testing.T) {
		r := newPullRig(t)
		r.save(stopped)
		r.disk(20)
		r.run()
		c := r.request()
		c.line("pulling manifest", 0, 0)
		require.Equal(t, PullRunning, r.tick(time.Second).State)
		c.line("pulling a", 0, 19*gb)
		assert.Equal(t, PullFailed, r.tick(time.Second).State)
		r.failed(PullServer, "Muse Glimmer 1.5 needs 29 GB of free space, and this Mac has 20 GB.")
		<-c.gone
		assert.Equal(t, int64(9*gb), r.st.Done)
		r.run() // Continue asks Ollama again
		r.request()
	})
	t.Run("the first line does not count them yet", func(t *testing.T) {
		r := newPullRig(t)
		r.save(PullState{State: PullRunning, Done: 18 * gb, Total: 19 * gb})
		r.disk(11)
		r.run()
		c := r.request()
		c.line("pulling a", 0, 19*gb)
		c.line("pulling a", 18*gb, 19*gb)
		r.seconds(2)
		r.finishes(c)
	})
	t.Run("they are there", func(t *testing.T) {
		r := newPullRig(t)
		r.save(stopped)
		setDisk := r.disk(20)
		r.run()
		c := r.request()
		c.line("pulling a", 9*gb, 19*gb)
		r.seconds(2)
		// The bytes that come in take the space, and other apps some more.
		setDisk(5)
		c.line("pulling a", 18*gb, 19*gb)
		c.line("pulling b", 19*gb, 19*gb+5)
		r.seconds(1)
		r.finishes(c)
	})
	t.Run("the model is bigger by now", func(t *testing.T) {
		r := newPullRig(t)
		r.disk(29)
		r.run()
		c := r.request()
		c.line("pulling a", 0, 5)
		c.line("pulling a", 5, 5)
		require.Equal(t, PullRunning, r.tick(time.Second).State)
		c.line("pulling b", 5, 20*gb+5)
		r.tick(time.Second)
		r.failed(PullServer, "Muse Glimmer 1.5 needs 30 GB of free space, and this Mac has 29 GB.")
	})
	t.Run("a model that is there needs none", func(t *testing.T) {
		r := newPullRig(t)
		r.disk(1)
		r.p.Installed = func(context.Context) []string { return []string{museTag} }
		r.run()
		c := r.request()
		c.line("pulling a", 19*gb, 19*gb)
		r.seconds(1)
		r.finishes(c)
	})
}

func TestJudge_AStoppedDownloadNeedsLess(t *testing.T) {
	left := PullState{Model: museTag, State: PullRunning, Done: 9*gb + 1, Total: 19 * gb}
	for name, tc := range map[string]struct {
		change func(*PullState)
		free   int64
		needs  int
		fits   bool
	}{
		"just enough":     {func(*PullState) {}, 20*gb - 1, 20, true},
		"one byte short":  {func(*PullState) {}, 20*gb - 2, 20, false},
		"cancelled":       {func(s *PullState) { s.State = PullCancelled }, 20 * gb, 20, true},
		"done, so gone":   {func(s *PullState) { s.State = PullDone }, 20 * gb, 29, false},
		"another model's": {func(s *PullState) { s.Model = qwenTag }, 20 * gb, 29, false},
		"more than all":   {func(s *PullState) { s.Done = 99 * gb }, 10 * gb, 10, true},
	} {
		st := left
		tc.change(&st)
		muse, _ := judge(t, Machine{MemoryGB: 64, FreeBytes: tc.free, Left: st}, nil, "")
		assert.Equal(t, tc.needs, muse.NeedsFreeGB, name)
		assert.Equal(t, tc.fits, muse.FitsDisk, name)
	}
}

// The monotonic clock stands still in sleep, so no time may carry it.
func TestPullWorker_TimesHaveNoMonotonicClock(t *testing.T) {
	w := &pullWorker{Puller: Puller{Now: time.Now}}
	require.Contains(t, time.Now().String(), "m=", "it would show")
	assert.NotContains(t, w.wall().String(), "m=")
	w.look()
	assert.NotContains(t, w.last.String(), "m=")
}

func TestPull_TheStreamIsOverBeforeTheState(t *testing.T) {
	r := newPullRig(t)
	gone, release := make(chan struct{}), make(chan struct{})
	r.p.Pull = func(ctx context.Context, _ string, _ func(localserver.PullProgress)) error {
		<-ctx.Done()
		close(gone)
		<-release
		return ctx.Err()
	}
	st := r.run()
	require.NoError(t, askCancel(r.p.Dir, st.ID))
	r.ticks <- time.Time{}
	<-gone
	assert.Never(t, func() bool {
		now, _ := readPullFile(r.p.Dir)
		return now.State != PullRunning
	}, 50*time.Millisecond, time.Millisecond)
	close(release)
	assert.Equal(t, PullCancelled, r.result().State)
}

func TestPull_RepairsItsDamagedState(t *testing.T) {
	r := newPullRig(t)
	st := r.run()
	r.request() // it stays silent
	require.NoError(t, os.WriteFile(pullFile(r.p.Dir), []byte("{"), 0o600))
	r.tick(time.Second)
	saved, live, ok := ReadPull(r.p.Dir)
	assert.True(t, live && ok)
	assert.Equal(t, st, saved)
}

func TestAskCancel_IsPrivate(t *testing.T) {
	dir, id := t.TempDir(), newPullID()
	require.NoError(t, askCancel(dir, id))
	info, err := os.Stat(cancelFile(dir, id))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}
