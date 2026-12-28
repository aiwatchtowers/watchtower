package all

import (
	"slices"
	"testing"

	"watchtower/internal/agentkind"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
)

// PROJ-12 (#3033): when the kept tool calls cannot be read, only the agents
// that report tool calls hold a typed line's Return, so the registry's flag
// says exactly what each adapter does.
func TestToolCallReporters_AreTheAdaptersThatReport(t *testing.T) {
	some := false
	flagged := agentkind.ToolCallReporters()
	for _, h := range harness.All() {
		agent, ok := harness.As[harness.SessionAgent](h)
		if !ok {
			continue
		}
		r, ok := agent.(sessionagent.HookToolReporter)
		reports := ok && r.ReportsToolCalls()
		some = some || reports
		if got := slices.Contains(flagged, agentkind.Kind(h.ID())); got != reports {
			t.Errorf("%s: flagged as reporting tool calls = %v, its adapter reports = %v", h.ID(), got, reports)
		}
	}
	if !some {
		t.Error("no adapter reports tool calls: nothing was compared")
	}
}
