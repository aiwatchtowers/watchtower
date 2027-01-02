package cmd

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// parkedMergeFx is a session handed to Watchman whose merge of main, approved by
// Watchman, is parked.
type parkedMergeFx struct {
	t        *testing.T
	database *db.DB
	wb, s    int64
	target   int64
	parked   int64
}

const (
	goneReason      = "the conversation of “The docs” is gone; check that you did not ask to wait"
	notHandedReason = "“The docs” is not handed to Watchman; check that you did not ask to wait there"
)

func newParkedMergeFx(t *testing.T, reason string) *parkedMergeFx {
	t.Helper()
	database, wb, s, _ := reviewFixture(t)
	f := &parkedMergeFx{t: t, database: database, wb: wb, s: s}
	f.target = f.insert(`INSERT INTO targets (text, level, period_start, period_end, source_type, project_id) VALUES ('Export', 'day', '2026-12-31', '2026-12-31', 'chat', ?)`, wb)
	f.insert(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, f.target, s)
	require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: s, ArmedAt: time.Now(), ArmedBy: "cli"}))
	round := f.open()
	head := f.head(round)
	f.insert(`UPDATE review_rounds SET status = 'sent', outcome = 'approved', sent_at = '2026-12-31T10:00:00Z' WHERE id = ?`, round)
	f.insert(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, question, state, outcome, round_id, created_at)
		VALUES (?, ?, 'review_code', 'session', ?, '', 'done', 'approved', ?, '2026-12-31T10:00:00Z')`, wb, s, s, round)
	f.parked = f.insert(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, question, approved_head, state, outcome, park_reason, created_at, decided_at)
		VALUES (?, ?, ?, 'merge', 'round', ?, 'main', ?, 'done', 'parked', ?, '2026-12-31T10:00:00Z', '2026-12-31T10:01:00Z')`, wb, s, f.target, round, head, reason)
	return f
}

func (f *parkedMergeFx) insert(q string, args ...any) int64 {
	f.t.Helper()
	res, err := f.database.Exec(q, args...)
	require.NoError(f.t, err)
	id, err := res.LastInsertId()
	require.NoError(f.t, err)
	return id
}

func (f *parkedMergeFx) open() int64 {
	f.t.Helper()
	return int64(reviewJSON(f.t, f.wb, "start", "--session", itoa(f.s))["round"].(map[string]any)["id"].(float64))
}

func (f *parkedMergeFx) head(round int64) string {
	f.t.Helper()
	r, err := f.database.ReviewRoundByID(round)
	require.NoError(f.t, err)
	require.NotEmpty(f.t, r.HeadSHA)
	return r.HeadSHA
}

// approve opens a round and approves it as the owner does.
func (f *parkedMergeFx) approve() int64 {
	f.t.Helper()
	round := f.open()
	assert.Equal(f.t, true, reviewJSON(f.t, f.wb, "approve", "--round", itoa(round))["sent"])
	return round
}

// queued is the rounds of the merges queued since the parked one.
func (f *parkedMergeFx) queued() []int64 {
	f.t.Helper()
	rows, err := f.database.Query(`SELECT ref_id FROM watchman_items WHERE kind = 'merge' AND ref_kind = 'round' AND state = 'queued' ORDER BY id`)
	require.NoError(f.t, err)
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		require.NoError(f.t, rows.Scan(&id))
		out = append(out, id)
	}
	require.NoError(f.t, rows.Err())
	return out
}

// A merge parked over a session nobody can read goes on after the owner's own
// approval, as after Watchman's.
func TestWorkbenchReview_ApproveBringsAParkedMergeBack(t *testing.T) {
	for name, reason := range map[string]string{"gone": goneReason, "not handed over": notHandedReason, "both": goneReason + "; " + notHandedReason} {
		t.Run(name, func(t *testing.T) {
			f := newParkedMergeFx(t, reason)
			round := f.approve()
			require.Equal(t, []int64{round}, f.queued())
			it, err := f.database.WatchmanItemByRef("round", round, "merge")
			require.NoError(t, err)
			assert.Equal(t, f.s, it.SessionID)
			assert.Equal(t, f.target, it.TargetID)
			assert.Equal(t, "main", it.Question)
			assert.Equal(t, f.head(round), it.ApprovedHead)
			var seen bool
			require.NoError(t, f.database.QueryRow(`SELECT owner_done_at IS NOT NULL FROM watchman_items WHERE id = ?`, f.parked).Scan(&seen))
			assert.True(t, seen, "the card that asked for the approval is closed")
		})
	}
}

