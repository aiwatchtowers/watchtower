package all_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness"
	_ "watchtower/internal/harness/all"
)

// What each agent's import stores (agentlog's transcript parser and the
// modules' analytics): a rate counts only the agents that store its event.
// An agent that starts to store one flips its flag here.
func TestAnalyticsReport_MeasuredEvents(t *testing.T) {
	type counts struct{ compactions, denials bool }
	want := map[harness.ID]counts{
		"claude":   {compactions: true, denials: true},
		"codex":    {},
		"agy":      {compactions: true, denials: true},
		"copilot":  {denials: true},
		"opencode": {},
	}
	got := map[harness.ID]counts{}
	for _, h := range harness.All() {
		if _, ok := harness.As[harness.SessionAgent](h); !ok {
			continue // runs no sessions
		}
		a, ok := harness.As[harness.Analytics](h)
		require.True(t, ok, "%s has no Analytics facet", h.ID())
		r := a.AnalyticsReport()
		got[h.ID()] = counts{r.CountsCompactions, r.CountsDenials}
	}
	assert.Equal(t, want, got)
}
