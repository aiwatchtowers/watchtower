package localonly

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/ollama"
)

// recorder collects strings from several goroutines.
type recorder struct {
	mu   sync.Mutex
	list []string
}

func (s *recorder) add(v string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = append(s.list, v)
}

func (s *recorder) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.list...)
}

func TestLock_WaitingButtonRunsBeforeTheNextBackgroundCall(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	g := r.wrap()
	synctest.Test(t, func(t *testing.T) {
		var order recorder
		r.local.on = func(ctx context.Context, _ int, _ string) (string, error) {
			name, _ := ctx.Value(callName{}).(string)
			order.add(name)
			time.Sleep(time.Minute)
			return localReply, nil
		}
		var wg sync.WaitGroup
		start := func(name string, ctx context.Context) {
			wg.Go(func() {
				_, err := call(context.WithValue(ctx, callName{}, name), g)
				assert.NoError(t, err, name)
			})
			time.Sleep(time.Second)
		}
		start("running", background("digest.channel"))
		for i := range 3 {
			start(fmt.Sprintf("background %d", i), background("digest.channel"))
		}
		start("button", button("inbox.style_sample"))
		wg.Wait()
		require.Len(t, order.all(), 5)
		assert.Equal(t, []string{"running", "button"}, order.all()[:2])
	})
}

// coldModel makes the first load take d; the loads after it find the model
// loaded.
func (r *rig) coldModel(d time.Duration) {
	var loads atomic.Int64
	r.d.CheckLocal = func(context.Context, string, string) (ollama.State, error) {
		if loads.Add(1) == 1 {
			time.Sleep(d)
		}
		return r.state, nil
	}
}

// A button counts from the moment it is pressed, also while its model loads.
func TestLock_ButtonGoesBeforeALaterBackgroundCallOnAColdModel(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.coldModel(2 * time.Minute)
	g := r.wrap()
	synctest.Test(t, func(t *testing.T) {
		var order recorder
		r.local.on = func(ctx context.Context, _ int, _ string) (string, error) {
			tag, _ := digest.SourceFromContext(ctx)
			order.add(tag)
			return localReply, nil
		}
		var wg sync.WaitGroup
		for _, ctx := range []context.Context{button("inbox.style_sample"), background("digest.channel")} {
			wg.Go(func() {
				_, err := call(ctx, g)
				assert.NoError(t, err)
			})
			time.Sleep(time.Second)
		}
		wg.Wait()
		assert.Equal(t, []string{"inbox.style_sample", "digest.channel"}, order.all())
	})
}

func TestLock_LoadingIsNotPartOfAButtonsTenMinutes(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.coldModel(4 * time.Minute)
	g := r.wrap()
	synctest.Test(t, func(t *testing.T) {
		unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
		require.NoError(t, err)
		time.AfterFunc(13*time.Minute, unlock)
		_, err = call(button("inbox.style_sample"), g)
		assert.NoError(t, err, "it waited nine minutes for the running call")
	})
}

type callName struct{}

func TestLock_ButtonGivesUpAfterTenMinutes(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	g := r.wrap()
	synctest.Test(t, func(t *testing.T) {
		unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
		require.NoError(t, err)
		start := time.Now()
		_, err = call(button("inbox.style_sample"), g)
		requireWaiting(t, r, err, Busy)
		assert.Equal(t, ownerWait, time.Since(start))
		assert.Empty(t, r.local.tags())
		unlock()

		held, err := fsutil.ProbeLockFile(r.lockPath(ownerLockFile))
		require.NoError(t, err)
		assert.False(t, held, "a button that gave up no longer holds back background work")
	})
}

func TestLock_TenMinutesStartWhenTheLockIsTaken(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	g := r.wrap()
	synctest.Test(t, func(t *testing.T) {
		r.local.on = slow(callLimit - time.Minute)
		unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
		require.NoError(t, err)
		time.AfterFunc(20*time.Minute, unlock)
		_, err = call(background("digest.channel"), g)
		assert.NoError(t, err, "background work waits longer than ten minutes, and the wait does not count")
	})
}

func TestLock_WithoutQueueABusyModelIsNotWaitedFor(t *testing.T) {
	r := newRig(t, config.LocalOnlyMeetings)
	g := r.wrap()
	synctest.Test(t, func(t *testing.T) {
		ctx := WithoutQueue(button("meeting.recap"))
		unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
		require.NoError(t, err)
		start := time.Now()
		_, err = call(ctx, g)
		requireWaiting(t, r, err, Busy)
		assert.Zero(t, time.Since(start))
		assert.Empty(t, r.checks.all(), "a busy server would answer the check late too")
		assert.Empty(t, r.local.tags())
		unlock()

		// Taken between the first look and the call.
		r.d.CheckLocal = func(context.Context, string, string) (ollama.State, error) {
			unlock, err = fsutil.LockFile(context.Background(), r.lockPath(lockFile))
			return r.state, err
		}
		_, err = call(ctx, r.wrap())
		requireWaiting(t, r, err, Busy)
		assert.Zero(t, time.Since(start))
		unlock()

		_, err = call(ctx, g)
		assert.NoError(t, err)
	})
}

