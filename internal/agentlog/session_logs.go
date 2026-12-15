package agentlog

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"

	"watchtower/internal/agentfiles"
	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// SessionLogs is the analytics dialect of a session agent whose module
// carries its own importer (spec 2026-12-13-copilot-harness-design,
// "Decision B"): the importer reads the log of each of the workbench's
// terminal sessions of that agent, one session's own file at a time, never a
// walk of the agent's home. A module implements it next to its feed reader;
// like CodexRollouts it is found through the harness registry, because the
// module imports this package. The rows' agent column is the module's id.
// Claude Code and Codex keep their own paths (the transcript walk and the
// rollout dialect) and do not implement it.
type SessionLogs interface {
	// SessionLogFile is session sessionID's own log, resolved: storedPath is
	// the path the terminal session row recorded ("" = none), e the
	// environment that names the agent's home. ok is false when it does not
	// exist; it never names another session's file.
	SessionLogFile(e harness.Env, sessionID, storedPath string) (path string, ok bool)
	// ParseSessionLog reads the complete lines of a log from r (positioned at
	// startOffset) into rows, as ParseClaude does for a Claude transcript:
	// ParseOptions.SessionUUID is the session, MaxRows bounds the slice and
	// Consumed stops after the last complete line. The keys of its rows are
	// stable across re-reads, so a slice read twice upserts the same rows.
	ParseSessionLog(r io.Reader, startOffset int64, o ParseOptions) (*ParseResult, error)
	// SessionLogParserVersion is stamped on the log's agent_log_files row; a
	// change rereads every log of the agent from 0. Kept at 3 or above, the
	// first version whose sessions the report reads as measured.
	SessionLogParserVersion() int
}

// sessionLogsOf is the registered module of agent when it implements
// SessionLogs (whether the scan reads its sessions is its caps' Analytics,
// sessionLogModules).
func sessionLogsOf(agent string) (SessionLogs, bool) {
	if agent == "" {
		return nil, false
	}
	h, err := harness.Lookup(harness.ID(agent))
	if err != nil {
		return nil, false
	}
	return harness.As[SessionLogs](h)
}

// sessionLogModules are the registered modules the scan reads sessions of
// through SessionLogs: those that implement it and declare analytics.
func sessionLogModules() []harness.Harness {
	var out []harness.Harness
	for _, h := range harness.All() {
		if _, ok := harness.As[SessionLogs](h); ok && h.Caps().Session.Analytics {
			out = append(out, h)
		}
	}
	return out
}

// sessionLog is one listed log of a SessionLogs agent and the dialect that
// reads it.
type sessionLog struct {
	tf TranscriptFile
	d  SessionLogs
}

// workbenchSessionLogs lists the logs of the workbench's terminal sessions
// of every SessionLogs agent, each found by its module's SessionLogFile
// under AGENTLOG-04 (a session of another workbench, or a log with no row,
// is never listed, so never opened). A row whose log is not found counts in
// SessionLogsMissing; a vanished log keeps its rows (AGENTLOG-03). Any other
// stat failure is a failed file (a sessionLogFailure: the session, not the
// path), retried next scan.
func workbenchSessionLogs(main *db.DB, id int64, o Options, res *Result) ([]sessionLog, error) {
	var out []sessionLog
	for _, h := range sessionLogModules() {
		d, _ := harness.As[SessionLogs](h)
		agent := string(h.ID())
		rows, err := main.WorkbenchAgentSessions(id, agent)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			path, ok := d.SessionLogFile(o.Env, row.SessionID, row.TranscriptPath)
			if !ok {
				res.SessionLogsMissing++
				continue
			}
			f, ok := agentfiles.StatTranscript(path)
			if !ok {
				_, serr := os.Lstat(path)
				switch {
				case errors.Is(serr, fs.ErrNotExist):
					res.SessionLogsMissing++
				case serr == nil:
					res.fail(&sessionLogFailure{agent: agent, op: "listing", session: row.SessionID, err: errNotRegular})
				default:
					res.fail(&sessionLogFailure{agent: agent, op: "listing", session: row.SessionID, err: serr})
				}
				continue
			}
			f.SessionUUID, f.Agent = row.SessionID, agent
			out = append(out, sessionLog{tf: f, d: d})
		}
	}
	return out, nil
}

// scanSessionLogs reads every listed log until the deadline or ctx ends
// (then res.Incomplete) and adds its session to sessions. The workbench owns
// each one through its terminal session row, so no cwd is asked.
func scanSessionLogs(st store, logs []sessionLog, wb *db.Workbench, stop func() bool, res *Result, sessions map[string]bool) {
	for _, l := range logs {
		if res.Incomplete || stop() {
			res.Incomplete = true
			return
		}
		sessions[l.tf.SessionUUID] = true
		if err := scanSessionLog(st, l, wb, stop, res); err != nil {
			res.fail(err)
		}
	}
}

// scanSessionLog reads one log from its stored offset in slices of
// batchRows, as scanFile does a Claude transcript: each slice's rows and its
// offset commit in one transaction with the offset compare-and-set, so a
// failure part-way (the host closed, a store error) leaves the last
// committed slice and the next scan resumes there, and a second scan racing
// this one stops at the first slice it loses.
func scanSessionLog(st store, l sessionLog, wb *db.Workbench, stop func() bool, res *Result) error {
	tf := l.tf
	fail := func(op string, err error) error {
		return &sessionLogFailure{agent: tf.Agent, op: op, session: tf.SessionUUID, err: err}
	}
	stored, err := st.al.GetAgentLogFile(tf.Path)
	if err != nil {
		return fail("reading the ledger of", err)
	}
	start, expect, unchanged := resumePoint(stored, tf)
	if unchanged {
		res.FilesSkipped++
		return nil
	}
	fh, err := os.Open(tf.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // vanished between listing and open: its rows stay
	}
	if err != nil {
		return fail("opening", err)
	}
	defer fh.Close()
	if _, err := fh.Seek(start, io.SeekStart); err != nil {
		return fail("opening", err)
	}
	o := ParseOptions{Path: tf.Path, Folder: wb.FolderPath, SessionUUID: tf.SessionUUID, MaxRows: batchRows}
	br := bufio.NewReaderSize(fh, 64<<10) // one reader across slices: a slice ends at a line, the next goes on from it
	for first := true; ; first = false {
		pr, err := l.d.ParseSessionLog(br, start, o)
		if err != nil {
			return fail("reading", err)
		}
		next, applied, err := storeSlice(st, tf, wb, pr, start, expect)
		if err != nil {
			return fail("storing", err)
		}
		if first {
			res.FilesScanned++
		}
		res.addSlice(pr, applied)
		if !applied || !pr.More {
			return nil // done, or another scan moved the offset and reads the rest
		}
		start, expect = next, next
		if stop() {
			res.Incomplete = true
			return nil
		}
	}
}

// sessionLogFailure is a SessionLogs log's failure as Result.FirstFailure
// carries it to watchtower.log and `agents scan` (FILES-01): the step, the
// agent, the session id and the error class, never the log's path. Unwrap
// keeps errors.Is.
type sessionLogFailure struct {
	agent, op, session string
	err                error
}

func (e *sessionLogFailure) Error() string {
	return e.op + " " + e.agent + " session " + e.session + ": " + failureClass(e.err)
}

func (e *sessionLogFailure) Unwrap() error { return e.err }
