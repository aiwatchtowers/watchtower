package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/watchmangoal"
)

// goalChatFx is toolFx with a goal chat on a target, one armed session in
// its tree, and the chat's own tools over GoalChatDeps.
type goalChatFx struct {
	*toolFx
	reg             *tools.Registry
	conv            int64
	target, session int64
}

func newGoalChatFx(t *testing.T) *goalChatFx {
	t.Helper()
	fx := &goalChatFx{toolFx: newToolFx(t)}
	fx.target = newTarget(t, fx.d, fx.wb, "feature/billing", "in_progress")
	fx.session = newSession(t, fx.d, fx.wb, "billing", fx.target)
	_, err := fx.d.ArmWatchman(db.WatchmanArming{Scope: "session", RefID: fx.session, ArmedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), ArmedBy: "desktop"})
	require.NoError(t, err)
	require.NoError(t, fx.d.WithTx(func(tx *sql.Tx) (err error) {
		fx.conv, err = watchmangoal.ConversationFor(tx, fx.target)
		return err
	}))
	fx.reg = tools.New(fx.d)
	for _, tl := range watchmangoal.ChatTools(fx.fake.deps().GoalChatDeps()) {
		require.NoError(t, fx.reg.Register(tl))
	}
	return fx
}

func (fx *goalChatFx) line(origin, grants string) (tools.Receipt, error) {
	fx.t.Helper()
	return fx.lineText(origin, grants, "run the billing tests")
}

func (fx *goalChatFx) lineText(origin, grants, text string) (tools.Receipt, error) {
	fx.t.Helper()
	raw, err := json.Marshal(map[string]any{"session_id": fx.session, "text": text, "reason": "asked"})
	require.NoError(fx.t, err)
	return fx.reg.Propose(context.Background(), "watchman_agent_line", raw, tools.Binding{Surface: tools.SurfaceWatchman,
		ConversationID: fx.conv, ContextType: db.WatchmanGoalContextType, ContextID: strconv.FormatInt(fx.target, 10),
		WorkbenchID: fx.wb, TurnID: "t1", TurnGate: ParseAccess(origin, grants).Allows})
}

// TestGoalChatDeps_LineQueuedAsTheOwnersWords: on a Mac turn the line is
// queued at once as one session_messages row with the plain text — no
// owner-chat header, no sender — and the row is applied, naming the message.
func TestGoalChatDeps_LineQueuedAsTheOwnersWords(t *testing.T) {
	fx := newGoalChatFx(t)
	fx.running(fx.session, 1)
	rc, err := fx.line(OriginMac, "")
	require.NoError(t, err)
	require.Equal(t, "applied", rc.Status, rc.Error)
	var text string
	var from, goal sql.NullInt64
	var armed bool
	require.NoError(t, fx.d.QueryRow(`SELECT text, from_session_id, goal_target_id, goal_armed FROM session_messages WHERE to_session_id = ?`,
		fx.session).Scan(&text, &from, &goal, &armed))
	assert.Equal(t, "run the billing tests", text)
	assert.False(t, from.Valid, "the owner's words, from no session")
	assert.Equal(t, sql.NullInt64{Int64: fx.target, Valid: true}, goal, "the row names its goal, re-checked when typed")
	assert.True(t, armed, "agent_line's scope: the sessions handed over")
	assert.Contains(t, fx.action(rc.ActionID).ResultJSON, `"state":"queued"`)
}

// TestGoalChatDeps_LineRefused: a session that is not running, or a phone
// turn without the typing grant, queues nothing.
func TestGoalChatDeps_LineRefused(t *testing.T) {
	fx := newGoalChatFx(t)
	rc, err := fx.line(OriginMac, "")
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "nothing was queued")

	fx.running(fx.session, 1)
	_, err = fx.line(OriginPhone, "permissions")
	require.ErrorContains(t, err, ErrPhoneNotAllowed.Error(), "the registry carries the gate's text")
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM session_messages`))
}

// TestGoalChatDeps_LineHardLimitRefused: a line that asks the session for a
// hard limit's act (a push or rebase onto main, a force push, a release, a
// tag, a TestFlight upload, an outward message) is refused at propose, as
// message_session is on the console; nothing is recorded or queued.
func TestGoalChatDeps_LineHardLimitRefused(t *testing.T) {
	fx := newGoalChatFx(t)
	fx.running(fx.session, 1)
	for text, reason := range map[string]string{
		"push the branch to main when green":                    "a push or rebase onto main",
		"cut the release when green":                            "a release",
		"send a message to the slack channel about the release": "a message outside the workbench",
	} {
		_, err := fx.lineText(OriginMac, "", text)
		require.ErrorContains(t, err, "hard limit: "+reason+"; this is the owner's", text)
	}
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM agent_actions`))
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM session_messages`))
}
