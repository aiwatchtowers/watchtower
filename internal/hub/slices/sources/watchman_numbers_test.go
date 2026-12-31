package sources

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/watchmangoal"
)

// longPlan is a goal of 65 tasks with ids 1001 to 1065, five more than the
// phone gets. The first `merged` of them are merged.
func longPlan(merged int, criteria ...watchmangoal.CriterionProgress) watchmangoal.Progress {
	p := watchmangoal.Progress{TargetID: 1, Tasks: 65, Merged: merged, Total: len(criteria), Criteria: criteria}
	for n := 1; n <= 65; n++ {
		stage := "plan"
		if n <= merged {
			stage = "merged"
		}
		p.Items = append(p.Items, watchmangoal.TaskProgress{TargetID: int64(1000 + n), Title: fmt.Sprintf("Task %d", n), Stage: stage})
	}
	return p
}

// A task and what a criterion waits for keep the numbers of the whole plan,
// the Mac's, when the phone's list is cut: at its end, and of merged tasks
// before it.
func TestPhoneProgress_NumbersAreOfTheWholePlan(t *testing.T) {
	waits := watchmangoal.CriterionProgress{ID: 7, Tasks: 3, WaitsFor: []int64{1003, 1061, 1999}}
	numbers := func(p *watchmanProgress) (out []int) {
		for _, it := range p.Items {
			require.Equal(t, int64(1000+it.Number), it.TargetID)
			out = append(out, it.Number)
		}
		return out
	}

	atTheEnd := phoneProgress(longPlan(0, waits), time.Now())
	got := numbers(atTheEnd)
	assert.Equal(t, []int{len(got), 1, 60}, []int{watchmanTasksMax, got[0], got[len(got)-1]})
	assert.Equal(t, []int{3, 61}, atTheEnd.Criteria[0].WaitsForNumbers, "61 is not in the list; 1999 is no task of the plan")
	assert.Equal(t, waits.WaitsFor, atTheEnd.Criteria[0].WaitsFor)

	waits.WaitsFor = []int64{1062}
	merged := phoneProgress(longPlan(2, waits, watchmangoal.CriterionProgress{ID: 8}), time.Now())
	got = numbers(merged)
	assert.Equal(t, []int{3, 62}, []int{got[0], got[len(got)-1]}, "two merged tasks left first")
	assert.Equal(t, []int{62}, merged.Criteria[0].WaitsForNumbers)
	assert.Equal(t, []int{}, merged.Criteria[1].WaitsForNumbers, "none is a list, not null")
}

// The progress is dropped whole when a record is over its budget, so a full
// list with the numbers has to fit: 60 tasks with titles at their cap, and a
// criterion that waits for every task of the plan.
func TestEncodeWatchmanSession_AFullPlanWithItsNumbersFits(t *testing.T) {
	var ids []int64
	for n := 1; n <= 65; n++ {
		ids = append(ids, int64(1000+n))
	}
	var criteria []watchmangoal.CriterionProgress
	for c := range 12 {
		criteria = append(criteria, watchmangoal.CriterionProgress{ID: int64(c + 1), Tasks: 65, WaitsFor: ids})
	}
	plan := longPlan(0, criteria...)
	for i := range plan.Items {
		plan.Items[i].Title = strings.Repeat("ё", watchmanEvidenceLimit)
	}
	b, err := encodeWatchmanSession(watchmanSessionPayload{SessionID: 7, Progress: phoneProgress(plan, time.Now())})
	require.NoError(t, err)
	t.Logf("%d of %d bytes", len(b), watchmanRecordBudget)
	assert.LessOrEqual(t, len(b), watchmanRecordBudget)
	for _, part := range []string{`"number":60`, `"waits_for_numbers":[1,2,`} {
		assert.True(t, strings.Contains(string(b), part), part)
	}
}
