package automations_test

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	"watchtower/internal/agentkind"
	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/db"
	"watchtower/internal/harness/harnesstest"
)

// notLaunchable is the fake agent whose launch is not built yet; each test
// that needs it registers it.
const notLaunchable = harnesstest.LaunchPendingID

// A default agent whose launch is not built yet (harness.LaunchPending) stays itself: never Claude Code in its place. The
// workbench still resolves, since shell() needs only its folder.
func TestWorkbenchResolver_NotLaunchableDefaultIsKept(t *testing.T) {
	harnesstest.RegisterLaunchPending(t)
	if agentkind.Kind(notLaunchable).LaunchError() == nil {
		t.Fatal("the fixture kind must be registered and not launchable")
	}
	d := db.OpenTestDB(t)
	wb, folder := newWorkbench(t, d)
	r := automations.NewWorkbenchResolver(d, func() string { return notLaunchable }, func(string) bool { return false })
	got, err := r.Workbench(context.Background(), wb)
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultAgent != notLaunchable || got.Folder != folder {
		t.Fatalf("resolved = %+v; want default agent %s in %s", got, notLaunchable, folder)
	}
}

// session() without an agent is refused with the reason while the
// workbench's default agent cannot launch: no session of another agent.
func TestSession_NotLaunchableDefaultRefused(t *testing.T) {
	harnesstest.RegisterLaunchPending(t)
	rep := sessDryRunDefault(t, notLaunchable, []string{"session:start"}, `session({prompt: "x"})`, sessWorkbenchScope)
	st := onlySessionStep(t, rep.Steps)
	reason := agentkind.Kind(notLaunchable).LaunchError().Error()
	if st.Status != automations.StepError || st.Name != notLaunchable || !strings.Contains(st.Error, "NotAvailable") ||
		!strings.Contains(st.Error, reason) {
		t.Fatalf("step = %s %s %q; want the default refused as NotAvailable with %q", st.Name, st.Status, st.Error, reason)
	}
}

// An unknown default agent (a typo, a wrong case, a removed module) is
// refused by its id, never run as Claude Code. Only an empty one is Claude's
// (TestWorkbenchResolver_ResolvesFolderProtectionAndAgent).
func TestHARNESS02_SessionUnknownDefaultRefused(t *testing.T) {
	for _, def := range []string{"sample-agent", "Codex"} {
		t.Run(def, func(t *testing.T) {
			rep := sessDryRunDefault(t, def, []string{"session:start"}, `session({prompt: "x"})`, sessWorkbenchScope)
			st := onlySessionStep(t, rep.Steps)
			if st.Status != automations.StepError || st.Name != def || !strings.Contains(st.Error, "NotAvailable") ||
				!strings.Contains(st.Error, strconv.Quote(def)) {
				t.Fatalf("step = %s %s %q; want %s refused as NotAvailable by its id", st.Name, st.Status, st.Error, def)
			}
		})
	}
}

// shell() needs only the workbench's folder: it runs with a default agent
// session() refuses, an unknown or a not launchable one.
func TestShell_RunsWithARefusedDefaultAgent(t *testing.T) {
	harnesstest.RegisterLaunchPending(t)
	for _, def := range []string{"sample-agent", notLaunchable} {
		t.Run(def, func(t *testing.T) {
			d := db.OpenTestDB(t)
			wb, _ := newWorkbench(t, d)
			r := automations.NewWorkbenchResolver(d, func() string { return def }, func(string) bool { return false })
			info, err := r.Workbench(context.Background(), wb)
			if err != nil {
				t.Fatal(err)
			}
			if info.DefaultAgent != def {
				t.Fatalf("default agent = %q; want %q kept", info.DefaultAgent, def)
			}
			info.ID, info.Folder = shellWorkbenchID, shellFolder(t)
			out := runShell(t, `return shell("pwd").stdout`, shellCase{perms: []string{`shell:"pwd"`}, shell: realShell(),
				wb: &automationstest.FakeWorkbench{Info: info}}).out
			if out != info.Folder+"\n" {
				t.Fatalf("shell(pwd) = %q; want it run in %s", out, info.Folder)
			}
		})
	}
}

// A run waiting on a session it already started resumes that session, though
// the default agent became one that cannot launch.
func TestSession_ResumeAfterDefaultBecameNotLaunchable(t *testing.T) {
	harnesstest.RegisterLaunchPending(t)
	synctest.Test(t, func(t *testing.T) {
		s := newSessFixture(t, "claude")
		a := s.seedSession(t, []string{"session:start"}, "", sessScript)
		id := s.enqueue(t, a, db.TriggerManual)
		stop := runExecutor(t, s.exFixture)
		s.waitReason(t, id, db.WaitApp)
		sess := s.launch(t, id, s.sessionStep(t, id).ID)
		s.waitReason(t, id, db.WaitSession)
		stop()
		s.agent = notLaunchable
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

// session() naming an agent whose launch is not built is refused: a validation error, no session started.
func TestSession_NotLaunchableAgentRefused(t *testing.T) {
	harnesstest.RegisterLaunchPending(t)
	rep := sessDryRun(t, []string{"session:start"}, `session({prompt: "x", agent: "`+notLaunchable+`"})`, sessWorkbenchScope)
	st := onlySessionStep(t, rep.Steps)
	if st.Status != automations.StepError || !strings.Contains(st.Error, "ValidationError") ||
		!strings.Contains(st.Error, "not available yet") {
		t.Fatalf("step = %s %q; want a ValidationError saying not available yet", st.Status, st.Error)
	}
}
