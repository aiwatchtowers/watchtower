package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/rollout"
	"watchtower/internal/sessionfeed"
)

// codexTurnTailBytes is how much of a rollout's end LastTurn reads: a
// failed turn ends the file with its task_complete, so the tail holds it; a
// turn whose last lifecycle event is further back is still running, which
// reads as not failed.
const codexTurnTailBytes = 256 << 10

// LastTurn reads the end of the Codex rollout at path and reports how
// its last turn (the last task_started, task_complete or turn_aborted event)
// ended, plain or zstd-compressed. A running or finished rollout is neither
// failed nor aborted. A read failure (a corrupt frame included) is a
// *sessionfeed.WatchIssueError naming its class.
func LastTurn(path string) (sessionfeed.Turn, error) {
	// readTail decompresses a zstd rollout in memory (internal/rollout), so a
	// compressed rollout's failed turn is seen like a plain one's.
	tail, err := sessionfeed.ReadTail(path, codexTurnTailBytes)
	if err != nil {
		return sessionfeed.Turn{}, &sessionfeed.WatchIssueError{Issue: watchIssueOf(path, err), Err: err}
	}
	return codexTurnFromTail(tail), nil
}

func codexTurnFromTail(tail []byte) sessionfeed.Turn {
	// Only newline-terminated records are committed to a rollout.
	if last := bytes.LastIndexByte(tail, '\n'); last >= 0 {
		tail = tail[:last]
	} else {
		tail = nil
	}
	var turn sessionfeed.Turn
	lines := bytes.Split(tail, []byte{'\n'})
	for _, line := range lines {
		var l sessionfeed.RolloutLine
		if json.Unmarshal(line, &l) != nil || l.Type != "event_msg" {
			continue
		}
		var ev struct {
			Type   string          `json:"type"`
			TurnID string          `json:"turn_id"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(l.Payload, &ev) != nil {
			continue
		}
		switch ev.Type {
		case "task_started":
			turn = sessionfeed.Turn{}
		case "turn_aborted":
			turn = sessionfeed.Turn{Aborted: true, At: stampOf(l.Timestamp)}
		case "task_complete":
			turn = failedCodexTurn(l.Timestamp, ev.Error)
			if turn.Failed {
				turn.TurnID = ev.TurnID
			}
		}
	}
	if last := lines[len(lines)-1]; len(tail) > 0 && !json.Valid(last) {
		turn.TailUndecodable = true
	}
	return turn
}

// watchIssueOf classes a read failure of the rollout at path.
func watchIssueOf(path string, err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return db.WatchIssueMissing
	case errors.Is(err, fs.ErrPermission):
		return db.WatchIssuePermission
	}
	if z, zerr := rollout.Compressed(path); zerr == nil && z {
		return db.WatchIssueCompressed
	}
	return db.WatchIssueUnreadable
}

// stampOf parses a rollout line's timestamp; zero when it does not parse.
func stampOf(timestamp string) time.Time {
	if at, err := time.Parse(time.RFC3339Nano, timestamp); err == nil {
		return at.UTC()
	}
	return time.Time{}
}

// failedCodexTurn is a task_complete's outcome: failed when it carries a
// non-null error.
func failedCodexTurn(timestamp string, raw json.RawMessage) sessionfeed.Turn {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return sessionfeed.Turn{}
	}
	turn := sessionfeed.Turn{Failed: true}
	var e struct {
		Info json.RawMessage `json:"codex_error_info"`
	}
	if json.Unmarshal(raw, &e) == nil {
		turn.Error = codexErrorType(e.Info)
	}
	turn.At = stampOf(timestamp)
	return turn
}

// codexErrorType is codex_error_info as one word: the string, or the only
// key of the object form; "" otherwise.
func codexErrorType(info json.RawMessage) string {
	var s string
	if json.Unmarshal(info, &s) == nil {
		return s
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(info, &m) == nil && len(m) == 1 {
		for k := range m {
			return k
		}
	}
	return ""
}
