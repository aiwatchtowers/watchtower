package copilot

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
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
	t.Setenv("WATCHTOWER_TERMINAL_SESSION_ID", "")
	return filepath.Join(h, ".copilot")
}

// launchIn is one launch with the module's own home lookup.
func launchIn(t *testing.T) harness.LaunchArgs { return launchWith(t, t.TempDir()) }

// launchWith is launchIn with its files in dir.
func launchWith(t *testing.T, dir string) harness.LaunchArgs { return launchRan(t, dir, false) }

// launchRan is launchWith for a row that knows a run of the session, or none.
func launchRan(t *testing.T, dir string, ran bool) harness.LaunchArgs {
	t.Helper()
	bin := standInBinary(t)
	la, err := Module{}.CLILaunchArgs(harness.Env{
		Config: &config.Config{Agents: map[string]config.AgentConfig{string(ID): {Path: bin}}}},
		harness.SessionLaunch{CLI: fakeWatchtower, WorkbenchID: 7, SessionID: sid, RuntimeDir: dir, Ran: ran})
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
			assert.Equal(t, c.want, la.Home.Dir)
			want := []string{noToolCache}
			if c.pinned {
				want = append(want, "COPILOT_HOME="+c.want)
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

// Only the session's events file is a trace of it. Copilot 1.0.129 makes the
// session's folder at startup and leaves it without that file when no prompt
// came; --resume of such a session fails. A home that is not there holds
// none; one that cannot be read says nothing.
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
		"another session":     {true, func(t *testing.T, _, login string) { holdSession(t, login, otherSID) }},
		"started, no prompt":  {true, func(t *testing.T, _, login string) { startupFolder(t, login, sid) }},
		"its events file":     {false, func(t *testing.T, _, login string) { holdSession(t, login, sid) }},
		"in the default home": {false, func(t *testing.T, user, _ string) { holdSession(t, user, sid) }},
		"unreadable folder": {false, func(t *testing.T, _, login string) {
			mk(t, login, "session-state")
			require.NoError(t, os.Chmod(filepath.Join(login, "session-state"), 0))
			t.Cleanup(func() { _ = os.Chmod(filepath.Join(login, "session-state"), 0o700) })
		}},
		"no file in its place":           {false, func(t *testing.T, _, login string) { mk(t, login, "session-state", sid, eventsFile) }},
		"a chosen home that is gone":     {true, func(t *testing.T, _, login string) { require.NoError(t, os.Remove(login)) }},
		"no answer from the login shell": {true, func(t *testing.T, _, _ string) { setLoginHome(t, "", false) }},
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
	assert.Equal(t, home, la.Home.Dir)
	assert.True(t, la.NeverRan)
	require.NoError(t, Module{}.InstallUser(e, fakeWatchtower))
	assert.FileExists(t, filepath.Join(home, "hooks", "watchtower.json"))
}

// recordHomes are the homes of a rule: ~/.copilot and two chosen ones.
type recordHomes struct{ user, a, b string }

// startupFolder is what Copilot 1.0.129 leaves of a session with no prompt.
func startupFolder(t *testing.T, home, id string) string {
	t.Helper()
	dir := filepath.Join(home, "session-state", id)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	return dir
}

// holdSession is startupFolder after the first prompt: with the events file.
func holdSession(t *testing.T, home, id string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(startupFolder(t, home, id), eventsFile), []byte("{}\n"), 0o600))
}

