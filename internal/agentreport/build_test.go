package agentreport

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
)

// testDBs is a report's two handles: watchtower.db (embedded: workbenches,
// targets) and agentlog.db.
type testDBs struct {
	*db.DB
	al *agentlogdb.DB
}

func buildDB(t *testing.T) (testDBs, int64) {
	t.Helper()
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "w.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	al, err := agentlogdb.Open(filepath.Join(dir, "agentlog.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = al.Close() })
	_, err = agentlogdb.MoveFromMain(context.Background(), d, al, agentlogdb.MoveLockPath(filepath.Join(dir, "agentlog.db")))
	require.NoError(t, err)
	wb, err := d.CreateWorkbench("app", t.TempDir())
	require.NoError(t, err)
	return testDBs{DB: d, al: al}, wb
}

// putSession stores one session with n events one second apart from t0; the
// file is parsed at version.
func putSession(t *testing.T, d testDBs, wb int64, id string, n, version int) {
	t.Helper()
	putSessionWith(t, d, wb, id, n, version, nil)
}

// putSessionWith adds extra events (their SrcPath and SrcOffset are set here).
func putSessionWith(t *testing.T, d testDBs, wb int64, id string, n, version int, extra []agentlogdb.AgentLogEvent) {
	t.Helper()
	path := "/tmp/x/" + id + ".jsonl"
	start := t0.Format(tsLayout)
	end := t0.Add(time.Duration(n) * time.Second).Format(tsLayout)
	evs := make([]agentlogdb.AgentLogEvent, 0, n)
	for i := range n {
		e := agentlogdb.AgentLogEvent{SessionUUID: id, Key: fmt.Sprintf("%s:%d", id, i), SrcPath: path, SrcOffset: int64(i),
			TS: t0.Add(time.Duration(i) * time.Second).Format(tsLayout)}
		switch i % 4 {
		case 0:
			e.Kind, e.Trigger = "owner_turn", "owner"
		case 1:
			e.Kind, e.Name, e.OutputTokens, e.InputTokens, e.CostUSD = "api_call", "claude-opus-5-5", 5, 10, 0.01
		default:
			e.Kind, e.Name, e.Target, e.Outcome = "tool", "Bash", "go test ./...", "ok"
			e.TS = t0.Add(time.Duration(i) * time.Second).Format(tsLayout)
		}
		evs = append(evs, e)
	}
	for i, e := range extra {
		e.SessionUUID, e.Key, e.SrcPath, e.SrcOffset = id, fmt.Sprintf("%s:x%d", id, i), path, int64(1000+i)
		evs = append(evs, e)
	}
	_, err := d.al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: path, Agent: "claude", ReadOffset: 10, ParserVersion: version}, ExpectOffset: -1,
		Sessions: []agentlogdb.AgentLogSession{{SessionUUID: id, Agent: "claude", ProjectID: &wb, FolderPath: "/w", HomeCWD: "/w",
			SourcePath: path, StartedAt: start, EndedAt: end, Model: "claude-opus-5-5"}},
		Events: evs,
	})
	require.NoError(t, err)
	if version < 2 {
		require.NoError(t, d.al.MarkAgentLogFileMissing(path, "2026-10-10T00:00:00Z"))
	}
}

