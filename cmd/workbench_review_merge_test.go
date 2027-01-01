package cmd

import (
	"fmt"
	"os/exec"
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
