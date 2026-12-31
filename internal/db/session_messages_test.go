package db

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestMessage(t *testing.T, d *DB, wb, from, to int64) int64 {
	t.Helper()
	id, err := d.InsertSessionMessage(context.Background(), SessionMessage{WorkbenchID: wb,
		FromSessionID: nullID(from), ToSessionID: nullID(to), Kind: "message", Text: "hello"})
	require.NoError(t, err)
	return id
}

func messageState(t *testing.T, d *DB, id int64) (state, reason string) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT state, reason FROM session_messages WHERE id = ?`, id).Scan(&state, &reason))
	return state, reason
}

func TestInsertSessionMessage_Queued(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a, b := newTestSession(t, d, wb), newTestSession(t, d, wb)
	id := newTestMessage(t, d, wb, a, b)

	queued, err := d.QueuedSessionMessages(ctx)
	require.NoError(t, err)
	require.Len(t, queued, 1)
	m := queued[0]
	assert.Equal(t, id, m.ID)
	assert.Equal(t, wb, m.WorkbenchID)
	assert.Equal(t, nullID(a), m.FromSessionID)
	assert.Equal(t, nullID(b), m.ToSessionID)
	assert.Equal(t, "message", m.Kind)
	assert.Equal(t, "hello", m.Text)
	assert.Equal(t, "queued", m.State)
	assert.NotEmpty(t, m.CreatedAt)
	assert.False(t, m.DeliveredAt.Valid)

	_, err = d.InsertSessionMessage(ctx, SessionMessage{WorkbenchID: wb, Kind: "shout", Text: "x"})
	assert.Error(t, err, "an unknown kind is refused")

	none, err := openTestDB(t).QueuedSessionMessages(ctx)
	require.NoError(t, err)
	assert.NotNil(t, none)
}

func TestClaimSessionMessage_OnlyOnce(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	id := newTestMessage(t, d, wb, newTestSession(t, d, wb), newTestSession(t, d, wb))

	first, err := d.ClaimSessionMessage(ctx, id)
	require.NoError(t, err)
	second, err := d.ClaimSessionMessage(ctx, id)
	require.NoError(t, err)
	assert.True(t, first)
	assert.False(t, second)
	state, _ := messageState(t, d, id)
	assert.Equal(t, "delivering", state)
}

func TestSettleAndRequeueSessionMessage(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a, b := newTestSession(t, d, wb), newTestSession(t, d, wb)
	at := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)

	held := newTestMessage(t, d, wb, a, b)
	_, err := d.ClaimSessionMessage(ctx, held)
	require.NoError(t, err)
	require.NoError(t, d.RequeueSessionMessage(ctx, held, ""))
	state, _ := messageState(t, d, held)
	assert.Equal(t, "queued", state, "a held delivery goes back to the queue")
	assert.ErrorIs(t, d.RequeueSessionMessage(ctx, held, ""), ErrSessionMessageNotPending, "only a delivering row requeues")

	typed := newTestMessage(t, d, wb, a, b)
	_, err = d.ClaimSessionMessage(ctx, typed)
	require.NoError(t, err)
	require.NoError(t, d.SettleSessionMessage(ctx, typed, "delivered", "typed_not_submitted", at))
	var deliveredAt string
	require.NoError(t, d.QueryRow(`SELECT delivered_at FROM session_messages WHERE id = ?`, typed).Scan(&deliveredAt))
	assert.Equal(t, "2026-11-18T12:00:00.000Z", deliveredAt, "millisecond precision")
	assert.ErrorIs(t, d.SettleSessionMessage(ctx, typed, "failed", "x", at), ErrSessionMessageNotPending,
		"a settled row stays settled")

	// A held line fails from the queue after 24 h.
	require.NoError(t, d.SettleSessionMessage(ctx, held, "failed", "not_running", at))
	state, reason := messageState(t, d, held)
	assert.Equal(t, "failed", state)
	assert.Equal(t, "not_running", reason)
	assert.Error(t, d.SettleSessionMessage(ctx, newTestMessage(t, d, wb, a, b), "queued", "", at),
		"settle only to delivered or failed")
}

func TestFailQueuedSessionMessage_NeverAClaimedRow(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a, b := newTestSession(t, d, wb), newTestSession(t, d, wb)
	queued, claimed := newTestMessage(t, d, wb, a, b), newTestMessage(t, d, wb, a, b)
	_, err := d.ClaimSessionMessage(ctx, claimed)
	require.NoError(t, err)

	require.NoError(t, d.FailQueuedSessionMessage(ctx, queued, "not_running"))
	state, reason := messageState(t, d, queued)
	assert.Equal(t, []string{"failed", "not_running"}, []string{state, reason})
	assert.ErrorIs(t, d.FailQueuedSessionMessage(ctx, claimed, "not_running"), ErrSessionMessageNotPending)
	state, _ = messageState(t, d, claimed)
	assert.Equal(t, "delivering", state)
}

func TestFailInFlightSessionMessages(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a, b := newTestSession(t, d, wb), newTestSession(t, d, wb)
	inFlight := newTestMessage(t, d, wb, a, b)
	queued := newTestMessage(t, d, wb, a, b)
	_, err := d.ClaimSessionMessage(ctx, inFlight)
	require.NoError(t, err)

	failed, err := d.FailInFlightSessionMessages(ctx, "unknown_after_restart", nil)
	require.NoError(t, err)
	require.Len(t, failed, 1)
	assert.Equal(t, inFlight, failed[0].ID)
	assert.Equal(t, "failed", failed[0].State)
	assert.Equal(t, nullID(a), failed[0].FromSessionID)
	state, reason := messageState(t, d, inFlight)
	assert.Equal(t, "failed", state)
	assert.Equal(t, "unknown_after_restart", reason)
	state, _ = messageState(t, d, queued)
	assert.Equal(t, "queued", state)
}

func TestUnclearedPromptMessages_AndClearPromptFlag(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a, b := newTestSession(t, d, wb), newTestSession(t, d, wb)
	at := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	typed := newTestMessage(t, d, wb, a, b)
	submitted := newTestMessage(t, d, wb, a, b)
	for id, reason := range map[int64]string{typed: "typed_not_submitted", submitted: ""} {
		_, err := d.ClaimSessionMessage(ctx, id)
		require.NoError(t, err)
		require.NoError(t, d.SettleSessionMessage(ctx, id, "delivered", reason, at))
	}

	waiting, err := d.UnclearedPromptMessages(ctx)
	require.NoError(t, err)
	require.Len(t, waiting, 1)
	assert.Equal(t, typed, waiting[0].ID)

	require.NoError(t, d.ClearPromptFlag(ctx, typed, at))
	require.NoError(t, d.ClearPromptFlag(ctx, typed, at.Add(time.Hour)))
	var cleared string
	require.NoError(t, d.QueryRow(`SELECT prompt_cleared_at FROM session_messages WHERE id = ?`, typed).Scan(&cleared))
	assert.Equal(t, "2026-11-18T12:00:00Z", cleared, "the first clear is kept")
	waiting, err = d.UnclearedPromptMessages(ctx)
	require.NoError(t, err)
	assert.Empty(t, waiting)
}

func TestSessionMessages_FollowTheirSessionsAndBench(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a, b := newTestSession(t, d, wb), newTestSession(t, d, wb)
	id := newTestMessage(t, d, wb, a, b)
	_, err := d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, a)
	require.NoError(t, err)
	var from any
	require.NoError(t, d.QueryRow(`SELECT from_session_id FROM session_messages WHERE id = ?`, id).Scan(&from))
	assert.Nil(t, from, "a gone sender clears the link, the row stays")
	require.NoError(t, d.DeleteWorkbench(wb))
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM session_messages`).Scan(&n))
	assert.Zero(t, n)
}

