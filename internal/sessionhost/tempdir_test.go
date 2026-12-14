package sessionhost

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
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

// The real darwin read: with TMPDIR unset the socket is the per-user one the
// Desktop computes, never the shared /tmp.
func TestDefaultSocketWithoutTMPDIRDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("darwin only")
	}
	t.Setenv(SocketEnv, "")
	t.Setenv("TMPDIR", "")
	user, err := userTempDir()
	if err != nil || user == "" || !filepath.IsAbs(user) {
		t.Fatalf("userTempDir = %q, %v, want an absolute folder", user, err)
	}
	if fi, err := os.Stat(user); err != nil || !fi.IsDir() {
		t.Fatalf("userTempDir %q is no folder: %v", user, err)
	}
	got, err := DefaultSocket()
	if err != nil || got != SocketPath(BundleID, user) {
		t.Fatalf("DefaultSocket without TMPDIR = %q, %v, want %q", got, err, SocketPath(BundleID, user))
	}
	if filepath.Dir(got) == "/tmp" || filepath.Dir(got) == "/private/tmp" {
		t.Fatalf("DefaultSocket without TMPDIR = %q, the shared /tmp", got)
	}
}
