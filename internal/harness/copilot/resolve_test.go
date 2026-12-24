package copilot

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/harness"
	"watchtower/internal/harness/harnesstest"
)

// isolateLookup points the lookup at a fresh home folder, no system
// directories and loginPATH's answer, so the developer's own installs
// never answer a test.
func isolateLookup(t *testing.T, login string) (home string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	prevLogin, prevSys := loginPATH, systemBinDirs
	loginPATH = func() string { return login }
	systemBinDirs = nil
	t.Cleanup(func() { loginPATH, systemBinDirs = prevLogin, prevSys })
	return home
}

func executable(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, bare)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// A GUI-launched app has a minimal PATH: copilot installed by npm under
// nvm (newest version first), by the install script in ~/.local/bin, or
// on the login shell's PATH is found anyway; a version manager's copy wins
// over the inherited PATH's. Nothing anywhere: "" (not installed).
func TestCopilotFindBinaryRichPATH(t *testing.T) {
	t.Run("nvm versions sort by number", func(t *testing.T) {
		home := isolateLookup(t, "")
		executable(t, filepath.Join(home, ".nvm", "versions", "node", "v22.9.0", "bin"))
		newest := executable(t, filepath.Join(home, ".nvm", "versions", "node", "v22.10.0", "bin"))
		t.Setenv("PATH", "/usr/bin:/bin")
		if got := findBinary(); got != newest {
			t.Fatalf("findBinary = %q, want %q", got, newest)
		}
	})
	t.Run("a relative PATH entry is never picked", func(t *testing.T) {
		isolateLookup(t, "")
		t.Chdir(t.TempDir())
		executable(t, "rel")
		t.Setenv("PATH", "rel:/usr/bin:/bin")
		if got := findBinary(); got != "" {
			t.Fatalf("findBinary = %q, want none (relative dir)", got)
		}
	})
	t.Run("inherited PATH still searched beside the login shell's", func(t *testing.T) {
		want := executable(t, filepath.Join(t.TempDir(), "inherited"))
		isolateLookup(t, "/usr/bin:/bin:/opt/acme/login")
		t.Setenv("PATH", "/usr/bin:"+filepath.Dir(want))
		if got := findBinary(); got != want {
			t.Fatalf("findBinary = %q, want %q", got, want)
		}
	})
	t.Run("nothing found", func(t *testing.T) {
		isolateLookup(t, "")
		t.Setenv("PATH", "/usr/bin:/bin")
		if got, _ := (setup{}).Binary(harness.Env{}); got != "" {
			t.Fatalf("Binary = %q, want none", got)
		}
	})
	t.Run("nvm newest wins over the inherited PATH", func(t *testing.T) {
		home := isolateLookup(t, "")
		executable(t, filepath.Join(home, ".nvm", "versions", "node", "v20.0.0", "bin"))
		newest := executable(t, filepath.Join(home, ".nvm", "versions", "node", "v22.0.0", "bin"))
		t.Setenv("PATH", filepath.Dir(executable(t, filepath.Join(t.TempDir(), "stale"))))
		if got, _ := (setup{}).Binary(harness.Env{}); got != newest {
			t.Fatalf("Binary = %q, want %q", got, newest)
		}
	})
	t.Run("install script's ~/.local/bin", func(t *testing.T) {
		home := isolateLookup(t, "")
		want := executable(t, filepath.Join(home, ".local", "bin"))
		t.Setenv("PATH", "/usr/bin:/bin")
		if got := findBinary(); got != want {
			t.Fatalf("findBinary = %q, want %q", got, want)
		}
	})
	t.Run("login shell PATH", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "login")
		want := executable(t, dir)
		isolateLookup(t, "/usr/bin:"+dir)
		t.Setenv("PATH", "/usr/bin:/bin")
		if got := findBinary(); got != want {
			t.Fatalf("findBinary = %q, want %q", got, want)
		}
	})
	t.Run("a non-executable file is no binary", func(t *testing.T) {
		home := isolateLookup(t, "")
		p := executable(t, filepath.Join(home, ".local", "bin"))
		if err := os.Chmod(p, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", "/usr/bin:/bin")
		if got := findBinary(); got != "" {
			t.Fatalf("findBinary = %q, want none", got)
		}
	})
}

