package opencode

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/sessionfeed"
)

// A plugin that died leaves a log that looks whole. The chat opens from it
// at once, and the read that follows looks into the export, once.
func TestOpenCodeFeedOpenIsChecked(t *testing.T) {
	full := opencodetest.Script{exportCall: {Stdout: exportOf(exportTyped("msg_1", "go"), exportSaid("msg_2", "one"), exportSaid("msg_3", "after it died"))}}
	log := []string{typed(16, "msg_1", "go"), said(17, "msg_2", "one")}
	all := []string{"owner: go", "agent: one", "agent: after it died"}

	t.Run("the rest is delivered as a replacement", func(t *testing.T) {
		g := newFeedRig(t, full)
		g.write(t, log...)
		res := g.read(t, nil)
		assert.Equal(t, []string{"owner: go", "agent: one"}, texts(res))
		assert.Empty(t, opencodetest.Calls(t, g.bin), "the open waits for no program")
		g.restart()
		res = g.read(t, cursorOf(res))
		assert.Equal(t, all, texts(res))
		assert.True(t, res.Replaced)
		for i := range 6 {
			g.restart()
			g.at = g.at.Add(rereadEvery / 2)
			res = g.read(t, cursorOf(res))
			assert.Empty(t, res.Entries)
			assert.False(t, res.Replaced)
			assert.Len(t, opencodetest.Calls(t, g.bin), 1+(i+1)/2, "a log that is behind is followed, once a minute")
		}
	})
	t.Run("a whole log is not sent again", func(t *testing.T) {
		g := newFeedRig(t, opencodetest.Script{exportCall: {Stdout: exportOf(exportTyped("msg_1", "go"), exportSaid("msg_2", "one"), exportSaid("msg_3", "more"))}})
		g.write(t, log...)
		res := g.read(t, nil)
		g.restart()
		g.add(t, said(18, "msg_3", "more"))
		res = g.read(t, cursorOf(res))
		assert.Equal(t, []string{"agent: more"}, texts(res))
		assert.False(t, res.Replaced)
		g.restart()
		assert.Empty(t, g.read(t, cursorOf(res)).Entries)
		assert.Len(t, opencodetest.Calls(t, g.bin), 1)
	})
	t.Run("a host reads whole chats", func(t *testing.T) {
		g := newFeedRig(t, full)
		g.write(t, log...)
		assert.Len(t, g.read(t, nil).Entries, 2)
		assert.Equal(t, all, texts(g.read(t, nil)))
		assert.Equal(t, all, texts(g.read(t, nil)))
		assert.Len(t, opencodetest.Calls(t, g.bin), 1)
	})
	t.Run("an earlier page of what the log lacks", func(t *testing.T) {
		g := newFeedRig(t, full)
		g.write(t, log...)
		g.c.FollowUp = true
		assert.Equal(t, all, texts(g.read(t, nil)))
	})
	t.Run("a failure is said once and tried again", func(t *testing.T) {
		g := newFeedRig(t, opencodetest.Script{exportCall: {Exit: 1}})
		g.slow(exportTimeout)
		g.write(t, log...)
		res := g.read(t, nil)
		g.restart()
		res = g.read(t, cursorOf(res))
		assert.Equal(t, []string{problem}, texts(res))
		assert.True(t, res.Partial)
		g.at = g.at.Add(rereadEvery - time.Second)
		g.restart()
		res = g.read(t, cursorOf(res))
		assert.Empty(t, res.Entries)
		assert.Len(t, opencodetest.Calls(t, g.bin), 1, "the minute runs from the export's end")
		g.at = g.at.Add(time.Second)
		env := envFor(opencodetest.FakeBinary(t, full))
		g.c.Env = &env
		res = g.read(t, cursorOf(res))
		assert.Equal(t, append(all, readable), texts(res))
		assert.True(t, res.Replaced)
	})
}

// An export whose messages lost the fields the mapper reads replaces nothing.
func TestOpenCodeFeedExportOfAnotherShape(t *testing.T) {
	const unsupported = "event: This OpenCode writes a chat format Watchtower does not know"
	renamed := func(id string) string {
		return fmt.Sprintf(`{"id":%q,"type":"assistant","time":{"created":1},"content":[{"type":"text","body":"x"}]}`, id)
	}
	for name, tc := range map[string]struct {
		out  string
		want []string
	}{
		"texts renamed":     {exportOf(exportTyped("msg_1", "go"), renamed("msg_2"), renamed("msg_3")), []string{"agent: known", unsupported}},
		"a prompt's text":   {exportOf(`{"id":"msg_1","type":"user","body":"go"}`, `{"id":"msg_2","type":"user","body":"go"}`), []string{"agent: known", unsupported}},
		"no content":        {exportOf(`{"id":"msg_1","type":"assistant","parts":[]}`), []string{"agent: known", unsupported}},
		"another type name": {exportOf(exportTyped("msg_1", "go"), `{"id":"msg_2","type":"model","content":[]}`), []string{"agent: known", unsupported}},
		"ids of another shape": {exportOf(`{"id":7,"type":"assistant","content":[]}`, exportSaid("0/1", "x")),
			[]string{"agent: known", unsupported}},
		"one odd message of three": {exportOf(exportTyped("msg_1", "go"), renamed("msg_2"), exportSaid("msg_3", "two")), []string{"owner: go", "agent: two", "agent: known", unsupported}},
	} {
		t.Run(name, func(t *testing.T) {
			g := newFeedRig(t, opencodetest.Script{exportCall: {Stdout: tc.out}})
			g.write(t, said(72, "msg_4", "known"))
			assert.Equal(t, tc.want, texts(g.read(t, nil)))
		})
	}
}

