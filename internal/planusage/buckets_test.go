package planusage

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness"
)

const week = 7 * 24 * time.Hour

func weeklyBucket(used float64) harness.UsageBucket {
	return harness.UsageBucket{ID: "acme:weekly", Label: "Weekly", Used: used, Limit: 100, ResetsAt: at(10, 0).Add(48 * time.Hour), Window: week}
}

func fiveHourBucket(used float64) harness.UsageBucket {
	return harness.UsageBucket{ID: "acme:5h", Label: "5 hours", Used: used, Limit: 100, ResetsAt: at(12, 0), Window: 5 * time.Hour}
}

func TestUsageFromBuckets(t *testing.T) {
	month := harness.UsageBucket{ID: "acme:monthly", Label: "monthly", Used: 30, Limit: 40}
	u, err := usageFromBuckets([]harness.UsageBucket{fiveHourBucket(120), weeklyBucket(43), month})
	require.NoError(t, err)
	require.Len(t, u.Limits, 3)
	assert.Equal(t, []string{"session", "weekly", ""}, []string{u.Limits[0].Group, u.Limits[1].Group, u.Limits[2].Group})
	assert.Equal(t, []float64{100, 43, 75}, []float64{u.Limits[0].Percent, u.Limits[1].Percent, u.Limits[2].Percent})
	assert.True(t, u.Limits[1].ResetsAt.Equal(at(10, 0).Add(48*time.Hour)))
	assert.Nil(t, u.Limits[2].ResetsAt, "an unknown reset is not the zero time")

	bad := map[string][]harness.UsageBucket{
		"none":      nil,
		"no id":     {{Label: "x", Used: 1, Limit: 100}},
		"twice":     {weeklyBucket(1), weeklyBucket(2)},
		"no limit":  {weeklyBucket(1), {ID: "acme:x", Used: 1}},
		"NaN":       {{ID: "acme:x", Used: math.NaN(), Limit: 100}},
		"endless":   {{ID: "acme:x", Used: 1, Limit: math.Inf(1)}},
		"below nil": {{ID: "acme:x", Used: 1, Limit: -1}},
	}
	for name, buckets := range bad {
		_, err := usageFromBuckets(buckets)
		assert.Error(t, err, name)
	}
}

// acme is a harness with a plan-usage reader; calls to anything else fail.
type acme struct {
	harness.Harness
	quota, hasUsage bool
}

func (acme) ID() harness.ID       { return "acme" }
func (acme) Info() harness.Info   { return harness.Info{ProductName: "Acme CLI"} }
func (a acme) Caps() harness.Caps { return harness.Caps{Quota: a.quota} }
func (acme) ReadPlanUsage(context.Context, harness.Env) ([]harness.UsageBucket, error) {
	return nil, nil
}
func (a acme) Presentation() harness.Presentation {
	return harness.Presentation{PlanUsage: harness.PlanUsageCopy{HasUsage: a.hasUsage, Title: "Acme", Optional: true}}
}

func newBucketPoller(t *testing.T, read func(context.Context) ([]harness.UsageBucket, error)) (*Poller, *db.DB) {
	d, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { d.Close() })
	return &Poller{Store: d.PlanUsageOf("acme"), ReadBuckets: read, ErrorPrefix: "Acme usage",
		Now: func() time.Time { return at(10, 0) }, Logger: log.New(io.Discard, "", 0)}, d
}

// The weekly window may be the only one an account has.
func TestPollOnce_BucketsStoreTheModulesRows(t *testing.T) {
	for name, buckets := range map[string][]harness.UsageBucket{
		"two windows":  {fiveHourBucket(65), weeklyBucket(40)},
		"weekly alone": {weeklyBucket(43)},
	} {
		t.Run(name, func(t *testing.T) {
			p, d := newBucketPoller(t, func(context.Context) ([]harness.UsageBucket, error) { return buckets, nil })
			next, err := p.PollOnce(context.Background())
			require.NoError(t, err)
			assert.Equal(t, PollInterval, next)
			st, err := d.PlanUsageOf("acme").GetPlanUsageStatusContext(context.Background())
			require.NoError(t, err)
			assert.Equal(t, "ok", st.State)
			var limits []Limit
			require.NoError(t, json.Unmarshal([]byte(st.LimitsJSON), &limits))
			require.Len(t, limits, len(buckets), "no row for a window the account lacks")
			for i, b := range buckets {
				assert.Equal(t, b.ID, limits[i].Key)
				assert.Equal(t, b.Used, limits[i].Percent)
			}
			own, err := d.GetPlanUsageStatus()
			require.NoError(t, err)
			assert.Nil(t, own, "another provider's row is untouched")
		})
	}
}

// Every failure keeps the last numbers and backs off, format from the
// module's error and from buckets that cannot be read alike; the next good
// poll recovers.
func TestPollOnce_BucketFailuresKeepLastNumbers(t *testing.T) {
	for name, fail := range map[string]func() ([]harness.UsageBucket, error){
		"timeout": func() ([]harness.UsageBucket, error) { return nil, &OperationError{Code: CodeTimeout} },
		"failed":  func() ([]harness.UsageBucket, error) { return nil, &OperationError{Code: CodeFailed} },
		"format":  func() ([]harness.UsageBucket, error) { return nil, &OperationError{Code: CodeFormat} },
		"empty":   func() ([]harness.UsageBucket, error) { return nil, nil },
	} {
		t.Run(name, func(t *testing.T) {
			want := name
			if name == "empty" {
				want = CodeFormat
			}
			good := func() ([]harness.UsageBucket, error) { return []harness.UsageBucket{weeklyBucket(43)}, nil }
			next := good
			p, d := newBucketPoller(t, func(context.Context) ([]harness.UsageBucket, error) { return next() })
			_, err := p.PollOnce(context.Background())
			require.NoError(t, err)
			next = fail
			var delays []time.Duration
			for range 5 {
				delay, err := p.PollOnce(context.Background())
				require.Equal(t, want, ErrorCode(err))
				delays = append(delays, delay)
			}
			assert.Equal(t, []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute, 30 * time.Minute}, delays)
			rows := d.PlanUsageOf("acme")
			st, err := rows.GetPlanUsageStatusContext(context.Background())
			require.NoError(t, err)
			assert.Equal(t, "error", st.State)
			assert.Equal(t, want, st.Reason)
			assert.Equal(t, "Acme usage: "+want, st.LastError)
			assert.Contains(t, st.LimitsJSON, "acme:weekly")

			// A new poller, as after a restart, takes over the stored row.
			next = good
			again := &Poller{Store: rows, ReadBuckets: p.ReadBuckets, Now: p.Now}
			_, err = again.PollOnce(context.Background())
			require.NoError(t, err)
			st, err = rows.GetPlanUsageStatusContext(context.Background())
			require.NoError(t, err)
			assert.Equal(t, "ok", st.State)
		})
	}
}

// moduleSource is a source of the registry; its conditions are the caps, the
// facet and the presentation row together.
func TestModuleSource(t *testing.T) {
	src, ok := moduleSource(acme{quota: true, hasUsage: true})
	require.True(t, ok)
	assert.Equal(t, "Acme", src.title)
	assert.Equal(t, "Acme CLI", src.tool)
	assert.True(t, src.optional)
	_, ok = moduleSource(acme{hasUsage: true})
	assert.False(t, ok, "no quota capability")
	_, ok = moduleSource(acme{quota: true})
	assert.False(t, ok, "no plan-usage presentation")
}
