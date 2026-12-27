package copilot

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

// stderrMarker is a line no state, log or error of the probe may carry.
const stderrMarker = "stderr-marker-7f3a: failed to list remote sessions"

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

// captureLog sends the standard logger to a buffer for the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return &buf
}

// TestCopilotAuthStatusProbe: the probe's exit is the state. Exit 0 is
// signed in; every other exit is unknown (C0 0.5 saw no signed-out answer,
// so none maps to signed out), whatever stderr says; a hang is unknown
// once the injected timeout passes, and every process of the fake's group,
// its child included, has exited; no binary is not installed. The probe's argv is the captured one,
// and stderr never reaches a log.
func TestCopilotAuthStatusProbe(t *testing.T) {
	logs := captureLog(t)
	prev := probeTimeout
	t.Cleanup(func() { probeTimeout = prev })

	for _, c := range []struct {
		name string
		fake copilottest.Fake
		want harness.AuthState
	}{
		{"signed in", copilottest.Fake{Exit: 0}, harness.AuthSignedIn},
		{"offline", copilottest.Fake{Exit: 1, Stderr: stderrMarker}, harness.AuthUnknown},
		{"auth-looking error", copilottest.Fake{Exit: 1, Stderr: "Error: not logged in. " + stderrMarker}, harness.AuthUnknown},
		{"other exit", copilottest.Fake{Exit: 2, Stderr: stderrMarker}, harness.AuthUnknown},
		{"hang", copilottest.Fake{Hang: true, Stderr: stderrMarker}, harness.AuthUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			probeTimeout = time.Hour
			if c.fake.Hang {
				// Injected: the fake hangs, so the probe ends at this
				// timeout and nothing else.
				probeTimeout = 200 * time.Millisecond
			}
			bin := copilottest.Write(t, c.fake, c.fake.Hang)
			got := setup{}.AuthStatus(context.Background(), envWith(bin.Path))
			if got != c.want {
				t.Fatalf("AuthStatus = %q, want %q", got, c.want)
			}
			if strings.Contains(string(got), "stderr-marker") {
				t.Fatalf("state carries stderr: %q", got)
			}
			if c.fake.Hang {
				// The probe is back, so the fake is dead or never ran:
				// Release makes Started answer at once either way.
				bin.Release()
				if _, err := bin.Started(); err != nil {
					// Killed before its first line: nothing more to check.
					t.Logf("fake killed before it started: %v", err)
					return
				}
				if err := bin.Exited(); err != nil {
					t.Fatal(err)
				}
			}
			want := append([]string(nil), probeArgs...)
			if args := bin.Args(t); !slices.Equal(args, want) {
				t.Fatalf("argv = %q, want %q", args, want)
			}
		})
	}
	t.Run("not installed", func(t *testing.T) {
		if got := (setup{}).AuthStatus(context.Background(), envWith("")); got != harness.AuthNotInstalled {
			t.Fatalf("AuthStatus = %q, want %q", got, harness.AuthNotInstalled)
		}
	})
	if strings.Contains(logs.String(), "stderr-marker") {
		t.Fatalf("stderr reached the log: %q", logs.String())
	}
}

// TestCopilotAuthStatusProbeCancel: the host closing mid-probe (ctx
// cancelled) ends the probe as unknown and kills the fake's whole process
// group, child included. The fake starts on a named pipe the test holds,
// so the cancel lands on a running probe and the group's death is read
// from the pipe's EOF, with no wall-clock wait.
func TestCopilotAuthStatusProbeCancel(t *testing.T) {
	prev := probeTimeout
	probeTimeout = time.Hour
	t.Cleanup(func() { probeTimeout = prev })

	bin := copilottest.Write(t, copilottest.Fake{Hang: true}, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan error, 1)
	go func() {
		_, err := bin.Started()
		started <- err
		cancel()
	}()
	got := (setup{}).AuthStatus(ctx, envWith(bin.Path))
	// A probe back before the fake started (it failed to run) must not
	// leave the watcher waiting: Release answers it.
	bin.Release()
	if err := <-started; err != nil {
		t.Fatalf("the probe returned %q before the fake started: %v", got, err)
	}
	if got != harness.AuthUnknown {
		t.Fatalf("AuthStatus = %q, want %q", got, harness.AuthUnknown)
	}
	// EOF on the fake's pipe: the fake and its child have both exited.
	if err := bin.Exited(); err != nil {
		t.Fatal(err)
	}
}

// TestCopilotBinaryOverride: agents.copilot.path wins over the lookup when
// it names a file; a path to no file falls back to the lookup, and with no
// lookup hit the binary is not found ("", reads as not installed).
func TestCopilotBinaryOverride(t *testing.T) {
	pinned := copilottest.Write(t, copilottest.Fake{}, false).Path
	onPath := copilottest.Write(t, copilottest.Fake{}, false).Path
	isolateLookup(t, "")
	t.Setenv("PATH", filepath.Dir(onPath))
	cfg := func(p string) *config.Config {
		return &config.Config{Agents: map[string]config.AgentConfig{string(ID): {Path: p}}}
	}
	missing := filepath.Join(t.TempDir(), "copilot")

	for _, c := range []struct {
		name string
		e    harness.Env
		want string
	}{
		{"config wins over PATH", harness.Env{Config: cfg(pinned)}, pinned},
		{"no config: PATH", harness.Env{}, onPath},
		{"config names no file: PATH", harness.Env{Config: cfg(missing)}, onPath},
		{"config names a folder: PATH", harness.Env{Config: cfg(filepath.Dir(pinned))}, onPath},
		{"config names no file, nothing found", func() harness.Env {
			e := envWith("")
			e.Config = cfg(missing)
			return e
		}(), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			path, b := setup{}.Binary(c.e)
			if path != c.want || b != "copilot" {
				t.Fatalf("Binary = (%q, %q), want (%q, %q)", path, b, c.want, "copilot")
			}
		})
	}
	t.Run("relative config path is made absolute", func(t *testing.T) {
		t.Chdir(filepath.Dir(pinned))
		path, _ := setup{}.Binary(harness.Env{Config: cfg("copilot")})
		if path != pinned {
			t.Fatalf("Binary = %q, want %q", path, pinned)
		}
		// The probe runs in another folder: the absolute path still runs it.
		if got := (setup{}).AuthStatus(context.Background(), harness.Env{Config: cfg("copilot")}); got != harness.AuthSignedIn {
			t.Fatalf("AuthStatus = %q, want %q", got, harness.AuthSignedIn)
		}
	})
	if _, err := os.Stat(missing); err == nil {
		t.Fatal("the missing path exists")
	}
	if got := (setup{}).AuthStatus(context.Background(), func() harness.Env {
		e := envWith("")
		e.Config = cfg(missing)
		return e
	}()); got != harness.AuthNotInstalled {
		t.Fatalf("AuthStatus with no binary = %q, want %q", got, harness.AuthNotInstalled)
	}
}
