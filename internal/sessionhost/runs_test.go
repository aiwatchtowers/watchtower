package sessionhost

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The live runs of the current and the earlier hosts, whatever their
// workspace, each with its pid; an exited run is not one.
func TestLiveRunsListsEveryScope(t *testing.T) {
	primary := startServer(t, Options{})
	legacy := startServer(t, Options{})
	t.Cleanup(func() { stopAll(t, primary); stopAll(t, legacy) })
	want := []HostRun{
		{Pid: launchScoped(t, primary, "ws-a", 1, false).Pid, Row: 1, Scope: "ws-a"},
		{Pid: launchScoped(t, primary, "ws-b", 2, false).Pid, Row: 2, Scope: "ws-b"},
		{Pid: launchScoped(t, legacy, "ws-b", 3, false).Pid, Row: 3, Scope: "ws-b"},
	}
	launchScoped(t, primary, "ws-a", 4, true)
	waitExited(t, primary, 4)

	got, err := liveRuns(ctxT(t), primary, []string{legacy})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("live runs = %+v, want %+v", got, want)
	}
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Fatalf("live runs = %+v, want %+v among them", got, w)
		}
	}
}

// No socket file: no host and no run, and none is started.
func TestLiveRunsAbsentHostIsNoRuns(t *testing.T) {
	dir := t.TempDir()
	primary, legacy := filepath.Join(dir, "none.sock"), filepath.Join(dir, "earlier.sock")
	got, err := liveRuns(ctxT(t), primary, []string{legacy})
	if err != nil || len(got) != 0 {
		t.Fatalf("live runs without a host = %+v, %v, want none", got, err)
	}
	if _, err := os.Lstat(primary); !os.IsNotExist(err) {
		t.Fatalf("a host was started at the absent socket: %v", err)
	}
}

// A host that listens but never answers may own a run: an error naming its
// socket within the bound, for the current host and an earlier one alike.
func TestLiveRunsSilentHostFails(t *testing.T) {
	t.Cleanup(SetLegacyTimeoutForTest(200 * time.Millisecond))
	hung, absent := hangingHost(t), filepath.Join(t.TempDir(), "none.sock")
	for name, sockets := range map[string][]string{"current": {hung}, "earlier": {absent, hung}} {
		// ctxT is the longer bound: the call's own must end it first.
		_, err := liveRuns(ctxT(t), sockets[0], sockets[1:])
		if err == nil || !strings.Contains(err.Error(), hung) {
			t.Fatalf("%s host silent: %v, want an error naming %s", name, err, hung)
		}
	}
}