// The rules of the recorded home, a case or more for each row of the table
// in the plan's as-built notes (Task C8). Each launch is
// followed by the hooks' install, as a start does it, and made twice: what
// the first leaves behind must not change the second. No launch creates a
// home but an unpinned ~/.copilot.
func TestCopilotRecordRules(t *testing.T) {
	inUser := func(h recordHomes) string { return h.user }
	inA := func(h recordHomes) string { return h.a }
	inB := func(h recordHomes) string { return h.b }
	none := func(recordHomes) string { return "" }
	nothing := func(*testing.T, recordHomes) {}
	hold := func(homes ...func(recordHomes) string) func(*testing.T, recordHomes) {
		return func(t *testing.T, h recordHomes) {
			t.Helper()
			for _, home := range homes {
				holdSession(t, home(h), sid)
			}
		}
	}
	drop := func(home func(recordHomes) string) func(*testing.T, recordHomes) {
		return func(t *testing.T, h recordHomes) { require.NoError(t, os.RemoveAll(home(h))) }
	}
	startup := func(home func(recordHomes) string) func(*testing.T, recordHomes) {
		return func(t *testing.T, h recordHomes) { startupFolder(t, home(h), sid) }
	}
	recreate := func(home func(recordHomes) string) func(*testing.T, recordHomes) {
		return func(t *testing.T, h recordHomes) {
			drop(home)(t, h)
			require.NoError(t, os.MkdirAll(filepath.Join(home(h), "session-state"), 0o700))
		}
	}
	noAnswer := func(recordHomes) string { return "no answer" }
	type home = func(recordHomes) string
	for name, c := range map[string]struct {
		rec    home // of an earlier launch; none is no record
		before func(*testing.T, recordHomes)
		login  home // the login shell's home now
		used   home
		pinned string // which launches pin it: "both", "second" (from the record), "" for none
		after  home
		never  bool // never_ran, the same for both launches
	}{
		// No record, and the session is seen nowhere.
		"new, chosen":                      {none, nothing, inA, inA, "both", inA, true},
		"new, default":                     {none, nothing, none, inUser, "second", inUser, true},
		"no record, the chosen is missing": {none, drop(inA), inA, inA, "both", inA, true},
		"new, no answer":                   {none, nothing, noAnswer, inUser, "", none, true},
		// The session is seen: it stays there, the certain choice first.
		"no record, the session is there":        {none, hold(inA), inA, inA, "both", inA, false},
		"no record, the session is in user":      {none, hold(inUser), inA, inUser, "both", inUser, false},
		"no answer, the session is in user":      {none, hold(inUser), noAnswer, inUser, "", none, false},
		"moved along":                            {inA, hold(inA, inB), inB, inB, "both", inB, false},
		"moved, the old one gone":                {inA, func(t *testing.T, h recordHomes) { hold(inB)(t, h); drop(inA)(t, h) }, inB, inB, "both", inB, false},
		"moved to the default":                   {inA, hold(inUser), none, inUser, "", inUser, false},
		"unchanged":                              {inA, hold(inA), inA, inA, "both", inA, false},
		"variable changed":                       {inA, hold(inA), inB, inA, "both", inA, false},
		"variable gone":                          {inA, hold(inA), none, inA, "both", inA, false},
		"variable set since the default":         {inUser, hold(inUser), inA, inUser, "both", inUser, false},
		"no answer, chosen record":               {inA, hold(inA), noAnswer, inA, "both", inA, false},
		"no answer, default record":              {inUser, hold(inUser), noAnswer, inUser, "both", inUser, false},
		"no answer, the record before the guess": {inA, hold(inA, inUser), noAnswer, inA, "both", inA, false},
		"no answer, the session is in the guess": {inA, hold(inUser), noAnswer, inUser, "both", inUser, false},
		// A record, and the session is seen nowhere: the record stays its
		// home, and says nothing about a run.
		"started without a prompt":            {inA, startup(inA), inA, inA, "both", inA, true},
		"started without a prompt, changed":   {inA, startup(inA), inB, inA, "both", inA, true},
		"other sessions, changed":             {inA, func(t *testing.T, h recordHomes) { holdSession(t, h.a, otherSID) }, inB, inA, "both", inA, true},
		"no session-state":                    {inA, nothing, inA, inA, "both", inA, true},
		"no session-state, changed":           {inA, nothing, inB, inA, "both", inA, true},
		"recreated empty":                     {inA, recreate(inA), inA, inA, "both", inA, true},
		"recreated empty, changed":            {inA, recreate(inA), inB, inA, "both", inA, true},
		"default recreated empty":             {inUser, recreate(inUser), none, inUser, "both", inUser, true},
		"default recreated, variable":         {inUser, recreate(inUser), inB, inUser, "both", inUser, true},
		"record missing":                      {inA, drop(inA), inA, inA, "both", inA, true},
		"record missing, variable changed":    {inA, drop(inA), inB, inA, "both", inA, true},
		"record missing, variable gone":       {inA, drop(inA), none, inA, "both", inA, true},
		"default missing, variable set":       {inUser, drop(inUser), inB, inUser, "both", inUser, true},
		"no answer, default record, not seen": {inUser, nothing, noAnswer, inUser, "both", inUser, true},
		"not seen, and the choice is missing": {inA, drop(inB), inB, inA, "both", inA, true},
		// A record whose home cannot be read says nothing.
		"record unreadable": {inA, func(t *testing.T, h recordHomes) {
			dir := filepath.Dir(startupFolder(t, h.a, sid))
			require.NoError(t, os.Chmod(dir, 0))
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		}, inB, inA, "both", inA, false},
	} {
		t.Run(name, func(t *testing.T) {
			h, dir := recordHomes{user: ownHomes(t), a: t.TempDir(), b: t.TempDir()}, t.TempDir()
			if rec := c.rec(h); rec != "" {
				setLoginHome(t, "", true)
				if rec != h.user {
					setLoginHome(t, rec, true)
				}
				la := launchWith(t, dir)
				require.NoError(t, Module{}.InstallUser(harness.Env{LaunchHome: la.Home}, fakeWatchtower))
				require.Equal(t, rec, recordedHome(dir, sid))
			}
			c.before(t, h)
			login, silent := c.login(h), false
			if login == "no answer" {
				login, silent = "", true
			}
			setLoginHome(t, login, !silent)
			used := c.used(h)
			_, err := os.Stat(used)
			missing := err != nil && (c.pinned == "both" || silent) // else the launch makes it
			for i := range 2 {
				la := launchWith(t, dir)
				assert.Equal(t, used, la.Home.Dir)
				env := []string{noToolCache}
				if c.pinned == "both" || c.pinned == "second" && i == 1 {
					env = append(env, "COPILOT_HOME="+used)
				}
				assert.Equal(t, env, la.Env)
				assert.Equal(t, c.after(h), recordedHome(dir, sid))
				assert.Equal(t, c.never, la.NeverRan, "launch %d", i+1)
				ran := launchRan(t, dir, true)
				assert.False(t, ran.NeverRan, "the row knows a run")
				assert.Empty(t, ran.Unchecked)
				assert.Equal(t, la.Home.Dir, ran.Home.Dir, "the row's word changes no home")
				err := Module{}.InstallUser(harness.Env{LaunchHome: la.Home}, fakeWatchtower)
				if missing {
					require.ErrorIs(t, err, errHomeMissing)
					assert.NoDirExists(t, used)
				} else {
					require.NoError(t, err)
					assert.FileExists(t, filepath.Join(used, "hooks", hookFileName))
				}
			}
		})
	}
}

