package codexrun

import (
	"errors"
	"io/fs"
	"net"
	"os"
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
		server := r.peer("server")
		server.send("exit", "3")
		r.endsPlain(server, launchArgs)
	})
	t.Run("the socket never opens", func(t *testing.T) {
		r := newRig(t)
		r.start(nil, launchArgs...)
		server := r.peer("server")
		r.run.send("fire", readyLimit.String())
		server.expect("signal terminated")
		server.send("exit", "0")
		r.endsPlain(server, launchArgs)
	})
	t.Run("the socket never opens and the app-server ignores SIGTERM", func(t *testing.T) {
		r := newRig(t)
		r.start(nil, launchArgs...)
		server := r.peer("server")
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
	missing := filepath.Join(t.TempDir(), "codex")
	if code := Run(t.Context(), []string{missing, "-c", "a=1"}, Options{SocketDir: shortDir(t)}); code != 127 {
		t.Errorf("exit code = %d, want the shell's 127", code)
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
	want := []string{"--remote", url, "-c", "check_for_update_on_startup=false", "resume", "id-1", "--", "-first prompt"}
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
			server.expect("signal " + sig.String())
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
			server := r.peer("server")
			if err := r.cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			server.expect("signal " + sig.String())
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
	server.send("exit", "9")
	screen.expect("signal terminated")
	r.run.send("fire", stopGrace.String())
	if code := r.wait(); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	after, err := term.GetState(int(tty.Fd()))
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Errorf("terminal state = %v, want %v (%v)", after, before, err)
	}
	if out := r.stderr(); !strings.HasPrefix(out, leaveScreen) {
		t.Errorf("the report %q does not leave the screen's modes first", out)
	}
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
	const old = 2 * time.Minute
	outside := shortDir(t)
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
	}
	stay := []string{
		file, filepath.Join(outside, "foreign"), plainFile,
		link("cx-00000005", socket(inDaemon("live"), true), old), inDaemon("live"),
		link("cx-00000006", socket(inDaemon("young"), false), 30*time.Second), inDaemon("young"),
		link("cx-other", socket(inDaemon("other"), false), old), inDaemon("other"),
		link("watchtower-sh.sock", socket(inDaemon("host"), false), old), inDaemon("host"),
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
