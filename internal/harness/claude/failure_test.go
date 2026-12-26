package claude

import (
	"encoding/json"
	"errors"
	"testing"

	"watchtower/internal/providers"
)

func requireCategory(t *testing.T, err error, want providers.ErrorCategory) *providers.Failure {
	t.Helper()
	var failure *providers.Failure
	if !errors.As(err, &failure) || failure.Category != want {
		t.Fatalf("category(%v)=%+v want %s", err, failure, want)
	}
	return failure
}

func TestClaudeTerminalQuotaTrust(t *testing.T) {
	for _, tc := range []struct {
		name, event, subtype, message string
		failed                        bool
		raw                           string
		want                          providers.ErrorCategory
	}{
		{"machine quota", "result", "error_during_execution", "", true, `{"type":"usage_limit_reached","resets_at":1700003600}`, providers.Quota},
		{"fixture message", "result", "error_during_execution", "Claude AI usage limit reached|1760000000", true, "", providers.Quota},
		{"successful quoted message", "result", "success", "Claude AI usage limit reached|1760000000", false, "", providers.Unknown},
		{"tool message", "user", "error_during_execution", "Claude AI usage limit reached|1760000000", true, "", providers.Unknown},
		{"partial output", "result", "error_max_turns", "Claude AI usage limit reached|1760000000", true, "", providers.Budget},
		{"partial conflicting raw error", "result", "error_max_turns", "partial text", true, `{"type":"usage_limit_reached"}`, providers.Budget},
		{"unrecognized subtype", "result", "future_subtype", "", true, `{"type":"usage_limit_reached"}`, providers.Unknown},
		{"unknown phrase", "result", "error_during_execution", "usage limit reached", true, "", providers.Unknown},
		{"short 429", "result", "error_during_execution", "API Error: 429 rate_limit_error", true, "", providers.RateLimit},
		{"conflicting auth code", "result", "error_during_execution", "Claude AI usage limit reached|1760000000", true, `{"type":"authentication_error"}`, providers.Auth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = requireCategory(t, ResultFailure(tc.event, tc.subtype, tc.failed, json.RawMessage(tc.raw), tc.message, nil, errors.New("diagnostic")), tc.want)
		})
	}
}
func TestClaudeRateMetadataRequiresTerminalRejection(t *testing.T) {
	// Primary schema fixture: anthropics/claude-agent-sdk-python
	// tests/test_rate_limit_event_repro.py. Neutral synthetic session/reset.
	for _, tc := range []struct {
		name, status, overage, window string
		using, failed                 bool
		want                          providers.ErrorCategory
	}{
		{"hard limit", "rejected", "rejected", "seven_day", false, true, providers.Quota},
		{"warning", "allowed_warning", "rejected", "seven_day", false, true, providers.Unknown},
		{"allowed", "allowed", "rejected", "seven_day", false, true, providers.Unknown},
		{"overage available", "rejected", "allowed", "seven_day", false, true, providers.Unknown},
		{"using overage", "rejected", "rejected", "seven_day", true, true, providers.Unknown},
		{"unknown bucket", "rejected", "rejected", "other", false, true, providers.Unknown},
		{"success", "rejected", "rejected", "seven_day", false, false, providers.Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &RateLimitInfo{Status: tc.status, OverageStatus: tc.overage, RateLimitType: tc.window, IsUsingOverage: &tc.using, ResetsAt: 1700003600}
			err := ResultFailure("result", "error_during_execution", tc.failed, nil, "failed", info, errors.New("diagnostic"))
			f := requireCategory(t, err, tc.want)
			if tc.want == providers.Quota && (f.Window != "seven_day" || f.Bucket != "" || f.ResetAt.Unix() != 1700003600) {
				t.Fatalf("hints=%+v", f)
			}
		})
	}
	rejected := `{"type":"rate_limit_event","session_id":"a","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","overageStatus":"rejected"}}`
	for _, output := range []string{
		rejected + "\n" + `{"type":"result","is_error":true}` + "\n" + `{"type":"result","is_error":true}`,
		rejected + "\n" + `{"type":"result","session_id":"b","is_error":true}`,
		`{"type":"assistant","rate_limit_info":{"status":"rejected"}}` + "\n" + `{"type":"result","is_error":true}`,
	} {
		if got := ResultLimit([]byte(output)); got != nil {
			t.Fatalf("uncorrelated quota hint: %+v", got)
		}
	}
}

func TestOptionalClaudeMetadataStaysConservative(t *testing.T) {
	cause := errors.New("diagnostic")
	for _, info := range []*RateLimitInfo{
		{Status: "rejected", RateLimitType: "five_hour", OverageStatus: "rejected"},
		{Status: "rejected", RateLimitType: "five_hour", IsUsingOverage: new(bool)},
	} {
		_ = requireCategory(t, ResultFailure("result", "error_during_execution", true, nil, "rejected", info, cause), providers.Unknown)
	}
	tracker := LimitTracker{}
	_ = tracker.Observe([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected"}}`))
	_ = tracker.Observe([]byte(`{"type":"system","subtype":"init"}`))
	if info := tracker.Observe([]byte(`{"type":"result"}`)); info != nil {
		t.Fatal("stale metadata survived a new turn init")
	}
	_ = tracker.Observe([]byte(`{"type":"rate_limit_event","parent_tool_use_id":"child","rate_limit_info":{"status":"rejected"}}`))
	if info := tracker.Observe([]byte(`{"type":"result"}`)); info != nil {
		t.Fatal("subagent metadata established main-turn quota")
	}
	_ = requireCategory(t, ResultFailure("result", "success", true, nil, "API Error: 429 rate_limit_error", nil, cause), providers.RateLimit)
	_ = requireCategory(t, ResultFailure("result", "success", true, nil, "API Error: 4291 issue", nil, cause), providers.Unknown)
}

// A result event carrying the API's 403 text is a refused route for the
// always-on host (providers.HostReason, its table's Claude row).
func TestResultFailure_API403IsRouteRefused(t *testing.T) {
	err := ResultFailure("result", "error_during_execution", true, nil, "API Error: 403 {\"type\":\"forbidden\"}", nil, errors.New("stub"))
	if got, ok := providers.HostReason(err); !ok || got != providers.ReasonRouteRefused {
		t.Fatalf("HostReason = %q, %v; want %q", got, ok, providers.ReasonRouteRefused)
	}
}
