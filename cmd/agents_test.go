package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/harness/opencode/opencodetest"
)

func runAgentsCmd(t *testing.T, args ...string) string {
	t.Helper()
	t.Cleanup(func() {
		flagAgentsWorkbench, flagAgentsJSON = 0, false
		flagAgentsSince, flagAgentsDays, flagAgentsSession, flagAgentsAgent = "", 7, "", agentreport.AgentAll
		flagAgentsBy = ""
		rootCmd.SetArgs(nil)
	})
	var out, errOut bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&errOut)
	rootCmd.SetArgs(append([]string{"agents"}, args...))
	require.NoError(t, rootCmd.Execute(), errOut.String())
	return out.String()
}

func agentsFixture(t *testing.T) (wb int64) {
	t.Helper()
	database := writeActionsConfig(t)
	folder, _ := filepath.EvalSymlinks(t.TempDir())
	wb, err := database.CreateWorkbench("app", folder)
	require.NoError(t, err)
	claude := t.TempDir()
	prev := agentsClaudeDir
	agentsClaudeDir = func() string { return claude }
	t.Cleanup(func() { agentsClaudeDir = prev })
	dir := filepath.Join(claude, "projects", agentlog.Slug(folder))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	rec := `{"type":"assistant","sessionId":"s1","uuid":"u1","timestamp":"2026-10-01T10:00:00Z","cwd":"` + folder +
		`","requestId":"r1","message":{"id":"m1","model":"claude-opus-5-5","role":"assistant","content":[],"usage":{"input_tokens":10,"output_tokens":5,"cache_creation_input_tokens":100}}}` + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(rec), 0o600))
	return wb
}

// openAgentsTestLog opens the test workspace's agentlog.db.
func openAgentsTestLog(t *testing.T) *agentlogdb.DB {
	t.Helper()
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	al, err := agentlogdb.Open(agentlogdb.PathFor(cfg.DBPath()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = al.Close() })
	return al
}

// #849 D5: enable sets the switch and returns; the daemon imports.
func TestAgentsEnable_ReturnsWithoutScanning(t *testing.T) {
	wb := agentsFixture(t)
	out := runAgentsCmd(t, "enable", "--workbench", strconv.FormatInt(wb, 10), "--json")
	assert.Equal(t, []string{"daemon_nudged", "enabled", "import", "workbench_id"}, jsonKeys(t, out))
	var r struct {
		WorkbenchID  int64                      `json:"workbench_id"`
		Enabled      bool                       `json:"enabled"`
		Import       map[string]json.RawMessage `json:"import"`
		DaemonNudged bool                       `json:"daemon_nudged"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &r))
	assert.Equal(t, wb, r.WorkbenchID)
	assert.True(t, r.Enabled)
	assert.False(t, r.DaemonNudged, "no daemon runs in the test workspace")
	assert.JSONEq(t, `"not_started"`, string(r.Import["state"]))
	assert.JSONEq(t, `0`, string(r.Import["files_stored"]))

	var files int
	require.NoError(t, openAgentsTestLog(t).QueryRow(`SELECT COUNT(*) FROM agent_log_files`).Scan(&files))
	assert.Zero(t, files, "enable must not scan")
	var mainPath string
	on, err := openAgentsTestMain(t, &mainPath).WorkbenchAgentAnalytics(wb)
	require.NoError(t, err)
	assert.True(t, on)
}

// No daemon to nudge is not an error: it imports when it starts.
func TestAgentsEnable_NoDaemonStillSucceeds(t *testing.T) {
	wb := agentsFixture(t)
	t.Cleanup(func() { flagAgentsWorkbench, flagAgentsJSON = 0, false; rootCmd.SetArgs(nil) })
	var out, errOut bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&errOut)
	rootCmd.SetArgs([]string{"agents", "enable", "--workbench", strconv.FormatInt(wb, 10), "--json"})
	require.NoError(t, rootCmd.Execute())
	assert.NotContains(t, errOut.String(), "warning")
	// stdout is exactly one JSON object: nothing else is printed around it.
	dec := json.NewDecoder(&out)
	var obj map[string]json.RawMessage
	require.NoError(t, dec.Decode(&obj))
	assert.Contains(t, obj, "workbench_id")
	assert.False(t, dec.More(), "stdout holds more than one JSON value")
	rest, err := io.ReadAll(dec.Buffered())
	require.NoError(t, err)
	assert.Empty(t, strings.TrimSpace(string(rest)))
}

// Without a running daemon the human line says how the history gets loaded.
func TestAgentsEnable_NoDaemonSaysStartIt(t *testing.T) {
	wb := agentsFixture(t)
	out := runAgentsCmd(t, "enable", "--workbench", strconv.FormatInt(wb, 10))
	assert.Contains(t, out, "start the daemon to load the history")
	assert.NotContains(t, out, "the daemon loads its history in the background")
}

// A move that fails after the switch is set says analytics stays on and
// when the move is retried.
func TestAgentsEnable_MoveFailureSaysAnalyticsStaysOn(t *testing.T) {
	wb := agentsFixture(t)
	var mainPath string
	main := openAgentsTestMain(t, &mainPath)
	seedMainAgentLog(t, main, wb)
	_, err := main.Exec(`CREATE TRIGGER fail_move BEFORE DELETE ON agent_log_files BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	require.NoError(t, err)
	rootCmd.SetArgs([]string{"agents", "enable", "--workbench", strconv.FormatInt(wb, 10)})
	t.Cleanup(func() { flagAgentsWorkbench = 0; rootCmd.SetArgs(nil) })

	err = rootCmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "analytics stays on")
	assert.Contains(t, err.Error(), "retries on the next daemon start or agents scan")
	on, err := main.WorkbenchAgentAnalytics(wb)
	require.NoError(t, err)
	assert.True(t, on)
}

