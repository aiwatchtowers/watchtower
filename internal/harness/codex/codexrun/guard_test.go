//go:build darwin

package codexrun

import (
	"bufio"
	"encoding/json"
	"fmt"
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
	// EOF once it ended; a guard that stalls stops at the rig's deadline.
	said := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(readyR).ReadString('\n')
		said <- line
	}()
	select {
	case g.ready = <-said:
	case <-g.limit:
		t.Fatal("the guard said nothing at the test's deadline")
	}
	return g
}

// done waits for the guard's end and returns its exit code and everything
// it reported.
func (g *guardRig) done() (int, []string) {
	code := g.wait()
	return code, g.guard.rest()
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
	<-g.serverDone
	// A guard that missed the exit would now send SIGKILL, not hang.
	g.guard.trySend("fire", stopGrace.String())
	code, said := g.done()
	if code != 0 {
		t.Errorf("guard exit code = %d, want 0", code)
	}
	if got, want := kills(said), []string{"terminated", "terminated"}; !slices.Equal(got, want) {
		t.Errorf("guard sent %q, want %q and no SIGKILL to an ended server", got, want)
	}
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
	for name, env := range map[string]string{
		"it cannot start":         guardEnv + "=" + filepath.Join(t.TempDir(), "missing"),
		"it ends without a word":  guardEnv + "=/usr/bin/false",
		"it is not ready in time": muteEnv + "=1",
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.env = []string{env}
			r.start(nil, launchArgs...)
			var mute *peer
			if strings.HasPrefix(env, muteEnv) {
				mute = r.peer("guard")
				r.run.send("fire", guardLimit.String())
			}
			// The stop may come before the app-server said hello or set its
			// signals up: it ends by SIGTERM or by the SIGKILL at stopGrace.
			r.run.send("fire", stopGrace.String())
			r.endsPlain(nil, launchArgs)
			if out := r.stderr(); !strings.Contains(out, "without its app-server (its guard") {
				t.Errorf("stderr = %q, want the guard as the reason", out)
			}
			left := []*peer{mute, r.queued("server")}
			for _, p := range left {
				if p != nil {
					r.noTrace(p)
				}
			}
		})
	}
}

// Codex-run is killed and nothing else: the guard alone ends the app-server,
// so its pipe's only write end was codex-run's and it watched the right pid.
func TestCodexRunKilledGuardEndsTheServer(t *testing.T) {
	for _, opened := range []bool{true, false} {
		name := "after the socket opened"
		if !opened {
			name = "before the socket opens"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			var server *peer
			if opened {
				server, _, _ = r.up(nil, launchArgs...)
			} else {
				r.start(nil, launchArgs...)
				server = r.spawned()
			}
			if err := syscall.Kill(r.cmd.Process.Pid, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			server.await("signal terminated")
			r.guard.send("fire", secondTerm.String())
			server.await("signal terminated")
			server.send("exit", "0")
			if got, want := kills(r.guard.rest()), []string{"terminated", "terminated"}; !slices.Equal(got, want) {
				t.Errorf("guard sent %q, want %q", got, want)
			}
			server.rest() // it ended
		})
	}
}

