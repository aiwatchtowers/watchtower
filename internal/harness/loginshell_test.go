package harness_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/harness"
	"watchtower/internal/harness/harnesstest"
)

// limits are the two ways a lookup runs its shell.
func limits() map[string]*harness.LoginShellLimit {
	return map[string]*harness.LoginShellLimit{"no limit": nil, "limit": {Ctx: context.Background(), Timeout: time.Hour}}
}

func writeShell(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "shell")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// The command runs in a login shell and its stdout comes back.
func TestLoginShell_Lookups(t *testing.T) {
	for name, l := range limits() {
		t.Run(name, func(t *testing.T) {
			got, err := harness.LoginShellPATH(l, writeShell(t, `printf '%s|' "$@"`))
			if err != nil || got != "-l|-c|echo $PATH|" {
				t.Fatalf("output = %q, %v", got, err)
			}
			if got, err := harness.LoginShellPATH(l, writeShell(t, "echo x; exit 3\n")); err == nil || got != "" {
				t.Fatalf("a failed shell answered %q, %v", got, err)
			}
		})
	}
}

// Only the lookup of a bare name runs: a name cannot carry a command.
func TestLoginShellWhich_BareNameOnly(t *testing.T) {
	shell := writeShell(t, `printf '%s|' "$@"`)
	for name, l := range limits() {
		t.Run(name, func(t *testing.T) {
			for _, bin := range []string{"claude", "codex", "my_tool-2"} {
				if got, err := harness.LoginShellWhich(l, shell, bin); err != nil || got != "-l|-c|which "+bin+"|" {
					t.Errorf("%s: %q, %v", bin, got, err)
				}
			}
			for _, bad := range []string{"", "-a", "x; claude -p hi", "x\nclaude", "$(claude)", "`claude`", "x&y", "x|y", "a b", "../x", "/bin/x", "x>y", "é"} {
				if got, err := harness.LoginShellWhich(l, shell, bad); err == nil || got != "" {
					t.Errorf("%q ran: %q", bad, got)
				}
			}
		})
	}
}

// A profile that leaves a background process on the shell's stdout does not
// cost the answer: the shell itself exited well.
func TestLoginShell_BackgroundChildKeepsTheAnswer(t *testing.T) {
	for name, l := range limits() {
		t.Run(name, func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "pid")
			shell := writeShell(t, "/bin/sleep 600 &\necho $! > '"+pidFile+"'\necho /opt/example/bin\n")
			t.Cleanup(func() {
				b, _ := os.ReadFile(pidFile)
				if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			})
			got, err := harness.LoginShellPATH(l, shell)
			if err != nil || strings.TrimSpace(got) != "/opt/example/bin" {
				t.Fatalf("output = %q, %v; want the shell's answer", got, err)
			}
		})
	}
}

// A limit that ends once the shell has answered, while a process its profile
// left behind still holds stdout, costs neither the answer nor that process.
func TestLoginShell_LateCancelSparesTheBackgroundChild(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	shell := writeShell(t, "/bin/sleep 600 &\necho $$ $! > '"+pidFile+".new'\nmv '"+pidFile+".new' '"+pidFile+"'\necho /opt/example/bin\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out string
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		out, err = harness.LoginShellPATH(&harness.LoginShellLimit{Ctx: ctx, Timeout: time.Hour}, shell)
	}()
	var leader, child int
	waitFor(func() bool {
		b, _ := os.ReadFile(pidFile)
		if f := strings.Fields(string(b)); len(f) == 2 {
			leader, _ = strconv.Atoi(f[0])
			child, _ = strconv.Atoi(f[1])
		}
		return child > 1
	})
	if child <= 1 {
		cancel()
		<-done
		t.Fatal("the login shell did not start")
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	// Reaped: from here on the lookup only drains stdout, for LoginShellReap.
	if !waitFor(func() bool { return syscall.Kill(leader, 0) == syscall.ESRCH }) {
		t.Error("the login shell did not end")
	}
	time.Sleep(harness.LoginShellReap / 10)
	cancel()
	<-done
	if err != nil || strings.TrimSpace(out) != "/opt/example/bin" {
		t.Errorf("output = %q, %v; want the shell's answer", out, err)
	}
	// A killed child is a zombie for a moment, which a signal still finds.
	time.Sleep(200 * time.Millisecond)
	if err := syscall.Kill(child, 0); err != nil {
		t.Errorf("the profile's background process was killed: %v", err)
	}
}

// waitFor polls ok for as long as harnesstest waits for a process.
func waitFor(ok func() bool) bool {
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if ok() {
			return true
		}
	}
	return false
}

// Without a limit nothing here would kill the shell on a Ctrl-C, so it stays
// in this process's group, which the terminal signals. With one it leads its
// own group.
func TestLoginShell_ProcessGroup(t *testing.T) {
	shell := writeShell(t, "echo $$ $(/bin/ps -o pgid= -p $$)\n")
	for name, l := range limits() {
		t.Run(name, func(t *testing.T) {
			out, err := harness.LoginShellPATH(l, shell)
			f := strings.Fields(out)
			if err != nil || len(f) != 2 {
				t.Fatalf("output = %q, %v", out, err)
			}
			want := strconv.Itoa(syscall.Getpgrp())
			if l != nil {
				want = f[0]
			}
			if f[1] != want {
				t.Fatalf("shell %s runs in group %s, want %s", f[0], f[1], want)
			}
		})
	}
}