func TestImportStateText(t *testing.T) {
	for token, want := range map[string]string{"loading": "loading history", "done": "history loaded", "not_started": "not started", "other": "other"} {
		assert.Equal(t, want, importStateText(token), token)
	}
}

func TestAgentsStatsJSON_PinnedKeys(t *testing.T) {
	wb := agentsFixture(t)
	runAgentsCmd(t, "enable", "--workbench", strconv.FormatInt(wb, 10))
	out := runAgentsCmd(t, "stats", "--workbench", strconv.FormatInt(wb, 10), "--json")
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(out), &m))
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	assert.Equal(t, []string{"cost_estimated_calls", "cost_usd", "enabled", "outcomes", "owner_turns", "per_session",
		"reported_cost_usd", "sessions", "skills", "tokens", "tools", "workbench_id"}, keys)
}

func jsonKeys(t *testing.T, out string) []string {
	t.Helper()
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(out), &m))
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func mapKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestAgentsReportJSON_PinnedKeys(t *testing.T) {
	wb := strconv.FormatInt(agentsFixture(t), 10)
	runAgentsCmd(t, "enable", "--workbench", wb)
	runAgentsCmd(t, "scan", "--workbench", wb)
	out := runAgentsCmd(t, "report", "--workbench", wb, "--days", "0", "--json")
	assert.Equal(t, []string{"agent", "agents", "commands", "context", "enabled", "hints", "import", "models", "old_format_sessions", "sessions", "since",
		"skills", "spend", "subagents", "tasks", "tasks_more", "time", "totals", "trouble", "until", "workbench_id"}, jsonKeys(t, out))
	assert.Contains(t, out, `"agent": "all"`)
	var ov struct {
		Context  map[string]json.RawMessage `json:"context"`
		Skills   map[string]json.RawMessage `json:"skills"`
		Trouble  map[string]json.RawMessage `json:"trouble"`
		Totals   map[string]json.RawMessage `json:"totals"`
		Import   map[string]json.RawMessage `json:"import"`
		Sessions []map[string]json.RawMessage
	}
	require.NoError(t, json.Unmarshal([]byte(out), &ov))
	require.Len(t, ov.Sessions, 1)
	assert.Equal(t, []string{"files_stored", "state", "updated_at"}, mapKeys(ov.Import))
	assert.Equal(t, []string{"agents", "baseline", "compactions", "disk", "facts_sessions", "growth", "lead", "repeated_reads", "sessions",
		"subagent_baseline", "top_sources"}, mapKeys(ov.Context))
	assert.Equal(t, []string{"agents", "facts_sessions", "lead", "listed", "listing_tokens", "never_used", "rows", "used"}, mapKeys(ov.Skills))
	assert.Equal(t, []string{"agents", "classes", "denials", "facts_sessions", "interrupt_sessions", "interrupts", "lead", "rate_limited", "rejections",
		"unfinished_subagents"}, mapKeys(ov.Trouble))
	var ctx struct {
		Baseline    map[string]json.RawMessage `json:"baseline"`
		Compactions map[string]json.RawMessage `json:"compactions"`
		Disk        map[string]json.RawMessage `json:"disk"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &struct {
		Context any `json:"context"`
	}{&ctx}))
	assert.Equal(t, []string{"parts", "tokens"}, mapKeys(ctx.Baseline))
	assert.Equal(t, []string{"count", "median_post_tokens", "median_pre_tokens", "sessions"}, mapKeys(ctx.Compactions))
	assert.Equal(t, []string{"claude_md_bytes", "claude_md_lines", "rules_bytes"}, mapKeys(ctx.Disk))
	var spend struct {
		Spend map[string]json.RawMessage `json:"spend"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &spend))
	assert.Equal(t, []string{"cache_writes", "categories", "watchtower"}, mapKeys(spend.Spend))
	var categories, wt, ownAI map[string]json.RawMessage
	var weeks, writes []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(spend.Spend["categories"], &categories))
	require.NoError(t, json.Unmarshal(spend.Spend["cache_writes"], &writes))
	require.NoError(t, json.Unmarshal(spend.Spend["watchtower"], &wt))
	require.NoError(t, json.Unmarshal(wt["own_ai"], &ownAI))
	require.NoError(t, json.Unmarshal(wt["weekly_share"], &weeks))
	assert.Equal(t, []string{"instructions", "not_measured", "output", "tooling", "work"}, mapKeys(categories))
	assert.Equal(t, []string{"brief_usd", "own_ai", "share", "tools_usd", "weekly_share"}, mapKeys(wt))
	assert.Equal(t, []string{"agents_all_usd", "share", "since", "usd"}, mapKeys(ownAI))
	require.Len(t, weeks, 8)
	assert.Equal(t, []string{"share", "week"}, mapKeys(weeks[0]))
	require.NotEmpty(t, writes, "the fixture's session writes the cache, so the row keys are pinned")
	for _, row := range writes {
		assert.Equal(t, []string{"cost_usd", "reason", "tokens", "writes"}, mapKeys(row))
	}
	assert.JSONEq(t, `"done"`, string(ov.Import["state"]))
	assert.Equal(t, []string{"active_ms", "away_ms", "cost_estimated_calls", "cost_usd", "sessions", "tokens"}, mapKeys(ov.Totals))
	assert.Equal(t, []string{"active_ms", "agent", "avg_parallel", "branch", "cost_estimated_calls", "cost_usd", "ended_at", "model",
		"old_format", "prs", "session_uuid", "started_at"}, mapKeys(ov.Sessions[0]))

	out = runAgentsCmd(t, "report", "--workbench", wb, "--session", "s1", "--json")
	assert.Equal(t, []string{"commands", "hints", "lanes", "session", "subagents", "time"}, jsonKeys(t, out))
}

