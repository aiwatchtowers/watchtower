package codexrun

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

var launchArgs = []string{"-c", "check_for_update_on_startup=false", "-c", "hooks.Stop=[]", "resume", "id-1", "--", "-first prompt"}

var socketName = regexp.MustCompile(`/cx-[0-9a-f]{8}$`)

func TestCodexRunFallsBackToPlainCodex(t *testing.T) {
	t.Run("the app-server exits at once", func(t *testing.T) {
		r := newRig(t)
		r.start(nil, launchArgs...)
		server := r.spawned()
		server.send("exit", "3")
		r.endsPlain(server, launchArgs)
		if out := r.stderr(); !strings.Contains(out, "without its app-server (it ended with exit code 3)") {
			t.Errorf("stderr = %q, want the app-server's end as the reason", out)
		}
	})
	t.Run("the socket never opens", func(t *testing.T) {
		r := newRig(t)
		r.start(nil, launchArgs...)
		server := r.spawned()
		r.run.send("fire", readyLimit.String())
		server.expect("signal terminated")
		server.send("exit", "0")
		r.endsPlain(server, launchArgs)
	})
	t.Run("the socket never opens and the app-server ignores SIGTERM", func(t *testing.T) {
		r := newRig(t)
		r.start(nil, launchArgs...)
		server := r.spawned()
		r.run.send("fire", readyLimit.String())
		server.expect("signal terminated")
		r.run.send("fire", stopGrace.String())
		r.endsPlain(server, launchArgs)
	})
	t.Run("arguments it does not know", func(t *testing.T) {
		r := newRig(t)
		r.start(nil, "--search", "--", "prompt")
		r.endsPlain(nil, []string{"--search", "--", "prompt"})
	})
	t.Run("no socket folder", func(t *testing.T) {
		r := newRig(t)
		r.socks = ""
		r.start(nil, launchArgs...)
		r.endsPlain(nil, launchArgs)
	})
}

// endsPlain: codex runs as today, the app-server is gone, and codex's exit
// code is codex-run's.
func (r *rig) endsPlain(server *peer, args []string) {
	r.t.Helper()
	plain := r.peer("screen")
	if !slices.Equal(plain.Args, args) {
		r.t.Errorf("plain codex got %q, want %q", plain.Args, args)
	}
	if plain.HasEnv {
		r.t.Errorf("plain codex got %s=%q", SocketEnv, plain.Socket)
	}
	gone := []*peer{plain}
	if server != nil {
		if err := syscall.Kill(server.PID, 0); !errors.Is(err, syscall.ESRCH) {
			r.t.Errorf("the app-server is still there beside plain codex (%v)", err)
		}
		gone = append(gone, server)
	}
	plain.send("exit", "5")
	if code := r.wait(); code != 5 {
		r.t.Errorf("exit code = %d, want 5", code)
	}
	if r.socks != "" {
		r.noTrace(gone...)
	}
}

func TestCodexRunWithoutACodexBinary(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, missing := range []string{filepath.Join(t.TempDir(), "codex"), "codex"} {
		if code := Run(t.Context(), []string{missing, "-c", "a=1"}, Options{SocketDir: shortDir(t)}); code != 127 {
			t.Errorf("%s: exit code = %d, want the shell's 127", filepath.Base(missing), code)
		}
	}
}

func TestCodexRunPassesArgumentsAndExitCode(t *testing.T) {
	r := newRig(t)
	server, screen, _ := r.up(nil, launchArgs...)

	if len(server.Args) != 7 || !slices.Equal(server.Args[:2], []string{"app-server", "--listen"}) || !slices.Equal(server.Args[3:], launchArgs[:4]) {
		t.Fatalf("app-server args = %q", server.Args)
	}
	url := server.Args[2]
	if !socketName.MatchString(url) || filepath.Dir(strings.TrimPrefix(url, "unix://")) != r.socks {
		t.Errorf("app-server listens on %q", url)
	}
	if want := strings.TrimPrefix(url, "unix://"); server.Socket != want {
		t.Errorf("app-server's %s = %q, want %q", SocketEnv, server.Socket, want)
	}
	want := []string{"--remote", url + relaySuffix, "-c", "check_for_update_on_startup=false", "resume", "id-1", "--", "-first prompt"}
	if !slices.Equal(screen.Args, want) {
		t.Errorf("screen args = %q, want %q", screen.Args, want)
	}
	if screen.HasEnv {
		t.Errorf("the screen got %s=%q", SocketEnv, screen.Socket)
	}

	screen.send("exit", "7")
	server.expect("signal terminated")
	server.send("exit", "0")
	if code := r.wait(); code != 7 {
		t.Errorf("exit code = %d, want 7", code)
	}
	r.noTrace(server, screen)
	if out := r.stderr(); out != "" {
		t.Errorf("stderr = %q, want nothing on a normal end", out)
	}
}

