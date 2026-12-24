package codex

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"watchtower/internal/harness"
	"watchtower/internal/harness/harnesstest"
)

func fakeCLI(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "codex")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// Under a limit a hung login shell reads as a failed lookup: the binary is
// the one in a well-known folder.
func TestLoginShellLookups_HangingShellFallsBack(t *testing.T) {
	resetCache()
	t.Cleanup(resetCache)
	hung := harnesstest.SetHungLoginShell(t)
	want := fakeCLI(t, filepath.Join(hung.Dir, ".local", "bin"))
	l := &harness.LoginShellLimit{Ctx: context.Background(), Timeout: 200 * time.Millisecond}
	var which, found string
	done := make(chan struct{})
	go func() {
		defer close(done)
		which = loginShellWhichIn(l, "codex")
		found, _ = setup{}.Binary(harness.Env{LoginShell: l})
	}()
	if err := hung.Join(done); err != nil {
		t.Fatal(err)
	}
	if which != "" {
		t.Errorf("the hung shell answered %q", which)
	}
	if found != want {
		t.Errorf("Binary = %q, want the fallback %q", found, want)
	}
	if err := hung.Gone(); err != nil {
		t.Error(err)
	}
}

// A login profile slower than the `agents` cap still names the binary to
// everyone else: the default lookup waits for it, and a capped lookup that
// gave up before it, in the same process, leaves no answer behind.
func TestFindBinary_WaitsForASlowLoginShell(t *testing.T) {
	resetCache()
	t.Cleanup(resetCache)
	custom := filepath.Join(t.TempDir(), "custom")
	want := fakeCLI(t, custom)
	harnesstest.SetLoginShell(t, "/bin/sleep 1\ncase \"$3\" in which*) echo '"+want+"' ;; *) echo '"+custom+"' ;; esac\n")
	capped, _ := setup{}.Binary(harness.Env{LoginShell: &harness.LoginShellLimit{Ctx: context.Background(), Timeout: 50 * time.Millisecond}})
	if capped == want {
		t.Fatal("the shell answered within the cap")
	}
	if !slices.Contains(strings.Split(RichPATH(), ":"), custom) {
		t.Errorf("RichPATH = %q lacks the login shell's %q", RichPATH(), custom)
	}
	if got := loginShellWhich("codex"); got != want {
		t.Errorf("loginShellWhich = %q, want %q", got, want)
	}
	// A codex installed in a system folder of this machine is found first.
	for _, dir := range []string{"/opt/homebrew/bin", "/usr/local/bin"} {
		p := filepath.Join(dir, "codex")
		if _, err := os.Stat(p); err == nil {
			want = p
			break
		}
	}
	if got := FindBinary(""); got != want {
		t.Fatalf("FindBinary = %q, want %q", got, want)
	}
}
