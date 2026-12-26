package agentreport

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/llmusage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// updateFixtures regenerates the Desktop decoding fixtures. Run with:
//
//	go test ./internal/agentreport/ -run TestDesktopReportFixtures -update
var updateFixtures = flag.Bool("update", false, "update the Desktop agent-report fixtures")

const (
	fixtureSession    = "11111111-aaaa-bbbb-cccc-000000000001"
	fixtureOldSession = "22222222-aaaa-bbbb-cccc-000000000002"
	fixtureOpenCode   = "ses_fixture_1"
	fixtureNotStored  = "ses_fixture_2"
)

// seedFixtureDB stores one session with the v3 facts that exercises every
// time category, a background subagent, repeated `make test` runs inside two
// open board targets (so they share the stretch), a PR link, baseline parts,
// a skill listing, sized and failed tool results and an unfinished subagent
// (so the Context, Skills and Trouble blocks have rows), plus one old-format
// session and an import still loading. Placeholders only.
func seedFixtureDB(t *testing.T) (testDBs, int64) {
	t.Helper()
	d, wb := buildDB(t)
	require.NoError(t, d.SetWorkbenchAgentAnalytics(wb, true))
	day := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	at := func(v time.Duration) string { return day.Add(v).Format(tsLayout) }

	res, err := d.Exec(`INSERT INTO targets (text, period_start, period_end, project_id, status)
		VALUES ('Add widget', '2026-01-01', '2026-12-31', ?, 'in_progress')`, wb)
	require.NoError(t, err)
	tid, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE target_status_history SET changed_at = ? WHERE target_id = ?`, at(-time.Hour), tid)
	require.NoError(t, err)
	res, err = d.Exec(`INSERT INTO targets (text, period_start, period_end, project_id, status)
		VALUES ('Fix login', '2026-01-01', '2026-12-31', ?, 'in_progress')`, wb)
	require.NoError(t, err)
	tid2, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE target_status_history SET changed_at = ? WHERE target_id = ?`, at(-time.Hour), tid2)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE targets SET status = 'in_review' WHERE id = ?`, tid)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE target_status_history SET changed_at = ? WHERE target_id = ? AND to_status = 'in_review'`, at(30*time.Minute), tid)
	require.NoError(t, err)

	path := "/tmp/x/" + fixtureSession + ".jsonl"
	var evs []agentlogdb.AgentLogEvent
	var results []agentlogdb.AgentToolResult
	add := func(e agentlogdb.AgentLogEvent, v time.Duration) {
		e.SessionUUID, e.TS, e.SrcPath, e.SrcOffset = fixtureSession, at(v), path, int64(len(evs))
		if e.Key == "" {
			e.Key = fmt.Sprintf("%s:%d", e.Kind, len(evs))
		}
		evs = append(evs, e)
	}
	api := func(v time.Duration, agent string) {
		add(agentlogdb.AgentLogEvent{Kind: "api_call", Name: "claude-opus-5-5", AgentID: agent, InputTokens: 100, OutputTokens: 50,
			CacheReadTokens: 40, CostUSD: 1.5}, v)
	}
	tool := func(id string, v, dur time.Duration, name, target, outcome, agent string) {
		add(agentlogdb.AgentLogEvent{Key: "tool:" + id, Kind: "tool", Name: name, Target: target, Outcome: "pending", AgentID: agent}, v)
		size := int64(4000 + 1000*len(results))
		r := agentlogdb.AgentToolResult{ToolUseID: id, TS: at(v + dur), Outcome: outcome, ResultBytes: &size}
		if outcome == "error" {
			r.ErrorClass = "exit_code"
		}
		results = append(results, r)
	}
	sec, mn := time.Second, time.Minute
	add(agentlogdb.AgentLogEvent{Kind: "owner_turn", Trigger: "owner"}, 0)
	api(10*sec, "")
	tool("t1", 10*sec, 1*sec, "mcp__watchtower-workbench__update_target", fmt.Sprintf("#%d", tid), "ok", "")
	tool("t1b", 15*sec, 1*sec, "mcp__watchtower-workbench__update_target", fmt.Sprintf("#%d", tid2), "ok", "")
	api(20*sec, "")
	tool("t2", 20*sec, 2*mn, "Bash", "make test", "ok", "")
	api(2*mn+30*sec, "")
	tool("t3", 2*mn+30*sec, 2*mn, "Bash", "make test", "error", "")
	api(4*mn+40*sec, "")
	tool("t4", 4*mn+40*sec, 2*mn, "Bash", "make test", "ok", "")
	api(6*mn+50*sec, "")
	tool("t5", 6*mn+50*sec, 1*sec, "Agent", "general-purpose", "ok", "")
	results[len(results)-1].SpawnedAgentID, results[len(results)-1].Background = "agent-1", true
	api(7*mn, "")
	api(7*mn+5*sec, "agent-1")
	tool("t6", 7*mn+10*sec, 5*sec, "Read", "main.go", "ok", "agent-1")
	api(20*mn, "agent-1")
	add(agentlogdb.AgentLogEvent{Kind: "owner_turn", Trigger: "notification"}, 20*mn+5*sec)
	api(20*mn+15*sec, "")
	add(agentlogdb.AgentLogEvent{Kind: "pr_link", Target: "https://example.com/acme/app/pull/1"}, 20*mn+16*sec)
	add(agentlogdb.AgentLogEvent{Kind: "owner_turn", Trigger: "owner"}, 60*mn+15*sec)
	api(60*mn+30*sec, "")
	tool("t7", 60*mn+20*sec, 1*sec, "Read", "main.go", "ok", "")
	tool("t8", 60*mn+21*sec, 1*sec, "Read", "big.log", "error", "")
	results[len(results)-1].ErrorClass = "too_large"
	tool("t9", 60*mn+22*sec, 1*sec, "Read", "main.go", "ok", "")
	// The context grows by what the reads returned, under a listed skill.
	add(agentlogdb.AgentLogEvent{Kind: "api_call", Name: "claude-opus-5-5", InputTokens: 6000, OutputTokens: 50,
		CacheReadTokens: 0, Skill: "review"}, 60*mn+25*sec)
	evs[1].CostEstimated = true
	var parts []agentlogdb.AgentContextPart
	for i, p := range []string{"system", "tools", "instructions", "skills", "mcp"} {
		for _, lane := range []string{"", "agent-1"} {
			parts = append(parts, agentlogdb.AgentContextPart{SessionUUID: fixtureSession, AgentID: lane, Part: p, Bytes: int64(2000 * (i + 1))})
		}
	}
	var listing []agentlogdb.AgentSkillListed
	for _, k := range []string{"review", "pdf", "brainstorming"} {
		listing = append(listing, agentlogdb.AgentSkillListed{SessionUUID: fixtureSession, Skill: k, Bytes: 600})
	}
	unfinished := false

	_, err = d.al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: path, Agent: "claude", ReadOffset: 10, ParserVersion: 4}, ExpectOffset: -1,
		Sessions: []agentlogdb.AgentLogSession{{SessionUUID: fixtureSession, Agent: "claude", ProjectID: &wb, FolderPath: "/w", HomeCWD: "/w",
			SourcePath: path, StartedAt: at(0), EndedAt: at(60*mn + 30*sec), Model: "claude-opus-5-5", GitBranch: "feature/widget"}},
		Events: evs, ToolResults: results, ContextParts: parts, SkillListing: listing,
		Subagents: []agentlogdb.AgentSubagent{{SessionUUID: fixtureSession, AgentID: "agent-1", AgentType: "general-purpose", Depth: 1, Finished: &unfinished}},
	})
	require.NoError(t, err)

	oldPath := "/tmp/x/" + fixtureOldSession + ".jsonl"
	_, err = d.al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: oldPath, Agent: "claude", ReadOffset: 10, ParserVersion: 1}, ExpectOffset: -1,
		Sessions: []agentlogdb.AgentLogSession{{SessionUUID: fixtureOldSession, Agent: "claude", ProjectID: &wb, FolderPath: "/w", HomeCWD: "/w",
			SourcePath: oldPath, StartedAt: at(-2 * time.Hour), EndedAt: at(-2*time.Hour + 5*mn), Model: "claude-opus-5-5"}},
		Events: []agentlogdb.AgentLogEvent{{SessionUUID: fixtureOldSession, Key: "old:0", Kind: "api_call", Name: "claude-opus-5-5",
			TS: at(-2 * time.Hour), InputTokens: 10, OutputTokens: 5, CostUSD: 0.5, SrcPath: oldPath}},
	})
	require.NoError(t, err)
	require.NoError(t, d.al.SetImportProgress(wb, false, 2, day.Add(2*time.Hour)))
	// Watchtower's own AI (the spend block's own_ai); chat is the owner's own.
	usd := func(v float64) *float64 { return &v }
	require.NoError(t, d.InsertLLMCalls([]llmusage.Call{
		{CallID: "0000000000000f01", At: day.Add(time.Hour).Format(time.RFC3339), Surface: "watchtower", Purpose: "digest", OK: true,
			Tokens: llmusage.Tokens{ReportedCostUSD: usd(1)}},
		{CallID: "0000000000000f02", At: day.Add(time.Hour).Format(time.RFC3339), Surface: "workbench", Purpose: "hook:brief", OK: true,
			Tokens: llmusage.Tokens{ReportedCostUSD: usd(0.25)}},
		{CallID: "0000000000000f03", At: day.Add(time.Hour).Format(time.RFC3339), Surface: "chat", OK: true,
			Tokens: llmusage.Tokens{ReportedCostUSD: usd(9)}},
	}))
	return d, wb
}

