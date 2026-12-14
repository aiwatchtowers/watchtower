package automations_test

import (
	"context"
	"strings"
	"testing"

	"watchtower/internal/agentkind"
	"watchtower/internal/automations"
	"watchtower/internal/db"
	_ "watchtower/internal/harness/copilot" // a registered kind whose launch is not built yet
)

// A default agent whose launch is not built yet (copilot until Task C8,
// harness.LaunchPending) resolves to Claude Code for a run's session start,
// as an unknown one does.
func TestWorkbenchResolver_NotLaunchableDefaultIsClaude(t *testing.T) {
	if agentkind.Kind("copilot").LaunchError() == nil {
		t.Fatal("the fixture kind must be registered and not launchable")
	}
	d := db.OpenTestDB(t)
	wb, _ := newWorkbench(t, d)
	r := automations.NewWorkbenchResolver(d, func() string { return "copilot" }, func(string) bool { return false })
	got, err := r.Workbench(context.Background(), wb)
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultAgent != "claude" {
		t.Fatalf("a not-launchable default_agent resolved to %q; want claude", got.DefaultAgent)
	}
}

// session({agent: "copilot"}) is refused while copilot's launch is not
// built: a validation error, no session started.
func TestSession_NotLaunchableAgentRefused(t *testing.T) {
	rep := sessDryRun(t, []string{"session:start"}, `session({prompt: "x", agent: "copilot"})`, sessWorkbenchScope)
	st := onlySessionStep(t, rep.Steps)
	if st.Status != automations.StepError || !strings.Contains(st.Error, "ValidationError") ||
		!strings.Contains(st.Error, "not available yet") {
		t.Fatalf("step = %s %q; want a ValidationError saying not available yet", st.Status, st.Error)
	}
}