func TestCodexRunLeavesNoProcess(t *testing.T) {
	t.Run("the screen exits", func(t *testing.T) {
		r := newRig(t)
		server, screen, _ := r.up(nil, launchArgs...)
		screen.send("exit", "0")
		server.expect("signal terminated")
		r.run.send("fire", stopGrace.String())
		if code := r.wait(); code != 0 {
			t.Errorf("exit code = %d, want 0", code)
		}
		r.noTrace(server, screen)
	})
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			r := newRig(t)
			server, screen, _ := r.up(nil, launchArgs...)
			if err := r.cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			server.expect("signal terminated") // the screen gets sig, the app-server SIGTERM
			screen.expect("signal " + sig.String())
			r.run.send("fire", stopGrace.String())
			if code := r.wait(); code != 128+int(syscall.SIGKILL) {
				t.Errorf("exit code = %d, want the killed screen's", code)
			}
			r.noTrace(server, screen)
		})
		t.Run(sig.String()+" before the socket opens", func(t *testing.T) {
			r := newRig(t)
			r.start(nil, launchArgs...)
			server := r.spawned()
			if err := r.cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			server.expect("signal terminated")
			r.run.send("fire", stopGrace.String())
			if code := r.wait(); code != 128+int(sig) {
				t.Errorf("exit code = %d, want %d", code, 128+int(sig))
			}
			r.noTrace(server)
			if len(r.peers["screen"]) > 0 {
				t.Error("a screen started after the stop")
			}
		})
	}
}

func TestCodexRunReportsALostServer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, c := range []struct {
		name string
		end  func(server *peer)
		want string
	}{
		{"exit code", func(s *peer) { s.send("exit", "9") }, "exit code 9"},
		{"signal", func(s *peer) { _ = syscall.Kill(s.PID, syscall.SIGKILL) }, "signal: killed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			server, screen, _ := r.up(nil, launchArgs...)
			server.do("say", "TOO-OLD "+strings.Repeat("x", tailSize)+"\n\x1b[31mlast\a words\u009b\xff\r\n")
			c.end(server)
			screen.expect("signal terminated")
			if out := r.stderr(); out != "" {
				t.Errorf("printed under the running screen: %q", out)
			}
			screen.send("exit", "0")
			if code := r.wait(); code != 1 {
				t.Errorf("exit code = %d, want 1", code)
			}
			line, rest, ok := strings.Cut(r.stderr(), "\n")
			if !ok || rest != "" {
				t.Fatalf("stderr is not one line: %q", r.stderr())
			}
			if !strings.Contains(line, c.want) || !strings.HasSuffix(line, "last words") {
				t.Errorf("line = %q, want %q and the end of the output", line, c.want)
			}
			if strings.Contains(line, "TOO-OLD") || strings.ContainsFunc(line, unicode.IsControl) {
				t.Errorf("line keeps old output or control characters: %q", line)
			}
			r.noTrace(server, screen)
			err := filepath.WalkDir(os.Getenv("HOME"), func(path string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					t.Errorf("wrote %s", d.Name())
				}
				return err
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
}

// A screen stopped by a signal leaves its terminal raw: the owner's shell
// and the report above need the state from before.
func TestCodexRunRestoresTheTerminalOfAStoppedScreen(t *testing.T) {
	t.Run("the app-server is lost", func(t *testing.T) {
		restoresTheTerminal(t, 1, func(r *rig, server *peer) { server.send("exit", "9") })
	})
	t.Run("codex-run gets SIGTERM", func(t *testing.T) {
		restoresTheTerminal(t, 128+int(syscall.SIGKILL), func(r *rig, _ *peer) { _ = r.cmd.Process.Signal(syscall.SIGTERM) })
	})
}

func restoresTheTerminal(t *testing.T, want int, end func(r *rig, server *peer)) {
	t.Helper()
	master, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = tty.Close() })
	before, err := term.GetState(int(tty.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t)
	server, screen, _ := r.up(tty, launchArgs...)
	screen.do("raw", "")
	if raw, err := term.GetState(int(tty.Fd())); err != nil || reflect.DeepEqual(raw, before) {
		t.Fatalf("the stub did not change the terminal (%v)", err)
	}
	end(r, server)
	screen.expect("signal terminated")
	r.run.send("fire", stopGrace.String())
	if code := r.wait(); code != want {
		t.Errorf("exit code = %d, want %d", code, want)
	}
	after, err := term.GetState(int(tty.Fd()))
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Errorf("terminal state = %v, want %v (%v)", after, before, err)
	}
	if out := r.stderr(); !strings.HasPrefix(out, leaveScreen) {
		t.Errorf("the report %q does not leave the screen's modes first", out)
	}
}

