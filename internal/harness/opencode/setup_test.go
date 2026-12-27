package opencode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/harness/harnesstest"
	"watchtower/internal/harness/opencode/opencodetest"
)

const (
	versionCall = "--version"
	authCall    = "auth list --format json --standalone"
	modelsCall  = "models --standalone"
)

var v2 = opencodetest.Step{Stdout: "opencode v2.5.1\n"}

// shortGrace is the pipe grace the tests use: a child a call left holds its
// output open for this long, not the production second.
const shortGrace = 20 * time.Millisecond

func quick(ctx context.Context) context.Context {
	return context.WithValue(ctx, graceKey{}, shortGrace)
}

func envFor(bin string) harness.Env {
	return harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Binary: func() (string, error) {
		if bin == "" {
			return "", errors.New("not installed")
		}
		return bin, nil
	}}}}
}

func golden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "l0", name))
	require.NoError(t, err)
	return string(b)
}

// signedOutList is the captured signed-out answer: the line under the
// golden transcript's `auth list … --standalone` command.
func signedOutList(t *testing.T) string {
	t.Helper()
	_, after, ok := strings.Cut(golden(t, "L0-7-auth-list-signed-out.txt"), "--standalone  (isolated HOME)\n")
	require.True(t, ok)
	line, _, _ := strings.Cut(after, "\n")
	return line + "\n"
}

func TestOpenCodeAuthStatus(t *testing.T) {
	signedOut := opencodetest.Step{Stdout: signedOutList(t)}
	one := golden(t, "L0-7-auth-list-bogus-key.json")
	freeOnly := "opencode/big-pickle\nopencode/hy4-flash-free\n"
	for _, tc := range []struct {
		name   string
		auth   opencodetest.Step
		models *opencodetest.Step
		want   harness.AuthState
	}{
		{"one integration", opencodetest.Step{Stdout: one}, nil, harness.AuthSignedIn},
		{"two integrations", opencodetest.Step{Stdout: `[{"id":"anthropic"},{"id":"openai"}]`}, nil, harness.AuthSignedIn},
		{"auth list fails", opencodetest.Step{Stderr: "port in use\n", Exit: 1}, nil, harness.AuthUnknown},
		{"auth list fails after a full answer", opencodetest.Step{Stdout: one, Exit: 1}, nil, harness.AuthUnknown},
		{"not JSON", opencodetest.Step{Stdout: "No authenticated integrations\n"}, nil, harness.AuthUnknown},
		{"JSON of another shape", opencodetest.Step{Stdout: `{"integrations":[]}`}, nil, harness.AuthUnknown},
		{"a list of something else", opencodetest.Step{Stdout: `[1]`}, nil, harness.AuthUnknown},
		{"a null entry", opencodetest.Step{Stdout: `[null]`}, nil, harness.AuthUnknown},
		{"an error entry", opencodetest.Step{Stdout: `[{"error":"no service"}]`}, nil, harness.AuthUnknown},
		{"an entry with an empty id", opencodetest.Step{Stdout: `[{"id":""}]`}, nil, harness.AuthUnknown},
		{"one good entry and one error", opencodetest.Step{Stdout: `[{"id":"anthropic"},{"error":"x"}]`}, nil, harness.AuthUnknown},
		{"answered, but a child keeps its output open", opencodetest.Step{Stdout: one, LeaveChild: true}, nil, harness.AuthSignedIn},
		{"null", opencodetest.Step{Stdout: "null"}, nil, harness.AuthUnknown},
		{"no output", opencodetest.Step{}, nil, harness.AuthUnknown},
		{"empty list, free models only", signedOut, &opencodetest.Step{Stdout: freeOnly}, harness.AuthSignedOut},
		{"empty list, no models", signedOut, &opencodetest.Step{}, harness.AuthSignedOut},
		{"empty list, a provider key in the environment", signedOut, &opencodetest.Step{Stdout: freeOnly + "anthropic/claude-x\n"}, harness.AuthSignedIn},
		{"empty list, a local server", signedOut, &opencodetest.Step{Stdout: "ollama/local-model\n" + freeOnly}, harness.AuthSignedIn},
		{"empty list, models fail", signedOut, &opencodetest.Step{Stdout: "anthropic/claude-x\n", Exit: 1}, harness.AuthUnknown},
		{"empty list, models is no list", signedOut, &opencodetest.Step{Stdout: "Error: read https://example.com/x\n"}, harness.AuthUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := opencodetest.Script{versionCall: v2, authCall: tc.auth}
			calls := []string{versionCall, authCall}
			if tc.models != nil {
				script[modelsCall] = *tc.models
				calls = append(calls, modelsCall)
			}
			bin := opencodetest.FakeBinary(t, script)
			assert.Equal(t, tc.want, setup{}.AuthStatus(quick(t.Context()), envFor(bin)))
			assert.Equal(t, calls, opencodetest.Calls(t, bin), "every call stays off the shared service")
			if tc.auth.LeaveChild {
				opencodetest.WaitChildGone(t, bin)
			}
		})
	}
	t.Run("no binary", func(t *testing.T) {
		assert.Equal(t, harness.AuthNotInstalled, setup{}.AuthStatus(t.Context(), envFor("")))
	})
	t.Run("a binary that does not start", func(t *testing.T) {
		assert.Equal(t, harness.AuthUnknown, setup{}.AuthStatus(t.Context(), envFor(filepath.Join(t.TempDir(), "gone"))))
	})
}