func TestSessionMessage_NoticeRoundTrips(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a, b := newTestSession(t, d, wb), newTestSession(t, d, wb)

	_, err := d.InsertSessionMessage(ctx, SessionMessage{WorkbenchID: wb, FromSessionID: nullID(a), ToSessionID: nullID(b),
		Kind: "failure", Text: "not delivered", Notice: true})
	require.NoError(t, err)
	plain := newTestMessage(t, d, wb, a, b)

	queued, err := d.QueuedSessionMessages(ctx)
	require.NoError(t, err)
	require.Len(t, queued, 2)
	assert.True(t, queued[0].Notice)
	assert.Equal(t, plain, queued[1].ID)
	assert.False(t, queued[1].Notice)
}

// A session deleted while its line was out never blocks the row's failure
// (#3436): a notice to a deleted session is dropped, one from a deleted
// session loses its sender; in-flight rows at a restart likewise.
func TestFailSessionMessage_SessionDeletedMidDelivery(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	notice := func(from, to int64) *SessionMessage {
		return &SessionMessage{WorkbenchID: wb, FromSessionID: nullID(from), ToSessionID: nullID(to),
			Kind: "failure", Text: "notice", Notice: true}
	}
	noticesTo := func(id int64) int {
		var n int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM session_messages WHERE notice = 1 AND to_session_id = ?`, id).Scan(&n))
		return n
	}

	// The sender is deleted mid-Deliver: its notice has nobody to go to.
	a, b := newTestSession(t, d, wb), newTestSession(t, d, wb)
	id := newTestMessage(t, d, wb, a, b)
	_, err := d.ClaimSessionMessage(ctx, id)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, a)
	require.NoError(t, err)
	require.NoError(t, d.FailSessionMessage(ctx, id, "delivery_unknown", notice(b, a)))
	state, reason := messageState(t, d, id)
	assert.Equal(t, []string{"failed", "delivery_unknown"}, []string{state, reason})
	assert.Zero(t, noticesTo(a))

	// The receiver is deleted: the sender is still told, from nobody.
	c, e := newTestSession(t, d, wb), newTestSession(t, d, wb)
	id = newTestMessage(t, d, wb, c, e)
	_, err = d.ClaimSessionMessage(ctx, id)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, e)
	require.NoError(t, err)
	require.NoError(t, d.FailSessionMessage(ctx, id, "delivery_unknown", notice(e, c)))
	state, _ = messageState(t, d, id)
	assert.Equal(t, "failed", state)
	assert.Equal(t, 1, noticesTo(c))

	// A restart's sweep, its sender gone.
	f, g := newTestSession(t, d, wb), newTestSession(t, d, wb)
	id = newTestMessage(t, d, wb, f, g)
	_, err = d.ClaimSessionMessage(ctx, id)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, f)
	require.NoError(t, err)
	failed, err := d.FailInFlightSessionMessages(ctx, "unknown_after_restart", func(SessionMessage) *SessionMessage { return notice(g, f) })
	require.NoError(t, err)
	require.Len(t, failed, 1)
	state, _ = messageState(t, d, id)
	assert.Equal(t, "failed", state)
}

// A notice about its From session (a parent's notice about its child) is
// dropped once that child's row is gone: the parent could not look it up.
// The row still fails; a child still in its delete's Undo window exists, so
// its parent is told.
func TestFailSessionMessage_NoticeAboutAGoneChildIsDropped(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	parentNotice := func(child, parent int64) *SessionMessage {
		return &SessionMessage{WorkbenchID: wb, FromSessionID: nullID(child), ToSessionID: nullID(parent),
			Kind: "failure", Text: "about the child", Notice: true, AboutFrom: true}
	}
	notices := func(parent int64) int {
		var n int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM session_messages WHERE notice = 1 AND to_session_id = ?`, parent).Scan(&n))
		return n
	}

	marked := `UPDATE terminal_sessions SET delete_requested_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`
	for _, c := range []struct {
		name   string
		mutate string // run on the child while its line is out; "" leaves it
		told   int
	}{
		{"deleted", `DELETE FROM terminal_sessions WHERE id = ?`, 0},
		// list_sessions hides a row in its Undo window (PROJ-17), so a notice
		// about it would send the parent to a session it cannot find.
		{"marked for deletion", marked, 0},
		{"unmarked", "", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			parent, child := newTestSession(t, d, wb), newTestSession(t, d, wb)
			id := newTestMessage(t, d, wb, child, parent)
			_, err := d.ClaimSessionMessage(ctx, id)
			require.NoError(t, err)
			if c.mutate != "" {
				_, err = d.Exec(c.mutate, child)
				require.NoError(t, err)
			}
			require.NoError(t, d.FailSessionMessage(ctx, id, "delivery_unknown", parentNotice(child, parent)))
			state, _ := messageState(t, d, id)
			assert.Equal(t, "failed", state)
			assert.Equal(t, c.told, notices(parent))
		})
	}
}
