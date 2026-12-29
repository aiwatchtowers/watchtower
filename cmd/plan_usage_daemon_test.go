package cmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/planusage"

	"github.com/stretchr/testify/require"
)

// Run the production provider in a fresh process to exercise startup resolution
// of HOME, PATH and the configuration flag.
func TestPlanProviders_CodexRuntimePATH(t *testing.T) {
	if os.Getenv("WT_PLAN_USAGE_PATH_HELPER") == "1" {
		cfg, err := config.Load(flagConfig)
		require.NoError(t, err)
		database, err := openDBFromConfig()
		require.NoError(t, err)
		defer database.Close()
		for _, provider := range newPlanProviders(database, cfg, nil) {
			if provider.Name != "codex" {
				continue
			}
			require.NoError(t, provider.Refresh(context.Background()))
			status, err := database.GetCodexPlanUsageStatus()
			require.NoError(t, err)
			require.NotNil(t, status)
			require.Equal(t, "ok", status.State)
			require.Equal(t, "pro", status.Plan)
			require.Contains(t, status.LimitsJSON, `"percent":37`)
			return
		}
		t.Fatal("Codex provider missing")
	}

	home := t.TempDir()
	binDir := filepath.Join(home, ".nvm", "versions", "node", "v99.0.0", "bin")
	require.NoError(t, os.MkdirAll(binDir, 0700))
	// The CLI needs an interpreter outside the app's minimal PATH, as an
	// npm-installed Codex needs node from nvm/volta/fnm.
	cli := filepath.Join(home, "codex")
	require.NoError(t, os.WriteFile(cli, []byte("#!/usr/bin/env wt-test-node\n"), 0700))
	runtime := `#!/bin/sh
while IFS= read -r message; do
  case "$message" in
    *'"method":"initialize"'*) printf '%s\n' '{"id":1,"result":{"userAgent":"fake/0"}}' ;;
    *'"method":"account/read"'*) printf '%s\n' '{"id":2,"result":{"account":{"type":"chatgpt","planType":"pro"}}}' ;;
    *'"method":"account/rateLimits/read"'*) printf '%s\n' '{"id":3,"result":{"rateLimits":{"primary":{"usedPercent":37,"windowDurationMins":300}}}}' ;;
  esac
done
`
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "wt-test-node"), []byte(runtime), 0700))
	loginShell := filepath.Join(home, "login-shell")
	shellCall := filepath.Join(home, "shell-called")
	// An explicit CLI path must never run shell startup, which may hang.
	require.NoError(t, os.WriteFile(loginShell, []byte("#!/bin/sh\nprintf called > \"$WT_PLAN_USAGE_SHELL_CALL\"\nexit 1\n"), 0700))
	configDir := filepath.Join(home, ".config", "watchtower")
	require.NoError(t, os.MkdirAll(configDir, 0700))
	configPath := filepath.Join(configDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("active_workspace: test\ncodex_path: "+cli+"\nplan_usage:\n  enabled: true\n"), 0600))
	// A caller's override must not escape the fake CLI/config fixture.
	t.Setenv("WATCHTOWER_CONFIG_PATH", filepath.Join(home, "external-config.yaml"))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPlanProviders_CodexRuntimePATH$")
	child.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1", "WT_PLAN_USAGE_PATH_HELPER=1",
		"HOME="+home, "CODEX_HOME="+filepath.Join(home, ".codex"), "SHELL="+loginShell,
		"WATCHTOWER_CONFIG_PATH="+configPath, "PATH=/usr/bin:/bin", "WT_PLAN_USAGE_SHELL_CALL="+shellCall)
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	child.Cancel = func() error { return syscall.Kill(-child.Process.Pid, syscall.SIGKILL) }
	t.Cleanup(func() {
		if child.Process != nil {
			_ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
		}
	})
	output, err := child.CombinedOutput()
	require.NoError(t, err, "%s", output)
	_, shellErr := os.Stat(shellCall)
	require.ErrorIs(t, shellErr, os.ErrNotExist, "quota refresh invoked shell startup")
}

