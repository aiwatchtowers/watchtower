package copilot

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/harness/harnesstest"
	"watchtower/internal/sessionagent"
)

// setLoginHome makes the login shell answer home; ok false is a shell that
// gives no answer.
func setLoginHome(t *testing.T, home string, ok bool) {
	t.Helper()
	prev := loginHome
	loginHome = func(context.Context) (string, bool) { return home, ok }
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
func launchIn(t *testing.T) harness.LaunchArgs { return launchWith(t, t.TempDir()) }

// launchWith is launchIn with its files in dir.
func launchWith(t *testing.T, dir string) harness.LaunchArgs {
	t.Helper()
	bin := standInBinary(t)
	la, err := Module{}.CLILaunchArgs(harness.Env{
		Config: &config.Config{Agents: map[string]config.AgentConfig{string(ID): {Path: bin}}}},
		harness.SessionLaunch{CLI: fakeWatchtower, WorkbenchID: 7, SessionID: sid, RuntimeDir: dir})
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
	ask := rememberAnswer(func(context.Context) (string, error) {
		if asked++; asked == 1 {
			return "", errors.New("timed out")
		}
		return "/opt/acme/home", nil
	})
	_, ok := ask(context.Background())
	assert.False(t, ok)
	for range 2 {
		home, ok := ask(context.Background())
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

// The real lookup against a profile that prints: the home is what it sets;
// a relative one is none; a shell that says nothing gave no answer.
func TestCopilotLoginHomeOfANoisyProfile(t *testing.T) {
	for name, c := range map[string]struct {
		body, want string
		ok         bool
	}{
		"set":      {"echo /etc/motd; COPILOT_HOME=\"/opt/acme it's home\"; eval \"$3\"; echo bye\n", "/opt/acme it's home", true},
		"not set":  {"echo /etc/motd; unset COPILOT_HOME; eval \"$3\"\n", "", true},
		"relative": {"COPILOT_HOME=rel; eval \"$3\"\n", "", true},
		"silent":   {"exit 0\n", "", false},
		"banner":   {"echo /etc/motd\n", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			harnesstest.SetLoginShell(t, c.body)
			got, ok := rememberAnswer(askLoginHome)(context.Background())
			assert.Equal(t, c.ok, ok)
			assert.Equal(t, c.want, got)
		})
	}
}

// A cancelled launch ends the login shell it asked, and keeps no answer.
func TestCopilotLaunchHomeEndsWithItsContext(t *testing.T) {
	ownHomes(t)
	hung := harnesstest.SetHungLoginShell(t)
	prev := loginHome
	loginHome = rememberAnswer(askLoginHome)
	t.Cleanup(func() { loginHome = prev })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var home harness.LaunchHome
	done := make(chan struct{})
	go func() {
		defer close(done)
		home = Module{}.ResolveLaunchHome(ctx, harness.Env{})
	}()
	require.NoError(t, hung.Started())
	start := time.Now()
	cancel()
	require.NoError(t, hung.Join(done))
	assert.Less(t, time.Since(start), harness.LoginShellTimeout/2)
	assert.Equal(t, harness.LaunchHome{Dir: filepath.Join(hung.Dir, ".copilot")}, home)
	require.NoError(t, hung.Gone())
}

// The home a caller resolved is the one used: no step asks again.
func TestCopilotLaunchUsesTheResolvedHome(t *testing.T) {
	ownHomes(t)
	prev := loginHome
	loginHome = func(context.Context) (string, bool) { t.Error("the login shell was asked"); return "", false }
	t.Cleanup(func() { loginHome = prev })
	home := t.TempDir()
	e := harness.Env{Config: &config.Config{Agents: map[string]config.AgentConfig{string(ID): {Path: standInBinary(t)}}},
		LaunchHome: &harness.LaunchHome{Dir: home, Chosen: true, Login: home, LoginKnown: true}}
	la, err := Module{}.CLILaunchArgs(e, harness.SessionLaunch{CLI: fakeWatchtower, WorkbenchID: 7, SessionID: sid, RuntimeDir: t.TempDir()})
	require.NoError(t, err)
	assert.Equal(t, home, la.Home)
	assert.True(t, la.NeverRan)
	require.NoError(t, Module{}.InstallUser(e, fakeWatchtower))
	assert.FileExists(t, filepath.Join(home, "hooks", "watchtower.json"))
}

// Each launch leaves the session's home beside its files, and the next one
// goes back to it when COPILOT_HOME has changed since, unless the session is
// in the new home, or was read to be in neither.
func TestCopilotLaunchReturnsToTheSessionsHome(t *testing.T) {
	type homes struct{ first, second, user string }
	hold := func(t *testing.T, home string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Join(home, "session-state", sid), 0o700))
	}
	for name, c := range map[string]struct {
		between func(t *testing.T, h homes) // the login shell answers second unless this says else
		want    func(h homes) string
		never   bool
	}{
		"the session is in the first": {func(t *testing.T, h homes) { hold(t, h.first) },
			func(h homes) string { return h.first }, false},
		"moved along": {func(t *testing.T, h homes) { hold(t, h.first); hold(t, h.second) },
			func(h homes) string { return h.second }, false},
		"never ran": {func(*testing.T, homes) {}, func(h homes) string { return h.second }, true},
		"the first is not mounted": {func(t *testing.T, h homes) { require.NoError(t, os.Remove(h.first)) },
			func(h homes) string { return h.first }, false},
		"no answer this time": {func(t *testing.T, _ homes) { setLoginHome(t, "", false) },
			func(h homes) string { return h.first }, false},
		"the default now": {func(t *testing.T, h homes) { hold(t, h.first); setLoginHome(t, "", true) },
			func(h homes) string { return h.first }, false},
	} {
		t.Run(name, func(t *testing.T) {
			h, dir := homes{user: ownHomes(t), first: t.TempDir(), second: t.TempDir()}, t.TempDir()
			setLoginHome(t, h.first, true)
			assert.Equal(t, h.first, launchWith(t, dir).Home)
			assert.Equal(t, h.first, recordedHome(dir, sid))
			setLoginHome(t, h.second, true)
			c.between(t, h)
			for range 2 { // the second launch reads what the first wrote
				la := launchWith(t, dir)
				assert.Equal(t, c.want(h), la.Home)
				assert.Equal(t, []string{"COPILOT_HOME=" + c.want(h)}, la.Env)
				assert.Equal(t, c.never, la.NeverRan)
				assert.Equal(t, c.want(h), recordedHome(dir, sid))
			}
		})
	}
}

