package opencode

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/harness"
	"watchtower/internal/providers/caps"
	"watchtower/internal/sessionagent"
	"watchtower/internal/terminal"
)

func has[T any](h harness.Harness) bool { _, ok := harness.As[T](h); return ok }

// Every name and capability the plan fixes for the module, and no facet it
// does not serve yet.
func TestOpenCodeModuleInfo(t *testing.T) {
	h, err := harness.Lookup("opencode")
	require.NoError(t, err)
	assert.Equal(t, harness.ID("opencode"), h.ID())
	info := h.Info()
	assert.Equal(t, "opencode", info.Label)
	assert.Equal(t, "OpenCode", info.DisplayName)
	assert.Equal(t, "OpenCode", info.ProductName)
	assert.Equal(t, "OpenCode", info.Tag)
	assert.Equal(t, "opencode", info.WireAgent)
	assert.Equal(t, "https://opencode.ai/docs/", info.DocsURL)
	assert.NotEmpty(t, info.Icon)
	assert.NotEmpty(t, info.Tint)

	c := h.Caps()
	assert.False(t, c.Quota)
	assert.False(t, c.AssistantConnectors)
	assert.True(t, c.LaunchViaCLI)
	assert.False(t, c.Unguarded, "the guard reads every tool call or refuses it: Watchman takes its sessions")
	assert.True(t, c.HookPlugin)
	assert.Equal(t, caps.Capabilities{Tools: "watchtower", ToolEvents: true, TextStream: "token", Usage: "split",
		CostReported: true, Images: true, ReadFolder: "folder_tools", TurnCap: "counted", Interrupt: "in_turn", WarmSession: true,
		Connect: "none"}, c.LLM, "no quota, no reserve peer, no chat gate")
	assert.True(t, c.Session.AppSessionID)
	assert.False(t, c.Session.PermissionWait, "P4")
	assert.True(t, c.Session.LaunchHooks, "the plugin runs the hooks, not the folder")
	assert.True(t, c.Session.Analytics)
	assert.NotNil(t, c.Session.StateEvents, "the registry JSON carries a list, never null")
	assert.True(t, c.Session.MidturnInput, "L0-6: Enter after typed text while it works is a steer message")
	assert.False(t, c.Session.TakesLineWhileWorking(), "no capture shows that every mid-turn form raises a state")
	assert.Equal(t, harness.PhoneCaps{Input: true}, c.Session.Phone(), "a line goes in when idle; P4: no permission answer")

	assert.True(t, has[harness.SessionAgent](h))
	assert.True(t, has[harness.LLM](h))
	assert.True(t, has[harness.Feed](h))
	assert.False(t, has[harness.PlanUsage](h))
	assert.True(t, has[harness.Analytics](h))
	assert.True(t, has[agentlog.AnalyticsPuller](h))
	assert.False(t, has[harness.Launcher](h))
	assert.True(t, has[harness.CLILauncher](h))
	assert.True(t, has[harness.SessionPreparer](h))
}

const testSession = "ses_0123456789abcdefghijABCDEF"

// With no binary a start never runs a bare `opencode`: it ends 127, the
// not-found path, and its prompt is still carried for the refusal.
func TestOpenCodeLaunchRefused(t *testing.T) {
	prompt := "hello"
	cmd := adapter{}.LaunchCommand(sessionagent.Start{SessionID: testSession, Prompt: &prompt})
	assert.Equal(t, "exit 127", cmd.Command)
	assert.False(t, cmd.Runs)
	assert.Equal(t, &prompt, cmd.Prompt)
	assert.Nil(t, adapter{}.LaunchCommand(sessionagent.Start{Prompt: &prompt, Resume: true}).Prompt, "a resume takes no prompt")
	assert.Equal(t, "agent_not_found", adapter{}.NotFoundReason())
}

