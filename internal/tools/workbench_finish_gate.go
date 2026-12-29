package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/gitbin"
	"watchtower/internal/reviewai"
	"watchtower/internal/reviewdiff"
	"watchtower/internal/reviewmap"
	"watchtower/internal/workbenchmethod"
)

// The finish_session gates (spec 2026-10-24-finish-whole-ticket, PROJ-14): a
// session finishes the whole ticket it was started for, checked against the
// reviewer's AI overview of its changes. Neither calls the model or writes the
// database (the snapshot writes only git objects, as annotate_changes does);
// both run with the workbench's finish check on, and a handover ask of this
// session passes both. In an armed session a third gate follows them
// (checkWatchmanGate, spec 2026-11-16-watchman-design §3): it writes the
// twin's queued review item and waits for its Approve.

// finishGateBudget bounds the gate's git work (snapshot, base, tree compare);
// a var for tests.
var finishGateBudget = 30 * time.Second

// maxListedLeaves caps the open leaves a refusal lists.
const maxListedLeaves = 20

// bigBranchHint is the missing-overview refusal's line for a branch whose
// shown lines exceed one batch (tech spec §3.7): such a run outlives a
// shell's time limit, and a cut run keeps what it described.
const bigBranchHint = "This branch is big: run it in the background and wait for it to finish; " +
	"if it answers busy, Branch review is describing the branch now — run it again later, nothing is lost. "

// finishGateExecutable is the binary the refusal's overview command names; a
// var for tests.
var finishGateExecutable = os.Executable

// ReviewSnapshot is a session's review place as it stands, for the AI
// overview: the folder's snapshot, or the task branch's tip on a branch-tip
// place (board #1013) — the tree and base a review round there would read.
type ReviewSnapshot struct {
	Repo *reviewdiff.Repo
	// Folder is the review folder's root (ReviewSource.Folder).
	Folder     string
	Tree, Base string
	// Empty: the tree is the base's — nothing to review.
	Empty bool
	// Head is the commit the tree stands on (ReviewSource.Head): the tip's
	// commit, else the folder's HEAD ("" when HEAD is unborn).
	Head string
	// Branch is the task branch read at its tip; "" for a folder snapshot.
	Branch string
	// Source is the review_rounds.source of the place; BaseLabel the
	// base's label (what a round there stores).
	Source, BaseLabel string
	// FolderHead is the folder's checked-out branch on a branch-tip place
	// ("" = a detached HEAD).
	FolderHead string
	// FolderDirty: on a branch-tip place, the folder has changes against its
	// HEAD (untracked files included) that the tip, and so the reviewer,
	// does not read.
	FolderDirty bool
}

// DirtyFolderRefusal is the refusal of a branch-tip place whose folder has
// uncommitted changes: the reviewer reads the task branch's last commit, so
// the agent must commit them there or move the folder onto the branch.
func (s ReviewSnapshot) DirtyFolderRefusal() string {
	place := "on " + s.FolderHead
	if s.FolderHead == "" {
		place = "at a detached HEAD"
	}
	return fmt.Sprintf("the folder %s has uncommitted changes the reviewer does not read (it reads task branch %s at its last commit) — "+
		"commit them on %s or move the folder onto it, then try again", place, s.Branch, s.Branch)
}

// SnapshotReviewSession reads session sessionID's review place the way
// `workbench review start` does (ResolveReviewSource, ReviewSource.Read), so
// the overview is cached under the key the owner's round on the same place
// reads. On a branch-tip place it also reads whether the folder has
// uncommitted changes (FolderDirty), which the tip leaves out.
func SnapshotReviewSession(ctx context.Context, d *db.DB, p *db.Workbench, sessionID int64) (ReviewSnapshot, error) {
	src, repo, err := ResolveReviewSource(ctx, d, p, sessionID)
	if err != nil {
		return ReviewSnapshot{}, err
	}
	tree, base, err := src.Read(ctx, repo)
	if err != nil {
		return ReviewSnapshot{}, err
	}
	same, err := repo.SameTree(ctx, base.SHA, tree)
	if err != nil {
		return ReviewSnapshot{}, err
	}
	head, err := src.Head(ctx, repo)
	if err != nil {
		return ReviewSnapshot{}, err
	}
	snap := ReviewSnapshot{Repo: repo, Folder: src.Folder, Tree: tree, Base: base.SHA, Empty: same, Head: head, Branch: src.Branch(),
		Source: src.Source(), BaseLabel: base.Label}
	if src.Tip == nil {
		return snap, nil
	}
	if snap.FolderDirty, err = repo.Uncommitted(ctx); err != nil {
		return ReviewSnapshot{}, fmt.Errorf("reading the folder's uncommitted changes: %w", err)
	}
	if snap.FolderHead, err = repo.HeadBranch(ctx); err != nil {
		return ReviewSnapshot{}, err
	}
	return snap, nil
}

