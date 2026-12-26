package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/coach"
	"watchtower/internal/config"
	"watchtower/internal/db"
	internalmcp "watchtower/internal/mcp"
	"watchtower/internal/tools"
	"watchtower/internal/tuning"
)

// tuningSurfaceEnv is a temp workspace and home (coachSetup), a workbench
// over folder, a workbench-session binding to it and buildToolRegistry over the
// workspace's database with the real tuningDeps.
type tuningSurfaceEnv struct {
	d    *db.DB
	reg  *tools.Registry
	wb   int64
	home string
}

func newTuningSurfaceEnv(t *testing.T, folder string) *tuningSurfaceEnv {
	t.Helper()
	d := coachSetup(t)
	home, err := coachHome()
	require.NoError(t, err)
	wb, err := d.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	e := &tuningSurfaceEnv{d: d, reg: buildToolRegistry(cfg, d), wb: wb, home: home}
	return e
}

// binding is the workbench session of the env's workbench, in terminal
// session 5.
func (e *tuningSurfaceEnv) binding() tools.Binding {
	return tools.Binding{Surface: tools.WorkbenchSurface, WorkbenchID: e.wb, DirectApply: true, TerminalSessionID: 5}
}

func (e *tuningSurfaceEnv) propose(reg *tools.Registry, args map[string]any) (tools.Receipt, error) {
	raw, _ := json.Marshal(args)
	return reg.Propose(context.Background(), "propose_tuning_edit", raw, e.binding())
}

// serve is a fresh workbench MCP server (mcpWorkbenchOptions, the one
// `watchtower mcp --workbench N` starts) over the env's database, connected
// in process: a new one stands for a restarted server process.
func (e *tuningSurfaceEnv) serve(t *testing.T) *internalmcp.LocalSession {
	t.Helper()
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	opts, err := mcpWorkbenchOptions(cfg, e.d, e.wb)
	require.NoError(t, err)
	ls, err := internalmcp.NewServer(e.d, opts...).ConnectLocal(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = ls.Close() })
	return ls
}

// proposeVia calls propose_tuning_edit through the server's MCP surface.
func proposeVia(t *testing.T, ls *internalmcp.LocalSession, args map[string]any) (text string, isErr bool) {
	t.Helper()
	text, isErr, err := ls.Call(context.Background(), "propose_tuning_edit", args)
	require.NoError(t, err)
	return text, isErr
}

func (e *tuningSurfaceEnv) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, e.d.QueryRow(query, args...).Scan(&n))
	return n
}

func repoClaudeMDEdit() map[string]any {
	return map[string]any{"destination": coach.DestRepoClaudeMD, "kind": "add", "replace": "Run tests.",
		"title": "Run tests first", "why": "The owner asked twice.", "metric": "corrections", "signal": "none"}
}

func claudeMDEdit(find, replace, title string) map[string]any {
	return map[string]any{"destination": coach.DestClaudeMDUser, "kind": "replace", "find": find, "replace": replace,
		"title": title, "why": "The owner asked twice.", "metric": "corrections", "signal": "none"}
}

// An edit of the owner's OpenCode instructions, proposed through the MCP
// child's registry and accepted by the CLI: both read the login shell's
// environment, so both name the folder the owner's own OpenCode uses.
func TestTuningSurface_OpenCodeFolderOfTheLoginShell(t *testing.T) {
	owner := t.TempDir()
	orig := loginShellEnv
	loginShellEnv = func() map[string]string { return map[string]string{"OPENCODE_CONFIG_DIR": owner} }
	t.Cleanup(func() { loginShellEnv = orig })
	e := newTuningSurfaceEnv(t, gitBranchRepo(t))
	file := filepath.Join(owner, "AGENTS.md")
	require.NoError(t, os.WriteFile(file, []byte("Mine.\n"), 0o600))

	args := repoClaudeMDEdit()
	args["destination"] = "instructions_user:opencode"
	rc, err := e.propose(e.reg, args)
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Message)
	ps, err := e.d.ListCoachProposals("open")
	require.NoError(t, err)
	require.Len(t, ps, 1)
	assert.Equal(t, "Mine.\n", ps[0].BeforeText)

	_, err = runCoach(t, "", "accept", strconv.FormatInt(ps[0].ID, 10), "--json")
	require.NoError(t, err)
	got, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, ps[0].AfterText, string(got))
}

