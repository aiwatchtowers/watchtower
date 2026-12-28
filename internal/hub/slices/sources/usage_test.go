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
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/harness/claude"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/wire"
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
// Its windows follow now in UTC: today from midnight to the next one, 7d and
// 30d back from now.
func fakeUsageSpend(_ context.Context, now time.Time) (UsageSpend, error) {
	period := func(name string, scale float64, start, end time.Time) UsageSpendPeriod {
		return UsageSpendPeriod{Period: name, CostUSD: usageCost(3.20 * scale), Tokens: int64(1_200_000 * scale), Calls: int64(214 * scale),
			Watchtower: usageCost(1.10 * scale), OwnAutomations: usageCost(0.40 * scale), Chats: usageCost(1.20 * scale), Workbenches: usageCost(0.50 * scale),
			Start: wire.Time{Time: start.UTC()}, End: wire.Time{Time: end.UTC()}}
	}
	midnight := now.UTC().Truncate(24 * time.Hour)
	today := period("today", 1, midnight, midnight.Add(24*time.Hour))
	week := period("7d", 4, now.Add(-7*24*time.Hour), now)
	week.CostIsEstimate = true
	month := period("30d", 16, now.Add(-30*24*time.Hour), now)
	month.CostIsLowerBound = true
	return UsageSpend{LedgerSince: time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC), Periods: []UsageSpendPeriod{today, week, month}}, nil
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
	// agy was never read here, so it has no entry (TestUsageOptionalPlan…).
	if len(p.Plans) != 2 || p.Plans[0].Provider != "claude" || p.Plans[1].Provider != "codex" {
		t.Fatalf("plans %+v", p.Plans)
	}
	if p.Plans[0].Title != "Claude" || p.Plans[0].Tool != "Claude Code" || p.Plans[1].Title != "Codex" || p.Plans[1].Tool != "Codex" {
		t.Fatalf("plan titles/tools %+v", p.Plans)
	}
	if today := p.Spend.Periods[0]; today.Start.After(p.GeneratedAt.Time) || !p.GeneratedAt.Before(today.End.Time) {
		t.Fatalf("today [%v, %v) does not hold generated_at %v", today.Start, today.End, p.GeneratedAt)
	}
	for _, sp := range p.Spend.Periods[1:] {
		if !sp.End.Equal(p.GeneratedAt.Time) || !sp.Start.Before(sp.End.Time) {
			t.Fatalf("%s [%v, %v), generated_at %v", sp.Period, sp.Start, sp.End, p.GeneratedAt)
		}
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
		return UsageSpend{}, errors.New("agentlog.db: secret-path-xyz unreadable")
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
	// One table holds every provider (00264): a codex row that cannot be read
	// fails codex alone.
	exec(t, d, `INSERT OR REPLACE INTO plan_usage_status (provider, state, updated_at) VALUES ('codex', 'ok', 'not a time')`)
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

// An optional plan that was never read is left out, whatever stops it: most
// owners do not have it. Once read it stays through a later failure, and a
// row that cannot be read is an error, not a missing plan.
func TestUsageOptionalPlanOnlyOnceRead(t *testing.T) {
	const fetched = "2026-12-12T13:00:00Z"
	for _, tc := range []struct {
		name, state, reason string
		fetchedAt           any
		updatedAt           string
		want                string // the entry's state; "" for no entry
	}{
		{"no cli", "unavailable", "cli_missing", nil, fetched, ""},
		{"signed out", "error", "failed", nil, fetched, ""},
		{"switched off", "disabled", "", nil, fetched, ""},
		{"read", "ok", "", fetched, fetched, "ok"},
		{"failed after a reading", "error", "failed", fetched, fetched, "error"},
		{"unreadable row", "ok", "", nil, "not a time", "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := openUsageDB(t)
			exec(t, d, `INSERT INTO plan_usage_status (provider, state, reason, fetched_at, updated_at) VALUES ('agy', ?, ?, ?, ?)`,
				tc.state, tc.reason, tc.fetchedAt, tc.updatedAt)
			p := decodeUsage(t, usageItem(t, newUsageTestSource(d, UsageOptions{Spend: fakeUsageSpend})))
			if tc.want == "" {
				if len(p.Plans) != 2 {
					t.Fatalf("plans %+v, want Claude and Codex", p.Plans)
				}
				return
			}
			if len(p.Plans) != 3 || p.Plans[2].Provider != "agy" {
				t.Fatalf("plans %+v, want agy last", p.Plans)
			}
			if a := p.Plans[2]; a.State != tc.want || a.Title != "Antigravity" || a.Tool == "" {
				t.Fatalf("agy %+v", a)
			}
		})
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

// The cap keeps the most restrictive limits: the 100 % window stored last
// survives, the kept ones stay in stored order, and an oversized key, label
// and plan are clipped with their flags.
func TestUsagePayloadIsCapped(t *testing.T) {
	d := openUsageDB(t)
	long := strings.Repeat("L", 120)
	longKey := "weekly_scoped:" + strings.Repeat("k", 120)
	reset := usageNow.Add(time.Hour)
	var limits []planusage.WindowLimit
	for i := range 25 {
		key, label, percent := fmt.Sprintf("weekly_scoped:m%02d", i), fmt.Sprintf("Window %d", i), 50.0
		if i == 0 {
			key, label = longKey, long
		}
		if i == 24 {
			percent = 100
		}
		limits = append(limits, planusage.WindowLimit{Key: key, Label: label, Group: "weekly",
			Percent: percent, ResetsAt: &reset, Projection: planusage.Projection{State: "idle"}})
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
	if last := c.Limits[19]; last.Key != "weekly_scoped:m24" || last.Percent != 100 {
		t.Fatalf("the 100 %% limit was dropped: last kept %+v", last)
	}
	for i := 1; i < 19; i++ {
		if want := fmt.Sprintf("weekly_scoped:m%02d", i); c.Limits[i].Key != want {
			t.Fatalf("limit %d = %s, want %s (stored order)", i, c.Limits[i].Key, want)
		}
	}
	first := c.Limits[0]
	if n := len([]rune(first.Label)); n != 80 || first.LabelClipped == nil || !*first.LabelClipped {
		t.Fatalf("label %d runes, clipped %v", n, first.LabelClipped)
	}
	if n := len([]rune(first.Key)); n != 80 || first.KeyClipped == nil || !*first.KeyClipped || first.Key[71] != '~' {
		t.Fatalf("key %q (%d runes), clipped %v", first.Key, n, first.KeyClipped)
	}
	if c.Limits[1].LabelClipped != nil || c.Limits[1].KeyClipped != nil {
		t.Fatalf("a short label or key is flagged: %+v", c.Limits[1])
	}
	if n := len([]rune(c.Plan)); n != 80 || c.PlanClipped == nil || !*c.PlanClipped {
		t.Fatalf("plan %d runes, clipped %v", n, c.PlanClipped)
	}
	for _, flag := range []string{`"label_clipped":true`, `"key_clipped":true`, `"plan_clipped":true`} {
		if !bytes.Contains(got, []byte(flag)) {
			t.Fatalf("no %s in %s", flag, got)
		}
	}
}

// Primary windows survive the cap whatever their percent.
func TestUsageCapKeepsPrimaryWindows(t *testing.T) {
	var limits []planusage.PublicLimit
	for i := range 22 {
		limits = append(limits, planusage.PublicLimit{Key: fmt.Sprintf("weekly_scoped:m%02d", i), Percent: 90})
	}
	limits = append(limits, planusage.PublicLimit{Key: "session", Percent: 1}, planusage.PublicLimit{Key: "weekly_all", Percent: 2})
	kept, more := keepMostRestrictive(limits, maxUsageLimits)
	if len(kept) != 20 || more == nil || *more != 4 {
		t.Fatalf("%d kept, more %v", len(kept), more)
	}
	if kept[18].Key != "session" || kept[19].Key != "weekly_all" {
		t.Fatalf("primary windows dropped or moved: %s, %s", kept[18].Key, kept[19].Key)
	}
	// A reached window and a drawable will_hit one outrank 19 windows at
	// 90 %; an undrawn will_hit counts for nothing.
	soon, later := usageNow.Add(time.Hour), usageNow.Add(5*time.Hour)
	willHit := func(key string, percent float64, at time.Time) planusage.PublicLimit {
		return planusage.PublicLimit{Key: key, Percent: percent,
			Projection: planusage.PublicProjection{State: "will_hit", Drawable: true, HitAt: &at}}
	}
	var many []planusage.PublicLimit
	for i := range 19 {
		many = append(many, planusage.PublicLimit{Key: fmt.Sprintf("weekly_scoped:h%02d", i), Percent: 90})
	}
	many = append(many,
		willHit("weekly_scoped:late", 80, later),
		willHit("weekly_scoped:soon", 42, soon),
		planusage.PublicLimit{Key: "weekly_scoped:full", Percent: 100},
		planusage.PublicLimit{Key: "weekly_scoped:hidden", Percent: 42,
			Projection: planusage.PublicProjection{State: "will_hit", Drawable: false, HitAt: &soon}})
	kept, more = keepMostRestrictive(many, maxUsageLimits)
	keys := map[string]bool{}
	for _, l := range kept {
		keys[l.Key] = true
	}
	if !keys["weekly_scoped:soon"] || !keys["weekly_scoped:full"] || !keys["weekly_scoped:late"] || keys["weekly_scoped:hidden"] || *more != 3 {
		t.Fatalf("kept %v, more %d", keys, *more)
	}
	if n := len(kept); kept[n-3].Key != "weekly_scoped:late" || kept[n-1].Key != "weekly_scoped:full" {
		t.Fatalf("kept rows left the stored order: %v", kept[n-3:])
	}
	// Among will_hit windows the earlier hit is kept.
	race := []planusage.PublicLimit{willHit("weekly_scoped:b-late", 10, later), willHit("weekly_scoped:a-soon", 10, soon)}
	if got, _ := keepMostRestrictive(race, 1); got[0].Key != "weekly_scoped:a-soon" {
		t.Fatalf("kept %s, want the earlier hit", got[0].Key)
	}

	if same, none := keepMostRestrictive(limits[:3], maxUsageLimits); len(same) != 3 || none != nil {
		t.Fatalf("under the cap: %d, %v", len(same), none)
	}
}

// The default gap is five full-diff periods: a full diff before it serves the
// cache, the first one that reaches it rebuilds.
func TestUsageGapServesTheCacheForFiveFullDiffs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := openUsageDB(t)
		calls := 0
		spend := func(ctx context.Context, now time.Time) (UsageSpend, error) {
			calls++
			return fakeUsageSpend(ctx, now)
		}
		src := Usage(UsageOptions{DB: d, Spend: spend, Now: time.Now})
		start := time.Now()
		step := func(at time.Duration, want int) {
			t.Helper()
			time.Sleep(time.Until(start.Add(at)))
			if _, err := src.Items(context.Background()); err != nil {
				t.Fatal(err)
			}
			if calls != want {
				t.Fatalf("at %v: %d spend builds, want %d", at, calls, want)
			}
		}
		step(0, 1)
		step(15*time.Second, 1)
		step(hubslices.FullDiffEvery, 1)
		step(4*hubslices.FullDiffEvery, 1)
		step(5*hubslices.FullDiffEvery, 2)
		step(9*hubslices.FullDiffEvery, 2)
		step(10*hubslices.FullDiffEvery, 3)
	})
}