func TestBuildOverview_OldFormatExcludedFromTime(t *testing.T) {
	d, wb := buildDB(t)
	res, err := d.Exec(`INSERT INTO targets (text, period_start, period_end, project_id, status) VALUES ('goal', '2026-01-01', '2026-12-31', ?, 'in_progress')`, wb)
	require.NoError(t, err)
	tid, _ := res.LastInsertId()
	_, err = d.Exec(`UPDATE target_status_history SET changed_at = ? WHERE target_id = ?`, t0.Add(-time.Hour).Format("2006-01-02T15:04:05Z"), tid)
	require.NoError(t, err)
	at := func(s int) string { return t0.Add(time.Duration(s) * time.Second).Format(tsLayout) }
	extra := []agentlogdb.AgentLogEvent{
		{Kind: "tool", Name: "Agent", Target: "general", Outcome: "ok", SpawnedAgentID: "a1", TS: at(2)},
		{Kind: "tool", Name: "mcp__watchtower-workbench__update_target", Target: fmt.Sprintf("#%d", tid), Outcome: "ok", TS: at(3)},
		{Kind: "api_call", Name: "claude-opus-5-5", AgentID: "a1", TS: at(5)},
		{Kind: "api_call", Name: "claude-opus-5-5", AgentID: "a1", TS: at(9)},
	}
	putSessionWith(t, d, wb, "new", 40, 2, extra)
	putSessionWith(t, d, wb, "old", 40, 1, extra)

	ov, err := BuildOverview(d.DB, d.al, wb, time.Time{}, t0.Add(time.Hour), English, AgentAll)
	require.NoError(t, err)
	assert.Equal(t, 1, ov.OldFormatSessions)
	assert.Equal(t, 2, ov.Totals.Sessions)
	assert.InDelta(t, 0.2, ov.Totals.CostUSD, 1e-9, "both sessions' cost counts")
	require.Len(t, ov.Sessions, 2)
	rows := map[string]SessionRow{}
	for _, r := range ov.Sessions {
		rows[r.UUID] = r
	}
	assert.True(t, rows["old"].OldFormat)
	assert.Zero(t, rows["old"].ActiveMS)
	assert.Positive(t, rows["new"].ActiveMS)
	assert.Equal(t, rows["new"].ActiveMS, ov.Time.ActiveMS, "only the new session is in the time split")
	assert.Equal(t, ov.Time.ActiveMS, ov.Totals.ActiveMS)
	assert.Equal(t, 1, ov.Subagents.Count, "the old session's subagent is not counted")
	require.Len(t, ov.Tasks, 1)
	assert.Equal(t, []string{"new"}, ov.Tasks[0].Sessions)
	for _, h := range ov.Hints {
		for _, e := range h.Evidence {
			assert.NotEqual(t, "old", e.Ref, "hint %s cites the old session", h.ID)
		}
	}
}

// #849 D6: the overview's import state follows the workbench's progress row.
func TestBuildOverview_ImportState(t *testing.T) {
	stamp := t0.Format(time.RFC3339)
	for _, tc := range []struct {
		name string
		set  func(d testDBs, wb int64) error
		want ImportState
	}{
		{"no row", func(testDBs, int64) error { return nil }, ImportState{State: "not_started"}},
		{"incomplete", func(d testDBs, wb int64) error { return d.al.SetImportProgress(wb, false, 3, t0) },
			ImportState{State: "loading", FilesStored: 3, UpdatedAt: stamp}},
		{"complete", func(d testDBs, wb int64) error { return d.al.SetImportProgress(wb, true, 7, t0) },
			ImportState{State: "done", FilesStored: 7, UpdatedAt: stamp}},
		{"complete then incomplete", func(d testDBs, wb int64) error {
			if err := d.al.SetImportProgress(wb, true, 7, t0.Add(-time.Hour)); err != nil {
				return err
			}
			return d.al.SetImportProgress(wb, false, 8, t0)
		}, ImportState{State: "loading", FilesStored: 8, UpdatedAt: stamp}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, wb := buildDB(t)
			require.NoError(t, d.SetWorkbenchAgentAnalytics(wb, true))
			require.NoError(t, tc.set(d, wb))
			ov, err := BuildOverview(d.DB, d.al, wb, time.Time{}, t0, English, AgentAll)
			require.NoError(t, err)
			assert.Equal(t, tc.want, ov.Import)
		})
	}
}