// The production Claude provider reads the CLI named by claude_path in the
// config, through the get_usage control request, with the login shell's PATH
// in the child's environment.
func TestPlanProviders_ClaudeReadsConfiguredCLI(t *testing.T) {
	if os.Getenv("WT_PLAN_USAGE_CLAUDE_HELPER") == "1" {
		cfg, err := config.Load(flagConfig)
		require.NoError(t, err)
		database, err := openDBFromConfig()
		require.NoError(t, err)
		defer database.Close()
		for _, provider := range newPlanProviders(database, cfg, nil) {
			if provider.Name != "claude" {
				continue
			}
			require.NoError(t, provider.Refresh(context.Background()))
			status, err := database.GetPlanUsageStatus()
			require.NoError(t, err)
			require.NotNil(t, status)
			require.Equal(t, "ok", status.State)
			require.Equal(t, "max", status.Plan)
			require.Contains(t, status.LimitsJSON, `"key":"session"`)
			return
		}
		t.Fatal("Claude provider missing")
	}

	home := t.TempDir()
	pidFile := filepath.Join(home, "claude.pid")
	answer := `{"type":"control_response","response":{"subtype":"success","request_id":"wt-usage","response":` +
		`{"subscription_type":"max","rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":12,"resets_at":null}}}}}`
	// The configured CLI needs an interpreter that only the login profile's
	// PATH has (an npm install's `#!/usr/bin/env node`).
	runtimeDir := filepath.Join(home, "profile-only", "bin")
	require.NoError(t, os.MkdirAll(runtimeDir, 0700))
	runtime := "#!/bin/sh\necho $$ > '" + pidFile + "'\n" +
		"while IFS= read -r message; do\n  case \"$message\" in\n    *'\"subtype\":\"get_usage\"'*) printf '%s\\n' '" + answer + "' ;;\n  esac\ndone\n"
	require.NoError(t, os.WriteFile(filepath.Join(runtimeDir, "wt-test-claude-runtime"), []byte(runtime), 0700))
	cli := filepath.Join(home, "claude-cli")
	require.NoError(t, os.WriteFile(cli, []byte("#!/usr/bin/env wt-test-claude-runtime\n"), 0700))
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 0 {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		}
	})
	// The login shell prints a banner, then the marked PATH (the shape the
	// bounded login-shell lookup reads).
	loginShell := filepath.Join(home, "login-shell")
	require.NoError(t, os.WriteFile(loginShell, []byte("#!/bin/sh\necho 'profile banner'\n"+
		"printf '\\n__WATCHTOWER_PATH__\\n%s\\n' '"+runtimeDir+":/usr/bin:/bin'\n"), 0700))
	configDir := filepath.Join(home, ".config", "watchtower")
	require.NoError(t, os.MkdirAll(configDir, 0700))
	configPath := filepath.Join(configDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("active_workspace: test\nclaude_path: "+cli+"\nplan_usage:\n  enabled: true\n"), 0600))
	t.Setenv("WATCHTOWER_CONFIG_PATH", filepath.Join(home, "external-config.yaml"))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPlanProviders_ClaudeReadsConfiguredCLI$")
	child.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1", "WT_PLAN_USAGE_CLAUDE_HELPER=1",
		"HOME="+home, "SHELL="+loginShell, "WATCHTOWER_CONFIG_PATH="+configPath, "PATH=/usr/bin:/bin")
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	child.Cancel = func() error { return syscall.Kill(-child.Process.Pid, syscall.SIGKILL) }
	t.Cleanup(func() {
		if child.Process != nil {
			_ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
		}
	})
	output, err := child.CombinedOutput()
	require.NoError(t, err, "%s", output)
}

// The daemon's poller list is its own literal, apart from planusage's
// subscription sources: every provider it polls must be one of those
// sources, so an agent with no plan-usage read-out (Copilot, plan limits
// branch B — TestCopilotQuotaCapsOff keeps it out of the sources) is never
// polled.
func TestPlanProviders_OnlySubscriptionSources(t *testing.T) {
	for _, p := range newPlanProviders(nil, &config.Config{}, nil) {
		require.Truef(t, planusage.HasSource(p.Name), "the daemon polls %q, which is no planusage subscription source", p.Name)
	}
}

// A module's own reader is polled with the configured CLI: agy's answers go
// to agy's rows, a failure keeps the numbers under a public code, and turning
// the feature off marks agy's row alone.
func TestPlanProviders_AgyReadsConfiguredCLI(t *testing.T) {
	dir := t.TempDir()
	cli, answer := filepath.Join(dir, "agy"), filepath.Join(dir, "answer")
	require.NoError(t, os.WriteFile(cli, []byte("#!/bin/sh\nexec /bin/cat '"+answer+"'\n"), 0o700))
	configPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("active_workspace: test\nagents:\n  agy:\n    path: "+cli+"\nplan_usage:\n  enabled: true\n"), 0o600))
	prev := flagConfig
	flagConfig = configPath
	t.Cleanup(func() { flagConfig = prev })
	t.Setenv("HOME", dir)
	database, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700)) // the provider's lock lives there

	var provider *planusage.Provider
	providers := newPlanProviders(database, cfg, nil)
	for _, p := range providers {
		if p.Name == "agy" {
			provider = p
		}
	}
	require.NotNil(t, provider, "the daemon does not poll agy")
	require.Equal(t, planusage.Sources(), []string{providers[0].Name, providers[1].Name, provider.Name})
	provider.Budget, provider.LockWait = time.Hour, time.Hour // go test -timeout bounds a hang

	weekly := `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[{"window":"weekly","remaining_fraction":0.5}]}]}}}`
	require.NoError(t, os.WriteFile(answer, []byte(weekly), 0o600))
	require.NoError(t, provider.Refresh(context.Background()))
	status := func() *planusage.PublicStatus {
		st, err := planusage.ReadStatus(database, "agy", true, time.Now())
		require.NoError(t, err)
		require.NotNil(t, st)
		return st
	}
	st := status()
	require.Equal(t, "ok", st.State)
	require.Len(t, st.Limits, 1)
	require.Equal(t, "agy:weekly", st.Limits[0].Key)
	require.Equal(t, 50.0, st.Limits[0].Percent)
	require.NotNil(t, st.Limits[0].WindowDurationMinutes)
	require.Equal(t, int64(10080), *st.Limits[0].WindowDurationMinutes)

	require.NoError(t, os.WriteFile(answer, []byte("not JSON"), 0o600))
	require.Equal(t, planusage.CodeFormat, planusage.ErrorCode(provider.Refresh(context.Background())))
	st = status()
	require.Equal(t, "error", st.State)
	require.Equal(t, "Plan usage: format.", st.LastError)
	require.Len(t, st.Limits, 1, "the last numbers stay")

	require.NoError(t, provider.Disable(context.Background()))
	require.Equal(t, "disabled", status().State)
	claudeRow, err := database.GetPlanUsageStatus()
	require.NoError(t, err)
	require.Nil(t, claudeRow, "Claude's row was written")
}