// The worst case of the gap: a full pass builds, a dirty pass rebuilds, a
// write lands a second later and is served from the cache, the next full
// pass is still inside the gap; the one after delivers it, within
// FullDiffEvery + gap of the write.
func TestUsageWriteAfterARebuildShowsWithinAPeriodAndTheGap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := openUsageDB(t)
		written := int64(0)
		spend := func(ctx context.Context, now time.Time) (UsageSpend, error) {
			s, err := fakeUsageSpend(ctx, now)
			s.Periods[0].Calls = written
			return s, err
		}
		src := Usage(UsageOptions{DB: d, Spend: spend, Now: time.Now})
		start := time.Now()
		calls := func(at time.Duration) int64 {
			t.Helper()
			time.Sleep(time.Until(start.Add(at)))
			return decodeUsage(t, usageItem(t, src)).Spend.Periods[0].Calls
		}
		gap := 5 * hubslices.FullDiffEvery
		calls(0)                   // a full pass builds
		calls(gap + 7*time.Second) // a dirty pass rebuilds
		write := gap + 8*time.Second
		time.Sleep(time.Until(start.Add(write)))
		written = 1
		if got := calls(write + hubslices.Debounce); got != 0 {
			t.Fatalf("the dirty pass right after a rebuild rebuilt: %d", got)
		}
		if got := calls(2 * gap); got != 0 {
			t.Fatalf("the full pass inside the gap rebuilt: %d", got)
		}
		deliver := 2*gap + hubslices.FullDiffEvery
		if got := calls(deliver); got != 1 {
			t.Fatalf("the next full pass did not deliver the write: %d", got)
		}
		if late := deliver - write; late > hubslices.FullDiffEvery+gap {
			t.Fatalf("delivered %v after the write", late)
		}
	})
}