func TestAgentsReport_EmptyWorkbench(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("app", t.TempDir())
	require.NoError(t, err)
	out := runAgentsCmd(t, "report", "--workbench", strconv.FormatInt(wb, 10), "--json")
	assert.Contains(t, out, `"enabled": false`)
	for _, k := range []string{"commands", "models", "hints", "tasks", "sessions"} {
		assert.Contains(t, out, `"`+k+`": []`)
	}
	assert.NotContains(t, out, "null")
	flagAgentsJSON = false // flags persist between Execute calls
	assert.Contains(t, runAgentsCmd(t, "report", "--workbench", strconv.FormatInt(wb, 10)), "0 sessions")
}

func TestAgentsReport_UnknownSessionFails(t *testing.T) {
	wb := agentsFixture(t)
	rootCmd.SetArgs([]string{"agents", "report", "--workbench", strconv.FormatInt(wb, 10), "--session", "nope"})
	t.Cleanup(func() { flagAgentsWorkbench, flagAgentsSession = 0, ""; rootCmd.SetArgs(nil) })
	assert.ErrorContains(t, rootCmd.Execute(), "not found")
}

func TestAgentsScan_RefusesWhenDisabled(t *testing.T) {
	wb := agentsFixture(t)
	rootCmd.SetArgs([]string{"agents", "scan", "--workbench", strconv.FormatInt(wb, 10)})
	t.Cleanup(func() { flagAgentsWorkbench = 0; rootCmd.SetArgs(nil) })
	assert.ErrorContains(t, rootCmd.Execute(), "analytics is off")
}

func TestAgentsDisable_KeepsRows(t *testing.T) {
	wb := agentsFixture(t)
	id := strconv.FormatInt(wb, 10)
	runAgentsCmd(t, "enable", "--workbench", id)
	runAgentsCmd(t, "scan", "--workbench", id)
	runAgentsCmd(t, "disable", "--workbench", id)
	out := runAgentsCmd(t, "stats", "--workbench", id, "--json")
	assert.Contains(t, out, `"sessions": 1`)
	assert.Contains(t, out, `"enabled": false`)
}