// Before the one-time move no scan runs, so the overview says so instead of
// "not started" or a stale progress row.
func TestBuildOverview_ImportWaitingForMove(t *testing.T) {
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "w.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	al, err := agentlogdb.Open(filepath.Join(dir, "agentlog.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = al.Close() })
	wb, err := d.CreateWorkbench("app", t.TempDir())
	require.NoError(t, err)
	require.NoError(t, d.SetWorkbenchAgentAnalytics(wb, true))
	require.NoError(t, al.SetImportProgress(wb, false, 3, t0))

	ov, err := BuildOverview(d, al, wb, time.Time{}, t0, English, AgentAll)
	require.NoError(t, err)
	assert.Equal(t, ImportState{State: "waiting_for_move"}, ov.Import)

	_, err = agentlogdb.MoveFromMain(context.Background(), d, al, agentlogdb.MoveLockPath(filepath.Join(dir, "agentlog.db")))
	require.NoError(t, err)
	ov, err = BuildOverview(d, al, wb, time.Time{}, t0, English, AgentAll)
	require.NoError(t, err)
	assert.Equal(t, "loading", ov.Import.State)
}

func TestBuildSession_UnknownIsError(t *testing.T) {
	d, wb := buildDB(t)
	putSession(t, d, wb, "s1", 8, 2)
	det, err := BuildSession(d.DB, d.al, wb, "s1", t0, English)
	require.NoError(t, err)
	assert.Equal(t, "s1", det.Session.UUID)
	_, err = BuildSession(d.DB, d.al, wb, "nope", t0, English)
	assert.Error(t, err)
	_, err = BuildSession(d.DB, d.al, wb+1, "s1", t0, English)
	assert.Error(t, err)
}

func TestBuildSession_MainLaneFirst(t *testing.T) {
	d, wb := buildDB(t)
	at := func(s int) string { return t0.Add(time.Duration(s) * time.Second).Format(tsLayout) }
	extra := []agentlogdb.AgentLogEvent{
		{Kind: "tool", Name: "Agent", Target: "general", Outcome: "ok", SpawnedAgentID: "a1", TS: at(2)},
		{Kind: "api_call", Name: "claude-opus-5-5", AgentID: "a1", TS: at(3)},
		{Kind: "api_call", Name: "claude-opus-5-5", AgentID: "a1", TS: at(5)},
	}
	putSessionWith(t, d, wb, "new", 8, 2, extra)
	putSessionWith(t, d, wb, "old", 8, 1, extra)

	det, err := BuildSession(d.DB, d.al, wb, "new", t0, English)
	require.NoError(t, err)
	require.Len(t, det.Lanes, 2)
	assert.Empty(t, det.Lanes[0].AgentID, "the main agent's lane comes first")
	evs, err := d.al.AgentReportEvents([]string{"new"})
	require.NoError(t, err)
	_, mainSegs := SessionTime(evs)
	require.NotEmpty(t, mainSegs)
	assert.Equal(t, mainSegs, det.Lanes[0].Segments)
	assert.Equal(t, "a1", det.Lanes[1].AgentID)

	old, err := BuildSession(d.DB, d.al, wb, "old", t0, English)
	require.NoError(t, err)
	assert.Empty(t, old.Lanes, "an old-format session has no lanes")
}

// The session drill-down reads the workbench folder too, so C1 there gets
// its open_file fix.
func TestBuildSession_C1OpenFile(t *testing.T) {
	d, wb := buildDB(t)
	putSession(t, d, wb, "new", 8, 3)
	for part, n := range map[string]int{"instructions": 6000, "tools": 4000} {
		_, err := d.al.Exec(`INSERT INTO agent_log_context_parts (session_uuid, agent_id, part, bytes) VALUES ('new', '', ?, ?)`, part, n)
		require.NoError(t, err)
	}
	w, err := d.GetWorkbench(wb)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(w.FolderPath, "CLAUDE.md"), []byte("rules\n"), 0o644))

	det, err := BuildSession(d.DB, d.al, wb, "new", t0.Add(time.Hour), English)
	require.NoError(t, err)
	hs := hintsOf(det.Hints, "C1")
	require.Len(t, hs, 1)
	assert.Equal(t, &Fix{Kind: FixOpenFile, Ref: "CLAUDE.md"}, hs[0].Fix)
}