// A CLI that hangs reads as unknown once the call's context ends, and
// nothing of its process group outlives the read.
func TestOpenCodeAuthStatusHangIsUnknownAndReaped(t *testing.T) {
	hang := opencodetest.Step{Hang: true}
	for name, script := range map[string]opencodetest.Script{
		"version":   {versionCall: hang},
		"auth list": {versionCall: v2, authCall: hang},
		"models":    {versionCall: v2, authCall: {Stdout: "[]\n"}, modelsCall: hang},
		// The answer is already out when it hangs: still no guess.
		"auth list after its answer": {versionCall: v2, authCall: {Stdout: `[{"id":"anthropic"}]`, Hang: true}},
	} {
		t.Run(name, func(t *testing.T) {
			bin := opencodetest.FakeBinary(t, script)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			got := make(chan harness.AuthState, 1)
			go func() { got <- setup{}.AuthStatus(ctx, envFor(bin)) }()
			h := opencodetest.WaitHang(t, bin)
			cancel()
			assert.Equal(t, harness.AuthUnknown, <-got)
			h.WaitGone()
		})
	}
}

// A version call that fails is asked once per AuthStatus, by the lookup or
// the check, not by both; nothing is remembered past the call, so the next
// one asks again. The path is the configured one, which the lookup checks.
func TestOpenCodeAuthStatusAsksAFailingVersionOnce(t *testing.T) {
	bin := opencodetest.FakeBinary(t, opencodetest.Script{versionCall: {Stderr: "boom\n", Exit: 1}})
	env := harness.Env{Config: &config.Config{Agents: map[string]config.AgentConfig{string(ID): {Path: bin}}}}
	assert.Equal(t, harness.AuthUnknown, setup{}.AuthStatus(t.Context(), env))
	assert.Equal(t, []string{versionCall}, opencodetest.Calls(t, bin))
	assert.Equal(t, harness.AuthUnknown, setup{}.AuthStatus(t.Context(), env))
	assert.Equal(t, []string{versionCall, versionCall}, opencodetest.Calls(t, bin), "a failure is not remembered")
}

// A call has 5 s, which ends it the way a cancel does.
func TestOpenCodeCallTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := callContext(t.Context())
		defer cancel()
		start := time.Now()
		<-ctx.Done()
		assert.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
		assert.Equal(t, 5*time.Second, time.Since(start))
	})
}

// The 5 s are each call's own (spec P15): two calls of 4 s each still give
// an answer, and only the caller's context bounds the whole.
func TestOpenCodeAuthBudgetIsPerCall(t *testing.T) {
	slow := func(ctx context.Context, args ...string) ([]byte, error) {
		ctx, cancel := callContext(ctx)
		defer cancel()
		select {
		case <-time.After(4 * time.Second):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if args[0] == "auth" {
			return []byte("[]"), nil
		}
		return []byte("anthropic/claude-x\n"), nil
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		assert.Equal(t, harness.AuthSignedIn, authState(t.Context(), slow))
		assert.Equal(t, 8*time.Second, time.Since(start))
	})
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		defer cancel()
		assert.Equal(t, harness.AuthUnknown, authState(ctx, slow))
	})
}

