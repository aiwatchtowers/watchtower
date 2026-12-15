package sessionhost

import (
	"path/filepath"
	"runtime"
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