// seedPerf fills agentlog.db with days × 25 sessions of 200 parser-v3
// events each (result sizes, error classes, context parts per lane, a skill
// listing, subagents), all before now: 30 days are the 150k events of the
// owner's busiest month.
func seedPerf(t *testing.T, d testDBs, wb int64, now time.Time, days int) {
	t.Helper()
	tx, err := d.al.Begin()
	require.NoError(t, err)
	ins, err := tx.Prepare(`INSERT INTO agent_log_events (session_uuid, key, kind, ts, name, target, outcome, duration_ms,
		input_tokens, output_tokens, cost_usd, src_path, src_offset, agent_id, error_class, result_bytes, skill, thinking_tokens)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	require.NoError(t, err)
	part, err := tx.Prepare(`INSERT INTO agent_log_context_parts (session_uuid, agent_id, part, bytes) VALUES (?,?,?,?)`)
	require.NoError(t, err)
	listed, err := tx.Prepare(`INSERT INTO agent_log_skill_listing (session_uuid, skill, bytes) VALUES (?,?,?)`)
	require.NoError(t, err)
	sub, err := tx.Prepare(`INSERT INTO agent_log_subagents (session_uuid, agent_id, agent_type, depth, finished) VALUES (?,?,?,?,?)`)
	require.NoError(t, err)
	errClasses := []string{"exit_code", "too_large", "not_found", "edit_no_match", "automode-blocked"}
	for day := range days {
		for s := range 25 {
			id := fmt.Sprintf("s-%d-%d", day, s)
			path := "/tmp/x/" + id + ".jsonl"
			base := now.AddDate(0, 0, -day).Add(time.Duration(s)*time.Minute - time.Hour) // all before now
			_, err := tx.Exec(`INSERT INTO agent_log_files (path, agent, size, mtime, read_offset, parser_version)
				VALUES (?, 'claude', 1, '', 1, 4)`, path)
			require.NoError(t, err)
			_, err = tx.Exec(`INSERT INTO agent_log_sessions (session_uuid, agent, project_id, folder_path, home_cwd, source_path, started_at, ended_at)
				VALUES (?, 'claude', ?, '/w', '/w', ?, ?, ?)`, id, wb, path, base.Format(tsLayout), base.Add(25*time.Minute).Format(tsLayout))
			require.NoError(t, err)
			for _, lane := range []string{"", "a1", "a2"} {
				for j, p := range []string{"system", "tools", "instructions", "skills", "agents", "mcp", "deferred_tools", "hooks"} {
					_, err = part.Exec(id, lane, p, 1000*(j+1))
					require.NoError(t, err)
				}
			}
			for k := range 40 {
				_, err = listed.Exec(id, fmt.Sprintf("skill-%d", k), 120)
				require.NoError(t, err)
			}
			_, err = sub.Exec(id, "a1", "general-purpose", 1, 1)
			require.NoError(t, err)
			_, err = sub.Exec(id, "a2", "Explore", 1, 0)
			require.NoError(t, err)
			for i := range 200 {
				ts := base.Add(time.Duration(i) * 700 * time.Millisecond).Format(tsLayout)
				key := fmt.Sprintf("%s:%d", id, i)
				lane := ""
				if i >= 160 {
					lane = []string{"a1", "a2"}[i%2]
				}
				skill := ""
				if i%20 == 1 {
					skill = fmt.Sprintf("skill-%d", i%7)
				}
				switch i % 5 {
				case 0:
					_, err = ins.Exec(id, key, "owner_turn", ts, "", "", "", nil, 0, 0, 0, path, i, lane, "", nil, "", 0)
				case 1, 2:
					_, err = ins.Exec(id, key, "api_call", ts, "claude-opus-5-5", "", "", nil, 100+i*10, 50, 0.01, path, i, lane, "", nil, skill, 20)
				case 3:
					_, err = ins.Exec(id, key, "tool", ts, "Read", fmt.Sprintf("/w/f%d.go", i%9), "ok", 300, 0, 0, 0, path, i, lane, "", 4000+i, skill, 0)
				default:
					outcome, class := "ok", ""
					if i%15 == 4 {
						outcome, class = "error", errClasses[(i/15)%len(errClasses)]
					}
					_, err = ins.Exec(id, key, "tool", ts, "Bash", "go test ./...", outcome, 300, 0, 0, 0, path, i, lane, class, 2000, skill, 0)
				}
				require.NoError(t, err)
			}
		}
	}
	require.NoError(t, tx.Commit())
}

// perfGrowth is how many times more sessions the big overview reads than
// the small one, and perfMaxGrowth the most its CPU time may grow: linear
// work grows by about perfGrowth (less, with fixed costs), quadratic work
// (a per-session pass over every event, a lost index) by perfGrowth² = 25.
const (
	perfGrowth    = 5
	perfMaxGrowth = 3 * perfGrowth
)

// perfCeiling caps the CPU time of the 150k-event overview (about 1 s
// measured): a ceiling that holds on any machine, under any load (CPU
// time does not count the waits for a core), so a regression that makes
// every size costlier still fails, which the ratio alone would not see.
const perfCeiling = 10 * time.Second

// BuildOverview stays linear in the events it reads, with the v2 blocks
// (Context, Skills, Trouble) doing their full work over 150k events. Linear
// is measured as scaling, not as a wall-clock budget: the process CPU time
// of 30 days of sessions against 6 days, the fastest of interleaved runs,
// so a loaded machine cannot fail it and the fixed costs only lower the
// ratio.
func TestBuildOverview_Performance(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("150k events: skipped under -short and the race detector (cost, not timing)")
	}
	now := time.Now().UTC()
	small, smallWB := buildDB(t)
	seedPerf(t, small, smallWB, now, 30/perfGrowth)
	big, bigWB := buildDB(t)
	seedPerf(t, big, bigWB, now, 30)

	var ov *Overview
	fastSmall, fastBig := time.Duration(1<<62), time.Duration(1<<62)
	for range 3 {
		fastSmall = min(fastSmall, cpuTime(t, func() {
			_, err := BuildOverview(small.DB, small.al, smallWB, time.Time{}, now, English, AgentAll)
			require.NoError(t, err)
		}))
		fastBig = min(fastBig, cpuTime(t, func() {
			var err error
			ov, err = BuildOverview(big.DB, big.al, bigWB, time.Time{}, now, English, AgentAll)
			require.NoError(t, err)
		}))
	}
	assert.Equal(t, 750, ov.Totals.Sessions)
	assert.Equal(t, 750, ov.Context.FactsSessions, "every session has the v3 facts")
	assert.Equal(t, 750, ov.Skills.FactsSessions)
	assert.Equal(t, 750, ov.Trouble.FactsSessions)
	assert.NotEmpty(t, ov.Trouble.Classes, "the trouble block did its work")
	ratio := float64(fastBig) / float64(max(fastSmall, time.Millisecond))
	t.Logf("BuildOverview CPU: %v over 150k v3 events, %v over 1/%d of them, x%.2f", fastBig, fastSmall, perfGrowth, ratio)
	assert.LessOrEqual(t, ratio, float64(perfMaxGrowth), "%d× the sessions cost x%.2f CPU, want at most x%d (linear)", perfGrowth, ratio, perfMaxGrowth)
	assert.Less(t, fastBig, perfCeiling, "150k-event overview CPU time")
}

// cpuTime is the user plus system CPU time the process spends running f.
// Unlike the wall clock it does not grow while other processes have the
// machine.
func cpuTime(t *testing.T, f func()) time.Duration {
	t.Helper()
	runtime.GC() // a collection owed by an earlier run is not f's
	before := processCPU(t)
	f()
	return processCPU(t) - before
}

func processCPU(t *testing.T) time.Duration {
	t.Helper()
	var ru syscall.Rusage
	require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &ru))
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

// The overview measures the trouble of the v3 sessions only, with their
// subagents, and feeds it to the hints.
func TestBuildOverview_Trouble(t *testing.T) {
	d, wb := buildDB(t)
	at := func(s int) string { return t0.Add(time.Duration(s) * time.Second).Format(tsLayout) }
	extra := []agentlogdb.AgentLogEvent{
		{Kind: "owner_turn", Trigger: "interrupt", TS: at(41)},
		{Kind: "owner_turn", Trigger: "interrupt", TS: at(50)},
		{Kind: "owner_turn", Trigger: "interrupt", TS: at(60)},
		{Kind: "api_error", ErrorClass: "429", TS: at(61)},
	}
	putSessionWith(t, d, wb, "new", 40, 3, extra)
	putSessionWith(t, d, wb, "v2", 40, 2, extra)
	no := false
	for _, sid := range []string{"new", "v2"} {
		_, err := d.al.UpsertAgentSubagent(agentlogdb.AgentSubagent{SessionUUID: sid, AgentID: "a1", Finished: &no})
		require.NoError(t, err)
	}

	ov, err := BuildOverview(d.DB, d.al, wb, time.Time{}, t0.Add(2*time.Hour), English, AgentAll)
	require.NoError(t, err)
	assert.Equal(t, 1, ov.Trouble.FactsSessions)
	assert.Equal(t, 3, ov.Trouble.Interrupts)
	assert.Equal(t, 1, ov.Trouble.RateLimited)
	assert.Equal(t, 1, ov.Trouble.UnfinishedSubagents)
	assert.Equal(t, []SessionCount{{"new", 3}}, ov.Trouble.InterruptSessions)
	require.Len(t, hintsOf(ov.Hints, "T3"), 1)

	det, err := BuildSession(d.DB, d.al, wb, "new", t0.Add(time.Hour), English)
	require.NoError(t, err)
	assert.Len(t, hintsOf(det.Hints, "T3"), 1, "the session's drill-down has the trouble hints too")
}

// Task 4.4: the agent filter and the per-block agents.
func TestBuildOverview_AgentFilter(t *testing.T) {
	d, wb := buildDB(t)
	putSession(t, d, wb, "claude-1", 8, 3)
	storeCodex(t, d, wb)
	now := t0.Add(time.Hour)

	all, err := BuildOverview(d.DB, d.al, wb, time.Time{}, now, English, AgentAll)
	require.NoError(t, err)
	assert.Equal(t, "all", all.Agent)
	assert.Equal(t, []string{"claude", "codex"}, all.Agents)
	assert.Equal(t, []string{"claude", "codex"}, all.AgentFilter)
	assert.Equal(t, []string{"claude"}, all.Context.Agents, "a rollout carries no context facts")
	assert.Equal(t, []string{"claude"}, all.Skills.Agents)
	assert.Equal(t, []string{"claude", "codex"}, all.Trouble.Agents)

	cx, err := BuildOverview(d.DB, d.al, wb, time.Time{}, now, English, "codex")
	require.NoError(t, err)
	assert.Equal(t, "codex", cx.Agent)
	require.Len(t, cx.Sessions, 1)
	assert.Equal(t, cxSession, cx.Sessions[0].UUID)
	assert.Equal(t, 1, cx.Totals.Sessions)
	assert.Equal(t, []string{"codex"}, cx.Agents)
	assert.Equal(t, []string{}, cx.Context.Agents)
	assert.Equal(t, []string{}, cx.Skills.Agents)
	assert.Equal(t, []string{"codex"}, cx.Trouble.Agents)
	assert.Equal(t, []string{"claude", "codex"}, cx.AgentFilter, "the unfiltered period still has both")

	cl, err := BuildOverview(d.DB, d.al, wb, time.Time{}, now, English, "claude")
	require.NoError(t, err)
	require.Len(t, cl.Sessions, 1)
	assert.Equal(t, "claude-1", cl.Sessions[0].UUID)
	assert.Equal(t, []string{"claude"}, cl.Agents)
	assert.Equal(t, []string{"claude"}, cl.Context.Agents)
	assert.Equal(t, []string{"claude"}, cl.Trouble.Agents)
}

func TestBuildOverview_SingleAgentNoFilter(t *testing.T) {
	noFilter := func(t *testing.T, ov *Overview) {
		t.Helper()
		raw, err := json.Marshal(ov)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), `"agent_filter"`)
		assert.Contains(t, string(raw), `"agents":[`, "agents is never null")
	}
	t.Run("no sessions", func(t *testing.T) {
		d, wb := buildDB(t)
		ov, err := BuildOverview(d.DB, d.al, wb, time.Time{}, t0, English, AgentAll)
		require.NoError(t, err)
		noFilter(t, ov)
	})
	t.Run("empty period", func(t *testing.T) {
		d, wb := buildDB(t)
		putSession(t, d, wb, "claude-1", 8, 3)
		storeCodex(t, d, wb)
		ov, err := BuildOverview(d.DB, d.al, wb, t0.Add(48*time.Hour), t0.Add(72*time.Hour), English, AgentAll)
		require.NoError(t, err)
		assert.Empty(t, ov.Sessions)
		noFilter(t, ov)
	})
	t.Run("claude only", func(t *testing.T) {
		d, wb := buildDB(t)
		putSession(t, d, wb, "claude-1", 8, 3)
		ov, err := BuildOverview(d.DB, d.al, wb, time.Time{}, t0.Add(time.Hour), English, AgentAll)
		require.NoError(t, err)
		assert.Equal(t, []string{"claude"}, ov.Agents)
		noFilter(t, ov)
	})
}

func TestBuildOverview_CodexOnlyEmptyNotError(t *testing.T) {
	d, wb := buildDB(t)
	putSession(t, d, wb, "claude-1", 8, 3)
	ov, err := BuildOverview(d.DB, d.al, wb, time.Time{}, t0.Add(time.Hour), English, "codex")
	require.NoError(t, err)
	assert.Empty(t, ov.Sessions)
	assert.Zero(t, ov.Totals.Sessions)
	assert.Equal(t, []string{}, ov.Agents)
	assert.Equal(t, []string{}, ov.Context.Agents)
	assert.Equal(t, []string{}, ov.Trouble.Agents)
	assert.Nil(t, ov.AgentFilter)
	raw, err := json.Marshal(ov)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "null")
}

// The list a refusal and a flag's help show is exactly what ValidAgent takes.
func TestAgentChoices_NamesEveryRegisteredAgent(t *testing.T) {
	choices := AgentChoices()
	for _, name := range append([]string{AgentAll}, agentkind.Names()...) {
		assert.Contains(t, choices, name)
		assert.True(t, ValidAgent(name), name)
	}
	assert.ErrorContains(t, unknownAgent("gemini"), choices)
}

func TestBuildOverview_UnknownAgentRefused(t *testing.T) {
	d, wb := buildDB(t)
	_, err := BuildOverview(d.DB, d.al, wb, time.Time{}, t0, English, "gemini")
	require.ErrorIs(t, err, ErrUnknownAgent)
	ov, err := BuildOverview(d.DB, d.al, wb, time.Time{}, t0, English, "")
	require.NoError(t, err)
	assert.Equal(t, "all", ov.Agent, `"" means all`)
}
