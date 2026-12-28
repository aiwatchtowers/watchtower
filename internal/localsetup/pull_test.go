package localsetup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/localserver"
	_ "watchtower/internal/harness/ollama" // the server localserver.Registered finds
)

const waitLimit = 10 * time.Second // for what happens at once unless something is broken

var (
	errNoNetwork = &localserver.PullError{Message: `pull model manifest: Get "https://registry.example.com/v2/": dial tcp: lookup registry.example.com: no such host`}
	errDiskFull  = &localserver.PullError{Message: "write error: no space left on device"}
	errCut       = errors.New("the connection was cut")
)

// pullCall is one request to the fake Ollama; the test plays Ollama's side.
type pullCall struct {
	rig      *pullRig
	progress func(localserver.PullProgress)
	end      chan error
	gone     <-chan struct{} // the worker cancelled it
}

// line returns once the worker has dealt with the line, at the clock's time.
func (c *pullCall) line(status string, done, total int64) {
	c.rig.t.Helper()
	c.rig.seen(func() { c.progress(localserver.PullProgress{Status: status, Done: done, Total: total}) })
}

// pullRig runs a Puller on a fake clock with fake ticks.
type pullRig struct {
	t      *testing.T
	p      Puller
	calls  chan *pullCall
	asked  atomic.Int64 // requests in all
	ticks  chan time.Time
	outs   chan PullState
	mu     sync.Mutex
	now    time.Time
	looks  int   // how often the clock was read
	policy error // what Allowed answers

	done chan struct{} // closes when Run returned
	st   PullState
	err  error
	stop context.CancelFunc
}

