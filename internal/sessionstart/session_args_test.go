package sessionstart

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/harness/harnesstest"
	"watchtower/internal/hub/actions/handlers"
)

// The agent whose flags are made per session is the Copilot module; the
// tests give it a stand-in binary and a temporary home.
const perSessionKind = "copilot"

const perSessionID = "00000000-0000-4000-8000-000000000041"

// launchHost is a LaunchHost over temporary folders: home is the agent's
// home, bin answers the lookup (counted in *lookups).
func launchHost(t *testing.T, bin string, lookups *int) (h LaunchHost, home string) {
	t.Helper()
	home = t.TempDir()
	return LaunchHost{CLI: "/opt/acme/bin/watchtower", RuntimeDir: filepath.Join(t.TempDir(), "launch"),
		Env: harness.Env{Config: &config.Config{}, Overrides: map[harness.ID]harness.Override{perSessionKind: {
			Home:   func() string { return home },
			Binary: func() (string, error) { *lookups++; return bin, nil },
		}}}}, home
}

func (w *world) perSessionRow() int64 {
	w.t.Helper()
	res, err := w.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		VALUES (?, ?, 'Example', ?, ?)`, w.wb, perSessionKind, w.folder, perSessionID)
	require.NoError(w.t, err)
	id, _ := res.LastInsertId()
	return id
}

func (w *world) startNotice(row int64) string {
	w.t.Helper()
	var s string
	require.NoError(w.t, w.db.QueryRow(`SELECT COALESCE(start_notice, '') FROM terminal_sessions WHERE id = ?`, row).Scan(&s))
	return s
}

// An agent whose id the app chooses is planned without the shared launch
// arguments of the other CLI-launched agent, and writes nothing until its
// session is known; then its flags name that session's file and its hooks
// are installed for the stable CLI. The binary is looked up once.
func TestPlanLaunchMakesPerSessionFlags(t *testing.T) {
	w := newWorld(t)
	bin := filepath.Join(w.stub, "bin", "claude") // any executable file
	lookups := 0
	host, home := launchHost(t, bin, &lookups)
	d := w.deps()
	d.LaunchArgs = nil // asking it would answer "not found"
	d.LaunchHost = func() (LaunchHost, error) { return host, nil }

	plan, err := planLaunch(context.Background(), d, perSessionKind, w.wb)
	require.NoError(t, err)
	assert.NoDirExists(t, host.RuntimeDir, "nothing written before the row exists")
	assert.NoDirExists(t, filepath.Join(home, "hooks"))

	row := w.perSessionRow()
	m := Mode{Agent: perSessionKind, SessionID: perSessionID, AutomationRunID: 9, OriginEnv: []string{"EXAMPLE_ORIGIN=x"}}
	la, _, err := plan.forSession(context.Background(), d, w.wb, row, newRowGen, m, "")
	require.NoError(t, err)
	assert.Equal(t, bin, la.Binary)
	assert.Equal(t, 1, lookups, "the login shell is asked once")
	files, err := os.ReadDir(host.RuntimeDir)
	require.NoError(t, err)
	require.Len(t, files, 1)
	path := filepath.Join(host.RuntimeDir, files[0].Name())
	assert.Contains(t, la.Args, "@"+path)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	for _, want := range []string{`"` + SessionRowEnv + `":"` + strconv.FormatInt(row, 10) + `"`, `"` + AutomationRunEnv + `":"9"`, `"EXAMPLE_ORIGIN":"x"`} {
		assert.Contains(t, string(raw), want)
	}
	hooks, err := os.ReadFile(filepath.Join(home, "hooks", "watchtower.json"))
	require.NoError(t, err)
	assert.Contains(t, string(hooks), host.CLI)
	assert.Empty(t, w.startNotice(row))
}

// No binary, or no launch host in this process: the agent is not found
// before any row, and nothing is written.
func TestPlanLaunchPerSessionNotFound(t *testing.T) {
	w := newWorld(t)
	lookups := 0
	host, _ := launchHost(t, "", &lookups)
	d := w.deps()
	for name, seam := range map[string]func() (LaunchHost, error){
		"no host": nil, "no binary": func() (LaunchHost, error) { return host, nil }} {
		d.LaunchHost = seam
		_, err := planLaunch(context.Background(), d, perSessionKind, w.wb)
		var nf *handlers.AgentNotFoundError
		require.ErrorAs(t, err, &nf, name)
		assert.Equal(t, perSessionKind, nf.Agent)
	}
	d.LaunchHost = func() (LaunchHost, error) { return LaunchHost{}, errors.New("no workspace") }
	_, err := planLaunch(context.Background(), d, perSessionKind, w.wb)
	require.ErrorContains(t, err, "no workspace")
	assert.NoDirExists(t, host.RuntimeDir)
}

// Flags that cannot be made (the runtime folder is a file; the binary went
// after the plan) are recorded on the row, with the start's failure notice,
// and returned.
func TestForSessionFailureIsRecorded(t *testing.T) {
	w := newWorld(t)
	bin := filepath.Join(t.TempDir(), "agent")
	writeScript(t, bin, "exit 0\n")
	lookups := 0
	host, _ := launchHost(t, bin, &lookups)
	d := w.deps()
	d.LaunchHost = func() (LaunchHost, error) { return host, nil }
	require.NoError(t, os.WriteFile(host.RuntimeDir, nil, 0o600))
	plan, err := planLaunch(context.Background(), d, perSessionKind, w.wb)
	require.NoError(t, err)
	row := w.perSessionRow()
	m := Mode{Agent: perSessionKind, SessionID: perSessionID}

	_, _, err = plan.forSession(context.Background(), d, w.wb, row, newRowGen, m, "setup did not run")
	require.Error(t, err)
	assert.Contains(t, w.row(row).agentError, "the launch could not be prepared")
	assert.True(t, w.row(row).failed)
	assert.Equal(t, "setup did not run", w.startNotice(row))

	require.NoError(t, os.Remove(host.RuntimeDir))
	require.NoError(t, os.Remove(bin))
	_, _, err = plan.forSession(context.Background(), d, w.wb, row, newRowGen, m, "")
	var nf *handlers.AgentNotFoundError
	require.ErrorAs(t, err, &nf)
	assert.Equal(t, notFoundReason(perSessionKind), w.row(row).agentError)
}

// A hook file another tool wrote is never overwritten: the session launches
// without Watchtower's hooks and its row says so, after the start's own line.
func TestForSessionForeignHookFileIsANotice(t *testing.T) {
	w := newWorld(t)
	lookups := 0
	host, home := launchHost(t, filepath.Join(w.stub, "bin", "claude"), &lookups)
	foreign := filepath.Join(home, "hooks", "watchtower.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(foreign), 0o700))
	require.NoError(t, os.WriteFile(foreign, []byte(`{"mine":true}`), 0o600))
	d := w.deps()
	d.LaunchHost = func() (LaunchHost, error) { return host, nil }
	plan, err := planLaunch(context.Background(), d, perSessionKind, w.wb)
	require.NoError(t, err)
	row := w.perSessionRow()
	require.NoError(t, w.db.SetTerminalSessionStartNotice(context.Background(), row, "Placed."))
	la, _, err := plan.forSession(context.Background(), d, w.wb, row, newRowGen, Mode{Agent: perSessionKind, SessionID: perSessionID}, "")
	require.NoError(t, err)
	assert.NotNil(t, la)
	raw, err := os.ReadFile(foreign)
	require.NoError(t, err)
	assert.JSONEq(t, `{"mine":true}`, string(raw))
	assert.Regexp(t, `^Placed\. Watchtower's .* hooks are not installed`, w.startNotice(row))
	assert.Empty(t, w.row(row).agentError)

	// Launched again and again it is said once, and once the hooks go in it
	// is gone: the start's own line stays all the while.
	launch := func() {
		_, _, err := plan.forSession(context.Background(), d, w.wb, row, newRowGen, Mode{Agent: perSessionKind, SessionID: perSessionID}, "")
		require.NoError(t, err)
	}
	first := w.startNotice(row)
	launch()
	assert.Equal(t, first, w.startNotice(row))
	require.NoError(t, os.Remove(foreign))
	launch()
	assert.Equal(t, "Placed.", w.startNotice(row))
	launch()
	assert.Equal(t, "Placed.", w.startNotice(row))
}

