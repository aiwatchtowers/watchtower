package providers

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func requireCategory(t *testing.T, err error, want ErrorCategory) *Failure {
	t.Helper()
	var failure *Failure
	if !errors.As(err, &failure) || failure.Category != want {
		t.Fatalf("category(%v)=%+v want %s", err, failure, want)
	}
	return failure
}
func TestTerminalFailureCategories(t *testing.T) {
	sentinel := errors.New("sentinel")
	for _, tc := range []struct {
		code   string
		status int
		want   ErrorCategory
	}{
		{"usage_limit_reached", 429, Quota}, {"usage_limit_reached", 401, Auth}, {"usage_limit_reached", 403, Policy}, {"rate_limit_error", 429, RateLimit}, {"server_overloaded", 503, Overload},
		{"authentication_error", 401, Auth}, {"model_not_found", 404, Model}, {"policy_denied", 403, Policy},
		{"context_length_exceeded", 400, ContextLimit}, {"error_max_turns", 0, Budget}, {"", 429, RateLimit},
		{"quota_exceeded", 0, Unknown}, {"usage_not_included", 0, Unknown}, {"", 0, Unknown},
	} {
		t.Run(tc.code+fmt.Sprint(tc.status), func(t *testing.T) {
			err := TerminalFailure("codex", FailureDetail{Code: tc.code, ResetsAt: 1700003600}, tc.status, sentinel)
			failure := requireCategory(t, err, tc.want)
			if !errors.Is(err, sentinel) {
				t.Fatal("lost cause")
			}
			if tc.want == Quota && (failure.Scope != "installation" || !failure.ResetAt.Equal(time.Unix(1700003600, 0))) {
				t.Fatalf("quota hints=%+v", failure)
			}
			if tc.want != Quota && (!failure.ResetAt.IsZero() || failure.Scope != "") {
				t.Fatalf("nonquota hints=%+v", failure)
			}
		})
	}
}
func TestContextFailureKeepsCauses(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sentinel := errors.New("transport")
	err := ContextFailure("codex", ctx, sentinel)
	_ = requireCategory(t, err, Cancelled)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, sentinel) {
		t.Fatal("context/inner cause lost")
	}
}

func TestProfileRefusalAndReplayBoundary(t *testing.T) {
	for _, profile := range []InvocationProfile{BatchText, Image, ReviewReadonly, ToolPreflight} {
		if profile.ReplaySafe() != (profile == BatchText || profile == Image) {
			t.Fatalf("unsafe replay for %s", profile)
		}
	}
	cause := errors.New("CLI rejected startup")
	for _, provider := range []string{"claude", "codex"} {
		err := ProfileStartupFailure(provider, BatchText, "error: unknown option '--disable-slash-commands'", cause)
		failure := requireCategory(t, err, Capability)
		if !errors.Is(err, cause) || failure.Required != BatchText {
			t.Fatal("lost startup cause/profile")
		}
		typed := WithFailure(provider, Quota, cause)
		if got := ProfileStartupFailure(provider, BatchText, "error: unknown option '--settings'", typed); !errors.Is(got, typed) {
			t.Fatal("stderr replaced trusted terminal classification")
		}
	}
}

// A clean exit without a completion takes the category its stderr names when
// a line is one of the narrow CLI diagnostics, else invalid_output; never
// quota.
func TestCleanExitFailure(t *testing.T) {
	cases := []struct {
		stderr string
		want   ErrorCategory
	}{
		{"", InvalidOutput},
		{"something unrelated", InvalidOutput},
		{"Invalid API key · Please run /login", Auth},
		{"warming up\nAPI Error: 401 {}", Auth},
		{"API Error: 429 slow down", RateLimit},
		{"Overloaded", Overload},
		{"API Error: 403 forbidden", Policy},
		{"usage limit reached", InvalidOutput},
	}
	for _, tc := range cases {
		_ = requireCategory(t, CleanExitFailure("claude", tc.stderr, errors.New("diagnostic")), tc.want)
	}
}
