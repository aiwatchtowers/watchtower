package handlers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
)

// Go twins of SessionStartHandlerTests. What the Desktop's start did itself
// (the launch argv, the work-on prompt, plan first's suffix, Codex's
// launch-args, reuse of the target's session, the 127 launch watch) is the
// session port's (Task 15): these tests pin what the handler asks of the
// port and how it answers the port's refusals.

func (le *lineEnv) setStartGrants(allowed, granted bool) {
	le.t.Helper()
	err := le.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE devices SET start_sessions_allowed = ?, start_sessions_granted = ?`, allowed, granted)
		return err
	})
	if err != nil {
		le.t.Fatal(err)
	}
}

// startEnv is a lineEnv whose phone may type and start sessions.
func startEnv(t *testing.T) *lineEnv {
	le := newLineEnv(t)
	le.setStartGrants(true, true)
	le.lp.startRes = StartResult{SessionID: 42, State: "starting"}
	return le
}

func startParams(wb int64, mode string, planFirst bool, brief any) map[string]any {
	p := map[string]any{"workbench_id": wb, "mode": mode, "plan_first": planFirst, "bring_forward": false}
	if brief != nil {
		p["brief"] = brief
	}
	return p
}

func (le *lineEnv) start(target *int64, params map[string]any) actions.Request {
	var entity *string
	if target != nil {
		entity = entityStr(*target)
	}
	return le.action("session_start", entity, params, le.device)
}

func (le *lineEnv) startOutcome(target *int64, params map[string]any) actions.Outcome {
	return le.h.sessionStartStop(context.Background(), le.start(target, params))
}

func (le *lineEnv) stopOutcome(sid int64) actions.Outcome {
	return le.h.sessionStartStop(context.Background(), le.action("session_stop", entityStr(sid), nil, le.device))
}

// wantStarts compares what the port was asked, Early left out (wantEarly).
func wantStarts(t *testing.T, le *lineEnv, want ...StartRequest) {
	t.Helper()
	got := le.lp.startCalls()
	eq := func(a, b StartRequest) bool {
		return a.Workbench == b.Workbench && a.Agent == b.Agent && a.Place == b.Place && a.Brief == b.Brief &&
			a.PlanFirst == b.PlanFirst && a.OpenExisting == b.OpenExisting && slices.Equal(a.Images, b.Images) &&
			(a.Target == nil) == (b.Target == nil) && (a.Target == nil || *a.Target == *b.Target)
	}
	if !slices.EqualFunc(got, want, eq) {
		t.Fatalf("starts = %+v, want %+v", got, want)
	}
}

// wantEarly checks which of the port's starts were asked for early.
func wantEarly(t *testing.T, starts []StartRequest, want ...bool) {
	t.Helper()
	var got []bool
	for _, r := range starts {
		got = append(got, r.Early != nil)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("early starts = %v, want %v", got, want)
	}
}

func early(params map[string]any) map[string]any {
	params["early"] = true
	return params
}

// A start answers the started session at once.
func TestTheStartEchoCarriesTheSessionAndStage(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")

	out := le.startOutcome(&target, startParams(le.wb, "new", false, nil))

	if out.Status != wire.StatusApplied || out.Result["session_id"] != int64(42) || out.Result["stage"] != "starting" {
		t.Fatalf("outcome %+v", out)
	}
	wantStarts(t, le, StartRequest{Workbench: le.wb, Target: &target})
}

// An early start is answered with the same echo, for a target in both modes
// and without one.
func TestAnEarlyStartEchoCarriesTheSessionAndStage(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")

	for _, out := range []actions.Outcome{
		le.startOutcome(&target, early(startParams(le.wb, "new", false, nil))),
		le.startOutcome(&target, early(startParams(le.wb, "open_existing", false, nil))),
		le.startOutcome(nil, early(startParams(le.wb, "new", false, "Fix it"))),
	} {
		if out.Status != wire.StatusApplied || !maps.Equal(out.Result, map[string]any{"session_id": int64(42), "stage": "starting"}) {
			t.Fatalf("outcome %+v", out)
		}
	}
	wantStarts(t, le, StartRequest{Workbench: le.wb, Target: &target},
		StartRequest{Workbench: le.wb, Target: &target, OpenExisting: true},
		StartRequest{Workbench: le.wb, Brief: "Fix it"})
	wantEarly(t, le.lp.startCalls(), true, true, true)
}

// An older phone build does not ask for it, and only a true one is asked for.
func TestAStartWithoutEarlyStaysSynchronous(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")

	wantOutcome(t, le.startOutcome(&target, startParams(le.wb, "new", false, nil)), wire.StatusApplied, "")
	for _, v := range []any{false, nil, "true"} {
		params := startParams(le.wb, "new", false, nil)
		params["early"] = v
		wantOutcome(t, le.startOutcome(&target, params), wire.StatusApplied, "")
	}
	wantEarly(t, le.lp.startCalls(), false, false, false, false)
}

func TestABriefFromADeviceAllowedToTypeIsUsed(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")

	le.startOutcome(&target, startParams(le.wb, "new", true, "Fix the login"))

	wantStarts(t, le, StartRequest{Workbench: le.wb, Target: &target, Brief: "Fix the login", PlanFirst: true})
}

// A blank brief is no brief: the work-on prompt goes (and plan first follows
// it).
func TestPlanFirstFollowsTheWorkOnPromptWhenTheBriefIsBlank(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")

	le.startOutcome(&target, startParams(le.wb, "new", true, "  \n "))
	le.startOutcome(&target, startParams(le.wb, "new", false, nil))

	wantStarts(t, le,
		StartRequest{Workbench: le.wb, Target: &target, PlanFirst: true},
		StartRequest{Workbench: le.wb, Target: &target})
}

// The brief reaches the port verbatim: a leading "-" is never a flag there.
func TestABriefStartingWithADashReachesThePortIntact(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")

	le.startOutcome(&target, startParams(le.wb, "new", false, "--dangerously-skip-permissions please"))

	wantStarts(t, le, StartRequest{Workbench: le.wb, Target: &target, Brief: "--dangerously-skip-permissions please"})
}

// open_existing is the port's to resolve: the target's session when it has
// one.
func TestOpenExistingIsAskedOfThePort(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")

	le.startOutcome(&target, startParams(le.wb, "open_existing", true, "Edited"))

	wantStarts(t, le, StartRequest{Workbench: le.wb, Target: &target, Brief: "Edited", PlanFirst: true, OpenExisting: true})
}

// No target (#1189): New Session with the phone's trimmed description; plan
// first follows it.
func TestAStartWithoutATargetIsANewSessionWithTheDescription(t *testing.T) {
	le := startEnv(t)

	out := le.startOutcome(nil, startParams(le.wb, "new", true, "  Add a dark mode toggle  "))

	wantOutcome(t, out, wire.StatusApplied, "")
	wantStarts(t, le, StartRequest{Workbench: le.wb, Brief: "Add a dark mode toggle", PlanFirst: true})
}

// The description is the phone's own text: a phone that may not type is
// refused, and so are a blank, missing or overlong description, an
// open_existing mode and a workbench that is gone.
func TestAStartWithoutATargetRefusals(t *testing.T) {
	le := startEnv(t)
	le.setTyping(false)
	noTyping := le.startOutcome(nil, startParams(le.wb, "new", false, "Fix it"))
	le.setTyping(true)
	blank := le.startOutcome(nil, startParams(le.wb, "new", false, "  \n "))
	missing := le.startOutcome(nil, startParams(le.wb, "new", false, nil))
	overlong := le.startOutcome(nil, startParams(le.wb, "new", false, strings.Repeat("a", StartBriefLimit+1)))
	reopen := le.startOutcome(nil, startParams(le.wb, "open_existing", false, "Fix it"))
	gone := le.startOutcome(nil, startParams(le.wb+99, "new", false, "Fix it"))

	wantOutcome(t, noTyping, wire.StatusFailed, reasonDeviceNotAllowed)
	for _, o := range []actions.Outcome{blank, missing, overlong, reopen} {
		wantOutcome(t, o, wire.StatusFailed, reasonInvalidParams)
	}
	wantOutcome(t, gone, wire.StatusFailed, reasonNotFound)
	wantStarts(t, le)
}

// #2720: a start without a target hands its session and brief (trimmed,
// without the plan-first suffix) to NameSession; a target's start, a refused
// start and a start the port fails name nothing.
func TestAStartWithoutATargetIsNamedAfterItsBrief(t *testing.T) {
	le := startEnv(t)
	type named struct {
		session int64
		brief   string
	}
	var got []named
	le.h.d.NameSession = func(session int64, brief string) { got = append(got, named{session, brief}) }
	target := le.target(le.wb, 0, "Ship it")

	wantOutcome(t, le.startOutcome(nil, startParams(le.wb, "new", true, "  Add a dark mode toggle  ")), wire.StatusApplied, "")
	wantOutcome(t, le.startOutcome(&target, startParams(le.wb, "new", false, "Fix the login")), wire.StatusApplied, "")
	wantOutcome(t, le.startOutcome(nil, startParams(le.wb, "new", false, "  ")), wire.StatusFailed, reasonInvalidParams)
	le.lp.startErr = errors.New("launch refused")
	wantOutcome(t, le.startOutcome(nil, startParams(le.wb, "new", false, "Fix it")), wire.StatusFailed, reasonWriteFailed)

	if want := []named{{42, "Add a dark mode toggle"}}; !slices.Equal(got, want) {
		t.Fatalf("named %v, want %v", got, want)
	}
}

// storeStartUpload stores the image wbUploadID as the phone's applied upload
// and returns its path.
func (le *lineEnv) storeStartUpload() string {
	le.t.Helper()
	le.h.d.UploadsDir = resolveDir(le.t)
	err := le.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		return state.MarkDone(tx, actions.WorkbenchUploadPrefix+wbUploadID, wire.StatusApplied, appliedUpload(le.device), nil, time.Unix(0, 0))
	})
	if err != nil {
		le.t.Fatal(err)
	}
	return filepath.Join(le.h.d.UploadsDir, wbUploadID+".jpg")
}

func startImages(params map[string]any, ids any) map[string]any {
	params["upload_ids"] = ids
	return params
}

// The images reach the port as paths next to the brief, which stays the
// phone's own text ("" = the work-on prompt), so StartBriefLimit counts the
// text only and the session is named after it.
func TestSessionStartAppendsImagePaths(t *testing.T) {
	le := startEnv(t)
	path := le.storeStartUpload()
	target := le.target(le.wb, 0, "Ship it")
	ids := []string{wbUploadID}
	longest := strings.Repeat("x", StartBriefLimit)

	wantOutcome(t, le.startOutcome(&target, startImages(startParams(le.wb, "new", false, "Match this"), ids)), wire.StatusApplied, "")
	wantOutcome(t, le.startOutcome(&target, startImages(startParams(le.wb, "new", true, nil), ids)), wire.StatusApplied, "")
	wantOutcome(t, le.startOutcome(nil, startImages(startParams(le.wb, "new", false, longest), ids)), wire.StatusApplied, "")
	wantOutcome(t, le.startOutcome(&target, startImages(startParams(le.wb, "new", false, nil), []string{})), wire.StatusApplied, "")

	wantStarts(t, le,
		StartRequest{Workbench: le.wb, Target: &target, Brief: "Match this", Images: []string{path}},
		StartRequest{Workbench: le.wb, Target: &target, PlanFirst: true, Images: []string{path}},
		StartRequest{Workbench: le.wb, Brief: longest, Images: []string{path}},
		StartRequest{Workbench: le.wb, Target: &target})
}

// Images alone are a task: the session starts and keeps its provisional
// title, as there is no text to name it after.
func TestSessionStartImagesOnlyUntargeted(t *testing.T) {
	le := startEnv(t)
	path := le.storeStartUpload()
	le.h.d.NameSession = func(int64, string) { t.Error("named a session after no text") }
	ids := []string{wbUploadID}

	wantOutcome(t, le.startOutcome(nil, startImages(startParams(le.wb, "new", false, nil), ids)), wire.StatusApplied, "")
	wantOutcome(t, le.startOutcome(nil, startImages(startParams(le.wb, "new", false, "  "), ids)), wire.StatusApplied, "")
	wantOutcome(t, le.startOutcome(nil, startImages(startParams(le.wb, "new", false, nil), []string{})), wire.StatusFailed, reasonInvalidParams)

	want := StartRequest{Workbench: le.wb, Images: []string{path}}
	wantStarts(t, le, want, want)
}

// A device not allowed to type has no images either: its ids are not even
// looked up (an upload still on its way answers no upload_pending), and the
// start is answered as one without them.
func TestSessionStartImagesIgnoredWithoutTyping(t *testing.T) {
	le := startEnv(t)
	le.storeStartUpload()
	target := le.target(le.wb, 0, "Ship it")
	le.setTyping(false)
	pending := []string{"8f1c2b3a-0000-4000-8000-0000000000bb"}

	for _, ids := range [][]string{{wbUploadID}, pending} {
		plain := le.startOutcome(&target, startParams(le.wb, "new", false, nil))
		withImages := le.startOutcome(&target, startImages(startParams(le.wb, "new", false, nil), ids))
		if withImages.Status != plain.Status || withImages.Reason != plain.Reason {
			t.Fatalf("with images %+v, without %+v", withImages, plain)
		}
		wantOutcome(t, le.startOutcome(nil, startImages(startParams(le.wb, "new", false, "Fix it"), ids)), wire.StatusFailed, reasonDeviceNotAllowed)
	}
	wantStarts(t, le)
}

// An image still on its way starts nothing: the phone sends the start again.
func TestSessionStartWithAPendingUploadIsRetryable(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")
	ids := []string{wbUploadID}
	targeted := startImages(startParams(le.wb, "new", false, nil), ids)

	wantOutcome(t, le.startOutcome(&target, targeted), wire.StatusFailed, reasonUploadPending)
	wantOutcome(t, le.startOutcome(nil, startImages(startParams(le.wb, "new", false, "Fix it"), ids)), wire.StatusFailed, reasonUploadPending)
	wantStarts(t, le)

	path := le.storeStartUpload()
	wantOutcome(t, le.startOutcome(&target, targeted), wire.StatusApplied, "")
	wantStarts(t, le, StartRequest{Workbench: le.wb, Target: &target, Images: []string{path}})
}

func TestSessionStartRefusesFiveUploads(t *testing.T) {
	le := startEnv(t)
	le.storeStartUpload()
	target := le.target(le.wb, 0, "Ship it")
	five := slices.Repeat([]string{wbUploadID}, MaxUploadsPerAction+1)

	wantOutcome(t, le.startOutcome(&target, startImages(startParams(le.wb, "new", false, nil), five)), wire.StatusFailed, reasonInvalidParams)
	wantOutcome(t, le.startOutcome(nil, startImages(startParams(le.wb, "new", false, "Fix it"), five)), wire.StatusFailed, reasonInvalidParams)
	wantStarts(t, le)
}

func TestSessionStartRefusesMalformedUploadIDs(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")
	for _, ids := range []any{wbUploadID, []any{7}, map[string]any{}} {
		wantOutcome(t, le.startOutcome(&target, startImages(startParams(le.wb, "new", false, nil), ids)), wire.StatusFailed, reasonInvalidParams)
		wantOutcome(t, le.startOutcome(nil, startImages(startParams(le.wb, "new", false, "Fix it"), ids)), wire.StatusFailed, reasonInvalidParams)
	}
	wantStarts(t, le)
}

// #565: a start needs the owner's start grant, typing and the phone's own
// toggle.
func TestADeviceNotAllowedToStartSessionsFailsDeviceNotAllowed(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")
	for _, g := range []struct{ allowed, granted bool }{{false, true}, {true, false}} {
		le.setStartGrants(g.allowed, g.granted)
		out := le.startOutcome(&target, startParams(le.wb, "new", false, nil))
		if out.Status != wire.StatusFailed || out.Reason != reasonDeviceNotAllowed || out.Message != startNotAllowedLead+macStartAllowStep {
			t.Fatalf("%+v: %+v", g, out)
		}
	}
	wantStarts(t, le)
}

// The agent binary missing (Codex's launch-args, or a launch that exited 127)
// is the agent's own not-found reason and message.
func TestAMissingAgentFailsWithTheAgentsReason(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")
	cases := []struct{ agent, reason, message string }{
		{"claude", "claude_not_found",
			"Claude Code was not found on your login-shell PATH. Install it, or add it to PATH, then Restart."},
		{"codex", "codex_not_found",
			"Codex was not found. Install it, or set agents.codex.path in Watchtower's config, then try again."},
		// A value that is no agent kind of this version is refused as
		// such, never read as another agent's (A7a).
		{"gemini", "not_supported",
			`agent kind "gemini" is not supported by this version (` + agentkind.LaunchChoices("or") + `)`},
	}
	for _, c := range cases {
		le.lp.startErr = &AgentNotFoundError{Agent: c.agent}
		out := le.startOutcome(&target, startParams(le.wb, "new", false, nil))
		if out.Status != wire.StatusFailed || out.Reason != c.reason || out.Message != c.message {
			t.Fatalf("%s: %+v", c.agent, out)
		}
	}
}

func TestThePortsStartRefusalsAreAnswered(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")
	cases := []struct {
		err    error
		reason string
	}{
		{ErrStartNotOnBoard, reasonNotOnBoard},
		{ErrStartInProgress, reasonConflict},
		{ErrStartCleaningUp, reasonConflict},
		{errors.New("launch refused"), reasonWriteFailed},
	}
	for _, c := range cases {
		le.lp.startErr = c.err
		wantOutcome(t, le.startOutcome(&target, startParams(le.wb, "new", false, nil)), wire.StatusFailed, c.reason)
		wantOutcome(t, le.startOutcome(&target, early(startParams(le.wb, "new", false, nil))), wire.StatusFailed, c.reason)
	}
	wantEarly(t, le.lp.startCalls(), false, true, false, true, false, true, false, true)
}

// Another open took the session at the same moment: a conflict in words that
// hold whether that one brings it up or not, not a failed write.
func TestASessionOpenedElsewhereIsAConflict(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")
	le.lp.startErr = fmt.Errorf("session 7: %w", ErrStartRelaunched)
	out := le.startOutcome(&target, startParams(le.wb, "open_existing", false, nil))
	want := "This session was opened somewhere else at the same moment. If it does not appear, open it again."
	if out.Status != wire.StatusFailed || out.Reason != reasonConflict || out.Message != want {
		t.Fatalf("outcome = %+v; want conflict with %q", out, want)
	}
}

// The Mac's default agent cannot be started yet: the phone gets the reason,
// not the generic failure.
func TestANotLaunchableAgentFailsWithItsReason(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")
	refusal := &agentkind.NotLaunchableError{DisplayName: "New Agent", Reason: "not wired"}
	le.lp.startErr = fmt.Errorf("starting: %w", refusal)
	out := le.startOutcome(&target, startParams(le.wb, "new", false, nil))
	if out.Status != wire.StatusFailed || out.Reason != reasonNotSupported || out.Message != refusal.Error() {
		t.Fatalf("outcome = %+v; want not_supported with %q", out, refusal)
	}
}

// An unknown default agent (harness.ErrUnknown from the start) is refused as
// not supported, naming the id, not as a failed write.
func TestAnUnknownDefaultAgentFailsNotSupported(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")
	refusal := harness.Unknown("sample-agent")
	le.lp.startErr = fmt.Errorf("starting: %w", refusal)
	out := le.startOutcome(&target, startParams(le.wb, "new", false, nil))
	if out.Status != wire.StatusFailed || out.Reason != reasonNotSupported || !strings.Contains(out.Message, refusal.Error()) {
		t.Fatalf("outcome = %+v; want not_supported with %q", out, refusal)
	}
}

func TestATargetNotOnABoardFailsNotOnBoard(t *testing.T) {
	le := startEnv(t)
	loose, err := le.db.CreateTarget(db.Target{Text: "Loose", Status: "todo", Priority: "medium", Ownership: "mine", SourceType: "manual"})
	if err != nil {
		t.Fatal(err)
	}

	wantOutcome(t, le.startOutcome(&loose, startParams(le.wb, "new", false, nil)), wire.StatusFailed, reasonNotOnBoard)
	wantStarts(t, le)
}

func TestATargetOfAnotherWorkbenchFailsNotOnBoard(t *testing.T) {
	le := startEnv(t)
	other := le.workbench()
	target := le.target(other, 0, "Ship it")

	wantOutcome(t, le.startOutcome(&target, startParams(le.wb, "new", false, nil)), wire.StatusFailed, reasonNotOnBoard)
	wantStarts(t, le)
}

func TestAMissingTargetOrWorkbenchFailsNotFound(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")
	gone := target + 100

	wantOutcome(t, le.startOutcome(&gone, startParams(le.wb, "new", false, nil)), wire.StatusFailed, reasonNotFound)
	wantOutcome(t, le.startOutcome(&target, startParams(le.wb+100, "new", false, nil)), wire.StatusFailed, reasonNotFound)
	wantStarts(t, le)
}

func TestBadParamsFailInvalidParams(t *testing.T) {
	le := startEnv(t)
	target := le.target(le.wb, 0, "Ship it")
	noFlags := startParams(le.wb, "new", false, nil)
	delete(noFlags, "plan_first")
	nullFlag := startParams(le.wb, "new", false, nil)
	nullFlag["bring_forward"] = nil
	badBrief := startParams(le.wb, "new", false, 7)

	for _, p := range []map[string]any{startParams(le.wb, "resume", false, nil), noFlags, nullFlag, badBrief} {
		wantOutcome(t, le.startOutcome(&target, p), wire.StatusFailed, reasonInvalidParams)
	}
	notATarget := le.action("session_start", &[]string{"abc"}[0], startParams(le.wb, "new", false, nil), le.device)
	wantOutcome(t, le.h.sessionStartStop(context.Background(), notATarget), wire.StatusFailed, reasonInvalidParams)
	wantStarts(t, le)
}

// twin of SessionStartHandlerTests.testBringForwardOnBringsTheWorkbenchForwardAndKeepsTheBoard:
// bring_forward true, once the start is applied, tells Desktop the workbench
// and the new session (it shows them in front, Work on it's focus).
func TestBringForwardOnBringsTheWorkbenchForwardAndKeepsTheBoard(t *testing.T) {
	le := startEnv(t)
	type forward struct{ wb, session int64 }
	var got []forward
	le.h.d.BringForward = func(wb, session int64) { got = append(got, forward{wb, session}) }
	target := le.target(le.wb, 0, "Ship it")
	params := startParams(le.wb, "new", false, nil)
	params["bring_forward"] = true

	out := le.startOutcome(&target, params)

	if out.Status != wire.StatusApplied || !slices.Equal(got, []forward{{le.wb, 42}}) {
		t.Fatalf("outcome %+v, brought forward %v", out, got)
	}
	// A start that fails brings nothing forward.
	got = nil
	le.setStartGrants(false, false)
	if out := le.startOutcome(&target, params); out.Status != wire.StatusFailed || len(got) != 0 {
		t.Fatalf("refused start: outcome %+v, brought forward %v", out, got)
	}
}

// twin of SessionStartHandlerTests.testBringForwardOffStartsInTheBackground:
// nothing on the owner's screen moves.
func TestBringForwardOffStartsInTheBackground(t *testing.T) {
	le := startEnv(t)
	called := false
	le.h.d.BringForward = func(int64, int64) { called = true }
	target := le.target(le.wb, 0, "Ship it")

	out := le.startOutcome(&target, startParams(le.wb, "new", false, nil))

	if out.Status != wire.StatusApplied || called {
		t.Fatalf("outcome %+v, brought forward %v", out, called)
	}
}

// earlyHubEnv is a startEnv whose hubs share one Running (one process) and
// tell what they nudged and brought forward, by hub ("first", then "second").
type earlyHubEnv struct {
	*lineEnv
	told []string
	// startedErr is what Early.Started answered in the last start.
	startedErr error
}

func newEarlyHubEnv(t *testing.T) *earlyHubEnv {
	e := &earlyHubEnv{lineEnv: startEnv(t)}
	e.running = NewRunning()
	e.hub("first")
	e.running.Wait() // its marker pass: tests seed markers, owed ends and hooks
	return e
}

// hub is a hub (re)start in the same process.
func (e *earlyHubEnv) hub(name string) {
	e.deps = e.tell(name)
	e.h = e.register()
}

// tell makes a hub's Deps tell what they are asked for as name's.
func (e *earlyHubEnv) tell(name string) func(*Deps) {
	return func(d *Deps) {
		d.NudgeSlices = func(kinds []string) { e.told = append(e.told, name+" nudge "+strings.Join(kinds, ",")) }
		d.BringForward = func(wb, session int64) {
			e.told = append(e.told, fmt.Sprintf("%s forward %d/%d", name, wb-e.wb, session))
		}
	}
}

// startEarly is an early start whose port calls Started (a new session) or
// not (a reopened one), and its Early.
func (e *earlyHubEnv) startEarly(isNew, bringForward bool) *EarlyStart {
	e.t.Helper()
	e.lp.duringStart = func(r StartRequest) {
		if isNew {
			e.startedErr = r.Early.Started(42)
		}
	}
	params := early(startParams(e.wb, "new", false, "Fix it"))
	params["bring_forward"] = bringForward
	wantOutcome(e.t, e.startOutcome(nil, params), wire.StatusApplied, "")
	starts := e.lp.startCalls()
	got := starts[len(starts)-1].Early
	if got == nil {
		e.t.Fatal("the port was not asked for an early start")
	}
	return got
}

// wantTold checks what the hubs were told since the last look.
func (e *earlyHubEnv) wantTold(want ...string) {
	e.t.Helper()
	if !slices.Equal(e.told, want) {
		e.t.Fatalf("the hubs were told %q, want %q", e.told, want)
	}
	e.told = nil
}

const (
	nudgedFirst  = "first nudge terminal_session"
	forwardFirst = "first forward 0/42"
)

// bring_forward follows the launch, not the answer: a session still being
// placed is shown once it runs, any other one at the answer, and none twice.
func TestBringForwardFollowsTheLaunch(t *testing.T) {
	failure := errors.New("the worktree was not made")
	unsettled := fmt.Errorf("%w: %w", ErrStartNotSettled, failure)
	for _, c := range []struct {
		name               string
		isNew              bool
		bringForward       bool
		finish             error
		atAnswer, atFinish []string
	}{
		{name: "launched after the answer", isNew: true, bringForward: true, atFinish: []string{nudgedFirst, forwardFirst}},
		{name: "failed after the answer", isNew: true, bringForward: true, finish: failure, atFinish: []string{nudgedFirst}},
		{name: "not settled", isNew: true, bringForward: true, finish: unsettled, atFinish: []string{nudgedFirst}},
		{name: "reopened", bringForward: true, atAnswer: []string{forwardFirst}, atFinish: []string{nudgedFirst}},
		{name: "not asked for", isNew: true, atFinish: []string{nudgedFirst}},
		{name: "reopened, not asked for", atFinish: []string{nudgedFirst}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEarlyHubEnv(t)
			got := e.startEarly(c.isNew, c.bringForward)
			if e.startedErr != nil {
				t.Fatalf("Started: %v", e.startedErr)
			}
			e.wantTold(c.atAnswer...)
			got.Finished(42, c.finish)
			e.wantTold(c.atFinish...)
		})
	}
	// The port finishes a refused early start before it answers and never
	// calls Finished: the session is brought forward at the answer.
	t.Run("refused", func(t *testing.T) {
		e := newEarlyHubEnv(t)
		e.sidecarExec(`CREATE TRIGGER no_marker BEFORE INSERT ON early_starts BEGIN SELECT RAISE(ABORT, 'no marker'); END`)
		e.startEarly(true, true)
		if e.startedErr == nil {
			t.Fatal("Started took a start whose marker was not written")
		}
		e.wantTold(forwardFirst)
	})
}

// The background part may end before the port's Start returns: the session is
// still brought forward once.
func TestAFinishBeforeTheAnswerBringsForwardOnce(t *testing.T) {
	e := newEarlyHubEnv(t)
	e.lp.duringStart = func(r StartRequest) {
		if err := r.Early.Started(42); err != nil {
			t.Error(err)
		}
		r.Early.Finished(42, nil)
	}
	params := early(startParams(e.wb, "new", false, "Fix it"))
	params["bring_forward"] = true
	wantOutcome(t, e.startOutcome(nil, params), wire.StatusApplied, "")
	e.wantTold(nudgedFirst, forwardFirst)
}

// A new session's row has to reach the phone with what the background part
// wrote on it, so its end publishes the sessions at once.
func TestAFinishedEarlyStartNudgesTheSessions(t *testing.T) {
	e := newEarlyHubEnv(t)
	got := e.startEarly(true, false)
	e.wantTold()
	got.Finished(42, errors.New("the worktree was not made"))
	e.wantTold(nudgedFirst)
}

// A hub without a writer of late echoes hears the end too. One without a
// window and a publisher has nothing to hear it with, and the end passes.
func TestAFinishReachesAHubWithoutLateEchoes(t *testing.T) {
	e := newEarlyHubEnv(t)
	adjust := e.deps
	e.deps = func(d *Deps) { adjust(d); d.LateEcho = nil }
	e.h = e.register()
	e.startEarly(true, true).Finished(42, nil)
	e.wantTold(nudgedFirst, forwardFirst)

	e.deps = nil
	e.h = e.register()
	e.startEarly(true, true).Finished(42, nil)
	e.wantTold()
}

func TestAFinishAfterTheHubStoppedTouchesNothing(t *testing.T) {
	e := newEarlyHubEnv(t)
	got := e.startEarly(true, true)
	e.h.StopRunning()
	// The stopped hub's sidecar is closed by its runtime: whatever still goes
	// through its dependencies fails, and shows in the log.
	if err := e.store.Close(); err != nil {
		t.Fatal(err)
	}
	var logged strings.Builder
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	got.Finished(42, nil)

	e.wantTold()
	if logged.Len() != 0 || len(e.echoes.items) != 0 {
		t.Fatalf("logged %q, late echoes %+v", logged.String(), e.echoes.items)
	}
}

func TestAFinishAfterAHubChangeGoesThroughTheNewHub(t *testing.T) {
	e := newEarlyHubEnv(t)
	got := e.startEarly(true, true)
	e.hub("second")

	got.Finished(42, nil)

	e.wantTold("second nudge terminal_session", "second forward 0/42")
}

// MARK: - Stop

// A stop of a session that has already ended on a tower with a session host
// is applied with no Stop sent: what the phone asked for holds (a stop racing
// the session's own exit, or a retry of one that worked) (#2577).
func TestStopOnAStoppedSessionIsAppliedWithNoRequest(t *testing.T) {
	le := startEnv(t)
	sid := le.agentSession("claude")

	wantOutcome(t, le.stopOutcome(sid), wire.StatusApplied, "")
	exited := le.liveSession()
	le.lp.fakePort.mu.Lock()
	run := le.lp.live[exited]
	run.Exited = true
	le.lp.live[exited] = run
	le.lp.fakePort.mu.Unlock()
	wantOutcome(t, le.stopOutcome(exited), wire.StatusApplied, "")
	if len(le.lp.stopCalls()) != 0 {
		t.Fatalf("stops %v", le.lp.stopCalls())
	}
}

// hostlessPort is the hub's noSessionHost (internal/hub/wiring.go) over a
// linePort: no session is live, and a Stop fails.
type hostlessPort struct{ *linePort }

func (hostlessPort) Live(context.Context, int64) (LiveRun, bool, error) { return LiveRun{}, false, nil }
func (hostlessPort) Stop(context.Context, int64) error {
	return errors.New("hub: no session host")
}
func (hostlessPort) StopLaunch(context.Context, int64, uint64) error {
	return errors.New("hub: no session host")
}
func (hostlessPort) Hostless() {}

// On a hub without a session host a stop of a board session the phone still
// lists is failed session_not_running, never applied (#2577).
func TestStopOnAHostWithoutASessionHostFailsNotRunning(t *testing.T) {
	le := startEnv(t)
	sid := le.agentSession("claude")
	le.lp.start(sid) // live on the fake, but this hub has no host to ask
	le.last.StopRunning()
	h := Register(actions.NewDispatcher(), Deps{
		DB: le.db, Store: le.store, Sessions: hostlessPort{le.lp},
		Clock: le.clock.Now, LateEcho: le.echoes.add, Timeout: le.timeout, Running: le.running,
		Unfinished: le.unfinished,
	})
	h.StartRunning()
	le.last, le.h = h, h

	out := le.stopOutcome(sid)
	wantOutcome(t, out, wire.StatusFailed, reasonSessionNotRunning)
	if out.Message == "" {
		t.Fatal("a failed stop without a sentence")
	}
	if len(le.lp.stopCalls()) != 0 {
		t.Fatalf("stops %v", le.lp.stopCalls())
	}
}

// A stop needs the typing grant, as an interrupt does (whoever may type Esc
// into a session may stop it); a refused one sends no Stop. The start grant
// is not asked for (#2577).
func TestStopFromADeviceNotAllowedToTypeFailsDeviceNotAllowed(t *testing.T) {
	le := startEnv(t)
	sid := le.liveSession()
	le.setTyping(false)
	out := le.stopOutcome(sid)
	if out.Status != wire.StatusFailed || out.Reason != reasonDeviceNotAllowed || out.Message != stopNotAllowedLead {
		t.Fatalf("Mac hub: %+v", out)
	}
	le.h.d.ServerHost = true
	out = le.stopOutcome(sid)
	want := stopNotAllowedLead + ". On your tower, run:\nwatchtower hub allow " + le.device.String() + " typing"
	if out.Status != wire.StatusFailed || out.Reason != reasonDeviceNotAllowed || out.Message != want {
		t.Fatalf("server hub: %+v", out)
	}
	if len(le.lp.stopCalls()) != 0 {
		t.Fatalf("stops %v", le.lp.stopCalls())
	}

	le.setTyping(true)
	le.setStartGrants(false, false)
	wantOutcome(t, le.stopOutcome(sid), wire.StatusApplied, "")
	if !slices.Equal(le.lp.stopCalls(), []int64{sid}) || !slices.Equal(le.lp.launchCalls(), []uint64{1}) {
		t.Fatalf("stops %v, launches %v", le.lp.stopCalls(), le.lp.launchCalls())
	}
}

// Grants that cannot be read are write_failed with a sentence, for a stop
// and a start alike, never device_not_allowed.
func TestUnreadableGrantsFailAStopAndAStartWriteFailed(t *testing.T) {
	le := startEnv(t)
	sid := le.liveSession()
	target := le.target(le.wb, 0, "Ship it")
	err := le.store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`ALTER TABLE devices RENAME TO devices_gone`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	for name, out := range map[string]actions.Outcome{
		"stop":       le.stopOutcome(sid),
		"start":      le.startOutcome(&target, startParams(le.wb, "new", false, nil)),
		"untargeted": le.startOutcome(nil, startParams(le.wb, "new", false, "Do it")),
	} {
		if out.Status != wire.StatusFailed || out.Reason != reasonWriteFailed || out.Message != grantsUnreadableMessage {
			t.Errorf("%s: %+v", name, out)
		}
	}
	if len(le.lp.stopCalls()) != 0 {
		t.Fatalf("stops %v", le.lp.stopCalls())
	}
	wantStarts(t, le)
}

// The Stop is bound to the launch the handler read: one that ended before
// the Stop reached it, with nothing running now, is applied (#2577).
func TestAStopWhoseRunEndedMeanwhileIsApplied(t *testing.T) {
	le := startEnv(t)
	sid := le.liveSession()
	le.lp.mu.Lock()
	le.lp.duringStop = func() error {
		le.lp.fakePort.mu.Lock()
		delete(le.lp.live, sid)
		le.lp.fakePort.mu.Unlock()
		return ErrRunChanged
	}
	le.lp.mu.Unlock()

	wantOutcome(t, le.stopOutcome(sid), wire.StatusApplied, "")
	if len(le.lp.stopCalls()) != 0 {
		t.Fatalf("stops %v", le.lp.stopCalls())
	}
}

// A session that relaunched between the read and the Stop keeps its new
// launch running: the phone is told to stop it again (#2577).
func TestAStopWhoseSessionRelaunchedMeanwhileFailsConflict(t *testing.T) {
	le := startEnv(t)
	sid := le.liveSession()
	le.lp.mu.Lock()
	le.lp.duringStop = func() error {
		le.lp.fakePort.mu.Lock()
		run := le.lp.live[sid]
		run.Run = 2
		le.lp.live[sid] = run
		le.lp.fakePort.mu.Unlock()
		return ErrRunChanged
	}
	le.lp.mu.Unlock()

	out := le.stopOutcome(sid)
	wantOutcome(t, out, wire.StatusFailed, reasonConflict)
	if out.Message != sessionRestartedMessage {
		t.Fatalf("message %q", out.Message)
	}
	if len(le.lp.stopCalls()) != 0 {
		t.Fatalf("stops %v", le.lp.stopCalls())
	}
}

// A database error reaches the log by its class and the phone as a sentence,
// never as the error's text (#2577).
func TestAStopsReadFailureAnswersASentenceNotTheErrorText(t *testing.T) {
	le := startEnv(t)
	sid := le.liveSession()
	if _, err := le.db.Exec(`ALTER TABLE terminal_sessions RENAME TO terminal_sessions_gone`); err != nil {
		t.Fatal(err)
	}

	out := le.stopOutcome(sid)
	wantOutcome(t, out, wire.StatusFailed, reasonWriteFailed)
	if out.Message != sessionUnreadableMessage || strings.Contains(out.Message, "terminal_sessions") {
		t.Fatalf("message %q", out.Message)
	}
}

// A session host that cannot be reached is a sentence too, not the port's
// error.
func TestAStopsHostFailureAnswersASentenceNotTheErrorText(t *testing.T) {
	le := startEnv(t)
	sid := le.liveSession()
	le.lp.fakePort.mu.Lock()
	le.lp.liveErr = errors.New("dial unix /tmp/acme/session-host.sock: connect: refused")
	le.lp.fakePort.mu.Unlock()

	out := le.stopOutcome(sid)
	wantOutcome(t, out, wire.StatusFailed, reasonWriteFailed)
	if out.Message != sessionHostUnreachableMessage {
		t.Fatalf("message %q", out.Message)
	}
}

func TestStopOnALiveSessionStopsItOnce(t *testing.T) {
	le := startEnv(t)
	sid := le.liveSession()

	wantOutcome(t, le.stopOutcome(sid), wire.StatusApplied, "")
	if !slices.Equal(le.lp.stopCalls(), []int64{sid}) || !slices.Equal(le.lp.launchCalls(), []uint64{1}) {
		t.Fatalf("stops %v, launches %v", le.lp.stopCalls(), le.lp.launchCalls())
	}
}

func TestStopOnACodexBoardSessionIsAppliedAndOnAShellFailsNotFound(t *testing.T) {
	le := startEnv(t)
	codex := le.agentSession("codex")
	le.lp.start(codex)
	shell := le.agentSession("shell")
	le.lp.start(shell)

	wantOutcome(t, le.stopOutcome(codex), wire.StatusApplied, "")
	wantOutcome(t, le.stopOutcome(shell), wire.StatusFailed, reasonNotFound)
	if !slices.Equal(le.lp.stopCalls(), []int64{codex}) {
		t.Fatalf("stops %v", le.lp.stopCalls())
	}
}

func TestStopOnAnUnknownOrNonBoardSessionFailsNotFound(t *testing.T) {
	le := startEnv(t)
	res, err := le.db.Exec(`INSERT INTO terminal_sessions (kind, title, folder_path, agent_session_id)
		VALUES ('claude', 'Loose', '/tmp/acme', '00000000-0000-4000-8000-000000000099')`)
	if err != nil {
		t.Fatal(err)
	}
	loose, _ := res.LastInsertId()

	wantOutcome(t, le.stopOutcome(9999), wire.StatusFailed, reasonNotFound)
	wantOutcome(t, le.stopOutcome(loose), wire.StatusFailed, reasonNotFound)
	if len(le.lp.stopCalls()) != 0 {
		t.Fatalf("stops %v", le.lp.stopCalls())
	}
}

func TestEverySessionKindHasANudge(t *testing.T) {
	for _, k := range append(append(slices.Clone(inputKinds), startStopKinds...), sessionCloseKind, "watchman_start") {
		if len(NudgeTable[k]) == 0 {
			t.Errorf("%s has no NudgeTable entry", k)
		}
	}
}
