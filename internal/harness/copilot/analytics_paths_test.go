package copilot

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/devpack"
	"watchtower/internal/harness"
)

// Review round 1 of Task C5: the importer's failure paths, the strict log
// lookup, denials across slices and scans, tool arguments and paths, the
// final tool's time and the billed AI units.

// evLine is one events.jsonl line of type typ at second sec.
func evLine(typ, data string, sec int) string {
	return fmt.Sprintf(`{"type":%q,"data":%s,"id":"00000000-0000-4000-8000-%012d","timestamp":"2026-01-01T00:%02d:%02d.000Z"}`+"\n",
		typ, data, sec+1, sec/60, sec%60)
}

func startLine(cwd string) string {
	return evLine("session.start", fmt.Sprintf(`{"sessionId":%q,"context":{"cwd":%q,"branch":"main"}}`, importSession, cwd), 0)
}

func usageLine(sec int) string {
	return evLine("session.usage_record", `{"usage":{"model":"example-model","inputTokens":1,"outputTokens":1}}`, sec)
}

// clockPastAfter reads the same time for its first n readings and an hour
// later from then on: with a one-second Budget, a scan whose budget is set
// at reading 1 and checked before the log at reading 2 stops at its first
// check between slices.
func clockPastAfter(n int) func() time.Time {
	t0, readings := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), 0
	return func() time.Time {
		readings++
		if readings > n {
			return t0.Add(time.Hour)
		}
		return t0
	}
}

// toolOutcome is the stored outcome and error class of call id.
func (f *importFixture) toolOutcome(call string) (outcome, class string) {
	f.t.Helper()
	require.NoError(f.t, f.al.QueryRow(`SELECT outcome, error_class FROM agent_log_events WHERE key = ?`,
		"tool:"+string(ID)+":"+importSession+":"+call).Scan(&outcome, &class))
	return outcome, class
}

// deniedLog is a log whose denial (permission.completed) is row 1000, the
// last row of agentlog's first slice, and whose failed completion follows
// it: the pair split across a slice boundary.
func deniedLog(folder string) (head, completion string) {
	var b strings.Builder
	b.WriteString(startLine(folder))
	for i := range 998 {
		b.WriteString(usageLine(1 + i%50))
	}
	b.WriteString(evLine("tool.execution_start", `{"toolCallId":"call_denied","toolName":"bash","arguments":{"command":"rm -rf example"}}`, 55))
	b.WriteString(evLine("permission.requested", `{"requestId":"r1","permissionRequest":{"kind":"shell","toolCallId":"call_denied"}}`, 56))
	b.WriteString(evLine("permission.completed", `{"requestId":"r1","toolCallId":"call_denied","result":{"kind":"denied-interactively-by-user"}}`, 57))
	return b.String(), evLine("tool.execution_complete", `{"toolCallId":"call_denied","success":false,"error":{"message":"example"}}`, 58)
}

// A denial and its failed completion in different slices of one scan, or a
// budget stop between them and the completion read by the next scan: the
// tool stays denied by the owner either way, and the resumed scan stores no
// row twice.
func TestCopilotImportDenialAcrossSlices(t *testing.T) {
	t.Run("one scan, two slices", func(t *testing.T) {
		f := newImportFixture(t)
		f.session(f.wb, string(ID), importSession)
		head, completion := deniedLog(f.folder)
		f.write(importSession, []byte(head+completion))
		res := f.scan()
		require.NoError(t, res.FirstFailure)
		assert.False(t, res.Incomplete)
		outcome, class := f.toolOutcome("call_denied")
		assert.Equal(t, "denied", outcome)
		assert.Equal(t, "user-rejected", class)
	})
	t.Run("a budget stop between the slices", func(t *testing.T) {
		f := newImportFixture(t)
		f.session(f.wb, string(ID), importSession)
		head, completion := deniedLog(f.folder)
		f.write(importSession, []byte(head+completion))
		o := f.options()
		o.Budget, o.Now = time.Second, clockPastAfter(2)
		res, err := agentlog.Scan(context.Background(), f.d, f.al, f.wb, o)
		require.NoError(t, err)
		require.NoError(t, res.FirstFailure)
		assert.True(t, res.Incomplete, "stopped between slices")
		assert.Equal(t, int64(len(head)), f.offset(importSession), "the first slice ends at the denial")
		outcome, _ := f.toolOutcome("call_denied")
		assert.Equal(t, "denied", outcome)

		res = f.scan() // the restart reads on from the committed offset
		require.NoError(t, res.FirstFailure)
		assert.False(t, res.Incomplete)
		assert.Equal(t, int64(len(head)+len(completion)), f.offset(importSession))
		outcome, class := f.toolOutcome("call_denied")
		assert.Equal(t, "denied", outcome)
		assert.Equal(t, "user-rejected", class)
		assert.Equal(t, 998, f.count(`SELECT COUNT(*) FROM agent_log_events WHERE kind = 'api_call'`), "no row stored twice")
		assert.Equal(t, 1, f.count(`SELECT COUNT(*) FROM agent_log_events WHERE kind = 'tool'`))
	})
	t.Run("two scans", func(t *testing.T) {
		f := newImportFixture(t)
		f.session(f.wb, string(ID), importSession)
		head, completion := deniedLog(f.folder)
		f.write(importSession, []byte(head))
		f.scan()
		f.write(importSession, []byte(completion))
		require.NoError(t, f.scan().FirstFailure)
		outcome, class := f.toolOutcome("call_denied")
		assert.Equal(t, "denied", outcome)
		assert.Equal(t, "user-rejected", class)
	})
}

