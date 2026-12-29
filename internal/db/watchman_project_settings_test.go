package db

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// putProjectSetting plants a row with a fixed updated_at.
func putProjectSetting(t *testing.T, d *DB, wb int64, key, value string, at time.Time) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(workbench_id, key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		wb, key, value, wmNanoTime(at))
	require.NoError(t, err)
}

func effective(t *testing.T, d *DB, wb int64) WatchmanSettings {
	t.Helper()
	s, err := WatchmanEffectiveSettings(d, wb)
	require.NoError(t, err)
	return s
}

func TestWatchmanEffectiveSettings_DefaultAll(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	s := effective(t, d, wb)
	assert.Equal(t, WatchmanSetting{Value: "all", Source: "default"}, s.Values["auto_merge"])
	assert.False(t, s.Armed)
	assert.Empty(t, s.LastSaved)
}

func TestWatchmanEffectiveSettings_UnknownValueIsOff(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	putProjectSetting(t, d, wb, "auto_merge", "bogus", time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	s := effective(t, d, wb)
	assert.Equal(t, WatchmanSetting{Value: "off", Source: "project"}, s.Values["auto_merge"])
	assert.Equal(t, "off", s.LastSaved, "a garbled last value pre-fills the strictest")
}

func TestWatchmanEffectiveSettings_PreFillArmed(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	putProjectSetting(t, d, other, "auto_merge", "off", time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	sess := newTestSession(t, d, wb)
	_, err := d.ArmWatchman(WatchmanArming{Scope: "session", RefID: sess, ArmedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), ArmedBy: "cli"})
	require.NoError(t, err)
	s := effective(t, d, wb)
	assert.True(t, s.Armed)
	assert.Equal(t, "all", s.PreFill)
	assert.Equal(t, "Now: Watchman merges everything, as before. Pick another and Save to change it.", s.PreFillHint)

	// A target armed on the bench counts too.
	wb2 := newTestWorkbench(t, d)
	tgt := insertWorkbenchTargetRow(t, d, wb2, "billing")
	_, err = d.ArmWatchman(WatchmanArming{Scope: "target", RefID: tgt, ArmedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), ArmedBy: "cli"})
	require.NoError(t, err)
	s = effective(t, d, wb2)
	assert.True(t, s.Armed)
	assert.Equal(t, "all", s.PreFill)
	// The other bench is not armed: its pre-fill is the last saved value.
	assert.False(t, effective(t, d, other).Armed)
}

func TestWatchmanEffectiveSettings_PreFillLastSaved(t *testing.T) {
	d := openTestDB(t)
	a, b, c := newTestWorkbench(t, d), newTestWorkbench(t, d), newTestWorkbench(t, d)
	s := effective(t, d, c)
	assert.Equal(t, "umbrella", s.PreFill, "nothing saved yet")
	assert.Equal(t, "Skip it and the first hand-over asks. Anything else — tell it in the chat below.", s.PreFillHint)

	putProjectSetting(t, d, b, "auto_merge", "all", time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC))
	putProjectSetting(t, d, a, "auto_merge", "off", time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	s = effective(t, d, c)
	assert.Equal(t, "off", s.LastSaved)
	assert.Equal(t, "off", s.PreFill)
	assert.Equal(t, "Pre-filled from your last project. Skip it and the first hand-over asks. Anything else — tell it in the chat below.", s.PreFillHint)
	assert.Equal(t, WatchmanSetting{Value: "all", Source: "default"}, s.Values["auto_merge"])
}

// Saves in one second still order: updated_at is sub-second, and the later
// update of the older row wins (codex#5).
func TestWatchmanSettings_LastSavedSubSecond(t *testing.T) {
	d := openTestDB(t)
	a, b, c := newTestWorkbench(t, d), newTestWorkbench(t, d), newTestWorkbench(t, d)
	putProjectSetting(t, d, a, "auto_merge", "off", time.Date(2026, 12, 9, 10, 0, 0, 200_000_000, time.UTC))
	putProjectSetting(t, d, b, "auto_merge", "all", time.Date(2026, 12, 9, 10, 0, 0, 500_000_000, time.UTC))
	assert.Equal(t, "all", effective(t, d, c).LastSaved)
	putProjectSetting(t, d, a, "auto_merge", "umbrella", time.Date(2026, 12, 9, 10, 0, 0, 700_000_000, time.UTC))
	assert.Equal(t, "umbrella", effective(t, d, c).LastSaved)

	// The writers store now in the same sub-second form.
	_, err := SetWatchmanProjectSetting(d, b, "auto_merge", "off", time.Date(2026, 12, 9, 10, 0, 1, 100_000_000, time.UTC))
	require.NoError(t, err)
	at2 := time.Date(2026, 12, 9, 10, 0, 1, 900_000_000, time.UTC)
	_, err = SetWatchmanProjectSetting(d, a, "auto_merge", "all", at2)
	require.NoError(t, err)
	assert.Equal(t, "all", effective(t, d, c).LastSaved)
	var at string
	require.NoError(t, d.QueryRow(`SELECT updated_at FROM watchman_project_settings WHERE workbench_id = ?`, a).Scan(&at))
	assert.Equal(t, "2026-12-09T10:00:01.900000000Z", at, "fixed-width, so the text sorts as the time")
	applied, err := SetWatchmanProjectSettingIf(d, b, "auto_merge", "off", "umbrella", time.Date(2026, 12, 9, 10, 0, 2, 0, time.UTC))
	require.NoError(t, err)
	require.True(t, applied)
	assert.Equal(t, "umbrella", effective(t, d, c).LastSaved, "the If writer stamps its now too")
}

