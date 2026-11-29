// Package sessionhosttest holds test-only helpers for tests that run a
// session host (internal/sessionhost) and must leave no hosted process
// behind.
package sessionhosttest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"syscall"
	"testing"

	"watchtower/internal/sessionhost"
)

// ReapSessions kills the process group of every session the host on socket
// still runs and waits until the host has reaped each one: its Exit frame,
// which the host sends only after wait(2) returned, on an attach. A host
// that never reaps its child hangs the run into go test -timeout. Nothing
// listening on socket is a no-op.
//
// The attach takes a session over from any connection bound to it (that
// connection gets the TakenOver error), so call it from cleanup.
func ReapSessions(t testing.TB, socket string) {
	t.Helper()
	c, err := sessionhost.Dial(context.Background(), socket)
	if err != nil {
		return
	}
	list, err := c.List(context.Background())
	_ = c.Close()
	if err != nil {
		return
	}
	for _, info := range list {
		if info.Pid <= 0 || info.Exited {
			continue
		}
		_ = syscall.Kill(-info.Pid, syscall.SIGKILL)
		waitReaped(t, socket, info)
	}
}

// waitReaped attaches to info's session and returns on its Exit, or once the
// host no longer has it (forgotten after its exit was recorded).
func waitReaped(t testing.TB, socket string, info sessionhost.SessionInfo) {
	t.Helper()
	nc, err := net.Dial("unix", socket)
	if err != nil {
		t.Errorf("session row %d: dial host: %v", info.Row, err)
		return
	}
	c, err := sessionhost.NewClient(context.Background(), nc) // says Hello on nc
	if err != nil {
		t.Errorf("session row %d: %v", info.Row, err)
		return
	}
	defer func() { _ = c.Close() }()
	req, err := json.Marshal(sessionhost.AttachReq{Row: info.Row, Run: info.Run})
	if err != nil {
		t.Errorf("session row %d: %v", info.Row, err)
		return
	}
	if err := sessionhost.WriteFrame(nc, sessionhost.Attach, req); err != nil {
		t.Errorf("session row %d: attach: %v", info.Row, err)
		return
	}
	for {
		ft, _, err := sessionhost.ReadFrame(nc)
		switch {
		case errors.Is(err, io.EOF):
			t.Errorf("session row %d: the host closed before the session's exit", info.Row)
			return
		case err != nil:
			t.Errorf("session row %d: %v", info.Row, err)
			return
		case ft == sessionhost.Exit, ft == sessionhost.Error: // Error: no such session any more
			return
		}
	}
}
