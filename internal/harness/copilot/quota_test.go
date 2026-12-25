package copilot

import (
	"testing"

	"watchtower/internal/harness"
	"watchtower/internal/harness/conformance"
	"watchtower/internal/planusage"
)

// TestCopilotQuotaCapsOff pins plan limits branch B (C0 capture 0.7: the
// CLI has no account-wide quota read-out, only session totals): the module
// has no PlanUsage facet and no conformance replayer, so the conformance
// suite runs no planusage cell for it; Caps.Quota and the LLM row's Quota
// stay false (the fallback and the quota status read them); the plan-usage
// panel row is off; and planusage knows no copilot subscription source, so
// `usage plans --provider` cannot reach it; the daemon's poller list is a
// separate literal in cmd, held to the sources by
// TestPlanProviders_OnlySubscriptionSources.
// When a later CLI gains a read-out, plan branch A replaces this test.
func TestCopilotQuotaCapsOff(t *testing.T) {
	h, err := harness.Lookup(ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := harness.As[harness.PlanUsage](h); ok {
		t.Error("copilot implements PlanUsage; branch B has no read-out")
	}
	if _, ok := harness.As[conformance.PlanUsageReplayer](h); ok {
		t.Error("copilot implements ReplayPlanUsage without a PlanUsage facet")
	}
	c := h.Caps()
	if c.Quota || c.LLM.Quota {
		t.Errorf("Caps.Quota = %v, Caps.LLM.Quota = %v, want both false", c.Quota, c.LLM.Quota)
	}
	if _, ok := c.Unsupported["planusage/buckets"]; ok {
		t.Error("Caps.Unsupported declares planusage/buckets, a cell the suite never runs for a module without PlanUsage")
	}
	p, ok := harness.As[harness.Presenter](h)
	if !ok {
		t.Fatal("copilot has no Presentation")
	}
	if got := p.Presentation().PlanUsage; got != (harness.PlanUsageCopy{}) {
		t.Errorf("Presentation().PlanUsage = %+v, want the zero row (no usage, no notice)", got)
	}
	if planusage.HasSource(string(ID)) {
		t.Error("planusage has a copilot subscription source")
	}
	for _, s := range planusage.Sources() {
		if s == string(ID) {
			t.Error("planusage.Sources lists copilot")
		}
	}
}
