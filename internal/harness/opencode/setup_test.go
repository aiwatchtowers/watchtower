package opencode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/harness/opencode/opencodetest"
)

const (
	versionCall = "--version"
	authCall    = "auth list --format json --standalone"
	modelsCall  = "models --standalone"
)

var v2 = opencodetest.Step{Stdout: "opencode v2.5.1\n"}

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
			assert.Equal(t, tc.want, setup{}.AuthStatus(t.Context(), envFor(bin)))
			assert.Equal(t, calls, opencodetest.Calls(t, bin), "every call stays off the shared service")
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

// A call, and the whole sign-in check, has 5 s, which ends it the way a
// cancel does.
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

	assert.Empty(t, lookup([]string{onPath, native}, shell))
	want := put(shellDir)
	assert.Equal(t, want, lookup([]string{onPath, native}, shell))
	assert.Equal(t, 2, asked)
	want = put(native)
	assert.Equal(t, want, lookup([]string{onPath, native}, shell))
	want = put(onPath)
	assert.Equal(t, want, lookup([]string{onPath, native}, shell))
	assert.Equal(t, 2, asked, "found without the shell")

	require.NoError(t, os.Chmod(want, 0o600))
	assert.Equal(t, filepath.Join(native, "opencode"), lookup([]string{onPath, native}, shell), "not executable")
	assert.Equal(t, append([]string{"/a", "/b"}, native), searchDirs("/a:rel::/b", home)[:3], "PATH, then the native folder")
}

// The login shell's PATH is its last printed line: a profile's banner is
// not one, and a shell that fails gives none.
func TestOpenCodeLoginShellPATH(t *testing.T) {
	shell := filepath.Join(t.TempDir(), "sh")
	write := func(body string) {
		require.NoError(t, os.WriteFile(shell, []byte("#!/bin/sh\n"+body), 0o700))
	}
	write("echo Welcome\necho /x:/y\n")
	assert.Equal(t, "/x:/y", loginShellPATH(shell))
	write("echo /x\nexit 1\n")
	assert.Empty(t, loginShellPATH(shell))
	assert.Empty(t, loginShellPATH(filepath.Join(t.TempDir(), "none")))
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
