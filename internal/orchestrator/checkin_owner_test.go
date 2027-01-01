package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	ownerUnreadText = "could not read what the owner wrote in this session; report it"
	ownerWroteText  = "the owner wrote in this session since this check-in began; leave it"
)

// sessionActs are the six acts of a check-in on a session, answer_ask by the
// session of its ask.
func (fx *checkinFx) sessionActs(t *testing.T, session int64) map[string]map[string]any {
	t.Helper()
	ask := newAsk(t, fx.d, fx.wb, session, "Which?", "pick")
	return map[string]map[string]any{
		"message_session":     {"session_id": session, "text": "run the billing tests"},
		"watchman_agent_line": {"session_id": session, "text": "run the billing tests"},
		"restart_session":     {"session_id": session},
		"stop_session":        {"session_id": session},
		"close_session":       {"session_id": session},
		"answer_ask":          {"ask_id": ask, "answer": map[string]any{"note": "yes"}},
	}
}

func rawArgs(t *testing.T, args map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	return raw
}

// TestCheckinOwner_RefusesTheActsOnASession: a session whose lines cannot be
// read, or in which the owner wrote since the check-in began, takes none of
// the six acts; another session takes them all, and so does a tool that acts
// on no session.
func TestCheckinOwner_RefusesTheActsOnASession(t *testing.T) {
	began := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name  string
		wrote bool
		err   error
		want  string
	}{
		{name: "unread", err: errors.New("no answer"), want: ownerUnreadText},
		{name: "unread, and a line seen", wrote: true, err: errors.New("gone"), want: ownerUnreadText},
		{name: "the owner wrote", wrote: true, want: ownerWroteText},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newCheckinFx(t)
			arm(t, fx.d, "session", fx.idle)
			fx.owner = CheckinOwner{Since: began, Wrote: func(_ context.Context, session int64, since time.Time) (bool, error) {
				assert.Equal(t, began, since)
				if session == fx.in {
					return c.wrote, c.err
				}
				return false, nil
			}}
			acts := fx.sessionActs(t, fx.in)
			require.Len(t, acts, 6)
			for tool, args := range acts {
				fx.refused(t, tool, args, c.want)
			}
			assert.Empty(t, fx.fake.stops)
			assert.Empty(t, fx.fake.startIns)
			assert.Empty(t, fx.fake.closes)
			assert.Zero(t, fx.fake.answers)
			assert.Zero(t, fx.count(`SELECT COUNT(*) FROM session_messages`))

			gate := fx.checkin().TurnGate
			for tool, args := range fx.sessionActs(t, fx.idle) {
				require.NoError(t, gate(tool, rawArgs(t, args)), "%s on another session", tool)
			}
			require.NoError(t, gate("watchman_channel_post", rawArgs(t, map[string]any{"channel": "main", "text": "x"})))
			rc, err := fx.propose(context.Background(), "message_session", map[string]any{"session_id": fx.idle, "text": "run the search tests"})
			appliedOn(t, rc, err, "another session")
		})
	}
}

// TestCheckinOwner_RefusalKeepsTheBudget: the check-in's last write is still
// there after refused ones; a write already made answers with its result, not
// with what the owner wrote since.
func TestCheckinOwner_RefusalKeepsTheBudget(t *testing.T) {
	fx := newCheckinFx(t)
	arm(t, fx.d, "session", fx.idle)
	for range CheckinBudget - 1 {
		newAction(t, fx.d, fx.conv, fx.wb, "update_target", checkinTurn, time.Now())
	}
	fx.owner.Wrote = func(_ context.Context, session int64, _ time.Time) (bool, error) { return session == fx.in, nil }
	for tool, args := range fx.sessionActs(t, fx.in) {
		fx.refused(t, tool, args, ownerWroteText)
	}
	exec(t, fx.d, `UPDATE agent_actions SET status = 'failed' WHERE id = (SELECT MAX(id) FROM agent_actions)`)
	rc, err := fx.propose(context.Background(), "message_session", map[string]any{"session_id": fx.idle, "text": "run the search tests"})
	appliedOn(t, rc, err, "the ninth")
	fx.owner.Wrote = func(context.Context, int64, time.Time) (bool, error) { return true, nil }
	_, err = fx.propose(context.Background(), "message_session", map[string]any{"session_id": fx.idle, "text": "again"})
	alreadyDone(t, err, "")
}

// TestCheckinOwner_NotKnownRefuses: a turn with no stored time, or a child with
// no reader, acts on no session, and an ask that cannot be read refuses. A call
// that names no session, or an ask without one, is the tool's to refuse.
func TestCheckinOwner_NotKnownRefuses(t *testing.T) {
	fx := newCheckinFx(t)
	acts := fx.sessionActs(t, fx.in)
	for name, owner := range map[string]CheckinOwner{
		"nothing": {}, "no time": {Wrote: ownerSilent.Wrote}, "no reader": {Since: ownerSilent.Since},
	} {
		fx.owner = owner
		for tool, args := range acts {
			fx.refused(t, tool, args, ownerUnreadText)
		}
		require.NoError(t, fx.checkin().TurnGate("watchman_channel_post", nil), name)
	}
	fx.owner = CheckinOwner{}
	gate := fx.checkin().TurnGate
	require.NoError(t, gate("stop_session", nil))
	require.NoError(t, gate("answer_ask", json.RawMessage(`{"ask_id":4711}`)))
	exec(t, fx.d, `UPDATE owner_asks SET session_id = NULL`)
	require.NoError(t, gate("answer_ask", rawArgs(t, acts["answer_ask"])))

	fx.owner = ownerSilent
	exec(t, fx.d, `ALTER TABLE owner_asks RENAME TO owner_asks_gone`)
	require.EqualError(t, fx.checkin().TurnGate("answer_ask", rawArgs(t, acts["answer_ask"])), ownerUnreadText)
}

// TestCheckinGrants_Roundtrip: the sessions whose lines the turn's prompt could
// not show are kept with the turn; anything else there is not read as none.
func TestCheckinGrants_Roundtrip(t *testing.T) {
	for _, ids := range [][]int64{nil, {7}, {7, 12}} {
		got, err := CheckinUnread(CheckinGrants(ids))
		require.NoError(t, err)
		assert.Equal(t, ids, got)
	}
	for _, bad := range []string{"typing", "none", "owner_lines_unread:", "owner_lines_unread:7,x"} {
		_, err := CheckinUnread(bad)
		require.Error(t, err, bad)
	}
}