// A lasting failure is logged once when it starts, not on every rebuild; a
// success re-arms it.
func TestUsageLogsAFailureOnceUntilItClears(t *testing.T) {
	var mu sync.Mutex
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&lockedWriter{mu: &mu, w: &buf})
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })

	d := openUsageDB(t)
	fail := true
	spend := func(ctx context.Context, now time.Time) (UsageSpend, error) {
		if fail {
			return UsageSpend{}, errors.New("ledger unreadable")
		}
		return fakeUsageSpend(ctx, now)
	}
	at := usageNow
	src := Usage(UsageOptions{DB: d, Spend: spend, Now: func() time.Time { return at }, MinGap: time.Nanosecond})
	build := func() {
		t.Helper()
		at = at.Add(time.Second)
		if _, err := src.Items(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return strings.Count(buf.String(), "building the AI spend")
	}
	build()
	build()
	build()
	if n := count(); n != 1 {
		t.Fatalf("%d log lines for one lasting failure", n)
	}
	fail = false
	build()
	fail = true
	build()
	if n := count(); n != 2 {
		t.Fatalf("%d log lines after fail, recover, fail", n)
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
			time.Sleep(time.Until(start.Add(time.Duration(i+1) * 29 * time.Second * 2)))
		}
		if calls != 1 {
			t.Fatalf("%d spend builds within 4 min", calls)
		}
		time.Sleep(time.Until(start.Add(301 * time.Second)))
		if _, err := src.Items(context.Background()); err != nil {
			t.Fatal(err)
		}
		if calls != 2 {
			t.Fatalf("%d spend builds after 5 min", calls)
		}
	})
}

