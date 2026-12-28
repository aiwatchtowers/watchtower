package cmd

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/harness/opencode/opencodetest"
)

// addOpenCodeSession gives the workbench one OpenCode terminal session on
// conversation id.
func addOpenCodeSession(t *testing.T, database *db.DB, wb int64, id string) (terminalID int64, folder string) {
	t.Helper()
	require.NoError(t, database.QueryRow(`SELECT folder_path FROM projects WHERE id = ?`, wb).Scan(&folder))
	res, err := database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, agent_state, agent_state_at)
		VALUES (?, 'opencode', 'T', ?, ?, 'waiting', ?)`, wb, folder, id, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
	require.NoError(t, err)
	terminalID, err = res.LastInsertId()
	require.NoError(t, err)
	return terminalID, folder
}

// scriptOpenCode makes `agents scan` read OpenCode's conversations from a fake
// CLI: ses_1 with a failed command and a subagent ses_2, starting at at, on a
// model whose price OpenCode knows to be zero.
func scriptOpenCode(t *testing.T, folder string, at time.Time) {
	t.Helper()
	ms := at.UnixMilli()
	answer := func(id string, at int64, content string) string {
		return fmt.Sprintf(`{"id":%q,"type":"assistant","time":{"created":%d,"streamed":%d,"completed":%d},"model":{"id":"m1","providerID":"acme"},
			"cost":0,"tokens":{"input":10,"output":20,"reasoning":0,"cache":{"read":30,"write":40}},"content":[%s]}`, id, at, at+1000, at+2000, content)
	}
	tool := func(id, name, status, input, metadata string, at int64) string {
		return fmt.Sprintf(`{"type":"tool","id":%q,"name":%q,"state":{"status":%q,"input":%s,"content":[{"type":"text","text":"out"}],"metadata":%s},
			"time":{"created":%d,"ran":%d,"completed":%d}}`, id, name, status, input, metadata, at, at, at+500)
	}
	doc := func(id, parent string, messages string) opencodetest.Step {
		return opencodetest.Step{Stdout: fmt.Sprintf(`{"info":{"id":%q,"parentID":%q,"agent":"general","location":{"directory":%q},"time":{"updated":%d}},"messages":[%s]}`,
			id, parent, folder, ms+20000, messages)}
	}
	user := func(id string, at int64) string {
		return fmt.Sprintf(`{"id":%q,"type":"user","time":{"created":%d},"text":"go","files":[],"agents":[]}`, id, at)
	}
	idle := func(id string, at int64) string {
		return fmt.Sprintf(`{"id":%q,"type":"idle","time":{"created":%d},"outcome":"succeeded"}`, id, at)
	}
	bin := opencodetest.FakeBinary(t, opencodetest.Script{
		"session export ses_1 --standalone": doc("ses_1", "", user("msg_1", ms)+","+
			answer("msg_2", ms+1000, tool("call_1", "shell", "error", `{"command":"false"}`, `{}`, ms+1500)+","+
				tool("call_2", "subagent", "completed", `{"agent":"general"}`, `{"sessionID":"ses_2","status":"running"}`, ms+2000))+","+
			idle("msg_3", ms+9000)),
		"session export ses_2 --standalone": doc("ses_2", "ses_1", user("msg_1", ms+3000)+","+
			answer("msg_2", ms+4000, "")+","+idle("msg_3", ms+7000)),
	})
	prev := agentsEnv
	agentsEnv = func(cfg *config.Config) harness.Env {
		return harness.Env{Config: cfg, Overrides: map[harness.ID]harness.Override{"opencode": {Binary: func() (string, error) { return bin, nil }}}}
	}
	t.Cleanup(func() { agentsEnv = prev })
}

// openCodeFixture is a workbench with one OpenCode session, not yet imported,
// whose conversation started at at, an hour ago.
func openCodeFixture(t *testing.T) (wb, terminalID int64, at time.Time) {
	t.Helper()
	wb = agentsFixture(t)
	runAgentsCmd(t, "enable", "--workbench", strconv.FormatInt(wb, 10))
	var mainPath string
	database := openAgentsTestMain(t, &mainPath)
	terminalID, folder := addOpenCodeSession(t, database, wb, "ses_1")
	at = time.Now().Add(-time.Hour)
	scriptOpenCode(t, folder, at)
	return wb, terminalID, at
}

// pinHistoryClock sets `agents history` half an hour after at, in a zone where
// at is 10:00, so the session is on the history's today whatever the clock and
// the zone of the host.
func pinHistoryClock(t *testing.T, at time.Time) {
	t.Helper()
	u := at.UTC()
	zone := time.FixedZone("test", 10*3600-(u.Hour()*3600+u.Minute()*60+u.Second()))
	prevNow, prevZone := agentsHistoryNow, agentsHistoryZone
	agentsHistoryNow = func() time.Time { return at.Add(30 * time.Minute) }
	agentsHistoryZone = func() *time.Location { return zone }
	t.Cleanup(func() { agentsHistoryNow, agentsHistoryZone = prevNow, prevZone })
}

// An imported OpenCode session is in the session report, stats, report and
// history like any other: tokens, its own cost, tools, failures, time and the
// subagent.
func TestAgentsReport_OpenCodeSession(t *testing.T) {
	wb, terminalID, at := openCodeFixture(t)
	pinHistoryClock(t, at)
	id := strconv.FormatInt(wb, 10)
	runAgentsCmd(t, "scan", "--workbench", id)
	wantTokens := agentlogdb.AgentLogTokens{Input: 20, Output: 40, CacheRead: 60, CacheWrite5m: 80}

	var ov agentreport.Overview
	require.NoError(t, json.Unmarshal([]byte(runAgentsCmd(t, "report", "--workbench", id, "--agent", "opencode", "--json")), &ov))
	require.Len(t, ov.Sessions, 1, "the Claude session is filtered out")
	assert.Equal(t, "opencode", ov.Sessions[0].Agent)
	assert.Zero(t, ov.Totals.CostUSD)
	assert.Zero(t, ov.Totals.CostEstimatedCalls, "0 is a known price")
	assert.Equal(t, wantTokens, ov.Totals.Tokens)
	assert.Positive(t, ov.Time.ActiveMS)
	assert.Equal(t, 1, ov.Subagents.Count)
	require.Len(t, ov.Trouble.Classes, 1, "the failed command")
	assert.NotEmpty(t, ov.Commands)
	// OpenCode records no context or skill data: not measured, never zeros
	// presented as facts.
	assert.Zero(t, ov.Context.FactsSessions)
	assert.Empty(t, ov.Context.Agents)
	assert.Empty(t, ov.Context.Lead)
	assert.Zero(t, ov.Skills.FactsSessions)
	assert.Empty(t, ov.Skills.Agents)
	assert.Empty(t, ov.Skills.Lead)

	var st agentsStatsJSON
	require.NoError(t, json.Unmarshal([]byte(runAgentsCmd(t, "stats", "--workbench", id, "--json")), &st))
	flagAgentsJSON = false
	// The fixture's Claude session adds 10 input, 5 output and 100 cache-write
	// tokens, a cost, and no turn or tool: the rest is OpenCode's.
	assert.Equal(t, 2, st.Sessions)
	assert.Equal(t, agentlogdb.AgentLogTokens{Input: 30, Output: 45, CacheRead: 60, CacheWrite5m: 180}, st.Tokens)
	assert.Equal(t, 1, st.OwnerTurns)
	assert.Equal(t, []agentlogdb.AgentLogCount{{Name: "Agent", Count: 1}, {Name: "Bash", Count: 1}}, st.Tools)
	assert.Equal(t, map[string]int{"error": 1, "ok": 1}, st.Outcomes)
	require.Len(t, st.PerSession, 2)
	oc := st.PerSession[0]
	assert.Equal(t, "ses_1", oc.SessionUUID)
	assert.Equal(t, "acme/m1", oc.Model)
	assert.Equal(t, 2, oc.APICalls)
	assert.Zero(t, oc.CostUSD)
	assert.Equal(t, 1, oc.ToolErrors)

	var det agentreport.SessionDetail
	require.NoError(t, json.Unmarshal([]byte(runAgentsCmd(t, "report", "--workbench", id, "--session", "ses_1", "--json")), &det))
	assert.False(t, det.NoData)
	assert.Equal(t, "opencode", det.Session.Agent)
	assert.Positive(t, det.Time.ActiveMS)
	assert.Equal(t, 1, det.Subagents.Count)
	require.NotEmpty(t, det.Lanes)
	assert.NotEmpty(t, det.Commands)

	history := runAgentsCmd(t, "history", "--workbench", id, "--by", "day", "--agent", "opencode", "--json")
	flagAgentsJSON = false
	var h struct {
		Buckets []struct {
			Sessions int `json:"sessions"`
		} `json:"buckets"`
	}
	require.NoError(t, json.Unmarshal([]byte(history), &h))
	require.NotEmpty(t, h.Buckets)
	assert.Equal(t, 1, h.Buckets[len(h.Buckets)-1].Sessions, "the OpenCode session, today")

	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	database, err := db.Open(cfg.DBPath())
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	ids, err := database.LedgerTerminalSessionIDs(wb, "opencode", []string{"ses_1"})
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{"ses_1": terminalID}, ids)
}

// A terminal session whose conversation is not imported yet has no data, which
// is not an error; a uuid no session of the workbench ran stays unknown.
func TestAgentsReport_SessionBeforeImport(t *testing.T) {
	wb, _, _ := openCodeFixture(t)
	id := strconv.FormatInt(wb, 10)

	assert.Equal(t, "ses_1 · no imported data\n", runAgentsCmd(t, "report", "--workbench", id, "--session", "ses_1"))
	var det agentreport.SessionDetail
	require.NoError(t, json.Unmarshal([]byte(runAgentsCmd(t, "report", "--workbench", id, "--session", "ses_1", "--json")), &det))
	assert.True(t, det.NoData)
	assert.Equal(t, "opencode", det.Session.Agent)
	assert.Empty(t, det.Lanes)

	var mainPath string
	other, err := openAgentsTestMain(t, &mainPath).CreateWorkbench("other", filepath.Join(t.TempDir(), "o"))
	require.NoError(t, err)
	for _, args := range [][]string{
		{"report", "--workbench", id, "--session", "ses_9"},
		{"report", "--workbench", strconv.FormatInt(other, 10), "--session", "ses_1"},
	} {
		flagAgentsSession = ""
		rootCmd.SetArgs(append([]string{"agents"}, args...))
		assert.ErrorIs(t, rootCmd.Execute(), agentreport.ErrSessionNotFound, args)
		rootCmd.SetArgs(nil)
	}
}

// Every --agent flag names the registered agents.
func TestAgentFlags_UsageNamesEveryAgent(t *testing.T) {
	for _, path := range [][]string{{"agents", "report"}, {"agents", "history"}, {"coach", "status"}} {
		c, _, err := rootCmd.Find(path)
		require.NoError(t, err)
		f := c.Flags().Lookup("agent")
		if f == nil {
			f = c.InheritedFlags().Lookup("agent")
		}
		require.NotNil(t, f, path)
		assert.Contains(t, f.Usage, "all, claude, codex, opencode, agy or copilot", path)
	}
	c, _, err := rootCmd.Find([]string{"workbench", "session", "start"})
	require.NoError(t, err)
	require.NotNil(t, c.Flags().Lookup("agent"))
	assert.Equal(t, "claude, codex, opencode, agy or copilot (default: workbench.default_agent)", c.Flags().Lookup("agent").Usage)
}