// Neither the version probe nor the login shell, nor who asked it first,
// holds a read past its caller or its bound.
func TestOpenCodeFeedNothingBeforeTheExportHolds(t *testing.T) {
	for name, block := range map[string]func(g *feedRig, wait func()){
		"the login shell": func(g *feedRig, wait func()) { g.r.login = func() []string { wait(); return nil } },
		"the CLI's search": func(g *feedRig, wait func()) {
			env := *g.c.Env
			o := env.Overrides[ID]
			o.Binary = func() (string, error) { wait(); return "", nil }
			env = envFor("")
			env.Overrides[ID] = o
			g.c.Env = &env
		},
	} {
		for _, end := range []string{"the caller leaves", "the bound"} {
			t.Run(name+", "+end, func(t *testing.T) {
				g := newFeedRig(t, nil)
				release, entered := make(chan struct{}), make(chan struct{})
				t.Cleanup(func() { close(release) })
				block(g, func() { close(entered); <-release })
				timeout := make(chan struct{})
				g.r.bound = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
					ctx, cancel := context.WithCancel(ctx)
					go func() {
						select {
						case <-timeout:
						case <-ctx.Done():
						}
						cancel()
					}()
					return ctx, cancel
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				type answer struct {
					res *sessionfeed.Result
					err error
				}
				got := make(chan answer, 1)
				go func() { res, err := g.r.read(ctx, g.c, nil); got <- answer{res, err} }()
				<-entered
				if end == "the bound" {
					close(timeout)
					a := <-got
					require.NoError(t, a.err)
					assert.Equal(t, []string{problem}, texts(a.res))
					return
				}
				cancel()
				assert.ErrorIs(t, (<-got).err, context.Canceled)
			})
		}
	}
}

func TestOpenCodeFeedLoginShellFailureIsRemembered(t *testing.T) {
	at, asked := time.Unix(1_800_000_000, 0), 0
	var answer []string
	env := loginEnvOf(func() time.Time { return at }, func() []string { asked++; return answer })
	for range 3 {
		assert.Nil(t, env())
	}
	assert.Equal(t, 1, asked)
	at, answer = at.Add(loginRetry), []string{"A=1"}
	assert.Equal(t, answer, env())
	at = at.Add(24 * time.Hour)
	assert.Equal(t, answer, env())
	assert.Equal(t, 2, asked)
}

const kidMarker = "opencode:ses_0001"

func (g *feedRig) kid(t *testing.T) (*sessionfeed.Result, error) {
	t.Helper()
	return g.r.subagent(t.Context(), g.c, kidMarker)
}

func (g *feedRig) stamp() string { return filepath.Join(filepath.Dir(filepath.Dir(g.path)), stampName) }

// An open subagent is polled by one process after another: the session's
// stamp keeps ten seconds between the end of one export and the next.
func TestOpenCodeFeedSubagentThrottle(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{childCall: {Stdout: golden(t, "L0-5-export-child.json")}})
	g.slow(4 * time.Second)
	var waits []time.Duration
	g.r.pause = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		g.at = g.at.Add(d)
		return nil
	}
	open := func() {
		t.Helper()
		g.restart()
		_, err := g.kid(t)
		require.NoError(t, err)
	}
	open()
	st, err := os.Stat(g.stamp())
	require.NoError(t, err)
	assert.Zero(t, st.Size())
	assert.True(t, st.ModTime().Equal(g.at), "the export's end counts")
	g.at = g.at.Add(4 * time.Second)
	open()
	assert.Equal(t, []time.Duration{6 * time.Second}, waits)
	require.NoError(t, os.Chtimes(g.stamp(), g.at.Add(time.Hour), g.at.Add(time.Hour)))
	open()
	assert.Len(t, waits, 1, "a stamp no running export can have is not waited for")

	target := filepath.Join(t.TempDir(), "theirs")
	require.NoError(t, os.Remove(g.stamp()))
	require.NoError(t, os.Symlink(target, g.stamp()))
	open()
	assert.NoFileExists(t, target, "a link in the stamp's place is replaced, never followed")
	assert.Len(t, opencodetest.Calls(t, g.bin), 4)

	g.r.pause = func(context.Context, time.Duration) error { return context.Canceled }
	g.restart()
	_, err = g.kid(t)
	require.Error(t, err)
	assert.Len(t, opencodetest.Calls(t, g.bin), 4)
}