func TestCodexRunInterrupted(t *testing.T) {
	t.Run("before the socket opens", func(t *testing.T) {
		r := newRig(t)
		r.start(nil, launchArgs...)
		server := r.spawned()
		if err := r.cmd.Process.Signal(syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		server.expect("signal terminated") // codex-run's stop: the app-server always gets SIGTERM
		server.send("exit", "0")
		if code := r.wait(); code != 130 {
			t.Errorf("exit code = %d, want 130", code)
		}
		r.noTrace(server)
		if len(r.peers["screen"]) > 0 {
			t.Error("a codex started after the interrupt")
		}
	})
	t.Run("under a running screen", func(t *testing.T) {
		r := newRig(t)
		server, screen, _ := r.up(nil, launchArgs...)
		if err := syscall.Kill(-r.cmd.Process.Pid, syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		screen.expect("signal interrupt")
		server.expect("signal interrupt")
		screen.do("say", "")
		screen.send("exit", "7")
		if got := server.nextSignal(); got != "terminated" {
			t.Errorf("app-server got %q next, want only the stop after the screen's end", got)
		}
		server.send("exit", "0")
		if code := r.wait(); code != 7 {
			t.Errorf("exit code = %d, want the screen's 7", code)
		}
		r.noTrace(server, screen)
	})
	t.Run("and the app-server is lost later", func(t *testing.T) {
		r := newRig(t)
		server, screen, _ := r.up(nil, launchArgs...)
		if err := syscall.Kill(-r.cmd.Process.Pid, syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		screen.expect("signal interrupt")
		server.expect("signal interrupt")
		server.send("exit", "9")
		screen.expect("signal terminated")
		screen.send("exit", "7")
		if code := r.wait(); code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		if out := r.stderr(); !strings.Contains(out, "app-server ended (exit code 9), so the session was stopped") {
			t.Errorf("printed %q, want the lost app-server", out)
		}
		r.noTrace(server, screen)
	})
}

// idleRunner is a runner whose clock never moves, with signals already waiting.
func idleRunner(waiting ...syscall.Signal) *runner {
	r := &runner{
		after: func(time.Duration) <-chan time.Time { return nil },
		sigs:  make(chan os.Signal, 1), ints: make(chan os.Signal, 1), env: os.Environ(),
	}
	for _, s := range waiting {
		if s == syscall.SIGINT {
			r.ints <- s
		} else {
			r.sigs <- s
		}
	}
	return r
}

// The signal and the app-server's end (or its open socket) can be ready at
// once: no codex starts then.
func TestNoCodexStartsAfterAWaitingSignal(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		started := filepath.Join(t.TempDir(), "started")
		code := idleRunner(sig).plain([]string{"/usr/bin/touch", started}, "a test")
		if _, err := os.Lstat(started); code != 128+int(sig) || err == nil {
			t.Errorf("plain codex with %v waiting: exit code %d, started %t", sig, code, err == nil)
		}
		socket := filepath.Join(shortDir(t), "s")
		ln, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		got, err := idleRunner(sig).waitReady(&proc{}, socket)
		if got != sig || err != nil {
			t.Errorf("waitReady with %v waiting = %v, %v", sig, got, err)
		}
		_ = ln.Close()
	}
}

// Several ends and signals can be there at once: the order in which finish
// sees them must not matter. An interrupt never explains a lost app-server,
// as it may be an old one.
func TestFinishWhenMoreThanOneThingHappened(t *testing.T) {
	const lost = "echo last words >&2; exit 9"
	for _, c := range []struct {
		name           string
		server, screen string
		waiting        []syscall.Signal
		code           int
		says           string // how the reported app-server ended, "" for no report
	}{
		{"server failed", lost, "exit 7", nil, 7, "exit code 9"},
		{"server ended well", "echo x; exit 0", "exit 7", nil, 7, ""},
		{"server crashed", "echo last words >&2; kill -KILL $$", "exit 7", nil, 7, "signal: killed"},
		{"server interrupted", "echo x; kill -INT $$", "kill -INT $$", nil, 130, ""},
		{"server terminated", "echo x; kill -TERM $$", "exit 7", nil, 7, ""},
		{"server hung up", "echo x; kill -HUP $$", "exit 7", nil, 7, ""},
		{"stop waiting", lost, "exit 7", []syscall.Signal{syscall.SIGTERM}, 7, ""},
		{"interrupt waiting, screen not reaped yet", "echo last words >&2; kill -INT $$", "exec sleep 600", []syscall.Signal{syscall.SIGINT}, 1, "signal: interrupt"},
	} {
		t.Run(c.name, func(t *testing.T) {
			errFile, err := os.CreateTemp(t.TempDir(), "stderr")
			if err != nil {
				t.Fatal(err)
			}
			before := os.Stderr
			os.Stderr = errFile
			t.Cleanup(func() { os.Stderr = before; _ = errFile.Close() })
			r := idleRunner(c.waiting...)
			sh := func(script string) *proc {
				out := &tail{}
				cmd := exec.Command("/bin/sh", "-c", script)
				cmd.Stdout, cmd.Stderr = out, out
				p, err := start(cmd, out)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = p.cmd.Process.Kill(); <-p.done })
				if script != "exec sleep 600" {
					<-p.done
				}
				return p
			}
			code := r.finish(sh(c.server), nil, sh(c.screen), nil, filepath.Join(t.TempDir(), "none"), func() {})
			if code != c.code {
				t.Errorf("exit code = %d, want %d", code, c.code)
			}
			b, err := os.ReadFile(errFile.Name())
			if err != nil {
				t.Fatal(err)
			}
			said := strings.Contains(string(b), "("+c.says+")") && strings.HasSuffix(string(b), "last words\n")
			if c.says == "" && len(b) > 0 || c.says != "" && !said {
				t.Errorf("printed %q, want a report of %q", b, c.says)
			}
		})
	}
}

