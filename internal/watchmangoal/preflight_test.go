package watchmangoal

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// preflightRequest is a start that chooses who merges and who approves, as
// the form sends it on a project without either.
func preflightRequest(wb, target int64) PreflightRequest {
	merge := "all"
	return PreflightRequest{WorkbenchID: wb, TargetID: target, Goal: " ship it ", Criteria: []string{"a"},
		AutoMerge: &merge, Reviews: map[string]string{"design": "me", "spec": "me", "plan": "watchman"}}
}

func armTarget(t *testing.T, d *db.DB, target int64) {
	t.Helper()
	_, err := d.ArmWatchman(db.WatchmanArming{Scope: "target", RefID: target, ArmedAt: testNow, ArmedBy: "cli"})
	require.NoError(t, err)
}

// choices is every stored project choice in one string.
func choices(t *testing.T, d *db.DB) string {
	t.Helper()
	var all string
	require.NoError(t, d.QueryRow(`SELECT COALESCE(group_concat(line, ';'), '') FROM (
		SELECT workbench_id || ' ' || key || '=' || value || ' ' || updated_at AS line
		FROM watchman_project_settings ORDER BY 1)`).Scan(&all))
	return all
}

// Preflight and HandOver on a new session of the same fixture answer the
// same, and Preflight leaves everything as it was.
func TestPreflight_MatchesHandOver(t *testing.T) {
	allReviews := map[string]string{"review_design": "me", "review_spec": "me", "review_plan": "watchman"}
	for name, c := range map[string]struct {
		loose  bool // no target
		change func(t *testing.T, d *db.DB, r *PreflightRequest)
		want   error
		other  bool // refused without an error of its own
	}{
		"success":           {},
		"success, loose":    {loose: true},
		"no goal":           {change: func(_ *testing.T, _ *db.DB, r *PreflightRequest) { r.Goal = "  " }, want: ErrEmpty},
		"no criterion":      {change: func(_ *testing.T, _ *db.DB, r *PreflightRequest) { r.Criteria = []string{" "} }, want: ErrEmpty},
		"criterion repeats": {change: func(_ *testing.T, _ *db.DB, r *PreflightRequest) { r.Criteria = []string{"a", " a "} }, want: ErrDuplicateCriterion},
		"goal with a NUL":   {change: func(_ *testing.T, _ *db.DB, r *PreflightRequest) { r.Goal = "a\x00b" }, other: true},
		"unknown document":  {change: func(_ *testing.T, _ *db.DB, r *PreflightRequest) { r.Reviews["memo"] = "me" }, other: true},
		"unknown merge": {change: func(_ *testing.T, _ *db.DB, r *PreflightRequest) {
			bogus := "bogus"
			r.AutoMerge = &bogus
		}, other: true},
		"goal written since": {change: func(t *testing.T, d *db.DB, r *PreflightRequest) {
			mustSet(t, d, r.TargetID, 0, "b")
		}, want: ErrStale},
		"goal at the revision": {change: func(t *testing.T, d *db.DB, r *PreflightRequest) {
			r.Revision = mustSet(t, d, r.TargetID, 0, "b").Revision
		}},
		"revision without a goal": {change: func(_ *testing.T, _ *db.DB, r *PreflightRequest) { r.Revision = 1 }, want: ErrStale},
		"loose with a revision":   {loose: true, change: func(_ *testing.T, _ *db.DB, r *PreflightRequest) { r.Revision = 1 }, want: ErrStale},
		"no merge choice":         {change: func(_ *testing.T, _ *db.DB, r *PreflightRequest) { r.AutoMerge = nil }, want: ErrAutoMergeUnset},
		"no choice at all":        {change: func(_ *testing.T, _ *db.DB, r *PreflightRequest) { r.AutoMerge, r.Reviews = nil, nil }, want: ErrAutoMergeUnset},
		"no review choice":        {change: func(_ *testing.T, _ *db.DB, r *PreflightRequest) { r.Reviews = nil }, want: ErrReviewsUnset},
		"a review choice lacks":   {change: func(_ *testing.T, _ *db.DB, r *PreflightRequest) { delete(r.Reviews, "plan") }, want: ErrReviewsUnset},
		"review choice changed": {change: func(t *testing.T, d *db.DB, r *PreflightRequest) {
			storeReviews(t, d, r.WorkbenchID, map[string]string{"review_design": "watchman"})
		}, want: ErrReviewsChanged},
		"choices stored": {change: func(t *testing.T, d *db.DB, r *PreflightRequest) {
			storeReviews(t, d, r.WorkbenchID, allReviews)
			storeMerge(t, d, r.WorkbenchID, "off")
			r.AutoMerge, r.Reviews = nil, nil
		}},
		"stored merge is not a conflict": {change: func(t *testing.T, d *db.DB, r *PreflightRequest) {
			storeMerge(t, d, r.WorkbenchID, "off")
		}},
		"armed target, no choices": {change: func(t *testing.T, d *db.DB, r *PreflightRequest) {
			armTarget(t, d, r.TargetID)
			r.AutoMerge, r.Reviews = nil, nil
		}},
		"armed parent, no choices": {change: func(t *testing.T, d *db.DB, r *PreflightRequest) {
			parent := r.TargetID
			armTarget(t, d, parent)
			r.TargetID = newTarget(t, d, r.WorkbenchID, parent)
			r.AutoMerge, r.Reviews = nil, nil
		}},
		"armed child does not cover": {change: func(t *testing.T, d *db.DB, r *PreflightRequest) {
			armTarget(t, d, newTarget(t, d, r.WorkbenchID, r.TargetID))
			r.AutoMerge, r.Reviews = nil, nil
		}, want: ErrAutoMergeUnset},
	} {
		t.Run(name, func(t *testing.T) {
			d, wb := board(t)
			var target int64
			if !c.loose {
				target = newTarget(t, d, wb, 0)
			}
			r := preflightRequest(wb, target)
			if c.change != nil {
				c.change(t, d, &r)
			}
			check := func(err error, who string) {
				t.Helper()
				if c.other {
					require.Error(t, err, who)
					return
				}
				require.ErrorIs(t, err, c.want, who) // a nil want matches nil only
			}

			rows, stored := written(t, d), choices(t, d)
			check(Preflight(context.Background(), d, r), "Preflight")
			assert.Equal(t, rows, written(t, d))
			assert.Equal(t, stored, choices(t, d))

			deps, _ := fakeDeps(d)
			_, err := HandOver(context.Background(), deps, HandOverRequest{SessionID: newSession(t, d, wb, "claude", r.TargetID),
				TargetID: r.TargetID, Goal: r.Goal, Criteria: r.Criteria, Revision: r.Revision,
				AutoMerge: r.AutoMerge, Reviews: r.Reviews, Origin: "owner_phone"})
			check(err, "HandOver")
		})
	}
}