// While another process exports, its reservation is waited for in steps, and
// what it wrote at its end counts; one that died holds nobody longer than an
// export can run.
func TestOpenCodeFeedSubagentReservation(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{childCall: {Stdout: golden(t, "L0-5-export-child.json")}})
	dir := filepath.Dir(g.stamp())
	other := newReader()
	other.now = g.r.now
	require.NoError(t, other.reserve(t.Context(), dir))
	var waits []time.Duration
	g.r.pause = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		g.at = g.at.Add(d)
		if len(waits) == 2 {
			other.settle(t.Context(), dir, false)
		}
		return nil
	}
	_, err := g.kid(t)
	require.NoError(t, err)
	assert.Equal(t, []time.Duration{stampPoll, stampPoll, kidEvery}, waits)

	g.restart()
	g.at = g.at.Add(kidEvery)
	require.NoError(t, other.reserve(t.Context(), dir)) // and it dies
	waited := time.Duration(0)
	g.r.pause = func(_ context.Context, d time.Duration) error { waited += d; g.at = g.at.Add(d); return nil }
	_, err = g.kid(t)
	require.NoError(t, err)
	assert.Equal(t, exportTimeout+kidEvery, waited)
}

// The lock is held to look and to write, never across an export; a link or a
// folder in its place costs the order, not the chat.
func TestOpenCodeFeedSubagentStampLock(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{childCall: {Hang: true}})
	dir := filepath.Dir(g.stamp())
	ctx, cancel := context.WithCancel(t.Context())
	got := make(chan error, 1)
	go func() { _, err := g.r.subagent(ctx, g.c, kidMarker); got <- err }()
	h := opencodetest.WaitHang(t, g.bin)
	unlock := g.r.lockStamp(t.Context(), dir)
	wait, failed := g.r.turn(g.stamp())
	unlock()
	assert.Equal(t, stampPoll, wait, "the running export has reserved the stamp")
	assert.False(t, failed)
	g.r.mu.Lock()
	k := g.r.kids[chatKey(g.c, "ses_0001")]
	g.r.mu.Unlock()
	cancel()
	assert.ErrorIs(t, <-got, context.Canceled)
	h.WaitGone()
	<-k.done // it has written its end

	require.NoError(t, os.Remove(filepath.Join(dir, stampLock)))
	require.NoError(t, os.Mkdir(filepath.Join(dir, stampLock), 0o700))
	env := envFor(opencodetest.FakeBinary(t, opencodetest.Script{childCall: {Stdout: golden(t, "L0-5-export-child.json")}}))
	g.c.Env = &env
	g.restart()
	g.at = g.at.Add(time.Hour)
	res, err := g.kid(t)
	require.NoError(t, err)
	assert.NotEmpty(t, res.Entries)
}

// An export that fails or hangs is not started again back to back, by this
// process or the next.
func TestOpenCodeFeedSubagentFails(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{childCall: {Exit: 1}})
	g.slow(exportTimeout)
	calls := func(n int) { t.Helper(); assert.Len(t, opencodetest.Calls(t, g.bin), n) }
	poll := func() {
		t.Helper()
		_, err := g.kid(t)
		assert.ErrorIs(t, err, errSubagent)
	}
	poll()
	for range 5 { // twelve seconds apart, a restart between two
		g.at = g.at.Add(rereadEvery/5 - time.Second)
		poll()
		g.restart()
		poll()
	}
	calls(1)
	g.at = g.at.Add(5 * time.Second)
	poll()
	calls(2)

	g.c.Env = nil
	_, err := g.r.subagent(t.Context(), g.c, "opencode:ses_0002")
	assert.Error(t, err)
}

// Callers of one subagent share its export; one that leaves does not end it
// for the others.
func TestOpenCodeFeedSubagentSingleFlight(t *testing.T) {
	g := newFeedRig(t, opencodetest.Script{childCall: {Stdout: golden(t, "L0-5-export-child.json")}})
	entered, release := make(chan struct{}), make(chan struct{})
	g.r.login = func() []string { close(entered); <-release; return nil }
	joined := make(chan struct{}, 8)
	g.r.onJoin = func() { joined <- struct{}{} }
	ctx, cancel := context.WithCancel(t.Context())
	first, rest := make(chan error, 1), make(chan int, 4)
	go func() { _, err := g.r.subagent(ctx, g.c, kidMarker); first <- err }()
	<-entered
	<-joined
	for range 4 {
		go func() {
			res, err := g.r.subagent(context.Background(), g.c, kidMarker)
			if assert.NoError(t, err) {
				rest <- len(res.Entries)
			} else {
				rest <- 0
			}
		}()
		<-joined
	}
	cancel()
	assert.ErrorIs(t, <-first, context.Canceled)
	close(release)
	for range 4 {
		assert.Positive(t, <-rest)
	}
	assert.Len(t, opencodetest.Calls(t, g.bin), 1)
}
