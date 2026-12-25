package sessionstart

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness"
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
	d.CodexArgs = nil // asking it would answer "not found"
	d.LaunchHost = func() (LaunchHost, error) { return host, nil }

	plan, err := planLaunch(context.Background(), d, perSessionKind, w.wb)
	require.NoError(t, err)
	assert.NoDirExists(t, host.RuntimeDir, "nothing written before the row exists")
	assert.NoDirExists(t, filepath.Join(home, "hooks"))

	row := w.perSessionRow()
	m := Mode{Agent: perSessionKind, SessionID: perSessionID, AutomationRunID: 9, OriginEnv: []string{"EXAMPLE_ORIGIN=x"}}
	la, err := plan.forSession(context.Background(), d, w.wb, row, m, "")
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

	_, err = plan.forSession(context.Background(), d, w.wb, row, m, "setup did not run")
	require.Error(t, err)
	assert.Contains(t, w.row(row).agentError, "the launch could not be prepared")
	assert.True(t, w.row(row).failed)
	assert.Equal(t, "setup did not run", w.startNotice(row))

	require.NoError(t, os.Remove(host.RuntimeDir))
	require.NoError(t, os.Remove(bin))
	_, err = plan.forSession(context.Background(), d, w.wb, row, m, "")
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
	la, err := plan.forSession(context.Background(), d, w.wb, row, Mode{Agent: perSessionKind, SessionID: perSessionID}, "")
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
		_, err := plan.forSession(context.Background(), d, w.wb, row, Mode{Agent: perSessionKind, SessionID: perSessionID}, "")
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

// Only the hook sentence of the agent itself is taken out of a notice.
func TestWithHookNotice(t *testing.T) {
	agent, err := harness.Lookup(perSessionKind)
	require.NoError(t, err)
	old, now := hookNotice(agent, errors.New("a: b. c")), hookNotice(agent, errors.New("other"))
	for name, c := range map[string]struct{ held, sentence, want string }{
		"nothing":            {"", "", ""},
		"kept as it is":      {"Placed.  Twice", "", "Placed.  Twice"},
		"added":              {"Placed.", now, "Placed. " + now},
		"added alone":        {"", now, now},
		"cleared":            {old, "", ""},
		"cleared after":      {"Placed. " + old, "", "Placed."},
		"cleared in between": {"Placed. " + old + " Setup failed.", "", "Placed. Setup failed."},
		"replaced":           {"Placed. " + old, now, "Placed. " + now},
		"another agent's":    {"Watchtower's Acme hooks are not installed, x", "", "Watchtower's Acme hooks are not installed, x"},
	} {
		assert.Equal(t, c.want, withHookNotice(c.held, agent, c.sentence), name)
	}
}
