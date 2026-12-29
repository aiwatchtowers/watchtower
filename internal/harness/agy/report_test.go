package agy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/coach"
	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
)

// The session report and the coach over the rows the importer stores. Neither
// writes them: ParseSessionLog's caller is their one writer.

var reportNow = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

// report is the period's overview and the drill-down of session sid.
func (f *importFixture) report(sid string) (*agentreport.Overview, *agentreport.SessionDetail) {
	f.t.Helper()
	ov, err := agentreport.BuildOverview(f.d, f.al, f.wb, time.Time{}, reportNow, agentreport.English, "")
	require.NoError(f.t, err)
	det, err := agentreport.BuildSession(f.d, f.al, f.wb, sid, reportNow, agentreport.English)
	require.NoError(f.t, err)
	return ov, det
}

// shownReport is what the report says of the stored rows, the import's own
// progress left out.
func (f *importFixture) shownReport() string {
	f.t.Helper()
	ov, det := f.report(parentID)
	ov.Import = agentreport.ImportState{}
	got, err := json.MarshalIndent([]any{ov, det}, "", "  ")
	require.NoError(f.t, err)
	return string(got)
}

// reopen closes and opens agentlog.db, as a new process does.
func (f *importFixture) reopen() {
	f.t.Helper()
	require.NoError(f.t, f.al.Close())
	al, err := agentlogdb.Open(filepath.Join(f.dir, "agentlog.db"))
	require.NoError(f.t, err)
	f.t.Cleanup(func() { _ = al.Close() })
	f.al = al
}

