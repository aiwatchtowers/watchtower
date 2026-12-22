//go:build darwin

package codexrun

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// guardRig is one guard under test (the rig's process) watching an
// app-server stub, both started by the test, each in its own group that the
// cleanup kills and reaps.
type guardRig struct {
	*rig
	server     *peer
	serverCmd  *exec.Cmd
	serverDone chan struct{}
	guard      *peer
	end        *os.File // codex-run's end of the pipe
	ready      string   // the guard's first stdout line
}

func startGroup(t *testing.T, cmd *exec.Cmd) chan struct{} {
	t.Helper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // ESRCH once it ended
		<-done
	})
	return done
}

// newGuardRig starts an app-server stub and its guard, and waits until the
// guard has ended or said it watches. serverPid overrides the watched pid.
func newGuardRig(t *testing.T, serverPid int) *guardRig {
	t.Helper()
	g := &guardRig{rig: newRig(t)}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), ctlEnv+"="+g.listenCtl(), "GORACE=atexit_sleep_ms=0")
	g.serverCmd = exec.Command(exe, "app-server", "--listen", "unix://"+filepath.Join(g.socks, "unused"))
	g.serverCmd.Env = env
	g.serverDone = startGroup(t, g.serverCmd)
	g.server = g.peer("server")
	if serverPid == 0 {
		serverPid = g.server.PID
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	g.end = pw
	t.Cleanup(func() { _ = pw.Close() })
	readyR, readyW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = readyR.Close() })
	g.cmd = exec.Command(exe, "workbench", "codex-run", GuardArg, strconv.Itoa(serverPid))
	g.cmd.Env = env
	g.cmd.ExtraFiles = []*os.File{pr}
	g.cmd.Stdout = readyW
	g.exited = startGroup(t, g.cmd)
	_, _ = pr.Close(), readyW.Close()
	g.guard = g.peer("guard")
	g.ready, _ = bufio.NewReader(readyR).ReadString('\n') // EOF once it ended
	return g
}

// done waits for the guard's end and returns its exit code and everything
// it reported.
func (g *guardRig) done() (int, []string) {
	code := g.wait()
	var said []string
	for e := range g.guard.events {
		said = append(said, e)
	}
	return code, said
}

func kills(said []string) []string {
	var k []string
	for _, e := range said {
		if s, ok := strings.CutPrefix(e, "kill "); ok {
			k = append(k, s)
		}
	}
	return k
}

func TestGuardSecondSigtermEndsADrainingServer(t *testing.T) {
	g := newGuardRig(t, 0)
	if g.ready != "ready\n" {
		t.Fatalf("guard said %q, want ready", g.ready)
	}
	_ = g.end.Close() // codex-run is gone
	g.server.expect("signal terminated")
	// The app-server only drains: the guard must send the second one.
	g.guard.send("fire", secondTerm.String())
	g.server.expect("signal terminated")
	g.server.send("exit", "0")
	code, said := g.done()
	if code != 0 {
		t.Errorf("guard exit code = %d, want 0", code)
	}
	if got, want := kills(said), []string{"terminated", "terminated"}; !slices.Equal(got, want) {
		t.Errorf("guard sent %q, want %q and no SIGKILL to an ended server", got, want)
	}
	<-g.serverDone
}

func TestGuardKillsAServerThatIgnoresSigterm(t *testing.T) {
	g := newGuardRig(t, 0)
	_ = g.end.Close()
	g.server.expect("signal terminated")
	g.guard.send("fire", secondTerm.String())
	g.server.expect("signal terminated")
	g.guard.send("fire", stopGrace.String())
	code, said := g.done()
	if code != 0 {
		t.Errorf("guard exit code = %d, want 0", code)
	}
	if got, want := kills(said), []string{"terminated", "terminated", "killed"}; !slices.Equal(got, want) {
		t.Errorf("guard sent %q, want %q", got, want)
	}
	<-g.serverDone
	if ws, ok := g.serverCmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Errorf("app-server ended with %v, want SIGKILL", g.serverCmd.ProcessState)
	}
}