// A workbench that does not exist is an error, never the defaults (F3).
func TestWatchmanEffectiveSettings_NoWorkbench(t *testing.T) {
	d := openTestDB(t)
	_, err := WatchmanEffectiveSettings(d, 9999)
	require.ErrorIs(t, err, ErrWorkbenchNotFound)
}

// Smoke test of the transaction paths (*sql.DB, *DB, rollback): it does not
// prove the read and the write are atomic — SQLite's single writer makes a
// deterministic two-writer test impractical here.
func TestSetWatchmanProjectSetting_OwnTx(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	_, err := SetWatchmanProjectSetting(d.DB, wb, "auto_merge", "off", ownerMergeNow)
	require.NoError(t, err)
	prev, err := SetWatchmanProjectSetting(d, wb, "auto_merge", "umbrella", ownerMergeNow)
	require.NoError(t, err)
	assert.Equal(t, "off", prev)
	// A failed write rolls back with nothing half-done.
	_, err = d.Exec(`CREATE TRIGGER wps_refuse BEFORE UPDATE ON watchman_project_settings BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)
	_, err = SetWatchmanProjectSetting(d, wb, "auto_merge", "all", ownerMergeNow)
	require.Error(t, err)
	assert.Equal(t, "umbrella", effective(t, d, wb).Values["auto_merge"].Value)
}

func TestSetWatchmanProjectSetting_PrevAndUndo(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	prev, err := SetWatchmanProjectSetting(d, wb, "auto_merge", "off", ownerMergeNow)
	require.NoError(t, err)
	assert.Empty(t, prev, "a first write has no previous value")
	assert.Equal(t, WatchmanSetting{Value: "off", Source: "project"}, effective(t, d, wb).Values["auto_merge"])

	prev, err = SetWatchmanProjectSetting(d, wb, "auto_merge", "umbrella", ownerMergeNow)
	require.NoError(t, err)
	assert.Equal(t, "off", prev)

	// The undo of the first write writes back "" and deletes the row.
	prev, err = SetWatchmanProjectSetting(d, wb, "auto_merge", "", ownerMergeNow)
	require.NoError(t, err)
	assert.Equal(t, "umbrella", prev)
	assert.Equal(t, WatchmanSetting{Value: "all", Source: "default"}, effective(t, d, wb).Values["auto_merge"])
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_project_settings`).Scan(&n))
	assert.Zero(t, n)
}

