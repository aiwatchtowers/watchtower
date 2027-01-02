package sources

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"watchtower/internal/db"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/wire"
	"watchtower/internal/watchmangoal"
)

// watchmanRig is a session on a target and the slice over it.
type watchmanRig struct {
	t               *testing.T
	d               *db.DB
	src             hubslices.Source
	bench           int64
	target, session int64

	now    time.Time
	active bool
	// doing is each agent's open call, reads the sessions it was read for.
	doing map[int64]watchmangoal.Activity
	reads []int64
	// runs is when each live run started; the sessions of doing ran before
	// their calls.
	runs func() map[int64]time.Time
	// loads is the progress reads, beforeLoads runs between the records' read
	// and the first of them.
	loads       []watchmangoal.ProgressKey
	beforeLoads func()
}

func newWatchmanRig(t *testing.T) *watchmanRig {
	t.Helper()
	r := &watchmanRig{t: t, d: openDB(t), now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC), active: true, doing: map[int64]watchmangoal.Activity{}}
	r.bench = insertWorkbench(t, r.d, "acme", "/tmp/acme")
	r.target = insertTarget(t, r.d, r.bench, targetSeed{})
	r.session = insertSession(t, r.d, r.bench, sessionSeed{target: &r.target})
	r.runs = func() map[int64]time.Time {
		runs := map[int64]time.Time{}
		for id := range r.doing {
			runs[id] = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		}
		return runs
	}
	r.src = WatchmanSession(r.d, TerminalSessions(r.d, TerminalSessionOptions{}), WatchmanSessionOptions{
		Live: func() Liveness { return Liveness{Runs: r.runs(), Settled: true} },
		Activity: func(_ context.Context, session int64) watchmangoal.Activity {
			r.reads = append(r.reads, session)
			return r.doing[session]
		},
		Active: func() bool {
			if r.beforeLoads != nil {
				r.beforeLoads()
			}
			return r.active
		},
		Now: func() time.Time { return r.now },
	})
	src := r.src.(*watchmanSessionSource)
	load := src.load
	src.load = func(ctx context.Context, d *db.DB, key watchmangoal.ProgressKey, now time.Time, activity watchmangoal.ActivityFunc) (watchmangoal.Progress, error) {
		r.loads = append(r.loads, key)
		return load(ctx, d, key, now, activity)
	}
	return r
}

// changed runs write, which must touch table, and fails unless the hub
// republishes watchman_session for that table.
func (r *watchmanRig) changed(table string, write func()) {
	r.t.Helper()
	if !slices.Contains(ChangeTables[table], hubslices.KindWatchmanSession) {
		r.t.Errorf("a change of %s does not publish watchman_session", table)
	}
	write()
}