// A build whose context is cancelled half-way (the hub stopping) returns an
// error, so the publisher keeps the old record, and caches nothing: the
// next Items builds anew instead of serving a "failed" spend.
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

// A retry cancelled after its failed read recovered must not leave the cached
// error waiting for the full gap: the next Items builds again.
func TestUsageCancelledRetryKeepsTheShortGap(t *testing.T) {
	calls, now := 0, usageNow
	ctx, cancel := context.WithCancel(context.Background())
	src := newUsageTestSource(openUsageDB(t), UsageOptions{
		Now: func() time.Time { return now },
		PlansEnabled: func() (bool, error) {
			calls++
			if calls == 1 {
				return false, errors.New("database is locked")
			}
			return true, nil
		},
		Spend: func(c context.Context, at time.Time) (UsageSpend, error) {
			if calls == 2 {
				cancel()
				return UsageSpend{}, c.Err()
			}
			return fakeUsageSpend(c, at)
		},
	})
	usageItem(t, src)
	now = now.Add(usageRetryGap)
	if _, err := src.Items(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled retry = %v", err)
	}
	if usageItem(t, src); calls != 3 {
		t.Fatalf("after the cancelled retry: %d builds, want 3", calls)
	}
}

// A clock set back rebuilds at once instead of serving the cache until it
// catches up.
func TestUsageClockSetBackRebuilds(t *testing.T) {
	calls, now := 0, usageNow
	src := newUsageTestSource(openUsageDB(t), UsageOptions{
		Now: func() time.Time { return now },
		Spend: func(c context.Context, at time.Time) (UsageSpend, error) {
			calls++
			return fakeUsageSpend(c, at)
		},
	})
	usageItem(t, src)
	now = now.Add(-time.Hour)
	if usageItem(t, src); calls != 2 {
		t.Fatalf("%d builds after the clock went back, want 2", calls)
	}
}

