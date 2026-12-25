package copilot

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// The analytics importer (Task C5): agentlog.Scan reads the workbench's
// copilot sessions through this module's SessionLogs.

const importSession = "00000000-0000-4000-8000-000000000100"

type importFixture struct {
	t      *testing.T
	dir    string
	home   string // the Copilot home
	d      *db.DB
	al     *agentlogdb.DB
	folder string
	wb     int64
}

func newImportFixture(t *testing.T) *importFixture {
	t.Helper()
	dir := t.TempDir()
	d, err := db.Open(filepath.Join(dir, "w.db"))
	require.NoError(t, err)
	t.Cleanup(func() { d.Close() })
	al, err := agentlogdb.Open(filepath.Join(dir, "agentlog.db"))
	require.NoError(t, err)
	t.Cleanup(func() { al.Close() })
	_, err = agentlogdb.MoveFromMain(context.Background(), d, al, filepath.Join(dir, "agentlog.db.move.lock"))
	require.NoError(t, err)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	wb, err := d.CreateWorkbench("app", folder)
	require.NoError(t, err)
	require.NoError(t, d.SetWorkbenchAgentAnalytics(wb, true))
	home, err := filepath.EvalSymlinks(t.TempDir()) // the stored path is the resolved one
	require.NoError(t, err)
	return &importFixture{t: t, dir: dir, home: home, d: d, al: al, folder: folder, wb: wb}
}