// A log deleted after the scan listed it and before it opened it keeps its
// rows (here: none) and fails nothing; the other log is imported.
func TestCopilotImportLogVanishesBeforeOpen(t *testing.T) {
	f := newImportFixture(t)
	const second = "00000000-0000-4000-8000-000000000c01"
	f.session(f.wb, string(ID), importSession) // listed first (oldest row)
	f.session(f.wb, string(ID), second)
	raw := analyticsFixture(t)
	f.write(importSession, raw)
	f.write(second, raw)
	lookups := 0
	o := f.options()
	o.Env = harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Home: func() string {
		lookups++
		if lookups == 2 { // the second session's lookup: the first is listed and stat'ed already
			require.NoError(t, os.Remove(f.logPath(importSession)))
		}
		return f.home
	}}}}
	res, err := agentlog.Scan(context.Background(), f.d, f.al, f.wb, o)
	require.NoError(t, err)
	require.NoError(t, res.FirstFailure)
	assert.Zero(t, res.FailedFiles)
	assert.Equal(t, int64(-1), f.offset(importSession), "nothing read, nothing stored")
	assert.Equal(t, int64(len(raw)), f.offset(second))
}

// The analytics lookup reads only <session-state>/<sid>/events.jsonl, never
// through a symlink and never the stored path's own (AGENTLOG-04, as codex's
// rollouts).
func TestCopilotSessionLogStrictLocate(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	state := filepath.Join(home, "session-state")
	own := filepath.Join(state, importSession, eventsFile)
	require.NoError(t, os.MkdirAll(filepath.Dir(own), 0o755))
	require.NoError(t, os.WriteFile(own, []byte("x\n"), 0o600))
	env := harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Home: func() string { return home }}}}

	got, ok, err := Module{}.SessionLogFile(env, importSession, "")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, own, got)

	// A stored path outside the roots is refused, even when it is a real log
	// named for the session; the lookup falls back to the root's own.
	outside := filepath.Join(home, "elsewhere", importSession, eventsFile)
	require.NoError(t, os.MkdirAll(filepath.Dir(outside), 0o755))
	require.NoError(t, os.WriteFile(outside, []byte("x\n"), 0o600))
	got, ok, err = Module{}.SessionLogFile(env, importSession, outside)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, own, got, "the outside stored path is not taken")
	require.NoError(t, os.RemoveAll(filepath.Dir(own)))
	_, ok, err = Module{}.SessionLogFile(env, importSession, outside)
	require.NoError(t, err)
	assert.False(t, ok, "an outside path alone is no log of the session")

	// A session folder that is a symlink (to the outside log's folder) is
	// refused, by the stored path and by the root's own.
	require.NoError(t, os.Symlink(filepath.Dir(outside), filepath.Join(state, importSession)))
	_, ok, err = Module{}.SessionLogFile(env, importSession, own)
	require.NoError(t, err)
	assert.False(t, ok, "a symlinked session folder")
	require.NoError(t, os.Remove(filepath.Join(state, importSession)))

	// A symlinked events.jsonl inside a real session folder is refused too.
	require.NoError(t, os.MkdirAll(filepath.Dir(own), 0o755))
	require.NoError(t, os.Symlink(outside, own))
	_, ok, err = Module{}.SessionLogFile(env, importSession, own)
	require.NoError(t, err)
	assert.False(t, ok, "a symlinked log file")

	// A stored path one folder deeper (<root>/<other>/<sid>/events.jsonl) is
	// not followed: only the root's own <sid>/events.jsonl is the log.
	require.NoError(t, os.Remove(own))
	deeper := filepath.Join(state, "other", importSession, eventsFile)
	require.NoError(t, os.MkdirAll(filepath.Dir(deeper), 0o755))
	require.NoError(t, os.WriteFile(deeper, []byte("x\n"), 0o600))
	_, ok, err = Module{}.SessionLogFile(env, importSession, deeper)
	require.NoError(t, err)
	assert.False(t, ok, "a stored path of another depth")
	require.NoError(t, os.WriteFile(own, []byte("x\n"), 0o600))
	got, ok, err = Module{}.SessionLogFile(env, importSession, deeper)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, own, got, "the root's own log, not the deeper one")

	// A stored path that climbs out of the root through ".." is not
	// followed either: the root's own log is the answer, the outside one
	// never.
	climb := filepath.Join(state, importSession, "..", "..", "elsewhere", importSession, eventsFile)
	got, ok, err = Module{}.SessionLogFile(env, importSession, climb)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, own, got)
}

