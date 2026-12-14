package copilot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
)

// A turn the owner cancels (Esc, Ctrl-C) fires no agentStop hook (capture
// 1.0.125, row 0.4): it ends with an `abort` line in events.jsonl. The pull
// reader below turns that line into the Interrupt the hooks would have sent,
// so the session host's watch (sessionhost.CodexWatch, through
// sessionagent.Puller) writes it with the hooks' own state path: `waiting`,
// only over `working`, and only when the abort is newer than the row's last
// state change — any later hook wins.

// turnWindowBytes is how much of events.jsonl LastTurn reads at a time,
// from the end backward, until it meets a line that starts or aborts a turn.
const turnWindowBytes = 256 << 10

// LastTurn reads the events.jsonl at path from its end and reports how its
// last turn ended: Aborted, stamped with the abort line's time, when an abort
// follows the last user.message or assistant.turn_start; otherwise neither
// failed nor aborted (a failed turn has its own hook). A line still being
// written is not read. It reads window by window backward until such a line
// or the file's start, so a long closing record after the abort cannot hide
// it; memory stays one window plus one line. A read failure is a
// *sessionfeed.WatchIssueError naming its class.
func LastTurn(path string) (sessionfeed.Turn, error) {
	f, err := os.Open(path)
	if err != nil {
		return sessionfeed.Turn{}, &sessionfeed.WatchIssueError{Issue: watchIssueOf(err), Err: err}
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return sessionfeed.Turn{}, &sessionfeed.WatchIssueError{Issue: watchIssueOf(err), Err: err}
	}
	turn, err := lastTurn(f, st.Size(), turnWindowBytes)
	if err != nil {
		return sessionfeed.Turn{}, &sessionfeed.WatchIssueError{Issue: watchIssueOf(err), Err: err}
	}
	return turn, nil
}

// lastTurn is LastTurn over the first size bytes of r, read window bytes at
// a time from the end.
func lastTurn(r io.ReaderAt, size, window int64) (sessionfeed.Turn, error) {
	var turn sessionfeed.Turn
	// carry is the start of a line whose rest the later window held; it is
	// dropped past MaxLineBytes (the line is then read as no JSON).
	var carry []byte
	trimmed, first := false, true
	for end := size; end > 0; {
		start := max(0, end-window)
		data := make([]byte, end-start, end-start+int64(len(carry)))
		if n, err := r.ReadAt(data, start); n < len(data) {
			return sessionfeed.Turn{}, fmt.Errorf("reading copilot events: %w", err)
		}
		data = append(data, carry...)
		carry = nil
		end = start
		if !trimmed {
			// Only newline-terminated lines are written whole.
			i := bytes.LastIndexByte(data, '\n')
			if i < 0 {
				continue
			}
			data, trimmed = data[:i], true
		}
		lines := bytes.Split(data, []byte{'\n'})
		if start > 0 {
			if len(lines[0]) <= sessionfeed.MaxLineBytes {
				carry = bytes.Clone(lines[0])
			}
			lines = lines[1:]
		}
		for j := len(lines) - 1; j >= 0; j-- {
			if first {
				first = false
				turn.TailUndecodable = !json.Valid(lines[j])
			}
			var l eventLine
			if json.Unmarshal(lines[j], &l) != nil {
				continue
			}
			switch l.Type {
			case "user.message", "assistant.turn_start":
				return turn, nil
			case "abort":
				turn.Aborted, turn.At = true, stampOf(l.Timestamp)
				return turn, nil
			}
		}
	}
	return turn, nil
}

// watchIssueOf classes a read failure of events.jsonl (never compressed).
func watchIssueOf(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return db.WatchIssueMissing
	case errors.Is(err, fs.ErrPermission):
		return db.WatchIssuePermission
	}
	return db.WatchIssueUnreadable
}

// puller is Copilot's sessionagent.Puller: the session agent's Watch
// (Task C2) returns it.
type puller struct{}

var _ sessionagent.Puller = puller{}

// NewPuller is Copilot's pull reader of turn ends (sessionagent.Puller).
func NewPuller() sessionagent.Puller { return puller{} }

func (puller) Locate(home, sessionID, storedPath string) (string, bool) {
	return LocateEvents(home, sessionID, storedPath)
}

func (puller) LastTurn(path string) (sessionfeed.Turn, error) { return LastTurn(path) }

// Event is an aborted turn's Interrupt; every other turn end comes through
// the hooks.
func (puller) Event(sessionID string, turn sessionfeed.Turn) (sessionagent.Event, bool) {
	if !turn.Aborted {
		return sessionagent.Event{}, false
	}
	return sessionagent.Event{Event: "Interrupt", SessionID: sessionID}, true
}

// HomeOf is the launch's Copilot home: COPILOT_HOME from its environment
// when absolute, else ~/.copilot ("" when the user home is unknown).
func (puller) HomeOf(env []string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], "COPILOT_HOME="); ok {
			if filepath.IsAbs(v) {
				return v
			}
			break
		}
	}
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		return ""
	}
	return filepath.Join(h, ".copilot")
}

// ApprovalFailure: the pull reads no failed turns (only aborts), so it never
// corroborates a failed approval turn.
func (puller) ApprovalFailure(_, _, _, _ string) (sessionfeed.Turn, bool) {
	return sessionfeed.Turn{}, false
}