// An umbrella's final merge has no session of its own: it goes on as the merge
// of the round he approved.
func TestWorkbenchReview_ApproveBringsAnUmbrellasMergeBack(t *testing.T) {
	f := newParkedMergeFx(t, goneReason)
	f.insert(`UPDATE watchman_items SET ref_kind = 'target', round_id = ref_id, ref_id = target_id, session_id = NULL WHERE id = ?`, f.parked)
	round := f.approve()
	require.Equal(t, []int64{round}, f.queued())
	it, err := f.database.WatchmanItemByRef("round", round, "merge")
	require.NoError(t, err)
	assert.Equal(t, f.target, it.TargetID)
}

func TestWorkbenchReview_ApproveQueuesNoOtherMerge(t *testing.T) {
	for name, tc := range map[string]struct {
		reason string
		before func(f *parkedMergeFx)
	}{
		"taken back in between": {goneReason, func(f *parkedMergeFx) { f.insert(`DELETE FROM watchman_arming`) }},
		"another reason":        {"the PR was closed", func(*parkedMergeFx) {}},
		"no merge at all":       {goneReason, func(f *parkedMergeFx) { f.insert(`DELETE FROM watchman_items WHERE id = ?`, f.parked) }},
		"another branch's": {goneReason, func(f *parkedMergeFx) {
			f.insert(`UPDATE watchman_items SET question = 'feature' WHERE id = ?`, f.parked)
		}},
		"merged since": {goneReason, func(f *parkedMergeFx) {
			f.insert(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, question, state, outcome, created_at)
				VALUES (?, ?, 'merge', 'round', 900, 'main', 'done', 'merged', '2026-12-31T11:00:00Z')`, f.wb, f.s)
		}},
		"Watchman's own is queued": {goneReason, func(f *parkedMergeFx) {
			f.insert(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, question, state, outcome, round_id, created_at)
				VALUES (?, ?, 'review_code', 'round', 900, '', 'done', 'approved', 900, '2026-12-31T11:00:00Z')`, f.wb, f.s)
			f.insert(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, question, state, created_at)
				VALUES (?, ?, 'merge', 'round', 900, 'main', 'deciding', '2026-12-31T11:00:00Z')`, f.wb, f.s)
		}},
		"the merge was called": {goneReason, func(f *parkedMergeFx) {
			f.insert(`UPDATE watchman_items SET error = ? WHERE id = ?`, db.WatchmanMergeCallPrefix+"#7 at 2026-12-31T10:00:00Z", f.parked)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newParkedMergeFx(t, tc.reason)
			tc.before(f)
			f.approve()
			assert.Empty(t, f.queued())
		})
	}
	t.Run("uncommitted changes", func(t *testing.T) {
		f := newParkedMergeFx(t, goneReason)
		var folder string
		require.NoError(t, f.database.QueryRow(`SELECT folder_path FROM projects WHERE id = ?`, f.wb).Scan(&folder))
		require.NoError(t, exec.Command("sh", "-c", `echo changed > "$1/README.md"`, "sh", folder).Run())
		f.approve()
		assert.Empty(t, f.queued(), "a merge lands the head, which is not what he approved")
	})
}

// Two approvals leave one merge: the newer round supersedes the older one.
func TestWorkbenchReview_ApproveTwiceLeavesOneMerge(t *testing.T) {
	f := newParkedMergeFx(t, goneReason)
	first := f.approve()
	again := reviewJSON(t, f.wb, "approve", "--round", itoa(first))
	assert.Equal(t, false, again["sent"])
	assert.Equal(t, []int64{first}, f.queued())

	second := f.approve()
	assert.Equal(t, []int64{first, second}, f.queued())
	last, err := f.database.WatchmanLatestRound(f.wb, f.s)
	require.NoError(t, err)
	assert.Equal(t, second, last.ID, fmt.Sprintf("round %d's merge is superseded at its next pass", first))
}

// newLeftReviewFx is a session handed to Watchman whose review of main he left to
// the owner, as parkReview leaves it: the round open, no merge.
func newLeftReviewFx(t *testing.T, reason string) *parkedMergeFx {
	t.Helper()
	f := newParkedMergeFx(t, reason)
	f.insert(`DELETE FROM watchman_items WHERE id = ?`, f.parked)
	f.insert(`UPDATE review_rounds SET status = 'open', outcome = '', sent_at = NULL`)
	f.insert(`UPDATE watchman_items SET outcome = 'parked', park_reason = ?, error = ?, round_id = NULL, target_id = ?, decided_at = '2026-12-31T10:01:00Z'
		WHERE kind = 'review_code'`, reason, db.ReviewLeftOn("main"), f.target)
	return f
}

// A review left to the owner over a session nobody can read: his approval is the
// one the merge needed.
func TestWorkbenchReview_ApproveMergesAReviewLeftToHim(t *testing.T) {
	for name, reason := range map[string]string{"gone": goneReason, "not handed over": notHandedReason} {
		t.Run(name, func(t *testing.T) {
			f := newLeftReviewFx(t, reason)
			round := f.approve()
			require.Equal(t, []int64{round}, f.queued())
			it, err := f.database.WatchmanItemByRef("round", round, "merge")
			require.NoError(t, err)
			assert.Equal(t, f.s, it.SessionID)
			assert.Equal(t, f.target, it.TargetID)
			assert.Equal(t, "main", it.Question)
			assert.Equal(t, f.head(round), it.ApprovedHead)
			owners, err := f.database.OwnersApproval(t.Context(), round)
			require.NoError(t, err)
			assert.True(t, owners, "the merge step takes the round for the owner's own")

			again := reviewJSON(t, f.wb, "approve", "--round", itoa(round))
			assert.Equal(t, false, again["sent"])
			assert.Equal(t, []int64{round}, f.queued(), "approved twice")
			second := f.approve()
			assert.Equal(t, []int64{round, second}, f.queued(), "the newer round supersedes the first one's merge")
		})
	}
}

func TestWorkbenchReview_ApproveMergesNoOtherReview(t *testing.T) {
	const limit = "the diff touches a protected file"
	merge := func(outcome, reason string) func(f *parkedMergeFx) {
		return func(f *parkedMergeFx) {
			f.insert(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, question, state, outcome, park_reason, created_at, decided_at)
				VALUES (?, ?, 'merge', 'round', 900, 'main', 'done', ?, ?, '2026-12-31T11:00:00Z', '2026-12-31T11:00:00Z')`, f.wb, f.s, outcome, reason)
		}
	}
	for name, tc := range map[string]struct {
		reason string
		before func(f *parkedMergeFx)
		queued bool
	}{
		"another reason":     {limit, func(*parkedMergeFx) {}, false},
		"taken back":         {goneReason, func(f *parkedMergeFx) { f.insert(`DELETE FROM watchman_arming`) }, false},
		"he closed the card": {goneReason, func(f *parkedMergeFx) { f.closes("review_code") }, false},
		"merged since":       {goneReason, merge("merged", ""), false},
		"merge left since":   {goneReason, merge("parked", "the PR was closed"), false},
		"another branch's":   {goneReason, func(f *parkedMergeFx) { f.insert(`UPDATE watchman_items SET error = ?`, db.ReviewLeftOn("feature")) }, false},
		"a later review": {goneReason, func(f *parkedMergeFx) {
			f.insert(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, question, state, created_at)
				VALUES (?, ?, 'review_code', 'round', 900, '', 'queued', '2026-12-31T11:00:00Z')`, f.wb, f.s)
		}, false},
		"left for a limit after a parked merge": {limit, func(f *parkedMergeFx) {
			merge("parked", goneReason)(f)
			f.insert(`UPDATE watchman_items SET decided_at = '2026-12-31T12:00:00Z' WHERE kind = 'review_code'`)
		}, false},
		"its parent works on the branch": {goneReason, func(f *parkedMergeFx) { f.helper(0, f.home()) }, false},
		"its parent works on another branch": {goneReason, func(f *parkedMergeFx) {
			tree := filepath.Join(f.t.TempDir(), "feature")
			out, err := exec.Command("git", "-C", f.home(), "worktree", "add", "-q", tree, "feature").CombinedOutput()
			require.NoError(f.t, err, string(out))
			f.helper(0, tree)
		}, true},
		"its parent works in another repository": {goneReason, func(f *parkedMergeFx) {
			repo := gitBranchRepo(f.t)
			folder := f.insert(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, ?, 9, 'owner', 'site')`, f.wb, repo)
			f.helper(folder, repo)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLeftReviewFx(t, tc.reason)
			tc.before(f)
			round := f.approve()
			if tc.queued {
				assert.Equal(t, []int64{round}, f.queued())
				return
			}
			assert.Empty(t, f.queued())
		})
	}
}

