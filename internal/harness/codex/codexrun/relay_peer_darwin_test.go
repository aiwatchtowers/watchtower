//go:build darwin

package codexrun

import (
	"net"
	"os"
	"os/exec"
	"testing"
)

// TestPeerPIDIsTheDialler: the pid peerPid reads is the process that dialled
// the socket, not the one that listens: a helper process dials it.
func TestPeerPIDIsTheDialler(t *testing.T) {
	path := shortDir(t) + "/p"
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), dialEnv+"="+path)
	hold, err := cmd.StdinPipe() // the helper holds the connection until it closes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hold.Close() })
	startGroup(t, cmd)
	got := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			got <- c
		}
	}()
	var c net.Conn
	select {
	case c = <-got:
	case <-deadline(t):
		t.Fatal("the helper never connected")
	}
	t.Cleanup(func() { _ = c.Close() })
	if pid := peerPid(c); pid != cmd.Process.Pid {
		t.Errorf("peerPid = %d, want the dialler's %d (this process is %d)", pid, cmd.Process.Pid, os.Getpid())
	}
}
