package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/reviewdiff"
	"watchtower/internal/reviewmap"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
)

// workbenchReviewBudget bounds a review command's git work; a var for tests.
var workbenchReviewBudget = 30 * time.Second

// errNoOpenReviewRound: start --refresh found no open round; only a plain
// start opens the next one (the Desktop's single path that carries comments).
var errNoOpenReviewRound = errors.New("no open review round")

var (
	workbenchReviewCmd = &cobra.Command{Use: "review", Short: "Diff reviewer rounds of a workbench session (JSON for the Desktop)"}

	workbenchReviewStartCmd   = &cobra.Command{Use: "start", Short: "Open or resume the session's review round", RunE: runWorkbenchReviewStart}
	workbenchReviewDiffCmd    = &cobra.Command{Use: "diff", Short: "The round's diff", RunE: runWorkbenchReviewDiff}
	workbenchReviewFileCmd    = &cobra.Command{Use: "file", Short: "Both sides of one file of the round", RunE: runWorkbenchReviewFile}
	workbenchReviewSendCmd    = &cobra.Command{Use: "send", Short: "Close the round and print its delivery line", RunE: runWorkbenchReviewSend}
	workbenchReviewApproveCmd = &cobra.Command{Use: "approve", Short: "Close the round as approved and print its approved line", RunE: runWorkbenchReviewApprove}
	workbenchReviewContextCmd = &cobra.Command{Use: "context", Short: "The session's intent card", RunE: runWorkbenchReviewContext}

	reviewFlagWorkbench int64
	reviewFlagJSON      bool
	reviewFlagSession   int64
	reviewFlagRound     int64
	reviewFlagPath      string
	reviewFlagOldPath   string
	reviewFlagSince     bool
	reviewFlagRefresh   bool
	reviewFlagResolve   bool
)

func init() {
	for _, c := range []*cobra.Command{workbenchReviewStartCmd, workbenchReviewDiffCmd, workbenchReviewFileCmd,
		workbenchReviewSendCmd, workbenchReviewApproveCmd, workbenchReviewContextCmd} {
		c.Flags().Int64Var(&reviewFlagWorkbench, workbenchFlag, 0, "workbench id")
		c.Flags().BoolVar(&reviewFlagJSON, "json", false, "output JSON")
		workbenchReviewCmd.AddCommand(c)
	}
	for _, c := range []*cobra.Command{workbenchReviewStartCmd, workbenchReviewContextCmd} {
		c.Flags().Int64Var(&reviewFlagSession, "session", 0, "terminal session id")
	}
	for _, c := range []*cobra.Command{workbenchReviewDiffCmd, workbenchReviewFileCmd, workbenchReviewSendCmd, workbenchReviewApproveCmd} {
		c.Flags().Int64Var(&reviewFlagRound, "round", 0, "review round id")
	}
	workbenchReviewApproveCmd.Flags().BoolVar(&reviewFlagResolve, "resolve-open", false, "also resolve carried and outdated comments")
	workbenchReviewDiffCmd.Flags().BoolVar(&reviewFlagSince, "since", false, "diff since the previous round")
	workbenchReviewFileCmd.Flags().BoolVar(&reviewFlagSince, "since", false, "old side = the previous round")
	workbenchReviewFileCmd.Flags().StringVar(&reviewFlagPath, "path", "", "file path in the round")
	workbenchReviewFileCmd.Flags().StringVar(&reviewFlagOldPath, "old-path", "", "a renamed file's old path: the old side is read there")
	workbenchReviewStartCmd.Flags().BoolVar(&reviewFlagRefresh, "refresh", false, "re-snapshot the open round (never creates one)")
	workbenchCmd.AddCommand(workbenchReviewCmd)
}

