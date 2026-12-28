package agy

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/harness/copilot/copilottest"
)

// envWith is an Env whose lookup finds bin ("" finds nothing).
func envWith(bin string) harness.Env {
	return harness.Env{Overrides: map[harness.ID]harness.Override{ID: {
		Binary: func() (string, error) {
			if bin == "" {
				return "", errors.New("not found")
			}
			return bin, nil
		},
	}}}
}

func cfg(path string) *config.Config {
	return &config.Config{Agents: map[string]config.AgentConfig{string(ID): {Path: path}}}
}

func setTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	prev := authStatusTimeout
	authStatusTimeout = d
	t.Cleanup(func() { authStatusTimeout = prev })
}

// writeAgy writes an executable named agy with the script body into dir.
func writeAgy(t *testing.T, dir, body string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "agy")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// isolateLookup points every folder the lookup reads into temp folders.
func isolateLookup(t *testing.T) (home string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "")
	prev := systemBinDirs
	systemBinDirs = nil
	t.Cleanup(func() { systemBinDirs = prev })
	return home
}

// The exit code is the state: 0 signed in, 1 signed out, anything else
// unknown.
func TestAgyAuthStatus(t *testing.T) {
	setTimeout(t, time.Hour)
	for _, c := range []struct {
		name string
		exit int
		want harness.AuthState
	}{
		{"signed in", 0, harness.AuthSignedIn},
		{"signed out", 1, harness.AuthSignedOut},
		{"other exit", 2, harness.AuthUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			bin := copilottest.Write(t, copilottest.Fake{Exit: c.exit}, false)
			if got := (setup{}).AuthStatus(context.Background(), envWith(bin.Path)); got != c.want {
				t.Fatalf("AuthStatus = %q, want %q", got, c.want)
			}
			if args := bin.Args(t); !slices.Equal(args, []string{"login", "--status"}) {
				t.Fatalf("argv = %q", args)
			}
		})
	}
	t.Run("not installed", func(t *testing.T) {
		if got := (setup{}).AuthStatus(context.Background(), envWith("")); got != harness.AuthNotInstalled {
			t.Fatalf("AuthStatus = %q", got)
		}
	})
	t.Run("does not start", func(t *testing.T) {
		if got := (setup{}).AuthStatus(context.Background(), envWith(filepath.Join(t.TempDir(), "agy"))); got != harness.AuthUnknown {
			t.Fatalf("AuthStatus = %q", got)
		}
	})
	t.Run("killed by a signal", func(t *testing.T) {
		bin := writeAgy(t, t.TempDir(), "kill -9 $$")
		if got := (setup{}).AuthStatus(context.Background(), envWith(bin)); got != harness.AuthUnknown {
			t.Fatalf("AuthStatus = %q", got)
		}
	})
}

// The answer names the owner's account: none of it reaches the state or a
// log, and its words do not outweigh the exit code.
func TestAgyAuthStatusDropsOutput(t *testing.T) {
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	bin := writeAgy(t, t.TempDir(), `echo "Signed in as user@example.com"; echo user@example.com >&2; exit 1`)
	if got := (setup{}).AuthStatus(context.Background(), envWith(bin)); got != harness.AuthSignedOut {
		t.Fatalf("AuthStatus = %q", got)
	}
	if strings.Contains(logs.String(), "user@") {
		t.Fatal("the output reached the log")
	}
}

// expired is a context whose deadline passes when done closes.
type expired struct {
	context.Context
	done chan struct{}
}

func (e expired) Done() <-chan struct{} { return e.done }
func (e expired) Err() error {
	select {
	case <-e.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// The probe is bounded by authStatusTimeout.
func TestAgyAuthStatusTimeoutBound(t *testing.T) {
	setTimeout(t, 0)
	ctx, cancel := withProbeTimeout(context.Background())
	defer cancel()
	if err := ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a zero timeout leaves Err = %v", err)
	}
}

// releaseStalled releases bin when it has not started within a generous
// bound, so a fake that stalls fails the test instead of hanging it.
func releaseStalled(t *testing.T, bin *copilottest.Bin) {
	t.Helper()
	timer := time.AfterFunc(30*time.Second, bin.Release)
	t.Cleanup(func() { timer.Stop() })
}

// A hung probe is unknown once the timeout passes, and its whole process
// group, child included, is gone. The deadline passes only once the fake
// has started; one that never starts fails the test.
func TestAgyAuthStatusTimeout(t *testing.T) {
	bin := copilottest.Write(t, copilottest.Fake{Hang: true}, true)
	releaseStalled(t, bin)
	started := make(chan error, 1)
	bounded := false
	prev := withProbeTimeout
	t.Cleanup(func() { withProbeTimeout = prev })
	withProbeTimeout = func(ctx context.Context) (context.Context, context.CancelFunc) {
		bounded = true
		e := expired{Context: ctx, done: make(chan struct{})}
		go func() {
			_, err := bin.Started()
			started <- err
			close(e.done)
		}()
		return e, func() {}
	}
	got := (setup{}).AuthStatus(context.Background(), envWith(bin.Path))
	bin.Release()
	if !bounded {
		t.Fatal("the probe asked for no timeout")
	}
	if err := <-started; err != nil {
		t.Fatalf("the probe returned %q before the fake started: %v", got, err)
	}
	if got != harness.AuthUnknown {
		t.Fatalf("AuthStatus = %q", got)
	}
	if err := bin.Exited(); err != nil {
		t.Fatal(err)
	}
}

// The host closing mid-probe ends it as unknown and kills the whole group,
// child included; the pipe's EOF proves it with no wall-clock wait.
func TestAgyAuthStatusCancel(t *testing.T) {
	setTimeout(t, time.Hour)
	bin := copilottest.Write(t, copilottest.Fake{Hang: true}, true)
	releaseStalled(t, bin)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan error, 1)
	go func() {
		_, err := bin.Started()
		started <- err
		cancel()
	}()
	got := (setup{}).AuthStatus(ctx, envWith(bin.Path))
	bin.Release()
	if err := <-started; err != nil {
		t.Fatalf("the probe returned %q before the fake started: %v", got, err)
	}
	if got != harness.AuthUnknown {
		t.Fatalf("AuthStatus = %q", got)
	}
	if err := bin.Exited(); err != nil {
		t.Fatal(err)
	}
}

