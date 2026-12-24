package copilot

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"watchtower/internal/fsutil"
	"watchtower/internal/providers"
)

// writesSession makes each launch of f write the folder of session id.
func (f *fakeCopilot) writesSession(t *testing.T, id string) {
	t.Helper()
	if err := os.WriteFile(f.sid, []byte(id), 0o600); err != nil {
		t.Fatal(err)
	}
}

func plantSession(t *testing.T, home, id string) {
	t.Helper()
	dir := filepath.Join(home, sessionStateDir, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte("prompt"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func wantSessions(t *testing.T, home string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(home, sessionStateDir))
	if err != nil {
		t.Fatal(err) // also when no launch wrote one: the test would prove nothing
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if !slices.Equal(got, want) {
		t.Errorf("sessions left %q, want %q", got, want)
	}
}

// Another live call keeps the sweep away, so what goes is the call's own.
func TestCopilotRemovesOwnSessionBesideALiveCall(t *testing.T) {
	for name, fake := range map[string]func(*testing.T) *fakeCopilot{
		"answered": func(t *testing.T) *fakeCopilot { f, _ := scripted(t, nil); return f },
		"failed": func(t *testing.T) *fakeCopilot {
			f, _ := scripted(t, map[string]string{"session/prompt": rpcError("no")})
			return f
		},
		"crashed": func(t *testing.T) *fakeCopilot { return kitFake(t, "crash") },
	} {
		t.Run(name, func(t *testing.T) {
			f := fake(t)
			f.writesSession(t, "s")
			home, err := backgroundHome(NewClient("", "", f.cfg).env)
			if err != nil {
				t.Fatal(err)
			}
			live, err := leaseSessions(ctxFor(t), home)
			if err != nil {
				t.Fatal(err)
			}
			plantSession(t, home, "live")
			plantSession(t, f.home, "owner")
			_, err = generateOn(t, f)
			if (err == nil) != (name == "answered") {
				t.Fatalf("Generate: %v", err)
			}
			wantSessions(t, home, "live")

			// The live call's process is killed: its lock goes, its folder
			// stays until the next call.
			live.unlock()
			_, _ = generateOn(t, f)
			wantSessions(t, home)
			wantSessions(t, f.home, "owner")
		})
	}
}

// A call holds the lease while it runs, and a cancel removes its session.
func TestCopilotCancelRemovesSession(t *testing.T) {
	f := kitFake(t, "hang")
	f.writesSession(t, "s")
	calls := ledger(t)
	c := NewClient("auto", "", f.cfg)
	c.SetBackground()
	ctx, cancel := context.WithCancel(ctxFor(t))
	defer cancel()
	chunks, errs, _ := c.Query(ctx, "", "hi", "")
	<-chunks
	wantSessions(t, f.privateHome(), "s")
	sweepSessions(f.privateHome())
	wantSessions(t, f.privateHome(), "s")
	cancel()
	if got := failureOf(t, <-errs); got.Category != providers.Cancelled {
		t.Errorf("category %q", got.Category)
	}
	wantSessions(t, f.privateHome())
	if got := calls(); len(got) != 1 || got[0].OK || !got[0].Estimated || got[0].Output == 0 {
		t.Errorf("ledger %+v, want one failed, estimated row", got)
	}
}

// The id of a session that never opened is unknown: the last call sweeps it.
func TestCopilotRemovesSessionWithoutID(t *testing.T) {
	f, _ := scripted(t, map[string]string{"session/new": rpcError("no")})
	f.writesSession(t, "unknown")
	if _, err := generateOn(t, f); err == nil {
		t.Fatal("no error")
	}
	wantSessions(t, f.privateHome())
}

func TestCopilotOwnerSessionsStay(t *testing.T) {
	f, _ := scripted(t, nil)
	f.writesSession(t, "s")
	if _, _, err := NewClient("auto", "", f.cfg).QuerySync(ctxFor(t), "", "hi", ""); err != nil {
		t.Fatal(err)
	}
	wantSessions(t, f.home, "s")
}

// envLeaseHome makes this test binary a Watchtower that dies in a call.
const envLeaseHome = "WT_TEST_LEASE_HOME"

func TestCopilotSweepsAfterAKilledProcess(t *testing.T) {
	if home := os.Getenv(envLeaseHome); home != "" {
		if _, err := leaseSessions(context.Background(), home); err != nil {
			t.Fatal(err)
		}
		_, _ = os.Stdout.WriteString("leased\n")
		_, _ = os.Stdin.Read(make([]byte, 1)) // until killed, or the parent is gone
		return
	}
	f, _ := scripted(t, nil)
	home, err := backgroundHome(NewClient("", "", f.cfg).env)
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(os.Args[0], "-test.run=^TestCopilotSweepsAfterAKilledProcess$")
	child.Env = append(os.Environ(), envLeaseHome+"="+home)
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }()
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	kill := func() { _ = child.Process.Kill(); _ = child.Wait() }
	t.Cleanup(kill)
	if line, err := bufio.NewReader(stdout).ReadString('\n'); line != "leased\n" {
		t.Fatalf("child said %q, %v", line, err)
	}
	plantSession(t, home, "theirs")
	if _, err := generateOn(t, f); err != nil {
		t.Fatal(err)
	}
	wantSessions(t, home, "theirs")
	kill()
	if _, err := generateOn(t, f); err != nil {
		t.Fatal(err)
	}
	wantSessions(t, home)
}

func TestCopilotSessionRemovalFollowsNoLink(t *testing.T) {
	outside := t.TempDir()
	plantSession(t, outside, "owner")
	theirs := filepath.Join(outside, sessionStateDir)

	t.Run("session", func(t *testing.T) {
		home := t.TempDir()
		plantSession(t, home, "real")
		for link, target := range map[string]string{"link": theirs, "real/link": theirs} {
			if err := os.Symlink(target, filepath.Join(home, sessionStateDir, link)); err != nil {
				t.Fatal(err)
			}
		}
		sweepSessions(home)
		wantSessions(t, home)
		wantSessions(t, outside, "owner")
	})
	t.Run("session-state", func(t *testing.T) {
		home := t.TempDir()
		if err := os.Symlink(theirs, filepath.Join(home, sessionStateDir)); err != nil {
			t.Fatal(err)
		}
		sweepSessions(home)
		(&sessionLease{home: home}).remove("owner")
		wantSessions(t, outside, "owner")
	})
	t.Run("home", func(t *testing.T) {
		f, _ := scripted(t, nil)
		plantSession(t, f.home, "owner")
		if err := os.MkdirAll(filepath.Dir(f.privateHome()), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(f.home, f.privateHome()); err != nil {
			t.Fatal(err)
		}
		_, err := generateOn(t, f)
		if got := failureOf(t, err); got.Category != providers.Capability || len(f.launches(t)) != 0 {
			t.Errorf("category %q, launches %q", got.Category, f.launches(t))
		}
		sweepSessions(f.privateHome())
		wantSessions(t, f.home, "owner")
	})
	t.Run("id", func(t *testing.T) {
		home := t.TempDir()
		plantSession(t, home, "a")
		for _, id := range []string{"", ".", "..", "../" + sessionStateDir, "a/events.jsonl", "/a"} {
			(&sessionLease{home: home}).remove(id)
		}
		if _, err := os.Stat(filepath.Join(home, sessionStateDir, "a", "events.jsonl")); err != nil {
			t.Error(err)
		}
	})
}

// A cancelled wait for the lease starts nothing.
func TestCopilotNoCallWithoutALease(t *testing.T) {
	f, _ := scripted(t, nil)
	home, err := backgroundHome(NewClient("", "", f.cfg).env)
	if err != nil {
		t.Fatal(err)
	}
	unlock, _, err := fsutil.TryLockFile(sessionLockPath(home))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(ctxFor(t), 100*time.Millisecond)
	defer cancel()
	_, _, _, err = NewGenerator("", "", f.cfg).Generate(ctx, "", "hi", "")
	if got := failureOf(t, err); !errors.Is(got, context.DeadlineExceeded) {
		t.Errorf("no free lease: %q %v, want the deadline", got.Category, got)
	}
	unlock()
	if err := os.Remove(sessionLockPath(home)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sessionLockPath(home), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err = generateOn(t, f); failureOf(t, err).Category != providers.Capability {
		t.Errorf("unusable lock: %v", err)
	}
	if got := f.launches(t); len(got) != 0 {
		t.Errorf("launches %q", got)
	}
}

// TestCopilotEveryCallIsInTheLedger: one row per call, however it ends and
// whichever way in (LLMUSAGE-01).
func TestCopilotEveryCallIsInTheLedger(t *testing.T) {
	ways := map[string]func(context.Context, *fakeCopilot) error{
		"Generate": func(ctx context.Context, f *fakeCopilot) error {
			_, _, _, err := NewGenerator("m", "m", f.cfg).Generate(ctx, "", "hi", "")
			return err
		},
		"QuerySync": func(ctx context.Context, f *fakeCopilot) error {
			_, _, err := NewClient("m", "", f.cfg).QuerySync(ctx, "", "hi", "")
			return err
		},
		"Query": func(ctx context.Context, f *fakeCopilot) error {
			chunks, errs, _ := NewClient("m", "", f.cfg).Query(ctx, "", "hi", "")
			for range chunks {
			}
			return <-errs
		},
	}
	ends := map[string]func(*testing.T) *fakeCopilot{
		"ok": func(t *testing.T) *fakeCopilot { return kitFake(t, "usage") },
		"failed": func(t *testing.T) *fakeCopilot {
			f, _ := scripted(t, map[string]string{"session/prompt": rpcError("no")})
			return f
		},
		"crashed":   func(t *testing.T) *fakeCopilot { return kitFake(t, "crash") },
		"cancelled": func(t *testing.T) *fakeCopilot { return kitFake(t, "hang") },
	}
	for end, fake := range ends {
		for way, call := range ways {
			t.Run(end+"/"+way, func(t *testing.T) {
				f := fake(t)
				calls := ledger(t)
				ctx := ctxFor(t)
				if end == "cancelled" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					defer cancel()
					defer time.AfterFunc(2*time.Second, cancel).Stop()
				}
				err := call(ctx, f)
				if (err == nil) != (end == "ok") {
					t.Fatalf("error %v", err)
				}
				got := calls()
				if len(got) != 1 || got[0].OK != (end == "ok") || got[0].Provider != string(ID) || got[0].Model != "m" {
					t.Fatalf("ledger %+v, want one row", got)
				}
				if end != "ok" && got[0].EstCostUSD != nil {
					t.Error("a price nobody gave")
				}
			})
		}
	}
}