// reviewRoundJSON: Source "session" reviews the folder's work tree, "pr" the
// task branch's committed tip, read-only, named by Branch (board #1012).
type reviewRoundJSON struct {
	ID            int64  `json:"id"`
	Status        string `json:"status"`
	Mode          string `json:"mode"`
	Source        string `json:"source"`
	Branch        string `json:"branch"`
	FolderRoot    string `json:"folder_root"`
	BaseSHA       string `json:"base_sha"`
	BaseLabel     string `json:"base_label"`
	TreeSHA       string `json:"tree_sha"`
	PrevRoundID   int64  `json:"prev_round_id"`
	PrevTreeSHA   string `json:"prev_tree_sha"`
	PrevTreeLost  bool   `json:"prev_tree_lost"`
	Phase         string `json:"phase"`
	ChapterKey    string `json:"chapter_key"`
	ActiveSeconds int    `json:"active_seconds"`
}

type reviewEnvelope struct {
	OK               bool                      `json:"ok"`
	Error            string                    `json:"error,omitempty"`
	Round            *reviewRoundJSON          `json:"round,omitempty"`
	Diff             *reviewdiff.Diff          `json:"diff,omitempty"`
	From             string                    `json:"from,omitempty"`
	To               string                    `json:"to,omitempty"`
	PreviousTreeLost bool                      `json:"previous_tree_lost,omitempty"`
	Old              *reviewdiff.Side          `json:"old,omitempty"`
	New              *reviewdiff.Side          `json:"new,omitempty"`
	Sent             *bool                     `json:"sent,omitempty"`
	Comments         int                       `json:"comments,omitempty"`
	Line             string                    `json:"line,omitempty"`
	Items            []tools.ReviewContextItem `json:"items,omitempty"`
	Lenses           []reviewdiff.Lens         `json:"lenses,omitempty"`
	LensNotes        []string                  `json:"lens_notes,omitempty"`
	Revert           *reviewRevertJSON         `json:"revert,omitempty"`
	Overview         json.RawMessage           `json:"overview,omitempty"`
	OverviewCached   bool                      `json:"overview_cached,omitempty"`
	// Incomplete (overview): the chapters the overview could not see, with
	// every overview answered (tech spec §3.4).
	Incomplete *[]string `json:"incomplete,omitempty"`
	// ErrorClass and Detail (overview): the failure's class (tech spec
	// §3.6) and the provider's own text, which Error never repeats.
	ErrorClass string              `json:"error_class,omitempty"`
	Detail     string              `json:"detail,omitempty"`
	Lessons    *[]reviewLessonJSON `json:"lessons,omitempty"`
	Written    string              `json:"written,omitempty"`
	Map        *reviewmap.Map      `json:"map,omitempty"`
	// PlaceMissing (start): the session's worktree no longer exists; the
	// open round stayed on the folder it was opened on (board #1012).
	PlaceMissing bool `json:"place_missing,omitempty"`
}

type reviewRevertJSON struct {
	HunkID string `json:"hunk_id"`
	Path   string `json:"path"`
}

type reviewLessonJSON struct {
	ID               int64   `json:"id"`
	Lens             string  `json:"lens"`
	Text             string  `json:"text"`
	SourceCommentIDs []int64 `json:"source_comment_ids"`
	Status           string  `json:"status"`
}

// reviewTarget resolves --workbench to its row and an open DB; a bad id or a
// missing workbench is a command error (non-zero exit).
func reviewTarget() (*db.DB, *db.Workbench, error) {
	if reviewFlagWorkbench <= 0 {
		return nil, nil, fmt.Errorf("--workbench is required")
	}
	_, database, err := openJiraCmdDB()
	if err != nil {
		return nil, nil, err
	}
	p, err := workbenchWithFolder(database, reviewFlagWorkbench)
	if err != nil {
		return nil, nil, err
	}
	return database, p, nil
}

func writeReview(cmd *cobra.Command, env reviewEnvelope) error {
	if reviewFlagJSON && reviewFlagStream {
		return writeStreamEnvelope(cmd.OutOrStdout(), env)
	}
	if reviewFlagJSON {
		return writeJSON(cmd.OutOrStdout(), env)
	}
	if !env.OK {
		fmt.Fprintln(cmd.OutOrStdout(), "error:", env.Error)
		return nil
	}
	fmt.Fprintf(cmd.OutOrStdout(), "ok\n")
	return nil
}

func failReview(cmd *cobra.Command, err error) error {
	return writeReview(cmd, reviewEnvelope{Error: err.Error()})
}

