package platform

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// #3056: a hosted agent session runs without TMPDIR (its launch env carries
// only the terminal basics). Go's os.TempDir() then says /tmp, while the
// Desktop's NSTemporaryDirectory() falls back to the per-user temp folder:
// a CLI run inside the session (an MCP tool, start_session) resolved another
// socket than the Desktop and the daemon, started a second host there and
// launched sub-sessions into it, which the daemon's deliverer never saw
// (not_running for a session list_sessions showed live).
func TestSocketTempDirFollowsNSTemporaryDirectory(t *testing.T) {
	user := func() (string, error) { return "/var/folders/xx/T/", nil }
	cases := []struct {
		name, tmpdir string
		user         func() (string, error)
		want         string
	}{
		{"TMPDIR set wins", "/custom/tmp/", user, "/custom/tmp/"},
		{"TMPDIR unset takes the per-user folder", "", user, "/var/folders/xx/T/"},
		{"no per-user folder falls back to os.TempDir", "", func() (string, error) { return "", errors.New("none") }, "/tmp"},
		{"an empty per-user answer falls back too", "", func() (string, error) { return "", nil }, "/tmp"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			getenv := func(k string) string {
				if k == "TMPDIR" {
					return c.tmpdir
				}
				return ""
			}
			if got := socketTempDir(getenv, c.user, func() string { return "/tmp" }); got != c.want {
				t.Fatalf("socketTempDir = %q, want %q", got, c.want)
			}
		})
	}
}

// desktopTempDir is what the Desktop's NSTemporaryDirectory() answers in a
// process without TMPDIR: the per-user folder, read here through getconf so
// the oracle is not the code under test.
func desktopTempDir(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR").Output()
	if err != nil {
		t.Fatalf("getconf DARWIN_USER_TEMP_DIR: %v", err)
	}
	d := strings.TrimSpace(string(out))
	if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
		t.Fatalf("per-user temp folder %q is no folder: %v", d, err)
	}
	return d
}

// #3059: the real darwin read without TMPDIR is the Desktop's folder, never
// the shared /tmp os.TempDir() says there.
func TestSocketTempDirWithoutTMPDIRIsTheDesktopsDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("darwin only")
	}
	t.Setenv("TMPDIR", "")
	want := desktopTempDir(t)
	if got := SocketTempDir(); got != want {
		t.Fatalf("SocketTempDir without TMPDIR = %q, want the Desktop's %q", got, want)
	}
}

// With TMPDIR set, both sides take it as it is.
func TestSocketTempDirWithTMPDIR(t *testing.T) {
	d := t.TempDir()
	t.Setenv("TMPDIR", d)
	if got := SocketTempDir(); got != d {
		t.Fatalf("SocketTempDir = %q, want TMPDIR %q", got, d)
	}
}
