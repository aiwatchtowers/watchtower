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
}

func newWatchmanRig(t *testing.T) *watchmanRig {
	t.Helper()
	r := &watchmanRig{t: t, d: openDB(t)}
	r.bench = insertWorkbench(t, r.d, "acme", "/tmp/acme")
	r.target = insertTarget(t, r.d, r.bench, targetSeed{})
	r.session = insertSession(t, r.d, r.bench, sessionSeed{target: &r.target})
	r.src = WatchmanSession(r.d, TerminalSessions(r.d, TerminalSessionOptions{}))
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