func newPullRig(t *testing.T) *pullRig {
	r := &pullRig{t: t, calls: make(chan *pullCall, 1000), now: time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)}
	r.p = Puller{
		Dir: t.TempDir(),
		Pull: func(ctx context.Context, model string, progress func(localserver.PullProgress)) error {
			assert.Equal(t, museTag, model)
			c := &pullCall{rig: r, progress: progress, end: make(chan error, 1), gone: ctx.Done()}
			r.asked.Add(1)
			r.calls <- c
			select {
			case err := <-c.end:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		Allowed: func() error {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.policy
		},
		Machine:   func() (Machine, error) { return Machine{MemoryGB: 64, FreeBytes: plenty}, nil },
		Installed: func(context.Context) []string { return nil },
		Now: func() time.Time {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.looks++
			return r.now
		},
	}
	return r
}

func muse(t *testing.T) Model {
	t.Helper()
	m, ok := Find(museTag)
	require.True(t, ok)
	return m
}

// run starts a download and returns once it gave its first state.
func (r *pullRig) run() PullState {
	r.t.Helper()
	m := muse(r.t)
	ctx, cancel := context.WithCancel(context.Background())
	r.stop, r.done = cancel, make(chan struct{})
	r.ticks, r.outs = make(chan time.Time), make(chan PullState, 100)
	r.p.Ticks = r.ticks
	outs, done := r.outs, r.done
	go func() {
		defer close(done)
		r.st, r.err = r.p.Run(ctx, m, func(st PullState) { outs <- st })
	}()
	r.t.Cleanup(func() {
		cancel()
		<-done
	})
	return r.out()
}

func (r *pullRig) out() PullState {
	r.t.Helper()
	select {
	case st := <-r.outs:
		return st
	case <-r.done:
		select {
		case st := <-r.outs:
			return st
		default:
		}
		r.t.Fatalf("ended without a state: %+v, %v", r.st, r.err)
	case <-time.After(waitLimit):
		r.t.Fatal("no state came")
	}
	return PullState{}
}

func (r *pullRig) request() *pullCall {
	r.t.Helper()
	select {
	case c := <-r.calls:
		return c
	case <-time.After(waitLimit):
		r.t.Fatal("Ollama was not asked")
		return nil
	}
}

// pending is a request that waits for an answer now, or nil. One the worker gave
// up meanwhile, before the test took it, is passed over: nobody reads its answer.
func (r *pullRig) pending() *pullCall {
	for {
		select {
		case c := <-r.calls:
			select {
			case <-c.gone:
			default:
				return c
			}
		default:
			return nil
		}
	}
}

// pass moves the clock without a tick, as a sleep does.
func (r *pullRig) pass(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = r.now.Add(d)
}

// tick is the next tick, d after the last one; it returns the state given out.
func (r *pullRig) tick(d time.Duration) PullState {
	r.t.Helper()
	r.pass(d)
	select {
	case r.ticks <- time.Time{}:
	case <-r.done:
		r.t.Fatalf("ended before the tick: %+v, %v", r.st, r.err)
	case <-time.After(waitLimit):
		r.t.Fatal("the worker takes no tick")
	}
	return r.out()
}

// seconds ticks once a second and wants the download to run all the time.
func (r *pullRig) seconds(n int) {
	r.t.Helper()
	for i := range n {
		require.Equal(r.t, PullRunning, r.tick(time.Second).State, "after %d s", i+1)
	}
}

// tries ticks n seconds with a new request due every so many of them, and waits
// for each: the worker sends it from a goroutine of its own, and one that starts
// late would look like a silent server on the fake clock.
func (r *pullRig) tries(n, every int, answer func(*pullCall)) {
	r.t.Helper()
	for i := 1; i <= n; i++ {
		require.Equal(r.t, PullRunning, r.tick(time.Second).State, "after %d s", i)
		if i%every == 0 {
			answer(r.request())
		}
	}
}

// seen does what the worker reacts to by reading the clock, and waits for that.
func (r *pullRig) seen(do func()) {
	r.t.Helper()
	looks := func() int {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.looks
	}
	before := looks()
	do()
	for limit := time.Now().Add(waitLimit); looks() == before; time.Sleep(20 * time.Microsecond) {
		if time.Now().After(limit) {
			r.t.Fatal("the worker did not react")
		}
	}
}

// breaks ends the request with err.
func (r *pullRig) breaks(c *pullCall, err error) {
	r.t.Helper()
	r.seen(func() { c.end <- err })
}

func (r *pullRig) result() PullState {
	r.t.Helper()
	select {
	case <-r.done:
	case <-time.After(waitLimit):
		r.t.Fatal("the download did not end")
	}
	saved, live, ok := ReadPull(r.p.Dir)
	require.True(r.t, ok)
	require.False(r.t, live)
	require.Equal(r.t, r.st, saved)
	return r.st
}

func (r *pullRig) failed(kind, text string) {
	r.t.Helper()
	st := r.result()
	require.NoError(r.t, r.err)
	assert.Equal(r.t, PullFailed, st.State)
	assert.Equal(r.t, kind, st.ErrorKind)
	assert.Equal(r.t, text, st.Error)
}

func (r *pullRig) finishes(c *pullCall) PullState {
	r.t.Helper()
	c.line("success", 100, 100)
	r.breaks(c, nil)
	st := r.result()
	require.NoError(r.t, r.err)
	require.Equal(r.t, PullDone, st.State)
	return st
}

// save writes a state as an earlier process left it.
func (r *pullRig) save(st PullState) PullState {
	r.t.Helper()
	if st.ID == "" {
		st.ID = newPullID()
	}
	if st.Model == "" {
		st.Model = museTag
	}
	require.NoError(r.t, writePullFile(r.p.Dir, st))
	return st
}

func TestPull_Done(t *testing.T) {
	r := newPullRig(t)
	first := r.run()
	assert.Regexp(t, `^[0-9a-f]{16}$`, first.ID)
	assert.Equal(t, PullState{ID: first.ID, Model: museTag, State: PullRunning}, first)
	saved, live, ok := ReadPull(r.p.Dir)
	assert.True(t, live && ok)
	assert.Equal(t, first, saved)

	c := r.request()
	c.line("pulling manifest", 0, 0)
	c.line("pulling a", 40, 100)
	assert.Equal(t, PullState{ID: first.ID, Model: museTag, State: PullRunning, Done: 40, Total: 100}, r.tick(time.Second))
	assert.Equal(t, PullState{ID: first.ID, Model: museTag, State: PullDone, Done: 100, Total: 100}, r.finishes(c))
	for _, f := range []string{pullFile(r.p.Dir), pullLock(r.p.Dir)} {
		info, err := os.Stat(f)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), f)
	}
}