// The row's word and the state of the session's home together: a row with a
// run's mark or a transcript path is never "never ran", whatever the disk
// says; without either, a home that could not be asked is said (Unchecked)
// from the second launch on, and never at the first.
func TestCopilotRecordRulesWithTheRow(t *testing.T) {
	const noAnswer = "no answer"
	for name, c := range map[string]struct {
		rec, login bool // recorded by the launch before; the shell answers now
		breaks     func(t *testing.T, home string)
		never      bool   // with no word of the row
		doubt      string // the start of Unchecked after its folder
	}{
		"present, with sessions": {true, true, func(t *testing.T, home string) { holdSession(t, home, otherSID) }, true, ""},
		"holds the session":      {true, true, func(t *testing.T, home string) { holdSession(t, home, sid) }, false, ""},
		"empty":                  {true, true, func(*testing.T, string) {}, true, ""},
		"missing":                {true, true, func(t *testing.T, home string) { require.NoError(t, os.RemoveAll(home)) }, true, " is not there"},
		"dead link": {true, true, func(t *testing.T, home string) {
			require.NoError(t, os.RemoveAll(home))
			require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "gone"), home))
		}, true, " is not there"},
		"session-state is a dead link": {true, true, func(t *testing.T, home string) {
			require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "gone"), filepath.Join(home, "session-state")))
		}, true, "/session-state is a link to a folder that is not there"},
		"the session's folder is a dead link": {true, true, func(t *testing.T, home string) {
			require.NoError(t, os.Remove(startupFolder(t, home, sid)))
			require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "gone"), filepath.Join(home, "session-state", sid)))
		}, true, "/session-state/" + sid + " is a link to a folder that is not there"},
		"the events file is a dead link": {true, true, func(t *testing.T, home string) {
			require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "gone"), filepath.Join(startupFolder(t, home, sid), eventsFile)))
		}, true, "/session-state/" + sid + "/" + eventsFile + " is a link to a file that is not there"},
		"unreadable": {true, true, func(t *testing.T, home string) {
			dir := filepath.Dir(startupFolder(t, home, sid))
			require.NoError(t, os.Chmod(dir, 0))
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		}, false, ""},
		"no answer, recorded":         {true, false, func(*testing.T, string) {}, true, ""},
		"no answer, record missing":   {true, false, func(t *testing.T, home string) { require.NoError(t, os.RemoveAll(home)) }, true, " is not there"},
		"no answer, nothing recorded": {false, false, func(*testing.T, string) {}, true, noAnswer},
	} {
		for _, row := range []struct {
			name, turns, path string
			ran               bool
		}{
			{"no word", "", "", false},
			{"mark", `{"since":"2026-01-01T00:00:00Z"}`, "", true},
			{"path", "", "/opt/acme/events.jsonl", true},
			{"both", `{"since":"2026-01-01T00:00:00Z"}`, "/opt/acme/events.jsonl", true},
			{"broken turns", `{"since":`, "", false},
		} {
			t.Run(name+"/"+row.name, func(t *testing.T) {
				user, home, dir := ownHomes(t), filepath.Join(t.TempDir(), "home"), t.TempDir()
				require.NoError(t, os.Mkdir(home, 0o700))
				d := db.OpenTestDB(t)
				res, err := d.Exec(`INSERT INTO terminal_sessions (kind, title, folder_path, agent_session_id, agent_turns, agent_transcript_path)
					VALUES ('copilot', 's', '/tmp/acme', ?, NULLIF(?, ''), NULLIF(?, ''))`, sid, row.turns, row.path)
				require.NoError(t, err)
				id, err := res.LastInsertId()
				require.NoError(t, err)
				ran, err := d.TerminalConversationRan(context.Background(), id, sid)
				require.NoError(t, err)
				require.Equal(t, row.ran, ran)

				answer := func(ok bool) { setLoginHome(t, map[bool]string{true: home}[ok], ok) }
				answer(c.rec)
				first := launchRan(t, dir, false)
				assert.True(t, first.NeverRan)
				assert.Empty(t, first.Unchecked, "a session's first launch has nothing to doubt")
				c.breaks(t, home)
				answer(c.login)
				for range 2 {
					la := launchRan(t, dir, ran)
					assert.Equal(t, c.never && !row.ran, la.NeverRan)
					switch {
					case row.ran || c.doubt == "":
						assert.Empty(t, la.Unchecked)
					case c.doubt == noAnswer:
						assert.Contains(t, la.Unchecked, "the login shell did not say")
						assert.Contains(t, la.Unchecked, user)
					default:
						kind := map[bool]string{true: "file", false: "folder"}[strings.Contains(c.doubt, "link to a file")]
						assert.Equal(t, "the Copilot "+kind+" "+home+c.doubt, la.Unchecked)
					}
				}
			})
		}
	}
}

