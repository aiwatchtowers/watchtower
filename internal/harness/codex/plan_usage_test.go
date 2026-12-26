package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness/codex/codextest"
	"watchtower/internal/planusage"
)

// readFakeCodexUsage runs the real reader (ReadUsageFrom) against an
// in-process app-server, in a synctest bubble: the server answers only the
// allowed methods, rateLimits/read with limits.
func readFakeCodexUsage(t *testing.T, limits json.RawMessage, home string) UsageSnapshot {
	t.Helper()
	var out UsageSnapshot
	synctest.Test(t, func(t *testing.T) {
		server := codextest.New(func(m codextest.Message) []any {
			switch m.Method {
			case "initialize":
				return []any{codextest.Result(m, map[string]any{})}
			case "initialized":
				return nil
			case "account/read":
				return []any{codextest.Result(m, map[string]any{"account": map[string]any{"type": "chatgpt", "planType": "pro", "email": "identity-canary@example.com"}})}
			case "account/rateLimits/read":
				return []any{codextest.Result(m, limits)}
			}
			t.Errorf("unexpected app-server method %q", m.Method)
			return nil
		})
		var err error
		out, err = ReadUsageFrom(t.Context(), func() (AppServerConn, error) { return server.Serve(), nil }, home)
		require.NoError(t, err)
	})
	return out
}

func TestCodexStorage_RealReaderToAtomicSnapshot(t *testing.T) {
	d, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, d.Close()) })
	now := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	reset := now.Add(2 * time.Hour).Unix()
	raw := fmt.Sprintf(`{"accountId":"account-canary","ordinaryUsageAllowed":false,"rateLimitsByLimitId":{"codex":{"primary":{"usedPercent":40,"windowDurationMins":10080,"resetsAt":%d},"secondary":{"usedPercent":20,"windowDurationMins":300,"resetsAt":%d}},"extra":{"primary":{"usedPercent":5,"windowDurationMins":90,"resetsAt":%d}}}}`, reset, reset, reset)
	response := readFakeCodexUsage(t, json.RawMessage(raw), "synthetic-home")
	require.True(t, response.IdentityKnown)
	require.NoError(t, StoreCodexUsage(d, now, response))
	st, err := d.GetCodexPlanUsageStatus()
	require.NoError(t, err)
	require.NotNil(t, st)
	assert.Equal(t, response.Scope, st.Scope)
	require.NotNil(t, st.OrdinaryUsageAllowed)
	assert.False(t, *st.OrdinaryUsageAllowed)
	limits, err := VisibleCodexLimits(*st)
	require.NoError(t, err)
	require.Len(t, limits, 3)
	assert.Equal(t, "weekly", limits[0].Group)
	assert.Equal(t, "session", limits[1].Group)
	assert.Equal(t, "window", limits[2].Group)
	plot, err := planusage.DecodePlot(st.PlotJSON, st.FetchedAt, limits)
	require.NoError(t, err)
	for _, l := range limits {
		assert.Equal(t, "collecting", l.Projection.State)
		assert.Nil(t, plot.Limits[l.Key])
	}

	// The second sample spans >=15 minutes, enabling the existing Go fit.
	later := now.Add(20 * time.Minute)
	for i := range response.Quotas {
		response.Quotas[i].UsedPercent += 10
	}
	require.NoError(t, StoreCodexUsage(d, later, response))
	require.NoError(t, StoreCodexUsage(d, later, response)) // duplicate is idempotent
	st, err = d.GetCodexPlanUsageStatus()
	require.NoError(t, err)
	limits, err = VisibleCodexLimits(*st)
	require.NoError(t, err)
	plot, err = planusage.DecodePlot(st.PlotJSON, st.FetchedAt, limits)
	require.NoError(t, err)
	for _, l := range limits {
		h, err := d.CodexPlanUsageHistory(response.Scope, l.Key, now, later, *l.ResetsAt)
		require.NoError(t, err)
		require.Len(t, h, 2)
		assert.InDelta(t, 30, l.Projection.RatePerHour, 0.0001)
		if *l.WindowDurationMinutes >= 300 {
			assert.NotNil(t, plot.Limits[l.Key])
		} // the 90-minute window has not started at fetchedAt
	}
	for _, text := range []string{st.LimitsJSON, st.PlotJSON} {
		assert.NotContains(t, text, "account-canary")
		assert.NotContains(t, text, "identity-canary")
		assert.NotContains(t, text, response.Scope)
	}
}

// at is a fixed synthetic day's h:m in UTC.
func at(h, m int) time.Time { return time.Date(2026, 10, 15, h, m, 0, 0, time.UTC) }