// A failed read (the spend, the plans setting or one provider's plan) is not
// kept for the whole gap: the next pass 30 s later reads again, and a build
// that worked goes back to the full gap.
func TestUsageFailedReadIsRetriedBeforeTheGap(t *testing.T) {
	for _, broken := range []string{"spend", "setting", "plan"} {
		t.Run(broken, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := openUsageDB(t)
				if broken == "plan" {
					exec(t, d, `INSERT INTO plan_usage_status (provider, state, updated_at) VALUES ('codex', 'ok', 'not a time')`)
				}
				calls := 0
				fail := func(read string) error {
					if read == broken && calls == 1 {
						return errors.New("database is locked")
					}
					return nil
				}
				src := Usage(UsageOptions{
					DB: d, Now: time.Now,
					PlansEnabled: func() (bool, error) {
						calls++ // the first read of every build
						if calls == 2 {
							exec(t, d, `DELETE FROM plan_usage_status`)
						}
						return true, fail("setting")
					},
					Spend: func(ctx context.Context, now time.Time) (UsageSpend, error) {
						if err := fail("spend"); err != nil {
							return UsageSpend{}, err
						}
						return fakeUsageSpend(ctx, now)
					},
				})
				start := time.Now()
				for _, step := range []struct {
					at   time.Duration
					want int
				}{
					{0, 1},
					{29 * time.Second, 1},
					{30 * time.Second, 2},
					{time.Minute, 2},
					{30*time.Second + usageMinGap, 3},
				} {
					time.Sleep(time.Until(start.Add(step.at)))
					if usageItem(t, src); calls != step.want {
						t.Fatalf("at %v: %d builds, want %d", step.at, calls, step.want)
					}
				}
			})
		})
	}
}

// A read that stays broken backs off to the full gap, and the first failure
// after a recovery is retried soon again.
func TestUsageLastingFailureBacksOffToTheGap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls, broken := 0, true
		src := Usage(UsageOptions{
			DB: openUsageDB(t), Now: time.Now,
			Spend: func(ctx context.Context, now time.Time) (UsageSpend, error) {
				calls++
				if broken {
					return UsageSpend{}, errors.New("disk I/O error")
				}
				return fakeUsageSpend(ctx, now)
			},
		})
		// next returns how long after the last build the next one runs.
		next := func() time.Duration {
			t.Helper()
			start, before := time.Now(), calls
			for calls == before {
				time.Sleep(10 * time.Second)
				usageItem(t, src)
				if time.Since(start) > time.Hour {
					t.Fatal("no build within an hour")
				}
			}
			return time.Since(start)
		}
		check := func(want ...time.Duration) {
			t.Helper()
			for i, w := range want {
				if got := next(); got != w {
					t.Fatalf("gap %d = %v, want %v", i, got, w)
				}
			}
		}
		usageItem(t, src)
		check(30*time.Second, time.Minute, 2*time.Minute, 4*time.Minute, usageMinGap)
		broken = false
		check(usageMinGap) // this build recovers
		broken = true
		check(usageMinGap, 30*time.Second)
	})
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

// Two long keys of one bucket that differ only past the cut stay distinct,
// within the cap, and read the same on every rebuild.
func TestUsageLongKeysStayDistinctAndStable(t *testing.T) {
	head := "weekly_scoped:" + strings.Repeat("x", 100)
	a1, ca := usageKey(head + "-alpha")
	b1, cb := usageKey(head + "-beta")
	a2, _ := usageKey(head + "-alpha")
	if a1 == b1 || a1 != a2 {
		t.Fatalf("keys %q %q %q", a1, b1, a2)
	}
	for _, k := range []string{a1, b1} {
		if n := len([]rune(k)); n != maxUsageKey || !strings.HasPrefix(k, "weekly_scoped:x") || k[len(k)-9] != '~' {
			t.Fatalf("key %q (%d runes)", k, n)
		}
	}
	if ca == nil || !*ca || cb == nil || !*cb {
		t.Fatal("long keys not flagged")
	}
	if k, c := usageKey("weekly_scoped:opus"); k != "weekly_scoped:opus" || c != nil {
		t.Fatalf("short key %q, %v", k, c)
	}
}