// A session of ~/.copilot is pinned there once COPILOT_HOME is set; a login
// shell with no answer is a guess, never recorded.
func TestCopilotRecordedHomeOfTheDefault(t *testing.T) {
	user, dir := ownHomes(t), t.TempDir()
	setLoginHome(t, "", false)
	launchWith(t, dir)
	assert.Empty(t, recordedHome(dir, sid))
	setLoginHome(t, "", true)
	assert.Nil(t, launchWith(t, dir).Env)
	assert.Equal(t, user, recordedHome(dir, sid))
	require.NoError(t, os.MkdirAll(filepath.Join(user, "session-state", sid), 0o700))
	setLoginHome(t, t.TempDir(), true)
	assert.Equal(t, []string{"COPILOT_HOME=" + user}, launchWith(t, dir).Env)
}

// What looks for a session later finds its home from the launch's record,
// though this process has no COPILOT_HOME; a broken record is none.
func TestCopilotReadersFindTheSessionsHome(t *testing.T) {
	user, login := ownHomes(t), t.TempDir()
	d, err := db.Open(filepath.Join(t.TempDir(), "watchtower.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	dir := harness.LaunchFilesDir(d.Path())
	setLoginHome(t, login, true)
	launchWith(t, dir)
	setLoginHome(t, "", true) // the variable is gone since
	e := harness.Env{LaunchDir: dir, Session: sid}
	require.ErrorIs(t, Module{}.UserHooksInstalled(e), errNoHookFile)
	require.NoError(t, Module{}.InstallUser(harness.Env{LaunchHome: &harness.LaunchHome{Dir: login}}, standInBinary(t)))
	require.NoError(t, Module{}.UserHooksInstalled(e), "arming looks in the session's home")
	require.ErrorIs(t, Module{}.UserHooksInstalled(harness.Env{}), errNoHookFile)

	assert.Equal(t, user, adapter{}.Home(e), "no session there yet")
	log := filepath.Join(login, "session-state", sid, "events.jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(log), 0o700))
	require.NoError(t, os.WriteFile(log, []byte("{}\n"), 0o600))
	assert.Equal(t, login, adapter{}.Home(e))
	got, ok, err := Module{}.SessionLogFile(harness.Env{LaunchDir: dir}, sid, "")
	require.NoError(t, err)
	assert.True(t, ok)
	resolved, err := filepath.EvalSymlinks(log)
	require.NoError(t, err)
	assert.Equal(t, resolved, got)

	res, err := d.Exec(`INSERT INTO terminal_sessions (kind, title, folder_path, agent_session_id)
		VALUES ('copilot', 's', ?, ?)`, t.TempDir(), sid)
	require.NoError(t, err)
	row, err := res.LastInsertId()
	require.NoError(t, err)
	all, err := adapter{}.AllConversations(context.Background(), d, row, "", "", harness.Env{})
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, resolved, all[0].Path)

	require.NoError(t, os.WriteFile(mcpConfigPath(dir, sid), []byte(`{"mcpServers":`), 0o600))
	assert.Empty(t, recordedHome(dir, sid))
	assert.Equal(t, user, adapter{}.Home(e))
	assert.Empty(t, recordedHome(dir, "../"+sid))
}