// launchRunner runs the start's real shell command over a stub `opencode`
// that prints each argv element in brackets, then what it sees of the
// environment: what the stub got is what OpenCode gets.
func launchRunner(t *testing.T) (run func(s sessionagent.Start, env ...string) string, dir string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "it's here")
	require.NoError(t, os.Mkdir(dir, 0o755))
	bin := filepath.Join(dir, "opencode")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\nprintf '[%s]' \"$@\"\nprintf '\\n%s|%s|%s|%s\\n' \"${WATCHTOWER_FIRST_PROMPT-unset}\" \"${WATCHTOWER_CODEX_COMMAND-unset}\" \"${WATCHTOWER_LAUNCH_NOTICE-unset}\" \"${PATH%%:*}\"\nprintf '%s|%s|%s\\n' \"${WATCHTOWER_LAUNCH_EXPORTS-unset}\" \"${OPENCODE_CONFIG_DIR-unset}\" \"${WATCHTOWER_SESSION_ID-unset}\"\n"), 0o755))
	la, err := module{}.CLILaunchArgs(harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Binary: func() (string, error) { return bin, nil }}}}, harness.SessionLaunch{CLI: "/w", WorkbenchID: 7})
	require.NoError(t, err)
	return func(s sessionagent.Start, env ...string) string {
		s.SessionID, s.Binary = testSession, &la
		c := adapter{}.LaunchCommand(s)
		require.True(t, c.Runs)
		cmd := exec.Command("/bin/sh", "-c", c.Command)
		cmd.Env = append(append([]string{"PATH=/usr/bin:/bin"}, c.Env...), env...)
		if c.Prompt != nil {
			cmd.Env = append(cmd.Env, sessionagent.FirstPromptEnv+"="+*c.Prompt)
		}
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return string(out)
	}, dir
}

// A new session's argv is exactly `--standalone -s <id> -p <brief>`, with no
// model: the owner's OpenCode picks it (spec P10). The brief is one element
// whatever is in it; one that begins with "-" gets a space in front, else it
// reads as a flag. A space ends it: a list that a short "/word" or a last
// "@word" opens would take the Return, and nothing would be sent (l1live).
func TestOpenCodeLaunchRecipe(t *testing.T) {
	run, dir := launchRunner(t)
	tail := "\nunset|unset|unset|" + dir + "\nunset|unset|unset\n"
	for name, tc := range map[string]struct{ brief, want string }{
		"quotes and dollars": {`fix "$HOME" it's $(id)`, `fix "$HOME" it's $(id) `},
		"newlines":           {"line 1\n\nline 3\n", "line 1\n\nline 3\n "},
		"backticks":          {"run `id`; \\ ${PATH} * ~", "run `id`; \\ ${PATH} * ~ "},
		"leading dash":       {"--help me", " --help me "},
		"at word at the end": {"say hello @notes.txt", "say hello @notes.txt "},
		"only a slash word":  {"/help", "/help "},
		"empty":              {"", ""},
		"model flag":         {"-m acme/m1", " -m acme/m1 "},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, "[--standalone][-s]["+testSession+"][-p]["+tc.want+"]"+tail, run(sessionagent.Start{Prompt: &tc.brief}))
		})
	}
	assert.Equal(t, "[--standalone][-s]["+testSession+"]"+tail, run(sessionagent.Start{}), "no brief, no -p")
}

// A resume (the app or the Mac restarted, the owner reopens the session) is
// `-s` with the same id and nothing else, whatever prompt the caller holds.
func TestOpenCodeResumeArgv(t *testing.T) {
	run, dir := launchRunner(t)
	want := "[--standalone][-s][" + testSession + "]\nunset|unset|unset|" + dir + "\nunset|unset|unset\n"
	assert.Equal(t, want, run(sessionagent.Start{Resume: true}))
	brief := "the first brief"
	assert.Equal(t, want, run(sessionagent.Start{Resume: true, Prompt: &brief}))
}

// The session's notice is printed first; its exports reach OpenCode.
func TestOpenCodeLaunchCommand(t *testing.T) {
	run, dir := launchRunner(t)
	assert.Equal(t, "line 3 `id` %s\n[--standalone][-s]["+testSession+"]\nunset|unset|unset|"+dir+"\nunset|unset|unset\n",
		run(sessionagent.Start{Resume: true}, harness.LaunchNoticeEnv+"=line 3 `id` %s"))
	exports := harness.LaunchExportsEnv + "=export OPENCODE_CONFIG_DIR='/w/it'\\''s' WATCHTOWER_SESSION_ID=" + testSession
	assert.Equal(t, "[--standalone][-s]["+testSession+"]\nunset|unset|unset|"+dir+"\nunset|/w/it's|"+testSession+"\n",
		run(sessionagent.Start{Resume: true}, exports))
}

