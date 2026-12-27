package claude

import (
	"errors"
	"testing"

	"watchtower/internal/providers"
)

// A result not marked is_error is not a failure, even with a limit text in
// it: the batch reader only types an is_error result.
func TestReplayFailure_SuccessIsNoFailure(t *testing.T) {
	err := module{}.ReplayFailure([]byte(`[{"type":"result","subtype":"success","is_error":false,"result":"You've hit your limit"}]`))
	var f *providers.Failure
	if err == nil || errors.As(err, &f) {
		t.Fatalf("a success replays as %v", err)
	}
	if got := (module{}).ClassifyFailure(err); got.Category == providers.Quota {
		t.Fatalf("a success classifies as a quota: %+v", got)
	}
}