func (f *parkedMergeFx) home() (folder string) {
	f.t.Helper()
	require.NoError(f.t, f.database.QueryRow(`SELECT folder_path FROM projects WHERE id = ?`, f.wb).Scan(&folder))
	return folder
}

// helper makes the session a helper of a working one that is handed over and
// works at cwd; folder is its workbench folder, 0 = the home folder.
func (f *parkedMergeFx) helper(folder int64, cwd string) (parent int64) {
	f.t.Helper()
	parent = f.insert(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id, agent_cwd, workbench_folder_id)
		VALUES (?, 'claude', 'The export', ?, 'parent', ?, ?, NULLIF(?, 0))`, f.wb, cwd, f.target, cwd, folder)
	f.insert(`UPDATE terminal_sessions SET parent_session_id = ?, target_inherited = 1 WHERE id = ?`, parent, f.s)
	f.insert(`DELETE FROM watchman_arming`)
	require.NoError(f.t, f.database.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: f.target, ArmedAt: time.Now(), ArmedBy: "cli"}))
	return parent
}

// closes is the owner's Mark done on the card of the newest item of kind.
func (f *parkedMergeFx) closes(kind string) {
	f.t.Helper()
	f.insert(`UPDATE watchman_items SET owner_done_at = '2026-12-31T10:05:00Z' WHERE id = (SELECT MAX(id) FROM watchman_items WHERE kind = ?)`, kind)
}

// The parked merge, or the review left to him, is the parent's, and he approves
// the round of its helper on the same branch: nothing is merged under a parent
// that still works.
func TestWorkbenchReview_ApproveOfAHelpersRound(t *testing.T) {
	for name, tc := range map[string]struct {
		fx    func(*testing.T, string) *parkedMergeFx
		after string // what the parent does
		want  bool
	}{
		"a merge, the parent works":     {newParkedMergeFx, "", false},
		"a merge, the parent finished":  {newParkedMergeFx, `UPDATE terminal_sessions SET finished_at = '2026-12-31T11:00:00Z' WHERE id = ?`, true},
		"a review, the parent works":    {newLeftReviewFx, "", false},
		"a review, the parent finished": {newLeftReviewFx, `UPDATE terminal_sessions SET finished_at = '2026-12-31T11:00:00Z' WHERE id = ?`, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := tc.fx(t, goneReason)
			parent := f.helper(0, f.home())
			f.insert(`UPDATE watchman_items SET session_id = ?`, parent)
			if tc.after != "" {
				f.insert(tc.after, parent)
			}
			round := f.approve()
			want := []int64{}
			if tc.want {
				want = append(want, round)
			}
			assert.Equal(t, want, f.queued())
		})
	}
}

// A merge parked as the helper's own was left to it: the parent does not take it.
func TestWorkbenchReview_ApproveBringsAHelpersOwnMergeBack(t *testing.T) {
	f := newParkedMergeFx(t, goneReason)
	f.helper(0, f.home())
	round := f.approve()
	assert.Equal(t, []int64{round}, f.queued())
}

// He marked the card done and took the branch himself. A card the approval closed
// is not closed by him: TestWorkbenchReview_ApproveTwiceLeavesOneMerge.
func TestWorkbenchReview_ApproveAfterHeClosedTheCard(t *testing.T) {
	f := newParkedMergeFx(t, goneReason)
	f.closes("merge")
	f.approve()
	assert.Empty(t, f.queued())
}
