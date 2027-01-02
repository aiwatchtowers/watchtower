package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// clearedAt says the Inbox was cleared (the fresh start) at at.
func clearedAt(t *testing.T, d *DB, at time.Time) {
	t.Helper()
	_, err := d.Exec(`UPDATE inbox_setup SET fresh_start = 'done', fresh_start_at = ? WHERE id = 1`, at.Unix())
	require.NoError(t, err)
}

// outputTitles is the titles of automation a's outputs, in the order written.
func outputTitles(t *testing.T, d *DB, a int64) []string {
	t.Helper()
	rows, err := d.Query(`SELECT title FROM automation_outputs WHERE automation_id = ? ORDER BY id`, a)
	require.NoError(t, err)
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

// logLines is the text of run's log steps, in order.
func logLines(t *testing.T, d *DB, run int64) []string {
	t.Helper()
	rows, err := d.Query(`SELECT args_json FROM automation_run_steps WHERE run_id = ? AND kind = 'log' AND status = 'ok' ORDER BY seq`, run)
	require.NoError(t, err)
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

// A run that started before the second the Inbox was cleared adds no Inbox
// card, and its journal says so once; one that started in that second or
// later, or on an install that was never cleared, adds it. Everything else
// the old run commits stays.
func TestFreshStart_RunStartedBefore(t *testing.T) {
	const line = "The Inbox was cleared while this ran, so its card was not added"
	started := runTestNow // mustClaimAutomationRun's started_at
	for _, tc := range []struct {
		name    string
		cleared time.Time
		dropped bool
	}{
		{"never cleared", time.Time{}, false},
		{"started a second before the clearing", started.Add(time.Second), true},
		{"started in the second of the clearing", started, false},
		{"started after the clearing", started.Add(-time.Second), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := openTestDB(t)
			a, run := seedRunningAutomationRun(t, d)
			_, err := d.Exec(`INSERT INTO automation_outputs (automation_id, run_id, kind, title, body, output_key, content_hash)
				VALUES (?, ?, 'inbox', 'removed', '', 'gone', 'h')`, a, run)
			require.NoError(t, err)
			if !tc.cleared.IsZero() {
				clearedAt(t, d, tc.cleared)
			}
			commit := &RunCommit{
				StateJSON: json.RawMessage(`{"n":1}`),
				Outputs: []AutomationOutput{
					{Kind: "inbox", Title: "card", Body: "b"},
					{Kind: "report", Title: "report", Body: "b"},
					livingOut("today", "living", "h1"),
					{Kind: "briefing", Title: "brief", Body: "b"},
				},
				Removals: []string{"gone"},
			}
			mustFinishAutomationRun(t, d, run, RunFinish{Status: RunSucceeded, Now: started.Add(time.Minute)}, commit)

			assert.Len(t, commit.Outputs, 4, "the caller's commit is not changed: a refused finish is retried with it")
			assert.JSONEq(t, `{"n":1}`, readAutomationData(t, d, a).state)
			wantAutomationRun(t, d, run, RunSucceeded, "")
			if tc.dropped {
				assert.Equal(t, []string{"report", "brief"}, outputTitles(t, d, a))
				assert.Equal(t, []string{line}, logLines(t, d, run))
			} else {
				assert.Equal(t, []string{"card", "report", "living", "brief"}, outputTitles(t, d, a))
				assert.Empty(t, logLines(t, d, run))
			}
		})
	}
}

// The always-on host can have the clearing's rows before its setup row: the
// moment is then the marker's, for a run's card too. The setup row goes first.
func TestFreshStartMoment(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	moment := func() int64 {
		at, err := FreshStartMoment(ctx, d)
		require.NoError(t, err)
		return at
	}
	assert.Zero(t, moment(), "never cleared")

	at := runTestNow.Add(time.Second)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return MarkFreshStartTx(ctx, tx, at) }))
	assert.Equal(t, at.Unix(), moment(), "only the marker")
	a, run := seedRunningAutomationRun(t, d)
	mustFinishAutomationRun(t, d, run, RunFinish{Status: RunSucceeded, Now: at},
		&RunCommit{Outputs: []AutomationOutput{{Kind: "inbox", Title: "card"}, {Kind: "report", Title: "report"}}})
	assert.Equal(t, []string{"report"}, outputTitles(t, d, a))

	clearedAt(t, d, at.Add(time.Hour))
	assert.Equal(t, at.Add(time.Hour).Unix(), moment(), "the setup row")
	_, err := d.Exec(`DELETE FROM inbox_setup`)
	require.NoError(t, err)
	assert.Equal(t, at.Unix(), moment(), "no setup row")
	_, err = d.Exec(`ALTER TABLE inbox_fresh_seen RENAME TO hidden_table`)
	require.NoError(t, err)
	_, err = FreshStartMoment(ctx, d)
	require.Error(t, err, "in doubt it is no zero")
}

