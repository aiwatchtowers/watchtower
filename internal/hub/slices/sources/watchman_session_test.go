package sources

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"watchtower/internal/db"
	hubslices "watchtower/internal/hub/slices"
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
}

func newWatchmanRig(t *testing.T) *watchmanRig {
	t.Helper()
	r := &watchmanRig{t: t, d: openDB(t), now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC), active: true, doing: map[int64]watchmangoal.Activity{}}
	r.bench = insertWorkbench(t, r.d, "acme", "/tmp/acme")
	r.target = insertTarget(t, r.d, r.bench, targetSeed{})
	r.session = insertSession(t, r.d, r.bench, sessionSeed{target: &r.target})
	r.src = WatchmanSession(r.d, TerminalSessions(r.d, TerminalSessionOptions{}), WatchmanSessionOptions{
		Activity: func(_ context.Context, session int64) watchmangoal.Activity {
			r.reads = append(r.reads, session)
			return r.doing[session]
		},
		Active: func() bool { return r.active },
		Now:    func() time.Time { return r.now },
	})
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

func TestWatchmanSessionSlice_PublishesOnSubtreeChange(t *testing.T) {
	r := newWatchmanRig(t)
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

// Nothing in the progress is bound to the phone's poll or to the number of
// commits: an agent is read at most once in nowReadEvery, and only while a
// phone is linked and it works.
func TestWatchmanSessionSlice_BoundsTheActivityReads(t *testing.T) {
	r := newWatchmanRig(t)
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
	for range nowReadsMax + 2 {
		r.task("Task")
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