// OpenCode 1 reads as not installed, with the reason in the not-found line,
// and is asked nothing else. A version nobody can read is unknown.
func TestOpenCodeSetupRefusesV1(t *testing.T) {
	for out, want := range map[string]harness.AuthState{
		"1.19.6\n":           harness.AuthNotInstalled,
		"opencode v1.19.6\n": harness.AuthNotInstalled,
		"0.9.0\n":            harness.AuthNotInstalled,
		"":                   harness.AuthUnknown,
		"dev build\n":        harness.AuthUnknown,
	} {
		bin := opencodetest.FakeBinary(t, opencodetest.Script{versionCall: {Stdout: out}})
		assert.Equal(t, want, setup{}.AuthStatus(t.Context(), envFor(bin)), "%q", out)
		assert.Equal(t, []string{versionCall}, opencodetest.Calls(t, bin), "%q", out)
	}
	for _, out := range []string{"opencode v2.0.0\n", "3.1.0\n", "opencode v10.0.0\n"} {
		bin := opencodetest.FakeBinary(t, opencodetest.Script{
			versionCall: {Stdout: out}, authCall: {Stdout: `[{"id":"anthropic"}]`}})
		assert.Equal(t, harness.AuthSignedIn, setup{}.AuthStatus(t.Context(), envFor(bin)), "%q", out)
	}
	msg := adapter{}.NotFoundMessage()
	assert.Contains(t, msg, "OpenCode 2 is needed")
	assert.Contains(t, msg, "`opencode upgrade`")
	assert.Contains(t, msg, "agents.opencode.path")
	assert.Equal(t, msg, module{}.Presentation().Copy.NotInstalled)
}

// The configured path wins when it names a file; else the Env's lookup; a
// lookup that finds nothing is "", never a bare name.
func TestOpenCodeBinary(t *testing.T) {
	dir := t.TempDir()
	configured := filepath.Join(dir, "configured")
	require.NoError(t, os.WriteFile(configured, nil, 0o700))
	t.Chdir(dir) // where the relative path names the file
	withPath := func(p string) harness.Env {
		e := envFor("/found/opencode")
		e.Config = &config.Config{Agents: map[string]config.AgentConfig{string(ID): {Path: p}}}
		return e
	}
	for name, tc := range map[string]struct {
		env  harness.Env
		want string
	}{
		"configured":                  {withPath(configured), configured},
		"configured file is gone":     {withPath(filepath.Join(dir, "gone")), "/found/opencode"},
		"configured path is a folder": {withPath(dir), "/found/opencode"},
		"configured path is relative": {withPath("configured"), "/found/opencode"},
		"nothing configured":          {envFor("/found/opencode"), "/found/opencode"},
		"nothing found":               {envFor(""), ""},
	} {
		got, bare := setup{}.Binary(tc.env)
		assert.Equal(t, tc.want, got, name)
		assert.Equal(t, "opencode", bare, name)
	}
}

// The lookup reads PATH first, then the native installer's folder, and asks
// the login shell only when neither has the binary.
func TestOpenCodeLookup(t *testing.T) {
	home := t.TempDir()
	onPath, native, shellDir := filepath.Join(home, "path"), filepath.Join(home, ".opencode", "bin"), filepath.Join(home, "shell")
	put := func(dir string) string {
		require.NoError(t, os.MkdirAll(dir, 0o700))
		p := filepath.Join(dir, "opencode")
		require.NoError(t, os.WriteFile(p, []byte("#!/bin/sh\n"), 0o700))
		return p
	}
	asked := 0
	shell := func() string { asked++; return "/nonexistent:" + shellDir }

	assert.Empty(t, lookup(t.Context(), []string{onPath, native}, shell))
	want := put(shellDir)
	assert.Equal(t, want, lookup(t.Context(), []string{onPath, native}, shell))
	assert.Equal(t, 2, asked)
	want = put(native)
	assert.Equal(t, want, lookup(t.Context(), []string{onPath, native}, shell))
	want = put(onPath)
	assert.Equal(t, want, lookup(t.Context(), []string{onPath, native}, shell))
	assert.Equal(t, 2, asked, "found without the shell")

	require.NoError(t, os.Chmod(want, 0o600))
	assert.Equal(t, filepath.Join(native, "opencode"), lookup(t.Context(), []string{onPath, native}, shell), "not executable")
	assert.Equal(t, append([]string{"/a", "/b"}, native), searchDirs("/a:rel::/b", home)[:3], "PATH, then the native folder")
}