// A captured session: its model, tool call, turn times and tokens. Gemini has
// no price here, so the cost is 0 and every call is counted as without one.
func TestAgentlogReport_AgyGolden(t *testing.T) {
	f, res := imported(t, capture(t, "tool_run"))
	require.NoError(t, res.FirstFailure)
	ov, det := f.report(parentID)

	got, err := json.MarshalIndent(struct {
		Sessions []agentreport.SessionRow
		Totals   agentreport.Totals
		Time     agentreport.TimeSplit
		Models   []agentreport.ModelRow
		Commands []agentreport.CommandRow
		Detail   *agentreport.SessionDetail
	}{ov.Sessions, ov.Totals, ov.Time, ov.Models, ov.Commands, det}, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	path := filepath.Join("testdata", "analytics", "report.golden.json")
	if *updateAnalytics {
		require.NoError(t, os.WriteFile(path, got, 0o600))
	}
	assert.Equal(t, string(readFile(t, path)), string(got), "go test ./internal/harness/agy -run TestAgentlogReport_AgyGolden -update")
}

// A transcript agy left without a row: empty, half a first line, or only a
// step of its own.
func TestAgentlogReport_AgyEmptySession(t *testing.T) {
	half := userLine("go")[:20]
	for name, text := range map[string]string{"empty file": "", "half a line": half} {
		f, res := imported(t, text)
		require.NoError(t, res.FirstFailure, name)
		ov, det := f.report(parentID)
		assert.Empty(t, ov.Sessions, name)
		assert.True(t, det.NoData, name) // the CLI prints "no imported data"
		assert.Equal(t, string(ID), det.Session.Agent, name)
		assert.Empty(t, det.Lanes, name)
		assert.Empty(t, det.Hints, name)
	}

	f, res := imported(t, messageLine("system", "started"))
	require.NoError(t, res.FirstFailure)
	require.Zero(t, f.count(`SELECT COUNT(*) FROM agent_log_events`))
	ov, det := f.report(parentID)
	require.Len(t, ov.Sessions, 1)
	assert.Equal(t, string(ID), ov.Sessions[0].Agent)
	assert.Empty(t, ov.Sessions[0].TokensNote, "no call, so nothing is missing")
	assert.False(t, det.NoData)
	assert.Zero(t, det.Time.ActiveMS)
	assert.Empty(t, det.Commands)
}

// The report shows whole slices only: one that fails part-way changes nothing
// in it, the first one included. It keeps no state of its own: a new process,
// and a transcript that is gone, read the same.
func TestAgentlogReport_AgyReadsCommittedOnly(t *testing.T) {
	text := analyticsLog(t)
	head := strings.Join(strings.SplitAfter(text, "\n")[:5], "")
	const fail = `CREATE TRIGGER test_fail BEFORE INSERT ON agent_log_events WHEN NEW.name = 'Agent'
		BEGIN SELECT RAISE(ABORT, 'synthetic failure'); END`

	first := newImportFixture(t)
	first.session(first.wb, string(ID), parentID)
	first.write(parentID, text)
	_, err := first.al.Exec(fail)
	require.NoError(t, err)
	require.ErrorContains(t, first.scan().FirstFailure, "synthetic failure")
	ov, det := first.report(parentID)
	assert.Empty(t, ov.Sessions)
	assert.True(t, det.NoData)

	f, res := imported(t, head)
	require.NoError(t, res.FirstFailure)
	ov, det = f.report(parentID)
	require.Len(t, ov.Sessions, 1)
	require.NotZero(t, det.Time.ActiveMS)
	before := f.shownReport()
	f.write(parentID, text[len(head):])
	_, err = f.al.Exec(fail)
	require.NoError(t, err)
	require.ErrorContains(t, f.scan().FirstFailure, "synthetic failure")
	assert.Equal(t, before, f.shownReport())

	_, err = f.al.Exec(`DROP TRIGGER test_fail`)
	require.NoError(t, err)
	require.NoError(t, f.scan().FirstFailure)
	after := f.shownReport()
	assert.NotEqual(t, before, after)

	require.NoError(t, os.Remove(f.logPath(parentID)))
	f.reopen()
	assert.Equal(t, after, f.shownReport())
}

// A rule made for agy's repository text is measured on agy's sessions.
func TestAgyCoachMeasuresAgySessions(t *testing.T) {
	const otherID = "00000000-0000-0000-0000-000000000003"
	f := newImportFixture(t)
	for sid, name := range map[string]string{parentID: "interrupted_tool", kidID: "declined_tool", otherID: "denied_by_hook"} {
		f.session(f.wb, string(ID), sid)
		f.write(sid, capture(t, name))
	}
	require.NoError(t, f.scan().FirstFailure)
	// A Claude Code session of the same period, with an interrupt of its own.
	at := "2026-12-27T12:00:00.000Z"
	_, err := f.al.ApplyAgentLogBatch(agentlogdb.AgentLogBatch{
		File: agentlogdb.AgentLogFile{Path: "c.jsonl", Agent: "claude", ReadOffset: 1, ParserVersion: 4}, ExpectOffset: -1,
		Sessions: []agentlogdb.AgentLogSession{{SessionUUID: "c", Agent: "claude", ProjectID: &f.wb, FolderPath: f.folder,
			HomeCWD: f.folder, SourcePath: "c.jsonl", StartedAt: at, EndedAt: at}},
		Events: []agentlogdb.AgentLogEvent{{Key: "c:1", Kind: "owner_turn", Trigger: "interrupt", SessionUUID: "c", SrcPath: "c.jsonl", TS: at}},
	})
	require.NoError(t, err)

	agent := coach.AgentFor("instructions_repo:" + string(ID))
	assert.Equal(t, string(ID), agent)
	m, err := coach.Measure(f.d, f.al, f.wb, reportNow.AddDate(0, 0, -7), reportNow, agent)
	require.NoError(t, err)
	assert.Equal(t, 3, m.Sessions)
	assert.Equal(t, 3, m.Signals.DenialSessions, "agy's log tells a refused call")
	assert.Equal(t, 1, m.Signals.Denied, "the hook's; the owner's no is a rejection")
	assert.Equal(t, 2, m.Signals.Interrupts)
}

// The weekly pass reads agy's rows: calls its hook refused become a signal
// that names agy and quotes none of its files.
func TestAgyCoachSignalsReadAgyRows(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // Collect reads the owner's own texts
	denied := stepLine(stepModel, "", `,"tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./x"}}]`) +
		strings.Replace(failedWith(hookDenied+": no"), "10:00:01Z", "10:00:11Z", 1) // the report drops a hint with no time spent
	f, res := imported(t, numbered(userLine("go")+strings.Repeat(denied, agentreport.DenialMin)))
	require.NoError(t, res.FirstFailure)

	in, err := coach.Collect(context.Background(), f.d, f.al,
		func(db.RecentWorkbenchSession) ([]sessionfeed.Entry, error) { return nil, nil }, reportNow)
	require.NoError(t, err)
	var texts []string
	for _, s := range in.Signals {
		if s.Kind == coach.KindHint && strings.Contains(s.Ref, "hint:T2@") {
			assert.Equal(t, "hint:T2@wb"+strconv.FormatInt(f.wb, 10)+":"+string(ID), s.Ref)
			texts = append(texts, s.Text)
		}
	}
	require.Len(t, texts, 1, "%+v", in.Signals)
	assert.Contains(t, texts[0], "go test")
	assert.Contains(t, texts[0], " Signal: denied, now 3.00 per session.")
	assert.Contains(t, texts[0], " Agents: "+agentreport.AgentTag(string(ID))+".")
	assert.NotContains(t, texts[0], ".claude")
}