// A repository proposal through the registry the MCP child builds: filed
// while CLAUDE.md has uncommitted changes (the dirty check is Accept's, spec
// §4.3a), then refused by `coach accept` with code dirty; a folder that is
// not a git work tree is refused at propose. Proves tuningDeps wires
// CoachEnv.RepoState (a nil one refuses every repository proposal).
func TestTuningSurface_RepoProposalThroughRealRegistry(t *testing.T) {
	repo := gitBranchRepo(t)
	e := newTuningSurfaceEnv(t, repo)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "CLAUDE.md"), []byte("Mine.\n"), 0o644))

	rc, err := e.propose(e.reg, repoClaudeMDEdit())
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Message)
	ps, err := e.d.ListCoachProposals("open")
	require.NoError(t, err)
	require.Len(t, ps, 1)
	assert.Equal(t, e.wb, ps[0].WorkbenchID, "the panel's workbench by default")

	out, err := runCoach(t, "", "accept", strconv.FormatInt(ps[0].ID, 10), "--json")
	require.Error(t, err)
	assert.JSONEq(t, `"dirty"`, string(coachJSONObject(t, out)["code"]))

	plain, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wbPlain, err := e.d.CreateWorkbench("acme-plain", plain)
	require.NoError(t, err)
	args := repoClaudeMDEdit()
	raw, _ := json.Marshal(args)
	b := e.binding()
	b.WorkbenchID = wbPlain
	_, err = e.reg.Propose(context.Background(), "propose_tuning_edit", raw, b)
	var ve *tools.ValidationError
	require.ErrorAs(t, err, &ve)
	assert.Contains(t, err.Error(), coach.RepoNotGitLine)
	assert.Equal(t, 1, e.count(t, `SELECT COUNT(*) FROM coach_proposals`))
}

// Among the tuning package's tools only the proposal writes, and it is a
// plain local write: neither External nor AlwaysAsk.
func TestWorkbenchSurface_TuningWriteIsOnlyTheProposal(t *testing.T) {
	deps := tuningDeps(&config.Config{ActiveWorkspace: "test-ws"})
	all := append(tuning.ReadTools(deps), tuning.ProposalTools(deps)...)
	var writes []*tools.Tool
	for _, tl := range all {
		if tl.Access == tools.AccessWrite {
			writes = append(writes, tl)
		}
	}
	require.Len(t, writes, 1)
	assert.Equal(t, "propose_tuning_edit", writes[0].Name)
	assert.False(t, writes[0].External)
	assert.False(t, writes[0].AlwaysAsk)
}

// The workbench MCP server killed after its proposal committed: its agent_actions row is
// left executing; a new process's registry retrying the same call is refused
// by the fingerprint, and no second card appears.
func TestWorkbenchSurface_TuningProposalChildKilledAfterCommit(t *testing.T) {
	e := newTuningSurfaceEnv(t, t.TempDir())
	writeClaudeMD(t, e.home, "Old line.\n")
	args := claudeMDEdit("Old line.", "New line.", "Say it new")
	text, isErr := proposeVia(t, e.serve(t), args)
	require.False(t, isErr, text)
	require.Contains(t, text, `"status": "applied"`)
	ps, err := e.d.ListCoachProposals("open")
	require.NoError(t, err)
	require.Len(t, ps, 1)
	_, err = e.d.Exec(`UPDATE agent_actions SET status = 'executing' WHERE surface = ?`, tools.WorkbenchSurface)
	require.NoError(t, err)

	text, isErr = proposeVia(t, e.serve(t), args)
	require.True(t, isErr, text)
	assert.Contains(t, text, fmt.Sprintf("already proposed as #%d", ps[0].ID))
	assert.Equal(t, 1, e.count(t, `SELECT COUNT(*) FROM coach_proposals`))
}