func roundJSON(ctx context.Context, repo *reviewdiff.Repo, database *db.DB, r *db.ReviewRound) (*reviewRoundJSON, error) {
	out := &reviewRoundJSON{ID: r.ID, Status: r.Status, Mode: r.Mode, Source: r.Source, Branch: r.Branch, FolderRoot: r.FolderRoot, BaseSHA: r.BaseSHA,
		BaseLabel: r.BaseLabel, TreeSHA: r.TreeSHA, Phase: r.Phase, ChapterKey: r.ChapterKey,
		ActiveSeconds: r.ActiveSeconds}
	if r.PrevRoundID.Valid {
		out.PrevRoundID = r.PrevRoundID.Int64
		if prev, err := database.GetReviewRound(r.ProjectID, r.PrevRoundID.Int64); err == nil {
			exists, err := repo.TreeExists(ctx, prev.TreeSHA)
			if err != nil {
				return nil, err
			}
			out.PrevTreeSHA = prev.TreeSHA
			// A previous round of another place has no tree to diff since
			// (board #1012): it reads as lost, while its comments still carry.
			out.PrevTreeLost = !exists || !samePlace(prev, r)
		}
	}
	return out, nil
}

// writeRound answers the round's envelope, labelled with the branch the
// round itself stores.
func writeRound(ctx context.Context, cmd *cobra.Command, repo *reviewdiff.Repo, database *db.DB, r *db.ReviewRound) error {
	out, err := roundJSON(ctx, repo, database, r)
	if err != nil {
		return failReview(cmd, err)
	}
	return writeReview(cmd, reviewEnvelope{OK: true, Round: out})
}

func runWorkbenchReviewStart(cmd *cobra.Command, _ []string) error {
	database, p, err := reviewTarget()
	if err != nil {
		return err
	}
	ctx, cancel := workbenchGitContext(cmd, workbenchReviewBudget)
	defer cancel()
	open, err := database.OpenReviewRound(p.ID, reviewFlagSession)
	if err != nil {
		return failReview(cmd, err)
	}
	if open == nil && reviewFlagRefresh {
		return failReview(cmd, errNoOpenReviewRound)
	}
	// The place is resolved on every start: an open round whose place moved
	// (the agent went into the branch's worktree, or the folder left the
	// task branch) is moved with it (board #1012).
	src, repo, err := tools.ResolveReviewSource(ctx, database, p, reviewFlagSession)
	if err != nil {
		return failReview(cmd, err)
	}
	if open != nil && src.FolderMissing {
		if !folderExists(open.FolderRoot) {
			// The round's own folder is gone (a worktree removed by the #535
			// cleanup): the place is lost, not changed, so the round stays
			// where it was and says so.
			out, err := roundJSON(ctx, repo, database, open)
			if err != nil {
				return failReview(cmd, err)
			}
			return writeReview(cmd, reviewEnvelope{OK: true, Round: out, PlaceMissing: true})
		}
		// Only the agent's last directory inside it is gone: the round's
		// folder is still the place.
		if src, repo, err = tools.ReviewSourceIn(ctx, database, p, reviewFlagSession, open.FolderRoot); err != nil {
			return failReview(cmd, err)
		}
	}
	moved := open != nil && !atPlace(open, src)
	if open != nil && !moved && src.Tip == nil {
		// A folder round keeps its base on a Refresh, unless the branch it is
		// measured against changed (the folder checked out the task branch,
		// whose base is its parent's): that is a move of the base.
		if moved, err = folderBaseMoved(ctx, repo, open, src); err != nil {
			return failReview(cmd, err)
		}
	}
	if open != nil && !moved && !reviewFlagRefresh {
		return writeRound(ctx, cmd, repo, database, open)
	}
	tree, base, err := src.Read(ctx, repo)
	if err != nil {
		return failReview(cmd, err)
	}
	// Read after the snapshot, so a commit made in between still names the
	// tree's committed files; it may also hold edits made after the
	// snapshot, harmless as lanes only label files already in the diff.
	head, err := src.Head(ctx, repo)
	if err != nil {
		return failReview(cmd, err)
	}
	switch {
	case open == nil:
		created, err := createReviewRound(database, p, src, tree, base, head)
		if err != nil {
			return failReview(cmd, err)
		}
		return writeRound(ctx, cmd, repo, database, created)
	case moved || src.Tip != nil:
		// A move, or a branch round's Refresh: its base moves with its
		// branches, so both are re-read. The previous-round link stays, so
		// its unresolved comments still carry (REVIEW-03); "Since round N"
		// reads it as lost when it is of another place (roundRange).
		from, placeMoved := open.Source, !atPlace(open, src)
		open.FolderRoot, open.Source, open.Branch = src.Folder, src.Source(), src.Branch()
		open.BaseSHA, open.BaseLabel, open.TreeSHA, open.HeadSHA = base.SHA, base.Label, tree, head
		if err := database.RepointReviewRound(*open); err != nil {
			return failReview(cmd, err)
		}
		// Ids and sources only (FILES-01).
		switch {
		case placeMoved:
			fmt.Fprintf(cmd.ErrOrStderr(), "review round %d moved: %s → %s\n", open.ID, from, open.Source)
		case moved:
			fmt.Fprintf(cmd.ErrOrStderr(), "review round %d base changed (%s)\n", open.ID, open.Source)
		}
	default:
		if err := database.UpdateReviewRoundTree(open.ID, tree, head); err != nil {
			return failReview(cmd, err)
		}
		open.TreeSHA, open.HeadSHA = tree, head
	}
	return writeRound(ctx, cmd, repo, database, open)
}