func TestSetWatchmanProjectSetting_RejectsUnknown(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	_, err := SetWatchmanProjectSetting(d, wb, "foo", "off", ownerMergeNow)
	require.Error(t, err)
	_, err = SetWatchmanProjectSetting(d, wb, "auto_merge", "maybe", ownerMergeNow)
	require.Error(t, err)
	_, err = SetWatchmanProjectSetting(d, wb, "foo", "", ownerMergeNow)
	require.Error(t, err)
	_, err = SetWatchmanProjectSettingIf(d, wb, "auto_merge", "", "maybe", ownerMergeNow)
	require.Error(t, err)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_project_settings`).Scan(&n))
	assert.Zero(t, n)
}

func TestSetWatchmanProjectSettingIf_StaleRefused(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	_, err := SetWatchmanProjectSetting(d, wb, "auto_merge", "umbrella", ownerMergeNow)
	require.NoError(t, err)
	applied, err := SetWatchmanProjectSettingIf(d, wb, "auto_merge", "off", "all", ownerMergeNow)
	require.NoError(t, err)
	assert.False(t, applied)
	assert.Equal(t, "umbrella", effective(t, d, wb).Values["auto_merge"].Value)

	// The undo whose line is current applies; an undo to "" deletes the row.
	applied, err = SetWatchmanProjectSettingIf(d, wb, "auto_merge", "umbrella", "off", ownerMergeNow)
	require.NoError(t, err)
	assert.True(t, applied)
	assert.Equal(t, "off", effective(t, d, wb).Values["auto_merge"].Value)
	applied, err = SetWatchmanProjectSettingIf(d, wb, "auto_merge", "umbrella", "", ownerMergeNow)
	require.NoError(t, err)
	assert.False(t, applied, "stale undo of a delete")
	applied, err = SetWatchmanProjectSettingIf(d, wb, "auto_merge", "off", "", ownerMergeNow)
	require.NoError(t, err)
	assert.True(t, applied)
	assert.Equal(t, "default", effective(t, d, wb).Values["auto_merge"].Source)

	// expect "" = no row: an insert only while there is none.
	applied, err = SetWatchmanProjectSettingIf(d, wb, "auto_merge", "", "off", ownerMergeNow)
	require.NoError(t, err)
	assert.True(t, applied)
	applied, err = SetWatchmanProjectSettingIf(d, wb, "auto_merge", "", "umbrella", ownerMergeNow)
	require.NoError(t, err)
	assert.False(t, applied)
	assert.Equal(t, "off", effective(t, d, wb).Values["auto_merge"].Value)
}

func TestWatchmanSettings_LastWriteWinsPerKey(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	for i, v := range []string{"off", "all", "umbrella"} {
		_, err := SetWatchmanProjectSetting(d, wb, "auto_merge", v, ownerMergeNow.Add(time.Duration(i)*time.Second))
		require.NoError(t, err)
	}
	assert.Equal(t, WatchmanSetting{Value: "umbrella", Source: "project"}, effective(t, d, wb).Values["auto_merge"])
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_project_settings WHERE workbench_id = ?`, wb).Scan(&n))
	assert.Equal(t, 1, n)
}

func TestWatchmanSettings_CascadeOnWorkbenchDelete(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	keep := newTestWorkbench(t, d)
	_, err := SetWatchmanProjectSetting(d, wb, "auto_merge", "off", ownerMergeNow)
	require.NoError(t, err)
	_, err = SetWatchmanProjectSetting(d, keep, "auto_merge", "umbrella", ownerMergeNow)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM projects WHERE id = ?`, wb)
	require.NoError(t, err)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_project_settings WHERE workbench_id = ?`, wb).Scan(&n))
	assert.Zero(t, n)
	assert.Equal(t, "umbrella", effective(t, d, keep).Values["auto_merge"].Value)
}

// A setting written inside a caller's transaction rolls back with it.
func TestSetWatchmanProjectSetting_InTx(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	tx, err := d.Begin()
	require.NoError(t, err)
	_, err = SetWatchmanProjectSetting(tx, wb, "auto_merge", "off", ownerMergeNow)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	assert.Equal(t, "default", effective(t, d, wb).Values["auto_merge"].Source)
}

// Smoke test of created/id/via; it does not prove the RETURNING path closes
// the insert race (no deterministic two-writer test on SQLite here).
func TestAddWatchmanExtraLimit_CreatedAndVia(t *testing.T) {
	d := openTestDB(t)
	id, created, err := d.AddWatchmanExtraLimit("command", "terraform apply", "chat")
	require.NoError(t, err)
	assert.True(t, created)
	again, created, err := d.AddWatchmanExtraLimit("command", "terraform apply", "cli")
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, id, again)
	ls, err := d.WatchmanExtraLimits()
	require.NoError(t, err)
	require.Len(t, ls, 1)
	assert.Equal(t, id, ls[0].ID, "created returns the inserted id")
	other, created, err := d.AddWatchmanExtraLimit("command", "make deploy", "cli")
	require.NoError(t, err)
	assert.True(t, created)
	assert.NotEqual(t, id, other)
	ok, err := d.DeleteWatchmanExtraLimit(other)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "chat", ls[0].AddedVia, "the first add's via is kept")

	// A row from before 00223 has no via.
	_, err = d.Exec(`INSERT INTO watchman_extra_limits (kind, pattern, created_at) VALUES ('tool', 'create_jira_issue', '2026-12-01T09:00:00Z')`)
	require.NoError(t, err)
	ls, err = d.WatchmanExtraLimits()
	require.NoError(t, err)
	require.Len(t, ls, 2)
	assert.Empty(t, ls[1].AddedVia)
	_, _, err = d.AddWatchmanExtraLimit("command", "make deploy", "slack")
	require.Error(t, err, "via is chat or cli")
	_, err = d.Exec(`INSERT INTO watchman_extra_limits (kind, pattern, created_at, added_via) VALUES ('tool', 'x', '2026-12-01T09:00:00Z', 'slack')`)
	require.Error(t, err, "the CHECK refuses another via")
}

