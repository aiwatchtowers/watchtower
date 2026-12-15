package sessionhost

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"watchtower/internal/platform"
)

// #3056: the real darwin read — with TMPDIR unset (a hosted agent session)
// the socket is the per-user one the Desktop computes, never the shared
// /tmp. platform's tests pin SocketTempDir to the Desktop's folder.
func TestDefaultSocketWithoutTMPDIRDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("darwin only")
	}
	t.Setenv(SocketEnv, "")
	t.Setenv("TMPDIR", "")
	user := platform.SocketTempDir()
	if !filepath.IsAbs(user) || filepath.Clean(user) == "/tmp" {
		t.Fatalf("SocketTempDir without TMPDIR = %q, want the absolute per-user folder", user)
	}
	got, err := DefaultSocket()
	if err != nil || got != SocketPath(BundleID, user) {
		t.Fatalf("DefaultSocket without TMPDIR = %q, %v, want %q", got, err, SocketPath(BundleID, user))
	}
}

// userTempDirOracle is the per-user temp folder read through getconf, so the
// oracle is not the code under test (the Swift twin reads the same).
func userTempDirOracle(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR").Output()
	if err != nil {
		t.Fatalf("getconf DARWIN_USER_TEMP_DIR: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// #3134, ask #2687: a Go client resolves the Desktop's socket whether TMPDIR
// is unset (a hosted agent session) or points at another folder — the
// per-user folder decides, never TMPDIR.
func TestDefaultSocketIgnoresTMPDIRDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("darwin only")
	}
	t.Setenv(SocketEnv, "")
	want := SocketPath(BundleID, userTempDirOracle(t))
	for _, tmpdir := range []string{"", t.TempDir(), "/tmp"} {
		t.Setenv("TMPDIR", tmpdir)
		got, err := DefaultSocket()
		if err != nil || got != want {
			t.Fatalf("DefaultSocket with TMPDIR=%q = %q, %v, want %q", tmpdir, got, err, want)
		}
	}
}
