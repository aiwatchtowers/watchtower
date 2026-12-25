package watchmanact

import (
	"testing"

	"watchtower/internal/harness/harnesstest"
)

// A Watchman start naming an agent whose launch is not built yet
// (harness.LaunchPending) runs the default agent instead.
func TestKnownAgentSkipsNotLaunchable(t *testing.T) {
	pending := harnesstest.RegisterLaunchPending(t)
	if got := knownAgent(pending); got != "" {
		t.Fatalf("knownAgent(%s) = %q; want the default (\"\")", pending, got)
	}
	if got := knownAgent("codex"); got != "codex" {
		t.Fatalf("knownAgent(codex) = %q", got)
	}
}