// A hung login shell ends with its limit, by the timeout or by the caller's
// context, and so does the child that holds its stdout.
func TestLoginShell_HangKillsTheGroup(t *testing.T) {
	for _, c := range []struct {
		name    string
		timeout time.Duration
	}{{"timeout", time.Second}, {"cancel", time.Hour}} {
		t.Run(c.name, func(t *testing.T) {
			hung := harnesstest.SetHungLoginShell(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var out string
			var err error
			done := make(chan struct{})
			go func() {
				defer close(done)
				out, err = harness.LoginShellPATH(&harness.LoginShellLimit{Ctx: ctx, Timeout: c.timeout}, os.Getenv("SHELL"))
			}()
			if c.name == "cancel" {
				if err := hung.Started(); err != nil {
					t.Error(err)
				}
				cancel()
			}
			if err := hung.Join(done); err != nil {
				t.Fatal(err)
			}
			if err == nil || out != "" {
				t.Errorf("a killed shell answered %q, %v", out, err)
			}
			if err := hung.Gone(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A home is read from between its marks: whatever the profile prints is not
// the value, and an output without the marks is no answer.
func TestLoginShellHome_ProfileThatPrints(t *testing.T) {
	const run = `eval "$3"` + "\n"
	t.Setenv("ACME_HOME", "/opt/acme/ours") // this process's own is not the profile's
	for name, c := range map[string]struct {
		body, want string
		fails      bool
	}{
		"quiet":                  {"ACME_HOME='/opt/acme'\n" + run, "/opt/acme", false},
		"banner before":          {"ACME_HOME='/opt/acme'; echo Welcome\n" + run, "/opt/acme", false},
		"banner after":           {"ACME_HOME='/opt/acme'\n" + run + "echo; echo bye\n", "/opt/acme", false},
		"banner like a path":     {"ACME_HOME='/opt/acme'; echo /etc/motd\n" + run, "/opt/acme", false},
		"banner, no newline":     {"ACME_HOME='/opt/acme'; printf /etc\n" + run, "/opt/acme", false},
		"the command shown":      {"ACME_HOME='/opt/acme'; echo \"$3\"\n" + run, "/opt/acme", false},
		"spaces":                 {"ACME_HOME=\"/opt/acme it's  home \"\n" + run, "/opt/acme it's  home ", false},
		"not set":                {"unset ACME_HOME\n" + run, "", false},
		"not touched":            {run, "", false},
		"not set, with a banner": {"unset ACME_HOME; echo /etc/motd\n" + run, "", false},
		"silent":                 {"exit 0\n", "", true},
		"only a banner":          {"echo /etc/motd\n", "", true},
		"cut short":              {"ACME_HOME='/opt/acme'\nout=$(" + run + ")\nprintf %s \"${out%:*}\"\n", "", true},
		"failed":                 {"ACME_HOME='/opt/acme'\n" + run + "exit 3\n", "", true},
	} {
		for kind, l := range limits() {
			t.Run(name+", "+kind, func(t *testing.T) {
				got, err := harness.LoginShellHome(l, writeShell(t, c.body), "ACME_HOME")
				if got != c.want || (err != nil) != c.fails {
					t.Fatalf("home = %q, %v", got, err)
				}
			})
		}
	}
}

// A cancel that lands while the shell forks takes that child along too: the
// group kill alone misses a child forked at that moment. The shell forks
// without a pause, so most cancels here hit a fork.
func TestLoginShell_CancelWhileForkingLeavesNothing(t *testing.T) {
	for i := range 10 {
		pidFile := filepath.Join(t.TempDir(), "pid")
		shell := writeShell(t, "echo $$ > '"+pidFile+".new'\nmv '"+pidFile+".new' '"+pidFile+"'\n"+
			"n=0\nwhile [ $n -lt 60 ]; do /bin/sleep 30 >/dev/null 2>&1 & n=$((n+1)); done\nwait\n")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := harness.LoginShellPATH(&harness.LoginShellLimit{Ctx: ctx, Timeout: 20 * time.Second}, shell)
			done <- err
		}()
		var pid int
		waitFor(func() bool {
			b, _ := os.ReadFile(pidFile)
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			return pid > 1
		})
		time.Sleep(time.Duration(i%10) * time.Millisecond)
		cancel()
		err := <-done
		if pid <= 1 {
			t.Fatal("the login shell did not start")
		}
		// The killed children are init's to reap, which takes a moment.
		groupGone := func() bool { return syscall.Kill(-pid, 0) == syscall.ESRCH }
		if !waitFor(groupGone) {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			waitFor(groupGone)
			t.Fatalf("run %d: a process of the cancelled login shell is still running", i)
		}
		if err == nil {
			t.Fatal("a cancelled login shell answered")
		}
	}
}