func TestPull_StreamClosesThenContinues(t *testing.T) {
	r := newPullRig(t)
	first := r.run()
	c := r.request()
	c.line("pulling a", 43, 100)
	r.breaks(c, errCut)
	r.failed(PullServer, "Local server gives no valid answer")
	assert.Equal(t, int64(43), r.st.Done)

	again := r.run()
	assert.NotEqual(t, first.ID, again.ID, "a failed download was over")
	assert.Equal(t, PullState{ID: again.ID, Model: museTag, State: PullRunning, Done: 43, Total: 100}, again, "Ollama goes on from there")
	c = r.request()
	c.line("pulling manifest", 0, 0)
	assert.Equal(t, int64(43), r.tick(time.Second).Done)
	assert.Equal(t, again.ID, r.finishes(c).ID)
}

func TestPull_AStoppedOneGoesOnWithItsID(t *testing.T) {
	r := newPullRig(t)
	first := r.run()
	r.request().line("pulling a", 43, 100)
	r.tick(time.Second)
	r.stop()
	assert.Equal(t, PullRunning, r.result().State)
	require.ErrorIs(t, r.err, context.Canceled)

	again := r.run()
	assert.Equal(t, first.ID, again.ID)
	assert.Equal(t, int64(43), again.Done)
	assert.Equal(t, first.ID, r.finishes(r.request()).ID)
}

func TestPull_StallsAfterTheLimit(t *testing.T) {
	t.Run("silent", func(t *testing.T) {
		r := newPullRig(t)
		r.run()
		c := r.request()
		r.seconds(299)
		assert.Equal(t, PullFailed, r.tick(time.Second).State)
		r.failed(PullStalled, "The download isn't moving")
		<-c.gone
	})
	t.Run("the same bytes again and again", func(t *testing.T) {
		r := newPullRig(t)
		r.run()
		c := r.request()
		c.line("pulling a", 40, 100)
		for range 299 {
			require.Equal(t, PullRunning, r.tick(time.Second).State)
			c.line("pulling a", 40, 100)
		}
		r.tick(time.Second)
		r.failed(PullStalled, "The download isn't moving")
	})
	t.Run("slow is not stalled", func(t *testing.T) {
		r := newPullRig(t)
		r.run()
		c := r.request()
		for i := range int64(4) {
			c.line("pulling a", i+1, 100)
			r.seconds(299)
		}
		// Checking 100 bytes shows no new ones.
		c.line("pulling a", 100, 100)
		r.seconds(299)
		c.line("verifying sha256 digest", 100, 100)
		r.seconds(299)
		r.finishes(c)
	})
	t.Run("a start over is not stalled", func(t *testing.T) {
		r := newPullRig(t)
		r.save(PullState{State: PullRunning, Done: 90, Total: 100})
		r.run()
		c := r.request()
		for i := range int64(4) {
			c.line("pulling a", i, 100)
			r.seconds(200)
		}
		r.finishes(c)
	})
}

// On a full disk Ollama reports no error, it repeats the same bytes.
func TestPull_StallsOnAFullDisk(t *testing.T) {
	const stalled = "The download isn't moving"
	for name, tc := range map[string]struct {
		free       int64 // at the stall
		err        error // of Machine, at the stall
		noTotal    bool
		kind, text string
	}{
		"full":              {free: gb, kind: PullServer, text: "Muse Glimmer 1.5 needs 20 GB of free space, and this Mac has 1 GB."},
		"one byte short":    {free: 10*gb - 1, kind: PullServer, text: "Muse Glimmer 1.5 needs 20 GB of free space, and this Mac has 9 GB."},
		"just enough":       {free: 10 * gb, kind: PullStalled, text: stalled},
		"cannot be read":    {err: errors.New("no answer"), kind: PullStalled, text: stalled},
		"without any total": {noTotal: true, kind: PullStalled, text: stalled},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPullRig(t)
			var atStall atomic.Bool
			r.p.Machine = func() (Machine, error) {
				if atStall.Load() {
					return Machine{MemoryGB: 64, FreeBytes: tc.free}, tc.err
				}
				return Machine{MemoryGB: 64, FreeBytes: plenty}, nil
			}
			r.run()
			c := r.request()
			if !tc.noTotal {
				c.line("pulling a", 9*gb, 19*gb)
			}
			r.seconds(1) // the disk is judged by Ollama's numbers
			atStall.Store(true)
			r.seconds(298)
			assert.Equal(t, PullFailed, r.tick(time.Second).State)
			r.failed(tc.kind, tc.text)
			<-c.gone
		})
	}
}

