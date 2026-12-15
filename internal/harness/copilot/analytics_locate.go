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
// stored path is used only when it lies under a session-state root (the
// folder as given, or resolved) and no element below the root is a symlink;
// else <root>/<sessionID>/events.jsonl under the same check. ok is false
// when neither is there (or one is a symlink or no regular file); err is an
// element that could not be checked for another reason (a folder that
// cannot be read), so the caller fails the session instead of calling it
// missing.
//
// The feed keeps LocateEvents, which follows the stored path's symlinks:
// it only renders the session's conversation for its own row and needs the
// file a moved home still points at; the analytics rows are a ledger keyed
// by the path, so they take the stricter rule.
func locateSessionLog(home, sessionID, storedPath string) (string, bool, error) {
	if home == "" || !sessionIDRe.MatchString(sessionID) {
		return "", false, nil
	}
	raw := filepath.Join(home, "session-state")
	roots := []string{raw}
	if r, err := filepath.EvalSymlinks(raw); err == nil && r != raw {
		roots = append(roots, r)
	}
	var candidates []string
	if p := filepath.Clean(storedPath); filepath.IsAbs(p) && filepath.Base(p) == eventsFile &&
		filepath.Base(filepath.Dir(p)) == sessionID {
		candidates = append(candidates, p)
	}
	for _, root := range roots {
		candidates = append(candidates, filepath.Join(root, sessionID, eventsFile))
	}
	var firstErr error
	for _, p := range candidates {
		for _, root := range roots {
			ok, err := plainBelow(root, p)
			if ok {
				return p, true, nil
			}
			if err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return "", false, firstErr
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