// A session folder that cannot be read fails the session as "locating",
// naming the session and never a path, instead of counting it missing; the
// next scan retries it.
func TestCopilotImportLookupErrorFailsSession(t *testing.T) {
	f := newImportFixture(t)
	f.session(f.wb, string(ID), importSession)
	raw := analyticsFixture(t)
	f.write(importSession, raw)
	state := filepath.Join(f.home, "session-state")
	require.NoError(t, os.Chmod(state, 0o000))
	t.Cleanup(func() { _ = os.Chmod(state, 0o755) })

	res := f.scan()
	require.Error(t, res.FirstFailure)
	assert.Equal(t, 1, res.FailedFiles)
	assert.Zero(t, res.SessionLogsMissing)
	assert.True(t, strings.HasPrefix(res.FirstFailure.Error(), "locating copilot session "+importSession+": "), res.FirstFailure.Error())
	assert.NotContains(t, res.FirstFailure.Error(), f.home)

	require.NoError(t, os.Chmod(state, 0o755))
	require.NoError(t, f.scan().FirstFailure)
	assert.Equal(t, int64(len(raw)), f.offset(importSession), "retried on the next scan")
}

// A tool start whose arguments carry a non-string path or command, or are
// no object at all, still stores the call with its id and name.
func TestCopilotAnalyticsOddArguments(t *testing.T) {
	log := evLine("tool.execution_start", `{"toolCallId":"c1","toolName":"bash","arguments":{"command":["go","test"]}}`, 1) +
		evLine("tool.execution_start", `{"toolCallId":"c2","toolName":"view","arguments":{"path":7}}`, 2) +
		evLine("tool.execution_start", `{"toolCallId":"c3","toolName":"example_tool","arguments":"free text"}`, 3) +
		evLine("tool.execution_start", `{"toolCallId":"c4","toolName":"view","arguments":{"path":"/w/a.go","extra":{"n":[1]}}}`, 4)
	pr, err := Module{}.ParseSessionLog(strings.NewReader(log), 0, agentlog.ParseOptions{SessionUUID: importSession, Folder: "/w"})
	require.NoError(t, err)
	assert.Empty(t, pr.Unknown)
	require.Len(t, pr.Events, 4)
	type call struct{ Key, Name, Target string }
	var got []call
	for _, e := range pr.Events {
		got = append(got, call{e.Key, e.Name, e.Target})
	}
	prefix := "tool:" + string(ID) + ":" + importSession + ":"
	assert.Equal(t, []call{{prefix + "c1", "Bash", ""}, {prefix + "c2", "Read", ""}, {prefix + "c3", "example_tool", ""},
		{prefix + "c4", "Read", "a.go"}}, got)
}

