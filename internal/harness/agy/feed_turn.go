package agy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
)

// A turn the owner interrupts, or whose tool call the owner declines, sends
// no hook: agy only writes the step's end into the transcript. The session
// host reads it there (sessionhost.CodexWatch, through sessionagent.Puller)
// and records the Interrupt, over `working` only and only when it is newer
// than the row's last state change, so any later hook wins.

const (
	stepModel    = "PLANNER_RESPONSE"
	stepDone     = "DONE"
	stepCanceled = "CANCELED"
	stepError    = "ERROR"
	// ownerDeclined is in the error of a step whose permission prompt the
	// owner refused. Under another wording the row stays working until the
	// next prompt, Stop or exit.
	ownerDeclined = "user denied permission"
	// hookDenied begins the error of a step a PreToolUse hook refused.
	hookDenied = "tool call denied by pre-tool hook"
	// turnWindowBytes is how much of the transcript's end the first read takes.
	turnWindowBytes = 256 << 10
	// fullTranscript is a conversation's transcript with nothing cut. The
	// shorter transcript.jsonl beside it is not used.
	fullTranscript = "transcript_full.jsonl"
)

// lastTurn reports how the transcript's last step ended: Aborted when the
// owner interrupted or declined it, or a tool call beside it: that ends the
// turn too, whatever the results of the other calls say. At is the file's
// modification time, taken before the read: a step carries only the whole
// second it began in. While agy is adding a line the step before it is not the
// last, so nothing is reported. A read failure is a
// *sessionfeed.WatchIssueError.
func lastTurn(path string) (sessionfeed.Turn, error) {
	step, end, state, err := lastStep(path)
	if err != nil {
		return sessionfeed.Turn{}, &sessionfeed.WatchIssueError{Issue: watchIssueOf(err), Err: err}
	}
	switch {
	case state == lineNone:
		return sessionfeed.Turn{}, nil
	case state == lineUnread:
		return sessionfeed.Turn{TailUndecodable: true}, nil
	case step.declined():
		return sessionfeed.Turn{Aborted: true, At: end}, nil
	}
	return sessionfeed.Turn{}, nil
}

// step is what we read of a transcript line.
type step struct {
	Type      string            `json:"type"`
	Status    string            `json:"status"`
	Error     string            `json:"error"`
	Content   string            `json:"content"`
	ToolCalls []json.RawMessage `json:"tool_calls"`
}

// lastStep is the transcript's last step and the file's modification time
// before the read. Of the results of one answer's calls it is the last one
// that the owner declined, if any.
func lastStep(path string) (last step, modified time.Time, state lineState, err error) {
	f, err := os.Open(path)
	if err != nil {
		return step{}, time.Time{}, lineNone, err //nolint:wrapcheck // the callers class it
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return step{}, time.Time{}, lineNone, err //nolint:wrapcheck // as above
	}
	if !st.Mode().IsRegular() {
		return step{}, time.Time{}, lineNone, errors.New("not a regular file")
	}
	line, start, state, err := lastLine(f, st.Size())
	if err == nil && state == lineWhole && json.Unmarshal(line, &last) != nil {
		return step{}, st.ModTime(), lineUnread, nil
	}
	for s := last; err == nil && state == lineWhole && s.Type == stepResult; {
		if s.declined() {
			return s, st.ModTime(), lineWhole, nil
		}
		var before lineState
		line, start, before, err = lastLine(f, start)
		s = step{}
		if before != lineWhole || json.Unmarshal(line, &s) != nil {
			break
		}
	}
	return last, st.ModTime(), state, err
}

// lastMessage is the text of the transcript's last step when that is the
// model's closing message, "" for any other step and for no transcript.
func lastMessage(path string) (string, error) {
	last, _, state, err := lastStep(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if state != lineWhole || last.Type != stepModel || last.Status != stepDone || len(last.ToolCalls) > 0 {
		return "", nil
	}
	return last.Content, nil
}

// lineState says what lastLine found.
type lineState int

const (
	lineWhole lineState = iota
	// lineNone: no line, or one agy is still writing.
	lineNone
	// lineUnread: longer than sessionfeed.MaxLineBytes, or no JSON object.
	lineUnread
)

// lastLine is the last line of f's first size bytes, and where it starts. The
// window it reads doubles until the line's start is in it.
func lastLine(f *os.File, size int64) ([]byte, int64, lineState, error) {
	for window := int64(turnWindowBytes); ; window *= 2 {
		start := max(0, size-window)
		buf := make([]byte, size-start)
		if n, err := f.ReadAt(buf, start); n < len(buf) {
			return nil, 0, lineNone, err //nolint:wrapcheck // the caller classes it
		}
		body, ended := bytes.CutSuffix(buf, []byte("\n"))
		if !ended {
			return nil, 0, lineNone, nil
		}
		i := bytes.LastIndexByte(body, '\n')
		line := body[i+1:]
		switch {
		case len(line) >= sessionfeed.MaxLineBytes:
			return nil, 0, lineUnread, nil
		case i >= 0 || start == 0:
			return line, start + int64(i+1), lineWhole, nil
		}
	}
}

// watchIssueOf classes a read failure of the transcript.
func watchIssueOf(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return db.WatchIssueMissing
	case errors.Is(err, fs.ErrPermission):
		return db.WatchIssuePermission
	}
	return db.WatchIssueUnreadable
}

// puller is agy's sessionagent.Puller.
type puller struct{}

// NewPuller is agy's pull reader of turn ends.
func NewPuller() sessionagent.Puller { return puller{} }

// Locate is the stored path when it is an absolute path of a regular file with
// the conversation's id as one of its folders (or its name), else the place agy
// keeps the conversation's full transcript under home.
func (puller) Locate(home, sessionID, storedPath string) (string, bool) {
	if sessionID == "" || sessionID == "." || sessionID == ".." || strings.ContainsRune(sessionID, filepath.Separator) {
		return "", false
	}
	if filepath.IsAbs(storedPath) && slices.Contains(strings.Split(filepath.Clean(storedPath), string(filepath.Separator)), sessionID) &&
		isFile(storedPath) {
		return storedPath, true
	}
	if home == "" {
		return "", false
	}
	path := filepath.Join(logsIn(filepath.Join(home, "brain"), sessionID), fullTranscript)
	return path, isFile(path)
}

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func (puller) LastTurn(path string) (sessionfeed.Turn, error) { return lastTurn(path) }

// Event is the Interrupt of an aborted turn; every other end has a hook.
func (puller) Event(sessionID string, turn sessionfeed.Turn) (sessionagent.Event, bool) {
	if !turn.Aborted {
		return sessionagent.Event{}, false
	}
	return sessionagent.Event{Event: "Interrupt", SessionID: sessionID}, true
}

// HomeOf is agy's data folder of a launch environment ("" when the user home
// is unknown).
func (puller) HomeOf(env []string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], "HOME="); ok && filepath.IsAbs(v) {
			return userData(v)
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return userData(home)
}

// ApprovalFailure: agy has no approval state, so nothing asks.
func (puller) ApprovalFailure(_, _, _, _ string) (sessionfeed.Turn, bool) {
	return sessionfeed.Turn{}, false
}