// checkFinishGates runs both gates for session on workbench p, then the
// Watchman gate; a refusal is a *ValidationError naming what is open and the
// next step.
func checkFinishGates(ctx context.Context, d *db.DB, p *db.Workbench, session int64, a finishSessionArgs, wake func()) error {
	if !workbenchmethod.ResolveSession(d, p.ID, session).FinishOn() {
		return nil // the owner turned the finish check off; a read failure resolves to on
	}
	ticket, err := finishTicket(d, session, a)
	if err != nil {
		return err
	}
	handover, err := checkHandoverAsk(d, p.ID, session, ticket, a.HandoverAskID)
	if err != nil {
		return err
	}
	// A sub-session started without a target skips the leaves of the one it
	// inherited: they are the parent's to finish. One given its target by
	// name, the parent's too, is gated.
	helper, err := db.SessionTargetInherited(ctx, d, session)
	if err != nil {
		return fmt.Errorf("finish check: %w", err)
	}
	if ticket != 0 && !handover && !helper {
		leaves, err := d.OpenTicketLeaves(p.ID, ticket)
		if err != nil {
			return err
		}
		if len(leaves) > 0 {
			return &ValidationError{Msg: openLeavesRefusal(ticket, leaves)}
		}
	}
	// With a handover the owner reads what is left in the ask.
	if !handover {
		if err := checkOverviewGate(ctx, d, p, session); err != nil {
			return err
		}
	}
	return checkWatchmanGate(ctx, d, p, session, ticket, a, wake)
}

// finishTicket is the session's launch target, else the call's target_id
// (0 = none). A sub-session (parent_session_id set) is gated on its own
// target only (PROJ-14, spec D24): without one it has no ticket, whatever
// the call names — the parent's ticket is the parent's to finish. One that
// inherited its parent's target has that ticket, and checkFinishGates skips
// its leaves.
func finishTicket(d *db.DB, session int64, a finishSessionArgs) (int64, error) {
	ticket, err := d.SessionTicket(session)
	if err != nil || ticket != 0 {
		return ticket, err
	}
	row, err := d.GetTerminalSession(session)
	if err != nil {
		return 0, fmt.Errorf("finish check: %w", err)
	}
	if row.ParentSessionID.Valid {
		return 0, nil
	}
	return a.TargetID, nil
}

// checkHandoverAsk: no id is no handover; an id must name an ask of this
// workbench filed by this session, not withdrawn, about the ticket's subtree
// when there is a ticket. In a session handed to Watchman it is not a review
// either: a review ask is the owner's verdict on a document, never a
// handover, and the twin would decide it as one (unarmed, the finish
// contract is unchanged).
func checkHandoverAsk(d *db.DB, workbenchID, session, ticket, askID int64) (bool, error) {
	if askID == 0 {
		return false, nil
	}
	ask, err := d.GetOwnerAsk(workbenchID, askID)
	if errors.Is(err, db.ErrAskNotFound) {
		return false, &ValidationError{Msg: fmt.Sprintf("handover_ask_id: no ask with id %d in this workbench", askID)}
	}
	if err != nil {
		return false, err
	}
	switch {
	case !ask.SessionID.Valid || ask.SessionID.Int64 != session:
		return false, &ValidationError{Msg: fmt.Sprintf("handover_ask_id: ask #%d was not filed by this session", askID)}
	case ask.Status == "withdrawn":
		return false, &ValidationError{Msg: fmt.Sprintf("handover_ask_id: ask #%d is withdrawn", askID)}
	case ask.Kind == db.AskKindFolder:
		return false, &ValidationError{Msg: fmt.Sprintf("handover_ask_id: ask #%d is a folder suggestion; "+
			"file a question or check ask that says what is left and why", askID)}
	case ask.Kind == "review" && watchmanArmedForGate(d, session):
		return false, &ValidationError{Msg: fmt.Sprintf("handover_ask_id: ask #%d is a review; "+
			"file a question or check ask that says what is left and why", askID)}
	case ticket == 0:
		return true, nil
	case !ask.TargetID.Valid:
		return false, &ValidationError{Msg: fmt.Sprintf("handover_ask_id: ask #%d names no target; file it about #%d or one of its sub-targets", askID, ticket)}
	}
	in, err := d.InTicketSubtree(workbenchID, ticket, ask.TargetID.Int64)
	if err != nil {
		return false, err
	}
	if !in {
		return false, &ValidationError{Msg: fmt.Sprintf("handover_ask_id: ask #%d is about #%d, outside this session's ticket #%d",
			askID, ask.TargetID.Int64, ticket)}
	}
	return true, nil
}

