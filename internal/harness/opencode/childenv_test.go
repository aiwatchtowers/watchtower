package opencode

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness/acpkit/acpkittest"
	"watchtower/internal/harness/llmclient"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/providers"
)

const marker = "WT_TEST_PROVIDER_KEY"

// hasVar never prints the environment: it can hold real keys.
func hasVar(env []string, name string) bool {
	return slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, name+"=") })
}

// signedInByKey is an OpenCode whose only provider is there while its
// environment has the marker.
func signedInByKey(t *testing.T) *fakeLLM {
	t.Helper()
	f := kitFake(t, "text")
	f.bin = opencodetest.FakeBinary(t, opencodetest.Script{
		versionCall: v2, authCall: {Stdout: "[]"},
		modelsCall: {Exec: []string{"/bin/sh", "-c", `echo opencode/free-one; if [ -n "$` + marker + `" ]; then echo acme/large; fi`}},
		"acp":      {Exec: acpkittest.Command(t, "text")},
	})
	f.env.Overrides = envFor(f.bin).Overrides
	t.Setenv(marker, "placeholder")
	return f
}

// Every subprocess of one call has the environment of that call, and no other.
func TestOpenCodeCall_EverySubprocessHasItsEnvironment(t *testing.T) {
	calls := []string{versionCall, authCall, modelsCall, "acp"}
	f := signedInByKey(t)
	_, _, _, err := f.generator("", "").Generate(t.Context(), "", "user", "")
	require.NoError(t, err)
	for _, call := range calls {
		assert.True(t, hasVar(opencodetest.EnvironOf(t, f.bin, call), marker), "%s of a call on the whole environment", call)
	}

	f = signedInByKey(t)
	t.Setenv(configDirEnv, t.TempDir())
	c := f.client(t, "", "")
	c.SetChildEnv([]string{"HOME=" + t.TempDir(), "WT_TEST_OWN=1"})
	_, _, err = c.QuerySync(t.Context(), "", "hi", "")
	assert.Equal(t, providers.Auth, failureOf(t, err).Category, "a key that the child does not get is no sign-in")
	assert.Zero(t, f.launches(t), "refused before the spawn")
	for _, call := range calls[:3] {
		env := opencodetest.EnvironOf(t, f.bin, call)
		assert.False(t, hasVar(env, marker), "%s got a variable that is not the call's", call)
		assert.True(t, hasVar(env, "WT_TEST_OWN"), "%s has the call's own", call)
		assert.Contains(t, env, configDirEnv+"="+filepath.Join(f.env.Config.WorkspaceDir(), "harness", "opencode-llm"), "%s got another config", call)
	}
}

// The finder's login shell answers for every later call, so it has no call's
// environment and no key of the host.
func TestOpenCodeLoginShell_GetsNoKey(t *testing.T) {
	const call = "-l -c /usr/bin/printenv PATH"
	t.Setenv(marker, "placeholder")
	shell := opencodetest.FakeBinary(t, opencodetest.Script{call: {Stdout: "/x:/y\n"}})
	assert.Equal(t, "/x:/y", loginShellPATH(t.Context(), shell))
	env := opencodetest.EnvironOf(t, shell, call)
	assert.False(t, hasVar(env, marker), "a key reached the login shell")
	assert.True(t, hasVar(env, "HOME"))
}

// An automation's child learns where OpenCode keeps its sign-in, and nothing
// else of this process.
func TestOpenCodeAgentClient_Environment(t *testing.T) {
	given := []string{"HOME=/h"}
	for value, want := range map[string][]string{
		"/moved": {"HOME=/h", "XDG_DATA_HOME=/moved"},
		"moved":  given, // OpenCode's rule: a relative one does not count
		"":       given,
	} {
		t.Setenv(dataHomeEnv, value)
		t.Setenv(marker, "placeholder")
		p, cleanup, err := module{}.NewAgentClient(llmclient.Options{Config: &config.Config{}, ChildEnv: given})
		require.NoError(t, err)
		t.Cleanup(cleanup)
		assert.Equal(t, want, p.(*Client).childEnv, "XDG_DATA_HOME=%q", value)
	}
	t.Setenv(dataHomeEnv, "/moved")
	own := []string{"XDG_DATA_HOME=/own"}
	assert.Equal(t, own, withDataHome(own))
}

// The runner resolves the tier: an empty light model is OpenCode's own
// default, also when the strong one is set.
func TestOpenCodeAgentClient_EmptyModelIsNotTheStrongOne(t *testing.T) {
	cfg := &config.Config{}
	cfg.AI.Provider = string(ID)
	cfg.AI.Models.Strong = paidModel
	_, strong := providers.ResolveModelsFor(cfg, string(ID))
	require.Equal(t, paidModel, strong)
	for _, model := range []string{"", "acme/large"} {
		p, cleanup, err := module{}.NewAgentClient(llmclient.Options{Config: cfg, Model: model})
		require.NoError(t, err)
		t.Cleanup(cleanup)
		assert.Equal(t, model, p.(*Client).model)
	}
	assert.Equal(t, paidModel, module{}.NewQuerier(llmclient.Options{Config: cfg}).(*Client).model, "a chat is on the strong tier")
}

// exec gives a child with a nil environment the whole of this process's.
func TestOpenCodeShellEnv_NeverNil(t *testing.T) {
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		t.Setenv(name, "") // restored at the end
		require.NoError(t, os.Unsetenv(name))
	}
	env := shellEnv()
	assert.NotNil(t, env)
	assert.Empty(t, env)
}
