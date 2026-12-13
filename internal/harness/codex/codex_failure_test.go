package codex

import (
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

func TestCodexHumanQuotaTemplates(t *testing.T) {
	// Display templates from openai/codex rust-v0.166.0
	// codex-rs/protocol/src/error.rs UsageLimitReachedError::fmt.
	for _, message := range []string{
		"You’ve hit your usage limit. Try again later.",
		"You’ve hit your usage limit. Try again at Nov 3rd, 2026 2:30 PM.",
		"You’ve hit your usage limit. To get more access now, send a request to your admin or try again later.",
		"You’ve hit your usage limit. Upgrade to Plus to continue using Codex (https://chatgpt.com/explore/plus), or try again later.",
		"You’ve hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit https://chatgpt.com/settings/usage to purchase more credits or try again later.",
		"You've hit your usage limit. Try again at 2:30 PM.",
		"You’ve hit your usage limit. Visit https://chatgpt.com/settings/usage to purchase more credits or try again later.",
	} {
		f := requireCategory(t, MessageFailure(message, errors.New("diagnostic")), providers.Quota)
		if !f.ResetAt.IsZero() {
			t.Fatal("guessed timezone from a local display reset")
		}
	}
	for _, message := range []string{
		"usage limit reached", "You’ve hit your usage limit, please retry", "You’ve hit your usage limit. Try again at an unknown time.", "Quota exceeded. Check your plan and billing details.",
		"quoted: You’ve hit your usage limit. Try again later.", "You’ve hit your usage limit. Try again later. Model continuation",
	} {
		_ = requireCategory(t, MessageFailure(message, errors.New("diagnostic")), providers.Unknown)
	}
}

func TestCodexNamedModelQuotaRequiresSelectedModel(t *testing.T) {
	// Primary source: codex rust-v0.166.0 protocol/src/error.rs:691-708.
	message := "You’ve hit your usage limit for GPT-5.6-Sol. Switch to another model now, or try again later."
	f := requireCategory(t, ModelMessageFailure(message, "gpt-5.6-sol", errors.New("diagnostic")), providers.Quota)
	if f.Scope != "model" || f.Bucket != "gpt-5.6-sol" {
		t.Fatalf("scope: %+v", f)
	}
	for _, model := range []string{"", "gpt-other", "codex", "gpt-reserve"} {
		_ = requireCategory(t, ModelMessageFailure(message, model, errors.New("diagnostic")), providers.Unknown)
	}
	for _, message := range []string{"You hit your spend cap set in your workspace. Increase your spend cap to continue.", "Your workspace is out of credits. Add credits to continue.", "You’ve hit your usage limit for gpt-5.6-sol. Ask billing.", "You’ve hit your usage limit for promo. Switch to another model now, or try again later."} {
		_ = requireCategory(t, ModelMessageFailure(message, "gpt-5.6-sol", errors.New("diagnostic")), providers.Unknown)
	}
}
