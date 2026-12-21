package sessioncleanup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"watchtower/internal/sessionstart"
)

// The phone's session close (phone session close spec §5): one session's
// cleanup, the Desktop's request, judged clean or not by the groups the
// Desktop's SessionAutoCleanupOutcome uses (testdata/outcome_groups.json is
// the shared table).

// CloseGroup is a kept item's group by its reason code.
type CloseGroup string

const (
	// GroupKeptOnPurpose: kept to protect work (uncommitted changes,
	// unpushed commits…): the close keeps the row and names the item.
	GroupKeptOnPurpose CloseGroup = "kept_on_purpose"
	// GroupNotOurs: never the session's to remove: the close stays clean.
	GroupNotOurs CloseGroup = "not_ours"
	// GroupCouldNot: something went wrong: the close keeps the row.
	GroupCouldNot CloseGroup = "could_not"
)

// closeGroups is every reason code's group — the Swift table of
// SessionAutoCleanupOutcome.group(reason:); TestCloseOutcomeGroupsCoverEveryReasonCode
// keeps it equal to testdata/outcome_groups.json and to reason_codes.json.
var closeGroups = map[string]CloseGroup{
	ReasonUncommittedChanges:   GroupKeptOnPurpose,
	ReasonIgnoredFiles:         GroupKeptOnPurpose,
	ReasonUnpushedCommits:      GroupKeptOnPurpose,
	ReasonOperationInProgress:  GroupKeptOnPurpose,
	ReasonLocked:               GroupKeptOnPurpose,
	ReasonContainsWorktree:     GroupKeptOnPurpose,
	ReasonDefaultBranchUnknown: GroupKeptOnPurpose,
	ReasonCleanupSetting:       GroupKeptOnPurpose,

	ReasonNotThisSession:       GroupNotOurs,
	ReasonExistedBeforeSession: GroupNotOurs,
	ReasonCreatedUnknown:       GroupNotOurs,
	ReasonMainFolder:           GroupNotOurs,
	ReasonWorkbenchFolder:      GroupNotOurs,
	ReasonClaudeHome:           GroupNotOurs,
	ReasonDefaultBranch:        GroupNotOurs,
	ReasonCheckedOut:           GroupNotOurs,
	ReasonSessionRecent:        GroupNotOurs,
	ReasonNotAWorktree:         GroupNotOurs,
	ReasonNotABranch:           GroupNotOurs,
	ReasonWorktreeKept:         GroupNotOurs,
	ReasonBundleExists:         GroupNotOurs,
	ReasonLeftover:             GroupNotOurs,
	ReasonLeftoverSymlink:      GroupNotOurs,
	ReasonLeftoverGitData:      GroupNotOurs,
	ReasonLeftoverRecent:       GroupNotOurs,
	ReasonLeftoverSpecial:      GroupNotOurs,

	ReasonGitRefused:       GroupCouldNot,
	ReasonMoved:            GroupCouldNot,
	ReasonProcessRunning:   GroupCouldNot,
	ReasonProcessUnknown:   GroupCouldNot,
	ReasonSessionInIt:      GroupCouldNot,
	ReasonCheckFailed:      GroupCouldNot,
	ReasonBundleUnreadable: GroupCouldNot,
	ReasonNotAttempted:     GroupCouldNot,
	ReasonYouAreInIt:       GroupCouldNot,
	ReasonNotSelected:      GroupCouldNot,
	ReasonNotInPlan:        GroupCouldNot,
}

// GroupOf is reason's group; an unknown code is could not (fail-safe).
func GroupOf(reason string) CloseGroup {
	if g, ok := closeGroups[reason]; ok {
		return g
	}
	return GroupCouldNot
}

// KeptItem is one item a close left behind, as the phone shows it.
type KeptItem struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

// CloseOutcome judges an apply's result for the close: clean when nothing
// was kept on purpose and nothing failed. kept lists those items in plan
// order. An item's group is the Desktop's: an error is could not (a done
// item too), a done item is removed, a kept one goes by its reason, and
// anything else (a removal left pending) is could not.
func CloseOutcome(res Result) (clean bool, kept []KeptItem) {
	kept = []KeptItem{}
	for _, it := range res.Plan.Items {
		var g CloseGroup
		switch {
		case it.Error != "":
			g = GroupCouldNot
		case it.Done:
			continue
		case it.Action == ActionKeep && it.Reason != "":
			g = GroupOf(it.Reason)
		default:
			g = GroupCouldNot
		}
		if g == GroupNotOurs {
			continue
		}
		kept = append(kept, KeptItem{Kind: string(it.Kind), Name: it.Name, Reason: it.Reason, Detail: phoneDetail(it.Detail)})
	}
	return len(kept) == 0, kept
}

