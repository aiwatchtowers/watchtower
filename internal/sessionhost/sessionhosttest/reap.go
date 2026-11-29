package sessionhosttest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"syscall"
	"testing"

	"watchtower/internal/sessionhost"
)

// noSession starts the Error a host answers an attach to a run it no longer
// has (forgotten, which it allows only once the exit was recorded).
const noSession = "attach: no session "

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
		t.Errorf("reap sessions: %v", err)
		return
	}
	// Every group is killed before the first wait, so a session the host
	// never reaps cannot keep the later ones alive past the run.
	live := list[:0]
	for _, info := range list {
		if info.Pid <= 0 || info.Exited {
			continue
		}
		_ = syscall.Kill(-info.Pid, syscall.SIGKILL)
		live = append(live, info)
	}
	for _, info := range live {
		waitReaped(t, socket, info)
	}
}

// waitReaped attaches to info's session and returns on its Exit, or once the
// host no longer has it.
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
		ft, p, err := sessionhost.ReadFrame(nc)
		switch {
		case errors.Is(err, io.EOF):
			t.Errorf("session row %d: the host closed before the session's exit", info.Row)
			return
		case err != nil:
			t.Errorf("session row %d: %v", info.Row, err)
			return
		case ft == sessionhost.Exit:
			return
		case ft == sessionhost.Error:
			var m sessionhost.ErrorMsg
			_ = json.Unmarshal(p, &m) // a malformed Error fails below
			if !strings.HasPrefix(m.Message, noSession) {
				t.Errorf("session row %d: attach: %s", info.Row, m.Message)
			}
			return
		}
	}
}
