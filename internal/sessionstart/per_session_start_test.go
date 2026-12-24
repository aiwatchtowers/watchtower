package sessionstart

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
)

// perSessionDeps is w.deps() with the per-session agent as a stub script
// that records its argv, one line an argument.
func (w *world) perSessionDeps() (Deps, LaunchHost) {
	w.t.Helper()
	bin := filepath.Join(w.stub, "bin", "per-session")
	writeScript(w.t, bin, "out='"+w.stub+"/argv.'\"$"+SessionRowEnv+"\"\n"+
		"printf '%s\\n' \"$@\" > \"$out.tmp\" && mv \"$out.tmp\" \"$out\"\nexec cat > /dev/null\n")
	lookups := 0
	host, _ := launchHost(w.t, bin, &lookups)
	d := w.deps()
	d.CodexArgs = nil
	d.LaunchHost = func() (LaunchHost, error) { return host, nil }
	return d, host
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
	d, host := w.perSessionDeps()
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
	require.NoError(t, os.Remove(file[1:])) // a cleanup took it meanwhile
	again, err := Start(context.Background(), d, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), OpenExisting: true})
	require.NoError(t, err)
	assert.Equal(t, got.SessionID, again.SessionID)
	assert.Equal(t, []string{"--resume", id, "--additional-mcp-config", file, "--allow-tool", "watchtower-workbench"}, w.ranArgv(got.SessionID))
	assert.FileExists(t, file[1:])
}

// A host that cannot be reached: the start fails and nothing runs. The files
// it made stay with the row, whose next launch writes them again.
func TestPerSessionAgentHostDown(t *testing.T) {
	w := newWorld(t)
	d, _ := w.perSessionDeps()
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
	d, _ := w.perSessionDeps()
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
