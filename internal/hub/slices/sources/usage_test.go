package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/claude"
	"watchtower/internal/db"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/planusage"
)

// updateUsageFixture rewrites testdata/usage_tower.json, the usage-tower
// record the Kit's UsageSnapshot decodes (WatchtowerKit UsageSnapshotTests).
var updateUsageFixture = flag.Bool("update", false, "rewrite testdata/usage_tower.json")

// usageNow is the fixture's clock: one minute after the last plan poll.
var usageNow = time.Date(2026, 12, 12, 14, 1, 0, 0, time.UTC)

// openUsageDB is a real watchtower.db in a temporary directory.
func openUsageDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "watchtower.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// seedClaudeUsage stores three Claude polls ten minutes apart through the
// planusage poller (samples, plot and publication proof as in production):
// session 34 → 38 → 42 % (24 %/h, so 100 % comes before the reset in 3 h:
// a drawable will_hit), weekly_all 61 % and weekly_scoped:opus 12 %, flat.
func seedClaudeUsage(t *testing.T, d *db.DB) {
	t.Helper()
	last := usageNow.Add(-time.Minute)
	session := last.Add(3 * time.Hour)
	weekly := last.Add(3 * 24 * time.Hour)
	for i, pct := range []float64{34, 38, 42} {
		at := last.Add(time.Duration(i-2) * 10 * time.Minute)
		snap := claude.UsageSnapshot{Plan: "Max", Windows: []claude.UsageWindow{
			{Key: "session", Label: "5-hour", Group: "session", Percent: pct, ResetsAt: &session},
			{Key: "weekly_all", Label: "Weekly", Group: "weekly", Percent: 61, ResetsAt: &weekly},
			{Key: "weekly_scoped:opus", Label: "Weekly · Opus", Group: "weekly", Percent: 12, ResetsAt: &weekly},
		}}
		p := &planusage.Poller{Store: d, Now: func() time.Time { return at }, Logger: log.New(io.Discard, "", 0),
			Read: func(context.Context) (claude.UsageSnapshot, error) { return snap, nil }}
		if _, err := p.PollOnce(context.Background()); err != nil {
			t.Fatalf("poll %d: %v", i, err)
		}
	}
}

func usageCost(v float64) *float64 { return &v }

// fakeUsageSpend is a three-period spend with made-up numbers.
func fakeUsageSpend(context.Context, time.Time) (UsageSpend, error) {
	period := func(name string, scale float64) UsageSpendPeriod {
		return UsageSpendPeriod{Period: name, CostUSD: usageCost(3.20 * scale), Tokens: int64(1_200_000 * scale), Calls: int64(214 * scale),
			Watchtower: usageCost(1.10 * scale), OwnAutomations: usageCost(0.40 * scale), Chats: usageCost(1.20 * scale), Workbenches: usageCost(0.50 * scale)}
	}
	week := period("7d", 4)
	week.CostIsEstimate = true
	month := period("30d", 16)
	month.CostIsLowerBound = true
	return UsageSpend{LedgerSince: time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC), Periods: []UsageSpendPeriod{period("today", 1), week, month}}, nil
}

func newUsageTestSource(d *db.DB, o UsageOptions) hubslices.Source {
	o.DB = d
	if o.Now == nil {
		o.Now = func() time.Time { return usageNow }
	}
	return Usage(o)
}

// usageItem is the source's single item, checked for kind and id.
func usageItem(t *testing.T, s hubslices.Source) []byte {
	t.Helper()
	if s.Kind() != hubslices.KindUsage {
		t.Fatalf("kind %q", s.Kind())
	}
	items, err := s.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != "tower" {
		t.Fatalf("items %+v, want one item tower", items)
	}
	return items[0].Payload
}

func decodeUsage(t *testing.T, b []byte) usagePayload {
	t.Helper()
	var p usagePayload
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return p
}

func usagePlanOf(t *testing.T, p usagePayload, provider string) usagePlan {
	t.Helper()
	for _, pl := range p.Plans {
		if pl.Provider == provider {
			return pl
		}
	}
	t.Fatalf("no %s plan in %+v", provider, p.Plans)
	return usagePlan{}
}

