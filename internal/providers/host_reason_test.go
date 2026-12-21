package providers

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// TestAOHRouteRefusedClassified: a provider stub refusing the route (HTTP
// 403, permission_error, policy_denied) is llm_route_refused; a refused or
// lapsed sign-in (401, authentication_error, invalid_api_key, the CLI's
// "not logged in") is llm_login_expired; a content filter, quota and every
// other failure name no host reason.
func TestAOHRouteRefusedClassified(t *testing.T) {
	cause := errors.New("stub")
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"403", TerminalFailure("claude", FailureDetail{}, 403, cause), ReasonRouteRefused},
		{"permission_error", TerminalFailure("claude", FailureDetail{Type: "permission_error"}, 0, cause), ReasonRouteRefused},
		{"policy_denied", TerminalFailure("codex", FailureDetail{Code: "policy_denied"}, 0, cause), ReasonRouteRefused},
		{"403 stderr on a clean exit", CleanExitFailure("claude", "API Error: 403", cause), ReasonRouteRefused},
		{"wrapped", fmt.Errorf("digest: %w", TerminalFailure("claude", FailureDetail{}, 403, cause)), ReasonRouteRefused},
		{"401", TerminalFailure("claude", FailureDetail{}, 401, cause), ReasonLoginExpired},
		{"authentication_error", TerminalFailure("claude", FailureDetail{Type: "authentication_error"}, 0, cause), ReasonLoginExpired},
		{"invalid_api_key", TerminalFailure("codex", FailureDetail{Code: "invalid_api_key"}, 0, cause), ReasonLoginExpired},
		{"not logged in", CleanExitFailure("claude", "Not logged in · Please run /login", cause), ReasonLoginExpired},
		{"local corporate policy block", WithFailure("codex", Policy, cause), ""},
		{"local server 403", OllamaFailure(403, "forbidden", cause), ""},
		{"local server 401", OllamaFailure(401, "unauthorized", cause), ""},
		{"claude result event with API Error: 403", ClaudeResultFailure("result", "error_during_execution", true, nil, "API Error: 403 {\"type\":\"forbidden\"}", nil, cause), ReasonRouteRefused},
		{"content filter with 403", TerminalFailure("codex", FailureDetail{Code: "content_filter"}, 403, cause), ""},
		{"content filter", TerminalFailure("claude", FailureDetail{Code: "content_filter"}, 0, cause), ""},
		{"quota", TerminalFailure("claude", FailureDetail{Code: "usage_limit_reached"}, 0, cause), ""},
		{"rate limit", TerminalFailure("claude", FailureDetail{}, 429, cause), ""},
		{"cancelled", ContextFailure("claude", cancelledCtx(), cause), ""},
		{"untyped", cause, ""},
		{"nil", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := HostReason(tc.err)
			if got != tc.want || ok != (tc.want != "") {
				t.Fatalf("HostReason = %q, %v; want %q", got, ok, tc.want)
			}
		})
	}
}

func cancelledCtx() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// TestAOHHostOutcomeNewestWins: a refused call sets the provider's host
// reason, a call that fails otherwise leaves it, a call that succeeds on
// the same provider clears it; a success on another provider does not.
func TestAOHHostOutcomeNewestWins(t *testing.T) {
	resetHostOutcomes()
	t.Cleanup(resetHostOutcomes)
	cause := errors.New("stub")
	NoteHostOutcome("claude", TerminalFailure("claude", FailureDetail{}, 403, cause))
	if got := LastHostReason("claude", "codex"); got != ReasonRouteRefused {
		t.Fatalf("after a 403: %q", got)
	}
	NoteHostOutcome("claude", TerminalFailure("claude", FailureDetail{}, 429, cause))
	if got := LastHostReason("claude", "codex"); got != ReasonRouteRefused {
		t.Fatalf("a rate limit changed it: %q", got)
	}
	NoteHostOutcome("codex", nil)
	if got := LastHostReason("claude", "codex"); got != ReasonRouteRefused {
		t.Fatalf("a success on another provider cleared it: %q", got)
	}
	NoteHostOutcome("codex", TerminalFailure("codex", FailureDetail{Code: "invalid_api_key"}, 0, cause))
	if got := LastHostReason("claude", "codex"); got != ReasonLoginExpired {
		t.Fatalf("an expired sign-in does not lead: %q", got)
	}
	NoteHostOutcome("codex", nil)
	if got := LastHostReason("claude", "codex"); got != ReasonRouteRefused {
		t.Fatalf("after codex recovered: %q", got)
	}
	NoteHostOutcome("claude", nil)
	if got := LastHostReason("claude", "codex"); got != "" {
		t.Fatalf("a success left %q", got)
	}
	NoteHostOutcome("", TerminalFailure("claude", FailureDetail{}, 403, cause))
	if got := LastHostReason("claude", "codex"); got != "" {
		t.Fatalf("an outcome with no provider counted: %q", got)
	}
}