// readLoginPATH answers the login shell's PATH; a shell that fails, prints
// nothing or prints the inherited PATH answers "" (the caller keeps it).
func TestCopilotReadLoginPATH(t *testing.T) {
	child := filepath.Join(t.TempDir(), "child")
	t.Cleanup(func() {
		b, _ := os.ReadFile(child)
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	shell := func(body string) string {
		p := filepath.Join(t.TempDir(), "sh")
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	for name, c := range map[string]struct{ body, want string }{
		"login PATH":     {`echo /opt/acme/bin:/usr/bin`, "/opt/acme/bin:/usr/bin"},
		"same as ours":   {`echo /usr/bin:/bin`, ""},
		"fails":          {`exit 1`, ""},
		"prints nothing": {`:`, ""},
		// A process the profile left on stdout does not cost the answer.
		"background child": {"/bin/sleep 600 &\necho $! > '" + child + "'\necho /opt/acme/bin:/usr/bin", "/opt/acme/bin:/usr/bin"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := readLoginPATH(shell(c.body)); got != c.want {
				t.Fatalf("readLoginPATH = %q, want %q", got, c.want)
			}
		})
	}
}

// Under Env.LoginShell the lookup's shell ends with that limit, by its timeout
// or its context, not after Copilot's own harness.LoginShellTimeout; the
// binary is then the one in a well-known folder.
func TestCopilotBinaryKeepsTheCallersLimit(t *testing.T) {
	for name, timeout := range map[string]time.Duration{"timeout": 200 * time.Millisecond, "cancel": time.Hour} {
		t.Run(name, func(t *testing.T) {
			isolateLookup(t, "")
			// The default lookup's shell, without its once-per-process answer.
			loginPATH = func() string { return readLoginPATH(loginShell()) }
			hung := harnesstest.SetHungLoginShell(t)
			want := executable(t, filepath.Join(hung.Dir, ".local", "bin"))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var got string
			start := time.Now()
			done := make(chan struct{})
			go func() {
				defer close(done)
				got, _ = setup{}.Binary(harness.Env{LoginShell: &harness.LoginShellLimit{Ctx: ctx, Timeout: timeout}})
			}()
			if name == "cancel" {
				if err := hung.Started(); err != nil {
					t.Error(err)
				}
				start = time.Now()
				cancel()
			}
			if err := hung.Join(done); err != nil {
				t.Fatal(err)
			}
			if d := time.Since(start); d >= harness.LoginShellTimeout/2 {
				t.Errorf("the lookup ended after %v, not at its limit", d)
			}
			if got != want {
				t.Errorf("Binary = %q, want the fallback %q", got, want)
			}
			if err := hung.Gone(); err != nil {
				t.Error(err)
			}
		})
	}
}

// richPATH's newest-first order of nvm folders, part by part: numbers
// compare as numbers, and at the same position a part that is no number
// sorts after a numeric one ("0-rc" after "0", "x" after "9", "system"
// after "v20"), so it is tried last among its peers.
func TestCopilotCompareNodeVersions(t *testing.T) {
	names := []string{"v22.9.0", "system", "v22.x", "v22.10.0", "v20.18.1", "v22.10.0-rc"}
	slices.SortFunc(names, func(a, b string) int { return compareNodeVersions(b, a) })
	want := []string{"v22.10.0", "v22.10.0-rc", "v22.9.0", "v22.x", "v20.18.1", "system"}
	if !slices.Equal(names, want) {
		t.Fatalf("newest first = %v; want %v", names, want)
	}
}