// lookupEnv finds opencode the way findBinary does, in dirs only.
func lookupEnv(configured string, dirs ...string) harness.Env {
	return harness.Env{
		Config: &config.Config{Agents: map[string]config.AgentConfig{string(ID): {Path: configured}}},
		Overrides: map[harness.ID]harness.Override{ID: {Binary: func() (string, error) {
			return lookup(context.Background(), dirs, func() string { return "" }), nil
		}}},
	}
}

// OpenCode 1 is no install anywhere it can be found: the search, and a
// configured path, go on to the next binary, and with none left nothing is
// found. A binary whose version cannot be read is kept.
func TestOpenCodeBinarySkipsV1(t *testing.T) {
	fake := func(version string) (bin, dir string) {
		bin = opencodetest.FakeBinary(t, opencodetest.Script{
			versionCall: {Stdout: version}, authCall: {Stdout: `[{"id":"anthropic"}]`}})
		return bin, filepath.Dir(bin)
	}
	v1Bin, v1Dir := fake("1.19.6\n")
	v2Bin, v2Dir := fake("opencode v2.5.1\n")
	oddBin, oddDir := fake("dev build\n")
	failing := opencodetest.FakeBinary(t, opencodetest.Script{versionCall: {Stdout: "1.19.6\n", Exit: 1}})
	for name, tc := range map[string]struct {
		env  harness.Env
		want string
		auth harness.AuthState
	}{
		"v1 only":               {lookupEnv("", v1Dir), "", harness.AuthNotInstalled},
		"v1 first, v2 later":    {lookupEnv("", v1Dir, v2Dir), v2Bin, harness.AuthSignedIn},
		"configured v1":         {lookupEnv(v1Bin, v2Dir), v2Bin, harness.AuthSignedIn},
		"configured v1 only":    {lookupEnv(v1Bin), "", harness.AuthNotInstalled},
		"configured v2":         {lookupEnv(v2Bin, v1Dir), v2Bin, harness.AuthSignedIn},
		"unreadable version":    {lookupEnv("", oddDir, v2Dir), oddBin, harness.AuthUnknown},
		"configured unreadable": {lookupEnv(oddBin, v2Dir), oddBin, harness.AuthUnknown},
		"failed version call":   {lookupEnv("", filepath.Dir(failing), v2Dir), failing, harness.AuthUnknown},
	} {
		got, _ := setup{}.Binary(tc.env)
		assert.Equal(t, tc.want, got, name)
		assert.Equal(t, tc.auth, setup{}.AuthStatus(t.Context(), tc.env), name)
	}
	assert.Equal(t, []string{versionCall}, opencodetest.Calls(t, v1Bin), "the version is asked once")
	// The login shell is asked when the folders hold only OpenCode 1.
	assert.Equal(t, v2Bin, lookup(t.Context(), []string{v1Dir}, func() string { return v2Dir }))
}

// The remembered version is the file's: an upgrade in place, through a
// symlink too, is found without a restart.
func TestOpenCodeVersionFollowsAnUpgrade(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	require.NoError(t, os.Symlink(target, filepath.Join(dir, "opencode")))
	install := func(version string, at time.Time) {
		require.NoError(t, os.WriteFile(target, []byte("#!/bin/sh\necho "+version+"\n"), 0o700))
		require.NoError(t, os.Chtimes(target, at, at))
	}
	find := func() string { return lookup(t.Context(), []string{dir}, func() string { return "" }) }
	at := time.Unix(1_700_000_000, 0)
	link := filepath.Join(dir, "opencode")

	install("1.19.6", at)
	assert.Empty(t, find())
	install("2.19.6", at.Add(time.Second)) // same size
	assert.Equal(t, link, find(), "another mtime")
	install("1.9.6", at.Add(time.Second))
	assert.Empty(t, find(), "another size")
}