// Only the agent's own sentences, the hooks', the earlier conversation's and
// the fresh start's,
// are taken out of a notice, every copy of them.
// The shared table of the Go/Swift pair: HookNoticeTests (Desktop) runs the
// same file. {name} in a case is one of its texts.
func TestWithHookNotice(t *testing.T) {
	agent, err := harness.Lookup(perSessionKind)
	require.NoError(t, err)
	b, err := os.ReadFile(filepath.Join("testdata", "start_notice.json"))
	require.NoError(t, err)
	var f struct {
		Agent string
		Texts map[string]string
		Cases []struct{ Name, Held, Sentence, Want string }
	}
	require.NoError(t, json.Unmarshal(b, &f))
	require.Equal(t, agent.Info().DisplayName, f.Agent)
	assert.Equal(t, hookNotice(agent, errors.New("a: b. c")), f.Texts["old"])
	assert.Equal(t, hookNotice(agent, errors.New("other")), f.Texts["now"])
	assert.Equal(t, checkNotice(agent, "the folder /opt/acme is not there"), f.Texts["doubt"])
	assert.Equal(t, freshNotice(agent, freshConversationGone), f.Texts["fresh"])
	assert.Equal(t, freshNotice(agent, freshNoConversation), f.Texts["noid"])
	assert.Equal(t, SetupNotRunPrefix, f.Texts["setup"])
	var pairs []string
	for name, text := range f.Texts {
		pairs = append(pairs, "{"+name+"}", text)
	}
	fill := strings.NewReplacer(pairs...).Replace
	require.NotEmpty(t, f.Cases)
	for _, c := range f.Cases {
		got := withHookNotice(fill(c.Held), agent, fill(c.Sentence))
		assert.Equal(t, fill(c.Want), got, c.Name)
		assert.Equal(t, got, withHookNotice(got, agent, fill(c.Sentence)), "%s, once more", c.Name)
	}
}

