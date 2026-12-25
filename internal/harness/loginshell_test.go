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
