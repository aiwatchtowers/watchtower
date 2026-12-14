package digest

import (
	"os"
	"testing"

	"watchtower/internal/config"
)

// The workspace a digest lock creates is created private. (Generate's
// working directory is pinned in internal/harness/claude,
// TestGenerate_CreatesPrivateDirectory.)
func TestDigestLock_CreatesPrivateDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := &config.Config{ActiveWorkspace: "test"}
	unlock, err := (&Pipeline{cfg: cfg}).acquireDigestLock()
	if err != nil {
		t.Fatalf("acquireDigestLock: %v", err)
	}
	defer unlock()
	for _, dir := range []string{cfg.WorkspaceDir()} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o700 {
			t.Errorf("%s: mode %o, want 700", dir, perm)
		}
	}
}
