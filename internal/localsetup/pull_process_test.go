package localsetup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/localserver"
	_ "watchtower/internal/harness/ollama" // the server localserver.Registered finds
)

// The test binary with pullHelperEnv set is a process that downloads the model
// it names.
const (
	pullHelperEnv = "WT_TEST_PULL_MODEL"
	pullDirEnv    = "WT_TEST_PULL_DIR"
	pullURLEnv    = "WT_TEST_PULL_URL"
)

func TestMain(m *testing.M) {
	if tag := os.Getenv(pullHelperEnv); tag != "" {
		os.Exit(pullHelper(tag))
	}
	os.Exit(m.Run())
}

func pullHelper(tag string) int {
	model, _ := Find(tag)
	p := processPuller(os.Getenv(pullDirEnv), os.Getenv(pullURLEnv))
	p.Ticks = time.Tick(5 * time.Millisecond) // a second would make 50 rounds slow
	st, err := p.Run(context.Background(), model, func(st PullState) { _ = json.NewEncoder(os.Stdout).Encode(st) })
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	if err != nil || st.State != PullDone {
		return 1
	}
	return 0
}

func processPuller(dir, url string) Puller {
	return Puller{
		Dir: dir,
		Pull: func(ctx context.Context, model string, progress func(localserver.PullProgress)) error {
			return localserver.Registered().Pull(ctx, url, model, progress)
		},
		Allowed:   func() error { return nil },
		Machine:   func() (Machine, error) { return Machine{MemoryGB: 64, FreeBytes: plenty}, nil },
		Installed: func(context.Context) []string { return nil },
	}
}

type pullProcess struct {
	t      *testing.T
	cmd    *exec.Cmd
	states chan PullState // closed at the end of its output
	last   PullState
	stderr bytes.Buffer // read it only after ended
	ended  chan struct{}
}

func startPull(t *testing.T, dir, url, tag string) *pullProcess {
	t.Helper()
	p := &pullProcess{t: t, cmd: exec.Command(os.Args[0]), states: make(chan PullState, 100_000), ended: make(chan struct{})}
	p.cmd.Env = append(os.Environ(), pullHelperEnv+"="+tag, pullDirEnv+"="+dir, pullURLEnv+"="+url, "GORACE=atexit_sleep_ms=0")
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p.cmd.Stderr = &p.stderr
	stdout, err := p.cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, p.cmd.Start())
	go func() {
		defer close(p.ended)
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			var st PullState
			if json.Unmarshal(lines.Bytes(), &st) == nil {
				p.states <- st
			}
		}
		close(p.states)
		_ = p.cmd.Wait()
	}()
	t.Cleanup(p.kill)
	return p
}

// kill ends the process group and waits for the process.
func (p *pullProcess) kill() {
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	<-p.ended
}

// until reads states until want accepts one.
func (p *pullProcess) until(want func(PullState) bool) PullState {
	p.t.Helper()
	limit := time.After(waitLimit)
	for {
		select {
		case st, ok := <-p.states:
			if !ok {
				<-p.ended
				p.t.Fatalf("ended after %+v: %s", p.last, p.stderr.String())
			}
			p.last = st
			if want(st) {
				return st
			}
		case <-limit:
			p.t.Fatalf("no such state, the last one was %+v", p.last)
		}
	}
}

func moving(st PullState) bool { return st.State == PullRunning && st.ID != "" && st.Done > 0 }

// end waits for the process and returns its last state and its exit code.
func (p *pullProcess) end() (PullState, int) {
	p.t.Helper()
	select {
	case <-p.ended:
	case <-time.After(waitLimit):
		p.t.Fatal("still running")
	}
	for st := range p.states {
		p.last = st
	}
	return p.last, p.cmd.ProcessState.ExitCode()
}

// slowOllama downloads a byte a millisecond until its client is gone. finish
// makes the next request succeed.
type slowOllama struct {
	url    string
	asked  atomic.Int64
	finish atomic.Bool
}

func newSlowOllama(t *testing.T) *slowOllama {
	t.Helper()
	o := &slowOllama{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.asked.Add(1)
		_, _ = io.ReadAll(r.Body) // else the server does not notice that the client is gone
		if o.finish.Load() {
			_, _ = io.WriteString(w, `{"status":"pulling a","digest":"a","total":1000000,"completed":1000000}`+"\n"+`{"status":"success"}`+"\n")
			return
		}
		for i := 1; ; i++ {
			fmt.Fprintf(w, `{"status":"pulling a","digest":"a","total":1000000,"completed":%d}`+"\n", i)
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(time.Millisecond):
			}
		}
	}))
	t.Cleanup(srv.Close)
	o.url = srv.URL
	return o
}

