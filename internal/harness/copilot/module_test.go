package copilot

import (
	"slices"
	"testing"

	"watchtower/internal/harness"
)

// TestCopilotModuleSetupOnly: the module registers under copilot with
// Setup only (no session, no LLM facet until their tasks), the install
// recipe and sign-in argv of the spec, and no plan usage (P6).
func TestCopilotModuleSetupOnly(t *testing.T) {
	h, err := harness.Lookup(ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := harness.As[harness.SessionAgent](h); ok {
		t.Error("copilot declares a session agent before Task C2")
	}
	if _, ok := harness.As[harness.LLM](h); ok {
		t.Error("copilot declares an LLM transport before Task C7")
	}
	c := h.Caps()
	if c.Quota || c.LaunchViaCLI || c.AssistantConnectors {
		t.Errorf("caps = %+v, want no quota, CLI launch or connectors", c)
	}
	s := h.Setup()
	if got := s.InstallRecipe(); got != (harness.Install{BrewCask: "copilot-cli", NPM: "@github/copilot"}) {
		t.Errorf("InstallRecipe = %+v", got)
	}
	if got := s.LoginArgv(); !slices.Equal(got, []string{"copilot", "login"}) {
		t.Errorf("LoginArgv = %q", got)
	}
	p, ok := harness.As[harness.Presenter](h)
	if !ok {
		t.Fatal("copilot has no Presentation")
	}
	if got := p.Presentation(); got.Session != nil || got.PlanUsage.HasUsage || got.Copy.NotInstalled == "" {
		t.Errorf("Presentation = %+v", got)
	}
}
