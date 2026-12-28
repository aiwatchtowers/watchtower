package localonly

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/fsutil"
)

// sendHelperEnv makes the test binary send one call and stop inside it.
const sendHelperEnv = "LOCALONLY_TEST_SEND_HOME"

// sentListFile stands in for the database: one line for each entry.
const sentListFile = "sent.list"

func (r *sendRig) listInFile(home string) {
	r.d.RecordSent = func(_ context.Context, e SentEntry) error {
		f, err := os.OpenFile(filepath.Join(home, sentListFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(f, e.Tag)
		return errors.Join(err, f.Close())
	}
}

func sentList(t *testing.T, home string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, sentListFile))
	require.NoError(t, err)
	return strings.Fields(string(b))
}

func TestSendProcess_Helper(t *testing.T) {
	home := os.Getenv(sendHelperEnv)
	if home == "" {
		t.Skip("runs only as the child of the other TestSendProcess tests")
	}
	r := newSendRig(t)
	t.Setenv("HOME", home)
	r.listInFile(home)
	r.answer = func(context.Context) (string, error) {
		fmt.Println("inside")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n') // until the parent says go on, or dies
		return "cloud", nil
	}
	_, err := call(background("digest.channel"), r.wrap())
	require.NoError(t, err)
}

// sendInAChild starts a process that sends one call and returns once the
// provider has its text. The process ends when stdin gets a line; wait reaps it.
func sendInAChild(t *testing.T) (child *exec.Cmd, stdin io.Writer, wait func() error) {
	t.Helper()
	child = exec.Command(os.Args[0], "-test.run=^TestSendProcess_Helper$", "-test.v")
	child.Env = append(os.Environ(), sendHelperEnv+"="+os.Getenv("HOME"))
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := child.StdinPipe()
	require.NoError(t, err)
	stdout, err := child.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, child.Start())
	lines := bufio.NewScanner(stdout)
	reaped := false
	wait = func() error {
		for lines.Scan() { // drain, so that Wait can reap the child
		}
		reaped = true
		return child.Wait()
	}
	t.Cleanup(func() {
		if !reaped {
			_ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
			_ = child.Wait()
		}
	})
	for lines.Scan() {
		if lines.Text() == "inside" {
			return child, in, wait
		}
	}
	require.Fail(t, "the child never sent its call")
	return nil, nil, nil
}

func TestSendProcess_OneAtATime(t *testing.T) {
	r := newSendRig(t)
	home := os.Getenv("HOME")
	r.listInFile(home)
	_, stdin, wait := sendInAChild(t)

	var released atomic.Bool
	r.answer = func(context.Context) (string, error) {
		assert.True(t, released.Load(), "this process sent ticked data while the other one did")
		return "cloud", nil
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
	assert.Equal(t, []string{"digest.channel"}, sentList(t, home))

	released.Store(true)
	_, err := stdin.Write([]byte("\n"))
	require.NoError(t, err)
	require.NoError(t, <-done)
	require.NoError(t, wait())
	assert.Equal(t, []string{"digest.channel", "inbox.style_sample"}, sentList(t, home))
}

// The entry of a call that a crash cut short stays, and the repeat adds its own.
func TestSendProcess_KilledAfterTheEntry(t *testing.T) {
	r := newSendRig(t)
	home := os.Getenv("HOME")
	r.listInFile(home)
	child, _, wait := sendInAChild(t)
	require.NoError(t, syscall.Kill(-child.Process.Pid, syscall.SIGKILL))
	require.Error(t, wait())
	assert.Equal(t, []string{"digest.channel"}, sentList(t, home))

	_, err := call(background("digest.channel"), r.wrap())
	require.NoError(t, err, "the lock went with the process")
	assert.Equal(t, []string{"digest.channel", "digest.channel"}, sentList(t, home))
}