func (r *watchmanRig) records() map[string]watchmanSessionPayload {
	r.t.Helper()
	items, err := r.src.Items(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	out := map[string]watchmanSessionPayload{}
	for _, it := range items {
		for _, k := range neverPublishedKeys {
			if strings.Contains(string(it.Payload), k) {
				r.t.Errorf("%s published: %s", k, it.Payload)
			}
		}
		var p watchmanSessionPayload
		if err := json.Unmarshal(it.Payload, &p); err != nil {
			r.t.Fatal(err)
		}
		out[it.ID] = p
	}
	return out
}

func (r *watchmanRig) record() watchmanSessionPayload {
	r.t.Helper()
	p, ok := r.records()[strconv.FormatInt(r.session, 10)]
	if !ok {
		r.t.Fatal("the session has no watchman_session record")
	}
	return p
}

func (r *watchmanRig) setGoal(revision int, criteria ...string) {
	r.t.Helper()
	if _, err := watchmangoal.Set(context.Background(), r.d, watchmangoal.SetRequest{
		TargetID: r.target, Goal: "Ship it", Criteria: criteria, By: "owner_ui", Revision: revision,
	}); err != nil {
		r.t.Fatal(err)
	}
}

const armedAt = "2026-12-09T10:00:00Z"

func (r *watchmanRig) arm(scope string, ref int64, at, by string) {
	exec(r.t, r.d, `INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES (?, ?, ?, ?)`, scope, ref, at, by)
}

func wantArmed(t *testing.T, p watchmanSessionPayload, at, by string, target int64) {
	t.Helper()
	want, err := time.Parse(time.RFC3339, at)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Armed || p.Since == nil || !p.Since.Equal(want) || p.ArmedBy != by || p.ArmedTargetID != target {
		t.Errorf("armed %v since %v by %q through target %d; want %s by %q through %d", p.Armed, p.Since, p.ArmedBy, p.ArmedTargetID, at, by, target)
	}
}

func TestWatchmanSessionSlice_PublishesOnArmingChange(t *testing.T) {
	r := newWatchmanRig(t)
	if p := r.record(); p.SessionID != r.session || p.TargetID != r.target || p.Armed || p.Since != nil || p.Goal != nil {
		t.Fatalf("not handed over: %+v", p)
	}
	r.changed("watchman_arming", func() { r.arm("session", r.session, armedAt, "phone") })
	wantArmed(t, r.record(), armedAt, "phone", 0)

	r.changed("watchman_arming", func() { exec(t, r.d, `DELETE FROM watchman_arming`) })
	if p := r.record(); p.Armed || p.Since != nil || p.ArmedBy != "" {
		t.Errorf("after Take back: %+v", p)
	}
}

// A session under an armed target is armed by the same rule as the twin's;
// its own row wins, as Take back removes that one.
func TestWatchmanSessionSlice_ArmedThroughTarget(t *testing.T) {
	r := newWatchmanRig(t)
	root := insertTarget(t, r.d, r.bench, targetSeed{})
	exec(t, r.d, `UPDATE targets SET parent_id = ? WHERE id = ?`, root, r.target)
	r.arm("target", r.target, "2026-12-09T11:00:00Z", "cli")
	r.arm("target", root, armedAt, "desktop")
	wantArmed(t, r.record(), armedAt, "desktop", root)

	r.arm("session", r.session, "2026-12-09T12:00:00Z", "phone")
	wantArmed(t, r.record(), "2026-12-09T12:00:00Z", "phone", 0)
}

// A sub-session covered through its parent names that session, so the phone
// shows no Take back; with the parent on an armed target the record names both.
func TestSubSession_HubRecordNamesTheCoveringSession(t *testing.T) {
	r := newWatchmanRig(t)
	child := insertSession(t, r.d, r.bench, sessionSeed{})
	exec(t, r.d, `UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, r.session, child)
	record := func() watchmanSessionPayload { return r.records()[strconv.FormatInt(child, 10)] }
	if p := record(); p.Armed || p.ArmedSessionID != 0 {
		t.Fatalf("not handed over: %+v", p)
	}
	r.changed("watchman_arming", func() { r.arm("target", r.target, armedAt, "desktop") })
	wantArmed(t, record(), armedAt, "desktop", r.target)
	if p := record(); p.ArmedSessionID != r.session {
		t.Errorf("through session %d, want %d", p.ArmedSessionID, r.session)
	}
	r.arm("session", r.session, "2026-12-09T11:00:00Z", "phone")
	wantArmed(t, record(), "2026-12-09T11:00:00Z", "phone", 0)
	if p := record(); p.ArmedSessionID != r.session {
		t.Errorf("through session %d, want %d", p.ArmedSessionID, r.session)
	}
	r.arm("session", child, "2026-12-09T12:00:00Z", "cli")
	wantArmed(t, record(), "2026-12-09T12:00:00Z", "cli", 0)
	if p := record(); p.ArmedSessionID != 0 {
		t.Errorf("its own row, yet through session %d", p.ArmedSessionID)
	}
}

// One goal shows one Watchman view: its other sessions name the umbrella, the
// umbrella names none, and the next by the order takes over when it finishes.
// The one that waits for the owner says so on its own record only.
func TestWatchmanSession_Umbrella(t *testing.T) {
	r := newWatchmanRig(t)
	r.setGoal(0, "Tests pass")
	sub := func(workbench int64) int64 {
		id := insertSession(t, r.d, workbench, sessionSeed{target: &r.target})
		exec(t, r.d, `UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, r.session, id)
		return id
	}
	older, younger := sub(r.bench), sub(r.bench)
	want := func(when string, umbrellas map[int64]int64, waiting ...int64) {
		t.Helper()
		items, err := r.src.Items(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != len(umbrellas) {
			t.Fatalf("%s: %d records, want %d", when, len(items), len(umbrellas))
		}
		for _, it := range items {
			id, err := strconv.ParseInt(it.ID, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			var keys map[string]any
			if err := json.Unmarshal(it.Payload, &keys); err != nil {
				t.Fatal(err)
			}
			// 0 is sent too: a record without the key is one of an older Mac,
			// which knows no umbrellas.
			if got, has := keys["umbrella_session_id"]; !has || got != float64(umbrellas[id]) {
				t.Errorf("%s: session %d has umbrella %v (there: %v), want %d", when, id, got, has, umbrellas[id])
			}
			waits, has := keys["waits_for_owner"]
			if w := slices.Contains(waiting, id); has != w || (has && waits != true) {
				t.Errorf("%s: session %d waits %v (there: %v), want %v", when, id, waits, has, w)
			}
		}
	}
	none := map[int64]int64{r.session: 0, older: 0, younger: 0}
	want("not handed over", none)

	r.changed("watchman_arming", func() { r.arm("session", r.session, armedAt, "desktop") })
	under := map[int64]int64{r.session: 0, older: r.session, younger: r.session}
	want("handed over", under)

	var item int64
	r.changed("watchman_items", func() {
		item = lastID(t, exec(t, r.d, `INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, created_at)
			VALUES (?, ?, 'stall', 'session', ?, 'done', 'parked', ?)`, r.bench, younger, younger, armedAt))
	})
	want("a parked item", under, younger)
	exec(t, r.d, `UPDATE watchman_items SET owner_done_at = ? WHERE id = ?`, armedAt, item)
	want("marked done", under)
	r.changed("owner_asks", func() { insertAsk(t, r.d, r.bench, askSeed{session: &older}) })
	want("an open ask", under, older)
	r.changed("permission_requests", func() { insertRequest(t, r.d, reqSeed{session: younger, workbench: r.bench}) })
	want("a permission prompt", under, older, younger)
	r.changed("spec_reviews", func() {
		exec(t, r.d, `INSERT INTO spec_reviews (ask_id, status, queued_at, loop) SELECT id, 'done', ?, 'author' FROM owner_asks`, armedAt)
	})
	want("the ask hidden in its author loop", under, younger)

	r.changed("terminal_sessions", func() {
		exec(t, r.d, `UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, armedAt, r.session)
	})
	want("the parent finished", map[int64]int64{older: 0, younger: older}, younger)

	exec(t, r.d, `DELETE FROM watchman_arming`)
	want("taken back", map[int64]int64{older: 0, younger: 0})
}

// An umbrella whose process is not up is published however many newer sessions
// its workbench has: the goal's other sessions name it, and the phone opens the
// goal's Watchman view from it. Nothing else joins the window: an uncovered
// session and a finished one are cut as before.
func TestWatchmanSession_ACoveredSessionIsNeverCut(t *testing.T) {
	r := newWatchmanRig(t)
	r.setGoal(0, "Tests pass")
	old := time.Now().Add(-48 * time.Hour)
	exec(t, r.d, `UPDATE terminal_sessions SET last_active_at = ? WHERE id = ?`, dbStamp(old), r.session)
	plain := insertSession(t, r.d, r.bench, sessionSeed{lastActive: old})
	finished := insertSession(t, r.d, r.bench, sessionSeed{target: &r.target, lastActive: old})
	exec(t, r.d, `UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, armedAt, finished)
	sub := insertSession(t, r.d, r.bench, sessionSeed{lastActive: old})
	exec(t, r.d, `UPDATE terminal_sessions SET parent_session_id = ?, target_id = ? WHERE id = ?`, r.session, r.target, sub)
	for range newestSessionsPerWorkbench {
		insertSession(t, r.d, r.bench, sessionSeed{})
	}
	terminal := TerminalSessions(r.d, TerminalSessionOptions{})
	check := func(when string, covered bool) {
		t.Helper()
		sessions, records := payloads(t, terminal), r.records()
		extra := 0
		if covered {
			extra = 2
		}
		if len(sessions) != newestSessionsPerWorkbench+extra || len(records) != len(sessions) {
			t.Errorf("%s: %d sessions and %d records, want %d of each", when, len(sessions), len(records), newestSessionsPerWorkbench+extra)
		}
		for id, want := range map[int64]bool{r.session: covered, sub: covered, plain: false, finished: false} {
			_, recorded := records[strconv.FormatInt(id, 10)]
			if (sessions[id] != nil) != want || recorded != want {
				t.Errorf("%s: session %d published %v, its record %v, want %v", when, id, sessions[id] != nil, recorded, want)
			}
		}
		if n := countsOf(t, r.d, terminal)[r.bench].NotRunning; n != len(sessions) {
			t.Errorf("%s: the workbench counts %d sessions, the list has %d", when, n, len(sessions))
		}
	}
	check("not handed over", false)
	r.arm("target", r.target, armedAt, "desktop")
	check("handed over", true)
	if got := r.records()[strconv.FormatInt(sub, 10)].UmbrellaSessionID; got != r.session {
		t.Errorf("the sub-session is under %d, want %d", got, r.session)
	}
	// Who is covered changes the window, so these tables publish its kinds.
	for _, table := range []string{"watchman_arming", "targets"} {
		for _, kind := range []hubslices.Kind{"workbench", "terminal_session", "session_timeline", hubslices.KindAskAlert} {
			if !slices.Contains(ChangeTables[table], kind) {
				t.Errorf("a change of %s does not publish %s", table, kind)
			}
		}
	}
}

// The umbrella is chosen per workbench, among covered sessions with a goal: a
// target with no goal groups nothing.
func TestWatchmanSession_UmbrellaNeedsAGoalAndOneWorkbench(t *testing.T) {
	r := newWatchmanRig(t)
	second := insertSession(t, r.d, r.bench, sessionSeed{target: &r.target})
	r.arm("target", r.target, armedAt, "desktop")
	umbrella := func(id int64) int64 { return r.records()[strconv.FormatInt(id, 10)].UmbrellaSessionID }
	if got := umbrella(second); got != 0 {
		t.Errorf("no goal, yet under session %d", got)
	}
	r.setGoal(0, "Tests pass")
	if got := umbrella(second); got != r.session {
		t.Errorf("under session %d, want %d", got, r.session)
	}
	other := insertWorkbench(t, r.d, "other", "/tmp/other")
	exec(t, r.d, `UPDATE terminal_sessions SET project_id = ? WHERE id = ?`, other, second)
	if p := r.records()[strconv.FormatInt(second, 10)]; !p.Armed || p.Goal == nil || p.UmbrellaSessionID != 0 {
		t.Errorf("in another workbench: armed %v, goal %v, umbrella %d", p.Armed, p.Goal, p.UmbrellaSessionID)
	}
}

// A session armed through a target above it, whose own target has no goal,
// shows the nearest goal from its target up, as the Mac does; the goal names
// that target. Without an armed target on the way up it shows its own
// target's (none).
func TestWatchmanSessionSlice_GoalOfTheArmedAncestor(t *testing.T) {
	r := newWatchmanRig(t)
	root := insertTarget(t, r.d, r.bench, targetSeed{})
	exec(t, r.d, `UPDATE targets SET parent_id = ? WHERE id = ?`, root, r.target)
	rootGoal, err := watchmangoal.Set(context.Background(), r.d, watchmangoal.SetRequest{
		TargetID: root, Goal: "Ship the release", Criteria: []string{"Tagged"}, By: "owner_ui",
	})
	if err != nil {
		t.Fatal(err)
	}
	exec(t, r.d, `DELETE FROM watchman_criterion_events`)
	exec(t, r.d, `INSERT INTO watchman_criterion_events (target_id, criterion_id, at, verdict, by) VALUES (?, ?, ?, 'met', 'judge')`,
		root, rootGoal.Criteria[0].ID, dbStamp(r.now.Add(-time.Hour)))
	if p := r.record(); p.Goal != nil {
		t.Fatalf("not covered, yet the parent's goal is shown: %+v", p.Goal)
	}
	r.arm("target", root, armedAt, "desktop")
	p := r.record()
	if p.Goal == nil || p.Goal.TargetID != root || p.Goal.Text != "Ship the release" || p.TargetID != r.target {
		t.Fatalf("covered by the parent: target %d, goal %+v", p.TargetID, p.Goal)
	}
	// The counters, the tasks and the timeline beside that goal are its own:
	// the parent's plan, where the session's target is one task.
	if g := p.Progress; g == nil || g.TargetID != root || g.Total != 1 || g.Tasks != 1 || len(g.Items) != 1 || g.Items[0].TargetID != r.target ||
		len(g.Timeline) != 1 || g.Timeline[0].Kind != "criterion" || g.Timeline[0].Ref != "criterion:"+strconv.FormatInt(rootGoal.Criteria[0].ID, 10) {
		t.Fatalf("covered by the parent: progress %+v", g)
	}
	if last := r.loads[len(r.loads)-1]; last.Target != root {
		t.Fatalf("progress read for %+v", last)
	}
	r.setGoal(0, "Tests pass")
	if p := r.record(); p.Goal == nil || p.Goal.TargetID != r.target {
		t.Fatalf("its own goal is the nearest: %+v", p.Goal)
	}
}

// A session handed over by its own row keeps the goal, its progress included,
// after it moves to a task under it.
func TestWatchmanSessionSlice_OwnRowKeepsTheGoalAfterAMove(t *testing.T) {
	r := newWatchmanRig(t)
	root := insertTarget(t, r.d, r.bench, targetSeed{})
	exec(t, r.d, `UPDATE targets SET parent_id = ? WHERE id = ?`, root, r.target)
	if _, err := watchmangoal.Set(context.Background(), r.d, watchmangoal.SetRequest{
		TargetID: root, Goal: "Ship the release", Criteria: []string{"Tagged"}, By: "owner_ui",
	}); err != nil {
		t.Fatal(err)
	}
	r.arm("session", r.session, armedAt, "desktop")
	p := r.record()
	if p.Goal == nil || p.Goal.TargetID != root || p.TargetID != r.target || p.Progress == nil || p.Progress.TargetID != root {
		t.Fatalf("handed over on a task of the goal: target %d, goal %+v, progress %+v", p.TargetID, p.Goal, p.Progress)
	}
}

// Two sessions under one armed goal share its progress timeline, but each
// "Journal for this session" holds only that session's own Watchman items,
// capped per session: a busier sibling never pushes them out.
func TestWatchmanSessionSlice_JournalIsTheSessionsOwn(t *testing.T) {
	r := newWatchmanRig(t)
	root := insertTarget(t, r.d, r.bench, targetSeed{})
	exec(t, r.d, `UPDATE targets SET parent_id = ? WHERE id = ?`, root, r.target)
	if _, err := watchmangoal.Set(context.Background(), r.d, watchmangoal.SetRequest{
		TargetID: root, Goal: "Ship the release", Criteria: []string{"Tagged"}, By: "owner_ui",
	}); err != nil {
		t.Fatal(err)
	}
	r.arm("target", root, armedAt, "desktop")
	sibling := insertTarget(t, r.d, r.bench, targetSeed{parent: &root})
	other := insertSession(t, r.d, r.bench, sessionSeed{target: &sibling})
	ref := 0
	item := func(session, target int64, kind, outcome string, ago time.Duration) int64 {
		ref++
		return execID(t, r.d, `INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, question, choice, created_at, decided_at)
			VALUES (?, ?, ?, ?, 'ask', ?, 'done', ?, 'Which cache?', 'SQLite', ?, ?)`,
			r.bench, session, target, kind, ref, outcome, dbStamp(r.now.Add(-ago-time.Minute)), dbStamp(r.now.Add(-ago)))
	}
	own := map[string]bool{}
	for n := range 3 {
		own["item:"+strconv.FormatInt(item(r.session, r.target, "ask", "answered", 3*time.Hour+time.Duration(n)*time.Minute), 10)] = true
	}
	item(r.session, r.target, "merge", "merged", 2*time.Hour) // a merge is the timeline's, not the journal's
	theirs := map[string]bool{}
	for n := range 60 {
		theirs["item:"+strconv.FormatInt(item(other, sibling, "ask", "answered", time.Hour+time.Duration(n)*time.Second), 10)] = true
	}
	records := r.records()
	mine, sib := records[strconv.FormatInt(r.session, 10)], records[strconv.FormatInt(other, 10)]
	if len(mine.Journal) != len(own) {
		t.Fatalf("own journal has %d events, want %d: %+v", len(mine.Journal), len(own), mine.Journal)
	}
	for _, e := range mine.Journal {
		if !own[e.Ref] || e.Kind != "watchman" {
			t.Errorf("own journal holds %+v", e)
		}
	}
	if len(sib.Journal) != 50 {
		t.Fatalf("sibling's journal has %d events, want the cap 50", len(sib.Journal))
	}
	for _, e := range sib.Journal {
		if !theirs[e.Ref] {
			t.Errorf("sibling's journal holds %+v", e)
		}
	}
	// The progress stays the goal's: one timeline for both, the sibling's 60 crowding the cap.
	if mine.Progress == nil || sib.Progress == nil || mine.Progress.TargetID != root ||
		len(mine.Progress.Timeline) != 50 || mine.Progress.Timeline[0] != sib.Progress.Timeline[0] || !theirs[mine.Progress.Timeline[0].Ref] {
		t.Fatalf("shared progress: %+v / %+v", mine.Progress, sib.Progress)
	}
}

// A journal read that succeeds sends a list, [] when the session did nothing
// today; one that fails leaves the field out, so the phone says the journal
// is unavailable instead of "nothing yet today".
func TestWatchmanSessionSlice_JournalAbsentOnlyWhenUnread(t *testing.T) {
	r := newWatchmanRig(t)
	r.setGoal(0, "Tests pass")
	r.arm("session", r.session, armedAt, "desktop")
	payload := func() map[string]json.RawMessage {
		t.Helper()
		items, err := r.src.Items(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if it.ID == strconv.FormatInt(r.session, 10) {
				var m map[string]json.RawMessage
				if err := json.Unmarshal(it.Payload, &m); err != nil {
					t.Fatal(err)
				}
				return m
			}
		}
		t.Fatal("the session has no watchman_session record")
		return nil
	}
	got := payload()
	if got["progress"] == nil || string(got["journal"]) != "[]" {
		t.Fatalf("an empty read: progress %s, journal %q; want []", got["progress"], got["journal"])
	}
	src := r.src.(*watchmanSessionSource)
	src.journals = func(context.Context, *db.DB, []int64, time.Time) (map[int64][]watchmangoal.TimelineEvent, error) {
		return nil, errors.New("database is locked")
	}
	got = payload()
	if j, ok := got["journal"]; ok || got["progress"] == nil {
		t.Fatalf("a failed read: progress %s, journal %q; want the field left out", got["progress"], j)
	}
}

func TestWatchmanSessionSlice_PublishesOnCriteriaChange(t *testing.T) {
	r := newWatchmanRig(t)
	r.changed("watchman_goals", func() { r.setGoal(0, "Tests pass", "Docs are written") })
	g := r.record().Goal
	if g == nil || g.TargetID != r.target || g.Text != "Ship it" || g.Revision != 1 || len(g.Criteria) != 2 {
		t.Fatalf("goal %+v", g)
	}
	if c := g.Criteria[0]; c.Text != "Tests pass" || c.Verdict != "open" || c.Evidence == nil {
		t.Errorf("criterion %+v", c)
	}
	evidence := make([]watchmangoal.Evidence, watchmanEvidenceMax+1)
	for i := range evidence {
		evidence[i] = watchmangoal.Evidence{Kind: "commit", Ref: "abc", Label: strings.Repeat("x", watchmanEvidenceLimit+1)}
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	r.changed("watchman_criteria", func() {
		exec(t, r.d, `UPDATE watchman_criteria SET verdict = 'met', why = ?, evidence = ? WHERE id = ?`,
			strings.Repeat("y", watchmanWhyLimit+1), string(raw), g.Criteria[0].ID)
	})
	c := r.record().Goal.Criteria[0]
	if c.Verdict != "met" || len([]rune(c.Why)) != watchmanWhyLimit || len(c.Evidence) != watchmanEvidenceMax ||
		c.Evidence[0].Ref != "abc" || len([]rune(c.Evidence[0].Label)) != watchmanEvidenceLimit {
		t.Errorf("judged criterion: verdict %s, why %d, %d evidence", c.Verdict, len([]rune(c.Why)), len(c.Evidence))
	}
}

// The phone edits the session's instruction whole, so it has to have it.
func TestWatchmanSessionSlice_PublishesOnInstructionChange(t *testing.T) {
	r := newWatchmanRig(t)
	if got := r.record().Instruction; got != "" {
		t.Errorf("instruction %q before one was written", got)
	}
	r.changed("watchman_instructions", func() {
		for scope, ref := range map[string]int64{"session": r.session, "target": r.target} {
			if err := r.d.SetWatchmanInstruction(scope, ref, "Keep "+scope); err != nil {
				t.Fatal(err)
			}
		}
	})
	if got := r.record().Instruction; got != "Keep session" {
		t.Errorf("instruction %q", got)
	}
}

// A reached goal says when, until the owner edits it.
func TestWatchmanSessionSlice_GoalReached(t *testing.T) {
	r := newWatchmanRig(t)
	r.setGoal(0, "Tests pass")
	if at := r.record().Goal.ReachedAt; at != nil {
		t.Errorf("reached at %v", at)
	}
	r.changed("watchman_goals", func() {
		exec(t, r.d, `UPDATE watchman_goals SET reached_at = '2026-12-09T11:00:00Z' WHERE target_id = ?`, r.target)
	})
	if at := r.record().Goal.ReachedAt; at == nil || !at.Equal(time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)) {
		t.Errorf("reached at %v", at)
	}
	r.setGoal(1, "Docs are written")
	if at := r.record().Goal.ReachedAt; at != nil {
		t.Errorf("a new goal is reached at %v", at)
	}
}

// The goal goes with its target; the session's own arming stays, and the
// phone sends target 0 in its next hand-over.
func TestWatchmanSessionSlice_TargetDeleted(t *testing.T) {
	r := newWatchmanRig(t)
	r.setGoal(0, "Tests pass")
	r.arm("session", r.session, armedAt, "desktop")
	r.changed("targets", func() { exec(t, r.d, `DELETE FROM targets WHERE id = ?`, r.target) })
	p := r.record()
	if p.TargetID != 0 || p.Goal != nil {
		t.Errorf("after the delete: %+v", p)
	}
	wantArmed(t, p, armedAt, "desktop", 0)
}

func TestWatchmanSessionSlice_Merging(t *testing.T) {
	r := newWatchmanRig(t)
	def, err := db.WatchmanEffectiveSettings(r.d, r.bench)
	if err != nil {
		t.Fatal(err)
	}
	if m := r.record().Merging; m.Source != "default" || m.Value != def.Values["auto_merge"].Value || m.Value == "" {
		t.Errorf("merging %+v", m)
	}
	const value = "umbrella"
	r.changed("watchman_project_settings", func() {
		if err := r.d.WithTx(func(tx *sql.Tx) error {
			_, err := db.SetWatchmanProjectSetting(tx, r.bench, "auto_merge", value, time.Now())
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})
	if m := r.record().Merging; m != (watchmanMerging{Value: value, Source: "project"}) {
		t.Errorf("merging %+v", m)
	}
}

// The record carries the effective check-in interval: the default 30m until
// the project saves its own.
func TestWatchmanSessionSlice_CheckinEvery(t *testing.T) {
	r := newWatchmanRig(t)
	if got := r.record().CheckinEvery; got != "30m" {
		t.Errorf("default check-in %q", got)
	}
	for _, every := range []string{"1h", "15m", "30m"} {
		r.changed("watchman_project_settings", func() {
			if _, err := db.SetWatchmanProjectSetting(r.d, r.bench, "checkin_every", every, time.Now()); err != nil {
				t.Fatal(err)
			}
		})
		if got := r.record().CheckinEvery; got != every {
			t.Errorf("saved check-in %q, want %q", got, every)
		}
		items, err := r.src.Items(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(items[0].Payload), `"checkin_every":"`+every+`"`) {
			t.Errorf("%s lacks checkin_every %s", items[0].Payload, every)
		}
	}
}

// The record carries how many sessions run at once per goal: the default 3
// until the project saves its own.
func TestWatchmanSessionSlice_ParallelSessions(t *testing.T) {
	r := newWatchmanRig(t)
	if got := r.record().ParallelSessions; got != "3" {
		t.Errorf("default parallel sessions %q", got)
	}
	r.changed("watchman_project_settings", func() {
		if _, err := db.SetWatchmanProjectSetting(r.d, r.bench, "parallel_sessions", "5", time.Now()); err != nil {
			t.Fatal(err)
		}
	})
	items, err := r.src.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(items[0].Payload), `"parallel_sessions":"5"`) {
		t.Errorf("%s lacks parallel_sessions", items[0].Payload)
	}
}

// The hand-over sheet's rows: each document's choice, where it is from and
// what an unset one is shown with.
func TestWatchmanSessionSlice_Reviews(t *testing.T) {
	r := newWatchmanRig(t)
	insertSession(t, r.d, r.bench, sessionSeed{})
	src := r.src.(*watchmanSessionSource)
	read, reads := src.settings, 0
	src.settings = func(q db.Querier, workbench int64) (db.WatchmanSettings, error) {
		reads++
		return read(q, workbench)
	}
	set := func(key, value string) {
		r.changed("watchman_project_settings", func() {
			if _, err := db.SetWatchmanProjectSetting(r.d, r.bench, key, value, time.Now()); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, step := range []struct {
		name  string
		write func()
		want  map[string]string
	}{
		{"unset", func() {}, map[string]string{"design": "default", "spec": "default", "plan": "default"}},
		{"partly set", func() { set("review_design", "me") }, map[string]string{"design": "project", "spec": "default", "plan": "default"}},
		{"set", func() { set("review_spec", "me"); set("review_plan", "watchman") },
			map[string]string{"design": "project", "spec": "project", "plan": "project"}},
	} {
		step.write()
		settings, err := db.WatchmanEffectiveSettings(r.d, r.bench)
		if err != nil {
			t.Fatal(err)
		}
		reads = 0
		records := r.records()
		if len(records) != 2 || reads != 1 {
			t.Errorf("%s: %d records, %d reads of the settings", step.name, len(records), reads)
		}
		for _, p := range records {
			if len(p.Reviews) != 3 || p.ReviewsHint != settings.ReviewPreFillHint || (p.ReviewsHint == "") != (step.name == "set") {
				t.Errorf("%s: reviews %+v, hint %q", step.name, p.Reviews, p.ReviewsHint)
			}
			for doc, source := range step.want {
				key := db.WatchmanReviewKeys[doc]
				want := watchmanReview{Value: settings.Values[key].Value, Source: source, PreFill: settings.ReviewPreFill[key]}
				if got := p.Reviews[doc]; got != want || got.Value == "" || got.PreFill == "" {
					t.Errorf("%s: %s %+v, want %+v", step.name, doc, got, want)
				}
			}
		}
	}
	items, err := r.src.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`"design":{"pre_fill":"me","source":"project","value":"me"}`, `"plan":{"pre_fill":"watchman","source":"project","value":"watchman"}`, `"reviews_hint":""`} {
		if !strings.Contains(string(items[0].Payload), part) {
			t.Errorf("%s lacks %s", items[0].Payload, part)
		}
	}
}

// A finished session cannot be handed over: its record goes away. A hidden
// or a shell session has none, as it has no terminal_session record.
func TestWatchmanSessionSlice_FinishedSessionHasNoRecord(t *testing.T) {
	r := newWatchmanRig(t)
	insertSession(t, r.d, r.bench, sessionSeed{kind: "shell"})
	if got := r.records(); len(got) != 1 {
		t.Fatalf("records %v", got)
	}
	r.changed("terminal_sessions", func() {
		exec(t, r.d, `UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, dbStamp(time.Now()), r.session)
	})
	if got := r.records(); len(got) != 0 {
		t.Errorf("records %v", got)
	}
}

// task adds a sub-target in progress with a working agent on it.
func (r *watchmanRig) task(text string) (target, session int64) {
	r.t.Helper()
	target = insertTarget(r.t, r.d, r.bench, targetSeed{text: text, status: "in_progress", parent: &r.target})
	session = insertSession(r.t, r.d, r.bench, sessionSeed{target: &target})
	exec(r.t, r.d, `UPDATE terminal_sessions SET agent_state = 'working' WHERE id = ?`, session)
	return target, session
}

// A change of an armed session's plan goes out in the next build.
func TestWatchmanSessionSlice_PublishesOnSubtreeChange(t *testing.T) {
	r := newWatchmanRig(t)
	r.arm("session", r.session, armedAt, "desktop")
	task, session := r.task("Write the parser")
	p := r.record().Progress
	if p == nil || p.TargetID != r.target || p.Tasks != 1 || p.Merged != 0 || len(p.Items) != 1 ||
		p.Items[0].TargetID != task || p.Items[0].Stage != "code" || p.Items[0].SessionID != session {
		t.Fatalf("progress %+v", p)
	}
	changed := r.now.Add(-time.Minute)
	r.changed("targets", func() { exec(t, r.d, `UPDATE targets SET status = 'in_review' WHERE id = ?`, task) })
	r.changed("target_status_history", func() {
		exec(t, r.d, `DELETE FROM target_status_history WHERE target_id = ?`, task)
		exec(t, r.d, `INSERT INTO target_status_history (target_id, from_status, to_status, changed_at, actor) VALUES (?, 'in_progress', 'in_review', ?, 'agent')`,
			task, dbStamp(changed))
	})
	for _, table := range []string{"watchman_criterion_events", "watchman_items"} {
		r.changed(table, func() {})
	}
	p = r.record().Progress
	it := p.Items[0]
	if it.Stage != "review" || len(it.Rounds) != 1 || it.Rounds[0].End != nil || p.RoundsToday != 1 || len(p.Timeline) != 1 ||
		it.ChangedAt == nil || !it.ChangedAt.Equal(changed) {
		t.Fatalf("after the change: %+v", p)
	}

	// Time alone changes nothing: the record is the same bytes.
	payload := func() string {
		t.Helper()
		items, err := r.src.Items(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return string(items[0].Payload)
	}
	before := payload()
	r.now = r.now.Add(10 * time.Second)
	if after := payload(); after != before {
		t.Errorf("republished with no change:\n%s\n%s", before, after)
	}
}

// A decision the owner stated in the goal chat goes out in the next build.
func TestWatchmanSessionSlice_PublishesOnOwnerDecision(t *testing.T) {
	r := newWatchmanRig(t)
	r.arm("session", r.session, armedAt, "desktop")
	if p := r.record().Progress; p == nil || p.Decisions != 0 {
		t.Fatalf("progress %+v", p)
	}
	r.changed("session_decisions", func() {
		exec(t, r.d, `INSERT INTO session_decisions (workbench_id, target_id, decided_by, decision, why, owner_quote)
			SELECT project_id, id, 'owner', 'keep task 8', ?, 'keep T8' FROM targets WHERE id = ?`, db.OwnerChatDecisionWhy, r.target)
	})
	if p := r.record().Progress; p.Decisions != 1 {
		t.Fatalf("after the decision: %+v", p)
	}
}

// Nothing in the progress is bound to the phone's poll or to the number of
// commits: an agent is read at most once in nowReadEvery, and only while a
// phone is linked and it works.
func TestWatchmanSessionSlice_BoundsTheActivityReads(t *testing.T) {
	r := newWatchmanRig(t)
	r.arm("session", r.session, armedAt, "desktop")
	task, session := r.task("Write the parser")
	r.doing[session] = watchmangoal.Activity{Tool: "Read", Detail: "parser.go"}
	now := func() string { r.t.Helper(); return r.record().Progress.Items[0].Now }
	step := func(what string, wantNow string, wantReads int) {
		t.Helper()
		if got := now(); got != wantNow || len(r.reads) != wantReads {
			t.Errorf("%s: now %q after %d reads, want %q after %d", what, got, len(r.reads), wantNow, wantReads)
		}
	}
	r.active = false
	step("no phone", "", 0)
	r.active = true
	step("first build", "parser.go", 1)
	r.doing[session] = watchmangoal.Activity{Tool: "Read", Detail: "lexer.go"}
	for range 20 {
		step("a commit", "parser.go", 1)
	}
	r.now = r.now.Add(nowReadEvery)
	step("later", "lexer.go", 2)

	exec(t, r.d, `UPDATE terminal_sessions SET agent_state = 'waiting' WHERE id = ?`, session)
	r.now = r.now.Add(nowReadEvery)
	step("waiting", "", 2)

	// On another task of the plan, the old call is not what it does there.
	exec(t, r.d, `UPDATE terminal_sessions SET agent_state = 'working' WHERE id = ?`, session)
	step("working again", "lexer.go", 3)
	other, _ := r.task("Write the docs")
	exec(t, r.d, `DELETE FROM terminal_sessions WHERE target_id = ?`, other)
	exec(t, r.d, `UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, other, session)
	r.doing[session] = watchmangoal.Activity{Tool: "Write", Detail: "README"}
	for _, it := range r.record().Progress.Items {
		if want := map[int64]string{task: "", other: "README"}[it.TargetID]; it.Now != want {
			t.Errorf("task %d: now %q, want %q", it.TargetID, it.Now, want)
		}
	}
}

func TestWatchmanSessionSlice_CapsTheReadsOfOneBuild(t *testing.T) {
	r := newWatchmanRig(t)
	r.arm("session", r.session, armedAt, "desktop")
	for range nowReadsMax + 2 {
		_, session := r.task("Task")
		r.doing[session] = watchmangoal.Activity{} // it has a live run
	}
	for _, want := range []int{nowReadsMax, nowReadsMax + 2, nowReadsMax + 2} {
		if r.record(); len(r.reads) != want {
			t.Errorf("%d reads, want %d", len(r.reads), want)
		}
	}
}

// An unreadable transcript reads as an empty activity: the record goes out
// with an empty Now. A shell command never does: the phone gets the rule of
// the Watchman chat's prompt.
func TestWatchmanSessionSlice_NowIsRedactedOrEmpty(t *testing.T) {
	r := newWatchmanRig(t)
	_, unreadable := r.task("Unreadable")
	_, shell := r.task("Shell")
	_, secret := r.task("Secret")
	token := "ghp_" + strings.Repeat("a1B2", 9)
	r.doing[unreadable] = watchmangoal.Activity{}
	r.doing[shell] = watchmangoal.Activity{Text: "deploy --password hunter2", Tool: "Bash"}
	r.doing[secret] = watchmangoal.Activity{Text: "x", Tool: "Grep", Detail: "find " + token}
	items := r.record().Progress.Items
	if len(items) != 3 || items[0].Now != "" || items[1].Now != "Bash" || items[2].Now == "" || strings.Contains(items[2].Now, token) {
		t.Errorf("items %+v", items)
	}
}

// What holds a blocked task stays on the Mac: the phone learns that it is
// blocked, never the stopped command or the question about it.
func TestWatchmanSessionSlice_NoStoppedCommand(t *testing.T) {
	r := newWatchmanRig(t)
	task, session := r.task("Trial run")
	exec(t, r.d, `UPDATE targets SET status_actor = 'agent', status = 'blocked' WHERE id = ?`, task)
	if err := r.d.ParkWatchmanGuard(db.WatchmanItem{WorkbenchID: r.bench, SessionID: session, TargetID: task, Question: "delete_outside — Bash: rm -r /elsewhere/trial-export",
		ParkReason: "delete_outside", GuardKey: "k", GuardText: "rm -r /elsewhere/trial-export"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	p, err := watchmangoal.LoadProgress(context.Background(), r.d, r.bench, r.session, time.Now(), nil)
	if err != nil || len(p.Items) != 1 || p.Items[0].Block == nil || p.Items[0].Block.Command == "" {
		t.Fatalf("the Mac's progress has no stopped command: %+v, %v", p.Items, err)
	}
	if it := r.record().Progress.Items; len(it) != 1 || !it[0].Blocked {
		t.Errorf("items %+v", it)
	}
	alone := insertTarget(t, r.d, r.bench, targetSeed{})
	lead := insertSession(t, r.d, r.bench, sessionSeed{target: &alone})
	r.arm("session", lead, armedAt, "desktop")
	exec(t, r.d, `UPDATE targets SET status_actor = 'agent', status = 'blocked', blocked_who = 'owner', blocked_step = 'Clear trial-export' WHERE id = ?`, alone)
	if p, err = watchmangoal.LoadProgress(context.Background(), r.d, r.bench, lead, time.Now(), nil); err != nil || p.Block == nil {
		t.Fatalf("the Mac's progress has no block of the goal itself: %+v, %v", p, err)
	}
	items, err := r.src.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if strings.Contains(string(it.Payload), "trial-export") || strings.Contains(string(it.Payload), `"block"`) {
			t.Errorf("published: %s", it.Payload)
		}
	}
}

func TestWatchmanSessionSlice_ProgressCaps(t *testing.T) {
	r := newWatchmanRig(t)
	insert := func(status string) {
		insertTarget(t, r.d, r.bench, targetSeed{status: status, parent: &r.target})
	}
	for range 3 {
		insert("done")
	}
	for range watchmanTasksMax - 1 {
		insert("todo")
	}
	p := r.record().Progress
	if p.Tasks != watchmanTasksMax+2 || p.Merged != 3 || len(p.Items) != watchmanTasksMax || p.Items[0].Stage != "merged" || p.Items[1].Stage != "plan" {
		t.Errorf("%d tasks, %d merged, %d items", p.Tasks, p.Merged, len(p.Items))
	}
}

// A session with no target has progress only once it is handed over.
func TestWatchmanSessionSlice_NoTargetNoProgress(t *testing.T) {
	r := newWatchmanRig(t)
	exec(t, r.d, `UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, r.session)
	if p := r.record().Progress; p != nil {
		t.Errorf("progress %+v", p)
	}
	r.arm("session", r.session, armedAt, "desktop")
	if p := r.record().Progress; p == nil || p.TargetID != 0 || p.Running != 1 {
		t.Errorf("progress %+v", p)
	}
}

func TestWatchmanSessionSlice_ReadsProgressOncePerTarget(t *testing.T) {
	r := newWatchmanRig(t)
	for range 5 {
		insertSession(t, r.d, r.bench, sessionSeed{target: &r.target})
	}
	var own []int64 // no target: each has its own items
	for n := range 2 {
		own = append(own, insertSession(t, r.d, r.bench, sessionSeed{}))
		r.arm("session", own[n], armedAt, "desktop")
		for i := range n + 1 {
			exec(t, r.d, `INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, outcome, feedback, question, created_at)
				VALUES (?, ?, 'ask', 'ask', ?, 'done', 'answered', 'corrected', 'Which?', ?)`, r.bench, own[n], 10*n+i, armedAt)
		}
	}
	r.arm("session", r.session, armedAt, "desktop")
	for build := range 2 {
		r.loads = nil
		got := r.records()
		want := map[watchmangoal.ProgressKey]int{{Workbench: r.bench, Target: r.target}: 1,
			{Workbench: r.bench, Session: own[0]}: 1, {Workbench: r.bench, Session: own[1]}: 1}
		counts := map[watchmangoal.ProgressKey]int{}
		for _, k := range r.loads {
			counts[k]++
		}
		if !maps.Equal(counts, want) {
			t.Errorf("build %d read %v, want %v", build, counts, want)
		}
		if len(got) != 8 {
			t.Fatalf("%d records", len(got))
		}
		for id, p := range got {
			running, corrections := 6, 0
			if n := slices.Index(own, p.SessionID); n >= 0 {
				running, corrections = 1, n+1
			}
			if p.Progress == nil || p.Progress.TargetID != p.TargetID || p.Progress.Running != running || p.Progress.Corrections != corrections {
				t.Errorf("session %s on target %d: progress %+v, want %d running, %d corrections", id, p.TargetID, p.Progress, running, corrections)
			}
		}
	}
}

func TestWatchmanSessionSlice_BoundsTheReadsOfUnarmedProgress(t *testing.T) {
	r := newWatchmanRig(t)
	step := func(what string, wantTasks, wantLoads int) {
		t.Helper()
		if p := r.record().Progress; p == nil || p.Tasks != wantTasks || len(r.loads) != wantLoads {
			t.Errorf("%s: progress %+v after %d reads, want %d tasks after %d", what, p, len(r.loads), wantTasks, wantLoads)
		}
	}
	add := func() { insertTarget(t, r.d, r.bench, targetSeed{parent: &r.target}) }
	step("first build", 0, 1)
	add()
	for range 20 {
		step("a commit", 0, 1)
	}
	r.now = r.now.Add(progressReadEvery)
	step("later", 1, 2)

	// Another session of the target handed over: both get the change at once.
	other := insertSession(t, r.d, r.bench, sessionSeed{target: &r.target})
	r.arm("session", other, armedAt, "desktop")
	add()
	step("armed", 2, 3)
	add()
	step("armed, a commit", 3, 4)

	// After Take back the last read stands for the same time.
	exec(t, r.d, `DELETE FROM watchman_arming`)
	add()
	step("taken back", 3, 4)
	r.now = r.now.Add(-time.Hour)
	step("the clock went back", 4, 5)
}

// One unreadable row costs only the progress it belongs to.
func TestWatchmanSessionSlice_UnreadableProgressStaysOut(t *testing.T) {
	r := newWatchmanRig(t)
	r.arm("session", r.session, armedAt, "desktop")
	bad := insertTarget(t, r.d, r.bench, targetSeed{})
	task := insertTarget(t, r.d, r.bench, targetSeed{parent: &bad})
	broken := insertSession(t, r.d, r.bench, sessionSeed{target: &bad})
	r.arm("session", broken, armedAt, "desktop")
	const secret = "not-a-time"
	exec(t, r.d, `DELETE FROM target_status_history WHERE target_id = ?`, task)
	history := lastID(t, exec(t, r.d, `INSERT INTO target_status_history (target_id, to_status, changed_at, actor) VALUES (?, 'todo', ?, 'agent')`, task, secret))

	var logged bytes.Buffer
	was := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(was) })
	step := func(what string, readable bool, wantLines int) {
		t.Helper()
		got := r.records()
		if p, ok := got[strconv.FormatInt(broken, 10)]; !ok || !p.Armed || (p.Progress != nil) != readable {
			t.Errorf("%s: the broken session's record %+v", what, p)
		}
		if p := got[strconv.FormatInt(r.session, 10)]; p.Progress == nil {
			t.Errorf("%s: the good session lost its progress", what)
		}
		if n := strings.Count(logged.String(), "was not read (error)"); n != wantLines {
			t.Errorf("%s: %d lines, want %d: %s", what, n, wantLines, logged.String())
		}
	}
	step("broken", false, 1)
	step("still broken", false, 1)
	exec(t, r.d, `UPDATE target_status_history SET changed_at = ? WHERE id = ?`, armedAt, history)
	step("repaired", true, 1)
	exec(t, r.d, `UPDATE target_status_history SET changed_at = ? WHERE id = ?`, secret, history)
	step("broken again", false, 2)
	if strings.Contains(logged.String(), secret) {
		t.Errorf("the log has the row's text: %s", logged.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.beforeLoads = cancel
	if _, err := r.src.Items(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled build: %v", err)
	}
}

// A session moved to another target between the records' read and the
// progress's never shows one target's goal beside the other's progress.
func TestWatchmanSessionSlice_ProgressIsOfTheRecordsTarget(t *testing.T) {
	r := newWatchmanRig(t)
	r.setGoal(0, "Tests pass")
	r.arm("session", r.session, armedAt, "desktop")
	other := insertTarget(t, r.d, r.bench, targetSeed{})
	r.beforeLoads = func() {
		exec(t, r.d, `UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, other, r.session)
	}
	p := r.record()
	if p.TargetID != r.target || p.Goal == nil || p.Progress == nil || p.Progress.TargetID != r.target || p.Progress.Total != 1 {
		t.Errorf("moved during the build: %+v, progress %+v", p, p.Progress)
	}
	r.beforeLoads = nil
	if p = r.record(); p.TargetID != other || p.Goal != nil || p.Progress == nil || p.Progress.TargetID != other {
		t.Errorf("the next build: %+v, progress %+v", p, p.Progress)
	}
}

// BenchmarkWatchmanSessionSlice is one build over 50 sessions and 5000
// Watchman items, by how many targets the sessions are on and how many of the
// sessions are armed. first reads every target, as the first build does.
func BenchmarkWatchmanSessionSlice(b *testing.B) {
	const sessions, items, tasks = 50, 5000, 10
	for _, c := range []struct {
		name           string
		targets, armed int
		first          bool
	}{
		{"one target, one armed", 1, 1, false},
		{"own targets, none armed, first build", sessions, 0, true},
		{"own targets, none armed", sessions, 0, false},
		{"own targets, one armed", sessions, 1, false},
		{"own targets, all armed", sessions, sessions, false},
	} {
		b.Run(c.name, func(b *testing.B) {
			d, err := db.Open(":memory:")
			if err != nil {
				b.Fatal(err)
			}
			defer d.Close()
			insert := func(q string, args ...any) int64 {
				b.Helper()
				res, err := d.Exec(q, args...)
				if err != nil {
					b.Fatal(err)
				}
				id, err := res.LastInsertId()
				if err != nil {
					b.Fatal(err)
				}
				return id
			}
			target := func(bench int64, parent any) int64 {
				return insert(`INSERT INTO targets (text, level, custom_label, period_start, period_end, parent_id, status, priority, ownership, source_type, project_id)
					VALUES ('Task', 'custom', 'project', '2026-12-09', '2026-12-09', ?, 'in_progress', 'medium', 'mine', 'chat', ?)`, parent, bench)
			}
			now := time.Now().UTC()
			bench := insert(`INSERT INTO projects (name, folder_path) VALUES ('acme', '/tmp/acme')`)
			insert(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, '/tmp/acme', 0, 'owner', 'acme')`, bench)
			var targets, ids []int64
			for n := range c.targets {
				targets = append(targets, target(bench, nil))
				for range tasks {
					target(bench, targets[n])
				}
			}
			for n := range sessions {
				ids = append(ids, insert(`INSERT INTO terminal_sessions (project_id, kind, title, target_id, folder_path, last_active_at)
					VALUES (?, 'codex', 'Session', ?, '/tmp/acme', ?)`, bench, targets[n%c.targets], dbStamp(now)))
				if n < c.armed {
					insert(`INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', ?, ?, 'cli')`, ids[n], dbStamp(now))
				}
			}
			for n := range items {
				insert(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, question, choice, created_at)
					VALUES (?, ?, ?, 'ask', 'ask', ?, 'done', 'answered', 'Which cache?', 'SQLite', ?)`,
					bench, ids[n%sessions], targets[n%c.targets], n+1, dbStamp(now))
			}
			src := WatchmanSession(d, TerminalSessions(d, TerminalSessionOptions{}), WatchmanSessionOptions{Now: func() time.Time { return now }}).(*watchmanSessionSource)
			if _, err := src.Items(context.Background()); err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				if c.first {
					src.progress = nil
				}
				got, err := src.Items(context.Background())
				if err != nil || len(got) != sessions {
					b.Fatalf("%d records: %v", len(got), err)
				}
			}
		})
	}
}

// The goal carries its decision lines with their items' state, each
// criterion its History, and the target it was drafted from.
func TestWatchmanSessionSlice_DecisionsHistoryAndDraftedFrom(t *testing.T) {
	r := newWatchmanRig(t)
	if _, err := watchmangoal.Set(context.Background(), r.d, watchmangoal.SetRequest{
		TargetID: r.target, Goal: "Ship it", Criteria: []string{"Tests pass"}, By: "owner_phone", DraftedFrom: r.target,
	}); err != nil {
		t.Fatal(err)
	}
	g := r.record().Goal
	if g.DraftedFrom != r.target || len(g.Decisions) != 0 || len(g.Criteria[0].History) != 1 ||
		g.Criteria[0].History[0].By != "owner_edit" || g.Criteria[0].History[0].DraftedFrom != r.target {
		t.Fatalf("goal %+v", g)
	}
	var item int64
	r.changed("watchman_items", func() {
		res, err := r.d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, question, choice, created_at, decided_at, feedback, feedback_text)
			VALUES (?, ?, ?, 'ask', 'session', 1, 'done', 'answered', 'Which cache?', 'Global', '2026-12-09T10:00:00Z', '2026-12-09T10:01:00Z', 'corrected', 'Local')`,
			r.bench, r.session, r.target)
		if err != nil {
			t.Fatal(err)
		}
		item, _ = res.LastInsertId()
		if err := r.d.WithTx(func(tx *sql.Tx) error {
			conv, err := watchmangoal.ConversationFor(tx, r.target)
			if err != nil {
				return err
			}
			_, err = tx.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, client_key) VALUES (?, 'assistant', 'line', 1, ?)`,
				conv, db.WatchmanItemChatKey(item))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})
	g = r.record().Goal
	if len(g.Decisions) != 1 {
		t.Fatalf("decisions %+v", g.Decisions)
	}
	d := g.Decisions[0]
	if d.ItemID != item || d.MessageID == 0 || d.Feedback != "corrected" || d.FeedbackText != "Local" || !d.Judgeable ||
		!d.DecidedAt.Equal(time.Date(2026, 12, 9, 10, 1, 0, 0, time.UTC)) || d.Question != "Which cache?" || d.CorrectionSentAt != nil {
		t.Errorf("decision %+v", d)
	}
	// The Mac's courier could not send it: the phone says why (H7).
	r.changed("watchman_items", func() {
		if _, err := r.d.Exec(`UPDATE watchman_items SET correction_problem = 'its session is not running on this Mac' WHERE id = ?`, item); err != nil {
			t.Fatal(err)
		}
	})
	if d := r.record().Goal.Decisions[0]; d.CorrectionProblem != "its session is not running on this Mac" {
		t.Errorf("problem %q", d.CorrectionProblem)
	}
	// #3033: its session did not confirm it: it may have been sent, so the phone hears that, never "not sent"; the
	// reason an earlier version stored for a cut-off line counts too.
	for _, problem := range []string{db.WatchmanCorrectionUnconfirmed, "the line to session 3 was cut off and may be in its prompt"} {
		r.changed("watchman_items", func() {
			if _, err := r.d.Exec(`UPDATE watchman_items SET correction_problem = ? WHERE id = ?`, problem, item); err != nil {
				t.Fatal(err)
			}
		})
		if d := r.record().Goal.Decisions[0]; !d.CorrectionUnconfirmed || d.CorrectionProblem != "" {
			t.Errorf("%q: unconfirmed %v, problem %q", problem, d.CorrectionUnconfirmed, d.CorrectionProblem)
		}
	}
	// The Mac sent the correction to the session: the phone says so.
	r.changed("watchman_items", func() {
		if _, err := r.d.Exec(`UPDATE watchman_items SET correction_sent_at = '2026-12-09T10:05:00Z' WHERE id = ?`, item); err != nil {
			t.Fatal(err)
		}
	})
	if d := r.record().Goal.Decisions[0]; d.CorrectionSentAt == nil || !d.CorrectionSentAt.Equal(time.Date(2026, 12, 9, 10, 5, 0, 0, time.UTC)) {
		t.Errorf("sent at %v", d.CorrectionSentAt)
	}
	// Sent wins over a problem left from an earlier try: the phone shows Sent only.
	if d := r.record().Goal.Decisions[0]; d.CorrectionProblem != "" || d.CorrectionUnconfirmed {
		t.Errorf("problem after sent %q, unconfirmed %v", d.CorrectionProblem, d.CorrectionUnconfirmed)
	}
}

// A task's Serves and Changes reach the phone.
func TestWatchmanSessionSlice_TaskServesAndChanges(t *testing.T) {
	r := newWatchmanRig(t)
	r.setGoal(0, "Tests pass")
	task := insertTarget(t, r.d, r.bench, targetSeed{status: "in_progress", parent: &r.target})
	worker := insertSession(t, r.d, r.bench, sessionSeed{target: &task})
	r.changed("review_rounds", func() {
		exec(t, r.d, `INSERT INTO review_rounds (project_id, session_id, folder_root, base_sha, tree_sha, status, head_sha) VALUES (?, ?, '/tmp/acme', 'b', 't', 'sent', 'abcdef0123')`,
			r.bench, worker)
	})
	r.changed("watchman_criteria", func() {
		exec(t, r.d, `UPDATE watchman_criteria SET verdict = 'met', evidence = '[{"kind":"commit","ref":"abcdef0","label":"c"}]' WHERE target_id = ?`, r.target)
	})
	r.changed("workbench_pr_states", func() {})
	items := r.record().Progress.Items
	if len(items) != 1 || len(items[0].Serves) != 1 || len(items[0].Changes.Commits) != 1 || items[0].Changes.Commits[0] != "abcdef0123" {
		t.Errorf("items %+v", items)
	}
}

// A decision's question and choice reach the phone redacted, as the chat's
// decision line is, and every text the judge or the owner wrote is clipped in
// bytes too: a grapheme of a family emoji is 25 bytes (F3, F4).
func TestWatchmanSessionSlice_DecisionTextsRedactedAndByteClipped(t *testing.T) {
	r := newWatchmanRig(t)
	r.setGoal(0, "Tests pass")
	family := strings.Repeat("👨‍👩‍👧‍👦", 2000)
	secret := "sk-ant-api03-abcdefghijklmnop" // leak-check:allow
	res, err := r.d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome, question, choice, created_at, decided_at, feedback, feedback_text)
		VALUES (?, ?, ?, 'ask', 'session', 1, 'done', 'answered', ?, ?, '2026-12-09T10:00:00Z', '2026-12-09T10:01:00Z', 'corrected', ?)`,
		r.bench, r.session, r.target, "Use key "+secret+"?", "Yes, "+secret, family)
	if err != nil {
		t.Fatal(err)
	}
	item, _ := res.LastInsertId()
	if err := r.d.WithTx(func(tx *sql.Tx) error {
		conv, err := watchmangoal.ConversationFor(tx, r.target)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at, client_key) VALUES (?, 'assistant', 'line', 1, ?)`,
			conv, db.WatchmanItemChatKey(item))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	g := r.record().Goal
	if len(g.Decisions) != 1 {
		t.Fatalf("decisions %+v", g.Decisions)
	}
	d := g.Decisions[0]
	if strings.Contains(d.Question, secret) || strings.Contains(d.Choice, secret) || !strings.Contains(d.Choice, "[secret]") {
		t.Errorf("unredacted: %q / %q", d.Question, d.Choice)
	}
	if len(d.FeedbackText) > watchmanWhyLimit*watchmanBytesPerGrapheme || !utf8.ValidString(d.FeedbackText) {
		t.Errorf("feedback text %d bytes", len(d.FeedbackText))
	}
}

// A record whose optional texts are all at their caps still fits the
// envelope: History loses its middle events (the first and the newest stay),
// then the oldest decisions go, then the evidence (F4).
func TestEncodeWatchmanSession_FitsTheBudget(t *testing.T) {
	big := strings.Repeat("ё", watchmanWhyLimit*watchmanBytesPerGrapheme/2)
	g := &watchmanGoal{TargetID: 1, Text: "Ship it"}
	for c := range 12 {
		crit := watchmanCriterion{ID: int64(c + 1), Text: "criterion", Verdict: "unknown", Why: big}
		for e := range watchmanEvidenceMax {
			crit.Evidence = append(crit.Evidence, watchmangoal.Evidence{Ref: big[:watchmanEvidenceLimit*2], Label: strconv.Itoa(e)})
		}
		for e := range 20 {
			crit.History = append(crit.History, watchmanCriterionEvent{Verdict: "met", Why: big, By: "judge" + strconv.Itoa(e)})
		}
		g.Criteria = append(g.Criteria, crit)
	}
	for i := range watchmanDecisionsMax {
		g.Decisions = append(g.Decisions, watchmanDecision{ItemID: int64(i + 1), Question: big, Choice: big, FeedbackText: big})
	}
	before, err := wire.Marshal(watchmanSessionPayload{SessionID: 7, Goal: g})
	if err != nil {
		t.Fatal(err)
	}
	if len(before) <= watchmanRecordBudget {
		t.Fatalf("the seed is %d bytes, not over the budget", len(before))
	}
	b, err := encodeWatchmanSession(watchmanSessionPayload{SessionID: 7, Goal: g})
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > watchmanRecordBudget {
		t.Fatalf("%d bytes over the budget %d", len(b), watchmanRecordBudget)
	}
	var p watchmanSessionPayload
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Goal.Criteria) != 12 || len(p.Goal.Decisions) == 0 || p.Goal.Decisions[0].ItemID != 1 {
		t.Fatalf("criteria %d, decisions %d", len(p.Goal.Criteria), len(p.Goal.Decisions))
	}
	for _, c := range p.Goal.Criteria {
		if n := len(c.History); n < 2 || c.History[0].By != "judge0" || c.History[n-1].By != "judge19" {
			t.Fatalf("history of %d: %+v", c.ID, c.History)
		}
	}
	// The goal the next record shares is not cut.
	if len(g.Decisions) != watchmanDecisionsMax || len(g.Criteria[0].History) != 20 || len(g.Criteria[0].Evidence) != watchmanEvidenceMax {
		t.Error("the shared goal was cut in place")
	}
}

// An over-budget record is cut by the measured sizes of what it drops and
// encoded whole once more, not once per cut (#2732 H5): a few hundred cuts
// stay two encodes of the record.
func TestEncodeWatchmanSession_EncodesTheRecordAtMostTwice(t *testing.T) {
	big := strings.Repeat("ё", watchmanWhyLimit*watchmanBytesPerGrapheme/2)
	g := &watchmanGoal{TargetID: 1, Text: "Ship it"}
	for c := range 12 {
		crit := watchmanCriterion{ID: int64(c + 1), Text: "criterion", Verdict: "unknown", Why: big}
		for e := range watchmanEvidenceMax {
			crit.Evidence = append(crit.Evidence, watchmangoal.Evidence{Ref: big[:watchmanEvidenceLimit*2], Label: strconv.Itoa(e)})
		}
		for e := range 20 {
			crit.History = append(crit.History, watchmanCriterionEvent{Verdict: "met", Why: big, By: "judge" + strconv.Itoa(e)})
		}
		g.Criteria = append(g.Criteria, crit)
	}
	for i := range watchmanDecisionsMax {
		g.Decisions = append(g.Decisions, watchmanDecision{ItemID: int64(i + 1), Question: big, Choice: big, FeedbackText: big})
	}
	encodes := 0
	orig := marshalWatchmanRecord
	marshalWatchmanRecord = func(r watchmanSessionPayload) ([]byte, error) { encodes++; return orig(r) }
	t.Cleanup(func() { marshalWatchmanRecord = orig })
	b, err := encodeWatchmanSession(watchmanSessionPayload{SessionID: 7, Goal: g,
		Progress: &watchmanProgress{}, Journal: []watchmanEvent{{Text: big}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > watchmanRecordBudget {
		t.Fatalf("%d bytes over the budget %d", len(b), watchmanRecordBudget)
	}
	if encodes > 2 {
		t.Errorf("the record was encoded %d times", encodes)
	}
}
