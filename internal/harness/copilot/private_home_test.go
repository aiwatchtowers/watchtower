package copilot

import (
	"bufio"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// plantHome puts a home with a prompt in it into dir.
func plantHome(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "session-state", "s"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"session-state/s/events.jsonl", "session-store.db"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("prompt"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// wantHomes checks the names in dir.
func wantHomes(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s has %q, want %q", filepath.Base(dir), got, want)
	}
}

func heldHome(t *testing.T, f *fakeCopilot) *callHome {
	t.Helper()
	h, err := newCallHome(harness.Env{Config: f.cfg}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// Every role runs in a home of its own, the chat and the owner's query too.
func TestCopilotEveryRoleGetsAFreshPrivateHome(t *testing.T) {
	f, _ := scripted(t, nil)
	f.writesHome(t)
	plain, noMCP := NewClient("auto", "", f.cfg), NewClient("auto", "x.db", f.cfg)
	noMCP.SetNoMCPServers()
	background := aiconsent.WithAdmitted(ctxFor(t), "phase:digests")
	roles := map[string]func() error{
		"owner's query": func() error { _, _, err := plain.QuerySync(ctxFor(t), "", "hi", ""); return err },
		"chat": func() error {
			c := NewClient("auto", "x.db", f.cfg)
			c.EmitToolEvents()
			chunks, errs, _ := c.Query(ctxFor(t), "", "hi", "")
			for range chunks {
			}
			return <-errs
		},
		"no mcp":     func() error { _, _, err := noMCP.QuerySync(ctxFor(t), "", "hi", ""); return err },
		"background": func() error { _, _, err := plain.QuerySync(background, "", "hi", ""); return err },
		"generator":  func() error { _, err := generateOn(t, f); return err },
	}
	for name, run := range roles {
		if err := run(); err != nil {
			t.Fatal(name, logredact.Full(err))
		}
	}
	seen := map[string]bool{}
	for _, l := range f.launches(t) {
		home := homeOf(l)
		if filepath.Dir(home) != f.privateHome() || seen[home] {
			t.Errorf("launch %q, want a new folder of the private one", l)
		}
		seen[home] = true
	}
	if len(seen) != len(roles) {
		t.Errorf("%d homes for %d calls", len(seen), len(roles))
	}
	wantHomes(t, f.privateHome())
	wantHomes(t, f.home)
}

// However a call ends, nothing of its home is left: the prompt is in the
// session folder, in the database and in the database's log.
func TestCopilotNoPromptIsLeftInThePrivateHome(t *testing.T) {
	for name, fake := range map[string]func(*testing.T) *fakeCopilot{
		"answered": func(t *testing.T) *fakeCopilot { f, _ := scripted(t, nil); return f },
		"no session": func(t *testing.T) *fakeCopilot {
			f, _ := scripted(t, map[string]string{"session/new": rpcError("no")})
			return f
		},
		"failed": func(t *testing.T) *fakeCopilot {
			f, _ := scripted(t, map[string]string{"session/prompt": rpcError("no")})
			return f
		},
		"crashed": func(t *testing.T) *fakeCopilot { return kitFake(t, "crash") },
	} {
		t.Run(name, func(t *testing.T) {
			f := fake(t)
			f.writesHome(t)
			live := heldHome(t, f)
			plantHome(t, live.path)
			plantHome(t, f.home)
			_, err := generateOn(t, f)
			if (err == nil) != (name == "answered") {
				t.Fatalf("Generate: %v", err)
			}
			if len(f.launches(t)) != 1 {
				t.Fatal("no launch: the test would prove nothing")
			}
			wantHomes(t, f.privateHome(), live.name)
			wantHomes(t, live.path, "session-state", "session-store.db")

			// The live call's process is killed: its lock goes, and the next
			// call removes its folder.
			_ = live.held.Close()
			_, _ = generateOn(t, f)
			wantHomes(t, f.privateHome())
			wantHomes(t, f.home, "session-state", "session-store.db")
		})
	}
}

func TestCopilotCancelRemovesTheHome(t *testing.T) {
	f := kitFake(t, "hang")
	f.writesHome(t)
	calls := ledger(t)
	ctx, cancel := context.WithCancel(ctxFor(t))
	defer cancel()
	chunks, errs, _ := NewClient("auto", "", f.cfg).Query(ctx, "", "hi", "")
	<-chunks
	home := homeOf(f.launches(t)[0])
	wantHomes(t, home, "session-state", "session-store.db", "session-store.db-wal")
	heldHome(t, f).remove() // another call sweeps, but not a live home
	wantHomes(t, f.privateHome(), filepath.Base(home))
	cancel()
	if got := failureOf(t, <-errs); got.Category != providers.Cancelled {
		t.Errorf("category %q", got.Category)
	}
	wantHomes(t, f.privateHome())
	if got := calls(); len(got) != 1 || got[0].OK || !got[0].Estimated || got[0].Output == 0 {
		t.Errorf("ledger %+v, want one failed, estimated row", got)
	}
}

// A call cancelled before it starts leaves nothing: no home, no lock.
func TestCopilotCancelledBeforeTheStart(t *testing.T) {
	f, _ := scripted(t, nil)
	ctx, cancel := context.WithCancel(ctxFor(t))
	cancel()
	_, _, _, err := NewGenerator("", "", f.cfg).Generate(ctx, "", "hi", "")
	if got := failureOf(t, err); got.Category != providers.Cancelled || len(f.launches(t)) != 0 {
		t.Errorf("category %q, launches %q", got.Category, f.launches(t))
	}
	wantHomes(t, f.privateHome())
}

// envHoldHome makes this test binary a Watchtower that dies in a call.
const envHoldHome = "WT_TEST_HOLD_HOME"

func TestCopilotSweepsAfterAKilledProcess(t *testing.T) {
	if os.Getenv(envHoldHome) != "" {
		h, err := newCallHome(harness.Env{Config: &config.Config{ActiveWorkspace: "acme"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		plantHome(t, h.path)
		_, _ = os.Stdout.WriteString(h.name + "\n")
		_, _ = os.Stdin.Read(make([]byte, 1)) // until killed, or the parent is gone
		return
	}
	f, _ := scripted(t, nil)
	child := exec.Command(os.Args[0], "-test.run=^TestCopilotSweepsAfterAKilledProcess$")
	child.Env = append(os.Environ(), envHoldHome+"=1")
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
	line, err := bufio.NewReader(stdout).ReadString('\n')
	theirs := strings.TrimSpace(line)
	if err != nil || theirs == "" {
		t.Fatalf("child said %q, %v", line, err)
	}
	if _, err := generateOn(t, f); err != nil {
		t.Fatal(err)
	}
	wantHomes(t, f.privateHome(), theirs)
	kill()
	if _, err := generateOn(t, f); err != nil {
		t.Fatal(err)
	}
	wantHomes(t, f.privateHome())
}

// A sweep removes a link, never what it leads to.
func TestCopilotSweepFollowsNoLink(t *testing.T) {
	f, _ := scripted(t, nil)
	outside := t.TempDir()
	plantHome(t, outside)
	dead := filepath.Join(f.privateHome(), "dead")
	if err := os.MkdirAll(dead, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{filepath.Join(f.privateHome(), "link"), filepath.Join(dead, "link")} {
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(f.privateHome(), "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := generateOn(t, f); err != nil {
		t.Fatal(err)
	}
	wantHomes(t, f.privateHome())
	wantHomes(t, outside, "session-state", "session-store.db")
}

// os.OpenRoot follows a link at its own path, and the folder can be swapped
// just before it: what opens must be the real folder at that path.
func TestCopilotOpensOnlyTheRealFolder(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	if root, err := openRealDir(dir); err != nil {
		t.Fatal(err)
	} else {
		defer func() { _ = root.Close() }()
		if err := os.Rename(dir, dir+"-old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if sameDir(root, dir) == nil {
			t.Error("a replaced folder passed")
		}
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if root, err := openRealDir(link); err == nil {
		_ = root.Close()
		t.Error("a link was opened")
	}
}

// Two sweeps and a new home at the same time: a call never gets a folder that
// another one removes.
func TestCopilotHomesInParallel(t *testing.T) {
	f, _ := scripted(t, nil)
	done := make(chan error)
	const calls, rounds = 8, 20
	for range calls {
		go func() {
			for range rounds {
				h, err := newCallHome(harness.Env{Config: f.cfg}, nil)
				if err != nil {
					done <- err
					return
				}
				err = os.WriteFile(filepath.Join(h.path, "x"), nil, 0o600)
				h.remove()
				if err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
	}
	for range calls {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	wantHomes(t, f.privateHome())
}

// The private folder must not be, hold or lie in the owner's Copilot home:
// the sweep would delete the owner's sessions.
func TestCopilotRefusesAHomeOfTheOwner(t *testing.T) {
	link := func(t *testing.T, to, at string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
	}
	for name, setUp := range map[string]func(t *testing.T, f *fakeCopilot) (owner string){
		"a link in its place": func(t *testing.T, f *fakeCopilot) string {
			link(t, f.home, f.privateHome())
			return f.home
		},
		"a linked parent": func(t *testing.T, f *fakeCopilot) string {
			link(t, f.home, filepath.Dir(f.privateHome()))
			return filepath.Join(f.home, "copilot-home")
		},
		"COPILOT_HOME is it": func(t *testing.T, f *fakeCopilot) string {
			t.Setenv(homeVar, f.privateHome())
			return f.privateHome()
		},
		"COPILOT_HOME is in it": func(t *testing.T, f *fakeCopilot) string {
			t.Setenv(homeVar, filepath.Join(f.privateHome(), "mine"))
			return filepath.Join(f.privateHome(), "mine")
		},
		"COPILOT_HOME links to it": func(t *testing.T, f *fakeCopilot) string {
			at := filepath.Join(t.TempDir(), "home")
			link(t, f.privateHome(), at)
			t.Setenv(homeVar, at)
			return f.privateHome()
		},
		"another case": func(t *testing.T, f *fakeCopilot) string {
			t.Setenv(homeVar, strings.ToUpper(f.privateHome()))
			return f.privateHome()
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := scripted(t, nil)
			owner := setUp(t, f)
			plantHome(t, owner)
			_, err := generateOn(t, f)
			if got := failureOf(t, err); got.Category != providers.Capability || !errors.Is(err, ErrIsolationUnavailable) || len(f.launches(t)) != 0 {
				t.Errorf("%s %v, launches %q", got.Category, err, f.launches(t))
			}
			if _, err := os.Stat(filepath.Join(owner, "session-state", "s", "events.jsonl")); err != nil {
				t.Error("the owner's session is gone")
			}
		})
	}
	t.Run("in the call's own environment", func(t *testing.T) {
		f, _ := scripted(t, nil)
		c := NewClient("auto", "", f.cfg)
		c.SetChildEnv(append(os.Environ(), homeVar+"="+f.privateHome()))
		_, _, err := c.QuerySync(ctxFor(t), "", "hi", "")
		if !errors.Is(err, ErrIsolationUnavailable) {
			t.Error(err)
		}
	})
}

// The connection test needs no workspace and leaves nothing.
func TestCopilotConnectionTestHasAThrowAwayHome(t *testing.T) {
	for name, fake := range map[string]func(*testing.T) *fakeCopilot{
		"answered": func(t *testing.T) *fakeCopilot { f, _ := scripted(t, nil); return f },
		"failed": func(t *testing.T) *fakeCopilot {
			f, _ := scripted(t, map[string]string{"session/prompt": rpcError("no")})
			return f
		},
		"cancelled": func(t *testing.T) *fakeCopilot { return kitFake(t, "hang") },
	} {
		t.Run(name, func(t *testing.T) {
			f := fake(t)
			f.writesHome(t)
			f.cfg.ActiveWorkspace = ""
			temp := t.TempDir()
			t.Setenv("TMPDIR", temp)
			ctx, cancel := context.WithCancel(ctxFor(t))
			defer cancel()
			if name == "cancelled" {
				defer time.AfterFunc(time.Second, cancel).Stop()
			}
			g := NewGenerator("m", "m", f.cfg)
			g.probe = true
			_, _, _, err := g.Generate(ctx, "", "hi", "")
			if (err == nil) != (name == "answered") {
				t.Fatal(logredact.Full(err))
			}
			got := f.launches(t)
			if len(got) != 1 || !strings.HasPrefix(homeOf(got[0]), temp+string(filepath.Separator)) {
				t.Fatalf("launches %q, want one with a home in the temp folder", got)
			}
			wantHomes(t, temp)
		})
	}
}

// A killed process's call folder has a name that a sweep knows: the stale-temp
// one, which passes over a live call, or the media root's.
func TestCopilotCallFolderIsKnownToTheSweeps(t *testing.T) {
	temp, root := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", temp)
	later := time.Now().Add(time.Hour)
	dir, work, remove, err := callFolder("")
	if err != nil {
		t.Fatal(err)
	}
	wantHomes(t, work)
	if n, err := fsutil.SweepStaleTemp(time.Minute, later); n != 0 || err != nil {
		t.Errorf("the sweep took %d of a live call, %v", n, err)
	}
	remove()
	wantHomes(t, temp)
	if err := os.MkdirAll(filepath.Join(dir, "home"), 0o700); err != nil {
		t.Fatal(err)
	}
	if n, err := fsutil.SweepStaleTemp(time.Minute, later); n != 1 || err != nil {
		t.Errorf("the sweep took %d of a dead call's, %v", n, err)
	}
	media, _, remove, err := callFolder(root)
	if err != nil {
		t.Fatal(err)
	}
	defer remove()
	if !strings.HasPrefix(filepath.Base(media), "media-") {
		t.Errorf("%s: the media sweep does not know it", filepath.Base(media))
	}
}

// launchOf is the pid and the TMPDIR of f's only launch.
func launchOf(t *testing.T, f *fakeCopilot) (pid int, temp string) {
	t.Helper()
	raw, err := os.ReadFile(f.temp)
	if err != nil {
		t.Fatal(err)
	}
	id, temp, _ := strings.Cut(strings.TrimSpace(string(raw)), " ")
	pid, err = strconv.Atoi(id)
	if err != nil {
		t.Fatal(err)
	}
	return pid, temp
}

// killGroup ends the group of pid if its command line still has mark. Nobody
// here can wait for that process, so its pid may be another's by now.
func killGroup(pid int, mark string) {
	out, _ := exec.Command("ps", "-ww", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	if strings.Contains(string(out), mark) {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
}

// envDieInCall makes this test binary a Watchtower that dies in a call to the
// Copilot of this path.
const envDieInCall = "WT_TEST_DIE_IN_CALL"

// Copilot leaves a copy of a sent image in its temp folder. That one is the
// call's own: it goes with the call, and after a kill with the sweep.
func TestCopilotTempFilesGoWithTheCall(t *testing.T) {
	if bin := os.Getenv(envDieInCall); bin != "" {
		cfg := &config.Config{ActiveWorkspace: "acme", Agents: map[string]config.AgentConfig{string(ID): {Path: bin}}}
		chunks, errs, _ := NewClient("auto", "", cfg).Query(ctxFor(t), "", "hi", "")
		if _, ok := <-chunks; !ok {
			t.Fatal(<-errs)
		}
		_, _ = os.Stdout.WriteString("answering\n")
		_, _ = os.Stdin.Read(make([]byte, 1)) // until killed, or the parent is gone
		return
	}
	wantTemp := func(t *testing.T, f *fakeCopilot, root, prefix string) {
		t.Helper()
		if _, got := launchOf(t, f); !strings.HasPrefix(got, filepath.Join(root, prefix)) || filepath.Base(got) != "tmp" {
			t.Errorf("TMPDIR %q, want one in %s of %s", got, prefix, root)
		}
	}
	unfinished := map[string]string{"session/prompt": says("m1", "Hello")}
	setup := func(t *testing.T, answers map[string]string) (f *fakeCopilot, temp, got string) {
		f, got = scripted(t, answers)
		f.writesHome(t)
		temp = t.TempDir()
		t.Setenv(tempVar, temp)
		return f, temp, got
	}
	t.Run("answered", func(t *testing.T) {
		f, temp, _ := setup(t, nil)
		if _, err := generateOn(t, f); err != nil {
			t.Fatal(logredact.Full(err))
		}
		wantTemp(t, f, temp, "wt-agent-call-")
		wantHomes(t, temp)
	})
	t.Run("image", func(t *testing.T) {
		f, temp, _ := setup(t, nil)
		root := filepath.Join(t.TempDir(), "media")
		image := filepath.Join(t.TempDir(), "a.png")
		if err := os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n0000"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := NewGenerator("", "", f.cfg).GenerateWithImage(digest.WithWorkDir(ctxFor(t), root), "", "hi", image, ""); err != nil {
			t.Fatal(logredact.Full(err))
		}
		wantTemp(t, f, root, "media-call-")
		wantHomes(t, root)
		wantHomes(t, temp)
	})
	t.Run("cancelled", func(t *testing.T) {
		f, temp, _ := setup(t, unfinished)
		ctx, cancel := context.WithCancel(ctxFor(t))
		chunks, errs, _ := NewClient("auto", "", f.cfg).Query(ctx, "", "hi", "")
		t.Cleanup(func() { // the call reaps its Copilot before errs closes
			cancel()
			for range errs {
			}
		})
		<-chunks
		_, theirs := launchOf(t, f)
		wantHomes(t, theirs, "acp-resource-1.png")
		cancel()
		if got := failureOf(t, <-errs); got.Category != providers.Cancelled {
			t.Errorf("category %q", got.Category)
		}
		wantHomes(t, temp)
	})
	t.Run("killed", func(t *testing.T) {
		f, temp, got := setup(t, unfinished)
		child := exec.Command(os.Args[0], "-test.run=^TestCopilotTempFilesGoWithTheCall$")
		child.Env = append(os.Environ(), envDieInCall+"="+f.cfg.Agents[string(ID)].Path)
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
		if line, err := bufio.NewReader(stdout).ReadString('\n'); line != "answering\n" {
			t.Fatalf("child said %q, %v", line, err)
		}
		// The child cannot reap its Copilot once killed. The script of that one
		// names a file of this test.
		pid, theirs := launchOf(t, f)
		t.Cleanup(func() { killGroup(pid, got) })
		kill()
		wantTemp(t, f, temp, "wt-agent-call-")
		wantHomes(t, theirs, "acp-resource-1.png")
		if n, err := fsutil.SweepStaleTemp(time.Minute, time.Now().Add(time.Hour)); n != 1 || err != nil {
			t.Errorf("the sweep took %d, %v", n, err)
		}
		wantHomes(t, temp)
	})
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