// A relative file-tool path resolves against the session's working
// directory, a subfolder of the workbench here, also on a scan that starts
// past session.start; a path that climbs out of the folder is "<outside>".
func TestCopilotImportRelativePathsUseSessionCWD(t *testing.T) {
	f := newImportFixture(t)
	f.session(f.wb, string(ID), importSession)
	sub := filepath.Join(f.folder, "sub")
	f.write(importSession, []byte(startLine(sub)+
		evLine("tool.execution_start", `{"toolCallId":"c1","toolName":"view","arguments":{"path":"a.go"}}`, 1)))
	f.scan()
	f.write(importSession, []byte(
		evLine("tool.execution_start", `{"toolCallId":"c2","toolName":"edit","arguments":{"path":"pkg/b.go"}}`, 2)+
			evLine("tool.execution_start", `{"toolCallId":"c3","toolName":"view","arguments":{"path":"../../x.go"}}`, 3)))
	res := f.scan()
	require.NoError(t, res.FirstFailure)
	require.Equal(t, 1, res.FilesScanned, "the second scan resumes past session.start")
	targets := map[string]string{}
	rows, err := f.al.Query(`SELECT key, target FROM agent_log_events WHERE kind = 'tool'`)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var k, target string
		require.NoError(t, rows.Scan(&k, &target))
		targets[k[strings.LastIndex(k, ":")+1:]] = target
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, map[string]string{"c1": "sub/a.go", "c2": "sub/pkg/b.go", "c3": "<outside>"}, targets)
}

// toolTargets are the stored tool rows' targets by call id.
func (f *importFixture) toolTargets() map[string]string {
	f.t.Helper()
	targets := map[string]string{}
	rows, err := f.al.Query(`SELECT key, target FROM agent_log_events WHERE kind = 'tool'`)
	require.NoError(f.t, err)
	defer rows.Close()
	for rows.Next() {
		var k, target string
		require.NoError(f.t, rows.Scan(&k, &target))
		targets[k[strings.LastIndex(k, ":")+1:]] = target
	}
	require.NoError(f.t, rows.Err())
	return targets
}

// Only the log's first session.start sets the session's cwd: a later start
// (a resume in another folder) changes neither the read's cwd nor the
// stored home_cwd, whether it lands in the same read, a later slice or a
// later scan, so a slice resumed from the stored row resolves paths as one
// read does.
func TestCopilotImportFirstStartCWDWins(t *testing.T) {
	head := func(f *importFixture) string {
		return startLine(filepath.Join(f.folder, "one")) +
			evLine("tool.execution_start", `{"toolCallId":"c1","toolName":"view","arguments":{"path":"a.go"}}`, 1)
	}
	tail := func(f *importFixture) string {
		return evLine("session.start", fmt.Sprintf(`{"sessionId":%q,"context":{"cwd":%q,"branch":"other"}}`,
			importSession, filepath.Join(f.folder, "two")), 2) +
			evLine("tool.execution_start", `{"toolCallId":"c2","toolName":"view","arguments":{"path":"b.go"}}`, 3)
	}
	check := func(t *testing.T, f *importFixture) {
		t.Helper()
		assert.Equal(t, map[string]string{"c1": "one/a.go", "c2": "one/b.go"}, f.toolTargets())
		var cwd, branch string
		require.NoError(t, f.al.QueryRow(`SELECT home_cwd, git_branch FROM agent_log_sessions WHERE session_uuid = ?`,
			importSession).Scan(&cwd, &branch))
		assert.Equal(t, filepath.Join(f.folder, "one"), cwd)
		assert.Equal(t, "main", branch)
	}
	t.Run("one read", func(t *testing.T) {
		f := newImportFixture(t)
		f.session(f.wb, string(ID), importSession)
		f.write(importSession, []byte(head(f)+tail(f)))
		require.NoError(t, f.scan().FirstFailure)
		check(t, f)
	})
	t.Run("two scans", func(t *testing.T) {
		f := newImportFixture(t)
		f.session(f.wb, string(ID), importSession)
		f.write(importSession, []byte(head(f)))
		require.NoError(t, f.scan().FirstFailure)
		f.write(importSession, []byte(tail(f)))
		require.NoError(t, f.scan().FirstFailure)
		check(t, f)
	})
}

