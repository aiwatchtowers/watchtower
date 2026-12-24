package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/config"
	"watchtower/internal/db"
)

// Every child `watchtower` judges by the config file of the process that
// started it (On This Mac Only reads the ticked sources from it): --config on
// a command line of ours, WATCHTOWER_CONFIG_PATH where the line is not ours.
func TestConfigScope_EveryChildGetsTheConfigFile(t *testing.T) {
	pinConfigDefault(t)
	conv := &db.ChatConversation{ID: 7}
	started := captureSpecReviewStart(t)
	argv := map[string]func(t *testing.T) []string{
		"warm chat session's server": func(*testing.T) []string { return sessionMCPArgs("main", conv, "/tmp/turn", 0) },
		"chat turn's server":         func(*testing.T) []string { return chatMCPArgs() },
		"spec reviewer": func(t *testing.T) []string {
			require.NoError(t, LaunchSpecReview("/usr/bin/true", 7, t.TempDir(), nil))
			return (*started)[len(*started)-1].Args
		},
	}
	env := map[string]func(t *testing.T) []string{
		"workbench session": func(*testing.T) []string {
			return sessionStartDeps(&config.Config{ActiveWorkspace: "acme"}, nil).Env
		},
		"shell() of a recipe": func(t *testing.T) []string {
			shell := &automationstest.FakeShell{}
			_, err := scopedShell{next: shell, env: configScopeEnv()}.Run(t.Context(), automations.ShellCommand{Env: []string{"HOME=/h"}})
			require.NoError(t, err)
			got := shell.Calls()[0].Env
			require.Equal(t, "HOME=/h", got[0])
			return got[1:]
		},
	}
	for name, args := range argv {
		assert.NotContains(t, args(t), "--config", "%s: the built-in default is left out", name)
	}
	for name, vars := range env {
		assert.Empty(t, vars(t), "%s: the built-in default is left out", name)
	}

	other := filepath.Join(t.TempDir(), "config.yaml")
	check := func(how, want string) {
		for name, args := range argv {
			assert.Equal(t, want, argAfter(args(t), "--config"), "%s, %s", name, how)
		}
		for name, vars := range env {
			assert.Equal(t, []string{configPathEnv + "=" + want}, vars(t), "%s, %s", name, how)
		}
	}
	flagConfig = other
	check("--config", other)
	t.Setenv(configPathEnv, other)
	flagConfig = defaultConfigPath()
	check("WATCHTOWER_CONFIG_PATH: codex hides it from the servers it starts", other)
	flagConfig = builtinConfigPath()
	check("--config names the built-in file, WATCHTOWER_CONFIG_PATH another: a child inherits the variable", flagConfig)
}

// The unit of the background service does not carry the installing shell's
// environment, so a config file named there goes on its command line.
func TestServiceUnitCarriesTheConfigOfTheEnvironment(t *testing.T) {
	serviceCLI(t, "linux", linuxProbe())
	t.Setenv(configPathEnv, flagConfig)
	unit, err := serviceUnit(serviceCmd)
	require.NoError(t, err)
	assert.Equal(t, flagConfig, argAfter(unit.Flags, "--config"))
}

// An empty --config counts as not given, as for every child
// (configScopeArgs): never the folder the install ran in.
func TestServiceInstallTakesAnEmptyConfigAsNotGiven(t *testing.T) {
	serviceCLI(t, "linux", linuxProbe())
	named := flagConfig
	for _, tc := range []struct{ env, want string }{{"", builtinConfigPath()}, {named, named}} {
		t.Setenv(configPathEnv, tc.env)
		_, err := runService(t, "install", "--config", "")
		require.NoError(t, err)
		unit, err := os.ReadFile(systemdUnitFile(t))
		require.NoError(t, err)
		assert.Contains(t, string(unit), " --config "+tc.want+" sync --daemon\n")
		assert.FileExists(t, tc.want)
	}
}

// A workbench session starts in the owner's login shell, whose profile may
// export another WATCHTOWER_CONFIG_PATH, so its launch always gets the file,
// the built-in one too.
func TestConfigScope_AWorkbenchSessionAlwaysGetsTheConfigFile(t *testing.T) {
	pinConfigDefault(t)
	got := func() string { return sessionStartDeps(&config.Config{ActiveWorkspace: "acme"}, nil).ConfigPath }
	assert.Equal(t, builtinConfigPath(), got())
	flagConfig = ""
	assert.Equal(t, builtinConfigPath(), got(), "an empty --config counts as not given")
	flagConfig = "other.yaml"
	cwd, err := os.Getwd()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(cwd, "other.yaml"), got())
}
