package copilot

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/sessionagent"
)

const sid = "00000000-0000-4000-8000-000000000031"

func TestCopilotLaunchArgvGolden(t *testing.T) {
	base := launchSpec{Binary: "/opt/acme/bin/copilot", SessionID: sid}
	cases := map[string]launchSpec{}
	cases["new"] = base
	withAll := base
	withAll.MCPConfig, withAll.Model = "/opt/acme/run/copilot-mcp-"+sid+".json", "example-model"
	withAll.AllowTools, withAll.DenyTools = []string{"shell(git:*)", "write"}, []string{"shell(rm)"}
	cases["mcp model rules"] = withAll
	allowAll := withAll
	allowAll.AllowAll = true
	cases["allow all replaces rules"] = allowAll
	resume := base
	resume.Resume = true
	cases["resume"] = resume
	got := map[string][]string{}
	for name, s := range cases {
		got[name] = launchArgv(s)
	}
	checkGolden(t, "launch_argv.golden.json", got)
}

// A resume reopens the stored id and sends no first prompt.
func TestCopilotResumeArgv(t *testing.T) {
	prompt := "example"
	lc := adapter{}.LaunchCommand(sessionagent.Start{SessionID: sid, Prompt: &prompt, Resume: true,
		Binary: &sessionagent.LaunchArgs{Binary: "/opt/acme/bin/copilot"}})
	assert.True(t, lc.Runs)
	assert.Nil(t, lc.Prompt)
	assert.Len(t, lc.Env, 1)
	assert.Contains(t, lc.Env[0], "'--resume' '"+sid+"'")
	assert.NotContains(t, lc.Env[0], "--session-id")
	assert.NotContains(t, lc.Env[0], "--interactive")

	lc = adapter{}.LaunchCommand(sessionagent.Start{SessionID: sid, Prompt: &prompt,
		Binary: &sessionagent.LaunchArgs{Binary: "/opt/acme/bin/copilot", PathPrepend: "/opt/acme/bin"}})
	assert.Equal(t, &prompt, lc.Prompt)
	assert.Contains(t, lc.Env[0], "'--session-id' '"+sid+"'")
	assert.Contains(t, lc.Env[0], `"--interactive=$`+sessionagent.FirstPromptEnv+`"`)
	assert.Contains(t, lc.Env[0], "PATH='/opt/acme/bin':")
}

// With no binary resolved the start exits 127 and the row reads "not found".
func TestCopilotLaunchNotFound(t *testing.T) {
	lc := adapter{}.LaunchCommand(sessionagent.Start{SessionID: sid})
	assert.Equal(t, "exit 127", lc.Command)
	assert.False(t, lc.Runs)
	assert.Empty(t, lc.Env)
	assert.Equal(t, "copilot_not_found", adapter{}.NotFoundReason())
}

// The start's processes carry ForeignHookRowEnv equal to the row id the
// session was started with (P4): the script is run by the login command's
// /bin/sh, and a stand-in binary prints what it sees. A start with no row
// id gets an empty marker, which never matches.
func TestCopilotLaunchSetsTheForeignHookRow(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "copilot")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s|%s' \"$"+sessionagent.ForeignHookRowEnv+"\" \"$"+sessionagent.LaunchScriptEnv+"\"\n"), 0o700))
	lc := adapter{}.LaunchCommand(sessionagent.Start{SessionID: sid, Binary: &sessionagent.LaunchArgs{Binary: bin}})
	for row, want := range map[string]string{"42": "42|", "": "|"} {
		cmd := exec.Command("/bin/sh", "-c", lc.Command)
		cmd.Env = append([]string{"PATH=/usr/bin:/bin", terminalSessionEnv + "=" + row}, lc.Env...)
		out, err := cmd.Output() // waits: the stand-in exits at once
		require.NoError(t, err)
		assert.Equal(t, want, string(out), "row %q; the launch script itself is dropped", row)
	}
}
