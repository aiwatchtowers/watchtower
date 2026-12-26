package sessionhost

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// #3134: the earlier darwin host sockets are asked only on darwin, only
// when they differ from the primary socket, and never under the socket
// override (a test workspace or a pinned host has no legacy host).
func TestLegacySocketsOnlyOnDarwinWithoutTheOverride(t *testing.T) {
	if got := legacySocketsFor("linux", "/run/user/1/watchtower-sh-0e9113c5.sock", "/tmp"); got != nil {
		t.Fatalf("linux legacy sockets = %q, want none", got)
	}
	t.Setenv(SocketEnv, "/var/folders/x/T/pinned.sock")
	if got := LegacySockets("/var/folders/x/T/pinned.sock"); got != nil {
		t.Fatalf("legacy sockets under %s = %q, want none", SocketEnv, got)
	}
}

// launchScoped launches a long-running shell as row in scope on the host at
// path and returns its info; exit makes it exit at once instead.
func launchScoped(t *testing.T, path, scope string, row int64, exit bool) SessionInfo {
	t.Helper()
	c, err := Dial(ctxT(t), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	script := "echo ready; sleep 60"
	if exit {
		script = "exit 0"
	}
	info, err := c.Launch(ctxT(t), LaunchReq{
		Row: row, Run: "r1", Executable: "/bin/sh", Args: []string{"-c", script},
		Cwd: os.TempDir(), Cols: 80, Rows: 24, Scope: scope, Detach: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// A legacy host's live runs of the scope are listed with the socket they
// answer on; another scope's run and an exited run are not.
func TestLegacyLiveListsTheScopesLiveRuns(t *testing.T) {
	path := startServer(t, Options{})
	launchScoped(t, path, "ws-a", 5, false)
	launchScoped(t, path, "ws-b", 6, false)
	launchScoped(t, path, "ws-a", 7, true)
	waitExited(t, path, 7)
	t.Cleanup(func() { stopAll(t, path) })

	runs, err := LegacyLive(ctxT(t), []string{path}, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Info.Row != 5 || runs[0].Socket != path {
		t.Fatalf("legacy live = %+v, want row 5 on %s", runs, path)
	}
}

// No socket file: no legacy host, no live run, nothing dialled.
func TestLegacyLiveWithoutASocketFileIsNone(t *testing.T) {
	runs, err := LegacyLive(ctxT(t), []string{filepath.Join(t.TempDir(), "none.sock")}, "ws-a")
	if err != nil || len(runs) != 0 {
		t.Fatalf("legacy live without a socket = %+v, %v, want none", runs, err)
	}
}

// A stale socket file (the legacy host crashed and left it; nothing
// listens): no live run.
func TestLegacyLiveOnAStaleSocketIsNone(t *testing.T) {
	path := socketPath(t)
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = l.Close()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("the stale socket file is gone: %v", err)
	}
	runs, err := LegacyLive(ctxT(t), []string{path}, "ws-a")
	if err != nil || len(runs) != 0 {
		t.Fatalf("legacy live on a stale socket = %+v, %v, want none", runs, err)
	}
}

// hangingHost accepts connections and answers nothing.
func hangingHost(t *testing.T) string {
	t.Helper()
	path := socketPath(t)
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var conns []net.Conn
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			nc, err := l.Accept()
			if err != nil {
				return
			}
			conns = append(conns, nc)
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		<-done
		for _, nc := range conns {
			_ = nc.Close()
		}
	})
	return path
}

// A legacy host that listens but never answers may own a run: an error
// naming its socket within legacyTimeout, never "no live run" and never a
// wait without end.
func TestLegacyLiveOnAHungHostIsAnErrorWithinTheBound(t *testing.T) {
	old := legacyTimeout
	legacyTimeout = 200 * time.Millisecond
	t.Cleanup(func() { legacyTimeout = old })
	path := hangingHost(t)
	start := time.Now()
	_, err := LegacyLive(ctxT(t), []string{path}, "ws-a")
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("legacy live on a hung host = %v, want an error naming %s", err, path)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("a hung legacy host held the caller %s", took)
	}
}

// A legacy host that dies mid-handshake (accepts, then closes) cannot be
// asked: an error, not "no live run".
func TestLegacyLiveOnAHostDyingMidHandshakeIsAnError(t *testing.T) {
	path := socketPath(t)
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			nc, err := l.Accept()
			if err != nil {
				return
			}
			_, _, _ = ReadFrame(nc)
			_ = nc.Close()
		}
	}()
	t.Cleanup(func() { _ = l.Close(); <-done })
	if _, err := LegacyLive(ctxT(t), []string{path}, "ws-a"); err == nil {
		t.Fatal("a host dying mid-handshake read as no live run")
	}
}

