package sessionstart

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/devpack"
	"watchtower/internal/harness"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/proctest"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionhost/sessionhosttest"
)

const agyResumed = "--mode\naccept-edits\n-r\n" + agyConversation

// nextHost runs one more session host and points w at it until the test ends.
// closeHost ends the host and, as its process's end would, live's process group:
// an in-process host leaves its terminals open. The group is killed, not hung up,
// since a stub started under nohup ignores SIGHUP.
func (w *world) nextHost(name string) (closeHost func(live sessionhost.SessionInfo)) {
	w.t.Helper()
	before := w.socket
	socket := filepath.Join(filepath.Dir(before), name)
	l, err := sessionhost.Listen(socket)
	require.NoError(w.t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = sessionhost.NewServer(sessionhost.Options{}).Serve(ctx, l)
	}()
	w.socket = socket
	closed := false
	w.t.Cleanup(func() {
		if !closed {
			sessionhosttest.ReapSessions(w.t, socket)
		}
		cancel()
		<-done
		w.socket = before
	})
	return func(live sessionhost.SessionInfo) {
		w.t.Helper()
		require.Greater(w.t, live.Pid, 1)
		// Whatever fails below, the group does not outlive the test. Once it
		// was reaped its id may be another process's.
		reaped := false
		w.t.Cleanup(func() {
			if reaped {
				return
			}
			_ = syscall.Kill(-live.Pid, syscall.SIGKILL)
			proctest.WaitProcessExit(w.t, live.Pid)
		})
		cancel()
		<-done
		closed = true
		require.NoError(w.t, syscall.Kill(-live.Pid, syscall.SIGKILL))
		proctest.WaitProcessExit(w.t, live.Pid)
		reaped = true
	}
}

// forgetRun removes what the last run's stub wrote, so launched and stubFile
// see the next one.
func (w *world) forgetRun(row int64) {
	w.t.Helper()
	for _, name := range []string{"argv.", "pty."} {
		require.NoError(w.t, os.Remove(filepath.Join(w.stub, name+strconv.FormatInt(row, 10))))
	}
}

// The host closed under a live agy session, and its agent with it. Nothing
// wrote the row's end, so the conversation is still there. Over the next host
// (the same socket) the Port's first call only finds its connection lost
// (slot.done); the open after it resumes.
func TestAgyHostClosedMidSessionResumes(t *testing.T) {
	w := newWorld(t)
	closeHost := w.nextHost("h2.sock")
	p := w.agyPort()
	transcript := agyTranscript(t)
	row := w.agyRow(agyConversation, transcript)
	require.NoError(t, p.Resume(context.Background(), row))
	live := w.launched(row)

	closeHost(live)
	w.forgetRun(row)
	w.nextHost("h2.sock")
	require.Error(t, p.Resume(context.Background(), row), "the Port's connection was to the closed host")
	assert.Empty(t, w.list())
	id, path := w.conversation(row)
	assert.Equal(t, agyConversation, id)
	assert.Equal(t, transcript, path)

	require.NoError(t, p.Resume(context.Background(), row))
	assert.NotEqual(t, live.Pid, w.launched(row).Pid)
	assert.Equal(t, agyResumed, w.stubFile("argv", row))
}

// agy crashed right after its launch: the open says so with the exit code, the
// host shows the run as over, and nothing starts it again. The conversation
// stays on the row for the owner's next open.
func TestAgyCrashRightAfterLaunchIsNotRelaunched(t *testing.T) {
	w := newWorld(t)
	row := w.agyRow(agyConversation, agyTranscript(t))
	crashing := w.agyPort(func(d *Deps) { d.LaunchWatch = time.Hour }) // ends with the run
	starts := filepath.Join(w.stub, "starts")
	writeScript(t, filepath.Join(w.stub, "bin", "agy"), "echo start >> '"+starts+"'\nexit 3\n")
	err := crashing.Resume(context.Background(), row)
	require.ErrorIs(t, err, ErrResumeEnded)
	assert.Contains(t, err.Error(), "exit code 3")

	run, ok := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
	require.True(t, ok)
	assert.True(t, run.Exited)
	b, err := os.ReadFile(starts)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(b), "start"))
	id, _ := w.conversation(row)
	assert.Equal(t, agyConversation, id)

	require.NoError(t, w.agyPort().Resume(context.Background(), row)) // agyPort writes a working stub
	w.launched(row)
	assert.Equal(t, agyResumed, w.stubFile("argv", row))
}

// agy was removed between two runs: the open answers that the agent was not
// found and launches nothing. The row keeps its conversation, so the open
// after a reinstall resumes it.
func TestAgyBinaryGoneBetweenRuns(t *testing.T) {
	w := newWorld(t)
	row := w.agyRow(agyConversation, agyTranscript(t))
	gone := w.agyPort(func(d *Deps) {
		d.LaunchArgs = func(context.Context, agentkind.Kind, int64) (devpack.LaunchArgs, error) {
			return devpack.LaunchArgs{}, harness.ErrBinaryNotFound // as agy's TestAgyLaunchArgsWithoutBinary
		}
	})
	var missing *handlers.AgentNotFoundError
	require.ErrorAs(t, gone.Resume(context.Background(), row), &missing)
	assert.Equal(t, "agy", missing.Agent)
	assert.Empty(t, w.list())
	id, _ := w.conversation(row)
	assert.Equal(t, agyConversation, id)

	require.NoError(t, w.agyPort().Resume(context.Background(), row))
	w.launched(row)
	assert.Equal(t, agyResumed, w.stubFile("argv", row))
}
