package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ownerlines"
	"watchtower/internal/watchmangoal"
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

// TestCheckinOwner_ClosesAFinishedSessionWithALostTranscript: a transcript that
// is gone does not hold the close of a finished session, judged by the lines
// that are left. It holds every other act, the close of a session that has not
// finished, and a read that failed holds them all.
func TestCheckinOwner_ClosesAFinishedSessionWithALostTranscript(t *testing.T) {
	gone := fmt.Errorf("session 7: %w", ownerlines.ErrGone)
	for _, c := range []struct {
		name     string
		finished bool
		wrote    bool
		err      error
		want     string // "" = the close passes
	}{
		{name: "finished", finished: true, err: gone},
		{name: "finished, a line is left", finished: true, wrote: true, err: gone, want: ownerWroteText},
		{name: "finished, not read", finished: true, err: ownerlines.ErrUnread, want: ownerUnreadText},
		{name: "not finished", err: gone, want: ownerUnreadText},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newCheckinFx(t)
			if c.finished {
				fx.finished(fx.in)
			}
			fx.owner.Wrote = func(context.Context, int64, time.Time) (bool, error) { return c.wrote, c.err }
			gate := fx.checkin().TurnGate
			for tool, args := range fx.sessionActs(t, fx.in) {
				err := gate(tool, rawArgs(t, args))
				switch {
				case tool != "close_session":
					require.EqualError(t, err, ownerUnreadText, tool)
				case c.want == "":
					require.NoError(t, err)
				default:
					require.EqualError(t, err, c.want)
				}
			}
		})
	}
	fx := newCheckinFx(t)
	fx.finished(fx.in)
	fx.owner.Wrote = func(context.Context, int64, time.Time) (bool, error) { return false, gone }
	exec(t, fx.d, `ALTER TABLE terminal_sessions RENAME COLUMN finished_at TO finished_gone`)
	require.EqualError(t, fx.checkin().SessionGate(context.Background(), "close_session", fx.in), ownerUnreadText,
		"whether it finished is not known")
}

// TestCheckinOwner_CloseAsksAgain: a line that came between the gate and the
// stop, which the close's own save may be the first to read, keeps the session;
// so does one before the stop, with its agent left running.
func TestCheckinOwner_CloseAsksAgain(t *testing.T) {
	for _, late := range []bool{false, true} {
		fx := newCheckinFx(t)
		fx.fake.stopExits = true
		asked := 0
		fx.owner.Wrote = func(context.Context, int64, time.Time) (bool, error) {
			asked++
			if late {
				return len(fx.fake.stops) > 0, nil
			}
			return asked > 1, nil
		}
		rc, err := fx.propose(context.Background(), "close_session", map[string]any{"session_id": fx.in})
		require.NoError(t, err)
		if late {
			assert.Contains(t, resultOf(t, rc).Line, fmt.Sprintf("#%d was stopped but not cleaned up: %s", fx.in, ownerWroteText))
			assert.Len(t, fx.fake.stops, 1)
		} else {
			assert.Equal(t, "failed", rc.Status)
			assert.Contains(t, rc.Error, fmt.Sprintf("#%d was not stopped: %s", fx.in, ownerWroteText))
			assert.Empty(t, fx.fake.stops)
		}
		assert.Empty(t, fx.fake.closes)
		fx.untouched(fx.in)
	}
}

// TestCheckinOwner_StopAndRestartAskAgain: a line that came after the gate,
// during the tool's own checks, leaves the agent running and starts no other.
func TestCheckinOwner_StopAndRestartAskAgain(t *testing.T) {
	for _, c := range []struct {
		name, tool string
		down       bool // the session's agent does not run
	}{
		{name: "stop", tool: "stop_session"},
		{name: "restart", tool: "restart_session"},
		{name: "restart of one that does not run", tool: "restart_session", down: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newCheckinFx(t)
			fx.fake.stopExits = true
			if c.down {
				delete(fx.fake.runs, fx.in)
				delete(fx.fake.runs, fx.idle) // in the same folder
			}
			asked := 0
			fx.owner.Wrote = func(_ context.Context, session int64, _ time.Time) (bool, error) {
				assert.Equal(t, fx.in, session)
				asked++
				return asked > 1, nil
			}
			rc, err := fx.propose(context.Background(), c.tool, map[string]any{"session_id": fx.in})
			require.NoError(t, err)
			assert.Equal(t, "failed", rc.Status)
			assert.Contains(t, rc.Error, ownerWroteText)
			assert.Empty(t, fx.fake.stops)
			assert.Empty(t, fx.fake.startIns)
			fx.untouched(fx.in)
		})
	}
}

// TestCheckinOwner_KnowsTheSessionOfEveryAct: an act that takes a session or an
// ask and is not in actedSession would pass the gate unasked.
func TestCheckinOwner_KnowsTheSessionOfEveryAct(t *testing.T) {
	fx := newCheckinFx(t)
	fx.boardTools(t)
	args := rawArgs(t, map[string]any{"session_id": fx.in, "ask_id": newAsk(t, fx.d, fx.wb, fx.in, "Which?", "pick")})
	onSession := 0
	for _, name := range CheckinActs {
		tool, ok := fx.reg.Get(name)
		require.True(t, ok, "%s is not registered here", name)
		if tool.InputSchema.Properties["session_id"] == nil && tool.InputSchema.Properties["ask_id"] == nil {
			continue
		}
		onSession++
		session, err := actedSession(context.Background(), fx.d, name, args)
		require.NoError(t, err)
		assert.Equal(t, fx.in, session, "%s: name it in actedSession", name)
	}
	assert.Equal(t, 6, onSession)
}

// TestCheckinGrants_Roundtrip: the sessions of the turn's prompt are kept with
// the turn, each with its number of lines or the mark that they were not read;
// anything else there is not read as none shown.
func TestCheckinGrants_Roundtrip(t *testing.T) {
	assert.Equal(t, "owner_lines:7=3,12=0,15=unread", CheckinGrants(map[int64]int{15: watchmangoal.LinesUnread, 12: 0, 7: 3}))
	for _, shown := range []map[int64]int{nil, {7: 0}, {7: 3, 12: 0}, {7: watchmangoal.LinesUnread, 12: 2}} {
		got, err := CheckinShown(CheckinGrants(shown))
		require.NoError(t, err)
		assert.Equal(t, shown, got)
	}
	for _, bad := range []string{"typing", "none", "owner_lines:", "owner_lines:7", "owner_lines:7=x", "owner_lines:x=1", "owner_lines:7=-1", "owner_lines:7=1,", "owner_lines:7=unread,7=3", "owner_lines:7=3,7=3"} {
		_, err := CheckinShown(bad)
		require.Error(t, err, bad)
	}
}