// A mistyped COPILOT_HOME stays its session's home after the variable is
// fixed; a new conversation of the row (Start fresh: another id) takes the
// fixed one.
func TestCopilotMistypedHomeStaysUntilStartFresh(t *testing.T) {
	ownHomes(t)
	wrong, right, dir := filepath.Join(t.TempDir(), "typo"), t.TempDir(), t.TempDir()
	setLoginHome(t, wrong, true)
	launchWith(t, dir)
	setLoginHome(t, right, true)
	assert.Equal(t, wrong, launchWith(t, dir).Home.Dir)
	fresh, err := Module{}.CLILaunchArgs(harness.Env{Config: &config.Config{Agents: map[string]config.AgentConfig{
		string(ID): {Path: standInBinary(t)}}}},
		harness.SessionLaunch{CLI: fakeWatchtower, WorkbenchID: 7, SessionID: otherSID, RuntimeDir: dir})
	require.NoError(t, err)
	assert.Equal(t, right, fresh.Home.Dir)
	assert.Empty(t, fresh.Unchecked)
}

// COPILOT_HOME in a process of a Watchtower session is that session's pin,
// not the owner's choice: a launch from there does not take it, and our MCP
// server is not given it.
func TestCopilotPinStaysInItsSession(t *testing.T) {
	user, pin, dir := ownHomes(t), t.TempDir(), t.TempDir()
	t.Setenv("COPILOT_HOME", pin)
	setLoginHome(t, "", true)
	assert.Equal(t, pin, launchWith(t, dir).Home.Dir)
	raw, err := os.ReadFile(mcpConfigPath(dir, sid))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), `"COPILOT_HOME"`)
	t.Setenv("WATCHTOWER_TERMINAL_SESSION_ID", "41")
	la := launchIn(t)
	assert.Equal(t, user, la.Home.Dir)
	assert.Equal(t, []string{noToolCache}, la.Env)
}