func testCodexSnapshot(scope string, reset time.Time, percent float64) UsageSnapshot {
	m, r := int64(300), reset.Unix()
	return UsageSnapshot{Scope: scope, IdentityKnown: scope != "", PlanType: "pro", Quotas: []UsageQuota{{Key: "quota", Bucket: "codex", Slot: "primary", UsedPercent: percent, DurationMinutes: &m, ResetsAt: &r}}}
}

func TestCodexStorage_UnknownIdentityAccountSwitchAndFailure(t *testing.T) {
	d, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, d.Close()) })
	now := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	require.NoError(t, StoreCodexUsage(d, now, testCodexSnapshot(a, reset, 10)))
	require.NoError(t, StoreCodexUsage(d, now.Add(20*time.Minute), testCodexSnapshot(a, reset, 50)))
	st, err := d.GetCodexPlanUsageStatus()
	require.NoError(t, err)
	limits, err := VisibleCodexLimits(*st)
	require.NoError(t, err)
	assert.Equal(t, "will_hit", limits[0].Projection.State)
	// Account B cannot fit account A's samples.
	require.NoError(t, StoreCodexUsage(d, now.Add(21*time.Minute), testCodexSnapshot(b, reset, 80)))
	st, err = d.GetCodexPlanUsageStatus()
	require.NoError(t, err)
	limits, err = VisibleCodexLimits(*st)
	require.NoError(t, err)
	assert.Equal(t, "collecting", limits[0].Projection.State)
	assert.Equal(t, 80.0, limits[0].Percent)
	// A successful unknown-ID result exposes exactly its own values, no samples.
	require.NoError(t, StoreCodexUsage(d, now.Add(22*time.Minute), testCodexSnapshot("", reset, 7)))
	st, err = d.GetCodexPlanUsageStatus()
	require.NoError(t, err)
	assert.False(t, st.IdentityKnown)
	limits, err = VisibleCodexLimits(*st)
	require.NoError(t, err)
	require.Len(t, limits, 1)
	assert.Equal(t, 7.0, limits[0].Percent)
	plot, err := planusage.DecodePlot(st.PlotJSON, st.FetchedAt, limits)
	require.NoError(t, err)
	assert.Nil(t, plot.Limits["quota"])
	var count int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM plan_usage_samples WHERE provider = 'codex'`).Scan(&count))
	assert.Equal(t, 3, count)
	// Restore a known snapshot, then fail without identity confirmation.
	require.NoError(t, StoreCodexUsage(d, now.Add(23*time.Minute), testCodexSnapshot(b, reset, 81)))
	good, err := d.GetCodexPlanUsageStatus()
	require.NoError(t, err)
	require.NoError(t, StoreCodexFailure(d, now.Add(24*time.Minute), UsageSnapshot{}, "network"))
	st, err = d.GetCodexPlanUsageStatus()
	require.NoError(t, err)
	assert.False(t, st.IdentityKnown)
	assert.Empty(t, st.Scope)
	assert.Equal(t, good.PlotJSON, st.PlotJSON)
	assert.Equal(t, good.FetchedAt, st.FetchedAt)
	limits, err = VisibleCodexLimits(*st)
	require.NoError(t, err)
	assert.Empty(t, limits)
	assert.Equal(t, "Codex usage: network", st.LastError)
	require.Error(t, StoreCodexFailure(d, now, UsageSnapshot{}, "raw error identity-canary@example.com"))
	// Current confirmed identity can retain same-account diagnostics on parse error.
	require.NoError(t, StoreCodexUsage(d, now.Add(25*time.Minute), testCodexSnapshot(b, reset, 82)))
	require.NoError(t, StoreCodexFailure(d, now.Add(26*time.Minute), UsageSnapshot{Scope: b, IdentityKnown: true}, "parse"))
	st, err = d.GetCodexPlanUsageStatus()
	require.NoError(t, err)
	assert.True(t, st.IdentityKnown)
	limits, err = VisibleCodexLimits(*st)
	require.NoError(t, err)
	require.Len(t, limits, 1)
	public, err := planusage.EvaluateProjection(planusage.ProjectionContext{Now: now.Add(26 * time.Minute), FeatureEnabled: true, State: st.State, FetchedAt: st.FetchedAt, IdentityRequired: true, IdentityKnown: true, HasCurrentSample: true}, limits[0], nil)
	require.NoError(t, err)
	require.NotNil(t, public.UnavailableReason)
	assert.Equal(t, "stale", *public.UnavailableReason)
}

func TestProvider_SchedulerBackoffResetAndBusy(t *testing.T) {
	d, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	now := at(10, 0)
	poller := &CodexPoller{Store: d, Now: func() time.Time { return now }}
	failures := 0
	poller.Read = func(context.Context) (UsageSnapshot, error) {
		failures++
		if failures <= 5 {
			return UsageSnapshot{}, &UsageError{Code: "network"}
		}
		return testCodexSnapshot(strings.Repeat("a", 64), now.Add(time.Hour), 10), nil
	}
	requested := make(chan time.Duration, 10)
	ticks := make(chan time.Time)
	p := &planusage.Provider{Name: "codex", Workspace: t.TempDir(), Poll: poller.PollOnce, After: func(d time.Duration) <-chan time.Time { requested <- d; return ticks }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _ = p.Run(ctx) }()
	require.Equal(t, 10*time.Second, <-requested)
	require.Zero(t, failures, "no call before the first timer")
	expected := []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute, 30 * time.Minute, 5 * time.Minute}
	for _, want := range expected {
		ticks <- now
		require.Equal(t, want, <-requested)
	}
	require.Zero(t, poller.failures)
	// A held daemon lock skips without invoking the source or changing count.
	unlock, err := fsutil.LockFile(context.Background(), filepath.Join(p.Workspace, ".plan-usage-codex.lock"))
	require.NoError(t, err)
	ticks <- now
	require.Equal(t, 5*time.Minute, <-requested)
	unlock()
	require.Equal(t, 6, failures)
	require.Zero(t, poller.failures)
	cancel()
	<-done
}

func TestCodexPoller_CancelAndDeadlineDoNotPublish(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		t.Run(fmt.Sprint(deadline), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d, err := db.Open(":memory:")
				require.NoError(t, err)
				defer d.Close()
				var ctx context.Context
				var cancel context.CancelFunc
				if deadline {
					ctx, cancel = context.WithTimeout(context.Background(), time.Millisecond)
				} else {
					ctx, cancel = context.WithCancel(context.Background())
				}
				defer cancel()
				p := &CodexPoller{Store: d, Now: time.Now, Read: func(ctx context.Context) (UsageSnapshot, error) {
					if !deadline {
						cancel()
					}
					<-ctx.Done()
					return UsageSnapshot{}, ctx.Err()
				}}
				_, err = p.PollOnce(ctx)
				require.Error(t, err)
				st, err := d.GetCodexPlanUsageStatus()
				require.NoError(t, err)
				require.Nil(t, st)
				require.Zero(t, p.failures)
			})
		})
	}
}

func TestPlansAggregate_StoredValidationAndIdentitySuppression(t *testing.T) {
	d, err := db.Open(":memory:")
	require.NoError(t, err)
	defer d.Close()
	now := at(10, 0)
	reset := now.Add(time.Hour)
	require.NoError(t, StoreCodexUsage(d, now, testCodexSnapshot(strings.Repeat("a", 64), reset, 70)))
	require.NoError(t, StoreCodexFailure(d, now, UsageSnapshot{}, "network"))
	s, err := planusage.ReadStatus(d, "codex", true, now)
	require.NoError(t, err)
	require.Empty(t, s.Limits)
	require.False(t, s.HistoryAvailable)
	require.NoError(t, StoreCodexUsage(d, now, testCodexSnapshot("", reset, 4)))
	s, err = planusage.ReadStatus(d, "codex", true, now)
	require.NoError(t, err)
	require.Len(t, s.Limits, 1)
	require.Equal(t, 4.0, s.Limits[0].Percent)
	require.False(t, s.HistoryAvailable)
	require.Equal(t, "identity_unknown", *s.Limits[0].Projection.UnavailableReason)
	_, err = d.Exec(`UPDATE plan_usage_status SET plot_json='{"schema_version":99}' WHERE provider = 'codex'`)
	require.NoError(t, err)
	_, err = planusage.ReadStatus(d, "codex", true, now)
	require.Error(t, err)
	_, err = d.Exec(`UPDATE plan_usage_status SET plot_json='{}' WHERE provider = 'codex'`)
	require.NoError(t, err)
	_, err = planusage.ReadStatus(d, "codex", true, now)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE plan_usage_status SET breakdown_json='[{"key":"x","label":"X"}]' WHERE provider = 'codex'`)
	require.NoError(t, err)
	_, err = planusage.ReadStatus(d, "codex", true, now)
	require.Error(t, err, "missing percent must not invent a zero")
	_, err = d.Exec(`UPDATE plan_usage_status SET breakdown_json='[]' WHERE provider = 'codex'`)
	require.NoError(t, err)
	stored, err := d.GetCodexPlanUsageStatus()
	require.NoError(t, err)
	limits, err := planusage.DecodeWindowLimits(stored.LimitsJSON)
	require.NoError(t, err)
	shifted := reset.In(time.FixedZone("synthetic-offset", 3600))
	limits[0].ResetsAt = &shifted
	encoded, err := json.Marshal(limits)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE plan_usage_status SET limits_json=? WHERE provider = 'codex'`, string(encoded))
	require.NoError(t, err)
	s, err = planusage.ReadStatus(d, "codex", true, now)
	require.NoError(t, err)
	wire, err := json.Marshal(s)
	require.NoError(t, err)
	require.NotContains(t, string(wire), "+01:00", "public timestamps are UTC")
}

// TestPublication_IntegrityAndOrderedGates is the Codex source's run of the
// plan-usage publication gates.
func TestPublication_IntegrityAndOrderedGates(t *testing.T) {
	for _, source := range planusage.Sources() {
		if source != "codex" {
			continue // the Claude source's gates: internal/planusage/publication_test.go
		}
		t.Run(source, func(t *testing.T) {
			database, err := db.Open(":memory:")
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, database.Close()) })
			now := at(10, 0)
			reset := now.Add(time.Hour)
			scope := strings.Repeat("a", 64)
			var good db.PlanUsageStatus
			var write func(db.PlanUsageStatus)
			if source == "codex" {
				require.NoError(t, StoreCodexUsage(database, now.Add(-20*time.Minute), testCodexSnapshot(scope, reset, 20)))
				require.NoError(t, StoreCodexUsage(database, now, testCodexSnapshot(scope, reset, 30)))
				row, err := database.GetCodexPlanUsageStatus()
				require.NoError(t, err)
				good = row.PlanUsageStatus
				write = func(status db.PlanUsageStatus) {
					candidate := *row
					candidate.PlanUsageStatus = status
					require.NoError(t, database.UpsertCodexPlanUsageStatus(candidate))
				}
			}
			require.Len(t, good.PublicationProof, 64)
			require.Equal(t, planusage.PublicationDigest(good.LimitsJSON, good.PlotJSON), good.PublicationProof)
			read := func(enabled bool) *planusage.PublicStatus {
				status, err := planusage.ReadStatus(database, source, enabled, now)
				require.NoError(t, err)
				require.Len(t, status.Limits, 1)
				return status
			}
			require.True(t, read(true).Limits[0].Projection.Drawable)
			var plot planusage.Plot
			require.NoError(t, json.Unmarshal([]byte(good.PlotJSON), &plot))
			for _, line := range plot.Limits {
				require.NotNil(t, line)
				require.InDelta(t, 60, line.EndPercent, 1e-8)
				line.EndPercent = 61 // structurally valid; neither language may draw it.
			}
			corrupted, err := json.Marshal(plot)
			require.NoError(t, err)
			for _, tc := range []struct {
				name, reason string
				change       func(*db.PlanUsageStatus)
				enabled      bool
			}{
				{"positive_safe_endpoint", "invalid_projection", func(s *db.PlanUsageStatus) { s.PlotJSON = string(corrupted) }, true},
				{"missing_proof", "invalid_projection", func(s *db.PlanUsageStatus) { s.PublicationProof = "" }, true},
				{"limits_bytes_changed", "invalid_projection", func(s *db.PlanUsageStatus) { s.LimitsJSON += " " }, true},
				{"disabled_precedes_proof", "disabled", func(s *db.PlanUsageStatus) { s.PublicationProof = "" }, false},
				{"error_precedes_proof", "stale", func(s *db.PlanUsageStatus) { s.PublicationProof = ""; s.State = "error" }, true},
				{"legacy_plot", "endpoints_unavailable", func(s *db.PlanUsageStatus) { s.PublicationProof = ""; s.PlotJSON = "{}" }, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					candidate := good
					tc.change(&candidate)
					write(candidate)
					result := read(tc.enabled).Limits[0].Projection
					require.False(t, result.Drawable)
					require.Nil(t, result.Line)
					require.NotNil(t, result.UnavailableReason)
					require.Equal(t, tc.reason, *result.UnavailableReason)
				})
			}
			write(good)
			if source == "codex" {
				snapshot := testCodexSnapshot(scope, reset, 30)
				require.NoError(t, StoreCodexFailure(database, now, snapshot, "network"))
				retained, err := database.GetCodexPlanUsageStatus()
				require.NoError(t, err)
				require.Equal(t, good.PublicationProof, retained.PublicationProof)
				require.Equal(t, good.PlotJSON, retained.PlotJSON)
				require.NoError(t, StoreCodexFailure(database, now, UsageSnapshot{}, "network"))
				unknown, err := database.GetCodexPlanUsageStatus()
				require.NoError(t, err)
				require.Empty(t, unknown.PublicationProof)
			}
		})
	}
}

// TestPlansAggregate_GoldenWire pins the plans envelope over stored Codex
// publications.
func TestPlansAggregate_GoldenWire(t *testing.T) {
	now := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	type scenario struct {
		requested        string
		refresh, enabled bool
		read             func(string) (*planusage.PublicStatus, error)
		refreshers       map[string]func(context.Context) error
	}
	unavailable := &planusage.PublicStatus{State: "unavailable", Reason: "no_credentials", UpdatedAt: now, LastError: "Plan usage: no_credentials.", Stale: true, Limits: []planusage.PublicLimit{}, Breakdown: []planusage.BreakdownRow{}}
	cases := map[string]scenario{
		"empty":                          {requested: "all", enabled: true, read: func(string) (*planusage.PublicStatus, error) { return nil, nil }},
		"unavailable_is_successful_read": {requested: "claude", enabled: true, read: func(string) (*planusage.PublicStatus, error) { return unavailable, nil }},
		"read_failure": {requested: "codex", enabled: true, read: func(string) (*planusage.PublicStatus, error) {
			return nil, errors.New("private-path identity-canary@example.com")
		}},
		"disabled_refresh": {requested: "all", refresh: true, read: func(string) (*planusage.PublicStatus, error) { return nil, nil }},
		"busy":             {requested: "codex", refresh: true, enabled: true, read: func(string) (*planusage.PublicStatus, error) { return nil, nil }, refreshers: map[string]func(context.Context) error{"codex": func(context.Context) error { return &planusage.OperationError{Code: "busy"} }}},
		"partial": {requested: "all", refresh: true, enabled: true, read: func(string) (*planusage.PublicStatus, error) { return nil, nil }, refreshers: map[string]func(context.Context) error{
			"claude": func(context.Context) error { return nil }, "codex": func(context.Context) error { return &planusage.OperationError{Code: "unsupported_auth"} },
		}},
	}
	got := map[string]planusage.Envelope{}
	for name, c := range cases {
		got[name] = planusage.Collect(context.Background(), c.requested, c.refresh, c.enabled, c.read, c.refreshers)
	}
	d, err := db.Open(":memory:")
	require.NoError(t, err)
	defer d.Close()
	reset := now.Add(time.Hour)
	scope := strings.Repeat("a", 64)
	// Half-hour sample spacing is exact in binary hours, keeping strict JSON
	// goldens identical across architectures and fused arithmetic choices.
	require.NoError(t, StoreCodexUsage(d, now.Add(-30*time.Minute), testCodexSnapshot(scope, reset, 20)))
	snapshot := testCodexSnapshot(scope, reset, 40)
	allowed := false
	snapshot.OrdinaryUsageAllowed = &allowed
	require.NoError(t, StoreCodexUsage(d, now, snapshot))
	read := func(provider string) (*planusage.PublicStatus, error) {
		return planusage.ReadStatus(d, provider, true, now)
	}
	got["drawable"] = planusage.Collect(context.Background(), "codex", false, true, read, nil)
	staleRead := func(provider string) (*planusage.PublicStatus, error) {
		return planusage.ReadStatus(d, provider, true, now.Add(901*time.Second))
	}
	got["stale"] = planusage.Collect(context.Background(), "codex", false, true, staleRead, nil)
	require.NoError(t, StoreCodexUsage(d, now, testCodexSnapshot("", reset, 7)))
	got["unknown_identity"] = planusage.Collect(context.Background(), "codex", false, true, read, nil)
	encoded, err := json.MarshalIndent(got, "", "  ")
	require.NoError(t, err)
	// The golden stays in the plan-usage package's testdata: the Desktop's
	// PlansUsageTests read it from there.
	path := filepath.Join("..", "..", "planusage", "testdata", "aggregate_v1.json")
	if *updatePlansGoldens {
		require.NoError(t, os.WriteFile(path, append(encoded, '\n'), 0600))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(encoded))
	for _, canary := range []string{scope, "identity-canary", "private-path", "Scope", "accountId"} {
		assert.NotContains(t, string(encoded), canary)
	}
	drawable := got["drawable"].Providers[0].Status.Limits[0].Projection
	require.True(t, drawable.Drawable)
	require.NotNil(t, drawable.Line)
	require.Equal(t, now, drawable.Line.StartAt)
	require.Equal(t, 40.0, drawable.Line.StartPercent)
	require.Nil(t, got["stale"].Providers[0].Status.Limits[0].Projection.Line)
}