func TestGuardNeverSignalsAnExitedServer(t *testing.T) {
	t.Run("the pipe ends after the guard did", func(t *testing.T) {
		g := newGuardRig(t, 0)
		g.server.send("exit", "0")
		<-g.serverDone
		code, said := g.done()
		_ = g.end.Close()
		if code != 0 || len(kills(said)) > 0 {
			t.Errorf("guard: exit code %d, sent %q; want 0 and nothing", code, kills(said))
		}
	})
	t.Run("the pipe ends just after the server", func(t *testing.T) {
		g := newGuardRig(t, 0)
		g.server.send("exit", "0")
		<-g.serverDone // reaped: its pid is free for another process
		_ = g.end.Close()
		code, said := g.done()
		if code != 0 || len(kills(said)) > 0 {
			t.Errorf("guard: exit code %d, sent %q; want 0 and nothing", code, kills(said))
		}
	})
	t.Run("the server is gone before the guard starts", func(t *testing.T) {
		gone := exec.Command("/usr/bin/true")
		if err := gone.Run(); err != nil {
			t.Fatal(err)
		}
		g := newGuardRig(t, gone.Process.Pid)
		code, said := g.done()
		if g.ready != "" || code != 0 || len(kills(said)) > 0 {
			t.Errorf("guard: said %q, exit code %d, sent %q; want no ready, 0 and nothing", g.ready, code, kills(said))
		}
	})
}

func TestGuardIgnoresHangup(t *testing.T) {
	g := newGuardRig(t, 0)
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT} {
		if err := g.cmd.Process.Signal(sig); err != nil {
			t.Fatalf("%v: %v", sig, err)
		}
	}
	// Still watching: the pipe's end makes it act. A guard the signals
	// ended would fail the expect below, which watches its exit.
	_ = g.end.Close()
	g.server.expect("signal terminated")
	g.server.send("exit", "0")
	code, said := g.done()
	if code != 0 {
		t.Errorf("guard exit code = %d, want 0", code)
	}
	if got := kills(said); !slices.Equal(got, []string{"terminated"}) {
		t.Errorf("guard sent %q, want one SIGTERM", got)
	}
}

func TestCodexRunWithoutGuardRunsPlainCodex(t *testing.T) {
	for name, exe := range map[string]string{
		"it cannot start":     filepath.Join(t.TempDir(), "missing"),
		"it never says ready": "/usr/bin/false",
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.env = []string{guardEnv + "=" + exe}
			r.start(nil, launchArgs...)
			server := r.peer("server")
			server.do("listen", filepath.Join(r.daemon, "sock"))
			r.run.send("fire", readyPoll.String())
			server.expect("signal terminated")
			server.send("exit", "0")
			r.endsPlain(server, launchArgs)
			if out := r.stderr(); !strings.Contains(out, "without its app-server (its guard did not start") {
				t.Errorf("stderr = %q, want the guard as the reason", out)
			}
		})
	}
}

func TestCodexRunStopSendsTwoSigterms(t *testing.T) {
	r := newRig(t)
	server, screen, _ := r.up(nil, launchArgs...)
	if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	server.expect("signal terminated")
	screen.expect("signal terminated")
	screen.send("exit", "0")
	r.run.send("fire", secondTerm.String())
	server.expect("signal terminated")
	server.send("exit", "0")
	// stopGrace never passed: all three were reaped without SIGKILL.
	if code := r.wait(); code != 0 {
		t.Errorf("exit code = %d, want the screen's 0", code)
	}
	r.noTrace(server, screen)
	var said []string
	for e := range r.guard.events {
		said = append(said, e)
	}
	if k := kills(said); len(k) > 0 {
		t.Errorf("the guard sent %q on a stop codex-run made itself", k)
	}
}
