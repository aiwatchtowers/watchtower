package watchmanact

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/watchman"
)

// Watchman's check of the agent's own merge under auto_merge = all
// (WATCHMAN-01, ask #3232). No model takes part: Go reads the pull request on
// GitHub, and green CI with no conflicts gives a pass for one command, the
// merge pinned to the head that was read. What the setting does not cover
// becomes the owner's stop, as the hook would have parked it.

// guardMergeSoon is the wait for what GitHub works out in seconds: whether the
// pull request can be merged, or the CI of a head pushed during the check.
const guardMergeSoon = time.Minute

// guardMergeCheck decides one leased check of a merge.
func (j *job) guardMergeCheck(ctx context.Context, pr db.GuardPR) {
	if j.it.Attempts > MaxAttempts {
		j.guardMergeUnread(ctx, pr, cmp.Or(j.it.Error, guardOutOfTime))
		return
	}
	// The hook queues a check for every covered session; through its parent alone
	// a session gets no merge (WATCHMAN-04). 0: by where the session is now.
	switch own, err := j.t.d.DB.WatchmanItemArmed(j.it.SessionID, 0); {
	case err != nil:
		j.guardMergeFailed(ctx, pr, err)
		return
	case !own:
		j.guardMergeToOwner(ctx, pr, "this session is handed over through its parent only, and Watchman merges nothing for it")
		return
	}
	rule, err := j.t.d.DB.WatchmanMergeRuleFor(ctx, j.it.WorkbenchID, j.it.SessionID, j.it.TargetID)
	switch {
	case err != nil:
		j.guardMergeFailed(ctx, pr, err)
		return
	case rule.Mode != "all" && rule.Above:
		j.guardMergeToOwner(ctx, pr, "the owner's merge rule for another goal over this work does not cover it")
		return
	case rule.Mode != "all" && rule.ByGoal():
		j.guardMergeToOwner(ctx, pr, "the owner's merge rule for this goal does not cover it")
		return
	case rule.Mode != "all":
		j.guardMergeToOwner(ctx, pr, "auto_merge of this project does not cover it")
		return
	}
	switch learning, err := stillLearning(j.t.d.DB, j.it.WorkbenchID); {
	case err != nil:
		j.guardMergeFailed(ctx, pr, err)
		return
	case learning: // Watchman's own merges wait for its end too
		j.guardMergeToOwner(ctx, pr, "Watchman is still learning")
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, guardPRWait)
	defer cancel()
	folder, err := j.benchFolderOf(readCtx, pr.Repo)
	if err != nil {
		j.guardMergeFailed(ctx, pr, err)
		return
	}
	if folder == 0 || cmp.Or(pr.Host, githubHost) != githubHost {
		j.guardMergeToOwner(ctx, pr, pr.Repo+" is no repository of this workbench")
		return
	}
	info, err := readPRNumberIn(readCtx, j.t.d.Run, "", repoAt(pr), pr.Number)
	if err != nil {
		j.guardMergeFailed(ctx, pr, err)
		return
	}
	age := j.now().Sub(j.it.CreatedAt)
	ci, failed := ClassifyChecks(info.Checks)
	switch {
	case info.State != "OPEN":
		j.guardMergeRefused(ctx, fmt.Sprintf("Pull request #%d is %s already.", pr.Number, strings.ToLower(watchman.Clip(info.State, 20))))
	case info.Fork:
		j.guardMergeToOwner(ctx, pr, "it comes from a fork")
	case info.IsDraft:
		j.guardMergeRefused(ctx, fmt.Sprintf("Pull request #%d is a draft. Mark it ready for review, then merge it again.", pr.Number))
	case info.Mergeable == "CONFLICTING":
		j.guardMergeRefused(ctx, fmt.Sprintf("Pull request #%d conflicts with %s. Merge %[2]s into the branch, resolve, push, then merge it again.", pr.Number, info.BaseRef))
	case ci == CIRed:
		j.guardMergeRefused(ctx, ciFailedReason(pr.Number, failed)+" Fix it, push, then merge it again.")
	case ci == CINone && age >= mergeGrace:
		j.guardMergeToOwner(ctx, pr, reasonNoCI)
	case info.Truncated && ci != CIGreen && allButTruncatedGreen(info.Checks):
		j.guardMergeToOwner(ctx, pr, "it has more CI checks than Watchman can read")
	case ci != CIGreen && age >= mergeWaitMax:
		j.guardMergeRefused(ctx, fmt.Sprintf("CI on pull request #%d did not finish within a day. Look at why, then merge it again.", pr.Number))
	case ci != CIGreen:
		j.deferFor(ciDefer)
	case info.Mergeable != "MERGEABLE" && age >= mergeWaitMax:
		j.guardMergeRefused(ctx, fmt.Sprintf("GitHub did not say whether pull request #%d can be merged. Look at why, then merge it again.", pr.Number))
	case info.Mergeable != "MERGEABLE":
		j.deferFor(guardMergeSoon)
	default:
		fresh, err := ReadGuardPR(readCtx, j.t.d.Run, pr)
		switch {
		case err != nil:
			j.guardMergeFailed(ctx, pr, err)
		case fresh.Head != info.HeadOID || fresh.Base != info.BaseRef: // pushed or retargeted between the two reads: its CI was not read
			j.deferFor(guardMergeSoon)
		default:
			fresh.Folder = folder
			j.guardMergeUnlessHeWrote(ctx, fresh)
		}
	}
}

