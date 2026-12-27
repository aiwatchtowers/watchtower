package conformance

import (
	"encoding/json"
	"path/filepath"

	"watchtower/internal/harness"
)

// PlanUsageReplayer is how a module with the PlanUsage facet turns its
// provider's recorded plan-usage answer into the buckets ReadPlanUsage
// returns, without running the provider's binary. The suite finds it by
// type assertion.
type PlanUsageReplayer interface {
	ReplayPlanUsage(recorded []byte) ([]harness.UsageBucket, error)
}

// planUsageCell is the one plan-usage cell. A module without the facet may
// declare it in Caps.Unsupported, which keeps it in the row with the reason.
const planUsageCell = "planusage/buckets"

// planUsageCells: cell planusage/buckets, the recorded answer
// planusage/recorded.json reads into at least one bucket with a limit,
// pinned by planusage/buckets.golden.json.
func planUsageCells(h harness.Harness, fx Fixtures) ([]cell, []golden) {
	c := cell{id: planUsageCell}
	replay, ok := harness.As[PlanUsageReplayer](h)
	if !ok {
		c.status = "the module has no ReplayPlanUsage (conformance.PlanUsageReplayer)"
		return []cell{c}, nil
	}
	raw, missing := readFixture(fx, "planusage/recorded.json")
	if missing != "" {
		c.status = missing
		return []cell{c}, nil
	}
	buckets, err := replay.ReplayPlanUsage(raw)
	switch {
	case err != nil:
		c.status = "the recorded answer does not read: " + err.Error()
		return []cell{c}, nil
	case len(buckets) == 0:
		c.status = "the recorded answer reads into no bucket"
		return []cell{c}, nil
	}
	for _, b := range buckets {
		if b.ID == "" || b.Limit <= 0 || b.Used < 0 {
			c.status = "a bucket has no id, no limit or a negative use: " + b.ID
			return []cell{c}, nil
		}
	}
	out, err := json.MarshalIndent(buckets, "", "  ")
	if err != nil {
		c.status = err.Error()
		return []cell{c}, nil
	}
	c.status = statusPass
	return []cell{c}, []golden{{path: filepath.Join(fx.Dir, "planusage", "buckets.golden.json"), got: append(out, '\n')}}
}