// Spec "Error handling": an agentlog.db that cannot be opened is report's
// error; it never answers from watchtower.db.
func TestAgentsReport_AgentlogOpenFails(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("app", t.TempDir())
	require.NoError(t, err)
	var mainPath string
	require.NoError(t, database.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&mainPath))
	require.NoError(t, os.Mkdir(agentlogdb.PathFor(mainPath), 0o700)) // a directory cannot open as a database
	rootCmd.SetArgs([]string{"agents", "report", "--workbench", strconv.FormatInt(wb, 10), "--json"})
	t.Cleanup(func() { flagAgentsWorkbench, flagAgentsJSON = 0, false; rootCmd.SetArgs(nil) })
	assert.ErrorContains(t, rootCmd.Execute(), "agentlog.db")
}

// seedMainAgentLog writes one file, one session of workbench wb and one event
// into watchtower.db's agent_log_* tables, as a release before #849 did.
func seedMainAgentLog(t *testing.T, database *db.DB, wb int64) {
	t.Helper()
	_, err := database.Exec(`INSERT INTO agent_log_files (path, agent) VALUES ('/gone/old1.jsonl', 'claude')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO agent_log_sessions (session_uuid, agent, project_id, folder_path, home_cwd, source_path, started_at, ended_at)
		VALUES ('old1', 'claude', ?, '/x', '/x', '/gone/old1.jsonl', '2026-10-01T10:00:00Z', '2026-10-01T11:00:00Z')`, wb)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO agent_log_events (session_uuid, key, kind, ts, src_path, src_offset)
		VALUES ('old1', 'old1:k1', 'api_call', '2026-10-01T10:30:00Z', '/gone/old1.jsonl', 0)`)
	require.NoError(t, err)
}

func mainAgentLogCount(t *testing.T, database *db.DB) int {
	t.Helper()
	var n int
	require.NoError(t, database.QueryRow(`SELECT (SELECT COUNT(*) FROM agent_log_files) + (SELECT COUNT(*) FROM agent_log_sessions)
		+ (SELECT COUNT(*) FROM agent_log_events)`).Scan(&n))
	return n
}

// Spec D4: the Desktop polls report every 60 s, so report never starts the
// move: the seeded rows stay in watchtower.db, agentlog.db gets no marker,
// and the answer is an empty overview.
func TestAgentsReport_BeforeMoveNeitherCopiesNorWrites(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("app", t.TempDir())
	require.NoError(t, err)
	require.NoError(t, database.SetWorkbenchAgentAnalytics(wb, true))
	seedMainAgentLog(t, database, wb)

	out := runAgentsCmd(t, "report", "--workbench", strconv.FormatInt(wb, 10), "--days", "0", "--json")
	var ov map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(out), &ov))
	for _, k := range []string{"commands", "models", "hints", "tasks", "sessions"} {
		assert.JSONEq(t, `[]`, string(ov[k]), k)
	}
	assert.JSONEq(t, `{"state": "waiting_for_move", "files_stored": 0}`, string(ov["import"]))
	runAgentsCmd(t, "stats", "--workbench", strconv.FormatInt(wb, 10), "--json")

	assert.Equal(t, 3, mainAgentLogCount(t, database), "watchtower.db keeps its rows")
	var mainPath string
	require.NoError(t, database.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&mainPath))
	al, err := agentlogdb.Open(agentlogdb.PathFor(mainPath))
	require.NoError(t, err)
	t.Cleanup(func() { _ = al.Close() })
	moved, err := al.Moved()
	require.NoError(t, err)
	assert.False(t, moved)
	var n int
	require.NoError(t, al.QueryRow(`SELECT COUNT(*) FROM agent_log_sessions`).Scan(&n))
	assert.Zero(t, n)
}

// The writing commands run the move first, so a CLI-only install moves too.
func TestAgentsScan_MovesFirst(t *testing.T) {
	wb := agentsFixture(t)
	id := strconv.FormatInt(wb, 10)
	var mainPath string
	database := openAgentsTestMain(t, &mainPath)
	require.NoError(t, database.SetWorkbenchAgentAnalytics(wb, true))
	seedMainAgentLog(t, database, wb)

	runAgentsCmd(t, "scan", "--workbench", id)

	assert.Zero(t, mainAgentLogCount(t, database))
	out := runAgentsCmd(t, "stats", "--workbench", id, "--json")
	assert.Contains(t, out, `"sessions": 2`, "the moved session and the scanned one")
}

func openAgentsTestMain(t *testing.T, path *string) *db.DB {
	t.Helper()
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	*path = cfg.DBPath()
	database, err := db.Open(*path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	return database
}

// TestSyncDaemon_MovesBeforeDaemonStarts pins the #849 upgrade step: the
// daemon opens agentlog.db and moves the rows out of watchtower.db before
// daemon.New (runSyncDaemon cannot run in a test, so its body is parsed, as
// in TestRunSyncDaemon_WiresAutomations), and openAgentLog does move them.
func TestSyncDaemon_MovesBeforeDaemonStarts(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "sync.go", nil, 0)
	require.NoError(t, err)
	var moved, movedFirst bool
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "runSyncDaemon" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch f := call.Fun.(type) {
			case *ast.Ident:
				if f.Name == "openAgentLog" {
					moved = true
				}
			case *ast.SelectorExpr:
				if x, ok := f.X.(*ast.Ident); ok && x.Name == "daemon" && f.Sel.Name == "New" {
					movedFirst = moved
				}
			}
			return true
		})
	}
	assert.True(t, moved, "runSyncDaemon must call openAgentLog")
	assert.True(t, movedFirst, "runSyncDaemon must call openAgentLog before daemon.New")

	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("app", t.TempDir())
	require.NoError(t, err)
	seedMainAgentLog(t, database, wb)
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	var logBuf bytes.Buffer
	al := openAgentLog(context.Background(), cfg, database, log.New(&logBuf, "", 0))
	require.NotNil(t, al)
	assert.Contains(t, logBuf.String(), "copied 1 files, 1 sessions, 1 events", "a move logs its counts")
	t.Cleanup(func() { _ = al.Close() })
	ok, err := al.Moved()
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Zero(t, mainAgentLogCount(t, database))
	var n int
	require.NoError(t, al.QueryRow(`SELECT COUNT(*) FROM agent_log_events`).Scan(&n))
	assert.Equal(t, 1, n)
}

// An agentlog.db that cannot be opened leaves the daemon without analytics
// for this run (nil handle), logged; watchtower.db's rows stay.
func TestOpenAgentLog_OpenFailsReturnsNil(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("app", t.TempDir())
	require.NoError(t, err)
	seedMainAgentLog(t, database, wb)
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(agentlogdb.PathFor(cfg.DBPath()), 0o700), "a directory where agentlog.db goes")
	var logBuf bytes.Buffer

	al := openAgentLog(context.Background(), cfg, database, log.New(&logBuf, "", 0))

	assert.Nil(t, al)
	assert.Contains(t, logBuf.String(), "analytics are skipped until the next start")
	assert.Equal(t, 3, mainAgentLogCount(t, database), "nothing moved, nothing deleted")
}

// A failed move still returns the handle (the daemon starts, the analytics
// phase retries the move), logged; watchtower.db's rows stay.
func TestOpenAgentLog_MoveFailsKeepsHandle(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("app", t.TempDir())
	require.NoError(t, err)
	seedMainAgentLog(t, database, wb)
	// A row agentlog.db's CHECK rejects aborts the move before its marker.
	_, err = database.Exec(`PRAGMA ignore_check_constraints = ON`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO agent_log_events (session_uuid, key, kind, ts, src_path, src_offset)
		VALUES ('old1', 'old1:bad', 'not_a_kind', '2026-10-01T10:30:00Z', '/gone/old1.jsonl', 1)`)
	require.NoError(t, err)
	_, err = database.Exec(`PRAGMA ignore_check_constraints = OFF`)
	require.NoError(t, err)
	before := mainAgentLogCount(t, database)
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	var logBuf bytes.Buffer

	al := openAgentLog(context.Background(), cfg, database, log.New(&logBuf, "", 0))

	require.NotNil(t, al)
	t.Cleanup(func() { _ = al.Close() })
	assert.Contains(t, logBuf.String(), "moving rows out of watchtower.db")
	assert.Contains(t, logBuf.String(), "retried on the next start or agents enable/scan")
	ok, err := al.Moved()
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, before, mainAgentLogCount(t, database))
}