// ownLookups is a LaunchHost whose lookups run the test's login shell: the
// agent is in a well-known folder of dir, the shell's HOME.
func ownLookups(t *testing.T, dir string) LaunchHost {
	t.Helper()
	t.Setenv("COPILOT_HOME", "")
	bin := filepath.Join(dir, ".local", "bin", "copilot")
	require.NoError(t, os.MkdirAll(filepath.Dir(bin), 0o700))
	writeScript(t, bin, "exit 0\n")
	return LaunchHost{CLI: "/opt/acme/bin/watchtower", RuntimeDir: filepath.Join(t.TempDir(), "launch"),
		Env: harness.Env{Config: &config.Config{}}}
}

// A login shell that hangs costs a launch one timeout, all of it in
// planLaunch: under the locks of forSession none is started, and the home
// found is the one the flags and the hooks use.
func TestPlanLaunchHungLoginShell(t *testing.T) {
	w := newWorld(t)
	hung := harnesstest.SetHungLoginShell(t)
	host := ownLookups(t, hung.Dir)
	d := w.deps()
	d.LaunchHost = func() (LaunchHost, error) { return host, nil }
	var plan launchPlan
	var err error
	done, start := make(chan struct{}), time.Now()
	go func() {
		defer close(done)
		plan, err = planLaunch(context.Background(), d, perSessionKind, w.wb)
	}()
	require.NoError(t, hung.Join(done))
	require.NoError(t, err)
	assert.Less(t, time.Since(start), harness.LoginShellTimeout*3/2)
	require.NoError(t, hung.Gone())

	home := filepath.Join(hung.Dir, ".copilot")
	require.NoError(t, os.Mkdir(home, 0o700)) // a guess is not created
	asked := harnesstest.SetLoginShell(t, "echo x > \"$HOME/asked\"\n")
	la, _, err := plan.forSession(context.Background(), d, w.wb, w.perSessionRow(), newRowGen, Mode{Agent: perSessionKind, SessionID: perSessionID}, "")
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(asked, "asked"))
	assert.Equal(t, home, la.Home.Dir)
	assert.Equal(t, []string{"COPILOT_MCP_TOOL_CACHE=false"}, la.Env, "a guess is not pinned")
	assert.FileExists(t, filepath.Join(home, "hooks", "watchtower.json"))
}

