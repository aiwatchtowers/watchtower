// Package sessionhosttest runs a session host inside a test process and
// reaps what a host runs. Only tests import it
// (TestSessionhosttestIsImportedOnlyByTests).
package sessionhosttest

import (
	"context"
	"testing"

	"watchtower/internal/sessionhost"
)

// ringSize is the `session-host` command's per-session ring (cmd).
const ringSize = 2 << 20

// ServeInProcess serves a host on socket for the whole test. It never exits
// idle (IdleExit 0). t.Cleanup kills every hosted session's process group,
// waits for the host to reap them (ReapSessions), then stops Serve. A host
// that does not stop hangs the run into go test -timeout.
func ServeInProcess(t testing.TB, socket string) {
	t.Helper()
	l, err := sessionhost.Listen(socket)
	if err != nil {
		t.Fatalf("session host listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- sessionhost.NewServer(sessionhost.Options{IdleExit: 0, RingSize: ringSize}).Serve(ctx, l)
	}()
	t.Cleanup(func() {
		ReapSessions(t, socket)
		cancel()
		<-done
	})
}