// A legacy host that went away (its listener closed and the socket
// removed) is asked afresh by every call: none once it is gone.
func TestLegacyLiveAfterTheHostIsGoneIsNone(t *testing.T) {
	path := socketPath(t)
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- NewServer(Options{}).Serve(ctx, l) }()
	if _, err := LegacyLive(ctxT(t), []string{path}, "ws-a"); err != nil {
		t.Fatalf("a running legacy host: %v", err)
	}
	cancel()
	<-done
	runs, err := LegacyLive(ctxT(t), []string{path}, "ws-a")
	if err != nil || len(runs) != 0 {
		t.Fatalf("legacy live after the host went = %+v, %v, want none", runs, err)
	}
}

// waitExited waits (bounded) until the host at path lists row exited.
func waitExited(t *testing.T, path string, row int64) {
	t.Helper()
	c, err := Dial(ctxT(t), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		list, err := c.List(ctxT(t))
		if err != nil {
			t.Fatal(err)
		}
		for _, info := range list {
			if info.Row == row && info.Exited {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("row %d never exited", row)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// stopAll stops every live run on the host at path.
func stopAll(t *testing.T, path string) {
	t.Helper()
	c, err := Dial(context.Background(), path)
	if err != nil {
		return
	}
	defer func() { _ = c.Close() }()
	list, _ := c.List(context.Background())
	for _, info := range list {
		if !info.Exited {
			_, _ = c.Stop(context.Background(), StopReq{Row: info.Row, Run: info.Run, Launch: info.Launch})
		}
	}
}

// ScopeLiveRows (a folder remove, a bench merge) counts the primary host's
// live rows and the earlier host's; no primary socket file is no run there
// (nothing started); a hung earlier host is an error, never a lower count.
func TestScopeLiveRowsCountsBothHosts(t *testing.T) {
	primary := startServer(t, Options{})
	legacy := startServer(t, Options{})
	launchScoped(t, primary, "ws-a", 1, false)
	launchScoped(t, legacy, "ws-a", 2, false)
	launchScoped(t, legacy, "ws-b", 3, false)
	t.Cleanup(func() { stopAll(t, primary); stopAll(t, legacy) })

	rows, err := scopeLiveRows(ctxT(t), primary, []string{legacy}, "ws-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || !rows[1] || !rows[2] {
		t.Fatalf("live rows = %v, want 1 and 2", rows)
	}

	absent := filepath.Join(t.TempDir(), "absent.sock")
	rows, err = scopeLiveRows(ctxT(t), absent, []string{legacy}, "ws-a")
	if err != nil || len(rows) != 1 || !rows[2] {
		t.Fatalf("live rows without a primary host = %v, %v, want 2", rows, err)
	}
	if _, err := os.Lstat(absent); !os.IsNotExist(err) {
		t.Fatalf("a host was started at the absent primary socket: %v", err)
	}

	t.Cleanup(SetLegacyTimeoutForTest(200 * time.Millisecond))
	hung := hangingHost(t)
	if _, err := scopeLiveRows(ctxT(t), primary, []string{hung}, "ws-a"); err == nil || !strings.Contains(err.Error(), hung) {
		t.Fatalf("hung earlier host = %v, want an error naming %s", err, hung)
	}
}

// A socket another user owns is not an earlier host of ours (anyone may
// create one in /tmp): it is never asked, its "runs" never stopped.
func TestLegacyLiveOnAnotherUsersSocketIsNone(t *testing.T) {
	path := startServer(t, Options{})
	launchScoped(t, path, "ws-a", 5, false)
	t.Cleanup(func() { stopAll(t, path) })
	prev := legacyUID
	legacyUID = func() int { return os.Getuid() + 1 }
	t.Cleanup(func() { legacyUID = prev })

	runs, err := LegacyLive(ctxT(t), []string{path}, "ws-a")
	if err != nil || len(runs) != 0 {
		t.Fatalf("legacy live on another user's socket = %+v, %v; want none", runs, err)
	}
}

// A legacy path that is a dangling link or a link loop leads to no
// socket: no host, never "does not answer" (a relaunch is not blocked).
func TestLegacyLiveOnAnUnresolvableLinkIsNone(t *testing.T) {
	dir := t.TempDir()
	dangling := filepath.Join(dir, "dangling.sock")
	loop := filepath.Join(dir, "loop.sock")
	throughFile := filepath.Join(dir, "through.sock")
	if err := os.Symlink(filepath.Join(dir, "gone.sock"), dangling); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(plain, "s.sock"), throughFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	runs, err := LegacyLive(ctxT(t), []string{dangling, loop, throughFile}, "ws-a")
	if err != nil || len(runs) != 0 {
		t.Fatalf("legacy live on unresolvable links = %+v, %v; want none", runs, err)
	}
}

// Ours on both ends: their link to our socket is not our host, nor is our
// link to their socket (a uid seam cannot tell the two ends apart, so the
// rule is checked on its own).
func TestOwnedOnBothEnds(t *testing.T) {
	ours, theirs := fakeInfo{uid: 1}, fakeInfo{uid: 2}
	if !ownedOnBothEnds(ours, ours, 1) {
		t.Fatal("ours on both ends is ours")
	}
	if ownedOnBothEnds(theirs, ours, 1) {
		t.Fatal("their link to our socket is not ours")
	}
	if ownedOnBothEnds(ours, theirs, 1) {
		t.Fatal("our link to their socket is not ours")
	}
}

// A path another user owns is no host whatever it leads to, even a place
// we cannot read; our own path to a place we cannot read may still be a
// host: an error, never "no run".
func TestLegacyLiveOnAnUnreadableTarget(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root traverses a mode-0 folder")
	}
	locked := t.TempDir()
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	link := socketPath(t)
	if err := os.Symlink(filepath.Join(locked, "s.sock"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := LegacyLive(ctxT(t), []string{link}, "ws-a"); err == nil || !strings.Contains(err.Error(), link) {
		t.Fatalf("legacy live through our link to an unreadable place = %v; want an error naming the socket", err)
	}

	prev := legacyUID
	legacyUID = func() int { return os.Getuid() + 1 }
	t.Cleanup(func() { legacyUID = prev })
	if runs, err := LegacyLive(ctxT(t), []string{link}, "ws-a"); err != nil || len(runs) != 0 {
		t.Fatalf("legacy live through another user's link = %+v, %v; want none", runs, err)
	}
}

// Our own link to a live host's socket is followed: its runs are seen.
func TestLegacyLiveFollowsOurOwnLink(t *testing.T) {
	path := startServer(t, Options{})
	launchScoped(t, path, "ws-a", 5, false)
	t.Cleanup(func() { stopAll(t, path) })
	link := socketPath(t) // short: a socket path has a length limit
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	runs, err := LegacyLive(ctxT(t), []string{link}, "ws-a")
	if err != nil || len(runs) != 1 {
		t.Fatalf("legacy live through our link = %+v, %v; want the one run", runs, err)
	}
}

// Two spellings of one folder (/tmp and /private/tmp on darwin) are one
// host: the primary is never asked again as an earlier host.
func TestLegacySocketsResolveFolderSymlinks(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	primary := SocketPath(BundleID, dir)
	if got := legacySocketsFor("darwin", primary, link); len(got) != 1 || got[0] != SocketPath(BundleID, "/tmp") {
		t.Fatalf("legacy sockets = %q, want only /tmp's (the alias is the primary's folder)", got)
	}
}
