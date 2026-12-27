package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dialogAt is call id's dialog of the fixture's session.
func dialogAt(row, pid int64, id string, at time.Time) TerminalDialog {
	return TerminalDialog{SessionRowID: row, WorkbenchID: pid, SessionID: agentStateUUID, CallID: id,
		ToolName: "mcp__computer-use__request_access", Summary: `{"apps":["Notes"]}`, At: at}
}

func requestStatus(t *testing.T, d *DB, id int64) string {
	t.Helper()
	r, err := d.GetPermissionRequest(id)
	require.NoError(t, err)
	return r.Status
}

func TestTerminalDialog_OpensOncePerCall(t *testing.T) {
	d, pid, row := openPermissionFixture(t)
	at := time.Now().UTC().Truncate(time.Millisecond)
	id, err := d.OpenTerminalDialog(dialogAt(row, pid, "toolu_D", at))
	require.NoError(t, err)
	got, err := d.GetPermissionRequest(id)
	require.NoError(t, err)
	assert.Equal(t, "toolu_D", got.TerminalCallID)
	assert.Equal(t, PermissionPending, got.Status)
	assert.True(t, got.CreatedAt.Equal(at))
	again, err := d.OpenTerminalDialog(dialogAt(row, pid, "toolu_D", at.Add(time.Second)))
	require.NoError(t, err)
	assert.Zero(t, again)

	require.NoError(t, d.EndTerminalDialog(dialogAt(row, pid, "toolu_D", at.Add(2*time.Second))))
	assert.Equal(t, PermissionAnsweredOnMac, requestStatus(t, d, id))
	again, err = d.OpenTerminalDialog(dialogAt(row, pid, "toolu_D", at.Add(3*time.Second)))
	require.NoError(t, err)
	assert.Zero(t, again, "a closed call never reopens")
}