// folderExists reports whether dir is an existing directory.
func folderExists(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

// folderBaseMoved reports whether folder round r's base is measured against
// another branch now: the base src would read carries another label. The
// base commit alone moving (main gained commits) is not a move.
func folderBaseMoved(ctx context.Context, repo *reviewdiff.Repo, r *db.ReviewRound, src tools.ReviewSource) (bool, error) {
	base, err := repo.HeadBase(ctx, src.BaseBranch)
	if err != nil {
		return false, err
	}
	return base.Label != r.BaseLabel, nil
}

// samePlace reports whether rounds a and b review the same place.
func samePlace(a, b *db.ReviewRound) bool {
	return a.FolderRoot == b.FolderRoot && a.Source == b.Source && a.Branch == b.Branch
}

// atPlace reports whether round r reviews src's place: the same folder,
// source and branch (a ticket whose branch was renamed is another place).
func atPlace(r *db.ReviewRound, src tools.ReviewSource) bool {
	return r.FolderRoot == src.Folder && r.Source == src.Source() && r.Branch == src.Branch()
}

// createReviewRound opens a new round on the place's tree taken at commit
// head, linked to the session's last sent round (whatever its place: its
// unresolved comments carry, REVIEW-03).
func createReviewRound(database *db.DB, p *db.Workbench, src tools.ReviewSource, tree string, base reviewdiff.Base, head string) (*db.ReviewRound, error) {
	r := db.ReviewRound{ProjectID: p.ID, SessionID: sql.NullInt64{Int64: reviewFlagSession, Valid: true},
		Source: src.Source(), Branch: src.Branch(), FolderRoot: src.Folder, BaseSHA: base.SHA, BaseLabel: base.Label, TreeSHA: tree,
		HeadSHA: head}
	last, err := database.LastSentReviewRound(p.ID, reviewFlagSession)
	if err != nil {
		return nil, fmt.Errorf("last sent review round: %w", err)
	}
	if last != nil {
		r.PrevRoundID = sql.NullInt64{Int64: last.ID, Valid: true}
		r.Mode = last.Mode
	}
	id, err := database.CreateReviewRound(r)
	if err != nil {
		return nil, err
	}
	return database.GetReviewRound(p.ID, id)
}

// roundRange: from/to of the round's diff; since → the previous round's tree
// when it still exists and is of the same place (board #1012), else the base
// with lost=true. A done context is an
// error, never "lost".
func roundRange(ctx context.Context, repo *reviewdiff.Repo, database *db.DB, r *db.ReviewRound) (from string, lost bool, err error) {
	if !reviewFlagSince || !r.PrevRoundID.Valid {
		return r.BaseSHA, false, nil
	}
	prev, err := database.GetReviewRound(r.ProjectID, r.PrevRoundID.Int64)
	if err != nil {
		return r.BaseSHA, true, nil //nolint:nilerr // a missing previous round reads as lost, as a pruned tree does
	}
	if !samePlace(prev, r) {
		return r.BaseSHA, true, nil
	}
	exists, err := repo.TreeExists(ctx, prev.TreeSHA)
	if err != nil {
		return "", false, err
	}
	if !exists {
		return r.BaseSHA, true, nil
	}
	return prev.TreeSHA, false, nil
}

func loadRound(cmd *cobra.Command) (*db.DB, *db.ReviewRound, *reviewdiff.Repo, context.Context, context.CancelFunc, error) {
	return loadRoundIn(cmd, cmd.Context())
}

// loadRoundIn is loadRound with the git budget taken under parent.
func loadRoundIn(cmd *cobra.Command, parent context.Context) (*db.DB, *db.ReviewRound, *reviewdiff.Repo, context.Context, context.CancelFunc, error) {
	database, p, err := reviewTarget()
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, workbenchReviewBudget)
	r, err := database.GetReviewRound(p.ID, reviewFlagRound)
	if err != nil {
		cancel()
		return nil, nil, nil, nil, nil, failReview(cmd, fmt.Errorf("review round %d is not on this workbench", reviewFlagRound))
	}
	repo, err := reviewdiff.Open(r.FolderRoot, nil)
	if err != nil {
		cancel()
		return nil, nil, nil, nil, nil, failReview(cmd, err)
	}
	return database, r, repo, ctx, cancel, nil
}