// A Copilot home behind a symlink is keyed under one spelling: the log
// found through the link and through the resolved home is one file row,
// read once; a second scan in the other spelling, with the terminal row's
// stored path in the first, reads nothing again.
func TestCopilotImportOneCanonicalPath(t *testing.T) {
	f := newImportFixture(t)
	f.session(f.wb, string(ID), importSession)
	raw := analyticsFixture(t)
	f.write(importSession, raw)
	link := filepath.Join(t.TempDir(), "copilot-home")
	require.NoError(t, os.Symlink(f.home, link))
	linkLog := filepath.Join(link, "session-state", importSession, eventsFile)
	_, err := f.d.Exec(`UPDATE terminal_sessions SET agent_transcript_path = ? WHERE agent_session_id = ?`, linkLog, importSession)
	require.NoError(t, err)

	resolved := f.home
	f.home = link // the scan's Copilot home is the link
	first := f.scan()
	require.NoError(t, first.FirstFailure)
	f.home = resolved
	assert.Equal(t, int64(len(raw)), f.offset(importSession), "keyed under the resolved spelling")
	rows := f.count(`SELECT COUNT(*) FROM agent_log_events`)

	second := f.scan()
	require.NoError(t, second.FirstFailure)
	assert.Zero(t, second.EventsWritten)
	assert.Equal(t, 1, second.FilesSkipped)
	assert.Equal(t, 1, f.count(`SELECT COUNT(*) FROM agent_log_files`))
	assert.Equal(t, rows, f.count(`SELECT COUNT(*) FROM agent_log_events`))
}

// The last tool call's run time is its own row's duration and adds no
// session time: the session's wall time ends at the last event, and a tool
// result is no event. Codex has the same model (its function_call_output
// only completes the call's row).
func TestCopilotImportFinalToolAddsNoSessionTime(t *testing.T) {
	f := newImportFixture(t)
	f.session(f.wb, string(ID), importSession)
	f.write(importSession, []byte(startLine(f.folder)+
		evLine("user.message", `{"content":"example"}`, 1)+
		evLine("tool.execution_start", `{"toolCallId":"c1","toolName":"bash","arguments":{"command":"go test"}}`, 2)+
		evLine("tool.execution_complete", `{"toolCallId":"c1","success":true,"result":"ok"}`, 12)))
	require.NoError(t, f.scan().FirstFailure)
	var ms int64
	require.NoError(t, f.al.QueryRow(`SELECT duration_ms FROM agent_log_events WHERE kind = 'tool'`).Scan(&ms))
	assert.Equal(t, int64(10000), ms, "the call's row carries its run time")
	events, err := f.al.AgentReportEvents([]string{importSession})
	require.NoError(t, err)
	split, _ := agentreport.SessionTime(events)
	assert.Equal(t, int64(1000), split.WallMS, "wall time is first to last event: the final call's run is not in it")
}

// session.usage_checkpoint's running total of billed AI units is stored in
// nano-AIU as reported (no USD), the latest one standing across scans; a
// scan with no checkpoint keeps it.
func TestCopilotImportNanoAIU(t *testing.T) {
	f := newImportFixture(t)
	f.session(f.wb, string(ID), importSession)
	nano := func() any {
		var v *int64
		require.NoError(t, f.al.QueryRow(`SELECT reported_nano_aiu FROM agent_log_sessions WHERE session_uuid = ?`, importSession).Scan(&v))
		if v == nil {
			return nil
		}
		return *v
	}
	f.write(importSession, []byte(startLine(f.folder)+usageLine(1)))
	f.scan()
	assert.Nil(t, nano(), "no checkpoint yet")
	f.write(importSession, []byte(evLine("session.usage_checkpoint", `{"totalNanoAiu":700,"totalPremiumRequests":1}`, 2)+
		evLine("session.usage_checkpoint", `{"totalNanoAiu":1500,"totalPremiumRequests":2}`, 3)))
	f.scan()
	assert.Equal(t, int64(1500), nano(), "the latest running total, not a sum")
	f.write(importSession, []byte(usageLine(4)))
	f.scan()
	assert.Equal(t, int64(1500), nano(), "a read without a checkpoint keeps it")
	var cost *float64
	require.NoError(t, f.al.QueryRow(`SELECT reported_cost_usd FROM agent_log_sessions WHERE session_uuid = ?`, importSession).Scan(&cost))
	assert.Nil(t, cost, "AI units are never stored as USD")
}