func TestPull_Offline(t *testing.T) {
	r := newPullRig(t)
	r.run()
	r.breaks(r.request(), errNoNetwork)
	r.failed(PullOffline, errNoNetwork.Message)
}

func TestPull_OfflineMessages(t *testing.T) {
	for message, want := range map[string]bool{
		"dial tcp: lookup registry.example.com: no such host":                                true,
		"dial tcp: lookup registry.example.com: i/o timeout":                                 true,
		"dial tcp 192.0.2.1:443: connect: network is unreachable":                            true,
		"max retries exceeded: dial tcp 192.0.2.1:443: connect: no route to host":            true,
		"dial tcp: lookup registry.example.com on 192.0.2.53:53: server misbehaving":         true,
		"write error: no space left on device":                                               false,
		"pull model manifest: file does not exist":                                           false,
		"Get \"https://registry.example.com/v2/\": net/http: TLS handshake timeout":          false,
		"dial tcp 192.0.2.1:443: i/o timeout":                                                false,
		"The model you are attempting to pull requires a newer version of Ollama. Update it": false,
	} {
		assert.Equal(t, want, offline(message), message)
	}
}

func TestPull_DiskFull(t *testing.T) {
	r := newPullRig(t)
	r.run()
	r.breaks(r.request(), errDiskFull)
	r.failed(PullOther, "write error: no space left on device")
}

func TestPull_TagIsGone(t *testing.T) {
	r := newPullRig(t)
	r.run()
	r.breaks(r.request(), &localserver.PullError{Message: "pull model manifest: file does not exist"})
	r.failed(PullOther, "pull model manifest: file does not exist")
}

func TestPull_RefusesMemoryAndDisk(t *testing.T) {
	// The models of today's list need the same memory; here one needs more.
	list := models
	t.Cleanup(func() { models = list })
	models = Models()
	models[1].MinMemoryGB = 128
	qwen, ok := Find(qwenTag)
	require.True(t, ok)
	for name, tc := range map[string]struct {
		model     Model
		machine   Machine
		installed []string
		left      *PullState // by an earlier try
		want      string     // "": not refused
	}{
		"63 GB of memory":         {model: muse(t), machine: Machine{MemoryGB: 63, FreeBytes: plenty}, want: "No tested model fits this Mac"},
		"the other one would fit": {model: qwen, machine: Machine{MemoryGB: 64, FreeBytes: plenty}, want: "Needs more memory than this Mac has."},
		"28 GB free": {model: muse(t), machine: Machine{MemoryGB: 64, FreeBytes: 28 * gb},
			want: "Muse Glimmer 1.5 needs 29 GB of free space, and this Mac has 28 GB."},
		"29 GB free":          {model: muse(t), machine: Machine{MemoryGB: 64, FreeBytes: 29 * gb}},
		"28 GB and installed": {model: muse(t), machine: Machine{MemoryGB: 64, FreeBytes: 28 * gb}, installed: []string{museTag}},
		"9 GB are there already": {model: muse(t), machine: Machine{MemoryGB: 64, FreeBytes: 20 * gb},
			left: &PullState{State: PullRunning, Done: 9 * gb, Total: 19 * gb}},
		"9 GB of another model": {model: muse(t), machine: Machine{MemoryGB: 64, FreeBytes: 20 * gb},
			left: &PullState{Model: qwenTag, State: PullRunning, Done: 9 * gb, Total: 36 * gb},
			want: "Muse Glimmer 1.5 needs 29 GB of free space, and this Mac has 20 GB."},
		"was done and deleted": {model: muse(t), machine: Machine{MemoryGB: 64, FreeBytes: 20 * gb},
			left: &PullState{State: PullDone, Done: 19 * gb, Total: 19 * gb},
			want: "Muse Glimmer 1.5 needs 29 GB of free space, and this Mac has 20 GB."},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPullRig(t)
			r.p.Machine = func() (Machine, error) { return tc.machine, nil }
			r.p.Installed = func(context.Context) []string { return tc.installed }
			if tc.left != nil {
				r.save(*tc.left)
			}
			if tc.want == "" {
				r.run()
				r.request()
				return
			}
			st, err := r.p.Run(context.Background(), tc.model, func(PullState) { t.Error("a refusal gives no state") })
			require.EqualError(t, err, tc.want)
			assert.Zero(t, st)
			assert.Zero(t, r.asked.Load())
			assert.NoFileExists(t, pullLock(r.p.Dir))
		})
	}
}

