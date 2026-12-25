package sessionstart

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
)

// perSessionDeps is w.deps() with the per-session agent as a stub script
// that records its argv, one line an argument.
func (w *world) perSessionDeps() (d Deps, host LaunchHost, home string) {
	w.t.Helper()
	bin := filepath.Join(w.stub, "bin", "per-session")
	writeScript(w.t, bin, "out='"+w.stub+"/argv.'\"$"+SessionRowEnv+"\"\n"+
		"printf '%s\\n' \"$@\" > \"$out.tmp\" && mv \"$out.tmp\" \"$out\"\nexec cat > /dev/null\n")
	lookups := 0
	host, home = launchHost(w.t, bin, &lookups)
	d = w.deps()
	d.LaunchArgs = nil
	d.LaunchHost = func() (LaunchHost, error) { return host, nil }
	return d, host, home
}

// ranArgv waits for the stub's argv of row and removes it, so the next
// launch of the row writes its own.
func (w *world) ranArgv(row int64) []string {
	w.t.Helper()
	path := filepath.Join(w.stub, "argv."+strconv.FormatInt(row, 10))
	eventually(w.t, "the agent ran", func() bool { _, err := os.Stat(path); return err == nil })
	raw, err := os.ReadFile(path)
	require.NoError(w.t, err)
	require.NoError(w.t, os.Remove(path))
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// A start runs the agent with the id the row stores, that session's MCP file
// and its prompt; a reopen after the host lost the run (a restart, a killed
// host) resumes the same id with the same file and no prompt.
func TestPerSessionAgentStartsAndResumes(t *testing.T) {
	w := newWorld(t)
	d, host, home := w.perSessionDeps()
	tid := w.target("Ship it")
	got, err := Start(context.Background(), d, handlers.StartRequest{
		Workbench: w.wb, Target: ptr(tid), Agent: perSessionKind, Place: "folder"})
	require.NoError(t, err)
	argv := w.ranArgv(got.SessionID)
	id := w.row(got.SessionID).claudeID
	require.NotEmpty(t, id)
	require.GreaterOrEqual(t, len(argv), 7, "%q", argv)
	file := "@" + filepath.Join(host.RuntimeDir, "copilot-mcp-"+id+".json")
	assert.Equal(t, []string{"--session-id", id, "--additional-mcp-config", file, "--allow-tool", "watchtower-workbench"}, argv[:6])
	assert.True(t, strings.HasPrefix(argv[6], "--interactive="), argv[6])

	w.reapAll()
	events := filepath.Join(home, "session-state", id, "events.jsonl") // the agent's own
	require.NoError(t, os.MkdirAll(filepath.Dir(events), 0o700))
	require.NoError(t, os.WriteFile(events, []byte("{}\n"), 0o600))
	require.NoError(t, os.Remove(file[1:])) // a cleanup took it meanwhile
	again, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.NoError(t, err)
	assert.Equal(t, got.SessionID, again.SessionID)
	assert.Equal(t, []string{"--resume", id, "--additional-mcp-config", file, "--allow-tool", "watchtower-workbench"}, w.ranArgv(got.SessionID))
	assert.FileExists(t, file[1:])
}

// A first launch that failed, or ended with no prompt (the agent leaves an
// empty session folder), is started again with the id, not resumed; a
// transcript the row knows is resumed whatever the disk says.
func TestPerSessionAgentThatNeverRanStartsAnew(t *testing.T) {
	w := newWorld(t)
	d, _, home := w.perSessionDeps()
	tid := w.target("Ship it")
	got, err := Start(context.Background(), d, handlers.StartRequest{
		Workbench: w.wb, Target: ptr(tid), Agent: perSessionKind, Place: "folder"})
	require.NoError(t, err)
	id := w.row(got.SessionID).claudeID
	w.ranArgv(got.SessionID)
	again := func() []string {
		w.reapAll()
		_, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
		require.NoError(t, err)
		return w.ranArgv(got.SessionID)[:2]
	}
	assert.Equal(t, []string{"--session-id", id}, again())
	require.NoError(t, os.MkdirAll(filepath.Join(home, "session-state", id), 0o700))
	assert.Equal(t, []string{"--session-id", id}, again())
	_, err = w.db.Exec(`UPDATE terminal_sessions SET agent_transcript_path = '/opt/acme/events.jsonl' WHERE id = ?`, got.SessionID)
	require.NoError(t, err)
	assert.Equal(t, []string{"--resume", id}, again())
}

// The run's mark alone, with no transcript path and nothing in the agent's
// home, resumes; a home that is gone resumes a marked row and says so for a
// row without a run, whose new conversation starts. The sentence goes with
// the reason.
func TestPerSessionAgentTheRowsMarkResumes(t *testing.T) {
	w := newWorld(t)
	d, _, home := w.perSessionDeps()
	tid := w.target("Ship it")
	got, err := Start(context.Background(), d, handlers.StartRequest{
		Workbench: w.wb, Target: ptr(tid), Agent: perSessionKind, Place: "folder"})
	require.NoError(t, err)
	row := got.SessionID
	id := w.row(row).claudeID
	w.ranArgv(row)
	const doubt = "could not check for an earlier"
	assert.NotContains(t, w.startNotice(row), doubt, "a first launch")
	again := func() []string {
		w.reapAll()
		_, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
		require.NoError(t, err)
		return w.ranArgv(row)[:2]
	}
	require.NoError(t, os.RemoveAll(home))
	for range 2 {
		assert.Equal(t, []string{"--session-id", id}, again())
		assert.Equal(t, 1, strings.Count(w.startNotice(row), doubt), w.startNotice(row))
		assert.Contains(t, w.startNotice(row), home)
	}
	ok, err := w.db.MarkTerminalAgentRun(row, w.wb, id, time.Now(), "")
	require.NoError(t, err)
	require.True(t, ok)
	for range 2 {
		assert.Equal(t, []string{"--resume", id}, again())
		assert.NotContains(t, w.startNotice(row), doubt)
	}
}

// Not knowing counts as a run: a row that is gone, or holds another
// conversation, and a database that does not answer.
func TestConversationRan(t *testing.T) {
	w := newWorld(t)
	row, ctx := w.perSessionRow(), context.Background()
	assert.False(t, ConversationRan(ctx, w.db, row, perSessionID))
	assert.True(t, ConversationRan(ctx, w.db, row, "00000000-0000-4000-8000-000000000042"))
	assert.True(t, ConversationRan(ctx, w.db, row+1, perSessionID))
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	assert.True(t, ConversationRan(cancelled, w.db, row, perSessionID))
}

// A saved row whose launch host is not ready is failed with that reason,
// never as an agent that is not installed.
func TestFinishNamesTheRealFailure(t *testing.T) {
	w := newWorld(t)
	d, _, _ := w.perSessionDeps()
	row := w.perSessionRow()
	d.LaunchHost = func() (LaunchHost, error) { return LaunchHost{}, errors.New("no workspace") }
	require.Error(t, Finish(context.Background(), d, row, "folder", "", false))
	assert.Contains(t, w.row(row).agentError, "no workspace")
	lookups := 0
	host, _ := launchHost(t, "", &lookups)
	d.LaunchHost = func() (LaunchHost, error) { return host, nil }
	require.Error(t, Finish(context.Background(), d, row, "folder", "", false))
	assert.Equal(t, notFoundReason(perSessionKind), w.row(row).agentError)
}

// A host that cannot be reached: the start fails and nothing runs. The files
// it made stay with the row, whose next launch writes them again.
func TestPerSessionAgentHostDown(t *testing.T) {
	w := newWorld(t)
	d, _, _ := w.perSessionDeps()
	d.Socket = droppingSocket(t)
	_, err := Start(context.Background(), d, handlers.StartRequest{
		Workbench: w.wb, Target: ptr(w.target("Ship it")), Agent: perSessionKind, Place: "folder"})
	require.Error(t, err)
	assert.Equal(t, 1, w.sessionCount(), "the row stays, with its error")
	var row int64
	require.NoError(t, w.db.QueryRow(`SELECT id FROM terminal_sessions`).Scan(&row))
	assert.NotEmpty(t, w.row(row).agentError)
	_, live := findRun(w.list(), sessionhost.Scope(w.dbPath), row)
	assert.False(t, live)
}

// A binary that is not there is answered before any row is written.
func TestPerSessionAgentMissingLeavesNoRow(t *testing.T) {
	w := newWorld(t)
	d, _, _ := w.perSessionDeps()
	lookups := 0
	host, _ := launchHost(t, "", &lookups)
	d.LaunchHost = func() (LaunchHost, error) { return host, nil }
	_, err := Start(context.Background(), d, handlers.StartRequest{
		Workbench: w.wb, Target: ptr(w.target("Ship it")), Agent: perSessionKind, Place: "folder"})
	var nf *handlers.AgentNotFoundError
	require.ErrorAs(t, err, &nf)
	assert.Zero(t, w.sessionCount())
	assert.NoDirExists(t, host.RuntimeDir)
}

// A first launch that did not run leaves both on the row: the hook sentence
// this launch recorded and the setup command that never ran, last, since the
// readers take everything after its prefix as the command.
func TestFailedLaunchKeepsTheHookSentence(t *testing.T) {
	w := newWorld(t)
	_, err := w.db.Exec(`UPDATE projects SET worktree_setup = 'make deps' WHERE id = ?`, w.wb)
	require.NoError(t, err)
	d, _, home := w.perSessionDeps()
	foreign := filepath.Join(home, "hooks", "watchtower.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(foreign), 0o700))
	require.NoError(t, os.WriteFile(foreign, []byte("{}"), 0o600))
	d.Shell = w.stub + "/no-such-shell"
	begun, err := Begin(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Agent: perSessionKind})
	require.NoError(t, err)
	id := begun.SessionID
	require.Error(t, Finish(context.Background(), d, id, "worktree", "", false))
	assert.True(t, w.row(id).failed)
	assert.Regexp(t, `hooks are not installed.* `+SetupNotRunPrefix+`make deps$`, w.notice(id))
}