// seedOpenCodeFixtureDB stores one imported OpenCode session as its importer
// writes it (tools under the report's own names; a failed command and a
// sub-agent, on a model OpenCode prices at zero) and gives the
// workbench a second one with nothing imported yet. It has its own database,
// so the overview fixture stays one harness's.
func seedOpenCodeFixtureDB(t *testing.T) (testDBs, int64) {
	t.Helper()
	d, wb := buildDB(t)
	require.NoError(t, d.SetWorkbenchAgentAnalytics(wb, true))
	_, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		VALUES (?, 'opencode', 'T', '/w', ?)`, wb, fixtureNotStored)
	require.NoError(t, err)
	day := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
	at := func(v time.Duration) string { return day.Add(v).Format(tsLayout) }
	path := "opencode:" + fixtureOpenCode
	var evs []agentlogdb.AgentLogEvent
	add := func(v time.Duration, e agentlogdb.AgentLogEvent) {
		e.SessionUUID, e.TS, e.SrcPath, e.SrcOffset = fixtureOpenCode, at(v), path, int64(len(evs))
		e.Key = fmt.Sprintf("%s:%d", e.Kind, len(evs))
		evs = append(evs, e)
	}
	call := func(v time.Duration, agent string) {
		add(v, agentlogdb.AgentLogEvent{Kind: "api_call", Name: "m1", AgentID: agent, InputTokens: 10, OutputTokens: 20, CacheReadTokens: 30})
	}
	add(0, agentlogdb.AgentLogEvent{Kind: "owner_turn", Trigger: "owner"})
	call(time.Second, "")
	add(2*time.Second, agentlogdb.AgentLogEvent{Kind: "tool", Name: "Bash", Target: "make test", Outcome: "pending"})
	evs[len(evs)-1].Key = "tool:call_1"
	add(3*time.Second, agentlogdb.AgentLogEvent{Kind: "tool", Name: "Agent", Target: "general", Outcome: "pending"})
	evs[len(evs)-1].Key = "tool:call_2"
	call(5*time.Second, "ses_fixture_child")
	add(6*time.Second, agentlogdb.AgentLogEvent{Kind: "tool", Name: "Read", Target: "main.go", AgentID: "ses_fixture_child", Outcome: "pending"})
	evs[len(evs)-1].Key = "tool:call_3"
	call(7*time.Second, "ses_fixture_child")
	finished := true
	_, err = d.al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: path, Agent: "opencode", ReadOffset: 1, ParserVersion: 4}, ExpectOffset: -1,
		Sessions: []agentlogdb.AgentLogSession{{SessionUUID: fixtureOpenCode, Agent: "opencode", ProjectID: &wb, FolderPath: "/w", HomeCWD: "/w",
			SourcePath: path, StartedAt: at(0), EndedAt: at(9 * time.Second), Model: "m1"}},
		Events: evs,
		ToolResults: []agentlogdb.AgentToolResult{
			{ToolUseID: "call_1", TS: at(4 * time.Second), Outcome: "error", ErrorClass: "exit_code"},
			{ToolUseID: "call_2", TS: at(8 * time.Second), Outcome: "ok", SpawnedAgentID: "ses_fixture_child"},
			{ToolUseID: "call_3", TS: at(6500 * time.Millisecond), Outcome: "ok"},
		},
		Subagents: []agentlogdb.AgentSubagent{{SessionUUID: fixtureOpenCode, AgentID: "ses_fixture_child", AgentType: "general", Depth: 1, Finished: &finished}},
	})
	require.NoError(t, err)
	return d, wb
}

// TestDesktopReportFixtures pins the Desktop decoding fixtures to what the
// builders produce: a renamed or reshaped key on the Go side fails here, and
// AgentReportDecodingTests fails on the Swift side.
func TestDesktopReportFixtures(t *testing.T) {
	d, wb := seedFixtureDB(t)
	now := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	ov, err := BuildOverview(d.DB, d.al, wb, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), now, English, AgentAll)
	require.NoError(t, err)
	require.NoError(t, ov.AddSpend(context.Background(), d.DB, d.al, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), now, time.UTC))
	det, err := BuildSession(d.DB, d.al, wb, fixtureSession, now, English)
	require.NoError(t, err)

	od, owb := seedOpenCodeFixtureDB(t)
	imported, err := BuildSession(od.DB, od.al, owb, fixtureOpenCode, now, English)
	require.NoError(t, err)
	require.Len(t, imported.Lanes, 2)
	require.NotEmpty(t, imported.Commands)
	notStored, err := BuildSession(od.DB, od.al, owb, fixtureNotStored, now, English)
	require.NoError(t, err)
	require.True(t, notStored.NoData)

	dir := filepath.Join("..", "..", "WatchtowerDesktop", "Tests", "Core", "Fixtures")
	for name, v := range map[string]any{"agent-report-overview.json": ov, "agent-report-session.json": det,
		"agent-report-session-opencode.json": imported, "agent-report-session-nodata.json": notStored} {
		got, err := json.MarshalIndent(v, "", "  ")
		require.NoError(t, err)
		got = append(got, '\n')
		file := filepath.Join(dir, name)
		if *updateFixtures {
			require.NoError(t, os.WriteFile(file, got, 0o644))
			t.Logf("wrote %s (%d bytes)", file, len(got))
			continue
		}
		want, err := os.ReadFile(file)
		require.NoError(t, err, "missing fixture — run with -update to create it")
		assertFixtureEq(t, want, got, name)
	}
}

// TestDesktopHistoryFixture pins the Desktop History fixture to what
// BuildHistory produces over synthetic events: the All view by day, with
// Watchtower's own AI, a global coach marker with an effect and one too
// early to tell. Run with -update to rewrite it.
func TestDesktopHistoryFixture(t *testing.T) {
	d, wb := buildDB(t)
	acceptCoach(t, d, 0, "Keep answers short", local("2026-12-06", 10, 0))
	acceptCoach(t, d, 0, "Read files with a line range", local("2026-12-15", 10, 0))
	putSessionsOn(t, d.al, wb, "claude", "before", 5, 2, local("2026-12-01", 9, 0))
	putSessionsOn(t, d.al, wb, "claude", "after", 5, 1.5, local("2026-12-08", 9, 0))
	putSessionsOn(t, d.al, wb, "codex", "today", 1, 1, local("2026-12-16", 9, 0))
	rollUp(t, d.al, wb, historyNow)
	require.NoError(t, d.InsertLLMCalls([]llmusage.Call{
		ownAICall("00000000000000b1", local("2026-12-02", 12, 0), "watchtower", 0.25),
		ownAICall("00000000000000b2", local("2026-12-16", 10, 0), "workbench", 0.5),
	}))
	require.NoError(t, d.RollupLLMDaily(context.Background(), historyNow, rollupZone))

	h := history(t, d, 0, "day", AgentAll, historyNow)
	require.Len(t, h.Markers, 2)
	require.NotNil(t, h.Markers[0].EffectPct)
	require.Nil(t, h.Markers[1].EffectPct)
	got, err := json.MarshalIndent(h, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	file := filepath.Join("..", "..", "WatchtowerDesktop", "Tests", "Core", "Fixtures", "agent-history.json")
	if *updateFixtures {
		require.NoError(t, os.WriteFile(file, got, 0o644))
		t.Logf("wrote %s (%d bytes)", file, len(got))
		return
	}
	want, err := os.ReadFile(file)
	require.NoError(t, err, "missing fixture — run with -update to create it")
	assertFixtureEq(t, want, got, "agent-history.json")
}

// assertFixtureEq compares a fixture with what the builders produce, with
// every number rounded to 9 decimals: the last bits of a float sum differ
// between arm64 (fused multiply-add) and amd64, and a fixture written on a
// Mac must still pass on the Linux CI runner.
func assertFixtureEq(t *testing.T, want, got []byte, name string) {
	t.Helper()
	var w, g any
	require.NoError(t, json.Unmarshal(want, &w), name)
	require.NoError(t, json.Unmarshal(got, &g), name)
	assert.Equal(t, roundFloats(w), roundFloats(g), "%s is stale — run with -update", name)
}

func roundFloats(v any) any {
	switch x := v.(type) {
	case float64:
		return math.Round(x*1e9) / 1e9
	case []any:
		for i := range x {
			x[i] = roundFloats(x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = roundFloats(x[k])
		}
	}
	return v
}
