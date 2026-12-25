package watchmanact

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// guardLineRunes caps one denial's line in the journal, so a few fit the
// item's question.
const guardLineRunes = 400

// GuardItem is the journal item of a hook's denial of one tool call of the
// armed session s.
func GuardItem(s db.ArmedSession, limit watchman.HardLimit, tool, summary string) db.WatchmanItem {
	line := fmt.Sprintf("%s — %s: %s", limit, tool, strings.Join(strings.Fields(watchman.Redact(summary)), " "))
	return db.WatchmanItem{
		WorkbenchID: s.WorkbenchID, SessionID: s.SessionID, TargetID: s.TargetID,
		Question: watchman.Clip(line, guardLineRunes), ParkReason: string(limit),
	}
}

// PermissionStore is what EvaluatePermission reads and writes; *db.DB.
type PermissionStore interface {
	WatchmanArmedSession(sessionID int64) (db.ArmedSession, bool, error)
	SessionWorktrees(ctx context.Context, sessionID int64) ([]db.SessionWorktree, error)
	WatchmanExtraLimits() ([]db.WatchmanExtraLimit, error)
	ParkWatchmanGuard(it db.WatchmanItem, at time.Time) error
}

// PermissionQuestion is one tool call an agent is about to ask the owner
// about, asked in Cwd ("" = the session's folder).
type PermissionQuestion struct {
	Tool, Summary, Cwd string
}

// EvaluatePermission answers a permission question of a session handed to
// Watchman by the hard limits: a call they cover in whatever directory it
// runs is denied and parked, one they clear in any is allowed
// (PermissionDeny, PermissionAllow); "" is no opinion, and the owner answers:
// the answer depends on the directory, which the question does not name. A session not armed gets no opinion, after one row
// read; so does any failed read. An error beside PermissionDeny is a denial
// that was not journalled. branch is the checked-out branch in a directory.
func EvaluatePermission(ctx context.Context, store PermissionStore, sessionID int64, q PermissionQuestion,
	branch func(ctx context.Context, dir string) string, at time.Time) (choice string, limit watchman.HardLimit, err error) {
	session, armed, err := store.WatchmanArmedSession(sessionID)
	if err != nil || !armed {
		return "", "", err
	}
	worktrees, err := store.SessionWorktrees(ctx, sessionID)
	if err != nil {
		return "", "", fmt.Errorf("the session's worktrees: %w", err)
	}
	extra, err := store.WatchmanExtraLimits()
	if err != nil {
		return "", "", fmt.Errorf("the owner's limits: %w", err)
	}

	// Strict (not Lenient): what the table cannot see into is not allowed.
	ask := watchman.PermissionAsk{Tool: q.Tool, Summary: q.Summary,
		WorkbenchFolder: session.WorkbenchFolder, Worktrees: []string{session.Folder}}
	for _, w := range worktrees {
		ask.Worktrees = append(ask.Worktrees, w.Root)
	}
	dir := session.Folder
	if filepath.IsAbs(q.Cwd) {
		dir = filepath.Clean(q.Cwd)
		ask.Cwd = dir
	}
	ask.Branch = &watchman.BranchInfo{Current: branch(ctx, dir)}
	limit, here := watchman.CheckLimits(ask, extra)
	// The question does not say where the command runs. One that is safe only
	// in the session's folder (it would not be in "/") or only on the branch
	// read there is the owner's to answer.
	root := ask
	root.Cwd, root.Branch = "/", &watchman.BranchInfo{}
	_, inRoot := watchman.CheckLimits(root, extra)
	switch {
	case !here && !inRoot:
		return PermissionAllow, "", nil
	case !here || !inRoot || !deniedAnywhere(ask, cmp.Or(session.Folder, session.WorkbenchFolder), extra):
		return "", "", nil
	}
	if err := store.ParkWatchmanGuard(GuardItem(session, limit, ask.Tool, ask.Summary), at); err != nil {
		return PermissionDeny, limit, fmt.Errorf("the denial was not journalled: %w", err)
	}
	return PermissionDeny, limit, nil
}

// deniedAnywhere reports that the limits cover ask even where it does the
// least harm: so deep in folder that no ".." of its command leaves it, on a
// branch of its own. Otherwise the denial rests on a directory nobody named.
func deniedAnywhere(ask watchman.PermissionAsk, folder string, extra []db.WatchmanExtraLimit) bool {
	ask.Cwd = path.Join(folder, strings.Repeat("d/", strings.Count(ask.Summary, "..")+1))
	ask.Branch = &watchman.BranchInfo{Current: "session-branch", Shared: []string{}} // known, and not shared
	_, deny := watchman.CheckLimits(ask, extra)
	return deny
}