// Task 4.4: with both agents in the period agent_filter appears; --agent codex
// keeps only the codex session.
func TestAgentsReportJSON_AgentFilterKeyWithBothAgents(t *testing.T) {
	wb := agentsFixture(t)
	id := strconv.FormatInt(wb, 10)
	runAgentsCmd(t, "enable", "--workbench", id)
	runAgentsCmd(t, "scan", "--workbench", id)
	al := openAgentsTestLog(t)
	const path = "/w/rollout-cx1.jsonl"
	_, err := al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: path, Agent: "codex", ReadOffset: 10, ParserVersion: agentlog.ParserVersion}, ExpectOffset: -1,
		Sessions: []agentlogdb.AgentLogSession{{SessionUUID: "cx1", Agent: "codex", ProjectID: &wb, FolderPath: "/w", HomeCWD: "/w",
			SourcePath: path, StartedAt: "2026-10-01T11:00:00.000Z", EndedAt: "2026-10-01T11:00:05.000Z", Model: "gpt-test"}},
	})
	require.NoError(t, err)

	var ov struct {
		Agent       string   `json:"agent"`
		Agents      []string `json:"agents"`
		AgentFilter []string `json:"agent_filter"`
		Sessions    []struct {
			UUID string `json:"session_uuid"`
		} `json:"sessions"`
		Context struct {
			Agents []string `json:"agents"`
		} `json:"context"`
	}
	require.NoError(t, json.Unmarshal([]byte(runAgentsCmd(t, "report", "--workbench", id, "--days", "0", "--json")), &ov))
	assert.Equal(t, "all", ov.Agent)
	assert.Equal(t, []string{"claude", "codex"}, ov.Agents)
	assert.Equal(t, []string{"claude", "codex"}, ov.AgentFilter)
	assert.Len(t, ov.Sessions, 2)

	out := runAgentsCmd(t, "report", "--workbench", id, "--days", "0", "--agent", "codex", "--json")
	ov.Sessions, ov.Context.Agents = nil, nil
	require.NoError(t, json.Unmarshal([]byte(out), &ov))
	assert.Equal(t, "codex", ov.Agent)
	assert.Equal(t, []string{"codex"}, ov.Agents)
	assert.Equal(t, []string{"claude", "codex"}, ov.AgentFilter)
	require.Len(t, ov.Sessions, 1)
	assert.Equal(t, "cx1", ov.Sessions[0].UUID)
	assert.Equal(t, []string{}, ov.Context.Agents)
}