// The marker and the briefs' dates belong to no account: no removal of a
// Google account takes them.
func TestFreshStart_MarkerOutlivesTheAccounts(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	var ids [2]int64
	for i := range ids {
		var err error
		ids[i], err = d.CreateGoogleAccount(GoogleAccount{Email: fmt.Sprintf("g%d@example.com", i)})
		require.NoError(t, err)
		_, err = d.Exec(`INSERT INTO inbox_fresh_seen (source, account_id, kind, ref) VALUES ('google', ?, 'mail', 'm1')`, ids[i])
		require.NoError(t, err)
	}
	_, err := d.Exec(`INSERT INTO briefings (user_id, date) VALUES ('u', '2026-12-31')`)
	require.NoError(t, err)
	require.NoError(t, d.WithTx(func(tx *sql.Tx) error {
		if err := MarkFreshStartTx(ctx, tx, runTestNow); err != nil {
			return err
		}
		return RememberBriefsTx(ctx, tx, "google", "brief", "2026-12-30", "2027-01-01")
	}))

	drainPurge(t, d, "google", ids[0], 1)
	require.NoError(t, d.DeleteGoogleAccount(ids[1]))
	assert.Equal(t, []string{"google/0/brief/2026-12-31", "google/0/cleared/inbox"}, freshSeenRows(t, d))
}

// An old run with no card to lose gets no journal line: one that commits
// nothing, one that fails, and one that writes only a report.
func TestFreshStart_RunStartedBeforeWithNoCard(t *testing.T) {
	for name, tc := range map[string]struct {
		f    RunFinish
		c    *RunCommit
		want []string
	}{
		"no commit":     {RunFinish{Status: RunSucceeded}, nil, []string{}},
		"failed":        {RunFinish{Status: RunFailed, ErrorKind: ErrKindBackend}, nil, []string{}},
		"only a report": {RunFinish{Status: RunSucceeded}, &RunCommit{Outputs: []AutomationOutput{{Kind: "report", Title: "report"}}}, []string{"report"}},
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			a, run := seedRunningAutomationRun(t, d)
			clearedAt(t, d, runTestNow.Add(time.Hour))
			mustFinishAutomationRun(t, d, run, tc.f, tc.c)
			assert.Equal(t, tc.want, outputTitles(t, d, a))
			assert.Empty(t, logLines(t, d, run))
		})
	}
}

// The cards Watchtower itself writes about a run stay, whenever the run
// started (C141): a finish's own card, and the unknown outcome of an effect.
func TestFreshStart_RunStartedBeforeKeepsSystemCards(t *testing.T) {
	d := openTestDB(t)
	a, run := seedRunningAutomationRun(t, d)
	clearedAt(t, d, runTestNow.Add(time.Hour))
	system := func(key, title string) AutomationOutput {
		return AutomationOutput{Kind: "inbox", OutputKey: SystemOutputKeyPrefix + key, Title: title, Body: "b", ContentHash: "h"}
	}
	action := insertStrandedAction(t, d, run, "execute")
	unavailable := system("connection_unavailable:x", "unavailable")
	mustFinishAutomationRun(t, d, run, RunFinish{Status: RunFailed, ErrorKind: ErrKindBackend, Card: &unavailable}, nil)

	stranded, err := d.ListStrandedAutomationEffects(nil)
	require.NoError(t, err)
	require.Len(t, stranded, 1)
	ok, err := d.SettleStrandedEffectUnknown(runTestNow, stranded[0], "stopped",
		system("outcome_unknown:"+strconv.FormatInt(action, 10), "unknown"), nil)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, []string{"unavailable", "unknown"}, outputTitles(t, d, a))
	assert.Empty(t, logLines(t, d, run))
}
