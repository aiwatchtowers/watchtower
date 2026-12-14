package agentbrowser

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
)

// proc is one started child process, the leader of its own process group.
// Its exit is watched without reaping, so a signal to the group is sent
// only while the leader's pid (the group id) is still reserved — never
// after the reap, when the id could belong to an unrelated process.
type proc struct {
	cmd    *exec.Cmd
	pid    int
	exited chan struct{} // closed once the leader exited (still a zombie)
	done   chan struct{} // closed once it is reaped

	mu        sync.Mutex // orders killGroup against the reap
	reaped    bool
	unwatched bool                                    // the exit watch failed: the reap is blind
	signal    func(pid int, sig syscall.Signal) error // kill(2); tests record instead
}

// startProc starts cmd (Setpgid already set) with fresh pipes on its stdin
// and stdout and returns their parent ends. The leader's exit kills what is
// left of its group, then reaps it.
func startProc(cmd *exec.Cmd) (p *proc, stdin io.WriteCloser, stdout io.ReadCloser, err error) {
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("stdin pipe: %w", err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = inR.Close()
		_ = inW.Close()
		return nil, nil, nil, fmt.Errorf("stdout pipe: %w", err)
	}
	cmd.Stdin, cmd.Stdout = inR, outW
	err = cmd.Start()
	_ = inR.Close() // the child holds its own copies now
	_ = outW.Close()
	if err != nil {
		_ = inW.Close()
		_ = outR.Close()
		return nil, nil, nil, fmt.Errorf("starting %s: %w", cmd.Path, err)
	}
	p = &proc{cmd: cmd, pid: cmd.Process.Pid, exited: make(chan struct{}), done: make(chan struct{}), signal: syscall.Kill}
	go p.watch()
	return p, inW, outR, nil
}

// watch waits for the leader's exit, kills the rest of its group while the
// zombie still reserves the group id, then reaps it.
func (p *proc) watch() {
	if err := waitExit(p.pid); err != nil {
		// No exit watch (out of descriptors): reap blind. The group can
		// no longer be signalled safely, so killGroup falls back to the
		// leader alone, through os.Process.
		p.mu.Lock()
		p.unwatched = true
		p.mu.Unlock()
		_ = p.cmd.Wait()
		close(p.exited)
		p.mu.Lock()
		p.reaped = true
		p.mu.Unlock()
		close(p.done)
		return
	}
	close(p.exited)
	p.mu.Lock()
	_ = p.signal(-p.pid, syscall.SIGKILL) // the group's stragglers; ESRCH when none
	_ = p.cmd.Wait()                      // how it exited is not the caller's concern
	p.reaped = true
	p.mu.Unlock()
	close(p.done)
}

// killGroup SIGKILLs the whole group unless the leader is already reaped.
func (p *proc) killGroup() {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.reaped:
	case p.unwatched:
		_ = p.cmd.Process.Kill()
	default:
		_ = p.signal(-p.pid, syscall.SIGKILL)
	}
}