func TestAgentsReport_AgentFlagRefusesUnknown(t *testing.T) {
	rootCmd.SetArgs([]string{"agents", "report", "--workbench", "1", "--agent", "gemini"})
	t.Cleanup(func() { flagAgentsWorkbench, flagAgentsAgent = 0, agentreport.AgentAll; rootCmd.SetArgs(nil) })
	// No workspace is configured: the flag is refused before anything is read.
	assert.EqualError(t, rootCmd.Execute(), "--agent must be all, "+agentkind.Choices("or"))
}

// The text report prints a session's tokens note (the JSON's tokens_note)
// once, in the overview and in the session's detail: a session whose API
// calls carry no token counts does not read as measured zero tokens.
func TestAgentsReportText_PrintsTokensNote(t *testing.T) {
	wb := agentsFixture(t)
	id := strconv.FormatInt(wb, 10)
	runAgentsCmd(t, "enable", "--workbench", id)
	runAgentsCmd(t, "scan", "--workbench", id)
	al := openAgentsTestLog(t)
	const path = "/w/rollout-nt1.jsonl"
	sess := agentlogdb.AgentLogSession{SessionUUID: "nt1", Agent: "codex", ProjectID: &wb, FolderPath: "/w", HomeCWD: "/w",
		SourcePath: path, StartedAt: "2026-10-01T11:00:00.000Z", EndedAt: "2026-10-01T11:00:05.000Z", Model: "gpt-test"}
	call := func(n string) agentlogdb.AgentLogEvent {
		return agentlogdb.AgentLogEvent{SessionUUID: "nt1", Key: "api_call:nt1:" + n, Kind: "api_call", TS: "2026-10-01T11:00:0" + n + ".000Z",
			Name: "gpt-test", SrcPath: path}
	}
	_, err := al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: path, Agent: "codex", ReadOffset: 10, ParserVersion: agentlog.ParserVersion}, ExpectOffset: -1,
		Sessions: []agentlogdb.AgentLogSession{sess},
		Events:   []agentlogdb.AgentLogEvent{call("1"), call("2")},
	})
	require.NoError(t, err)

	flagAgentsJSON = false // flags persist between Execute calls
	t.Cleanup(func() { flagAgentsSession = "" })
	out := runAgentsCmd(t, "report", "--workbench", id, "--days", "0")
	assert.Equal(t, 1, strings.Count(out, "note: tokens not reported by "), out)
	out = runAgentsCmd(t, "report", "--workbench", id, "--session", "nt1")
	assert.Equal(t, 1, strings.Count(out, "note: tokens not reported by "), out)
	out = runAgentsCmd(t, "report", "--workbench", id, "--session", "s1")
	assert.NotContains(t, out, "note: tokens not reported", "a session with token counts has no note")
}

