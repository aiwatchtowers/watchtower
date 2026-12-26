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
	GuardPassJustUsed(sessionID int64, now time.Time) (bool, error)
	RecordGuardRewrite(c db.GuardCall, now time.Time) error
	ParkWatchmanGuard(it db.WatchmanItem, at time.Time) error
}

// PermissionQuestion is one tool call an agent is about to ask the owner
// about, asked in Cwd ("" = the session's folder).
type PermissionQuestion struct {
	Tool, Summary, Cwd string
}

// PlainPushFunc reads the one push of a call whose text shows no owner's
// action (ReadPlainPush), made in dir.
type PlainPushFunc func(ctx context.Context, dir string, r watchman.PermissionAsk) (*GuardPush, error)

// EvaluatePermission answers a permission question of a session handed to
// Watchman by the class of the call (watchman.Classify). One that passes in
// whatever directory it runs is allowed (PermissionAllow). One that is stopped
// in any is denied (PermissionDeny, with the verdict): the owner's is parked,
// a rewrite is journalled as one. "" is no opinion, and the owner answers:
// the answer depends on the directory, which the question does not name; the
// call is Watchman's to check, which the guard hook asks for before the tool;
// or a yes was used in this session just now, and the question may be about
// that very call. A session not armed gets no opinion, after one row read; so
// does any failed read. An error beside PermissionDeny is a denial that was
// not journalled. A push is allowed only when plainPush says it is no owner's
// action (OwnersPushLimit): the guard lets one through that git could not read
// in time. branch is the checked-out branch in a directory.
func EvaluatePermission(ctx context.Context, store PermissionStore, sessionID int64, q PermissionQuestion,
	branch func(ctx context.Context, dir string) string, plainPush PlainPushFunc, at time.Time) (choice string, verdict watchman.Verdict, err error) {
	var none watchman.Verdict
	session, armed, err := store.WatchmanArmedSession(sessionID)
	if err != nil || !armed {
		return "", none, err
	}
	worktrees, err := store.SessionWorktrees(ctx, sessionID)
	if err != nil {
		return "", none, fmt.Errorf("the session's worktrees: %w", err)
	}
	extra, err := store.WatchmanExtraLimits()
	if err != nil {
		return "", none, fmt.Errorf("the owner's limits: %w", err)
	}

	// Strict (not Lenient): what the table cannot see into is not allowed.
	ask := watchman.PermissionAsk{Tool: q.Tool, Summary: q.Summary,
		WorkbenchFolder: session.WorkbenchFolder, Worktrees: []string{session.Folder}}
	for _, w := range worktrees {
		ask.Worktrees = append(ask.Worktrees, w.Root)
	}
	ask.UID, ask.TempDir = watchman.UserPlaces()
	dir := session.Folder
	if filepath.IsAbs(q.Cwd) {
		dir = filepath.Clean(q.Cwd)
		ask.Cwd = dir
	}
	ask.Branch = &watchman.BranchInfo{Current: branch(ctx, dir)}
	here := watchman.Classify(ask, extra)
	// The question does not say where the command runs. One that is safe only
	// in the session's folder (it would not be in "/") or only on the branch
	// read there is the owner's to answer.
	root := ask
	root.Cwd, root.Branch = "/", &watchman.BranchInfo{}
	inRoot := watchman.Classify(root, extra)
	if here.Class == watchman.ClassPass && inRoot.Class == watchman.ClassPass {
		if strings.Contains(q.Summary, "push") {
			push, err := plainPush(ctx, dir, ask)
			if err != nil {
				return "", none, fmt.Errorf("what the push sends: %w", err)
			}
			if push == nil || OwnersPushLimit(push) != "" {
				return "", none, nil
			}
		}
		return PermissionAllow, none, nil
	}
	below := watchman.Classify(leastHarm(ask, cmp.Or(session.Folder, session.WorkbenchFolder)), extra)
	for _, v := range []watchman.Verdict{here, inRoot, below} {
		if v.Class != watchman.ClassOwner && v.Class != watchman.ClassRewrite {
			return "", none, nil
		}
	}
	// The guard hook read the call before its tool ran and knows its folder: a
	// pass it took is not overruled here.
	if used, err := store.GuardPassJustUsed(sessionID, at); err != nil || used {
		return "", none, err
	}
	it := GuardItem(session, here.Limit, ask.Tool, ask.Summary)
	if here.Class == watchman.ClassRewrite {
		err = store.RecordGuardRewrite(db.GuardCall{WorkbenchID: it.WorkbenchID, SessionID: it.SessionID, TargetID: it.TargetID,
			Question: it.Question, Limit: it.ParkReason}, at)
	} else {
		err = store.ParkWatchmanGuard(it, at)
	}
	if err != nil {
		return PermissionDeny, here, fmt.Errorf("the denial was not journalled: %w", err)
	}
	return PermissionDeny, here, nil
}

// leastHarm is ask where it does the least harm: so deep in folder that no
// ".." of its command leaves it, on a branch of its own. A call that is not
// stopped there is stopped only because of a directory nobody named.
func leastHarm(ask watchman.PermissionAsk, folder string) watchman.PermissionAsk {
	ask.Cwd = path.Join(folder, strings.Repeat("d/", strings.Count(ask.Summary, "..")+1))
	ask.Branch = &watchman.BranchInfo{Current: "session-branch", Shared: []string{}} // known, and not shared
	return ask
}