func TestPull_RefusesByPolicyAndUntestedModels(t *testing.T) {
	r := newPullRig(t)
	none := func(PullState) { t.Error("a refusal gives no state") }
	_, err := r.p.Run(context.Background(), Model{Name: "Acme", Tag: "acme:1b"}, none)
	require.ErrorContains(t, err, "not a tested model")
	r.policy = errors.New("off")
	_, err = r.p.Run(context.Background(), muse(t), none)
	require.EqualError(t, err, "off")
	assert.Zero(t, r.asked.Load())
	assert.NoFileExists(t, pullFile(r.p.Dir))
}

func (r *pullRig) forbid() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.policy = errors.New("Local AI is turned off by your organization")
}

func TestPull_PolicyInTheMiddle(t *testing.T) {
	r := newPullRig(t)
	r.run()
	c := r.request()
	r.seconds(10)
	r.forbid()
	assert.Equal(t, PullFailed, r.tick(time.Second).State)
	r.failed(PullPolicy, "Local AI is turned off by your organization")
	<-c.gone
}

func TestPull_DamagedStateIsAbsent(t *testing.T) {
	for name, text := range map[string]string{
		"empty": "", "cut": `{"id":"0123`, "no id": `{"model":"m","state":"running"}`,
		"an id that is a path": `{"id":"../../config","model":"m","state":"running"}`,
		"unknown state":        `{"id":"0123456789abcdef","model":"m","state":"paused"}`,
		"no model":             `{"id":"0123456789abcdef","state":"running"}`,
		"negative":             `{"id":"0123456789abcdef","model":"m","state":"running","done":-1}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newPullRig(t)
			require.NoError(t, os.WriteFile(pullFile(r.p.Dir), []byte(text), 0o600))
			_, live, ok := ReadPull(r.p.Dir)
			assert.False(t, live || ok)
			_, err := r.p.Cancel(context.Background())
			require.ErrorContains(t, err, "no download to cancel")
			r.run()
			r.finishes(r.request())
		})
	}
}

func TestReadPull(t *testing.T) {
	r := newPullRig(t)
	_, live, ok := ReadPull(filepath.Join(r.p.Dir, "absent"))
	assert.False(t, live || ok)
	r.run()
	_, live, ok = ReadPull(r.p.Dir)
	assert.True(t, live && ok)
	r.stop()
	st := r.result()
	assert.Equal(t, PullRunning, st.State, "with no process: stopped")
}

func TestPull_OldCancelFileIsIgnored(t *testing.T) {
	r := newPullRig(t)
	r.p.Dir = filepath.Join(r.p.Dir, "a [b]*") // no pattern
	require.NoError(t, os.Mkdir(r.p.Dir, 0o700))
	old := r.save(PullState{State: PullCancelled, Done: 7, Total: 100})
	require.NoError(t, askCancel(r.p.Dir, old.ID))
	require.NoError(t, askCancel(r.p.Dir, newPullID()))
	st := r.run()
	assert.NotEqual(t, old.ID, st.ID)
	left, err := os.ReadDir(r.p.Dir)
	require.NoError(t, err)
	for _, f := range left {
		assert.False(t, strings.HasSuffix(f.Name(), ".cancel"), f.Name())
	}
	c := r.request()
	r.seconds(2)
	r.finishes(c)
}

// The process that was asked died, and so did the one that asked. Whoever
// starts the download now wants it.
func TestPull_AnUnfinishedCancelIsNoAnswerToANewStart(t *testing.T) {
	r := newPullRig(t)
	old := r.save(PullState{State: PullRunning, Done: 7, Total: 100})
	require.NoError(t, askCancel(r.p.Dir, old.ID))
	assert.NotEqual(t, old.ID, r.run().ID)
	c := r.request()
	r.seconds(2)
	r.finishes(c)
}

func TestPull_LateCancelOfAnOldID(t *testing.T) {
	r := newPullRig(t)
	old := r.save(PullState{State: PullFailed})
	r.run()
	c := r.request()
	require.NoError(t, askCancel(r.p.Dir, old.ID))
	r.seconds(2)
	r.finishes(c)
}

// The app takes this refusal for a success and knows it by its words, which it
// reads from the same fixture (LocalModelSetupTests).
func TestCancel_NoWorker(t *testing.T) {
	words, err := os.ReadFile(filepath.Join("testdata", "nothing_to_cancel.txt"))
	require.NoError(t, err)
	r := newPullRig(t)
	_, err = r.p.Cancel(context.Background())
	require.EqualError(t, err, strings.TrimSpace(string(words)))

	old := r.save(PullState{State: PullRunning, Done: 7, Total: 100})
	want := old
	want.State = PullCancelled
	for range 2 {
		st, err := r.p.Cancel(context.Background())
		require.NoError(t, err)
		assert.Equal(t, want, st)
	}
	saved, _, _ := ReadPull(r.p.Dir)
	assert.Equal(t, want, saved)
	assert.Zero(t, r.asked.Load())
}

func TestCancel_AfterDoneStaysDone(t *testing.T) {
	r := newPullRig(t)
	r.run()
	want := r.finishes(r.request())
	st, err := r.p.Cancel(context.Background())
	require.NoError(t, err)
	assert.Equal(t, want, st)
	saved, _, _ := ReadPull(r.p.Dir)
	assert.Equal(t, want, saved)
}

// Ollama has the model before the worker looks for the cancel.
func TestCancel_AskedJustBeforeDone(t *testing.T) {
	r := newPullRig(t)
	st := r.run()
	require.NoError(t, askCancel(r.p.Dir, st.ID))
	r.finishes(r.request())
}

func TestCancel_AskedJustBeforeAFailure(t *testing.T) {
	r := newPullRig(t)
	st := r.run()
	require.NoError(t, askCancel(r.p.Dir, st.ID))
	r.breaks(r.request(), errDiskFull)
	assert.Equal(t, PullCancelled, r.result().State)
}

func TestCancel_PutsAFailedOneAway(t *testing.T) {
	r := newPullRig(t)
	old := r.save(PullState{State: PullFailed, Done: 7, Total: 100, Error: "x", ErrorKind: PullOther})
	st, err := r.p.Cancel(context.Background())
	require.NoError(t, err)
	assert.Equal(t, PullState{ID: old.ID, Model: museTag, State: PullCancelled, Done: 7, Total: 100}, st)
}

func TestCancel_EndsWithItsCaller(t *testing.T) {
	r := newPullRig(t)
	r.run()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := r.p.Cancel(ctx) // no tick, so the worker does not look
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestPull_WritesAtMostOncePerSecond(t *testing.T) {
	r := newPullRig(t)
	r.run()
	c := r.request()
	saved := func() int64 {
		st, _, ok := ReadPull(r.p.Dir)
		require.True(t, ok)
		return st.Done
	}
	for i := range int64(20) {
		c.line("pulling a", 1+i, 100)
		require.Zero(t, saved())
	}
	r.tick(time.Second)
	assert.Equal(t, int64(20), saved())
	before, err := os.Stat(pullFile(r.p.Dir))
	require.NoError(t, err)
	r.seconds(3)
	after, err := os.Stat(pullFile(r.p.Dir))
	require.NoError(t, err)
	assert.True(t, os.SameFile(before, after), "nothing new, nothing written")
	r.finishes(c)
}

// A full disk must not end a download that Ollama can still finish elsewhere,
// but a final state that nobody can read is told.
func TestPull_StateCannotBeWritten(t *testing.T) {
	r := newPullRig(t)
	r.run()
	c := r.request()
	require.NoError(t, os.Chmod(r.p.Dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(r.p.Dir, 0o700) })
	c.line("pulling a", 7, 100)
	assert.Equal(t, int64(7), r.tick(time.Second).Done)
	c.line("pulling a", 8, 100)
	r.breaks(c, nil)
	<-r.done
	require.Error(t, r.err)
	assert.Equal(t, PullDone, r.st.State)
}

// slept is a download that has just slept for gap; the worker does not know yet.
func slept(t *testing.T, gap time.Duration) (*pullRig, *pullCall) {
	t.Helper()
	r := newPullRig(t)
	r.run()
	c := r.request()
	c.line("pulling a", 40, 100)
	r.seconds(1)
	r.pass(gap)
	return r, c
}

func TestPull_SleepThenGoesOn(t *testing.T) {
	const gap = 2*time.Minute + time.Second
	goesOn := func(t *testing.T, r *pullRig) {
		t.Helper()
		id := r.tick(time.Second).ID
		r.seconds(8)
		require.Equal(t, int64(1), r.asked.Load(), "not before 10 s")
		r.seconds(1)
		c := r.request()
		c.line("pulling a", 60, 100)
		assert.Equal(t, int64(60), r.tick(time.Second).Done)
		assert.Equal(t, id, r.finishes(c).ID)
		assert.Equal(t, int64(2), r.asked.Load())
	}
	t.Run("the break comes before the tick", func(t *testing.T) {
		r, c := slept(t, gap)
		r.breaks(c, errCut)
		goesOn(t, r)
	})
	t.Run("the break comes after the tick", func(t *testing.T) {
		r, c := slept(t, gap)
		require.Equal(t, PullRunning, r.tick(0).State)
		r.breaks(c, errCut)
		goesOn(t, r)
	})
	t.Run("the break comes 20 s after it", func(t *testing.T) {
		r, c := slept(t, gap)
		r.tick(0)
		r.seconds(20)
		r.breaks(c, errCut)
		goesOn(t, r)
	})
	t.Run("nothing breaks", func(t *testing.T) {
		r, c := slept(t, 8*time.Hour)
		r.tick(0)
		c.line("pulling a", 41, 100)
		r.seconds(5)
		r.finishes(c)
		assert.Equal(t, int64(1), r.asked.Load())
	})
}

func TestPull_SleepSilentStream(t *testing.T) {
	t.Run("ended and asked again", func(t *testing.T) {
		r, c := slept(t, time.Hour)
		r.tick(0)
		r.seconds(29)
		select {
		case <-c.gone:
			t.Fatal("ended too early")
		default:
		}
		r.seconds(1)
		<-c.gone
		r.seconds(10)
		r.finishes(r.request())
	})
	t.Run("a line keeps it", func(t *testing.T) {
		r, c := slept(t, time.Hour)
		r.tick(0)
		for range 4 {
			r.seconds(29)
			c.line("pulling a", 40, 100) // no progress, but not dead
		}
		r.finishes(c)
		assert.Equal(t, int64(1), r.asked.Load())
	})
	t.Run("not while Ollama checks the bytes", func(t *testing.T) {
		r, c := slept(t, time.Hour)
		c.line("pulling a", 100, 100)
		c.line("verifying sha256 digest", 100, 100)
		r.tick(0)
		r.seconds(280)
		r.finishes(c)
		assert.Equal(t, int64(1), r.asked.Load())
	})
	t.Run("a finished part is not the end", func(t *testing.T) {
		r, c := slept(t, time.Hour)
		c.line("pulling a", 100, 100)
		r.tick(0)
		r.seconds(30)
		<-c.gone
	})
}

func TestPull_SleepNoNetwork(t *testing.T) {
	for name, tc := range map[string]struct {
		err        error // of each try; nil: silence
		every      int   // seconds from one try to the next
		kind, text string
	}{
		"offline":       {errNoNetwork, 10, PullOffline, errNoNetwork.Message},
		"silent server": {nil, 40, PullStalled, "The download isn't moving"},
		"another error": {errDiskFull, 10, PullOther, errDiskFull.Message},
	} {
		t.Run(name, func(t *testing.T) {
			r, c := slept(t, 8*time.Hour)
			r.tick(0)
			answer := func(c *pullCall) {
				if tc.err != nil {
					r.breaks(c, tc.err)
				}
			}
			answer(c)
			r.tries(299, tc.every, func(c *pullCall) {
				c.line("pulling manifest", 0, 0)
				c.line("pulling a", 40, 100) // what is there already is no progress
				answer(c)
			})
			r.tick(time.Second)
			r.failed(tc.kind, tc.text)
			assert.Greater(t, r.asked.Load(), int64(5))
		})
	}
}

// A try that runs when the window ends, with nothing to show, does not turn
// "no internet" into "not moving".
func TestPull_SleepLastErrorOutlivesTheWindow(t *testing.T) {
	r, c := slept(t, time.Hour)
	r.tick(0)
	for range 19 {
		r.seconds(15)
		c.line("pulling a", 40, 100) // alive, so it is not ended
	}
	r.breaks(c, errNoNetwork)
	r.seconds(14)
	r.request()
	r.tick(time.Second)
	r.failed(PullOffline, errNoNetwork.Message)
}

func TestPull_SleepAgainInTheWindow(t *testing.T) {
	r, c := slept(t, time.Hour)
	r.tick(0)
	r.breaks(c, errNoNetwork)
	r.seconds(5)
	r.tick(time.Hour)
	r.breaks(r.request(), errNoNetwork)
	r.tries(299, 10, func(c *pullCall) { r.breaks(c, errNoNetwork) })
	r.tick(time.Second)
	r.failed(PullOffline, errNoNetwork.Message)
}

func TestPull_BreakWithoutAGap(t *testing.T) {
	for name, gap := range map[string]time.Duration{"none": 0, "exactly 2 minutes": 2 * time.Minute, "the clock went back": -time.Hour} {
		t.Run(name, func(t *testing.T) {
			r, c := slept(t, gap)
			r.breaks(c, errNoNetwork)
			r.failed(PullOffline, errNoNetwork.Message)
			assert.Equal(t, int64(1), r.asked.Load())
		})
	}
}

func TestPull_BreakAfterTheWindow(t *testing.T) {
	r, c := slept(t, time.Hour)
	r.tick(0)
	r.seconds(20)
	r.breaks(c, errCut)
	r.seconds(10)
	c = r.request()
	for i := range int64(27) {
		c.line("pulling a", 60+i, 100) // progress does not close the window, nor stretch it
		r.seconds(10)
	}
	r.breaks(c, errDiskFull)
	r.failed(PullOther, errDiskFull.Message)
	assert.Equal(t, int64(2), r.asked.Load())
}

func TestPull_CancelAndPolicyInTheWindow(t *testing.T) {
	inTheWindow := func(t *testing.T) *pullRig {
		r, c := slept(t, time.Hour)
		r.tick(0)
		r.breaks(c, errNoNetwork)
		r.seconds(3)
		return r
	}
	t.Run("cancel", func(t *testing.T) {
		r := inTheWindow(t)
		require.NoError(t, askCancel(r.p.Dir, r.tick(0).ID))
		assert.Equal(t, PullCancelled, r.tick(time.Second).State)
		assert.Equal(t, PullCancelled, r.result().State)
		assert.Equal(t, int64(1), r.asked.Load())
	})
	t.Run("policy", func(t *testing.T) {
		r := inTheWindow(t)
		r.forbid()
		for range 30 {
			if r.tick(time.Second).State != PullRunning {
				break
			}
			if c := r.pending(); c != nil {
				r.breaks(c, errNoNetwork)
			}
		}
		r.failed(PullPolicy, "Local AI is turned off by your organization")
	})
}
