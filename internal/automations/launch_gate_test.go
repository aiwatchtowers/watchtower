package automations_test

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"

	"watchtower/internal/agentkind"
	"watchtower/internal/automations"
	"watchtower/internal/db"
	_ "watchtower/internal/harness/copilot" // a registered kind whose launch is not built yet
)

// A default agent whose launch is not built yet (copilot until Task C8,
// harness.LaunchPending) stays itself: never Claude Code in its place. The
// workbench still resolves, since shell() needs only its folder.
func TestWorkbenchResolver_NotLaunchableDefaultIsKept(t *testing.T) {
	if agentkind.Kind("copilot").LaunchError() == nil {
		t.Fatal("the fixture kind must be registered and not launchable")
	}
	d := db.OpenTestDB(t)
	wb, folder := newWorkbench(t, d)
	r := automations.NewWorkbenchResolver(d, func() string { return "copilot" }, func(string) bool { return false })
	got, err := r.Workbench(context.Background(), wb)
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultAgent != "copilot" || got.Folder != folder {
		t.Fatalf("resolved = %+v; want default agent copilot in %s", got, folder)
	}
}

// session() without an agent is refused with the reason while the
// workbench's default agent cannot launch: no session of another agent.
func TestSession_NotLaunchableDefaultRefused(t *testing.T) {
	rep := sessDryRunDefault(t, "copilot", []string{"session:start"}, `session({prompt: "x"})`, sessWorkbenchScope)
	st := onlySessionStep(t, rep.Steps)
	reason := agentkind.Kind("copilot").LaunchError().Error()
	if st.Status != automations.StepError || st.Name != "copilot" || !strings.Contains(st.Error, "NotAvailable") ||
		!strings.Contains(st.Error, reason) {
		t.Fatalf("step = %s %s %q; want copilot refused as NotAvailable with %q", st.Name, st.Status, st.Error, reason)
	}
}

// A run waiting on a session it already started resumes that session, though
// the default agent became one that cannot launch.
func TestSession_ResumeAfterDefaultBecameNotLaunchable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSessFixture(t, "claude")
		a := s.seedSession(t, []string{"session:start"}, "", sessScript)
		id := s.enqueue(t, a, db.TriggerManual)
		stop := runExecutor(t, s.exFixture)
		s.waitReason(t, id, db.WaitApp)
		sess := s.launch(t, id, s.sessionStep(t, id).ID)
		s.waitReason(t, id, db.WaitSession)
		stop()
		s.agent = "copilot"
		s.restart()
		stop = runExecutor(t, s.exFixture)
		defer stop()
		s.waitReason(t, id, db.WaitSession)
		s.setSession(t, sess, `finished_at = '2026-10-14T12:30:00.000Z', finish_summary = 'Done'`)
		s.e.Wake()
		if r := s.waitEnded(t, id); r.Status != db.RunSucceeded {
			t.Fatalf("run = %s/%s (%s); want succeeded", r.Status, r.ErrorKind, r.Error)
		}
	})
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