// The JSON report gives the AI units an agent's log reports, on a session's
// row in the overview and in its detail: absent when unknown, a 0 kept, never
// a cost.
func TestAgentsReportJSON_ReportedAIUnits(t *testing.T) {
	wb := agentsFixture(t)
	id := strconv.FormatInt(wb, 10)
	runAgentsCmd(t, "enable", "--workbench", id)
	runAgentsCmd(t, "scan", "--workbench", id)
	al := openAgentsTestLog(t)
	zero, some := int64(0), int64(24_050_000_000)
	units := map[string]*int64{"cp-none": nil, "cp-zero": &zero, "cp-some": &some}
	for uuid, nano := range units {
		path := "/w/" + uuid + ".jsonl"
		_, err := al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
			File: agentlogdb.AgentLogFile{Path: path, Agent: "copilot", ReadOffset: 10, ParserVersion: agentlog.ParserVersion}, ExpectOffset: -1,
			Sessions: []agentlogdb.AgentLogSession{{SessionUUID: uuid, Agent: "copilot", ProjectID: &wb, FolderPath: "/w", HomeCWD: "/w",
				SourcePath: path, StartedAt: "2026-10-01T11:00:00.000Z", EndedAt: "2026-10-01T11:00:05.000Z", ReportedNanoAIU: nano}},
			Events: []agentlogdb.AgentLogEvent{{SessionUUID: uuid, Key: "api_call:" + uuid, Kind: "api_call",
				TS: "2026-10-01T11:00:01.000Z", Name: "gpt-test", SrcPath: path}},
		})
		require.NoError(t, err)
	}
	t.Cleanup(func() { flagAgentsSession, flagAgentsJSON = "", false })
	check := func(row map[string]json.RawMessage) {
		var uuid string
		require.NoError(t, json.Unmarshal(row["session_uuid"], &uuid))
		nano, want := units[uuid]
		if !want {
			return
		}
		got, have := row["reported_nano_aiu"]
		assert.Equal(t, nano != nil, have, uuid)
		if nano != nil {
			assert.Equal(t, strconv.FormatInt(*nano, 10), string(got), uuid)
		}
		if cost, ok := row["cost_usd"]; ok {
			assert.Contains(t, []string{"0", "null"}, string(cost), "%s: units are not dollars", uuid)
		}
	}
	var over struct {
		Sessions []map[string]json.RawMessage `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal([]byte(runAgentsCmd(t, "report", "--workbench", id, "--days", "0", "--json")), &over))
	seen := 0
	for _, row := range over.Sessions {
		check(row)
		if _, ok := units[strings.Trim(string(row["session_uuid"]), `"`)]; ok {
			seen++
		}
	}
	assert.Equal(t, len(units), seen)
	for uuid := range units {
		var detail struct {
			Session map[string]json.RawMessage `json:"session"`
		}
		require.NoError(t, json.Unmarshal([]byte(runAgentsCmd(t, "report", "--workbench", id, "--session", uuid, "--json")), &detail))
		require.Equal(t, `"`+uuid+`"`, string(detail.Session["session_uuid"]))
		check(detail.Session)
	}
}

// Review round 4: only the paths that emit the spend block pay for its
// reads. With the own-AI query failing (llm_calls gone), the plain-text
// report still prints, while the JSON report, which carries spend, fails.
func TestAgentsReport_TextSkipsSpend(t *testing.T) {
	database := writeActionsConfig(t)
	wb, err := database.CreateWorkbench("app", t.TempDir())
	require.NoError(t, err)
	_, err = database.Exec(`DROP TABLE llm_calls`)
	require.NoError(t, err)
	id := strconv.FormatInt(wb, 10)
	assert.Contains(t, runAgentsCmd(t, "report", "--workbench", id), "0 sessions", "the text path never reads spend")

	t.Cleanup(func() { flagAgentsWorkbench, flagAgentsJSON = 0, false; rootCmd.SetArgs(nil) })
	var out, errOut bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&errOut)
	rootCmd.SetArgs([]string{"agents", "report", "--workbench", id, "--json"})
	assert.ErrorContains(t, rootCmd.Execute(), "llm_calls", "the JSON path reads spend, so its failure shows")
}

