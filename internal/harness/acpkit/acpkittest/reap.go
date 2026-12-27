package acpkittest

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ReapToolServers ends, once the test is over, the tool servers its agents
// left. file has a line "agent server" for each one started: the pid of the
// agent, which leads a process group, and of the server in that group. A
// server whose group is another one is not ours: its pid went to a later
// process.
func ReapToolServers(t testing.TB, file string) {
	t.Cleanup(func() {
		raw, err := os.ReadFile(file)
		if err != nil {
			return // none was started
		}
		for line := range strings.Lines(string(raw)) {
			var agent, server int
			if _, err := fmt.Sscan(line, &agent, &server); err != nil || agent < 2 || server < 2 {
				t.Errorf("%s: no pids in %q", file, line)
				continue
			}
			if group, err := syscall.Getpgid(server); err != nil || group != agent {
				continue
			}
			_ = syscall.Kill(server, syscall.SIGKILL)
			_ = syscall.Kill(-agent, syscall.SIGKILL) // an agent that hangs with it
			for end := time.Now().Add(10 * time.Second); !errors.Is(syscall.Kill(server, 0), syscall.ESRCH); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(end) {
					t.Errorf("the tool server %d is still there", server)
					break
				}
			}
		}
	})
}