// READ-01 on the workbench surface: the budget is per terminal session, so
// New Tuning Session (a new terminal id) starts a fresh one.
func TestTuningReads_BudgetPerTerminalSession(t *testing.T) {
	e := newTuningSurfaceEnv(t, t.TempDir())
	reg := e.reg
	reg.SetReadLimits(tools.ReadLimits{Calls: 1, Rows: 5000, ResponseRows: 200, ResponseBytes: 1 << 20})
	read := func(session string) error {
		reg.SetProcessSession(session)
		_, err := reg.CallRead(context.Background(), "get_agent_report", json.RawMessage(`{"days":7}`), e.binding())
		return err
	}
	require.NoError(t, read("terminal:1"))
	assert.True(t, errors.Is(read("terminal:1"), tools.ErrReadLimit), "session 1 spent its budget")
	assert.NoError(t, read("terminal:2"), "session 2 has its own budget")
	assert.True(t, errors.Is(read("terminal:1"), tools.ErrReadLimit), "session 1 is still refused")
}

// Accept racing a new proposal on the same text: while A is open, B is
// refused (one open proposal per destination text); after Accept, B's find
// is checked against the changed file.
func TestWorkbenchSurface_TuningProposalAcceptRacingNewProposal(t *testing.T) {
	e := newTuningSurfaceEnv(t, t.TempDir())
	ls := e.serve(t)
	writeClaudeMD(t, e.home, "old\n")
	text, isErr := proposeVia(t, ls, claudeMDEdit("old", "new", "Say new"))
	require.False(t, isErr, text)
	require.Contains(t, text, `"status": "applied"`)
	ps, err := e.d.ListCoachProposals("open")
	require.NoError(t, err)
	require.Len(t, ps, 1)
	a := ps[0].ID

	text, isErr = proposeVia(t, ls, claudeMDEdit("old", "newer", "Say newer"))
	require.True(t, isErr, "one open proposal per destination text: "+text)

	out, err := runCoach(t, "", "accept", strconv.FormatInt(a, 10), "--json")
	require.NoError(t, err, out)
	raw, err := os.ReadFile(filepath.Join(e.home, ".claude", "CLAUDE.md"))
	require.NoError(t, err)
	require.Equal(t, "new\n", string(raw))

	text, isErr = proposeVia(t, ls, claudeMDEdit("old", "newer", "Say newer"))
	require.True(t, isErr, "the old text is gone: "+text)
	text, isErr = proposeVia(t, ls, claudeMDEdit("new", "newer", "Say newer"))
	require.False(t, isErr, text)
	assert.Contains(t, text, `"status": "applied"`)
	assert.Equal(t, 2, e.count(t, `SELECT COUNT(*) FROM coach_proposals`))
}

func writeClaudeMD(t *testing.T, home, text string) {
	t.Helper()
	path := filepath.Join(home, ".claude", "CLAUDE.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(text), 0o644))
}

// tuningDeps' report adapters over the real `agents report` and `usage llm`:
// an empty workbench reports with no error, an unknown session is the
// tool's "not found", and the usage period reaches the report.
func TestTuningDeps_ReportsThroughRealRegistry(t *testing.T) {
	e := newTuningSurfaceEnv(t, t.TempDir())
	call := func(name, args string) (map[string]any, error) {
		res, err := e.reg.CallRead(context.Background(), name, json.RawMessage(args), e.binding())
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(res)
		require.NoError(t, err)
		var m map[string]any
		require.NoError(t, json.Unmarshal(raw, &m))
		return m, nil
	}
	for _, args := range []string{`{"days":0}`, `{"days":7,"agent":"codex"}`} {
		rep, err := call("get_agent_report", args)
		require.NoError(t, err, args)
		assert.Contains(t, rep, "sessions", args)
	}
	_, err := call("get_agent_session", `{"session":"nope"}`)
	var ve *tools.ValidationError
	require.ErrorAs(t, err, &ve)
	assert.Equal(t, "session nope not found", ve.Msg)
	usage, err := call("get_llm_usage", `{"period":"7d"}`)
	require.NoError(t, err)
	assert.Equal(t, "7d", usage["period"])
}
