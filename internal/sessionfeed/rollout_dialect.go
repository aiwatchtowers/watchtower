package sessionfeed

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/harness"
)

// Rollouts is a harness module's rollout dialect: how the feed reads a
// Conversation whose Harness is not Claude Code. It lives in the module
// (Codex's in internal/harness/codex), which imports this package, so the
// feed finds it through the harness registry instead of importing it.
type Rollouts interface {
	// ParseRollout reads complete lines of a rollout from r (positioned at
	// startOffset) into chat entries, as Parse does for a Claude transcript.
	ParseRollout(r io.Reader, startOffset int64, conv string) (*Result, error)
	// LocateRollout finds a session's rollout: the stored path when it is
	// one, else under home's sessions folder. ok is false when none exists.
	LocateRollout(home, sessionID, storedPath string) (string, bool)
}

// LiveRollouts is optional beside Rollouts: a dialect LiveOf can read the
// current activity from. LiveOf reads Codex itself and refuses a
// harness without it (ErrNoDialect).
type LiveRollouts interface {
	// LiveStep is what one complete line says about the current turn; ok is
	// false for a line that says nothing of it.
	LiveStep(line []byte) (step LiveStep, ok bool)
}

// LiveStep is one line's news of the current turn.
type LiveStep struct {
	At time.Time
	// Prompt: a new turn. Working: the agent works on the same one. Ended:
	// it stopped, until the next line of another kind.
	Prompt, Working, Ended bool
	Start                  *LiveAction // a tool call that began
	Done                   string      // the id of a tool call that ended
}

// ErrNoCodexModule is a Codex rollout read in a binary without the Codex
// harness module registered: every caller then fails the read the way an
// unreadable rollout fails, never guessing the dialect.
var ErrNoCodexModule = errors.New("sessionfeed: the codex harness module is not registered")

// ErrNoDialect is a rollout of another harness whose module is not
// registered or has no Rollouts dialect: the read fails, as for Codex.
var ErrNoDialect = errors.New("sessionfeed: the harness has no transcript dialect")

var (
	claudeID = harness.ID(agentkind.Claude)
	codexID  = harness.ID(agentkind.Codex)
)

// rolloutsOf is harness id's registered rollout dialect.
func rolloutsOf(id harness.ID) (Rollouts, error) {
	missing := ErrNoDialect
	if id == codexID {
		missing = ErrNoCodexModule
	}
	h, err := harness.Lookup(id)
	if err != nil {
		return nil, missing
	}
	r, ok := harness.As[Rollouts](h)
	if !ok {
		return nil, missing
	}
	return r, nil
}

// parseRollout reads a rollout of harness id with its module's dialect.
func parseRollout(id harness.ID, r io.Reader, startOffset int64, conv string) (*Result, error) {
	d, err := rolloutsOf(id)
	if err != nil {
		return nil, err
	}
	return d.ParseRollout(r, startOffset, conv)
}

// locateRollout finds a session's rollout of harness id; none without its
// dialect.
func locateRollout(id harness.ID, home, sessionID, storedPath string) (string, bool) {
	d, err := rolloutsOf(id)
	if err != nil {
		return "", false
	}
	return d.LocateRollout(home, sessionID, storedPath)
}

// ParseCodex reads a Codex rollout through the registered Codex module
// (Rollouts.ParseRollout); ErrNoCodexModule without one.
func ParseCodex(r io.Reader, startOffset int64, conv string) (*Result, error) {
	return parseRollout(codexID, r, startOffset, conv)
}

// LocateCodex finds a Codex session's rollout through the registered Codex
// module (Rollouts.LocateRollout); none without one.
func LocateCodex(codexHome, sessionID, storedPath string) (string, bool) {
	return locateRollout(codexID, codexHome, sessionID, storedPath)
}

var codexIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// IsCodexThreadID reports whether id has a codex thread id's shape (a UUID).
func IsCodexThreadID(id string) bool { return codexIDRe.MatchString(id) }

// RolloutLine is one line of a Codex rollout: the envelope every reader of
// one decodes first.
type RolloutLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

// Turn is how the last turn of an agent's session ended, as the session
// host's pull watcher reads it (today from a Codex rollout).
type Turn struct {
	// Failed: the last turn lifecycle event is a task_complete carrying an
	// error (Codex has no StopFailure hook, and its Stop does not fire on a
	// failed turn: board #959).
	Failed bool
	// TurnID identifies the completion when this rollout records a turn ID.
	TurnID string
	// Aborted: the last turn lifecycle event is a turn_aborted (the owner's
	// Esc): the pull twin of the Interrupt hook.
	Aborted bool
	// Error is the failure's codex_error_info: the string, or the key of an
	// object form; "" when unreadable.
	Error string
	// At is the failed task_complete's or the turn_aborted's timestamp;
	// zero when unreadable.
	At time.Time
	// TailUndecodable: the last committed line is not JSON. An unterminated
	// last line is never counted: codex is still writing it.
	TailUndecodable bool
}

// WatchIssueError is a transcript a pull watch's LastTurn could not read (sessionagent.Puller), by class
// (db.WatchIssue*): missing (no file), permission (EACCES/EPERM), compressed
// (a zstd rollout that does not decode or is over the cap) or unreadable
// (any other read failure). Error() names the class only, never the path
// (FILES-01); Unwrap gives the cause.
type WatchIssueError struct {
	Issue string
	Err   error
}

func (e *WatchIssueError) Error() string { return "codex rollout " + e.Issue }
func (e *WatchIssueError) Unwrap() error { return e.Err }
