package sources

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"
	"time"

	"watchtower/internal/db"
)

// Go twins of TerminalSessionSliceTests (the summary runner's tests move
// with the runner). The Undo batch (hiddenIDs) and the shown-over background
// count (displayOver) reach the hub as the Desktop's view (desktop_view).

type sessionRig struct {
	t       *testing.T
	d       *db.DB
	now     time.Time
	started time.Time
}

func newSessionRig(t *testing.T) *sessionRig {
	now := time.Now().UTC()
	return &sessionRig{t: t, d: db.OpenTestDB(t), now: now, started: now.Add(-10 * time.Minute)}
}

// stamp is an agent_state_at stamp offset after the run started, in Go's
// layout (UTC, milliseconds).
func (r *sessionRig) stamp(offset time.Duration) string {
	return db.AgentStateStamp(r.started.Add(offset))
}

func (r *sessionRig) source(live []int64, clock time.Time, summary func(int64, int64) (ReportSummary, bool)) *TerminalSessionSource {
	runs := map[int64]time.Time{}
	for _, id := range live {
		runs[id] = r.started
	}
	if clock.IsZero() {
		clock = r.now
	}
	return TerminalSessions(r.d, TerminalSessionOptions{
		Liveness:      func() Liveness { return Liveness{Runs: runs} },
		ReportSummary: summary,
		Now:           func() time.Time { return clock },
	})
}

type stateSeed struct {
	state      *string
	at         time.Duration
	finished   bool
	failed     *string // agent_error of a StopFailure
	background *int
	shells     *int // agent_background_shells (board #1712)
	bgAt       *time.Duration
}

func (r *sessionRig) setState(id int64, s stateSeed) {
	r.t.Helper()
	if s.at == 0 {
		s.at = time.Second
	}
	at := r.stamp(s.at)
	var stateAt, finished, failedAt, bgAt any
	if s.state != nil {
		stateAt = at
	}
	if s.finished {
		finished = at
	}
	agentErr := ""
	if s.failed != nil {
		failedAt, agentErr = at, *s.failed
	}
	if s.background != nil {
		off := s.at
		if s.bgAt != nil {
			off = *s.bgAt
		}
		bgAt = r.stamp(off)
	}
	exec(r.t, r.d, `UPDATE terminal_sessions SET agent_state = ?, agent_state_at = ?, finished_at = ?,
    agent_failed_at = ?, agent_error = ?, agent_background = ?, agent_background_at = ?,
    agent_background_shells = ? WHERE id = ?`,
		s.state, stateAt, finished, failedAt, agentErr, s.background, bgAt, s.shells, id)
}