// The login shell gives what the owner's profile sets, not what this process
// holds.
func TestCopilotLoginHomeIsNotThisProcesss(t *testing.T) {
	t.Setenv("COPILOT_HOME", "/opt/acme/pin")
	harnesstest.SetLoginShell(t, "eval \"$3\"\n")
	got, ok := rememberAnswer(askLoginHome)(context.Background())
	assert.True(t, ok)
	assert.Empty(t, got)
}

// A new conversation inside Copilot has an id no launch file is named after:
// its home is the recorded one that holds it.
func TestCopilotNewIDTakesTheRecordedHome(t *testing.T) {
	user, home, dir := ownHomes(t), t.TempDir(), t.TempDir()
	setLoginHome(t, home, true)
	launchWith(t, dir)
	setLoginHome(t, "", true)
	e := harness.Env{LaunchDir: dir, Session: otherSID}
	startupFolder(t, home, otherSID)
	assert.Equal(t, user, adapter{}.Home(e))
	holdSession(t, home, otherSID)
	assert.Equal(t, home, adapter{}.Home(e))
	assert.Equal(t, home, recordedHome(dir, otherSID))
}

// The conversations of a row read the folder of launch files once, however
// many of its ids have no record of their own.
func TestCopilotConversationsReadTheRecordsOnce(t *testing.T) {
	ownHomes(t)
	d := db.OpenTestDB(t)
	res, err := d.Exec(`INSERT INTO terminal_sessions (kind, title, folder_path, agent_session_id)
		VALUES ('copilot', 's', ?, ?)`, t.TempDir(), sid)
	require.NoError(t, err)
	row, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO terminal_session_agent_sessions (terminal_session_id, agent_session_id, first_seen_at)
		VALUES (?, ?, '2026-01-01T00:00:00Z')`, row, otherSID)
	require.NoError(t, err)
	reads, prev := 0, readLaunchDir
	readLaunchDir = func(dir string) ([]os.DirEntry, error) { reads++; return prev(dir) }
	t.Cleanup(func() { readLaunchDir = prev })
	all, err := adapter{}.AllConversations(context.Background(), d, row, "", "", harness.Env{LaunchDir: t.TempDir()})
	require.NoError(t, err)
	assert.Len(t, all, 2)
	assert.Equal(t, 1, reads)
}

// A pipe or a link in the place of a launch file is no record, and no reader
// waits for its other end.
func TestCopilotRecordIsARegularFile(t *testing.T) {
	ownHomes(t)
	dir := t.TempDir()
	require.NoError(t, syscall.Mkfifo(mcpConfigPath(dir, sid), 0o600))
	done := make(chan string, 1)
	go func() { done <- recordedHome(dir, sid) }()
	select {
	case home := <-done:
		assert.Empty(t, home)
	case <-time.After(5 * time.Second):
		w, err := os.OpenFile(mcpConfigPath(dir, sid), os.O_RDWR, 0) // frees the reader
		require.NoError(t, err)
		_ = w.Close()
		t.Fatal("the read waits for a writer")
	}
}

// The removal visits each recorded home; a file that is not ours stays there
// and is named, and the others go all the same.
func TestCopilotRemoveUserFromRecordedHomes(t *testing.T) {
	user, first, second, dir := ownHomes(t), t.TempDir(), t.TempDir(), t.TempDir()
	for id, home := range map[string]string{sid: first, otherSID: second} {
		_, err := writeMCPConfig(dir, id, []byte(`{"mcpServers":{"watchtower-workbench":{"env":{"WATCHTOWER_COPILOT_HOME":"`+home+`"}}}}`))
		require.NoError(t, err)
		require.NoError(t, Module{}.InstallUser(harness.Env{LaunchHome: &harness.LaunchHome{Dir: home, Chosen: true}}, fakeWatchtower))
	}
	setLoginHome(t, "", true)
	require.NoError(t, Module{}.InstallUser(harness.Env{}, fakeWatchtower))
	foreign := filepath.Join(first, "hooks", hookFileName)
	require.NoError(t, os.WriteFile(foreign, []byte("{}"), 0o600))
	require.Error(t, Module{}.RemoveUser(harness.Env{LaunchDir: dir}))
	assert.FileExists(t, foreign)
	assert.NoFileExists(t, filepath.Join(second, "hooks", hookFileName))
	assert.NoFileExists(t, filepath.Join(user, "hooks", hookFileName))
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

	// An earlier id of the row (before Start fresh) is found in its own home.
	const older = "00000000-0000-4000-8000-0000000000aa"
	other := t.TempDir()
	_, err = writeMCPConfig(dir, older, []byte(`{"mcpServers":{"watchtower-workbench":{"env":{"WATCHTOWER_COPILOT_HOME":"`+other+`"}}}}`))
	require.NoError(t, err)
	olderLog := filepath.Join(other, "session-state", older, "events.jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(olderLog), 0o700))
	require.NoError(t, os.WriteFile(olderLog, []byte("{}\n"), 0o600))
	_, err = d.Exec(`INSERT INTO terminal_session_agent_sessions (terminal_session_id, agent_session_id, first_seen_at)
		VALUES (?, ?, '2026-01-01T00:00:00Z')`, row, older)
	require.NoError(t, err)
	all, err = adapter{}.AllConversations(context.Background(), d, row, "", "", harness.Env{})
	require.NoError(t, err)
	paths := []string{}
	for _, c := range all {
		p, err := filepath.EvalSymlinks(c.Path)
		require.NoError(t, err)
		paths = append(paths, p)
	}
	olderLog, err = filepath.EvalSymlinks(olderLog)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{resolved, olderLog}, paths)

	require.NoError(t, os.WriteFile(mcpConfigPath(dir, sid), []byte(`{"mcpServers":`), 0o600))
	assert.Empty(t, recordedHome(dir, sid))
	assert.Equal(t, user, adapter{}.Home(e))
	assert.Empty(t, recordedHome(dir, "../"+sid))
}