// An idle tower republishes nothing: rebuilds at a later time over the same
// inputs serve the cached bytes, though generated_at and the rolling
// periods' bounds moved; a change in spend, today's period or the plans
// (a new poll) publishes a new item.
func TestUsageRebuildKeepsBytesWhenOnlyTheClockMoved(t *testing.T) {
	d := openUsageDB(t)
	seedClaudeUsage(t, d)
	at := usageNow
	extra := 0.0
	day := 0
	spend := func(ctx context.Context, now time.Time) (UsageSpend, error) {
		s, err := fakeUsageSpend(ctx, now.AddDate(0, 0, day))
		*s.Periods[1].CostUSD += extra
		return s, err
	}
	src := Usage(UsageOptions{DB: d, Spend: spend, Now: func() time.Time { return at }, MinGap: time.Nanosecond})
	build := func() []byte {
		t.Helper()
		at = at.Add(time.Minute)
		return usageItem(t, src)
	}
	first := build()
	if again := build(); !bytes.Equal(first, again) {
		t.Fatalf("an idle rebuild changed the record:\n%s\n%s", first, again)
	}
	extra = 0.01
	changed := build()
	if bytes.Equal(first, changed) {
		t.Fatal("a spend change kept the cached record")
	}
	if p := decodeUsage(t, changed); !p.GeneratedAt.After(decodeUsage(t, first).GeneratedAt.Time) {
		t.Fatalf("the new record kept the old generated_at %v", p.GeneratedAt)
	}
	day = 1
	if next := build(); bytes.Equal(changed, next) {
		t.Fatal("a new day for today's period kept the cached record")
	} else {
		changed = next
	}
	p := &planusage.Poller{Store: d, Now: func() time.Time { return at }, Logger: log.New(io.Discard, "", 0),
		Read: func(context.Context) (claude.UsageSnapshot, error) {
			return claude.UsageSnapshot{Plan: "Max", Windows: []claude.UsageWindow{{Key: "session", Label: "5-hour", Group: "session", Percent: 50}}}, nil
		}}
	if _, err := p.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if next := build(); bytes.Equal(changed, next) {
		t.Fatal("a new poll kept the cached record")
	}
}

// The comparison leaves out only the clock: a limit's percent or a plan's
// fetched_at alone is a change.
func TestUsageContentKeepsLimitsAndFetchTime(t *testing.T) {
	fetched := wire.Time{Time: usageNow}
	base := func() usagePayload {
		return usagePayload{Schema: usageSchema, GeneratedAt: wire.Time{Time: usageNow}, Plans: []usagePlan{{
			Provider: "claude", State: "ok", FetchedAt: &fetched, Limits: []usageLimit{{Key: "session", Percent: 40}},
		}}}
	}
	content := func(p usagePayload) []byte {
		t.Helper()
		b, err := usageContent(p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	want := content(base())
	clock := base()
	clock.GeneratedAt = wire.Time{Time: usageNow.Add(time.Hour)}
	if !bytes.Equal(want, content(clock)) {
		t.Fatal("generated_at alone changed the content")
	}
	limit := base()
	limit.Plans[0].Limits[0].Percent = 41
	if bytes.Equal(want, content(limit)) {
		t.Fatal("a limit change left the content equal")
	}
	fetch := base()
	later := wire.Time{Time: usageNow.Add(time.Minute)}
	fetch.Plans[0].FetchedAt = &later
	if bytes.Equal(want, content(fetch)) {
		t.Fatal("a fetched_at change left the content equal")
	}
}

// A window under 100 % never reads as reached on the wire.
func TestUsagePercentNeverRoundsUpToReached(t *testing.T) {
	for raw, want := range map[float64]int{99.4: 99, 99.6: 99, 99.99: 99, 100: 100, 100.4: 100, 42.5: 43} {
		if got := usagePercent(raw); got != want {
			t.Errorf("usagePercent(%v) = %d, want %d", raw, got, want)
		}
	}
}