func countsOf(t *testing.T, d *db.DB, s *TerminalSessionSource) map[int64]sessionCounts {
	t.Helper()
	var out map[int64]sessionCounts
	err := readTx(context.Background(), d, func(tx *sql.Tx) error {
		var err error
		out, err = s.counts(context.Background(), tx)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTerminalSessionMatchesKitFixtureKeys(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	target := insertTarget(t, r.d, project, targetSeed{})
	session := insertSession(t, r.d, project, sessionSeed{target: &target})
	insertAsk(t, r.d, project, askSeed{session: &session})
	insertAsk(t, r.d, project, askSeed{session: &session, status: "answered", answer: "Yes"})
	summary := func(_, id int64) (ReportSummary, bool) {
		return ReportSummary{TargetID: &target, Done: 1, Total: 2, Merged: 1, MergedStale: true, PRLine: "PR #175 open"},
			id == session
	}
	p := payloads(t, r.source([]int64{session}, time.Time{}, summary))[session]
	assertWireShape(t, p, kitFixture(t, "workbench/terminal_session.json"),
		"title_clipped", "target_id", "state_at", "state_caption_clipped", "oldest_ask_id",
		"finish_summary_clipped", "agent_error_clipped", "report_target_id", "report_done",
		"report_total", "report_merged", "report_merged_stale", "report_pr_line", "report_pr_line_clipped",
		"watch_issue", "watch_help", "folder", "parent_session_id")
	keys := allKeys(p)
	for _, k := range neverPublishedKeys {
		if keys[k] {
			t.Errorf("carries %s", k)
		}
	}
	if p["agent"] != "claude_code" || p["state_kind"] != "waiting_on_ask" || num(p["open_asks"]) != 1 ||
		num(p["closed_asks"]) != 1 || p["live"] != true || num(p["report_done"]) != 1 || num(p["report_target_id"]) != target ||
		num(p["report_merged"]) != 1 || p["report_merged_stale"] != true {
		t.Errorf("payload = %v", p)
	}
}

// starting is this process's word on a start in flight, not the row's: true
// while it says so, then false, and false when nothing tells.
func TestTerminalSessionCarriesStarting(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	placed := insertSession(t, r.d, project, sessionSeed{})
	other := insertSession(t, r.d, project, sessionSeed{})
	src := r.source(nil, time.Time{}, nil)
	want := func(when string, placedStarts bool) {
		t.Helper()
		all := payloads(t, src)
		if all[placed]["starting"] != placedStarts || all[other]["starting"] != false {
			t.Fatalf("%s: starting = %v and %v, want %v and false", when, all[placed]["starting"], all[other]["starting"], placedStarts)
		}
	}
	want("nothing tells", false)
	inFlight := map[int64]bool{placed: true}
	src.o.Starting = func(id int64) bool { return inFlight[id] }
	want("in flight", true)
	delete(inFlight, placed)
	want("ended", false)
}

// A start that never ran (#4097) goes out as failed with its reason, while the
// row's state is still the failure's own write. state_at stays null, as for any
// session that does not run, so the push alerts skip it.
func TestTerminalSessionCarriesALaunchFailure(t *testing.T) {
	const reason = "claude was not found"
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	fail := func(at time.Duration) int64 {
		t.Helper()
		id := insertSession(t, r.d, project, sessionSeed{})
		if err := r.d.SetTerminalSessionLaunchError(context.Background(), id, reason, r.started.Add(at)); err != nil {
			t.Fatal(err)
		}
		return id
	}
	failed, reported, finished, rerun, live := fail(time.Second), fail(time.Second), fail(time.Second), fail(time.Second), fail(time.Second)
	exec(t, r.d, `UPDATE terminal_sessions SET agent_state_at = ? WHERE id = ?`, r.stamp(2*time.Second), reported)
	exec(t, r.d, `UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, r.stamp(2*time.Second), finished)
	exec(t, r.d, `UPDATE terminal_sessions SET agent_state = NULL, agent_state_at = NULL, agent_failed_at = NULL, agent_error = '' WHERE id = ?`, rerun)
	never := insertSession(t, r.d, project, sessionSeed{})

	src := r.source([]int64{live}, time.Time{}, nil)
	all := payloads(t, src)
	for _, c := range []struct {
		name  string
		id    int64
		kind  string
		error string
		live  bool
	}{
		{"failed to launch", failed, "failed", reason, false},
		{"a later state", reported, "not_started", "", false},
		{"finished since", finished, "finished", "", false},
		{"launched again since", rerun, "not_started", "", false},
		{"live, its last turn failed", live, "failed", reason, true},
		{"never ran", never, "not_started", "", false},
	} {
		p := all[c.id]
		if p["state_kind"] != c.kind || p["agent_error"] != c.error || p["live"] != c.live || p["starting"] != false {
			t.Errorf("%s: state_kind %v, agent_error %q, live %v, starting %v; want %s, %q, %v, false",
				c.name, p["state_kind"], p["agent_error"], p["live"], p["starting"], c.kind, c.error, c.live)
		}
		if at := p["state_at"]; c.id == failed && at != nil {
			t.Errorf("%s: state_at %v, want null", c.name, at)
		}
	}
	if c := countsOf(t, r.d, src)[project]; c.Failed != 2 || c.NotRunning != 3 {
		t.Errorf("counts = %+v, want 2 failed and 3 not running", c)
	}
}

// Board #1008: report_merged is present with the summary (0 when none) and
// report_merged_stale only when true, as the Desktop slice writes them; no
// summary, no keys.
func TestTerminalSessionMergedShareWire(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	withSummary := insertSession(t, r.d, project, sessionSeed{})
	without := insertSession(t, r.d, project, sessionSeed{})
	summary := func(_, id int64) (ReportSummary, bool) {
		return ReportSummary{Done: 1, Total: 2}, id == withSummary
	}
	ps := payloads(t, r.source([]int64{withSummary, without}, time.Time{}, summary))
	p := ps[withSummary]
	if v, ok := p["report_merged"]; !ok || num(v) != 0 {
		t.Errorf("report_merged = %v, %v; want present, 0", v, ok)
	}
	if _, ok := p["report_merged_stale"]; ok {
		t.Errorf("report_merged_stale present when checked: %v", p)
	}
	for _, k := range []string{"report_merged", "report_merged_stale"} {
		if _, ok := ps[without][k]; ok {
			t.Errorf("%s without a summary: %v", k, ps[without])
		}
	}
}

func TestCodexVisiblePermissionDialogDrivesTheCardAndCounts(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	id := insertSession(t, r.d, project, sessionSeed{kind: "codex"})
	live := Liveness{Runs: map[int64]time.Time{id: r.started}, CodexPermissionPrompts: map[int64]bool{}}
	source := TerminalSessions(r.d, TerminalSessionOptions{Liveness: func() Liveness { return live }})
	cases := []struct {
		name, hook string
		prompt     *bool
		kind       string
		timed      bool
	}{
		{"auto review while the UI keeps working", "approval", ptr(false), "working", false},
		{"real dialog before the hook", "working", ptr(true), "needs_approval", false},
		{"real dialog with the hook", "approval", ptr(true), "needs_approval", true},
		{"no screen signal", "approval", nil, "needs_approval", true},
		{"other hook states still resolve normally", "waiting", ptr(false), "stopped", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r.setState(id, stateSeed{state: ptr(tc.hook)})
			delete(live.CodexPermissionPrompts, id)
			if tc.prompt != nil {
				live.CodexPermissionPrompts[id] = *tc.prompt
			}
			p := payloads(t, source)[id]
			_, timed := p["state_at"]
			if p["state_kind"] != tc.kind || timed != tc.timed {
				t.Fatalf("card kind %v, has time %v, want %s, %v", p["state_kind"], timed, tc.kind, tc.timed)
			}
			counts := countsOf(t, r.d, source)[project]
			if (counts.NeedsApproval == 1) != (tc.kind == "needs_approval") {
				t.Fatalf("workbench counts %+v for %s", counts, tc.kind)
			}
		})
	}
}

// Every kind of §4b, resolved from the stored row, carries the Mac's tone,
// caption and glyph (SessionStatePresentation).
func TestEveryStateKindPublishesTheMacsPresentation(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	type want struct{ kind, caption, glyph, tone string }
	cases := []struct {
		name string
		live bool
		seed func(id int64)
		want want
	}{
		{"working", true, func(id int64) { r.setState(id, stateSeed{state: ptr("working")}) },
			want{"working", "Working", "", "green"}},
		{"running", true, func(int64) {}, want{"running", "Running", "", "green"}},
		{"waiting on an ask", false, func(id int64) { insertAsk(t, r.d, project, askSeed{session: &id}) },
			want{"waiting_on_ask", "Waiting for you · ask #", "questionmark", "orange"}},
		{"needs approval", true, func(id int64) { r.setState(id, stateSeed{state: ptr("approval")}) },
			want{"needs_approval", "Needs approval", "hand.raised.fill", "orange"}},
		{"finished", false, func(id int64) { r.setState(id, stateSeed{finished: true}) },
			want{"finished", "Finished", "checkmark", "blue"}},
		{"finished with open asks", false, func(id int64) {
			r.setState(id, stateSeed{finished: true})
			insertAsk(t, r.d, project, askSeed{session: &id})
			insertAsk(t, r.d, project, askSeed{session: &id})
		}, want{"finished", "Finished · 2 asks open", "checkmark", "orange"}},
		{"stopped", true, func(id int64) { r.setState(id, stateSeed{state: ptr("waiting")}) },
			want{"stopped", "Idle", "pause.fill", "secondary"}},
		// #411: agents working has no wire kind; it goes out as working.
		{"agents working", true, func(id int64) { r.setState(id, stateSeed{state: ptr("waiting"), background: ptr(2)}) },
			want{"working", "2 agents working", "person.2.fill", "green"}},
		{"failed with an error", true, func(id int64) { r.setState(id, stateSeed{state: ptr("waiting"), failed: ptr("rate_limit")}) },
			want{"failed", "Error: rate limit", "exclamationmark", "red"}},
		{"failed with an empty error", true, func(id int64) { r.setState(id, stateSeed{state: ptr("waiting"), failed: ptr("")}) },
			want{"failed", "Stopped on an error", "exclamationmark", "red"}},
		// No age: the caption never ticks.
		{"not started", false, func(int64) {}, want{"not_started", "Not running", "", "secondary"}},
		// #1712: background shells alone go out as working too, with their
		// own caption and glyph; agents win the caption beside them.
		{"background shell", true, func(id int64) {
			r.setState(id, stateSeed{state: ptr("waiting"), background: ptr(0), shells: ptr(1)})
		}, want{"working", "Background task running", "hourglass", "green"}},
		{"background shells", true, func(id int64) {
			r.setState(id, stateSeed{state: ptr("waiting"), background: ptr(0), shells: ptr(2)})
		}, want{"working", "2 background tasks running", "hourglass", "green"}},
		{"agents and a shell", true, func(id int64) {
			r.setState(id, stateSeed{state: ptr("waiting"), background: ptr(1), shells: ptr(1)})
		}, want{"working", "1 agent working", "person.2.fill", "green"}},
		// #1945: an ask in the spec review author loop, turn over.
		{"spec review", true, func(id int64) {
			r.setState(id, stateSeed{state: ptr("waiting")})
			hideInSpecLoop(t, r.d, project, id, 1)
			hideInSpecLoop(t, r.d, project, id, 2)
		}, want{"spec_review", "Spec review · round 2", "doc.text.magnifyingglass", "green"}},
		// §3.5 (U6): a working codex row the Mac cannot watch.
		{"working, not watched", true, func(id int64) {
			r.setState(id, stateSeed{state: ptr("working")})
			exec(t, r.d, `UPDATE terminal_sessions SET kind = 'codex', agent_watch_issue = 'compressed' WHERE id = ?`, id)
		}, want{"working", "Working · not watched", "", "green"}},
	}
	ids := make([]int64, len(cases))
	var live []int64
	for i, c := range cases {
		ids[i] = insertSession(t, r.d, project, sessionSeed{})
		c.seed(ids[i])
		if c.live {
			live = append(live, ids[i])
		}
	}
	all := payloads(t, r.source(live, time.Time{}, nil))
	for i, c := range cases {
		p := all[ids[i]]
		caption, _ := p["state_caption"].(string)
		if p["state_kind"] != c.want.kind || !strings.HasPrefix(caption, c.want.caption) ||
			p["state_glyph"] != c.want.glyph || p["state_tone"] != c.want.tone ||
			p["live"] != c.live || p["is_ring"] != !c.live {
			t.Errorf("%s: %v", c.name, p)
		}
		if c.name == "spec review" {
			if _, ok := p["oldest_ask_id"]; ok || num(p["open_asks"]) != 0 {
				t.Errorf("spec review shows its loop asks: %v", p)
			}
		}
	}
	if p := all[ids[8]]; p["agent_error"] != "rate_limit" {
		t.Errorf("agent_error = %v", p["agent_error"])
	}
	if p := all[ids[len(ids)-1]]; p["watch_issue"] != "compressed" {
		t.Errorf("watch_issue = %v", p["watch_issue"])
	}
	for i := range ids[:len(ids)-1] {
		if _, has := all[ids[i]]["watch_issue"]; has {
			t.Errorf("%s carries watch_issue", cases[i].name)
		}
	}
}

// A not-watched session carries the Mac's tooltip text for its issue (U6),
// so the phone shows it as given: the Kit fixture watch_help.json, the
// table the Desktop's watchIssueHelp is pinned to as well. A code the table
// does not know reads as unreadable.
func TestWatchHelpMatchesKitFixture(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	issues := kitFixture(t, "workbench/watch_help.json")["issues"].(map[string]any)
	ids := map[string]int64{}
	var live []int64
	for issue := range issues {
		kind, state, stored := "codex", "working", issue
		switch issue {
		case db.WatchIssueLost: // whatever a late hook wrote beside the mark
			kind, state, stored = "opencode", "approval", db.WatchIssueUnreadable
		case db.WatchIssueSilent:
			kind, stored = "opencode", db.WatchIssueMissing
		}
		id := insertSession(t, r.d, project, sessionSeed{kind: kind})
		r.setState(id, stateSeed{state: ptr(state)})
		exec(t, r.d, `UPDATE terminal_sessions SET agent_watch_issue = ? WHERE id = ?`, stored, id)
		ids[issue] = id
		live = append(live, id)
	}
	all := payloads(t, r.source(live, time.Time{}, nil))
	for issue, id := range ids {
		if p := all[id]; p["watch_help"] != issues[issue] {
			t.Errorf("%s: watch_help = %v, fixture %v", issue, all[id]["watch_help"], issues[issue])
		} else if p["watch_issue"] != issue || p["state_caption"] != "Working · not watched" {
			t.Errorf("%s: published as %v, %v", issue, p["watch_issue"], p["state_caption"])
		}
	}
	if got := watchHelp("future"); got != issues["unreadable"] {
		t.Errorf("unknown issue = %q", got)
	}
}

// A watch issue left on a row that no longer reads working (a write the
// hooks race) is never shown: not watched is a Working presentation only.
func TestWatchIssueShowsOnlyOnWorking(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	id := insertSession(t, r.d, project, sessionSeed{})
	r.setState(id, stateSeed{state: ptr("approval")})
	exec(t, r.d, `UPDATE terminal_sessions SET kind = 'codex', agent_watch_issue = 'missing' WHERE id = ?`, id)
	p := payloads(t, r.source([]int64{id}, time.Time{}, nil))[id]
	if _, has := p["watch_issue"]; has || p["watch_help"] != nil || p["state_caption"] != "Needs approval" {
		t.Errorf("payload = %v", p)
	}
}

// TestHiddenSessionIsNotPublished is the Go twin of the Swift
// testASessionInTheUndoBatchIsNotPublished: a session in the Desktop's Undo
// batch (PROJ-17) is not published and not counted; Undo publishes it again.
func TestHiddenSessionIsNotPublished(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	kept := insertSession(t, r.d, project, sessionSeed{})
	hidden := insertSession(t, r.d, project, sessionSeed{})
	view := map[int64]bool{hidden: true}
	src := TerminalSessions(r.d, TerminalSessionOptions{
		Now:  func() time.Time { return r.now },
		View: func() (map[int64]bool, map[int64]ShownOver) { return view, nil },
	})
	if got := payloads(t, src); len(got) != 1 || got[kept] == nil {
		t.Fatalf("published %v, want only %d", sessionIDs(got), kept)
	}
	if c := countsOf(t, r.d, src)[project]; c.NotRunning != 1 {
		t.Errorf("counts = %+v, want the hidden session left out", c)
	}
	view = nil
	if got := payloads(t, src); len(got) != 2 || got[hidden] == nil {
		t.Errorf("published %v after Undo, want both", sessionIDs(got))
	}
}

func sessionIDs(m map[int64]map[string]any) []int64 {
	var out []int64
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestDisplayOverCountReadsAsShownOver is the Go twin of the Swift
// testACountShownOverOnTheMacIsPublishedAsStoppedOnlyForThatCount: a
// background count the Desktop shows over (#411) goes out as Stopped, only
// for the run and report stamp it was judged for; without it, for an older
// report or for another run, the same row is agents working.
func TestDisplayOverCountReadsAsShownOver(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	id := insertSession(t, r.d, project, sessionSeed{})
	r.setState(id, stateSeed{state: ptr("waiting"), background: ptr(2), bgAt: ptr(2 * time.Second)})
	var over map[int64]ShownOver
	src := TerminalSessions(r.d, TerminalSessionOptions{
		Liveness: func() Liveness { return Liveness{Runs: map[int64]time.Time{id: r.started}} },
		Now:      func() time.Time { return r.now },
		View:     func() (map[int64]bool, map[int64]ShownOver) { return nil, over },
	})
	kind := func() any { return payloads(t, src)[id]["state_kind"] }
	if p := payloads(t, src)[id]; p["state_kind"] != "working" || p["state_caption"] != "2 agents working" {
		t.Errorf("not shown over = %v", p)
	}
	over = map[int64]ShownOver{id: {Run: r.started, ReportedAt: r.stamp(2 * time.Second)}}
	if p := payloads(t, src)[id]; p["state_kind"] != "stopped" || p["state_caption"] != "Idle" {
		t.Errorf("shown over = %v", p)
	}
	over = map[int64]ShownOver{id: {Run: r.started, ReportedAt: r.stamp(time.Second)}}
	if k := kind(); k != "working" {
		t.Errorf("the row holds a newer report than the one judged over: %v", k)
	}
	over = map[int64]ShownOver{id: {Run: r.started.Add(-time.Minute), ReportedAt: r.stamp(2 * time.Second)}}
	if k := kind(); k != "working" {
		t.Errorf("judged over for another run: %v", k)
	}
	over = map[int64]ShownOver{id: {ReportedAt: r.stamp(2 * time.Second)}}
	if k := kind(); k != "working" {
		t.Errorf("judged over while not live, now live: %v", k)
	}
}

// #411: a count lowered to zero shows agents working for the grace, judged
// at the source's clock, then the session is stopped.
func TestAZeroCountIsAgentsWorkingForTheGraceAtTheSlicesClock(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	id := insertSession(t, r.d, project, sessionSeed{})
	r.setState(id, stateSeed{state: ptr("waiting"), background: ptr(0), bgAt: ptr(2 * time.Second)})
	reported := r.started.Add(2 * time.Second)
	in := payloads(t, r.source([]int64{id}, reported.Add(time.Minute), nil))[id]
	if in["state_kind"] != "working" || in["state_caption"] != "Agents working" {
		t.Errorf("in grace = %v", in)
	}
	over := payloads(t, r.source([]int64{id}, reported.Add(121*time.Second), nil))[id]
	if over["state_kind"] != "stopped" {
		t.Errorf("after the grace = %v", over["state_kind"])
	}
}

// #534: a session whose open asks are only checks or reviews goes out as
// its own wire kind with the purple tone; a finished one that is not live
// dates the state at finished_at.
func TestReadyToCheckWiresKindAndPurpleTone(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	checks := insertSession(t, r.d, project, sessionSeed{})
	r.setState(checks, stateSeed{finished: true})
	insertAsk(t, r.d, project, askSeed{session: &checks, kind: "check"})
	insertAsk(t, r.d, project, askSeed{session: &checks, kind: "review"})
	reviews := insertSession(t, r.d, project, sessionSeed{})
	insertAsk(t, r.d, project, askSeed{session: &reviews, kind: "review"})
	all := payloads(t, r.source(nil, time.Time{}, nil))
	ready := all[checks]
	if ready["state_kind"] != "ready_to_check" || ready["state_tone"] != "purple" || ready["state_glyph"] != "checklist" ||
		ready["is_ring"] != true || num(ready["open_asks"]) != 2 {
		t.Errorf("ready = %v", ready)
	}
	finished, _ := db.ParseAgentStateStamp(r.stamp(time.Second))
	if !near(float(ready["state_at"]), finished) {
		t.Errorf("state_at = %v, want the seeded finished_at %v", ready["state_at"], finished)
	}
	review := all[reviews]
	if caption, _ := review["state_caption"].(string); review["state_kind"] != "ready_to_check" ||
		review["state_tone"] != "purple" || !strings.HasPrefix(caption, "Ready for review") {
		t.Errorf("review = %v", review)
	}
	if _, ok := review["state_at"]; ok {
		t.Error("never finished and no hook stamp: unknown")
	}
}

// PROJ-11 (amended, ask #1545): a live parent whose turn ended while a
// sub-session of it runs in the host publishes Sub-sessions working — the
// Mac's hourglass and green, wired as working and counted as working — and
// its own Idle once the last child is no longer live.
func TestProj11_SubSessionsWorkingIsPublishedWhileAChildIsLive(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	parent := insertSession(t, r.d, project, sessionSeed{})
	child := insertSession(t, r.d, project, sessionSeed{})
	other := insertSession(t, r.d, project, sessionSeed{})
	exec(t, r.d, `UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, child)
	waiting, working := "waiting", "working"
	r.setState(parent, stateSeed{state: &waiting})
	r.setState(child, stateSeed{state: &working})
	r.setState(other, stateSeed{state: &waiting})

	all := payloads(t, r.source([]int64{parent, child, other}, time.Time{}, nil))
	p := all[parent]
	if p["state_caption"] != "Sub-sessions working" || p["state_glyph"] != "hourglass" ||
		p["state_tone"] != "green" || p["state_kind"] != "working" {
		t.Errorf("parent = %v", p)
	}
	if all[other]["state_caption"] != "Idle" {
		t.Errorf("a session without children = %v", all[other])
	}
	if got := countsOf(t, r.d, r.source([]int64{parent, child, other}, time.Time{}, nil))[project]; got != (sessionCounts{Working: 2, Stopped: 1}) {
		t.Errorf("counts = %+v", got)
	}
	// The child's run ended: the parent's own state shows again.
	if p := payloads(t, r.source([]int64{parent, other}, time.Time{}, nil))[parent]; p["state_caption"] != "Idle" || p["state_kind"] != "stopped" {
		t.Errorf("last child stopped: parent = %v", p)
	}
}

// #534: ready to check counts as waiting.
func TestReadyToCheckCountsAsWaiting(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	ready := insertSession(t, r.d, project, sessionSeed{})
	insertAsk(t, r.d, project, askSeed{session: &ready, kind: "check"})
	question := insertSession(t, r.d, project, sessionSeed{})
	insertAsk(t, r.d, project, askSeed{session: &question})
	if got := countsOf(t, r.d, r.source(nil, time.Time{}, nil))[project]; got != (sessionCounts{Waiting: 2}) {
		t.Errorf("counts = %+v", got)
	}
}

func TestShellSessionsAreNotPublished(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	claude := insertSession(t, r.d, project, sessionSeed{})
	shell := insertSession(t, r.d, project, sessionSeed{kind: "shell"})
	all := payloads(t, r.source([]int64{claude, shell}, time.Time{}, nil))
	if _, ok := all[claude]; !ok || len(all) != 1 {
		t.Errorf("published %v", all)
	}
}

// The wire agent follows the row's kind (board #399).
func TestSliceAgentPerKind(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	claude := insertSession(t, r.d, project, sessionSeed{})
	codex := insertSession(t, r.d, project, sessionSeed{kind: "codex"})
	all := payloads(t, r.source([]int64{claude}, time.Time{}, nil))
	if all[claude]["agent"] != "claude_code" || all[codex]["agent"] != "codex_cli" {
		t.Errorf("agents %v %v", all[claude]["agent"], all[codex]["agent"])
	}
}

// Each session carries what the hub takes from the phone for its agent
// (U5): the Kit fixture phone_caps.json's row, the table the Desktop hub
// and the Kit are pinned to as well.
func TestSessionPublishesItsPhoneCaps(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	ids := map[string]int64{
		"claude":   insertSession(t, r.d, project, sessionSeed{}),
		"codex":    insertSession(t, r.d, project, sessionSeed{kind: "codex"}),
		"opencode": insertSession(t, r.d, project, sessionSeed{kind: "opencode"}),
		// register_test.go registers copilot; its fixture row takes input only.
		"copilot": insertSession(t, r.d, project, sessionSeed{kind: "copilot"}),
		"agy":     insertSession(t, r.d, project, sessionSeed{kind: "agy"}),
	}
	all := payloads(t, r.source(nil, time.Time{}, nil))
	rows := kitFixture(t, "workbench/phone_caps.json")["agents"].(map[string]any)
	if len(rows) != len(ids) {
		t.Fatalf("fixture rows %v", rows)
	}
	for kind, id := range ids {
		if !reflect.DeepEqual(all[id]["phone"], rows[kind]) {
			t.Errorf("%s phone = %v, fixture %v", kind, all[id]["phone"], rows[kind])
		}
	}
}

// Codex rows count like Claude rows: published (a codex row with no
// session id yet included), counted, and in the report window. Shells stay
// out.
func TestCodexRowsIncludedInSlices(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	codex := insertSession(t, r.d, project, sessionSeed{kind: "codex"})
	r.setState(codex, stateSeed{state: ptr("working")})
	fresh := insertSession(t, r.d, project, sessionSeed{kind: "codex"})
	shell := insertSession(t, r.d, project, sessionSeed{kind: "shell"})
	src := r.source([]int64{codex, shell}, time.Time{}, nil)
	all := payloads(t, src)
	if len(all) != 2 || all[fresh] == nil || all[codex]["state_kind"] != "working" {
		t.Errorf("published %v", all)
	}
	if got := countsOf(t, r.d, src)[project]; got.Working != 1 || got.NotRunning != 1 {
		t.Errorf("counts = %+v", got)
	}
	timeline, err := SessionTimeline(r.d, TimelineOptions{Sessions: src, Store: openSidecar(t), Sealer: newSealer(t)})
	if err != nil {
		t.Fatal(err)
	}
	tl := payloads(t, timeline)
	if len(tl) != 2 || tl[codex] == nil || tl[fresh] == nil {
		t.Errorf("timeline window = %v", tl)
	}
}

func TestTheWindowIsTheFiftyNewestPlusEveryLiveSession(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	ids := make([]int64, 60) // ids[0] is the newest, ids[59] the oldest
	for i := range ids {
		ids[i] = insertSession(t, r.d, project, sessionSeed{lastActive: r.now.Add(-time.Duration(i) * time.Minute)})
	}
	live := []int64{ids[3], ids[55], ids[59]}
	all := payloads(t, r.source(live, time.Time{}, nil))
	if len(all) != 52 {
		t.Errorf("%d published, want 52", len(all))
	}
	for _, id := range append(ids[:50:50], live...) {
		if all[id] == nil {
			t.Errorf("session %d missing", id)
		}
	}
	if all[ids[50]] != nil {
		t.Error("a session outside the window and not live is not published")
	}
}

func TestTitleCaptionAndPRLineAreCapped(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	id := insertSession(t, r.d, project, sessionSeed{})
	exec(t, r.d, `UPDATE terminal_sessions SET title = ?, finish_summary = ?, finished_at = ? WHERE id = ?`,
		strings.Repeat("t", 201), strings.Repeat("s", 2001), r.stamp(time.Second), id)
	summary := func(int64, int64) (ReportSummary, bool) {
		return ReportSummary{PRLine: strings.Repeat("p", 121)}, true
	}
	p := payloads(t, r.source(nil, time.Time{}, summary))[id]
	if runes(p["title"]) != 200 || p["title_clipped"] != true || runes(p["finish_summary"]) != 2000 ||
		p["finish_summary_clipped"] != true || runes(p["report_pr_line"]) != 120 || p["report_pr_line_clipped"] != true {
		t.Errorf("caps: %v", p)
	}
	if _, ok := p["report_target_id"]; ok {
		t.Error("a summary without a target carries none")
	}
}

func TestSessionsOfAnUnpublishedWorkbenchAreNotPublished(t *testing.T) {
	r := newSessionRig(t)
	var last int64
	for i := 0; i <= maxWorkbenches; i++ {
		project := insertWorkbench(t, r.d, "acme "+strings.Repeat("x", i), "/tmp/acme-"+strings.Repeat("x", i))
		last = insertSession(t, r.d, project, sessionSeed{lastActive: r.now.Add(-time.Duration(i) * time.Minute)})
	}
	all := payloads(t, r.source(nil, time.Time{}, nil))
	if len(all) != maxWorkbenches || all[last] != nil {
		t.Errorf("%d published, the 101st workbench's session kept: %v", len(all), all[last] != nil)
	}
}

func TestSessionCountsComeFromThePublishedStates(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	ids := make([]int64, 7)
	for i := range ids {
		ids[i] = insertSession(t, r.d, project, sessionSeed{})
	}
	r.setState(ids[0], stateSeed{state: ptr("working")})
	r.setState(ids[2], stateSeed{state: ptr("approval")})
	insertAsk(t, r.d, project, askSeed{session: &ids[3]})
	r.setState(ids[4], stateSeed{finished: true})
	r.setState(ids[6], stateSeed{state: ptr("waiting"), background: ptr(1)})
	insertSession(t, r.d, project, sessionSeed{kind: "shell"})
	got := countsOf(t, r.d, r.source([]int64{ids[0], ids[1], ids[2], ids[6]}, time.Time{}, nil))[project]
	want := sessionCounts{Working: 3, Waiting: 1, NeedsApproval: 1, Finished: 1, NotRunning: 1}
	if got != want {
		t.Errorf("counts = %+v, want %+v (running and agents working count as working; no shell)", got, want)
	}
}

// The workbench slice's session_counts are the terminal_session source's.
func TestWorkbenchSessionCountsComeFromTheSessionSource(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	id := insertSession(t, r.d, project, sessionSeed{})
	r.setState(id, stateSeed{state: ptr("working")})
	p := only(t, payloads(t, Workbench(r.d, WorkbenchOptions{Home: home, Sessions: r.source([]int64{id}, time.Time{}, nil)})))
	counts, _ := p["session_counts"].(map[string]any)
	if num(counts["working"]) != 1 || num(counts["not_running"]) != 0 {
		t.Errorf("session_counts = %v", counts)
	}
}

// The error caption trims like Swift's .whitespaces: Unicode spaces and
// tabs, never a line break.
func TestFailedCaptionTrimsSwiftWhitespace(t *testing.T) {
	cases := map[string]string{
		" rate_limit\t": "Error: rate limit",
		" ":             "Stopped on an error",
		"oops\n":        "Error: oops\n",
	}
	for in, want := range cases {
		if got := (sessionState{kind: kindFailed, err: in}).caption(); got != want {
			t.Errorf("caption(%q) = %q, want %q", in, got, want)
		}
	}
}

// hideInSpecLoop files an open review ask of the session in the spec review
// author loop at round.
func hideInSpecLoop(t *testing.T, d *db.DB, project, session int64, round int) {
	t.Helper()
	ask := insertAsk(t, d, project, askSeed{session: &session, kind: "review"})
	exec(t, d, `INSERT INTO spec_reviews (ask_id, status, queued_at, loop, round) VALUES (?, 'running', '2026-10-01T00:00:00Z', 'author', ?)`, ask, round)
}

// #1945: a session in the spec review loop counts as working.
func TestSpecReviewCountsAsWorking(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	id := insertSession(t, r.d, project, sessionSeed{})
	r.setState(id, stateSeed{state: ptr("waiting")})
	hideInSpecLoop(t, r.d, project, id, 1)
	if got := countsOf(t, r.d, r.source([]int64{id}, time.Time{}, nil))[project]; got != (sessionCounts{Working: 1}) {
		t.Errorf("counts = %+v", got)
	}
}

// Spec 2026-11-18 §6.14: a session row names its folder only on a bench of
// more than one live folder (a row with no folder is in the home folder),
// and a sub-session names its parent; a one-folder bench and a top-level
// session carry neither key, as a Mac before the keys wrote it.
func TestTerminalSessionSliceCarriesFolderAndParent(t *testing.T) {
	r := newSessionRig(t)
	project := insertWorkbench(t, r.d, "acme", "/tmp/acme")
	solo := insertSession(t, r.d, project, sessionSeed{})
	if p := payloads(t, r.source(nil, time.Time{}, nil))[solo]; p["folder"] != nil || p["parent_session_id"] != nil {
		t.Errorf("one folder, no parent = %v", p)
	}

	var hub int64
	if err := r.d.QueryRow(`SELECT id FROM workbench_folders WHERE workbench_id = ?`, project).Scan(&hub); err != nil {
		t.Fatal(err)
	}
	site := lastID(t, exec(t, r.d, `INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, '/tmp/site', 1, 'owner', 'site')`, project))
	inSite := insertSession(t, r.d, project, sessionSeed{})
	child := insertSession(t, r.d, project, sessionSeed{})
	exec(t, r.d, `UPDATE terminal_sessions SET workbench_folder_id = ? WHERE id = ?`, site, inSite)
	exec(t, r.d, `UPDATE terminal_sessions SET workbench_folder_id = ?, parent_session_id = ? WHERE id = ?`, hub, inSite, child)

	all := payloads(t, r.source(nil, time.Time{}, nil))
	if all[inSite]["folder"] != "site" || all[inSite]["parent_session_id"] != nil {
		t.Errorf("in site = %v", all[inSite])
	}
	if all[child]["folder"] != "home-1" || num(all[child]["parent_session_id"]) != inSite {
		t.Errorf("child = %v", all[child])
	}
	if all[solo]["folder"] != "home-1" {
		t.Errorf("a row with no folder is in the home folder = %v", all[solo])
	}

	// The folder leaves the bench: its row names no folder, the others stay.
	exec(t, r.d, `UPDATE workbench_folders SET removed_at = '2026-01-01T00:00:00Z' WHERE id = ?`, site)
	all = payloads(t, r.source(nil, time.Time{}, nil))
	if all[inSite]["folder"] != nil || all[solo]["folder"] != nil {
		t.Errorf("back to one live folder = %v %v", all[inSite], all[solo])
	}
}