func openLeavesRefusal(ticket int64, leaves []db.OpenTicketLeaf) string {
	var b strings.Builder
	noun := "leaves"
	if len(leaves) == 1 {
		noun = "leaf"
	}
	fmt.Fprintf(&b, "this session's ticket #%d still has %d open %s — the work is the whole ticket, an order of parts is not a scope cut:",
		ticket, len(leaves), noun)
	for i, l := range leaves {
		if i == maxListedLeaves {
			fmt.Fprintf(&b, "\n… %d more", len(leaves)-maxListedLeaves)
			break
		}
		fmt.Fprintf(&b, "\n#%d [%s] %s", l.ID, l.Status, l.Text)
	}
	b.WriteString("\nFinish them, or file one ask_owner about the ticket that says why each is not needed now, " +
		"and call finish_session again with handover_ask_id")
	return b.String()
}

// checkOverviewGate is gate 2: with a diff, the cached overview of the
// session's review place as it stands, with a done coverage entry for every
// intent item of the session. The overview is found by the session's items
// alone (reviewai.IntentHash leaves lane items out), so the gate needs no
// lane map and the overview's lane coverage never gates (tech spec §4); only
// a missing overview packs the diff once, for the big-branch hint. A folder
// outside git has no diff to check, nor has the session's bench folder once the
// session left a worktree of its own (leftItsWorktree) — unless the place is
// a branch tip, which is the session's task branch wherever the folder is.
// On a branch-tip place a folder with uncommitted changes refuses, even with
// an empty tip: the reviewer would not read them. Any other git failure
// refuses.
func checkOverviewGate(ctx context.Context, d *db.DB, p *db.Workbench, session int64) error {
	gitCtx, cancel := context.WithTimeout(ctx, finishGateBudget)
	defer cancel()
	snap, err := SnapshotReviewSession(gitCtx, d, p, session)
	if errors.Is(err, reviewdiff.ErrNotRepository) || errors.Is(err, gitbin.ErrUnavailable) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("finish check: reading the session's changes: %w", err)
	}
	if snap.FolderDirty {
		return &ValidationError{Msg: snap.DirtyFolderRefusal()}
	}
	if snap.Empty {
		return nil
	}
	main, _, err := d.SessionFolderPath(gitCtx, session)
	if err != nil {
		return fmt.Errorf("finish check: %w", err)
	}
	if snap.Branch == "" {
		if left, err := leftItsWorktree(gitCtx, d, main, session, snap.Folder); err != nil || left {
			return err
		}
	}
	in, err := ReviewOverviewInput(gitCtx, d, p, session)
	if err != nil {
		return fmt.Errorf("finish check: reading the session's intent: %w", err)
	}
	js, ok, err := d.ReviewOverviewJSON(p.ID, snap.Tree, snap.Base, reviewai.IntentHash(in.Intent, in.Notes))
	if err != nil {
		return fmt.Errorf("finish check: %w", err)
	}
	if !ok {
		return &ValidationError{Msg: missingOverviewRefusal(p.ID, session, bigBranch(gitCtx, main, snap))}
	}
	var ov reviewai.Overview
	if err := json.Unmarshal([]byte(js), &ov); err != nil {
		return fmt.Errorf("finish check: reading the cached overview: %w", err)
	}
	open := uncoveredItems(in.Intent, ov.Coverage)
	if len(open) > 0 {
		return &ValidationError{Msg: "the reviewer's AI overview of your changes does not see all of the work done:\n" +
			strings.Join(open, "\n") + "\nFinish what is partial or not found, or file one ask_owner that says why it is " +
			"not needed (or why the reviewer is wrong), and call finish_session again with handover_ask_id"}
	}
	return nil
}

