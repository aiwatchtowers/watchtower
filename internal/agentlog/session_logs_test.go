package agentlog

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/harness"
)

// fakeLogsID is the agent id of the fake SessionLogs module.
const fakeLogsID = "fakelogs"

// fakeLogs is a SessionLogs module for the scan's own paths: lookup gives
// each session's log, and its parser reads one row per line through a
// 64 KiB buffer (so a slice that did not seek to its offset would read the
// wrong bytes). A line "cwd <dir>" sets the session's working directory
// (handed on as ParseResult.SessionCWD; the stored row keeps the first);
// "fail" fails the parse. cwds records ParseOptions.SessionCWD per read.
type fakeLogs struct {
	harness.SessionAgent // declared by the Session caps; never called here
	lookup               func(sid, stored string) (string, bool, error)
	cwds                 *[]string
	env                  *harness.Env // the last Env SessionLogFile was given
}

func (fakeLogs) ID() harness.ID       { return fakeLogsID }
func (fakeLogs) Info() harness.Info   { return harness.Info{} }
func (fakeLogs) Setup() harness.Setup { return nil }
func (fakeLogs) Caps() harness.Caps {
	return harness.Caps{Session: harness.SessionCaps{Analytics: true}}
}
func (fakeLogs) SessionLogParserVersion() int { return 3 }
func (m fakeLogs) SessionLogFile(e harness.Env, sid, stored string) (string, bool, error) {
	if m.env != nil {
		*m.env = e
	}
	return m.lookup(sid, stored)
}

func (m fakeLogs) ParseSessionLog(r io.Reader, start int64, o ParseOptions) (*ParseResult, error) {
	if m.cwds != nil {
		*m.cwds = append(*m.cwds, o.SessionCWD)
	}
	res := &ParseResult{Sessions: map[string]*agentlogdb.AgentLogSession{}, Unknown: map[string]int{}}
	s := &agentlogdb.AgentLogSession{SessionUUID: o.SessionUUID, Agent: fakeLogsID, SourcePath: o.Path,
		StartedAt: "2026-01-01T00:00:00Z", EndedAt: "2026-01-01T00:00:01Z"}
	res.Sessions[o.SessionUUID] = s
	res.SessionCWD = o.SessionCWD
	br := bufio.NewReaderSize(r, 64<<10)
	off := start
	for {
		line, err := br.ReadString('\n')
		if errors.Is(err, io.EOF) {
			break // a final line without '\n' waits
		}
		if err != nil {
			return nil, err
		}
		lineOff := off
		off += int64(len(line))
		res.Consumed += int64(len(line))
		text := strings.TrimSuffix(line, "\n")
		switch {
		case text == "fail":
			return nil, errors.New("synthetic parse failure")
		case strings.HasPrefix(text, "cwd "):
			s.HomeCWD = strings.TrimPrefix(text, "cwd ")
			res.SessionCWD = s.HomeCWD
		default:
			res.Events = append(res.Events, agentlogdb.AgentLogEvent{SessionUUID: o.SessionUUID, Kind: "owner_turn",
				Key: "fake:" + o.SessionUUID + "@" + strconv.FormatInt(lineOff, 10), TS: "2026-01-01T00:00:01Z", SrcPath: o.Path, SrcOffset: lineOff})
		}
		if o.MaxRows > 0 && len(res.Events) >= o.MaxRows {
			res.More = true
			break
		}
	}
	return res, nil
}

// logsFixture is a scan fixture with the fake module registered and its
// logs under dir.
type logsFixture struct {
	*fixture
	logs string
}

func newLogsFixture(t *testing.T, m fakeLogs) *logsFixture {
	t.Helper()
	t.Cleanup(harness.RegisterTemporary(m))
	f := &logsFixture{fixture: newFixture(t), logs: t.TempDir()}
	return f
}

