package agentbrowser

import (
	"os"
	"os/exec"
	"sync"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// signalRecorder stands in for kill(2) on a proc.
type signalRecorder struct {
	mu   sync.Mutex
	sent []int
}

func (r *signalRecorder) kill(pid int, _ syscall.Signal) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, pid)
	return nil
}

func (r *signalRecorder) pids() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int(nil), r.sent...)
}

func startTestProc(t *testing.T, mode string) *proc {
	t.Helper()
	cmd := exec.Command(mustExecutable())
	cmd.Env = append(os.Environ(), stubEnv+"="+mode)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p, stdin, stdout, err := startProc(cmd)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = stdout.Close()
		p.mu.Lock()
		p.signal = syscall.Kill // a test may have swapped in a recorder
		p.mu.Unlock()
		p.killGroup() // a no-op once reaped
		<-p.done
	})
	return p
}

// Once the leader is reaped its pid — the group id — may belong to anyone:
// killGroup then sends nothing.
func TestProc_NoGroupSignalAfterReap(t *testing.T) {
	p := startTestProc(t, "exit")
	<-p.done
	rec := &signalRecorder{}
	p.mu.Lock()
	p.signal = rec.kill
	p.mu.Unlock()

	p.killGroup()
	require.Empty(t, rec.pids())
}

// Before the reap, killGroup signals the group (-pid); the leader's exit
// then sweeps the group's stragglers while the zombie still holds the id,
// and only then reaps.
func TestProc_GroupSignalBeforeReap(t *testing.T) {
	p := startTestProc(t, "hold")
	rec := &signalRecorder{}
	p.mu.Lock()
	p.signal = rec.kill
	p.mu.Unlock()

	p.killGroup()
	require.Equal(t, []int{-p.pid}, rec.pids(), "the recorder sent nothing real")
	require.NoError(t, syscall.Kill(-p.pid, syscall.SIGKILL))
	<-p.done
	require.Equal(t, []int{-p.pid, -p.pid}, rec.pids(), "the straggler sweep ran before the reap")
}
