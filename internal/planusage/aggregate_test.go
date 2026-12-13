package planusage

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/harness/claude"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlansAggregate_ExitPriorityCombined(t *testing.T) {
	for _, tt := range []struct {
		name                      string
		signal                    int
		refresh, enabled, failure bool
		want                      int
	}{
		{"sigint_disabled_storage", 2, true, false, true, 130},
		{"sigterm_disabled_storage", 15, true, false, true, 143},
		{"disabled_storage", 0, true, false, true, 3},
		{"enabled_partial", 0, true, true, true, 1},
		{"all_success", 0, true, true, false, 0},
		{"readonly_disabled_storage", 0, false, false, true, 1},
		{"readonly_disabled_success", 0, false, false, false, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			read := func(string) (*PublicStatus, error) {
				if tt.failure {
					return nil, errors.New("storage failure")
				}
				return nil, nil
			}
			e := Collect(context.Background(), "codex", tt.refresh, tt.enabled, read, map[string]func(context.Context) error{"codex": func(context.Context) error { calls++; return nil }})
			require.Equal(t, tt.want, ExitCode(e, tt.signal))
			if !tt.enabled {
				require.Zero(t, calls)
			}
		})
	}
}

// A failed retained-data read must remain visible even when the refresh also
// fails. Refresh outcome and the discovered feature state remain independent.
func TestPlansAggregate_ReadFailureOverridesRefreshError(t *testing.T) {
	for _, source := range Sources() {
		for _, tc := range []struct {
			code, outcome                    string
			initiallyEnabled, finallyEnabled bool
			exit                             int
		}{
			{"network", "failed", true, true, 1},
			{"busy", "busy", true, true, 1},
			{"cancelled", "cancelled", true, true, 1},
			{"feature_disabled", "disabled", true, false, 3},
			{"feature_disabled", "disabled", false, false, 3},
		} {
			t.Run(source+"/"+tc.code+"/enabled="+fmt.Sprint(tc.initiallyEnabled), func(t *testing.T) {
				calls := 0
				readCalls := 0
				envelope := Collect(context.Background(), source, true, tc.initiallyEnabled,
					func(name string) (*PublicStatus, error) {
						require.Equal(t, source, name)
						readCalls++
						return &PublicStatus{State: "ok"}, errors.New("private read failure")
					}, map[string]func(context.Context) error{source: func(context.Context) error {
						calls++
						return &OperationError{Code: tc.code}
					}})
				require.Equal(t, 1, readCalls)
				if tc.initiallyEnabled {
					require.Equal(t, 1, calls)
				} else {
					require.Zero(t, calls)
				}
				require.Equal(t, tc.finallyEnabled, envelope.FeatureEnabled)
				require.Len(t, envelope.Providers, 1)
				result := envelope.Providers[0]
				require.Equal(t, tc.outcome, result.RefreshOutcome)
				require.False(t, result.OK)
				require.Nil(t, result.Status)
				require.NotNil(t, result.Error)
				require.Equal(t, "storage", result.Error.Code)
				require.NotContains(t, result.Error.Message, "private")
				require.Equal(t, tc.exit, ExitCode(envelope, 0))
				require.Equal(t, 130, ExitCode(envelope, 2))
				require.Equal(t, 143, ExitCode(envelope, 15))
			})
		}
	}
}

func TestPlansAggregate_ParallelNoFailFast(t *testing.T) {
	started := make(chan string, 2)
	release := make(chan struct{})
	source := func(name string) func(context.Context) error {
		return func(context.Context) error {
			started <- name
			<-release
			if name == "claude" {
				return &OperationError{Code: "network"}
			}
			return nil
		}
	}
	done := make(chan Envelope, 1)
	go func() {
		done <- Collect(context.Background(), "all", true, true, func(string) (*PublicStatus, error) { return nil, nil }, map[string]func(context.Context) error{"claude": source("claude"), "codex": source("codex")})
	}()
	a, b := <-started, <-started
	require.NotEqual(t, a, b)
	close(release)
	e := <-done
	require.Len(t, e.Providers, 2)
	require.Equal(t, "claude", e.Providers[0].Provider)
	require.False(t, e.Providers[0].OK)
	require.True(t, e.Providers[1].OK)
}

func TestPlansAggregate_CloudReasonsArePublic(t *testing.T) {
	for _, code := range []string{"cloud_bedrock", "cloud_vertex", "cloud_foundry"} {
		assert.Equal(t, code, safeStoredReason(code))
		assert.Equal(t, code, publicError(&claude.UsageError{Code: code}).Code)
		assert.Equal(t, "Plan usage: "+code+".", publicError(&OperationError{Code: code}).Message)
	}
	assert.Equal(t, "no_credentials", safeStoredReason("token_expired"))
	assert.Equal(t, "no_credentials", safeStoredReason("http_401"))
	assert.Equal(t, "network", safeStoredReason("http_500"))
	assert.Equal(t, "network", safeStoredReason("anything"))

	d, err := db.Open(":memory:")
	require.NoError(t, err)
	defer d.Close()
	now := at(10, 0)
	for reason, want := range map[string]string{"cloud_bedrock": "cloud_bedrock", "cloud_vertex": "cloud_vertex",
		"cloud_foundry": "cloud_foundry", "token_expired": "no_credentials", "http_500": "network"} {
		require.NoError(t, d.UpsertPlanUsageStatus(db.PlanUsageStatus{State: "unavailable", Reason: reason, UpdatedAt: now,
			LastError: "Claude usage: " + reason, LastErrorAt: &now, LimitsJSON: "[]", BreakdownJSON: "[]", PlotJSON: "{}"}))
		s, err := ReadStatus(d, "claude", true, now)
		require.NoError(t, err)
		assert.Equal(t, "Plan usage: "+want+".", s.LastError, reason)
	}
}