func TestTerminalDialog_ForeignConversationOrDeletedRow(t *testing.T) {
	d, pid, row := openPermissionFixture(t)
	foreign := dialogAt(row, pid, "toolu_D", time.Now())
	foreign.SessionID = "99999999-0000-4000-8000-000000000001"
	for _, dlg := range []TerminalDialog{foreign, dialogAt(row+100, pid, "toolu_D", time.Now())} {
		id, err := d.OpenTerminalDialog(dlg)
		require.NoError(t, err)
		assert.Zero(t, id)
		require.NoError(t, d.EndTerminalDialog(dlg))
	}
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM permission_requests`).Scan(&n))
	assert.Zero(t, n)
}

// The delayed approval lands over a later `working` only while its own request
// is pending; without the request's id the same write loses to the time order.
func TestTerminalDialog_ApprovalNeedsItsPendingRequest(t *testing.T) {
	d, pid, row := openPermissionFixture(t)
	at := time.Now().UTC().Truncate(time.Millisecond)
	set := func(state string, at time.Time, prompt bool, o AgentOrder) bool {
		t.Helper()
		ok, err := d.SetTerminalAgentState(row, pid, agentStateUUID, state, at, "", nil, prompt, o)
		require.NoError(t, err)
		return ok
	}
	id, err := d.OpenTerminalDialog(dialogAt(row, pid, "toolu_D", at))
	require.NoError(t, err)
	require.True(t, set("working", at.Add(time.Second), false, AgentOrder{ToolRun: true}))
	assert.False(t, set("approval", at, false, AgentOrder{}))
	assert.True(t, set("approval", at, false, AgentOrder{Dialog: id}))
	assert.False(t, set("working", at.Add(5*time.Second), false, AgentOrder{ToolRun: true}), "a tool result behind the dialog")
	require.True(t, set("waiting", at.Add(6*time.Second), false, AgentOrder{Stop: true}))
	require.NoError(t, closeReadDialogs(d, row, at.Add(6*time.Second)))
	assert.False(t, set("approval", at, false, AgentOrder{Dialog: id}), "the turn is over")
}

// closeReadDialogs is a turn's end: it closes what it reads open.
func closeReadDialogs(d *DB, row int64, at time.Time) error {
	open, err := d.OpenTerminalDialogs(row)
	if err != nil {
		return err
	}
	return d.CloseTerminalDialogs(row, open, at)
}

// The turn's end closes what was open at its time, never a later dialog, and
// a start whose turn already ended opens none.
func TestTerminalDialog_CloseIsBoundedByTime(t *testing.T) {
	d, pid, row := openPermissionFixture(t)
	at := time.Now().UTC().Truncate(time.Millisecond)
	first, err := d.OpenTerminalDialog(dialogAt(row, pid, "toolu_1", at))
	require.NoError(t, err)
	second, err := d.OpenTerminalDialog(dialogAt(row, pid, "toolu_2", at.Add(2*time.Second)))
	require.NoError(t, err)
	require.NoError(t, closeReadDialogs(d, row, at.Add(time.Second)))
	assert.Equal(t, PermissionAnsweredOnMac, requestStatus(t, d, first))
	assert.Equal(t, PermissionPending, requestStatus(t, d, second))
	open, err := d.OpenTerminalDialogs(row)
	require.NoError(t, err)
	require.Len(t, open, 1)
	assert.Equal(t, second, open[0].ID)
	assert.True(t, open[0].At.Equal(at.Add(2*time.Second)))

	_, err = d.SetTerminalAgentState(row, pid, agentStateUUID, "waiting", at.Add(9*time.Second), "", nil, false, AgentOrder{})
	require.NoError(t, err)
	late, err := d.OpenTerminalDialog(dialogAt(row, pid, "toolu_3", at.Add(8*time.Second)))
	require.NoError(t, err)
	assert.Zero(t, late)
}

// A newer ordinary prompt supersedes ordinary ones only.
func TestTerminalDialog_NotSupersededByAnOrdinaryPrompt(t *testing.T) {
	d, pid, row := openPermissionFixture(t)
	at := time.Now().UTC().Truncate(time.Millisecond)
	dialog, err := d.OpenTerminalDialog(dialogAt(row, pid, "toolu_D", at))
	require.NoError(t, err)
	older, err := d.OpenPermissionRequest(row, pid, agentStateUUID, "Bash", "a", false, at.Add(time.Second), AgentOrder{})
	require.NoError(t, err)
	newer, err := d.OpenPermissionRequest(row, pid, agentStateUUID, "Bash", "b", false, at.Add(2*time.Second), AgentOrder{})
	require.NoError(t, err)
	assert.Equal(t, PermissionPending, requestStatus(t, d, dialog))
	assert.Equal(t, PermissionAnsweredOnMac, requestStatus(t, d, older))
	assert.Equal(t, PermissionPending, requestStatus(t, d, newer))
}

// The missed-wait-point scan gives Watchman no terminal dialog.
func TestTerminalDialog_WatchmanScanSkipsIt(t *testing.T) {
	d, pid, row := openPermissionFixture(t)
	id, err := d.OpenTerminalDialog(dialogAt(row, pid, "toolu_D", time.Now()))
	require.NoError(t, err)
	require.NotZero(t, id)
	items, err := d.watchmanMissedWaitPoints(row)
	require.NoError(t, err)
	assert.Empty(t, items)
	_, err = d.OpenPermissionRequest(row, pid, agentStateUUID, "Bash", "a", false, time.Now(), AgentOrder{})
	require.NoError(t, err)
	items, err = d.watchmanMissedWaitPoints(row)
	require.NoError(t, err)
	assert.Len(t, items, 1)
}

// A guard pass (#3700 beside #3672's guard) answers the session's ordinary
// prompt only: a dialog that is open stays pending, still shown as the
// approval, and only the older ordinary prompt gives way.
func TestTerminalDialog_GuardPassLeavesIt(t *testing.T) {
	for _, by := range []string{GuardByOwner, GuardByWatchman} {
		t.Run(by, func(t *testing.T) {
			d, pid, row := openPermissionFixture(t)
			now := time.Now().UTC().Truncate(time.Second)
			require.NoError(t, d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: row, ArmedAt: now, ArmedBy: "cli"}))
			dialog, err := d.OpenTerminalDialog(dialogAt(row, pid, "toolu_D", now))
			require.NoError(t, err)
			older, err := d.OpenPermissionRequest(row, pid, agentStateUUID, "Bash", "a", false, now.Add(time.Second), AgentOrder{})
			require.NoError(t, err)
			_, err = d.Exec(`INSERT INTO watchman_items (workbench_id, session_id, kind, ref_kind, ref_id, state, question, created_at,
				guard_key, pass_by, pass_used_at) VALUES (?, ?, 'guard', 'guard', 1, 'done', 'q', ?, 'k', ?, ?)`, pid, row, wmTime(now), by, wmTime(now))
			require.NoError(t, err)

			at := now.Add(5 * time.Second)
			req := PermissionRequest{TerminalSessionID: row, WorkbenchID: pid, ToolName: "Bash", Summary: "b"}
			var taken bool
			if by == GuardByOwner {
				taken, err = d.AnswerPromptByOwnersPass(req, []string{"k"}, at)
			} else {
				taken, err = d.AnswerPromptByWatchmansPass(req, "k", nil, at)
			}
			require.NoError(t, err)
			require.True(t, taken)
			assert.Equal(t, PermissionPending, requestStatus(t, d, dialog))
			assert.Equal(t, PermissionAnsweredOnMac, requestStatus(t, d, older))
			ts, err := d.GetTerminalSession(row)
			require.NoError(t, err)
			assert.Equal(t, "approval", ts.AgentState.String)
			assert.True(t, ts.AgentStateAt.Equal(at), "clients read the card again")
		})
	}
}

// The close takes only the dialogs it is given: the ones a Stop keeps stay, and
// so does one opened between the read and the close, though it is as old.
func TestTerminalDialog_CloseTakesOnlyWhatWasRead(t *testing.T) {
	d, pid, row := openPermissionFixture(t)
	at := time.Now().UTC().Truncate(time.Millisecond)
	ids := map[string]int64{}
	start := func(agent string) {
		dlg := dialogAt(row, pid, "toolu_"+agent, at)
		dlg.AgentID = agent
		id, err := d.OpenTerminalDialog(dlg)
		require.NoError(t, err)
		ids[agent] = id
	}
	for _, agent := range []string{"", "a", "b"} {
		start(agent)
	}
	read, err := d.OpenTerminalDialogs(row)
	require.NoError(t, err)
	require.Len(t, read, 3)
	start("late")
	require.NoError(t, d.CloseTerminalDialogs(row, []OpenDialog{read[0], read[2]}, at))
	open, err := d.OpenTerminalDialogs(row)
	require.NoError(t, err)
	assert.Equal(t, []OpenDialog{{ID: ids["a"], AgentID: "a", At: at}, {ID: ids["late"], AgentID: "late", At: at}}, open)

	require.NoError(t, d.EndTerminalDialog(dialogAt(row, pid, "toolu_a", at)))
	require.NoError(t, d.CloseTerminalDialogs(row, open, at.Add(time.Second)))
	var decided string
	require.NoError(t, d.QueryRow(`SELECT decided_at FROM permission_requests WHERE id = ?`, ids["a"]).Scan(&decided))
	assert.Equal(t, AgentStateStamp(at), decided, "a row that ended since the read is not written again")
	open, err = d.OpenTerminalDialogs(row)
	require.NoError(t, err)
	assert.Empty(t, open)
}