// P31: a stop that comes during a broken relay's grace is a requested stop,
// even when the app-server's end and the grace's end are there as well:
// select picks any ready case, so grace looks for the stop once more.
func TestGraceStillSeesAStopThatCameMeanwhile(t *testing.T) {
	done := make(chan struct{})
	close(done) // the app-server ended
	for i := range 64 {
		r := idleRunner()
		r.after = func(time.Duration) <-chan time.Time {
			r.sigs <- syscall.SIGHUP // the stop comes as the grace begins
			c := make(chan time.Time, 1)
			c <- time.Time{} // and the grace is over
			return c
		}
		if got := r.grace(done); got != syscall.SIGHUP {
			t.Fatalf("try %d: grace = %v, want the stop", i, got)
		}
	}
	if got := idleRunner().grace(done); got != nil {
		t.Errorf("grace without a stop = %v, want nil", got)
	}
}

// Codex removes its link and its socket by itself, or makes them, at any
// moment of a stop.
func TestCodexRunRemovesASocketItsLinkNoLongerNames(t *testing.T) {
	t.Run("the link went first", func(t *testing.T) {
		r := newRig(t)
		server, screen, _ := r.up(nil, launchArgs...)
		server.do("unlink", "")
		screen.send("exit", "0")
		server.expect("signal terminated")
		server.send("exit", "0")
		r.wait()
		r.noTrace(server, screen)
	})
	t.Run("the link came during the stop", func(t *testing.T) {
		r := newRig(t)
		r.start(nil, launchArgs...)
		server := r.spawned()
		r.run.send("fire", readyLimit.String())
		server.expect("signal terminated")
		server.do("listen", filepath.Join(r.daemon, "sock"))
		server.send("exit", "0")
		r.endsPlain(server, launchArgs)
	})
}

