package copilot

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// locateSessionLog is session sessionID's events.jsonl for the analytics
// scan, under the AGENTLOG-04 rule codex's locateCodexRollout keeps: the
// log is <session-state>/<sessionID>/events.jsonl, and no element below
// session-state is a symlink. The analytics rows are a ledger keyed by the
// path, so the path returned is one spelling only: session-state resolved
// (a home behind a symlink is never keyed twice, which would read the log
// again from 0).
//
// The stored path (terminal_sessions.agent_transcript_path) is never
// followed: under that rule it could only name this same file, in the raw
// or the resolved spelling, so the lookup is the canonical path whatever was
// stored, and a stored path of another depth, folder or moved home is not
// read. ok is false when the log is not there (or is a symlink or no
// regular file); err is an element that could not be checked for another
// reason (a folder that cannot be read), so the caller fails the session
// instead of calling it missing.
//
// The feed keeps LocateEvents, which follows the stored path's symlinks:
// it only renders the session's conversation for its own row and needs the
// file a moved home still points at; it stores nothing keyed by the path.
func locateSessionLog(home, sessionID string) (string, bool, error) {
	if home == "" || !sessionIDRe.MatchString(sessionID) {
		return "", false, nil
	}
	raw := filepath.Join(home, "session-state")
	root, err := filepath.EvalSymlinks(raw)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("checking the session log: %w", err)
	}
	p := filepath.Join(root, sessionID, eventsFile)
	ok, err := plainBelow(root, p)
	if !ok {
		return "", false, err
	}
	return p, true, nil
}

// holdsPlainLog reports that locateSessionLog finds session id's log in dir;
// it opens nothing.
func holdsPlainLog(dir, id string) bool {
	_, ok, _ := locateSessionLog(dir, id) // unreadable: not seen there
	return ok
}

// plainBelow reports whether p lies under root with every element below
// root a real directory and the last a regular file, none a symlink. err is
// a Lstat failure other than absence.
func plainBelow(root, p string) (bool, error) {
	rel, ok := relBelow(root, p)
	if !ok {
		return false, nil
	}
	cur := root
	parts := strings.Split(rel, string(filepath.Separator))
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("checking the session log: %w", err)
		}
		last := i == len(parts)-1
		if fi.Mode()&os.ModeSymlink != 0 || last != fi.Mode().IsRegular() || (!last && !fi.IsDir()) {
			return false, nil
		}
	}
	return true, nil
}

// relBelow is p relative to root when p lies strictly below root (both
// absolute, so filepath.Rel cannot fail for them; a failure counts as not
// below).
func relBelow(root, p string) (string, bool) {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}
