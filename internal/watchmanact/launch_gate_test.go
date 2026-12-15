package watchmanact

import (
	"testing"

	_ "watchtower/internal/harness/copilot" // a registered kind whose launch is not built yet
)

// A Watchman start naming an agent whose launch is not built yet
// (copilot until Task C8) runs the default agent instead.
func TestKnownAgentSkipsNotLaunchable(t *testing.T) {
	if got := knownAgent("copilot"); got != "" {
		t.Fatalf("knownAgent(copilot) = %q; want the default (\"\")", got)
	}
	if got := knownAgent("codex"); got != "codex" {
		t.Fatalf("knownAgent(codex) = %q", got)
	}
}
