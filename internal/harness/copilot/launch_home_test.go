package copilot

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
)

// setLoginHome makes the login shell answer home; ok false is a shell that
// gives no answer.
func setLoginHome(t *testing.T, home string, ok bool) {
	t.Helper()
	prev := loginHome
	loginHome = func() (string, bool) { return home, ok }
	t.Cleanup(func() { loginHome = prev })
}

// ownHomes is a machine with no COPILOT_HOME in this process: user is its
// ~/.copilot, not created.
func ownHomes(t *testing.T) (user string) {
	t.Helper()
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("COPILOT_HOME", "")
	return filepath.Join(h, ".copilot")
}

// launchIn is one launch with the module's own home lookup.
func launchIn(t *testing.T) harness.LaunchArgs {
	t.Helper()
	bin := standInBinary(t)
	la, err := Module{}.CLILaunchArgs(harness.Env{
		Config: &config.Config{Agents: map[string]config.AgentConfig{string(ID): {Path: bin}}}},
		harness.SessionLaunch{CLI: fakeWatchtower, WorkbenchID: 7, SessionID: sid, RuntimeDir: t.TempDir()})
	require.NoError(t, err)
	return la
}

// The session and the hook file use one home: the process's COPILOT_HOME,
// else the login shell's, both written into the launch; else ~/.copilot,
// which needs no variable. A shell with no answer pins nothing.
func TestCopilotLaunchHome(t *testing.T) {
	user := ownHomes(t)
	login, own := t.TempDir(), t.TempDir()
	for name, c := range map[string]struct {
		env, login string
		ok         bool
		want       string
		pinned     bool
	}{
		"process":         {own, login, true, own, true},
		"login only":      {"", login, true, login, true},
		"none set":        {"", "", true, user, false},
		"relative is not": {"rel", "", true, user, false},
		"no answer":       {"", "", false, user, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("COPILOT_HOME", c.env)
			setLoginHome(t, c.login, c.ok)
			la := launchIn(t)
			assert.Equal(t, c.want, la.Home)
			var want []string
			if c.pinned {
				want = []string{"COPILOT_HOME=" + c.want}
			}
			assert.Equal(t, want, la.Env)
			require.NoError(t, Module{}.InstallUser(harness.Env{}, fakeWatchtower))
			assert.FileExists(t, filepath.Join(c.want, "hooks", "watchtower.json"))
			require.NoError(t, Module{}.RemoveUser(harness.Env{}))
		})
	}
}

// The launch's home wins over the one the login shell's profile exports,
// and the host's own environment of the run names it too (the feed).
func TestCopilotLaunchPinsTheHome(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "copilot")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\nprintf %s \"$COPILOT_HOME\"\n"), 0o700))
	lc := adapter{}.LaunchCommand(sessionagent.Start{SessionID: sid,
		Binary: &sessionagent.LaunchArgs{Binary: bin, Env: []string{"COPILOT_HOME=/opt/acme it's/home"}}})
	assert.Contains(t, lc.Env, "COPILOT_HOME=/opt/acme it's/home")
	cmd := exec.Command("/bin/sh", "-c", "export COPILOT_HOME=/profile; "+lc.Command)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, lc.Env...)
	out, err := cmd.Output() // waits: the stand-in exits at once
	require.NoError(t, err)
	assert.Equal(t, "/opt/acme it's/home", string(out))
}

// An answer is asked for once; a failure is asked for again.
func TestCopilotLoginHomeRemembersAnswers(t *testing.T) {
	asked := 0
	ask := rememberAnswer(func() (string, error) {
		if asked++; asked == 1 {
			return "", errors.New("timed out")
		}
		return "/opt/acme/home", nil
	})
	_, ok := ask()
	assert.False(t, ok)
	for range 2 {
		home, ok := ask()
		assert.True(t, ok)
		assert.Equal(t, "/opt/acme/home", home)
	}
	assert.Equal(t, 2, asked)
}

// A session is taken for never created only when every home it could be in
// was read and has none; anything else is resumed.
func TestCopilotNeverRan(t *testing.T) {
	mk := func(t *testing.T, parts ...string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Join(parts...), 0o700))
	}
	for name, c := range map[string]struct {
		want  bool
		setup func(t *testing.T, user, login string)
	}{
		"nothing anywhere":    {true, func(*testing.T, string, string) {}},
		"another session":     {true, func(t *testing.T, _, login string) { mk(t, login, "session-state", otherSID) }},
		"its folder":          {false, func(t *testing.T, _, login string) { mk(t, login, "session-state", sid) }},
		"in the default home": {false, func(t *testing.T, user, _ string) { mk(t, user, "session-state", sid) }},
		"unreadable folder": {false, func(t *testing.T, _, login string) {
			mk(t, login, "session-state")
			require.NoError(t, os.Chmod(filepath.Join(login, "session-state"), 0))
			t.Cleanup(func() { _ = os.Chmod(filepath.Join(login, "session-state"), 0o700) })
		}},
		"a chosen home that is gone": {false, func(t *testing.T, _, login string) { require.NoError(t, os.Remove(login)) }},
		"sessions linked to a disk that is gone": {false, func(t *testing.T, _, login string) {
			require.NoError(t, os.Symlink(filepath.Join(login, "gone"), filepath.Join(login, "session-state")))
		}},
		"no answer from the login shell": {false, func(t *testing.T, _, _ string) { setLoginHome(t, "", false) }},
	} {
		t.Run(name, func(t *testing.T) {
			user, login := ownHomes(t), t.TempDir()
			setLoginHome(t, login, true)
			c.setup(t, user, login)
			assert.Equal(t, c.want, launchIn(t).NeverRan)
		})
	}
}