// npm's shim on an old Node passes on only the first signal: the guard's
// second SIGTERM and its SIGKILL reach the app-server behind it.
func TestCodexRunKilledGuardReachesTheServerBehindAShim(t *testing.T) {
	r := newRig(t)
	r.env = []string{shimEnv + "=1"}
	server, _, _ := r.up(nil, launchArgs...)
	if err := syscall.Kill(r.cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	server.await("signal terminated") // passed on by the shim
	r.guard.send("fire", secondTerm.String())
	server.await("signal terminated") // the guard's own
	r.guard.send("fire", stopGrace.String())
	if said := server.rest(); len(said) > 0 {
		t.Errorf("app-server said %q after its second SIGTERM, want its end", said)
	}
	got := kills(r.guard.rest())
	want := []string{"terminated", "terminated native", "terminated", "killed native"}
	// The shim may end with its child before the guard's last kill.
	if !slices.Equal(got, want) && !slices.Equal(got, append(want, "killed")) {
		t.Errorf("guard sent %q, want %q, then maybe killed", got, want)
	}
}

// A stop that comes just as the socket answers: codex-run names the
// app-server behind the shim to its guard before it acts, so once only
// codex-run is killed the guard still reaches that app-server.
func TestCodexRunStopAtTheFirstAnswerLeavesTheNativeToTheGuard(t *testing.T) {
	r := newRig(t)
	r.env = []string{shimEnv + "=1", probeEnv + "=1"}
	r.start(nil, launchArgs...)
	server := r.spawned()
	server.do("listen", filepath.Join(r.daemon, "sock"))
	r.run.send("fire", readyPoll.String())
	r.run.await("probed")
	if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	server.await("signal terminated") // passed on by the shim: its one pass
	if err := syscall.Kill(r.cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	r.guard.send("fire", secondTerm.String())
	r.guard.send("fire", stopGrace.String())
	said := kills(r.guard.rest())
	if !slices.Contains(said, "terminated native") || !slices.Contains(said, "killed native") {
		t.Errorf("guard sent %q, want it to reach the app-server behind the shim", said)
	}
}

// codex-run's own stop reaches the app-server behind a shim the same way.
func TestCodexRunStopReachesTheServerBehindAShim(t *testing.T) {
	r := newRig(t)
	r.env = []string{shimEnv + "=1"}
	server, screen, _ := r.up(nil, launchArgs...)
	if err := r.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	server.expect("signal terminated") // passed on by the shim
	screen.expect("signal terminated")
	screen.send("exit", "0")
	r.run.send("fire", secondTerm.String())
	server.expect("signal terminated") // codex-run's own
	server.send("exit", "0")
	if code := r.wait(); code != 0 {
		t.Errorf("exit code = %d, want the screen's 0", code)
	}
	r.noTrace(server, screen)
	if k := kills(r.guard.rest()); len(k) > 0 {
		t.Errorf("the guard sent %q on a stop codex-run made itself", k)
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
	if k := kills(r.guard.rest()); len(k) > 0 {
		t.Errorf("the guard sent %q on a stop codex-run made itself", k)
	}
}

// The guard reaches codex-run's pipe through its fd alone. Go collects the
// garbage by itself at least every 2 minutes, and a collected *os.File
// closes its fd: the guard would then never see codex-run end.
func TestGuardKeepsItsPipeThroughAGarbageCollection(t *testing.T) {
	g := newGuardRig(t, 0)
	if g.ready != "ready\n" {
		t.Fatalf("guard said %q, want ready", g.ready)
	}
	g.guard.send("gc", "")
	g.guard.await("did gc")
	_ = g.end.Close() // codex-run is gone
	g.server.await("signal terminated")
	g.server.send("exit", "0")
	code, said := g.done()
	if code != 0 {
		t.Errorf("guard exit code = %d, want 0", code)
	}
	if got := kills(said); !slices.Equal(got, []string{"terminated"}) {
		t.Errorf("guard sent %q, want one SIGTERM", got)
	}
}

// trySend is send to a peer that may have ended already.
func (p *peer) trySend(do, arg string) {
	b, _ := json.Marshal(command{Do: do, Arg: []byte(arg)})
	_, _ = fmt.Fprintln(p.c, string(b))
}

// await waits for want from p alone, whatever became of codex-run: it
// fails once p has ended without saying it.
func (p *peer) await(want string) {
	p.t.Helper()
	for {
		e, ok := p.next()
		if !ok {
			p.t.Fatalf("%s ended without %q", p.Role, want)
		}
		if e == want {
			return
		}
	}
}

// rest is everything p says until it ends.
func (p *peer) rest() []string {
	p.t.Helper()
	var said []string
	for {
		e, ok := p.next()
		if !ok {
			return said
		}
		said = append(said, e)
	}
}
