package transporttest

import (
	"errors"
	"slices"
	"testing"
	"time"

	"watchtower/internal/chat"
	"watchtower/internal/llmusage"
	"watchtower/internal/providers"
)

// limitCell is a cell whose transport failed with category after rows
// recorded calls, built by hand: the assertion is under test, not a transport.
func limitCell(a *Adapter, level Level, category providers.ErrorCategory, reset time.Time, rows int) *Cell {
	err := &providers.Failure{Provider: a.Provider, Category: category, ResetAt: reset, Cause: errors.New(markOwner)}
	o := &Outcome{Err: err}
	if level == LevelChat {
		o.Events = []chat.Event{{Type: chat.EventError, TurnID: "t1", Code: chat.CodeRateLimit, Message: markOwner, Cause: err}}
	}
	for range rows {
		o.Calls = append(o.Calls, llmusage.Call{Provider: a.Provider, Model: fakeModel})
	}
	return &Cell{A: a, Level: level, Supported: a.Caps.Quota, O: o}
}

// TestQuotaWithoutPlan_Declared: the declaration moves only its own
// transport. A row without it still has to answer a rate limit, a row with
// it a quota, and neither may name a reset time.
func TestQuotaWithoutPlan_Declared(t *testing.T) {
	var declared []string
	for _, a := range adapters {
		if a.QuotaWithoutPlan {
			declared = append(declared, a.Name)
			if a.Caps.Quota {
				t.Errorf("%s declares QuotaWithoutPlan and Caps.Quota", a.Name)
			}
		}
		if a.Caps.Quota {
			continue
		}
		right, wrong := providers.RateLimit, providers.Quota
		if a.QuotaWithoutPlan {
			right, wrong = wrong, right
		}
		for _, level := range a.levels() {
			if level == LevelSession {
				continue
			}
			if err := assertQuota(limitCell(a, level, right, time.Time{}, 1)); err != nil {
				t.Errorf("%s/%s: %s refused: %v", a.Name, level, right, err)
			}
			if assertQuota(limitCell(a, level, wrong, time.Time{}, 1)) == nil {
				t.Errorf("%s/%s: %s accepted", a.Name, level, wrong)
			}
			if assertQuota(limitCell(a, level, right, time.Unix(1700003600, 0), 1)) == nil {
				t.Errorf("%s/%s: a reset time accepted", a.Name, level)
			}
			for _, rows := range []int{0, 2} {
				if assertQuota(limitCell(a, level, right, time.Time{}, rows)) == nil {
					t.Errorf("%s/%s: %d ledger rows accepted", a.Name, level, rows)
				}
			}
		}
	}
	slices.Sort(declared)
	if want := []string{"agy", "opencode"}; !slices.Equal(declared, want) {
		t.Errorf("transports declaring QuotaWithoutPlan: %v, want %v", declared, want)
	}
}

// TestNoRowWithoutResult_Declared: only the declared transport's chat may
// (and must) leave no ledger row when its turn ends without a result; every
// other one, warm or not, records exactly one failed call.
func TestNoRowWithoutResult_Declared(t *testing.T) {
	declared := 0
	for _, a := range adapters {
		if a.NoRowWithoutResult {
			declared++
		}
		for _, level := range a.levels() {
			if level == LevelSession {
				continue
			}
			want := 1
			if a.NoRowWithoutResult && level == LevelChat {
				want = 0
			}
			for rows := range 3 {
				err := assertNoCompletion(limitCell(a, level, providers.InvalidOutput, time.Time{}, rows))
				if (err == nil) != (rows == want) {
					t.Errorf("%s/%s: %d ledger rows: %v, want %d", a.Name, level, rows, err, want)
				}
			}
		}
	}
	if declared != 1 {
		t.Errorf("%d transports declare NoRowWithoutResult, want 1", declared)
	}
}