func TestCodexRunSweepsStaleSockets(t *testing.T) {
	r := newRig(t)
	// socket makes a unix socket; a dead one refuses connections.
	socket := func(path string, live bool) string {
		t.Helper()
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		ln.SetUnlinkOnClose(false)
		if live {
			t.Cleanup(func() { _ = ln.Close() })
		} else if err := ln.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}
	inDaemon := func(name string) string { return filepath.Join(r.daemon, name) }
	link := func(name, target string, age time.Duration) string {
		t.Helper()
		path := filepath.Join(r.socks, name)
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		at := unix.NsecToTimeval(time.Now().Add(-age).UnixNano())
		if err := unix.Lutimes(path, []unix.Timeval{at, at}); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// relay is a relay socket of codex-run's, never dialled by the sweep.
	relay := func(name string, age time.Duration) string {
		t.Helper()
		path := socket(filepath.Join(r.socks, name), false)
		if err := os.Chtimes(path, time.Time{}, time.Now().Add(-age)); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const old = 2 * time.Minute
	outside := shortDir(t)
	relayFile := filepath.Join(r.socks, "cx-0000000c-r")
	if err := os.WriteFile(relayFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(relayFile, time.Time{}, time.Now().Add(-old)); err != nil {
		t.Fatal(err)
	}
	file := inDaemon("file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	plainFile := filepath.Join(r.socks, "cx-0000000a")
	if err := os.WriteFile(plainFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(plainFile, time.Time{}, time.Now().Add(-old)); err != nil {
		t.Fatal(err)
	}

	gone := []string{
		link("cx-00000001", socket(inDaemon("dead"), false), old), inDaemon("dead"),
		link("cx-00000002", inDaemon("missing"), old),
		link("cx-00000003", file, old),
		link("cx-00000004", socket(filepath.Join(outside, "foreign"), false), old),
		relay("cx-00000001-r", old),                     // its link goes in the same sweep
		relay("cx-00000009-r", old),                     // no link beside it
		relay("cx-00000001-g", old),                     // a relay's gate: its link goes in the same sweep
		relay("cx-00000009-g", old),                     // no link beside it
		link("cx-00000002-n", inDaemon("missing"), old), // a relay's own link: its app-server link goes too
		link("cx-00000009-n", inDaemon("dead"), old),    // no app-server link beside it
	}
	stay := []string{
		file, filepath.Join(outside, "foreign"), plainFile,
		link("cx-00000005", socket(inDaemon("live"), true), old), inDaemon("live"),
		link("cx-00000006", socket(inDaemon("young"), false), 30*time.Second), inDaemon("young"),
		link("cx-other", socket(inDaemon("other"), false), old), inDaemon("other"),
		link("watchtower-sh.sock", socket(inDaemon("host"), false), old), inDaemon("host"),
		relay("cx-00000005-r", old),                  // its run is alive
		relay("cx-0000000b-r", time.Second),          // a run that just started
		relay("cx-00000005-g", old),                  // its run is alive
		relay("cx-0000000b-g", time.Second),          // a run that just started
		relayFile,                                    // not a socket
		relay("cx-0000000d-x", old),                  // not a relay's name
		link("cx-00000005-n", inDaemon("live"), old), // its run is alive
		link("cx-0000000b-n", inDaemon("live"), time.Second),
	}

	r.start(nil, launchArgs...)
	server := r.peer("server") // the sweep is over when the app-server starts
	for _, p := range gone {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is still there (%v)", filepath.Base(p), err)
		}
	}
	for _, p := range stay {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s was removed: %v", filepath.Base(p), err)
		}
	}
	server.send("exit", "1")
	r.peer("screen").send("exit", "0")
	r.wait()
}

func TestSweepIgnoresAFolderItCannotRead(t *testing.T) {
	sweep(filepath.Join(t.TempDir(), "missing-"+strconv.Itoa(os.Getpid())), time.Now())
}

// P31: the relay never leaves a half-working session.
func TestCodexRunRelayFailure(t *testing.T) {
	t.Run("its socket cannot open: plain codex", func(t *testing.T) {
		r := newRig(t)
		r.start(nil, launchArgs...)
		server := r.spawned()
		blocker := strings.TrimPrefix(server.Args[2], "unix://") + relaySuffix
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		server.do("listen", filepath.Join(r.daemon, "sock"))
		r.run.send("fire", readyPoll.String())
		server.expect("signal terminated")
		server.send("exit", "0")
		if err := os.Remove(blocker); err != nil {
			t.Fatal(err)
		}
		r.endsPlain(server, launchArgs)
		if out := r.stderr(); !strings.Contains(out, "without its app-server (its relay socket did not open)") {
			t.Errorf("stderr = %q, want the relay's socket as the reason", out)
		}
	})
	t.Run("a forward fails: the session stops", func(t *testing.T) {
		r := newRig(t)
		server, screen, _ := r.up(nil, launchArgs...)
		server.do("serve-ws", "")
		screen.do("connect", "")
		server.do("drop", "")
		r.run.send("fire", relayGrace.String()) // the app-server does not end
		screen.expect("signal terminated")
		server.expect("signal terminated")
		screen.send("exit", "0")
		server.send("exit", "0")
		if code := r.wait(); code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		out := r.stderr()
		if !strings.Contains(out, "The link between Codex's screen and its app-server broke (the app-server's connection ended") ||
			!strings.Contains(out, "so the session was stopped; resume it to go on") {
			t.Errorf("stderr = %q, want the broken link", out)
		}
		if n := strings.Count(out, "[Watchtower]"); n != 1 {
			t.Errorf("printed %d lines, want one: %q", n, out)
		}
		r.noTrace(server, screen)
	})
	t.Run("the screen ends as the relay closes it: the link's break is told", func(t *testing.T) {
		r := newRig(t)
		server, screen, _ := r.up(nil, launchArgs...)
		server.do("serve-ws", "")
		screen.do("connect-exit", "")
		server.do("drop", "")
		r.run.send("fire", relayGrace.String()) // the app-server does not end
		server.expect("signal terminated")
		server.send("exit", "0")
		if code := r.wait(); code != 1 {
			t.Errorf("exit code = %d, want 1: the session was stopped", code)
		}
		if out := r.stderr(); !strings.Contains(out, "The link between Codex's screen and its app-server broke (the app-server's connection ended") {
			t.Errorf("stderr = %q, want the broken link", out)
		}
		r.noTrace(server, screen)
	})
	t.Run("the app-server dies under a connected screen: its exit and its output", func(t *testing.T) {
		r := newRig(t)
		server, screen, _ := r.up(nil, launchArgs...)
		server.do("serve-ws", "")
		screen.do("connect", "")
		server.do("say", "last words\n")
		server.send("exit", "9")
		screen.expect("signal terminated")
		screen.send("exit", "0")
		if code := r.wait(); code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		out := r.stderr()
		if !strings.Contains(out, "Codex's app-server ended (exit code 9)") || !strings.Contains(out, "last words") {
			t.Errorf("stderr = %q, want the app-server's exit code and its last output", out)
		}
		if strings.Contains(out, "link between") {
			t.Errorf("stderr = %q: the link's break hides the app-server's end", out)
		}
		r.noTrace(server, screen)
	})
	t.Run("the screen leaves its side: its own end decides", func(t *testing.T) {
		r := newRig(t)
		server, screen, _ := r.up(nil, launchArgs...)
		server.do("serve-ws", "")
		screen.do("connect", "")
		screen.do("disconnect", "")
		screen.send("exit", "3")
		server.expect("signal terminated")
		server.send("exit", "0")
		if code := r.wait(); code != 3 {
			t.Errorf("exit code = %d, want the screen's 3", code)
		}
		if out := r.stderr(); out != "" {
			t.Errorf("stderr = %q, want nothing", out)
		}
		r.noTrace(server, screen)
	})
}