func cancelPull(t *testing.T, dir string) PullState {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
	defer cancel()
	st, err := processPuller(dir, "").Cancel(ctx)
	require.NoError(t, err)
	return st
}

func requireCancelled(t *testing.T, dir, id string) {
	t.Helper()
	st, live, ok := ReadPull(dir)
	require.True(t, ok)
	require.False(t, live, "nobody goes on")
	require.Equal(t, PullCancelled, st.State)
	require.Equal(t, id, st.ID)
}

func TestPullProcess_SecondFollowsAndTakesOver(t *testing.T) {
	dir, o := t.TempDir(), newSlowOllama(t)
	first := startPull(t, dir, o.url, museTag)
	id := first.until(moving).ID
	second := startPull(t, dir, o.url, museTag)
	assert.Equal(t, id, second.until(moving).ID)
	assert.Equal(t, int64(1), o.asked.Load(), "one download")

	o.finish.Store(true)
	first.kill()
	st, code := second.end()
	assert.Equal(t, PullState{ID: id, Model: museTag, State: PullDone, Done: 1_000_000, Total: 1_000_000}, st)
	assert.Zero(t, code)
	assert.Equal(t, int64(2), o.asked.Load())
}

func TestPullProcess_OtherModelRefused(t *testing.T) {
	dir, o := t.TempDir(), newSlowOllama(t)
	startPull(t, dir, o.url, museTag).until(moving)
	other := startPull(t, dir, o.url, qwenTag)
	st, code := other.end()
	assert.Zero(t, st)
	assert.Equal(t, 1, code)
	assert.Equal(t, "Muse Glimmer 1.5 is already downloading\n", other.stderr.String())
	assert.Equal(t, int64(1), o.asked.Load())
}

func TestPullProcess_CancelDuringProgress(t *testing.T) {
	o := newSlowOllama(t)
	for range 50 {
		dir := t.TempDir()
		p := startPull(t, dir, o.url, museTag)
		id := p.until(moving).ID
		require.Equal(t, PullCancelled, cancelPull(t, dir).State)
		st, code := p.end()
		require.Equal(t, PullCancelled, st.State)
		require.Equal(t, 1, code)
		requireCancelled(t, dir, id)
	}
}

func TestPullProcess_CancelWithAFollower(t *testing.T) {
	dir, o := t.TempDir(), newSlowOllama(t)
	first := startPull(t, dir, o.url, museTag)
	id := first.until(moving).ID
	second := startPull(t, dir, o.url, museTag)
	second.until(moving)
	assert.Equal(t, PullCancelled, cancelPull(t, dir).State)
	for _, p := range []*pullProcess{first, second} {
		st, code := p.end()
		assert.Equal(t, PullCancelled, st.State)
		assert.Equal(t, 1, code)
	}
	requireCancelled(t, dir, id)
	assert.Equal(t, int64(1), o.asked.Load())
}

// The worker is stopped (SIGSTOP) so that it cannot see the cancel before it
// is killed.
func TestPullProcess_WorkerKilledRightAfterCancel(t *testing.T) {
	for name, cancelLives := range map[string]bool{"the cancel waits": true, "only its request is left": false} {
		t.Run(name, func(t *testing.T) {
			dir, o := t.TempDir(), newSlowOllama(t)
			first := startPull(t, dir, o.url, museTag)
			id := first.until(moving).ID
			second := startPull(t, dir, o.url, museTag)
			second.until(moving)
			require.NoError(t, syscall.Kill(first.cmd.Process.Pid, syscall.SIGSTOP))

			ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
			defer cancel()
			cancelled := make(chan PullState, 1)
			if cancelLives {
				go func() {
					st, _ := processPuller(dir, "").Cancel(ctx)
					cancelled <- st
				}()
				require.Eventually(t, func() bool { return cancelAsked(dir, id) }, waitLimit, time.Millisecond)
			} else {
				require.NoError(t, askCancel(dir, id))
			}
			first.kill()
			st, _ := second.end()
			assert.Equal(t, PullCancelled, st.State)
			if cancelLives {
				assert.Equal(t, PullCancelled, (<-cancelled).State)
			}
			requireCancelled(t, dir, id)
			assert.Equal(t, int64(1), o.asked.Load())
		})
	}
}