// Several readers may look at once (agents --json asks the modules
// concurrently).
func TestOpenCodeBinaryConcurrent(t *testing.T) {
	bin := opencodetest.FakeBinary(t, opencodetest.Script{versionCall: v2})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			got, _ := setup{}.Binary(lookupEnv(bin))
			assert.Equal(t, bin, got)
		})
	}
	wg.Wait()
}

// The login shell's PATH is its last printed line: a profile's banner is
// not one, and a shell that fails gives none.
func TestOpenCodeLoginShellPATH(t *testing.T) {
	shell := filepath.Join(t.TempDir(), "sh")
	write := func(body string) {
		require.NoError(t, os.WriteFile(shell, []byte("#!/bin/sh\n"+body), 0o700))
	}
	write("echo Welcome\necho /x:/y\n")
	assert.Equal(t, "/x:/y", loginShellPATH(t.Context(), shell))
	write("echo /x\nexit 1\n")
	assert.Empty(t, loginShellPATH(t.Context(), shell))
	assert.Empty(t, loginShellPATH(t.Context(), filepath.Join(t.TempDir(), "none")))

	// A profile that starts a background job: its output stays open.
	bg := opencodetest.FakeBinary(t, opencodetest.Script{
		"-l -c /usr/bin/printenv PATH": {Stdout: "/x:/y\n", LeaveChild: true}})
	assert.Equal(t, "/x:/y", loginShellPATH(quick(t.Context()), bg))
	opencodetest.WaitChildGone(t, bg)
}

// limitedLookup is findBinary under a limit, with no folder but the login
// shell's: the system ones could hold a real OpenCode.
func limitedLookup(ctx context.Context, timeout time.Duration) string {
	return lookup(ctx, nil, func() string {
		return loginPATHIn(&harness.LoginShellLimit{Ctx: ctx, Timeout: timeout})
	})
}

// A lookup with a limit asks the login shell only within it: its timeout and
// its context both end it.
func TestOpenCodeLookupLoginShellLimit(t *testing.T) {
	bin := opencodetest.FakeBinary(t, opencodetest.Script{versionCall: {Stdout: "opencode v2.5.1\n"}})
	harnesstest.SetLoginShell(t, "echo '"+filepath.Dir(bin)+"'\n")
	assert.Equal(t, bin, limitedLookup(t.Context(), harness.LoginShellTimeout))
	assert.Empty(t, limitedLookup(t.Context(), 0), "no time left")
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	assert.Empty(t, limitedLookup(ended, harness.LoginShellTimeout), "the caller is gone")
}

// A login shell that hangs ends at the limit, with its child, and finds
// nothing.
func TestOpenCodeLookupHungLoginShell(t *testing.T) {
	hung := harnesstest.SetHungLoginShell(t)
	got := "unset"
	done := make(chan struct{})
	go func() { defer close(done); got = limitedLookup(context.Background(), 200*time.Millisecond) }()
	require.NoError(t, hung.Join(done))
	assert.Empty(t, got)
	require.NoError(t, hung.Gone())
}

func TestOpenCodeInstallAndLogin(t *testing.T) {
	assert.Equal(t, harness.Install{NPM: "@opencode/cli", Native: "curl -fsSL https://opencode.ai/v2/install | bash"},
		setup{}.InstallRecipe())
	assert.Equal(t, []string{"opencode", "auth", "login"}, setup{}.LoginArgv())
	up := module{}.Presentation().Setup.Updates
	assert.Equal(t, []string{"upgrade"}, up["native"].Args)
	assert.Equal(t, "brew upgrade opencode", up["brew_formula"].Command)
	assert.Equal(t, "npm install -g @opencode/cli@latest", up["npm"].Command)
}