func TestUsageSourcePayloadMatchesFixture(t *testing.T) {
	d := openUsageDB(t)
	seedClaudeUsage(t, d)
	got := usageItem(t, newUsageTestSource(d, UsageOptions{Spend: fakeUsageSpend}))
	const golden = "testdata/usage_tower.json"
	if *updateUsageFixture {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if !bytes.Equal(want, got) {
		t.Errorf("%s is stale (run with -update):\n%s", golden, got)
	}
	p := decodeUsage(t, got)
	if p.Schema != 1 || !p.PlansEnabled || p.SpendError != "" || p.Spend == nil || len(p.Spend.Periods) != 3 {
		t.Fatalf("payload %s", got)
	}
	if len(p.Plans) != 2 || p.Plans[0].Provider != "claude" || p.Plans[1].Provider != "codex" {
		t.Fatalf("plans %+v", p.Plans)
	}
	c := p.Plans[0]
	if c.State != "ok" || c.Plan != "Max" || c.FetchedAt == nil || len(c.Limits) != 3 || c.LimitsMore != 0 {
		t.Fatalf("claude %+v", c)
	}
	s := c.Limits[0]
	if s.Key != "session" || s.Percent != 42 || !s.Primary || s.ProjectionState != "will_hit" || s.HitAt == nil ||
		s.WindowMins == nil || *s.WindowMins != 300 || s.ResetsAt == nil {
		t.Fatalf("session %+v", s)
	}
	if w := c.Limits[1]; w.Key != "weekly_all" || w.Percent != 61 || !w.Primary {
		t.Fatalf("weekly %+v", w)
	}
	if o := c.Limits[2]; o.Key != "weekly_scoped:opus" || o.Percent != 12 || o.Primary {
		t.Fatalf("opus %+v", o)
	}
	for _, banned := range []string{"last_error", "breakdown", "rate_per_hour", "line", "\"stale\""} {
		if bytes.Contains(got, []byte(banned)) {
			t.Errorf("the payload carries %s: %s", banned, got)
		}
	}
}

func TestUsageSpendFailureKeepsPlans(t *testing.T) {
	d := openUsageDB(t)
	seedClaudeUsage(t, d)
	spend := func(context.Context, time.Time) (UsageSpend, error) {
		return UsageSpend{}, errors.New("agentlog.db: /Users/someone/secret path unreadable")
	}
	got := usageItem(t, newUsageTestSource(d, UsageOptions{Spend: spend}))
	if !bytes.Contains(got, []byte(`"spend":null`)) || !bytes.Contains(got, []byte(`"spend_error":"failed"`)) {
		t.Fatalf("payload %s", got)
	}
	if bytes.Contains(got, []byte("secret")) || bytes.Contains(got, []byte("agentlog")) {
		t.Fatalf("the error text is published: %s", got)
	}
	if c := usagePlanOf(t, decodeUsage(t, got), "claude"); c.State != "ok" || len(c.Limits) != 3 {
		t.Fatalf("claude %+v", c)
	}
}

func TestUsageNilSpendIsUnavailable(t *testing.T) {
	got := usageItem(t, newUsageTestSource(openUsageDB(t), UsageOptions{}))
	if !bytes.Contains(got, []byte(`"spend":null`)) || !bytes.Contains(got, []byte(`"spend_error":"unavailable"`)) {
		t.Fatalf("payload %s", got)
	}
}

func TestUsagePlanReadFailureIsPerProvider(t *testing.T) {
	d := openUsageDB(t)
	seedClaudeUsage(t, d)
	exec(t, d, `DROP TABLE codex_plan_usage_status`)
	p := decodeUsage(t, usageItem(t, newUsageTestSource(d, UsageOptions{Spend: fakeUsageSpend})))
	if x := usagePlanOf(t, p, "codex"); x.State != "error" || x.Reason != "storage" || len(x.Limits) != 0 {
		t.Fatalf("codex %+v", x)
	}
	if c := usagePlanOf(t, p, "claude"); c.State != "ok" || len(c.Limits) != 3 {
		t.Fatalf("claude %+v", c)
	}
	if p.Spend == nil || p.SpendError != "" {
		t.Fatalf("spend %+v %q", p.Spend, p.SpendError)
	}
}

func TestUsagePlansOffStillPublishesSpend(t *testing.T) {
	d := openUsageDB(t)
	seedClaudeUsage(t, d)
	off := func() (bool, error) { return false, nil }
	p := decodeUsage(t, usageItem(t, newUsageTestSource(d, UsageOptions{PlansEnabled: off, Spend: fakeUsageSpend})))
	if p.PlansEnabled {
		t.Fatal("plans_enabled = true")
	}
	if c := usagePlanOf(t, p, "claude"); c.State != "off" {
		t.Fatalf("claude %+v", c)
	}
	if x := usagePlanOf(t, p, "codex"); x.State != "unavailable" || x.Reason != "not_fetched" {
		t.Fatalf("codex without a row %+v", x)
	}
	if p.Spend == nil || len(p.Spend.Periods) != 3 {
		t.Fatalf("spend %+v", p.Spend)
	}
}

func TestUsageNoStatusRowIsNotFetched(t *testing.T) {
	p := decodeUsage(t, usageItem(t, newUsageTestSource(openUsageDB(t), UsageOptions{Spend: fakeUsageSpend})))
	for _, provider := range []string{"claude", "codex"} {
		pl := usagePlanOf(t, p, provider)
		if pl.State != "unavailable" || pl.Reason != "not_fetched" || pl.FetchedAt != nil || pl.Limits == nil || len(pl.Limits) != 0 {
			t.Errorf("%s %+v", provider, pl)
		}
	}
}

func TestUsagePlansEnabledErrorReadsAsOn(t *testing.T) {
	d := openUsageDB(t)
	seedClaudeUsage(t, d)
	broken := func() (bool, error) { return false, errors.New("config: unreadable") }
	p := decodeUsage(t, usageItem(t, newUsageTestSource(d, UsageOptions{PlansEnabled: broken, Spend: fakeUsageSpend})))
	if !p.PlansEnabled {
		t.Fatal("a config read failure reads as plans off")
	}
	if c := usagePlanOf(t, p, "claude"); c.State != "ok" || len(c.Limits) != 3 {
		t.Fatalf("claude %+v", c)
	}
}

func TestUsagePayloadIsCapped(t *testing.T) {
	d := openUsageDB(t)
	long := strings.Repeat("L", 120)
	reset := usageNow.Add(time.Hour)
	var limits []planusage.WindowLimit
	for i := range 25 {
		label := fmt.Sprintf("Window %d", i)
		if i == 0 {
			label = long
		}
		limits = append(limits, planusage.WindowLimit{Key: fmt.Sprintf("weekly_scoped:m%02d", i), Label: label, Group: "weekly",
			Percent: float64(i), ResetsAt: &reset, Projection: planusage.Projection{State: "idle"}})
	}
	raw, err := json.Marshal(limits)
	if err != nil {
		t.Fatal(err)
	}
	fetched := usageNow.Add(-time.Minute)
	if err := d.UpsertPlanUsageStatus(db.PlanUsageStatus{State: "ok", Plan: long, FetchedAt: &fetched, LimitsJSON: string(raw),
		BreakdownJSON: "[]", PlotJSON: "{}", UpdatedAt: fetched}); err != nil {
		t.Fatal(err)
	}
	got := usageItem(t, newUsageTestSource(d, UsageOptions{Spend: fakeUsageSpend}))
	c := usagePlanOf(t, decodeUsage(t, got), "claude")
	if len(c.Limits) != 20 || c.LimitsMore != 5 {
		t.Fatalf("%d limits, %d more", len(c.Limits), c.LimitsMore)
	}
	first := c.Limits[0]
	if n := len([]rune(first.Label)); n != 80 || first.LabelClipped == nil || !*first.LabelClipped {
		t.Fatalf("label %d runes, clipped %v", n, first.LabelClipped)
	}
	if c.Limits[1].LabelClipped != nil {
		t.Fatalf("a short label is flagged: %+v", c.Limits[1])
	}
	if n := len([]rune(c.Plan)); n != 80 || c.PlanClipped == nil || !*c.PlanClipped {
		t.Fatalf("plan %d runes, clipped %v", n, c.PlanClipped)
	}
	if !bytes.Contains(got, []byte(`"label_clipped":true`)) || !bytes.Contains(got, []byte(`"plan_clipped":true`)) {
		t.Fatalf("payload %s", got)
	}
}

func TestUsageSourceThrottlesRebuilds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := openUsageDB(t)
		calls := 0
		spend := func(ctx context.Context, now time.Time) (UsageSpend, error) {
			calls++
			return fakeUsageSpend(ctx, now)
		}
		src := Usage(UsageOptions{DB: d, Spend: spend, Now: time.Now})
		start := time.Now()
		for i := range 5 {
			if _, err := src.Items(context.Background()); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Until(start.Add(time.Duration(i+1) * 59 * time.Second / 5)))
		}
		if calls != 1 {
			t.Fatalf("%d spend builds within 59 s", calls)
		}
		time.Sleep(time.Until(start.Add(61 * time.Second)))
		if _, err := src.Items(context.Background()); err != nil {
			t.Fatal(err)
		}
		if calls != 2 {
			t.Fatalf("%d spend builds after 61 s", calls)
		}
	})
}