// benchFolderOf is the folder of the workbench whose repository is repo, the
// session's own first; 0 when none is.
func (j *job) benchFolderOf(ctx context.Context, repo string) (int64, error) {
	folders, err := j.t.d.DB.WorkbenchFolders(ctx, j.it.WorkbenchID, false)
	if err != nil {
		return 0, err
	}
	var own sql.NullInt64
	if err := j.t.d.DB.QueryRowContext(ctx, `SELECT workbench_folder_id FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, j.it.SessionID).Scan(&own); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading the folder of session %d: %w", j.it.SessionID, err)
	}
	var found int64
	for _, f := range folders {
		origin, err := OriginRepo(ctx, j.t.read, f.FolderPath)
		if err != nil {
			return 0, err
		}
		if !strings.EqualFold(origin, repo) {
			continue
		}
		if f.ID == own.Int64 {
			return f.ID, nil
		}
		found = cmp.Or(found, f.ID)
	}
	return found, nil
}

// guardMergeUnlessHeWrote gives the pass for pr, ready to merge, or leaves the
// merge to the owner when he wrote since the last review. What he writes from
// here on, the hook finds before the pass is taken.
func (j *job) guardMergeUnlessHeWrote(ctx context.Context, pr db.GuardPR) {
	if j.t.d.OwnerLines != nil {
		why, err := MergeLeftToOwner(OwnerWroteBeforeMerge(ctx, j.t.d.DB, j.t.d.OwnerLines, j.it.SessionID, pr))
		switch {
		case err != nil:
			log.Printf("watchman twin: item %d: the owner's lines before the agent's merge: %s", j.it.ID, logredact.Class(err))
			j.guardMergeFailed(ctx, pr, errors.New(db.GuardOwnerUnread))
			return
		case why != "":
			j.guardMergeToOwner(ctx, pr, why)
			return
		}
	}
	j.guardMergeAllowed(ctx, pr)
}

func (j *job) guardMergeAllowed(ctx context.Context, pr db.GuardPR) {
	at := j.now().UTC().Truncate(time.Second)
	pr.ReadAt = &at
	o := j.outcome(OutcomeAnswered)
	o.Rationale = fmt.Sprintf("CI on pull request #%d is green and it has no conflicts; auto_merge is all.", pr.Number)
	j.endGuard(ctx, true, guardMergeLine(pr), func(tx *sql.Tx, now time.Time) (bool, error) {
		// Read again under the write lock: the owner may have changed them while
		// GitHub was read. The check goes back to the queue and is parked there.
		switch own, err := db.WatchmanItemArmedTx(tx, j.it.SessionID, 0); {
		case err != nil:
			return false, err
		case !own:
			return false, errors.New("the session is no longer handed over by itself")
		}
		switch rule, err := db.WatchmanMergeRuleOn(ctx, tx, j.it.WorkbenchID, j.it.SessionID, j.it.TargetID); {
		case err != nil:
			return false, err
		case rule.Mode != "all":
			return false, errors.New("auto_merge changed during the check")
		}
		return j.t.d.DB.AllowGuardMergeTx(tx, j.it.ID, j.lease, MergePassKey(PinnedMerge(pr)), pr, pr.Folder, o, now)
	})
}

// guardMergeRefused tells the agent what is wrong with the pull request; the
// owner is not asked.
func (j *job) guardMergeRefused(ctx context.Context, why string) {
	o := j.outcome(OutcomeAnswered)
	o.Rationale = why
	j.endGuard(ctx, false, guardAnswerLine(false, guardCallText(j.it.Question), why), func(tx *sql.Tx, now time.Time) (bool, error) {
		return j.t.d.DB.RefuseGuardMergeTx(tx, j.it.ID, j.lease, o, now)
	})
}

// MergeWaitsLine tells the agent that its merge of pr became the owner's.
func MergeWaitsLine(pr db.GuardPR, why string) string {
	return fmt.Sprintf("Watchman: the merge of pull request #%d waits for the owner: %s. Continue with other work.", pr.Number, onOneLine(why))
}

// MergeUnreadLine tells it that the lines before the merge could not be read.
const MergeUnreadLine = "Watchman: " + db.GuardOwnerUnread + tryAgain + "."

// guardMergeToOwner makes the check the owner's stop.
func (j *job) guardMergeToOwner(ctx context.Context, pr db.GuardPR, why string) {
	o := j.outcome(OutcomeParked)
	o.Rationale = why
	j.endGuard(ctx, false, MergeWaitsLine(pr, why), func(tx *sql.Tx, now time.Time) (bool, error) {
		return j.t.d.DB.ParkGuardCheckTx(tx, j.it.ID, j.lease, o, now)
	})
}

// guardMergeFailed is an attempt that could not read what it needs: tried
// again in a minute, refused the last time.
func (j *job) guardMergeFailed(ctx context.Context, pr db.GuardPR, err error) {
	if j.parent.Err() != nil {
		j.release()
		return
	}
	text := watchman.Clip(watchman.Redact(reasonText(err)), errorTextLimit)
	if j.it.Attempts >= MaxAttempts {
		j.guardMergeUnread(ctx, pr, text)
		return
	}
	j.requeue(j.now().Add(guardMergeSoon), text)
}

func (j *job) guardMergeUnread(ctx context.Context, pr db.GuardPR, errText string) {
	o := j.outcome(OutcomeAnswered)
	o.Rationale = fmt.Sprintf("Watchman could not read pull request #%d. Try the merge again later.", pr.Number)
	if errText == db.GuardOwnerUnread {
		o.Rationale = errText + tryAgain
	}
	o.Error = errText
	j.answerGuard(ctx, guardCallText(j.it.Question), false, o)
}

// guardMergeAgainLine is for a pass that ran out before its line reached the
// agent. CI may have changed since, so the pass is not given again.
func guardMergeAgainLine(pr db.GuardPR) string {
	return fmt.Sprintf("Watchman: pull request #%d was ready to merge, but the pass ran out before you heard of it. Run the merge again to have it checked again.", pr.Number)
}

// allButTruncatedGreen reports whether the checks that were read are green
// (info appends the mark of a cut list last).
func allButTruncatedGreen(checks []Check) bool {
	ci, _ := ClassifyChecks(checks[:len(checks)-1])
	return ci == CIGreen
}

// guardMergeLine gives the agent the one command its pass is for, whole.
func guardMergeLine(pr db.GuardPR) string {
	return fmt.Sprintf("Watchman: you may merge pull request #%d. Run this once within 30 minutes, exactly as written and as a command of its own: %s", pr.Number, PinnedMerge(pr))
}