// A slice that ends right before the first session.start (an importable
// line precedes it) leaves the start to the next slice, which still takes
// its cwd and branch: read in slices of one row, carrying the cwd as the
// scan does, the log yields the whole read's rows and session.
func TestCopilotParseSliceBeforeFirstStart(t *testing.T) {
	folder := "/w"
	log := []byte(usageLine(1) + startLine("/w/sub") +
		evLine("tool.execution_start", `{"toolCallId":"c1","toolName":"view","arguments":{"path":"a.go"}}`, 2))
	opts := func(maxRows int, cwd string) agentlog.ParseOptions {
		return agentlog.ParseOptions{Path: "events.jsonl", Folder: folder, SessionUUID: importSession, MaxRows: maxRows, SessionCWD: cwd}
	}
	whole, err := Module{}.ParseSessionLog(bytes.NewReader(log), 0, opts(0, ""))
	require.NoError(t, err)

	var events []agentlogdb.AgentLogEvent
	var start int64
	var cwd, homeCWD, branch string
	for n := 0; ; n++ {
		require.Less(t, n, 10, "the sliced read ends")
		pr, err := Module{}.ParseSessionLog(bytes.NewReader(log[start:]), start, opts(1, cwd))
		require.NoError(t, err)
		if n == 0 {
			require.True(t, pr.More)
			require.Equal(t, int64(len(usageLine(1))), pr.Consumed, "the first slice ends right before session.start")
		}
		events = append(events, pr.Events...)
		if s := pr.Sessions[importSession]; s != nil && s.HomeCWD != "" {
			homeCWD, branch = s.HomeCWD, s.GitBranch
		}
		start, cwd = start+pr.Consumed, pr.SessionCWD
		if !pr.More {
			break
		}
	}
	assert.Equal(t, int64(len(log)), start)
	assert.Equal(t, whole.Events, events)
	ws := whole.Sessions[importSession]
	assert.Equal(t, "/w/sub", ws.HomeCWD)
	assert.Equal(t, ws.HomeCWD, homeCWD)
	assert.Equal(t, ws.GitBranch, branch)
	var target string
	for _, e := range events {
		if e.Kind == "tool" {
			target = e.Target
		}
	}
	assert.Equal(t, "sub/a.go", target)
}

// The search for the session's home opens no log behind a symlink either: a
// recorded home whose log is one is not taken, and the default home's own log
// is. A recorded home that cannot be read, with no log elsewhere, is an error
// and not a missing log.
func TestCopilotSessionLogRecordedHomeStrict(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	rec, other := filepath.Join(root, "recorded"), filepath.Join(root, "other")
	runtime := filepath.Join(root, "runtime")
	require.NoError(t, os.MkdirAll(runtime, 0o700))
	conf := `{"mcpServers":{"` + devpack.WorkbenchMCPServerName + `":{"env":{"` + recordVar + `":"` + rec + `"}}}}`
	require.NoError(t, os.WriteFile(mcpConfigPath(runtime, importSession), []byte(conf), 0o600))
	require.Equal(t, rec, homeInConfig(mcpConfigPath(runtime, importSession)), "the record is read")
	t.Setenv(homeVar, other)
	logIn := func(home string) string { return filepath.Join(home, "session-state", importSession, eventsFile) }
	for _, home := range []string{rec, other} {
		require.NoError(t, os.MkdirAll(filepath.Dir(logIn(home)), 0o755))
	}
	require.NoError(t, os.WriteFile(logIn(other), []byte("x\n"), 0o600))

	// Linked inside session-state, so only the strict rule refuses it.
	inside := filepath.Join(rec, "session-state", "x", importSession)
	require.NoError(t, os.MkdirAll(inside, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(inside, eventsFile), []byte("x\n"), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(inside, eventsFile), logIn(rec)))
	env := harness.Env{LaunchDir: runtime}
	got, ok, err := Module{}.SessionLogFile(env, importSession, "")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, logIn(other), got)

	require.NoError(t, os.Remove(logIn(other)))
	state := filepath.Join(rec, "session-state")
	require.NoError(t, os.Chmod(state, 0o000))
	t.Cleanup(func() { _ = os.Chmod(state, 0o755) })
	_, ok, err = Module{}.SessionLogFile(env, importSession, "")
	require.Error(t, err)
	assert.False(t, ok)
}