// Spec §5: `agents history` JSON keys are pinned (only ever added).
func TestAgentsHistoryJSON_PinnedKeys(t *testing.T) {
	wb := strconv.FormatInt(agentsFixture(t), 10)
	runAgentsCmd(t, "enable", "--workbench", wb)
	runAgentsCmd(t, "scan", "--workbench", wb)
	// A far zone (UTC+13 in October): the fixture's call at 10:00Z is 23:00
	// on Oct 1 there, and now (10:30Z) is the same local day, so the test
	// holds whatever the host's zone is.
	auckland, err := time.LoadLocation("Pacific/Auckland")
	require.NoError(t, err)
	prevNow, prevZone := agentsHistoryNow, agentsHistoryZone
	agentsHistoryNow = func() time.Time { return time.Date(2026, 10, 1, 10, 30, 0, 0, time.UTC) }
	agentsHistoryZone = func() *time.Location { return auckland }
	t.Cleanup(func() { agentsHistoryNow, agentsHistoryZone = prevNow, prevZone })
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	decided := time.Date(2026, 9, 28, 9, 0, 0, 0, time.UTC)
	id, err := database.InsertCoachProposal(db.CoachProposal{Fingerprint: "g", Kind: "add", Destination: "session",
		Title: "Keep answers short", Why: "w", Metric: "corrections", BeforeText: "a", AfterText: "a\nb"}, decided.Add(-time.Hour))
	require.NoError(t, err)
	require.NoError(t, database.MarkCoachAccepted(id, "a\nb", "", "", db.CoachBaseline{}, decided))

	flagAgentsWorkbench = 0 // cobra keeps a flag's value between Executes
	out := runAgentsCmd(t, "history", "--by", "week", "--json")
	assert.Equal(t, []string{"agent", "buckets", "by", "from", "markers", "to", "totals", "workbench"}, jsonKeys(t, out))
	var h struct {
		Workbench json.RawMessage              `json:"workbench"`
		Buckets   []map[string]json.RawMessage `json:"buckets"`
		Totals    map[string]json.RawMessage   `json:"totals"`
		Markers   []map[string]json.RawMessage `json:"markers"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &h))
	assert.Equal(t, "null", string(h.Workbench))
	require.Len(t, h.Buckets, 26)
	assert.Equal(t, []string{"cost", "cost_per_session", "own_ai_usd", "sessions", "start"}, mapKeys(h.Buckets[0]))
	var cost map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(h.Buckets[25]["cost"], &cost))
	assert.Equal(t, []string{"instructions", "not_measured", "output", "tooling", "work"}, mapKeys(cost))
	assert.Equal(t, "1", string(h.Buckets[25]["sessions"]), "today's session, live")
	assert.Equal(t, []string{"agents_usd", "avg_per_bucket", "own_ai_usd", "work_share"}, mapKeys(h.Totals))
	require.Len(t, h.Markers, 1)
	assert.Equal(t, []string{"after", "at", "before", "effect_pct", "kind", "label"}, mapKeys(h.Markers[0]))
	var side map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(h.Markers[0]["before"], &side))
	assert.Equal(t, []string{"median_cost", "sessions"}, mapKeys(side))
	assert.Equal(t, `"global: Keep answers short"`, string(h.Markers[0]["label"]))

	flagAgentsJSON = false
	one := runAgentsCmd(t, "history", "--workbench", wb, "--by", "day", "--agent", "claude")
	assert.Equal(t, 30, strings.Count(one, "\n"), "one line per bucket")
	assert.NotContains(t, one, "own AI", "one workbench has no own AI")
}

// scan reads OpenCode's conversations through the configured CLI, once.
func TestAgentsScan_ImportsOpenCode(t *testing.T) {
	wb := agentsFixture(t)
	id := strconv.FormatInt(wb, 10)
	runAgentsCmd(t, "enable", "--workbench", id)
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	var folder string
	require.NoError(t, database.QueryRow(`SELECT folder_path FROM projects WHERE id = ?`, wb).Scan(&folder))
	bin := opencodetest.FakeBinary(t, opencodetest.Script{"session export ses_1 --standalone": {Stdout: `{"info":{"id":"ses_1","location":{"directory":"` +
		folder + `"},"time":{"updated":1793880000000}},"messages":[{"id":"msg_1","type":"user","time":{"created":1793880000000},"text":"go","files":[]}]}`}})
	prev := agentsEnv
	agentsEnv = func(cfg *config.Config) harness.Env {
		return harness.Env{Config: cfg, Overrides: map[harness.ID]harness.Override{"opencode": {Binary: func() (string, error) { return bin, nil }}}}
	}
	t.Cleanup(func() { agentsEnv = prev })
	_, err = database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, agent_state, agent_state_at)
		VALUES (?, 'opencode', 'T', ?, 'ses_1', 'waiting', '2026-11-05T12:00:00.000Z')`, wb, folder)
	require.NoError(t, err)

	assert.Contains(t, runAgentsCmd(t, "scan", "--workbench", id), "2 sessions, 1 files read, 0 unchanged, 2 events written")
	assert.Contains(t, runAgentsCmd(t, "scan", "--workbench", id), "2 sessions, 0 files read, 1 unchanged, 0 events written")
	assert.Len(t, opencodetest.Calls(t, bin), 1)
}