// TestAOHFallbackReasonYieldsToPrimarySuccess: a fallback provider's
// reason shows while the primary fails too, and stops once the primary's
// success is newer; a fallback refusal newer than that shows again. The
// primary's own reason always shows.
func TestAOHFallbackReasonYieldsToPrimarySuccess(t *testing.T) {
	resetHostOutcomes()
	t.Cleanup(resetHostOutcomes)
	cause := errors.New("stub")
	expired := TerminalFailure("codex", FailureDetail{Code: "invalid_api_key"}, 0, cause)
	NoteHostOutcome("codex", expired)
	if got := LastHostReason("claude", "codex"); got != ReasonLoginExpired {
		t.Fatalf("fallback refusal before any primary success: %q", got)
	}
	NoteHostOutcome("claude", nil)
	if got := LastHostReason("claude", "codex"); got != "" {
		t.Fatalf("a recovered primary still shows the fallback's: %q", got)
	}
	if got := LastHostReason("codex", "claude"); got != ReasonLoginExpired {
		t.Fatalf("the primary's own reason hidden: %q", got)
	}
	NoteHostOutcome("codex", expired)
	if got := LastHostReason("claude", "codex"); got != ReasonLoginExpired {
		t.Fatalf("a newer fallback refusal hidden: %q", got)
	}
	// After a routing change to a provider with no outcome yet and no
	// fallback, the old providers' reasons are not this daemon's.
	if got := LastHostReason("ollama", ""); got != "" {
		t.Fatalf("an inactive provider's reason counted: %q", got)
	}
	if got := LastHostReason("claude", ""); got != "" {
		t.Fatalf("a fallback turned off still counted: %q", got)
	}
}

// TestAOHHostCallSkipsCutCalls: a leaf's raw refusal from a call its own
// context cut is not noted (codex verify #5); a live call's is, and a
// success is noted either way.
func TestAOHHostCallSkipsCutCalls(t *testing.T) {
	resetHostOutcomes()
	t.Cleanup(resetHostOutcomes)
	expired := &Failure{Provider: "claude", Category: Auth}
	cut, cancel := context.WithCancel(context.Background())
	cancel()
	NoteHostCall(cut, "claude", expired)
	if r := LastHostReason("claude", ""); r != "" {
		t.Fatalf("a timed-out call's 401 noted as %q", r)
	}
	NoteHostCall(context.Background(), "claude", expired)
	if r := LastHostReason("claude", ""); r != ReasonLoginExpired {
		t.Fatalf("live call's 401 = %q, want %q", r, ReasonLoginExpired)
	}
	NoteHostCall(cut, "claude", nil)
	if r := LastHostReason("claude", ""); r != "" {
		t.Fatalf("a success left %q", r)
	}
}

// TestAOHAuthFromCLI: only claude's route comes from its CLI's answer;
// codex has a sign-in file, and a local server has no route.
func TestAOHAuthFromCLI(t *testing.T) {
	if !AuthFromCLI("claude") || AuthFromCLI("codex") || AuthFromCLI("ollama") {
		t.Fatal("AuthFromCLI: claude only")
	}
}