// A login profile that exports OpenCode's config folder runs before the
// start command; the session's own values, passed under Watchtower's name,
// are exported after it, so the profile's never reach OpenCode.
func TestOpenCodeLaunchAfterALoginProfile(t *testing.T) {
	// The system's own first: another zsh on the PATH may not run on this Mac.
	zsh, err := exec.LookPath("/bin/zsh")
	if err != nil {
		zsh, err = exec.LookPath("zsh")
	}
	if err != nil {
		t.Skip("no zsh to read a login profile")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "opencode")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s|%s|%s' \"$OPENCODE_CONFIG_DIR\" \"$WATCHTOWER_SESSION_ID\" \"${WATCHTOWER_LAUNCH_EXPORTS-unset}\"\n"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".zprofile"),
		[]byte("export OPENCODE_CONFIG_DIR=/profile/opencode WATCHTOWER_SESSION_ID=ses_profile\n"), 0o644))
	la, err := module{}.CLILaunchArgs(harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Binary: func() (string, error) { return bin, nil }}}}, harness.SessionLaunch{CLI: "/w", WorkbenchID: 7})
	require.NoError(t, err)
	c := adapter{}.LaunchCommand(sessionagent.Start{SessionID: testSession, Binary: &la, Resume: true})
	cmd := exec.Command(zsh, "-l", "-c", c.Command)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin", "HOME=" + dir, "ZDOTDIR=" + dir,
		harness.LaunchExportsEnv + "=export OPENCODE_CONFIG_DIR=/ours/opencode WATCHTOWER_SESSION_ID=" + testSession}, c.Env...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Equal(t, "/ours/opencode|"+testSession+"|unset", string(out))
}

func TestOpenCodeLaunchArgsWithoutBinary(t *testing.T) {
	_, err := module{}.CLILaunchArgs(harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Binary: func() (string, error) { return "", nil }}}}, harness.SessionLaunch{CLI: "/w", WorkbenchID: 7})
	assert.ErrorIs(t, err, harness.ErrBinaryNotFound)
}

func TestOpenCodeSessionID(t *testing.T) {
	assert.True(t, harness.ValidSessionID(ID, testSession))
	for _, bad := range []string{"", "7d3c1e8a-0000-4000-8000-000000000001", testSession + "'", "ses_../../../../../../../../x"} {
		assert.False(t, harness.ValidSessionID(ID, bad), bad)
	}
}

// The ids a start mints are in OpenCode's own format and never repeat.
func TestOpenCodeMintedIDAccepted(t *testing.T) {
	format := harness.SessionIDFormatOf(ID)
	require.NotNil(t, format)
	shape := regexp.MustCompile(`^ses_[0-9A-Za-z]{26}$`)
	seen := map[string]bool{}
	for range 1000 {
		id := format.New()
		require.Regexp(t, shape, id)
		require.True(t, harness.ValidSessionID(ID, id), id)
		require.False(t, seen[id], "minted twice: %s", id)
		seen[id] = true
	}
}

// What later tasks bring answers "nothing here", never a made-up state.
func TestOpenCodeAdapterAnswersNothingYet(t *testing.T) {
	a := adapter{}
	_, err := a.Transcript(sessionagent.Row{}).OwnerText(100)
	assert.ErrorIs(t, err, terminal.ErrNoTranscript)
	_, ok := a.Transcript(sessionagent.Row{}).ImportFile()
	assert.False(t, ok)
	outcome, _, err := a.Probe(sessionagent.Row{}, nil, time.Time{})
	require.NoError(t, err)
	assert.Equal(t, sessionagent.ProbeUnknown, outcome)
	_, pulls := a.Watch()
	assert.False(t, pulls)
	_, err = a.Normalize(nil)
	assert.True(t, errors.Is(err, io.EOF))
	_, err = a.Normalize([]byte("not json"))
	assert.Error(t, err)
}