// A build whose context is cancelled half-way (the hub stopping) returns an
// error, so the publisher keeps the old record, and caches nothing: the
// next Items builds anew instead of serving a "failed" spend for a minute.
func TestUsageSourceCancelledBuildIsNotCached(t *testing.T) {
	d := openUsageDB(t)
	calls := 0
	ctx, cancel := context.WithCancel(context.Background())
	spend := func(c context.Context, now time.Time) (UsageSpend, error) {
		calls++
		if calls == 1 {
			cancel()
			return UsageSpend{}, c.Err()
		}
		return fakeUsageSpend(c, now)
	}
	src := newUsageTestSource(d, UsageOptions{Spend: spend})
	if _, err := src.Items(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled build = %v", err)
	}
	if p := decodeUsage(t, usageItem(t, src)); p.Spend == nil || calls != 2 {
		t.Fatalf("after the cancelled build: spend %+v, %d builds", p.Spend, calls)
	}
}

func TestUsageSourceRebuildsAfterRestart(t *testing.T) {
	d := openUsageDB(t)
	seedClaudeUsage(t, d)
	calls := 0
	spend := func(ctx context.Context, now time.Time) (UsageSpend, error) {
		calls++
		return fakeUsageSpend(ctx, now)
	}
	first := usageItem(t, newUsageTestSource(d, UsageOptions{Spend: spend}))
	second := usageItem(t, newUsageTestSource(d, UsageOptions{Spend: spend}))
	if !bytes.Equal(first, second) {
		t.Fatalf("payloads differ:\n%s\n%s", first, second)
	}
	if calls != 2 {
		t.Fatalf("the restarted source served %d builds, want its own", calls)
	}
}