func TestWatchmanReviews_DefaultAndUnlisted(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	for _, key := range WatchmanReviewKeys {
		assert.Equal(t, WatchmanSetting{Value: "watchman", Source: "default"}, effective(t, d, wb).Values[key], key)
		putProjectSetting(t, d, wb, key, "sometimes", time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC))
		s := effective(t, d, wb)
		assert.Equal(t, WatchmanSetting{Value: "me", Source: "project"}, s.Values[key], key)
		assert.Equal(t, "me", s.ReviewLastSaved[key], key)
	}
}

// Per key the first rule that fits: the project's own value, work already
// handed over, the last save of another project, the owner.
func TestWatchmanReviews_PreFill(t *testing.T) {
	type row struct {
		bench      string
		key, value string
		second     int
	}
	const (
		armedHint = "Now: Watchman approves all three, as before."
		lastHint  = "Pre-filled from your last project."
		firstHint = "All three are yours until you change them."
	)
	for name, c := range map[string]struct {
		armed              bool
		rows               []row
		design, spec, plan string
		hint               string
	}{
		"own value wins": {true, []row{
			{"own", "review_design", "me", 1}, {"b", "review_design", "watchman", 2},
			{"own", "review_spec", "watchman", 1}, {"b", "review_spec", "me", 2},
		}, "me", "watchman", "watchman", armedHint},
		"armed and unset": {true, []row{{"b", "review_design", "me", 1}, {"b", "review_spec", "me", 1}, {"b", "review_plan", "me", 1}},
			"watchman", "watchman", "watchman", armedHint},
		"the newest save of each key": {false, []row{
			{"b", "review_design", "watchman", 3}, {"c", "review_design", "me", 2},
			{"b", "review_spec", "me", 3}, {"c", "review_spec", "watchman", 2},
			{"b", "review_plan", "me", 1}, {"c", "review_plan", "watchman", 2},
		}, "watchman", "me", "watchman", lastHint},
		"a tie goes to the later row":           {false, []row{{"b", "review_plan", "me", 1}, {"c", "review_plan", "watchman", 1}}, "me", "me", "watchman", lastHint},
		"nothing anywhere":                      {false, nil, "me", "me", "me", firstHint},
		"auto_merge is no review":               {false, []row{{"b", "auto_merge", "all", 1}}, "me", "me", "me", firstHint},
		"one key saved elsewhere":               {false, []row{{"b", "review_spec", "watchman", 1}}, "me", "watchman", "me", lastHint},
		"the hint is of the unset keys":         {false, []row{{"own", "review_spec", "watchman", 1}, {"b", "review_spec", "me", 1}}, "me", "watchman", "me", firstHint},
		"all stored, armed or not, has no hint": {true, []row{{"own", "review_design", "me", 1}, {"own", "review_spec", "me", 1}, {"own", "review_plan", "watchman", 1}}, "me", "me", "watchman", ""},
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			benches := map[string]int64{"own": newTestWorkbench(t, d), "b": newTestWorkbench(t, d), "c": newTestWorkbench(t, d)}
			for _, r := range c.rows {
				putProjectSetting(t, d, benches[r.bench], r.key, r.value, time.Date(2026, 12, 10, 10, 0, r.second, 0, time.UTC))
			}
			if c.armed {
				_, err := d.ArmWatchman(WatchmanArming{Scope: "session", RefID: newTestSession(t, d, benches["own"]),
					ArmedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), ArmedBy: "cli"})
				require.NoError(t, err)
			}
			s := effective(t, d, benches["own"])
			assert.Equal(t, map[string]string{"review_design": c.design, "review_spec": c.spec, "review_plan": c.plan}, s.ReviewPreFill)
			assert.Equal(t, c.hint, s.ReviewPreFillHint)
		})
	}
}