func missingOverviewRefusal(workbenchID, session int64, big bool) string {
	cmd := "watchtower workbench review overview --workbench " + fmt.Sprint(workbenchID) + " --session " + fmt.Sprint(session) + " --json"
	if bin, err := finishGateExecutable(); err == nil {
		cmd = devpack.ReviewOverviewCommand(bin, workbenchID, session)
	}
	hint := ""
	if big {
		hint = bigBranchHint
	}
	return "your changes have no AI overview yet: annotate_changes first if you have notes, then run `" + cmd +
		"`, compare its coverage with your work, and call finish_session again. Re-run it; only the missing chapters are redone. " +
		hint + "If the overview cannot be made, file one ask_owner that says so and pass it as handover_ask_id"
}

// bigBranch: the overview of the session's changes takes more than one
// batch — the map's shown lines exceed reviewai.MaxBatchLines — so the
// agent's run should go to the background. One git diff and a map without
// the history walk, inside the gate's budget. Lanes regroup the same lines,
// so near MaxBatchLines the run's batch count can differ: it is only a hint,
// and a diff that cannot be read gives none.
func bigBranch(ctx context.Context, folder string, snap ReviewSnapshot) bool {
	d, err := snap.Repo.Diff(ctx, snap.Base, snap.Tree)
	if err != nil {
		return false
	}
	m := reviewmap.Build(reviewmap.Input{Diff: d, Patterns: reviewmap.LoadPatterns(folder)})
	return len(reviewai.Pack(m, d, nil)) > 1
}

// uncoveredItems lists every intent item without a done coverage entry: a
// partial or not_found one with its status, an item the overview left out as
// missing. A pass needs an affirmative done for each item, never only the
// absence of a bad one.
func uncoveredItems(intent []reviewai.IntentItem, coverage []reviewai.Coverage) []string {
	byIndex := map[int]reviewai.Coverage{}
	for _, c := range coverage {
		byIndex[c.Index] = c
	}
	var open []string
	for i, it := range intent {
		c, ok := byIndex[i+1]
		switch {
		case !ok:
			open = append(open, fmt.Sprintf("%d. [missing] %s", i+1, it.Text))
		case c.Status != "done":
			open = append(open, fmt.Sprintf("%d. [%s] %s", i+1, c.Status, c.Item))
		}
	}
	return open
}

// leftItsWorktree: the snapshot folder is the session's bench folder
// (sessionFolder, db.SessionFolderPath; spec §6.9), but the session worked
// in a worktree of its own — it was launched in one, or its agent recorded
// one — and has left it (the cleanup step). The bench folder's diff is then
// not this session's work, possibly another live session's, so gate 2 does
// not judge it (v1 limit: the skill runs the check before leaving the
// worktree).
func leftItsWorktree(ctx context.Context, d *db.DB, sessionFolder string, session int64, folder string) (bool, error) {
	main := realFolder(sessionFolder)
	if realFolder(folder) != main {
		return false, nil
	}
	row, err := d.GetTerminalSession(session)
	if err != nil {
		return false, fmt.Errorf("finish check: %w", err)
	}
	if row.FolderPath != "" && realFolder(row.FolderPath) != main {
		return true, nil
	}
	worktrees, err := d.SessionWorktrees(ctx, session)
	if err != nil {
		return false, fmt.Errorf("finish check: %w", err)
	}
	for _, w := range worktrees {
		if realFolder(w.Root) != main {
			return true, nil
		}
	}
	return false, nil
}

// realFolder is path with symlinks resolved, or cleaned when it cannot be.
func realFolder(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}