// phoneDetail is the part of an item's Detail that may leave the tower:
// one of the fixed tags (a leftover's entry kind, a replaced leftover).
// Everything else — a process's executable path, a bundle path, a catch's
// error text, the item's Error — is dropped: it can carry absolute paths
// and git's or the OS's words, and the phone words the reason code itself.
func phoneDetail(detail string) string {
	switch detail {
	case leftoverDir, leftoverFile, leftoverLink, leftoverFormer, leftoverInterrupted, detailLeftoverReplaced:
		return detail
	}
	return ""
}

// ApplyClose is the close's apply: r as the Desktop delete asks it (no
// item filter, terminate on, RequireEnded off, PruneBuilds on — the
// unnamed apply of cmd/workbench_cleanup.go, the inventory's PROJ-18
// build prune; the closed row is marked for deletion, so the session has
// ended), with liveNow re-reading the session host's live runs at every
// re-check, so a session started after r.LiveSessions was read keeps what
// it is in.
//
// A session with nothing to clean outside git (nonGitClose) is clean: no
// plan runs, so the close of a session started in a plain folder deletes
// its row instead of failing after its agent was stopped.
func ApplyClose(ctx context.Context, d Deps, r Request, liveNow func(context.Context) ([]int64, error)) (Result, error) {
	r.liveNow, r.RequireEnded, r.NoTerminate, r.PruneBuilds = liveNow, false, false, true
	if ok, err := nonGitClose(ctx, d, r); err != nil || ok {
		return Result{SessionID: r.SessionID, WorkbenchID: r.WorkbenchID, Mode: ModeApply,
			Plan: Plan{Items: []Item{}, Notes: []string{}}}, err
	}
	return Apply(ctx, d, r, nil)
}

// nonGitClose reports a verified non-git session: its folder, links
// resolved, is a directory with no `.git` entry in it or any parent (each
// lookup answered "does not exist"), the session placed no worktree or
// branch and recorded no worktree, and its folder is still on the bench.
// It needs no git binary. Anything less (a missing folder, a removed one, a
// recorded worktree, a `.git` lookup that failed otherwise) is false, and
// the plan runs and fails closed as before.
func nonGitClose(ctx context.Context, d Deps, r Request) (bool, error) {
	if d.DB == nil || r.SessionID == 0 {
		return false, nil
	}
	s, err := d.DB.CleanupSession(ctx, r.SessionID)
	if err != nil {
		return false, fmt.Errorf("session cleanup: %w", err)
	}
	if s.PlacedCwd != "" || s.PlacedBranch != "" || s.FolderRemoved {
		return false, nil
	}
	if r.WorkbenchID != 0 && s.WorkbenchID != r.WorkbenchID {
		return false, nil // Apply refuses it with its own error
	}
	folder := s.Folder
	if folder == "" {
		if folder, err = d.DB.WorkbenchFolder(ctx, s.WorkbenchID); err != nil {
			return false, fmt.Errorf("session cleanup: reading workbench %d: %w", s.WorkbenchID, err)
		}
	}
	if !plainFolder(folder, os.Lstat) {
		return false, nil // Apply reports a missing folder or plans the repository
	}
	recorded, err := d.DB.SessionWorktrees(ctx, r.SessionID)
	if err != nil {
		return false, fmt.Errorf("session cleanup: reading session %d worktrees: %w", r.SessionID, err)
	}
	return len(recorded) == 0, nil
}

// plainFolder reports whether folder, its links resolved, is an existing
// directory with no `.git` entry in it or any parent. Only a lookup that
// answers "does not exist" counts as absent: a folder that cannot be
// resolved, or a `.git` lookup that fails otherwise (EACCES), is not plain.
// lstat is os.Lstat outside tests.
func plainFolder(folder string, lstat func(string) (os.FileInfo, error)) bool {
	if folder == "" {
		return false
	}
	abs, err := filepath.Abs(folder)
	if err != nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return false
	}
	if fi, err := os.Stat(resolved); err != nil || !fi.IsDir() {
		return false
	}
	for cur := resolved; ; cur = filepath.Dir(cur) {
		if _, err := lstat(filepath.Join(cur, ".git")); !errors.Is(err, fs.ErrNotExist) {
			return false // a .git entry, or no answer
		}
		if filepath.Dir(cur) == cur {
			return true
		}
	}
}

// LiveRows turns a session port's live runs into the set of live rows. Only
// a session host that is certainly not running — no socket file, or nothing
// listening on it — means no live run; any other failure (a handshake that
// timed out, a refused protocol) is an error, and the caller applies
// nothing.
func LiveRows(runs map[int64]time.Time, err error) (map[int64]bool, error) {
	if errors.Is(err, sessionstart.ErrHostNotRunning) &&
		(errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)) {
		return map[int64]bool{}, nil
	}
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller says what it was listing
	}
	live := make(map[int64]bool, len(runs))
	for id := range runs {
		live[id] = true
	}
	return live, nil
}
