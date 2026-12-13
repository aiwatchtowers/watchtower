package codex

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/slacklive"
)

// The module is the Slack Live probe's Codex dialect; this also pins
// slackLiveProbeEvent to slacklive.CodexExecEvent.
var _ slacklive.CodexProbeDialect = module{}

// slackLiveAuthHome is a CODEX_HOME whose auth.json carries authMode.
func slackLiveAuthHome(t *testing.T, authMode string) string {
	t.Helper()
	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"auth_mode":"`+authMode+`"}`), 0o600))
	return home
}

func TestLiveProbe_CodexAuthWithoutModeIsNotAnAPIKey(t *testing.T) {
	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"tokens":{}}`), 0o600))
	assert.False(t, slackLiveAPIKeyLogin(home))
	assert.True(t, slackLiveAPIKeyLogin(slackLiveAuthHome(t, "apikey")))
}

// Runs the real codex with only slack_list_workspaces enabled; needs a
// ChatGPT login with the Slack app. Opt in with WATCHTOWER_LIVE_CODEX=1.
func TestLiveProbe_CodexAllowListReal(t *testing.T) {
	if os.Getenv("WATCHTOWER_LIVE_CODEX") != "1" {
		t.Skip("set WATCHTOWER_LIVE_CODEX=1 to run against the real codex")
	}
	bin, err := exec.LookPath("codex")
	require.NoError(t, err)
	const listTool = "slack_list_workspaces"
	home := slackLiveHome(nil)
	id := slackLiveConnectorID(home, listTool)
	require.NotEmpty(t, id, "run the probe once so Codex caches its apps")
	apps, err := ReadOnlyAppOverrides(home, id, []string{listTool})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	args := append([]string{"exec", "--json", "--ephemeral", "--skip-git-repo-check",
		"-c", "approval_policy=never", "-c", "sandbox_mode=read-only"}, apps...)
	cmd := exec.CommandContext(ctx, bin, append(args,
		"Call slack_list_workspaces once, then call slack_search_channels once with query a. Reply done.")...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	out, _ := cmd.Output()
	assert.Contains(t, string(out), "slack_list_workspaces")
	assert.NotContains(t, string(out), "slack_search_channels\"", "the disabled tool is never called")
}

// A field of an unexpected type drops only itself: the tool call still
// reaches the probe.
func TestSlackLiveEvent_OddFieldKeepsTheLine(t *testing.T) {
	line := `{"type":"item.completed","item":{"type":"mcp_tool_call","tool":"slack_read","status":"completed","content":[{"x":1}],"text":7},"usage":"n/a"}`
	ev, ok := module{}.SlackLiveEvent(line)
	if !ok {
		t.Fatal("the line was dropped")
	}
	if ev.Item.Tool != "slack_read" || ev.Item.Status != "completed" || ev.Item.Text != "" || ev.Tokens != nil {
		t.Fatalf("event = %+v", ev)
	}
	ev, ok = module{}.SlackLiveEvent(`{"type":"item.completed","item":{"type":"agent_message","text":"hi"},"usage":{"input_tokens":3}}`)
	if !ok || ev.Item.Text != "hi" || ev.Tokens == nil {
		t.Fatalf("event = %+v, %v", ev, ok)
	}
}