// A cancelled start ends its login shells at once and is no missing agent.
func TestPlanLaunchCancelled(t *testing.T) {
	for name, installed := range map[string]bool{"installed": true, "lookup cut short": false} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			hung := harnesstest.SetHungLoginShell(t)
			host := ownLookups(t, hung.Dir)
			d := w.deps()
			d.LaunchHost = func() (LaunchHost, error) { return host, nil }
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if !installed { // a lookup the cancel cut short finds nothing
				host.Env.Overrides = map[harness.ID]harness.Override{harness.ID(perSessionKind): {
					Binary: func() (string, error) { <-ctx.Done(); return "", harness.ErrBinaryNotFound }}}
			}
			var err error
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, err = planLaunch(ctx, d, perSessionKind, w.wb)
			}()
			require.NoError(t, hung.Started())
			start := time.Now()
			cancel()
			require.NoError(t, hung.Join(done))
			assert.Less(t, time.Since(start), harness.LoginShellTimeout/2)
			require.ErrorIs(t, err, context.Canceled)
			require.NoError(t, hung.Gone())
			assert.NoDirExists(t, host.RuntimeDir)
		})
	}
}

// A row marked for deletion keeps its notice, marked after the read too.
func TestRecordHookNoticeLeavesADeletingRow(t *testing.T) {
	w := newWorld(t)
	agent, err := harness.Lookup(perSessionKind)
	require.NoError(t, err)
	row := w.perSessionRow()
	require.NoError(t, w.db.SetTerminalSessionStartNotice(context.Background(), row, "Placed."))
	w.markDeleting(row) // between the read and the write
	swapped, err := w.deps().swapStartNotice(context.Background(), row, newRowGen, "Placed.", "x")
	require.NoError(t, err)
	assert.False(t, swapped)
	require.NoError(t, w.deps().recordHookNotice(context.Background(), row, newRowGen, agent, "x"))
	assert.Equal(t, "Placed.", w.startNotice(row))
}

// Only the launch that owns the row writes its sentence: an older one's, late,
// neither replaces nor joins a newer launch's, launched after the read too.
func TestRecordHookNoticeLeavesALaterLaunch(t *testing.T) {
	w := newWorld(t)
	agent, err := harness.Lookup(perSessionKind)
	require.NoError(t, err)
	row := w.perSessionRow()
	require.NoError(t, w.db.SetTerminalSessionStartNotice(context.Background(), row, "Placed."))
	_, err = w.db.Exec(`UPDATE terminal_sessions SET launch_gen = ? WHERE id = ?`, newRowGen+1, row) // between the read and the write
	require.NoError(t, err)
	swapped, err := w.deps().swapStartNotice(context.Background(), row, newRowGen, "Placed.", "x")
	require.NoError(t, err)
	assert.False(t, swapped)
	assert.Equal(t, "Placed.", w.startNotice(row))
	require.NoError(t, w.deps().recordHookNotice(context.Background(), row, newRowGen, agent, "x"))
	assert.Equal(t, "Placed.", w.startNotice(row))
	require.NoError(t, w.deps().recordHookNotice(context.Background(), row, newRowGen+1, agent, "x"))
	assert.Equal(t, "Placed. x", w.startNotice(row))
}