func runWorkbenchReviewDiff(cmd *cobra.Command, _ []string) error {
	database, r, repo, ctx, cancel, err := loadRound(cmd)
	if err != nil || r == nil {
		return err
	}
	defer cancel()
	from, lost, err := roundRange(ctx, repo, database, r)
	if err != nil {
		return failReview(cmd, err)
	}
	d, err := repo.Diff(ctx, from, r.TreeSHA)
	if err != nil {
		return failReview(cmd, err)
	}
	return writeReview(cmd, reviewEnvelope{OK: true, Diff: &d, From: from, To: r.TreeSHA, PreviousTreeLost: lost})
}

func runWorkbenchReviewFile(cmd *cobra.Command, _ []string) error {
	database, r, repo, ctx, cancel, err := loadRound(cmd)
	if err != nil || r == nil {
		return err
	}
	defer cancel()
	from, _, err := roundRange(ctx, repo, database, r)
	if err != nil {
		return failReview(cmd, err)
	}
	oldPath := reviewFlagPath
	if reviewFlagOldPath != "" {
		oldPath = reviewFlagOldPath
	}
	oldSide, err := repo.File(ctx, from, oldPath)
	if err != nil {
		return failReview(cmd, err)
	}
	newSide, err := repo.File(ctx, r.TreeSHA, reviewFlagPath)
	if err != nil {
		return failReview(cmd, err)
	}
	return writeReview(cmd, reviewEnvelope{OK: true, Old: &oldSide, New: &newSide})
}

// runWorkbenchReviewSend sends the round's comments as the owner's request
// for changes (AGENT-07, ask #575): refused under an agent before anything is
// read, then confirmed in the Desktop — the Desktop's own Send is granted
// without a window.
func runWorkbenchReviewSend(cmd *cobra.Command, _ []string) error {
	if err := refuseUnderAgent("send a review round"); err != nil {
		return err
	}
	if err := confirmWithOwner("send a review round", fmt.Sprintf("Send review round %d to the agent.", reviewFlagRound)); err != nil {
		return failReview(cmd, err)
	}
	database, p, err := reviewTarget()
	if err != nil {
		return err
	}
	n, ok, err := database.SendReviewRound(p.ID, reviewFlagRound)
	if err != nil {
		return failReview(cmd, err)
	}
	env := reviewEnvelope{OK: true, Sent: &ok, Comments: n}
	if ok {
		env.Line = reviewdiff.DeliveryLine(reviewFlagRound, n)
	}
	return writeReview(cmd, env)
}

