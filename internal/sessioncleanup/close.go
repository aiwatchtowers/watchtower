package sessioncleanup

import (
	"context"
	"errors"
	"io/fs"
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
func ApplyClose(ctx context.Context, d Deps, r Request, liveNow func(context.Context) ([]int64, error)) (Result, error) {
	r.liveNow, r.RequireEnded, r.NoTerminate, r.PruneBuilds = liveNow, false, false, true
	return Apply(ctx, d, r, nil)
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
