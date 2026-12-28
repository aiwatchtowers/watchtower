package sessionstart

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/devpack"
	"watchtower/internal/harness/opencode"
	"watchtower/internal/hub/actions/handlers"
)

// profileConfig is the config file the owner's profile names in these tests.
const profileConfig = "/profile/config.yaml"

// profileHome is a home whose startup files, in every shell's own form, name
// another config file.
func profileHome(t *testing.T) string {
	t.Helper()
	const (
		posix = "export WATCHTOWER_CONFIG_PATH=" + profileConfig + "\n"
		csh   = "setenv WATCHTOWER_CONFIG_PATH " + profileConfig + "\n"
		fish  = "set -gx WATCHTOWER_CONFIG_PATH " + profileConfig + "\n"
	)
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".config", "fish"), 0o700))
	for name, body := range map[string]string{
		".zprofile": posix, ".bash_profile": posix, ".profile": posix, ".cshrc": csh, ".tcshrc": csh,
		filepath.Join(".config", "fish", "config.fish"): fish,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(home, name), []byte(body), 0o600))
	}
	return home
}

// runLaunch runs spec as the session host does, in home and with bin on the
// PATH, and returns what it printed. A run past ten seconds is killed with
// its process group.
func runLaunch(t *testing.T, spec Spec, home, bin string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	args := spec.Args
	if strings.HasSuffix(spec.Executable, "csh") {
		// csh takes -l only alone.
		args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "-l" })
	}
	cmd := exec.CommandContext(ctx, spec.Executable, args...)
	cmd.Dir = home
	cmd.Env = append([]string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}, spec.Env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	require.NoError(t, cmd.Run(), stderr.String())
	return out.String()
}

// The profile runs inside the login shell, after the environment the launch
// set, so the config file is set in the command that follows it (On This Mac
// Only: the session's hooks and MCP server judge by the starter's file).
func TestTheStartersConfigFileWinsOverTheProfile(t *testing.T) {
	const (
		id     = "0e5c5d2a-1b3c-4d5e-8f90-a1b2c3d4e5f6"
		config = "/data/it's \"mine\" $HOME `x`/config.yaml"
		// The config file, the arguments, then how often the variable that
		// carried the path is left (it must not reach the agent).
		stub = "printf '%s\\n' \"$WATCHTOWER_CONFIG_PATH\" \"$@\"\nenv | grep -c '^" + ConfigFileEnv + "='\nexit 0\n"
	)
	home, bin := profileHome(t), filepath.Join(t.TempDir(), "o'bin dir")
	require.NoError(t, os.MkdirAll(bin, 0o700))
	codex := filepath.Join(bin, "codex")
	writeScript(t, codex, stub)
	writeScript(t, filepath.Join(bin, "claude"), stub)
	prompt := "say 'hi'\n\"$HOME\""
	args := &devpack.LaunchArgs{Binary: codex, PathPrepend: bin, Args: []string{"-c", "a=['b c']"}}
	// OpenCode's command is a script that a second shell reads.
	openCode, openCodeID := string(opencode.ID), "ses_0123456789abcdefghijABCDEF"
	openCodeArgs := &devpack.LaunchArgs{Binary: filepath.Join(bin, "opencode"), PathPrepend: bin, SessionFlag: "-s", PromptFlag: "-p"}
	writeScript(t, openCodeArgs.Binary, stub)

	modes := map[string]struct {
		mode  Mode
		setup string
		want  []string
	}{
		"claude new":           {Mode{Agent: "claude", SessionID: id}, "", []string{"--session-id", id}},
		"claude with a prompt": {Mode{Agent: "claude", SessionID: id, Prompt: &prompt}, "", []string{"--session-id", id, prompt}},
		"claude with setup":    {Mode{Agent: "claude", SessionID: id, Prompt: &prompt}, "true", []string{"--session-id", id, prompt}},
		"claude resumed":       {Mode{Agent: "claude", SessionID: id, Resume: true}, "", []string{"--resume", id}},
		"codex with a prompt":  {Mode{Agent: "codex", Prompt: &prompt}, "", []string{"-c", "a=['b c']", "--", prompt}},
		"codex with setup":     {Mode{Agent: "codex"}, "true", []string{"-c", "a=['b c']"}},
		"codex resumed":        {Mode{Agent: "codex", SessionID: id, Resume: true}, "", []string{"-c", "a=['b c']", "resume", id}},
		"opencode new":         {Mode{Agent: openCode, SessionID: openCodeID}, "", []string{"-s", openCodeID}},
		"opencode with a prompt and setup": {Mode{Agent: openCode, SessionID: openCodeID, Prompt: &prompt}, "true",
			[]string{"-s", openCodeID, "-p", prompt + " "}}, // the space closes OpenCode's suggestion list
		"opencode resumed": {Mode{Agent: openCode, SessionID: openCodeID, Resume: true}, "", []string{"-s", openCodeID}},
	}
	ran := 0
	for _, shell := range []string{
		"/bin/zsh", "/bin/bash", "/bin/sh", "/bin/ksh", "/bin/dash", "/bin/csh", "/bin/tcsh",
		"/usr/bin/fish", "/usr/local/bin/fish", "/opt/homebrew/bin/fish",
	} {
		if _, err := os.Stat(shell); err != nil {
			continue
		}
		ran++
		for name, m := range modes {
			t.Run(shell+" "+name, func(t *testing.T) {
				launchArgs := args
				if m.mode.Agent == openCode {
					launchArgs = openCodeArgs
				}
				spec, err := Launch(m.mode, 7, home, shell, launchArgs, m.setup)
				require.NoError(t, err)
				got := runLaunch(t, spec.WithConfigFile(config), home, bin)
				if m.setup != "" {
					_, got, _ = strings.Cut(got, "\n") // the setup command's own line
				}
				assert.Equal(t, config+"\n"+strings.Join(m.want, "\n")+"\n0\n", got)
			})
		}
	}
	assert.Positive(t, ran, "no shell to test with")
}

// What runs no agent for us is left alone: the owner's own shell, and a
// Codex start with no binary. So is a launch with no config file.
func TestAConfigFileIsSetForAnAgentOnly(t *testing.T) {
	for name, m := range map[string]Mode{"shell": {}, "codex without a binary": {Agent: "codex"}} {
		spec, err := Launch(m, 7, "/work", "/bin/zsh", nil, "")
		require.NoError(t, err)
		assert.Equal(t, spec, spec.WithConfigFile("/data/other.yaml"), name)
	}
	spec, err := Launch(Mode{Agent: "claude", SessionID: "0e5c5d2a-1b3c-4d5e-8f90-a1b2c3d4e5f6"}, 7, "/work", "/bin/zsh", nil, "")
	require.NoError(t, err)
	assert.Equal(t, spec, spec.WithConfigFile(""))
}

// The whole way through the session host.
func TestAHostedSessionKeepsTheStartersConfigFile(t *testing.T) {
	w := newWorld(t)
	writeScript(t, w.shell, "PATH='"+filepath.Join(w.stub, "bin")+":/usr/bin:/bin'; export PATH\n"+
		"WATCHTOWER_CONFIG_PATH="+profileConfig+"; export WATCHTOWER_CONFIG_PATH\nshift\nexec /bin/sh \"$@\"\n")
	d := w.deps()
	d.ConfigPath = "/data/my own/config.yaml"
	begun, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb})
	require.NoError(t, err)
	require.NoError(t, Finish(context.Background(), d, begun.SessionID, "folder", "look around", false))
	w.launched(begun.SessionID)
	assert.Equal(t, d.ConfigPath, w.stubFile("config", begun.SessionID))
}