func TestPreflight_WatchmanWorking(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	r := preflightRequest(wb, target)

	newSession(t, d, wb, "claude", target)
	require.NoError(t, Preflight(context.Background(), d, r), "a session without Watchman")

	// Another target's session with Watchman does not count.
	arm(t, d, newSession(t, d, wb, "claude", newTarget(t, d, wb, 0)), "phone")
	require.NoError(t, Preflight(context.Background(), d, r), "another target's session")

	armed := newSession(t, d, wb, "claude", target)
	arm(t, d, armed, "phone")
	require.ErrorIs(t, Preflight(context.Background(), d, r), ErrWatchmanWorking)

	exec(t, d, `UPDATE terminal_sessions SET finished_at = '2026-12-10T08:00:00Z' WHERE id = ?`, armed)
	require.NoError(t, Preflight(context.Background(), d, r), "a finished session")

	armTarget(t, d, target)
	require.ErrorIs(t, Preflight(context.Background(), d, r), ErrWatchmanWorking, "a session armed through its target")
}

func TestPreflight_ReachedGoal(t *testing.T) {
	d, wb := board(t)
	target := newTarget(t, d, wb, 0)
	g := mustSet(t, d, target, 0, "a", "b", "c")
	judge(t, d, g.Criteria[0].ID, "met")
	judge(t, d, g.Criteria[1].ID, "met")
	judge(t, d, g.Criteria[2].ID, "not_met")
	for name, c := range map[string]struct {
		criteria []string
		want     error
	}{
		"all met":     {[]string{"b", " a "}, ErrGoalReached},
		"one new":     {[]string{"a", "b", "d"}, nil},
		"one not met": {[]string{"a", "b", "c"}, nil},
	} {
		r := preflightRequest(wb, target)
		r.Revision, r.Criteria = g.Revision, c.criteria
		require.ErrorIs(t, Preflight(context.Background(), d, r), c.want, name)
	}
}

func TestPreflight_NotFound(t *testing.T) {
	d, wb := board(t)
	other, err := d.CreateWorkbench("acme-web", t.TempDir())
	require.NoError(t, err)
	target := newTarget(t, d, wb, 0)
	for name, r := range map[string]PreflightRequest{
		"no workbench":                preflightRequest(999, 0),
		"no target":                   preflightRequest(wb, 999),
		"a target on another board":   preflightRequest(other, target),
		"a target, but no workbench":  preflightRequest(999, target),
		"a target id below the first": preflightRequest(wb, -1),
	} {
		require.ErrorIs(t, Preflight(context.Background(), d, r), sql.ErrNoRows, name)
	}
}

// A query_only handle refuses a write transaction outright, so a Preflight
// that passes on it opened a read-only one.
func TestPreflight_ReadOnlyTransaction(t *testing.T) {
	d, wb := board(t)
	r := preflightRequest(wb, newTarget(t, d, wb, 0))
	require.NoError(t, d.SetReadOnly())
	_, err := d.Begin()
	require.Error(t, err)
	require.NoError(t, Preflight(context.Background(), d, r))
}