func TestStoreWatchmanReviews(t *testing.T) {
	at := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		stored, given map[string]string
		want          map[string]string // the rows after; nil = as before
		err           error
		refused       bool // an error of neither kind
	}{
		"all given": {given: map[string]string{"review_design": "me", "review_spec": "me", "review_plan": "watchman"},
			want: map[string]string{"review_design": "me", "review_spec": "me", "review_plan": "watchman"}},
		"the missing ones": {stored: map[string]string{"review_design": "me"}, given: map[string]string{"review_design": "me", "review_spec": "watchman", "review_plan": "me"},
			want: map[string]string{"review_design": "me", "review_spec": "watchman", "review_plan": "me"}},
		"one lacks":       {given: map[string]string{"review_design": "me", "review_spec": "me"}, err: ErrReviewsUnset},
		"differs":         {stored: map[string]string{"review_plan": "me"}, given: map[string]string{"review_design": "me", "review_spec": "me", "review_plan": "watchman"}, err: ErrReviewsChanged},
		"unlisted is me":  {stored: map[string]string{"review_design": "bogus", "review_spec": "me", "review_plan": "me"}, given: map[string]string{"review_design": "me"}},
		"unlisted differ": {stored: map[string]string{"review_design": "bogus", "review_spec": "me", "review_plan": "me"}, given: map[string]string{"review_design": "watchman"}, err: ErrReviewsChanged},
		"another key": {stored: map[string]string{"review_design": "me", "review_spec": "me", "review_plan": "me"},
			given: map[string]string{"auto_merge": "all"}, refused: true},
		"another value": {given: map[string]string{"review_design": "me", "review_spec": "me", "review_plan": ""}, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			wb := newTestWorkbench(t, d)
			for key, value := range c.stored {
				putProjectSetting(t, d, wb, key, value, at)
			}
			// The transaction commits whatever was written: a refusal itself
			// writes nothing.
			tx, err := d.Begin()
			require.NoError(t, err)
			err = StoreWatchmanReviews(tx, wb, c.given, at.Add(time.Hour))
			require.NoError(t, tx.Commit())
			if c.refused {
				require.Error(t, err)
			} else {
				require.ErrorIs(t, err, c.err)
			}
			if c.want == nil {
				c.want = c.stored
			}
			rows, err := d.Query(`SELECT key, value, updated_at FROM watchman_project_settings WHERE workbench_id = ?`, wb)
			require.NoError(t, err)
			defer rows.Close()
			got := map[string]string{}
			for rows.Next() {
				var key, value, stamp string
				require.NoError(t, rows.Scan(&key, &value, &stamp))
				got[key] = value
				if _, before := c.stored[key]; before {
					assert.Equal(t, wmNanoTime(at), stamp, "a stored row is not written")
				}
			}
			require.NoError(t, rows.Err())
			assert.Len(t, got, len(c.want))
			for key, value := range c.want {
				assert.Equal(t, value, got[key], key)
			}
		})
	}
}

func TestMissingWatchmanReviews(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	missing := func() []string {
		t.Helper()
		keys, err := MissingWatchmanReviews(d, wb)
		require.NoError(t, err)
		return keys
	}
	assert.Equal(t, []string{"review_design", "review_spec", "review_plan"}, missing())
	putProjectSetting(t, d, wb, "review_spec", "me", time.Now())
	putProjectSetting(t, d, newTestWorkbench(t, d), "review_plan", "me", time.Now())
	assert.Equal(t, []string{"review_design", "review_plan"}, missing())
	putProjectSetting(t, d, wb, "review_design", "me", time.Now())
	putProjectSetting(t, d, wb, "review_plan", "watchman", time.Now())
	assert.Empty(t, missing())
}

// How many live sessions one goal may have: 3 without a row, the stored value
// after it, and the strictest (1) for a value nobody can store.
func TestWatchmanProjectSetting_ParallelSessions(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	read := func() int {
		t.Helper()
		n, err := d.WatchmanParallelSessions(context.Background(), d, wb)
		require.NoError(t, err)
		return n
	}
	assert.Equal(t, []string{"1", "2", "3", "4", "5", "6"}, WatchmanProjectSettingKeys["parallel_sessions"])
	assert.Equal(t, 3, read())
	assert.Equal(t, WatchmanSetting{Value: "3", Source: "default"}, effective(t, d, wb).Values["parallel_sessions"])
	for i, v := range []string{"1", "2", "3", "4", "5", "6"} {
		_, err := SetWatchmanProjectSetting(d, wb, "parallel_sessions", v, time.Now())
		require.NoError(t, err)
		assert.Equal(t, i+1, read())
	}
	for _, v := range []string{"0", "7", "x"} {
		_, err := SetWatchmanProjectSetting(d, wb, "parallel_sessions", v, time.Now())
		require.Error(t, err, v)
	}
	assert.Equal(t, 6, read(), "a refused value is not stored")
	putProjectSetting(t, d, wb, "parallel_sessions", "40", time.Now())
	assert.Equal(t, 1, read(), "a garbled value is the strictest")
	n, err := d.WatchmanParallelSessions(context.Background(), d, 0)
	require.NoError(t, err)
	assert.Equal(t, 3, n, "a target with no workbench has the default")
}