// runWorkbenchReviewApprove closes the round as approved; like send it stores
// first and prints the line only once the round is stored (REVIEW-04).
// Approval is the owner's verdict on the agent's work (AGENT-07): refused
// under an agent before anything is read, then confirmed in the Desktop —
// the Desktop's own Approve is granted without a window.
func runWorkbenchReviewApprove(cmd *cobra.Command, _ []string) error {
	if err := refuseUnderAgent("approve a review round"); err != nil {
		return err
	}
	if err := confirmWithOwner("approve a review round", approveConfirmDetail(reviewFlagRound, reviewFlagResolve)); err != nil {
		return failReview(cmd, err)
	}
	database, p, err := reviewTarget()
	if err != nil {
		return err
	}
	ok, err := database.ApproveReviewRoundOn(p.ID, reviewFlagRound, reviewFlagResolve, approvedWork(cmd.Context(), database, reviewFlagRound))
	if err != nil {
		return failReview(cmd, err)
	}
	env := reviewEnvelope{OK: true, Sent: &ok}
	if ok {
		env.Line = reviewdiff.ApprovedLine(reviewFlagRound)
	}
	return writeReview(cmd, env)
}

// approveConfirmDetail is the window's text for an Approve: the round and
// whether its open comments are resolved with it.
func approveConfirmDetail(round int64, resolveOpen bool) string {
	detail := fmt.Sprintf("Approve review round %d.", round)
	if resolveOpen {
		detail += "\nIts open comments are resolved with it."
	}
	return detail
}

// approvedBranchLimit bounds the git reads of approvedWork.
const approvedBranchLimit = 5 * time.Second

// checkedOutAt is the branch checked out in repo while its head is head; "" = none,
// or the head moved. The head is read last: a branch switched in between shows
// there.
func checkedOutAt(ctx context.Context, repo *reviewdiff.Repo, head string) (string, error) {
	branch, err := repo.HeadBranch(ctx)
	if err != nil {
		return "", err
	}
	if now, err := repo.HeadCommit(ctx); err != nil || now != head {
		return "", err
	}
	return branch, nil
}

// approvedWork is what an approval of round id tells of its work: the branch is the
// round's own, or the one its folder has checked out while its head is still the
// round's, "" when it cannot be told: the approval stands without it, and Watchman
// then reads the sessions of the branch again before it merges. It settles a
// waiting merge only when the round shows exactly its head, so a merge of the head
// lands what was approved; not when that, or the parent's place, cannot be told.
func approvedWork(ctx context.Context, database *db.DB, id int64) db.BranchApproval {
	ctx, cancel := context.WithTimeout(ctx, approvedBranchLimit)
	defer cancel()
	r, err := database.ReviewRoundByID(id)
	if err != nil || r == nil {
		if err != nil {
			log.Printf("review round %d: the branch of the approval is not known: %s", id, logredact.Class(err))
		}
		return db.BranchApproval{}
	}
	on := db.BranchApproval{Branch: r.Branch}
	if r.HeadSHA == "" {
		return on
	}
	repo, err := reviewdiff.Open(r.FolderRoot, nil)
	if err == nil && on.Branch == "" {
		on.Branch, err = checkedOutAt(ctx, repo, r.HeadSHA)
	}
	if err != nil {
		log.Printf("review round %d: the place of the approval was not read: %s", id, logredact.Class(err))
		return on
	}
	clean, err := repo.SameTree(ctx, r.HeadSHA, r.TreeSHA)
	if err == nil && clean && on.Branch != "" {
		on.ParentTakes, err = watchmanact.ParentWorksOn(ctx, database, watchmanact.GitRead, r.ProjectID, r.SessionID.Int64, on.Branch, r.FolderRoot)
	}
	if err != nil {
		log.Printf("review round %d: whether a merge waits for the approval is not known: %s", id, logredact.Class(err))
		return on
	}
	if clean {
		on.Settles = watchmanact.OwnersApprovalSettles
	}
	return on
}
