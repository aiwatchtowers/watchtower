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
	require.NoError(t, d.CloseTerminalDialogs(row, at.Add(6*time.Second)))
	assert.False(t, set("approval", at, false, AgentOrder{Dialog: id}), "the turn is over")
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
	require.NoError(t, d.CloseTerminalDialogs(row, at.Add(time.Second)))
	assert.Equal(t, PermissionAnsweredOnMac, requestStatus(t, d, first))
	assert.Equal(t, PermissionPending, requestStatus(t, d, second))
	open, err := d.HasTerminalDialog(row)
	require.NoError(t, err)
	assert.True(t, open)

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
