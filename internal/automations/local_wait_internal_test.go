package automations

import (
	"testing"

	"watchtower/internal/digest"
	"watchtower/internal/localonly"
)

func TestModelCallError_KeepsADeferral(t *testing.T) {
	err := modelCallError(&localonly.Waiting{Reason: localonly.OnBattery}, ErrNameTool, "the model call failed: ")
	if !digest.ProviderDeferred(err) {
		t.Errorf("%v is not a deferral any more", err)
	}
	if want := "ToolError: the model call failed: Waiting for power"; err.Error() != want {
		t.Errorf("message = %q, want %q", err, want)
	}
	if err := modelCallError(&localonly.ItemError{Kind: localonly.TooLong}, ErrNameTool, ""); digest.ProviderDeferred(err) {
		t.Errorf("%v became a deferral", err)
	}
}