func (f *logsFixture) session(sid string) {
	f.t.Helper()
	_, err := f.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		VALUES (?, ?, 't', ?, ?)`, f.wb, fakeLogsID, f.folder, sid)
	require.NoError(f.t, err)
}

func (f *logsFixture) path(sid string) string { return filepath.Join(f.logs, sid+".log") }

func (f *logsFixture) write(sid, body string) {
	f.t.Helper()
	fh, err := os.OpenFile(f.path(sid), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	require.NoError(f.t, err)
	_, err = fh.WriteString(body)
	require.NoError(f.t, err)
	require.NoError(f.t, fh.Close())
}

func (f *logsFixture) offset(sid string) int64 {
	f.t.Helper()
	file, err := f.al.GetAgentLogFile(f.path(sid))
	require.NoError(f.t, err)
	if file == nil {
		return -1
	}
	return file.ReadOffset
}

func (f *logsFixture) events(sid string) int {
	f.t.Helper()
	var n int
	require.NoError(f.t, f.al.QueryRow(`SELECT COUNT(*) FROM agent_log_events WHERE session_uuid = ?`, sid).Scan(&n))
	return n
}

// smallSlices sets batchRows to n for the test.
func smallSlices(t *testing.T, n int) {
	old := batchRows
	batchRows = n
	t.Cleanup(func() { batchRows = old })
}

// Each slice seeks to its own offset: a parser that buffers past its last
// line still reads every line once across slices, and a slice past the
// log's head gets the stored working directory.
func TestSessionLogs_SlicesSeekAndSeedCWD(t *testing.T) {
	var cwds []string
	var f *logsFixture
	f = newLogsFixture(t, fakeLogs{cwds: &cwds, lookup: func(sid, _ string) (string, bool, error) { return f.path(sid), true, nil }})
	smallSlices(t, 2)
	f.session("s1")
	body := "cwd /w/sub\na\nb\nc\nd\ne\n"
	f.write("s1", body)
	res := f.scan()
	require.NoError(t, res.FirstFailure)
	assert.Equal(t, 5, res.EventsWritten)
	assert.Equal(t, 5, f.events("s1"), "each line once")
	assert.Equal(t, int64(len(body)), f.offset("s1"))
	assert.Equal(t, []string{"", "/w/sub", "/w/sub"}, cwds, "the head read has none; later slices get the stored one")
}

// Within one scan the working directory goes from slice to slice in
// memory (ParseResult.SessionCWD), not from the stored row: a cwd change in
// slice 2 reaches slice 3 although the row keeps the first. A resumed scan
// reads the stored one once, for its first slice.
func TestSessionLogs_CWDCarriedInMemory(t *testing.T) {
	var cwds []string
	var f *logsFixture
	f = newLogsFixture(t, fakeLogs{cwds: &cwds, lookup: func(sid, _ string) (string, bool, error) { return f.path(sid), true, nil }})
	smallSlices(t, 1)
	f.session("s1")
	f.write("s1", "cwd /a\nx\ncwd /b\ny\n")
	require.NoError(t, f.scan().FirstFailure)
	assert.Equal(t, []string{"", "/a", "/b"}, cwds)

	cwds = nil
	f.write("s1", "z\n")
	require.NoError(t, f.scan().FirstFailure)
	require.NotEmpty(t, cwds)
	assert.Equal(t, "/a", cwds[0], "a resumed scan starts from the stored row's")
}

// The stored cwd that a resumed scan reads first cannot be read: the
// session fails as a ledger read, naming it and not the path, with its
// offset unchanged; the next scan reads on from there.
func TestSessionLogs_StoredCWDReadFails(t *testing.T) {
	var f *logsFixture
	f = newLogsFixture(t, fakeLogs{lookup: func(sid, _ string) (string, bool, error) { return f.path(sid), true, nil }})
	f.session("s1")
	f.write("s1", "cwd /a\nx\n")
	require.NoError(t, f.scan().FirstFailure)
	f.write("s1", "y\n")
	_, err := f.al.Exec(`ALTER TABLE agent_log_sessions RENAME COLUMN home_cwd TO home_cwd_away`)
	require.NoError(t, err)

	res := f.scan()
	require.Error(t, res.FirstFailure)
	assert.Equal(t, 1, res.FailedFiles)
	assert.True(t, strings.HasPrefix(res.FirstFailure.Error(), "reading the ledger of "+fakeLogsID+" session s1: "), res.FirstFailure.Error())
	assert.NotContains(t, res.FirstFailure.Error(), f.logs)
	assert.Equal(t, int64(len("cwd /a\nx\n")), f.offset("s1"))

	_, err = f.al.Exec(`ALTER TABLE agent_log_sessions RENAME COLUMN home_cwd_away TO home_cwd`)
	require.NoError(t, err)
	res = f.scan()
	require.NoError(t, res.FirstFailure)
	assert.Equal(t, 1, res.EventsWritten)
	assert.Equal(t, 2, f.events("s1"))
}

// A budget stop between slices leaves the scan Incomplete at the last
// committed slice; the next scan resumes there and stores no row twice.
func TestSessionLogs_BudgetStopResumes(t *testing.T) {
	var f *logsFixture
	f = newLogsFixture(t, fakeLogs{lookup: func(sid, _ string) (string, bool, error) { return f.path(sid), true, nil }})
	smallSlices(t, 2)
	f.session("s1")
	f.write("s1", "a\nb\nc\nd\ne\n")
	t0, readings := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), 0
	now := func() time.Time { // the budget set, the check before the log, then past it
		readings++
		if readings > 2 {
			return t0.Add(time.Hour)
		}
		return t0
	}
	res, err := Scan(context.Background(), f.d, f.al, f.wb, Options{ClaudeDir: f.claude, CodexHome: f.codex, Budget: time.Second, Now: now})
	require.NoError(t, err)
	assert.True(t, res.Incomplete)
	assert.Equal(t, int64(len("a\nb\n")), f.offset("s1"))
	assert.Equal(t, 2, f.events("s1"))

	res = f.scan()
	require.NoError(t, res.FirstFailure)
	assert.False(t, res.Incomplete)
	assert.Equal(t, 3, res.EventsWritten, "only the rest")
	assert.Equal(t, 5, f.events("s1"))
}

// A parse failure fails the session (naming it, never the path), keeps its
// committed slices, and other logs are still read.
func TestSessionLogs_ParseErrorFailsSession(t *testing.T) {
	var f *logsFixture
	f = newLogsFixture(t, fakeLogs{lookup: func(sid, _ string) (string, bool, error) { return f.path(sid), true, nil }})
	smallSlices(t, 2)
	f.session("s1")
	f.session("s2")
	f.write("s1", "a\nb\nfail\nc\n")
	f.write("s2", "a\n")
	res := f.scan()
	require.Error(t, res.FirstFailure)
	assert.Equal(t, 1, res.FailedFiles)
	assert.Equal(t, "reading "+fakeLogsID+" session s1: synthetic parse failure", res.FirstFailure.Error())
	assert.Equal(t, int64(len("a\nb\n")), f.offset("s1"), "the slice before the failure stays")
	assert.Equal(t, int64(len("a\n")), f.offset("s2"))
}

// The listing's branches: a lookup error and a stat error fail the session
// (naming it, never the path); a log that is no regular file fails it as
// such; a log not found, or found and gone by its stat, counts missing. The
// readable log beside it is imported either way.
func TestSessionLogs_ListingFailures(t *testing.T) {
	for _, tc := range []struct {
		sid, failure string // failure "" = counted missing
	}{
		{"lookup-error", "locating " + fakeLogsID + " session lookup-error: lstat: permission denied"},
		{"dir", "listing " + fakeLogsID + " session dir: not a regular file"},
		{"stat-error", "listing " + fakeLogsID + " session stat-error: lstat: not a directory"},
		{"not-found", ""},
		{"gone", ""},
	} {
		t.Run(tc.sid, func(t *testing.T) {
			var f *logsFixture
			f = newLogsFixture(t, fakeLogs{lookup: func(sid, _ string) (string, bool, error) {
				switch sid {
				case "lookup-error":
					return "", false, &os.PathError{Op: "lstat", Path: f.logs, Err: os.ErrPermission}
				case "not-found":
					return "", false, nil
				case "gone":
					return filepath.Join(f.logs, "gone.log"), true, nil
				case "dir":
					return f.logs, true, nil
				case "stat-error":
					return filepath.Join(f.path("ok"), "under-a-file.log"), true, nil // ENOTDIR
				}
				return f.path(sid), true, nil
			}})
			f.session(tc.sid)
			f.session("ok")
			f.write("ok", "a\n")
			res := f.scan()
			assert.Equal(t, int64(len("a\n")), f.offset("ok"), "the readable log is imported")
			if tc.failure == "" {
				require.NoError(t, res.FirstFailure)
				assert.Equal(t, 1, res.SessionLogsMissing)
				return
			}
			require.Error(t, res.FirstFailure)
			assert.Equal(t, 1, res.FailedFiles)
			assert.Zero(t, res.SessionLogsMissing)
			assert.Equal(t, tc.failure, res.FirstFailure.Error())
			assert.NotContains(t, res.FirstFailure.Error(), f.logs)
		})
	}
}

// A log deleted between the listing and its open keeps its rows and fails
// nothing.
func TestSessionLogs_VanishedBeforeOpen(t *testing.T) {
	var f *logsFixture
	f = newLogsFixture(t, fakeLogs{lookup: func(sid, _ string) (string, bool, error) {
		if sid == "s2" { // s1 is listed and stat'ed already
			require.NoError(t, os.Remove(f.path("s1")))
		}
		return f.path(sid), true, nil
	}})
	f.session("s1")
	f.session("s2")
	f.write("s1", "a\n")
	f.write("s2", "a\n")
	res := f.scan()
	require.NoError(t, res.FirstFailure)
	assert.Zero(t, res.FailedFiles)
	assert.Equal(t, int64(-1), f.offset("s1"))
	assert.Equal(t, int64(len("a\n")), f.offset("s2"))
}

// A module finds what a launch left beside the scanned database.
func TestSessionLogs_LaunchFilesOfTheDatabase(t *testing.T) {
	var e harness.Env
	var f *logsFixture
	f = newLogsFixture(t, fakeLogs{env: &e, lookup: func(sid, _ string) (string, bool, error) { return f.path(sid), true, nil }})
	f.session("s1")
	f.write("s1", "a\n")
	require.NoError(t, f.scan().FirstFailure)
	assert.Equal(t, harness.LaunchFilesDir(filepath.Join(f.dir, "w.db")), e.LaunchDir)
}