// agents.agy.path wins over the lookup when it names a file, one that
// cannot be executed reads as not installed, and a folder or a missing file
// falls back to the lookup. One that cannot be looked at is not replaced by
// another binary either.
func TestAgyBinaryPrefersConfigPath(t *testing.T) {
	isolateLookup(t)
	pinned := writeAgy(t, t.TempDir(), "exit 0")
	onPath := writeAgy(t, t.TempDir(), "exit 0")
	t.Setenv("PATH", filepath.Dir(onPath))
	notExec := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(notExec, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, path, want string }{
		{"a file", pinned, pinned},
		{"not executable", notExec, ""},
		{"a folder", filepath.Dir(pinned), onPath},
		{"missing", filepath.Join(t.TempDir(), "agy"), onPath},
		{"below a plain file", filepath.Join(notExec, "agy"), onPath},
		{"empty", "", onPath},
	} {
		t.Run(c.name, func(t *testing.T) {
			if p, b := (setup{}).Binary(harness.Env{Config: cfg(c.path)}); p != c.want || b != "agy" {
				t.Fatalf("Binary = (%q, %q), want (%q, agy)", p, b, c.want)
			}
		})
	}
	t.Run("unreadable folder", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads a mode-000 folder")
		}
		locked := writeAgy(t, t.TempDir(), "exit 0")
		dir := filepath.Dir(locked)
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		if p, b := (setup{}).Binary(harness.Env{Config: cfg(locked)}); p != "" || b != "agy" {
			t.Fatalf("Binary = (%q, %q), want none", p, b)
		}
	})
	t.Run("relative", func(t *testing.T) {
		t.Chdir(filepath.Dir(pinned))
		e := harness.Env{Config: cfg("agy")}
		p, _ := setup{}.Binary(e)
		if !filepath.IsAbs(p) {
			t.Fatalf("Binary = %q, want an absolute path", p)
		}
		if got := (setup{}).AuthStatus(context.Background(), e); got != harness.AuthSignedIn {
			t.Fatalf("AuthStatus = %q: the probe did not run the file from its own folder", got)
		}
	})
}

// The lookup: ~/.local/bin first, then PATH; never a relative PATH entry,
// a folder or a file that cannot be executed.
func TestAgyFindBinary(t *testing.T) {
	home := isolateLookup(t)
	if p := findBinary(); p != "" {
		t.Fatalf("found %q in empty folders", p)
	}
	rel := t.TempDir()
	writeAgy(t, filepath.Join(rel, "bin"), "")
	t.Chdir(rel)
	folder := t.TempDir()
	if err := os.Mkdir(filepath.Join(folder, "agy"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "bin:"+folder)
	if p := findBinary(); p != "" {
		t.Fatalf("found %q", p)
	}
	onPath := writeAgy(t, t.TempDir(), "")
	t.Setenv("PATH", "bin:"+folder+":"+filepath.Dir(onPath))
	if p := findBinary(); p != onPath {
		t.Fatalf("found %q, want %q", p, onPath)
	}
	local := writeAgy(t, filepath.Join(home, ".local", "bin"), "")
	if p := findBinary(); p != local {
		t.Fatalf("found %q, want the installer's %q", p, local)
	}
}

func TestAgyInstallAndLogin(t *testing.T) {
	want := harness.Install{Native: "curl -fsSL https://antigravity.google/cli/install.sh | bash"}
	if got := (setup{}).InstallRecipe(); got != want {
		t.Errorf("InstallRecipe = %+v", got)
	}
	if got := (setup{}).LoginArgv(); !slices.Equal(got, []string{"agy", "login"}) {
		t.Errorf("LoginArgv = %q", got)
	}
}