// Between two calls the model is free for a moment, and a waiting button
// takes it.
func TestLock_WithoutQueueBackgroundWorkLetsAButtonGoFirst(t *testing.T) {
	r := newRig(t, config.LocalOnlyMeetings)
	g := r.wrap()
	synctest.Test(t, func(t *testing.T) {
		unlock, err := fsutil.LockFile(context.Background(), r.lockPath(ownerLockFile))
		require.NoError(t, err)
		start := time.Now()
		_, err = call(WithoutQueue(background("meeting.recap")), g)
		requireWaiting(t, r, err, Busy)
		assert.Zero(t, time.Since(start))
		assert.Empty(t, r.local.tags())
		unlock()

		_, err = call(WithoutQueue(background("meeting.recap")), g)
		assert.NoError(t, err, "the refused call left the model free")
	})
}

func TestLock_CancelEndsTheWait(t *testing.T) {
	for name, tagged := range map[string]context.Context{
		"background": background("digest.channel"), "button": button("digest.channel"),
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, config.LocalOnlySlack)
			g := r.wrap()
			synctest.Test(t, func(t *testing.T) {
				unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
				require.NoError(t, err)
				defer unlock()
				ctx, cancel := context.WithCancel(tagged)
				time.AfterFunc(time.Minute, cancel)
				_, err = call(ctx, g)
				assert.ErrorIs(t, err, context.Canceled)
				assert.False(t, digest.ProviderDeferred(err))
			})
		})
	}
}

// The model is the Mac's, so a call of one workspace holds up the other's.
func TestLock_IsSharedByAllWorkspaces(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	second := *r.cfg
	second.ActiveWorkspace = "second"
	require.NoError(t, os.MkdirAll(second.WorkspaceDir(), 0o700))
	calls := 0
	r.local.on = func(context.Context, int, string) (string, error) {
		calls++
		_, err := call(WithoutQueue(background("digest.channel")), Wrap(&second, r.cloud, r.d))
		requireWaiting(t, r, err, Busy)
		return localReply, nil
	}
	_, err := call(background("digest.channel"), r.wrap())
	require.NoError(t, err)
	assert.Equal(t, 1, calls)
	for _, dir := range []string{r.cfg.WorkspaceDir(), second.WorkspaceDir()} {
		files, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Empty(t, files, "no workspace has a lock of its own")
	}
}

func TestLock_SwitchOffTouchesNoLock(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.setting.LocalOnly.Enabled = false
	_, err := call(background("digest.channel"), r.wrap())
	require.NoError(t, err)
	assert.NoFileExists(t, r.lockPath(lockFile))
	assert.NoFileExists(t, r.lockPath(ownerLockFile))
}

// helperEnv makes the test binary run one local call and stop inside it.
const helperEnv = "LOCALONLY_TEST_HELPER_HOME"

func TestLock_HelperProcess(t *testing.T) {
	home := os.Getenv(helperEnv)
	if home == "" {
		t.Skip("runs only as the child of TestLock_TwoProcessesNeverOverlap")
	}
	r := newRig(t, config.LocalOnlySlack)
	t.Setenv("HOME", home)
	r.local.on = func(context.Context, int, string) (string, error) {
		fmt.Println("inside")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n') // until the parent says go on, or dies
		return localReply, nil
	}
	_, err := call(background("digest.channel"), r.wrap())
	require.NoError(t, err)
}

func TestLock_TwoProcessesNeverOverlap(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	child := exec.Command(os.Args[0], "-test.run=^TestLock_HelperProcess$", "-test.v")
	child.Env = append(os.Environ(), helperEnv+"="+os.Getenv("HOME"))
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := child.StdinPipe()
	require.NoError(t, err)
	stdout, err := child.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, child.Start())
	reaped := false
	t.Cleanup(func() {
		if !reaped {
			_ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
			_ = child.Wait()
		}
	})
	lines := bufio.NewScanner(stdout)
	inside := false
	for !inside && lines.Scan() {
		inside = lines.Text() == "inside"
	}
	require.True(t, inside, "the child is in the middle of its call")

	var released atomic.Bool
	r.local.on = func(context.Context, int, string) (string, error) {
		assert.True(t, released.Load(), "this process called the model while the other one did")
		return localReply, nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := call(button("inbox.style_sample"), r.wrap())
		done <- err
	}()
	// The button holds the owner lock once it waits for the call lock.
	require.Eventually(t, func() bool {
		held, err := fsutil.ProbeLockFile(r.lockPath(ownerLockFile))
		return err == nil && held
	}, 10*time.Second, 5*time.Millisecond)

	released.Store(true)
	_, err = stdin.Write([]byte("\n"))
	require.NoError(t, err)
	require.NoError(t, <-done)
	for lines.Scan() { // drain, so that Wait can reap the child
	}
	require.NoError(t, child.Wait())
	reaped = true
}