// session adds a terminal session row of kind on workbench wb for sid.
func (f *importFixture) session(wb int64, kind, sid string) {
	f.t.Helper()
	_, err := f.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		VALUES (?, ?, 't', ?, ?)`, wb, kind, f.folder, sid)
	require.NoError(f.t, err)
}

// logPath is sid's events.jsonl under the fixture's Copilot home.
func (f *importFixture) logPath(sid string) string {
	return filepath.Join(f.home, "session-state", sid, eventsFile)
}

// write appends body to sid's events.jsonl.
func (f *importFixture) write(sid string, body []byte) {
	f.t.Helper()
	p := f.logPath(sid)
	require.NoError(f.t, os.MkdirAll(filepath.Dir(p), 0o755))
	fh, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	require.NoError(f.t, err)
	_, err = fh.Write(body)
	require.NoError(f.t, err)
	require.NoError(f.t, fh.Close())
}

func (f *importFixture) options() agentlog.Options {
	return agentlog.Options{ClaudeDir: filepath.Join(f.dir, "claude"), CodexHome: filepath.Join(f.dir, "codex"),
		Env: harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Home: func() string { return f.home }}}}}
}

func (f *importFixture) scanWith(al *agentlogdb.DB) *agentlog.Result {
	f.t.Helper()
	res, err := agentlog.Scan(context.Background(), f.d, al, f.wb, f.options())
	require.NoError(f.t, err)
	return res
}

func (f *importFixture) scan() *agentlog.Result { return f.scanWith(f.al) }

// importRow is a stored event as the goldens pin it.
type importRow struct {
	Key, Kind, Name, Target, Trigger, Outcome, ErrorClass string
	In, Out, CacheRead, CacheWrite, Thinking              int64
	CostEstimated                                         bool
}

func (f *importFixture) rows() []importRow {
	f.t.Helper()
	rs, err := f.al.Query(`SELECT key, kind, name, target, trigger, outcome, error_class, input_tokens, output_tokens,
		cache_read_tokens, cache_write_5m_tokens, thinking_tokens, cost_estimated FROM agent_log_events ORDER BY src_offset, key`)
	require.NoError(f.t, err)
	defer rs.Close()
	var out []importRow
	for rs.Next() {
		var r importRow
		require.NoError(f.t, rs.Scan(&r.Key, &r.Kind, &r.Name, &r.Target, &r.Trigger, &r.Outcome, &r.ErrorClass, &r.In, &r.Out,
			&r.CacheRead, &r.CacheWrite, &r.Thinking, &r.CostEstimated))
		out = append(out, r)
	}
	require.NoError(f.t, rs.Err())
	return out
}

// offset is the stored read offset of sid's log, -1 when it has no file row.
func (f *importFixture) offset(sid string) int64 {
	f.t.Helper()
	file, err := f.al.GetAgentLogFile(f.logPath(sid))
	require.NoError(f.t, err)
	if file == nil {
		return -1
	}
	return file.ReadOffset
}

func (f *importFixture) count(query string, args ...any) int {
	f.t.Helper()
	var n int
	require.NoError(f.t, f.al.QueryRow(query, args...).Scan(&n))
	return n
}

func analyticsFixture(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "conformance", "analytics", "events.jsonl"))
	require.NoError(t, err)
	return raw
}

func TestCopilotImportGolden(t *testing.T) {
	f := newImportFixture(t)
	f.session(f.wb, string(ID), importSession)
	raw := analyticsFixture(t)
	f.write(importSession, raw)

	res := f.scan()
	require.NoError(t, res.FirstFailure)
	assert.Equal(t, 1, res.Sessions)
	assert.Equal(t, 1, res.FilesScanned)
	assert.Equal(t, map[string]int{"x-conformance-unknown": 1}, res.UnknownRecords)

	var s struct {
		Agent, Model, StartedAt, EndedAt, HomeCWD, Branch string
		Project, Terminal                                 bool
	}
	require.NoError(t, f.al.QueryRow(`SELECT agent, model, started_at, ended_at, home_cwd, git_branch,
		project_id = ?, terminal_session_id IS NOT NULL FROM agent_log_sessions WHERE session_uuid = ?`, f.wb, importSession).
		Scan(&s.Agent, &s.Model, &s.StartedAt, &s.EndedAt, &s.HomeCWD, &s.Branch, &s.Project, &s.Terminal))
	file, err := f.al.GetAgentLogFile(f.logPath(importSession))
	require.NoError(t, err)
	require.NotNil(t, file)
	assert.Equal(t, int64(len(raw)), file.ReadOffset)
	assert.Equal(t, string(ID), file.Agent)
	assert.Equal(t, analyticsParserVersion, file.ParserVersion)
	checkGolden(t, "analytics_import.json", struct {
		Session any
		Rows    []importRow
	}{s, f.rows()})

	// Nothing changed: the next scan skips the file and writes nothing.
	again := f.scan()
	assert.Equal(t, 1, again.FilesSkipped)
	assert.Zero(t, again.EventsWritten)
}

// A failure after some rows of a slice and before its commit (the host
// closed, a store error) leaves neither the rows nor the offset; the next
// scan (the restart) reads from the committed offset, and each line ends up
// imported once. A line Copilot is still writing waits, whole, for the scan
// after it.
func TestCopilotImportIdempotent(t *testing.T) {
	f := newImportFixture(t)
	f.session(f.wb, string(ID), importSession)
	raw := analyticsFixture(t)
	lines := bytes.SplitAfter(raw, []byte("\n"))
	head := bytes.Join(lines[:5], nil)
	f.write(importSession, head)
	f.scan()
	before := f.rows()
	require.NotEmpty(t, before)
	require.Equal(t, int64(len(head)), f.offset(importSession))

	f.write(importSession, raw[len(head):])
	_, err := f.al.Exec(`CREATE TRIGGER test_fail BEFORE INSERT ON agent_log_events WHEN NEW.key LIKE '%call_view%'
		BEGIN SELECT RAISE(ABORT, 'synthetic failure'); END`)
	require.NoError(t, err)
	res := f.scan()
	require.Error(t, res.FirstFailure)
	assert.Equal(t, 1, res.FailedFiles)
	assert.Contains(t, res.FirstFailure.Error(), importSession, "the failure names the session")
	assert.NotContains(t, res.FirstFailure.Error(), f.home, "never the log's path")
	assert.Equal(t, before, f.rows(), "no row of the failed slice is stored")
	assert.Equal(t, int64(len(head)), f.offset(importSession), "the offset is unchanged")

	_, err = f.al.Exec(`DROP TRIGGER test_fail`)
	require.NoError(t, err)
	// The restart: Copilot is mid-way through one more line.
	extra := []byte(`{"type":"user.message","data":{"content":"example late"},"id":"00000000-0000-4000-8000-000000000999","timestamp":"2026-01-01T00:01:00.000Z"}` + "\n")
	f.write(importSession, extra[:20])
	res = f.scan()
	require.NoError(t, res.FirstFailure)
	assert.Equal(t, int64(len(raw)), f.offset(importSession), "the half line is not consumed")

	whole := newImportFixture(t)
	whole.session(whole.wb, string(ID), importSession)
	whole.write(importSession, raw)
	whole.scan()
	assert.Equal(t, whole.rows(), f.rows(), "the failed and resumed import stores what one clean import does")

	f.write(importSession, extra[20:])
	f.scan()
	f.scan()
	assert.Equal(t, int64(len(raw)+len(extra)), f.offset(importSession))
	assert.Equal(t, len(whole.rows())+1, len(f.rows()), "the finished line is imported once")
	assert.Equal(t, 1, f.count(`SELECT COUNT(*) FROM agent_log_events WHERE kind = 'owner_turn' AND src_offset = ?`, len(raw)))
}

// Two importers (the daemon's cycle and `agents scan`, each with its own
// agentlog.db handle) racing over one log that an earlier scan already
// started (so both race through the offset compare-and-set of an existing
// file row, not the first insert): the compare-and-set lets one commit each
// slice, the other stops, and no row is stored twice.
func TestCopilotImportConcurrent(t *testing.T) {
	f := newImportFixture(t)
	f.session(f.wb, string(ID), importSession)
	var body bytes.Buffer
	body.Write(bytes.SplitAfter(analyticsFixture(t), []byte("\n"))[0]) // session.start
	const calls = 2500                                                 // more than one slice of agentlog's batchRows
	const primed = 10                                                  // read by the earlier scan
	for i := range calls {
		fmt.Fprintf(&body, `{"type":"session.usage_record","data":{"usage":{"model":"example-model","inputTokens":%d,"outputTokens":1}},"id":"u-%d","timestamp":"2026-01-01T00:00:01.000Z"}`+"\n", i+1, i)
		if i == primed-1 {
			f.write(importSession, body.Bytes())
			body.Reset()
		}
	}
	first := f.scan()
	require.Equal(t, primed, first.EventsWritten)
	f.write(importSession, body.Bytes())
	al2, err := agentlogdb.Open(filepath.Join(f.dir, "agentlog.db"))
	require.NoError(t, err)
	t.Cleanup(func() { al2.Close() })

	var wg sync.WaitGroup
	results := make([]*agentlog.Result, 2)
	errs := make([]error, 2)
	for i, al := range []*agentlogdb.DB{f.al, al2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = agentlog.Scan(context.Background(), f.d, al, f.wb, f.options())
		}()
	}
	wg.Wait()
	for i := range results {
		require.NoError(t, errs[i])
		require.NoError(t, results[i].FirstFailure)
	}
	final := f.scan() // whatever a stopped loser left is read now
	// Each committed slice counts its rows once: a slice whose offset
	// compare-and-set lost wrote nothing, so the two racers and the final
	// scan together wrote each call exactly once.
	assert.Equal(t, calls, first.EventsWritten+results[0].EventsWritten+results[1].EventsWritten+final.EventsWritten,
		"no slice is committed twice")
	assert.Equal(t, calls, f.count(`SELECT COUNT(*) FROM agent_log_events WHERE kind = 'api_call'`))
	assert.Equal(t, calls*(calls+1)/2, f.count(`SELECT SUM(input_tokens) FROM agent_log_events`), "every call once")
	assert.Equal(t, 1, f.count(`SELECT COUNT(*) FROM agent_log_files`))
	assert.Equal(t, int64(len(f.readLog(importSession))), f.offset(importSession))
}

// readLog is sid's events.jsonl as written.
func (f *importFixture) readLog(sid string) []byte {
	f.t.Helper()
	raw, err := os.ReadFile(f.logPath(sid))
	require.NoError(f.t, err)
	return raw
}

// Only the workbench's own copilot sessions are read: a session-state
// folder with no terminal row, a copilot session of another workbench and
// another agent's row naming the same id are never opened or stored.
func TestCopilotImportSkipsForeignSessions(t *testing.T) {
	f := newImportFixture(t)
	other, err := f.d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	require.NoError(t, f.d.SetWorkbenchAgentAnalytics(other, true))
	raw := analyticsFixture(t)
	const (
		noRow      = "00000000-0000-4000-8000-000000000a01"
		otherBench = "00000000-0000-4000-8000-000000000a02"
		otherKind  = "00000000-0000-4000-8000-000000000a03"
		noLog      = "00000000-0000-4000-8000-000000000a04"
	)
	for _, sid := range []string{noRow, otherBench, otherKind} {
		f.write(sid, raw)
	}
	f.session(other, string(ID), otherBench)
	f.session(f.wb, "claude", otherKind)
	f.session(f.wb, string(ID), noLog)
	info, err := os.Stat(f.logPath(noRow))
	require.NoError(t, err)

	res := f.scan()
	require.NoError(t, res.FirstFailure)
	assert.Zero(t, res.Sessions)
	assert.Equal(t, 1, res.SessionLogsMissing, "the workbench's own session without a log")
	assert.Zero(t, f.count(`SELECT COUNT(*) FROM agent_log_events`))
	assert.Zero(t, f.count(`SELECT COUNT(*) FROM agent_log_files`))
	after, err := os.Stat(f.logPath(noRow))
	require.NoError(t, err)
	assert.Equal(t, info.ModTime(), after.ModTime(), "the foreign log is left as it was")
}

// AGENTLOG-05, copilot: a first scan, and one of the grown log, leaves every entry of the
// Copilot home as it was (mode, mtime, bytes), with nothing added or removed.
func TestAgentlog05_CopilotReadOnly(t *testing.T) {
	f := newImportFixture(t)
	f.write(importSession, analyticsFixture(t))
	f.session(f.wb, string(ID), importSession)
	read := 0
	for range 2 {
		before := homeSnapshot(t, f.home)
		require.NoError(t, f.scan().FirstFailure)
		n := f.count(`SELECT COUNT(*) FROM agent_log_events`)
		require.Greater(t, n, read, "the log was read")
		read = n
		assert.Equal(t, before, homeSnapshot(t, f.home))
		f.write(importSession, []byte(evLine("tool.execution_start", `{"toolCallId":"late","toolName":"view","arguments":{}}`, 30)))
	}
}

// homeSnapshot is every entry under root with its mode, mtime and, for a
// regular file, its bytes.
func homeSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		out[p] = fi.Mode().String() + " " + fi.ModTime().String()
		if fi.Mode().IsRegular() {
			body, err := os.ReadFile(p) //nolint:gosec // G122: a read-only scan of the test's own temp home
			if err != nil {
				return err
			}
			out[p] += " " + string(body)
		}
		return nil
	}))
	return out
}

// An unreadable log fails its file, naming the session and never the path;
// the next scan retries it, and other logs are imported meanwhile.
func TestCopilotImportUnreadableLog(t *testing.T) {
	f := newImportFixture(t)
	const second = "00000000-0000-4000-8000-000000000b01"
	f.session(f.wb, string(ID), importSession)
	f.session(f.wb, string(ID), second)
	raw := analyticsFixture(t)
	f.write(importSession, raw)
	f.write(second, raw)
	require.NoError(t, os.Chmod(f.logPath(importSession), 0o000))
	t.Cleanup(func() { _ = os.Chmod(f.logPath(importSession), 0o600) })

	res := f.scan()
	require.Error(t, res.FirstFailure)
	assert.Equal(t, 1, res.FailedFiles)
	assert.True(t, strings.HasPrefix(res.FirstFailure.Error(), "opening copilot session "+importSession+": "), res.FirstFailure.Error())
	assert.NotContains(t, res.FirstFailure.Error(), f.home)
	assert.Equal(t, int64(-1), f.offset(importSession))
	assert.Equal(t, int64(len(raw)), f.offset(second), "the other log is imported")

	require.NoError(t, os.Chmod(f.logPath(importSession), 0o600))
	res = f.scan()
	require.NoError(t, res.FirstFailure)
	assert.Equal(t, int64(len(raw)), f.offset(importSession), "retried on the next scan")
}

// A usage record without token figures stores its call with none, and the
// report says Copilot did not report them.
func TestCopilotImportTokensAbsent(t *testing.T) {
	f := newImportFixture(t)
	f.session(f.wb, string(ID), importSession)
	head := bytes.SplitAfter(analyticsFixture(t), []byte("\n"))[0]
	f.write(importSession, append(append([]byte{}, head...),
		[]byte(`{"type":"session.usage_record","data":{"usage":{"model":"example-model"}},"id":"u-1","timestamp":"2026-01-01T00:00:05.000Z"}`+"\n")...))
	f.scan()
	rows := f.rows()
	require.Len(t, rows, 1)
	assert.Equal(t, importRow{Key: rows[0].Key, Kind: "api_call", Name: "example-model", CostEstimated: true}, rows[0])

	ov, err := agentreport.BuildOverview(f.d, f.al, f.wb, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC), agentreport.English, "")
	require.NoError(t, err)
	require.Len(t, ov.Sessions, 1)
	assert.Equal(t, "tokens not reported by Copilot", ov.Sessions[0].TokensNote)
}

// Each usage figure lands in its own column (the fixtures may carry only 0
// and 1, so the distinct values live here).
func TestCopilotAnalyticsTokenColumns(t *testing.T) {
	line := `{"type":"session.usage_record","data":{"usage":{"model":"example-model","inputTokens":11,"outputTokens":22,"cacheReadTokens":33,"cacheWriteTokens":44,"reasoningTokens":55}},"id":"u-1","timestamp":"2026-01-01T00:00:01.000Z"}` + "\n"
	pr, err := Module{}.ParseSessionLog(strings.NewReader(line), 0, agentlog.ParseOptions{SessionUUID: importSession})
	require.NoError(t, err)
	require.Len(t, pr.Events, 1)
	e := pr.Events[0]
	assert.Equal(t, [6]int64{11, 22, 33, 44, 0, 55},
		[6]int64{e.InputTokens, e.OutputTokens, e.CacheReadTokens, e.CacheWrite5mTokens, e.CacheWrite1hTokens, e.ThinkingTokens})
	assert.True(t, e.CostEstimated)
	assert.Zero(t, e.CostUSD)
}
