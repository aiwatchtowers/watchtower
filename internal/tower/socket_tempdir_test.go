package tower

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Without TMPDIR (a CLI inside a hosted session) the tower fallback sits in
// the per-user temp folder NSTemporaryDirectory() names, not /tmp (#3059).
func TestSocketPath_FallbackWithoutTMPDIRIsTheDesktopsDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the Desktop's temp folder is darwin's")
	}
	out, err := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR").Output()
	if err != nil {
		t.Fatalf("getconf DARWIN_USER_TEMP_DIR: %v", err)
	}
	desktop := strings.TrimSpace(string(out))
	t.Setenv("TMPDIR", "")
	ws := filepath.Join("/Users/acme", strings.Repeat("w", 110))
	path, fallback := SocketPath(ws)
	if !fallback {
		t.Fatalf("SocketPath(%d-byte workspace) = %s, no fallback", len(ws), path)
	}
	if want := filepath.Join(desktop, "wt-"+itoa(os.Getuid())); filepath.Dir(path) != want {
		t.Fatalf("fallback directory %s, want the Desktop's %s", filepath.Dir(path), want)
	}
}
