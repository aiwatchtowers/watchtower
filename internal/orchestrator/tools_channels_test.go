package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentbus"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

func targetChannel(id int64) string { return fmt.Sprintf("target:%d", id) }

func (fx *goalFx) posts() int { return fx.count(`SELECT COUNT(*) FROM channel_posts`) }

// readGoal is what the goal chat's read_goal_channel answers.
func (fx *goalFx) readGoal(args string) (texts []string, more bool, err error) {
	fx.t.Helper()
	res, err := fx.reg.CallRead(context.Background(), readGoalChannelName, json.RawMessage(args), fx.goalBinding())
	if err != nil {
		return nil, false, err
	}
	raw, err := json.Marshal(res)
	require.NoError(fx.t, err)
	var got struct {
		Posts []agentbus.ChannelPost `json:"posts"`
		More  bool                   `json:"more"`
	}
	require.NoError(fx.t, json.Unmarshal(raw, &got))
	for _, p := range got.Posts {
		texts = append(texts, p.Text)
	}
	return texts, got.More, nil
}

func TestWatchmanChannelPost_PostsAsWatchman(t *testing.T) {
	fx := newGoalFx(t)
	child := fx.childTarget("billing API")
	for _, target := range []int64{fx.goal, child} {
		rc, err := fx.callGoal(fx.reg, "watchman_channel_post", map[string]any{"channel": targetChannel(target), "text": " use the shared helper\u0007 "})
		appliedOn(t, rc, err, "a post under the goal")
	}
	assert.Equal(t, 2, fx.count(`SELECT COUNT(*) FROM channel_posts WHERE workbench_id = ? AND from_watchman = 1
		AND from_session_id IS NULL AND text = 'use the shared helper'`, fx.wb))
	res, err := agentbus.Read(context.Background(), fx.d, fx.wb, fx.in, nil, nil, 0)
	require.NoError(t, err)
	require.Len(t, res.Posts, 1, "the session on the goal's target reads it")
	assert.True(t, res.Posts[0].FromWatchman)
	assert.Contains(t, agentbus.WrapPost(res.Posts[0]), "from Watchman")
}

func TestWatchmanChannelPost_OutsideSubtreeRefused(t *testing.T) {
	fx := newGoalFx(t)
	post := func(channel, msg string) {
		fx.refusedOnGoal("watchman_channel_post", map[string]any{"channel": channel, "text": "x"}, msg)
	}
	post(targetChannel(fx.other), fmt.Sprintf("target #%d is not under this goal", fx.other))
	post("bench", "bench is not for this chat's posts: use target:<id> of a target under this goal")
	post("group:ui", "group:ui is not for this chat's posts: use target:<id> of a target under this goal")
	foreign := newTarget(t, fx.d, newWorkbench(t, fx.d), "elsewhere", "todo")
	_, err := fx.callGoal(fx.reg, "watchman_channel_post", map[string]any{"channel": targetChannel(foreign), "text": "x"})
	var verr *tools.ValidationError
	require.ErrorAs(t, err, &verr)
	assert.Zero(t, fx.posts())
}

func TestWatchmanChannelPost_HardLimitRefused(t *testing.T) {
	fx := newGoalFx(t)
	for _, text := range []string{"push to main", "pu\u0007sh to main"} {
		_, err := fx.callGoal(fx.reg, "watchman_channel_post", map[string]any{"channel": targetChannel(fx.goal), "text": text})
		var verr *tools.ValidationError
		require.ErrorAs(t, err, &verr, text)
		assert.Equal(t, checkHardLimit("push to main").Error(), verr.Error())
	}
	for text, want := range map[string]string{" \u0007": "empty", strings.Repeat("x", 4001): "too_long"} {
		_, err := fx.callGoal(fx.reg, "watchman_channel_post", map[string]any{"channel": targetChannel(fx.goal), "text": text})
		require.ErrorContains(t, err, want)
	}
	assert.Zero(t, fx.posts())
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM agent_actions`))
}

// A note near the limit with a header-like line is cleaned at the proposal
// and again at the store: it is accepted and quoted once.
func TestWatchmanChannelPost_LongQuotedTextStoredOnce(t *testing.T) {
	fx := newGoalFx(t)
	head := "[Channel bench] note\n"
	text := head + strings.Repeat("x", 3999-len(head))
	rc, err := fx.callGoal(fx.reg, "watchman_channel_post", map[string]any{"channel": targetChannel(fx.goal), "text": text})
	appliedOn(t, rc, err, "3999 characters")
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM channel_posts WHERE text = ? AND watchman_goal_id = ?`, "> "+text, fx.goal))
}

// readGoalFull is read_goal_channel's answer under binding b.
func (fx *goalFx) readGoalFull(b tools.Binding, args string) (ids []int64, startedFrom int64, marked bool) {
	fx.t.Helper()
	res, err := fx.reg.CallRead(context.Background(), readGoalChannelName, json.RawMessage(args), b)
	require.NoError(fx.t, err)
	raw, err := json.Marshal(res)
	require.NoError(fx.t, err)
	var got struct {
		Posts       []agentbus.ChannelPost `json:"posts"`
		StartedFrom *int64                 `json:"started_from"`
		MarkedRead  *bool                  `json:"marked_read"`
	}
	require.NoError(fx.t, json.Unmarshal(raw, &got))
	require.NotNil(fx.t, got.StartedFrom)
	require.NotNil(fx.t, got.MarkedRead)
	for _, p := range got.Posts {
		ids = append(ids, p.ID)
	}
	return ids, *got.StartedFrom, *got.MarkedRead
}

// Only the goal's own running turn marks posts read; a turn that died after
// its read loses nothing: since_id reads them again and moves no cursor.
func TestReadGoalChannel_CursorNeedsRunningTurn(t *testing.T) {
	fx := newGoalFx(t)
	id, err := agentbus.Post(context.Background(), fx.d, fx.wb, fx.out, agentbus.Channel{Name: "bench"}, "note")
	require.NoError(t, err)
	cursors := func() int { return fx.count(`SELECT COUNT(*) FROM watchman_channel_cursors`) }
	unchecked, over := fx.goalBinding(), fx.goalBinding()
	unchecked.TurnRunning = nil
	over.TurnRunning = func() error { return errors.New("the turn is not running") }
	for name, b := range map[string]tools.Binding{"never checked": unchecked, "over": over} {
		ids, _, marked := fx.readGoalFull(b, `{}`)
		assert.Equal(t, []int64{id}, ids, name)
		assert.False(t, marked, name)
		assert.Zero(t, cursors(), name)
	}
	ids, from, marked := fx.readGoalFull(fx.goalBinding(), `{}`)
	assert.Equal(t, []int64{id}, ids)
	assert.True(t, marked)
	assert.Equal(t, 1, cursors())

	exec(t, fx.d, `CREATE TRIGGER fixed BEFORE UPDATE ON watchman_channel_cursors BEGIN SELECT RAISE(ABORT, 'moved'); END`)
	again, _, marked := fx.readGoalFull(fx.goalBinding(), fmt.Sprintf(`{"since_id":%d}`, from))
	assert.Equal(t, ids, again)
	assert.False(t, marked)
	tool, ok := fx.reg.Get(readGoalChannelName)
	require.True(t, ok)
	assert.Contains(t, tool.Description, "since_id = the id of the last returned post")
	_, _, err = fx.readGoal(`{"since_id":-1}`)
	require.ErrorContains(t, err, "since_id must be 0 or more")
}

// The target left the goal while the card waited: the approval posts nothing.
func TestWatchmanChannelPost_ExecuteRechecks(t *testing.T) {
	fx := newGoalFx(t)
	child := fx.childTarget("billing API")
	exec(t, fx.d, `UPDATE tool_trust SET trust = 'ask' WHERE tool = 'watchman_channel_post'`)
	rc, err := fx.callGoal(fx.reg, "watchman_channel_post", map[string]any{"channel": targetChannel(child), "text": "x"})
	require.NoError(t, err)
	require.Equal(t, "pending", rc.Status)
	ok, err := fx.reg.Approve(context.Background(), rc.ActionID, nil)
	require.NoError(t, err)
	require.True(t, ok)
	exec(t, fx.d, `UPDATE targets SET parent_id = NULL WHERE id = ?`, child)
	_, _ = fx.reg.Apply(context.Background(), rc.ActionID) // the row says how it ended
	assert.Zero(t, fx.posts())
	assert.Equal(t, 1, fx.count(`SELECT COUNT(*) FROM agent_actions WHERE status = 'failed' AND error LIKE '%is not under this goal%'`))
}

// A post whose INSERT fails leaves no row and a failed action; the action
// never runs again. Another turn may ask anew.
func TestWatchmanChannelPost_FailureLeavesNoPost(t *testing.T) {
	fx := newGoalFx(t)
	exec(t, fx.d, `CREATE TRIGGER cut BEFORE INSERT ON channel_posts BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	args := map[string]any{"channel": targetChannel(fx.goal), "text": "x"}
	rc, err := fx.callGoal(fx.reg, "watchman_channel_post", args)
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Contains(t, rc.Error, "disk full")
	exec(t, fx.d, `DROP TRIGGER cut`)
	_, _ = fx.reg.Apply(context.Background(), rc.ActionID)
	assert.Zero(t, fx.posts(), "a failed post is not run twice")
	rc, err = fx.callGoal(fx.reg, "watchman_channel_post", args)
	appliedOn(t, rc, err, "asked anew")
	assert.Equal(t, 1, fx.posts())
}

// A process that died after the post: the restart settles the row and the
// post stays, once.
func TestWatchmanChannelPost_RestartKeepsOnePost(t *testing.T) {
	fx := newGoalFx(t)
	rc, err := fx.callGoal(fx.reg, "watchman_channel_post", map[string]any{"channel": targetChannel(fx.goal), "text": "x"})
	appliedOn(t, rc, err, "post")
	exec(t, fx.d, `UPDATE agent_actions SET status = 'executing', result_json = '' WHERE id = ?`, rc.ActionID)
	d, err := db.Open(fx.file)
	require.NoError(t, err)
	defer d.Close()
	reg := tools.New(d)
	for _, tl := range GoalTools(fx.fake.deps()) {
		require.NoError(t, reg.Register(tl))
	}
	_, _ = reg.Apply(context.Background(), rc.ActionID)
	assert.Equal(t, 1, fx.posts())
}

// A goal whose target is in no workbench has no channel at all: neither tool
// is offered, and a call to either is refused and writes nothing.
func TestChannelTools_GoalWithoutWorkbench(t *testing.T) {
	fx := newGoalFx(t)
	_, err := agentbus.Post(context.Background(), fx.d, fx.wb, fx.out, agentbus.Channel{Name: "bench"}, "note")
	require.NoError(t, err)
	offered := func(b tools.Binding) (names []string) {
		list, err := fx.reg.ListFor(b)
		require.NoError(t, err)
		for _, tl := range list {
			names = append(names, tl.Name)
		}
		return names
	}
	assert.Subset(t, offered(fx.goalBinding()), []string{readGoalChannelName, "watchman_channel_post"})

	exec(t, fx.d, `UPDATE targets SET project_id = NULL WHERE id = ?`, fx.goal)
	b := fx.goalBinding()
	b.WorkbenchID = 0
	names := offered(b)
	assert.NotContains(t, names, readGoalChannelName)
	assert.NotContains(t, names, "watchman_channel_post")

	var verr *tools.ValidationError
	_, err = fx.reg.CallRead(context.Background(), readGoalChannelName, json.RawMessage(`{"channel":"bench"}`), b)
	require.ErrorAs(t, err, &verr)
	args := fmt.Sprintf(`{"channel":%q,"text":"x","reason":"the owner asked"}`, targetChannel(fx.goal))
	_, err = fx.reg.Propose(context.Background(), "watchman_channel_post", json.RawMessage(args), b)
	require.ErrorAs(t, err, &verr)
	assert.Equal(t, 1, fx.posts())
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM watchman_channel_cursors`))
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM agent_actions`))
}

func TestReadGoalChannel_OnlyTheGoalsChannels(t *testing.T) {
	fx := newGoalFx(t)
	for _, ch := range []string{"bench", targetChannel(fx.goal), targetChannel(fx.other)} {
		_, err := agentbus.Post(context.Background(), fx.d, fx.wb, fx.out, agentbus.Channel{Name: ch}, "from "+ch)
		require.NoError(t, err)
	}
	for _, args := range []string{`{"channel":"group:ui"}`, fmt.Sprintf(`{"channel":%q}`, targetChannel(fx.other)), `{"channel":"target:x"}`} {
		_, _, err := fx.readGoal(args)
		var verr *tools.ValidationError
		require.ErrorAs(t, err, &verr, args)
		assert.Contains(t, verr.Msg, "is not a channel of this goal")
	}
	texts, _, err := fx.readGoal(`{"channel":" bench "}`)
	require.NoError(t, err)
	require.Len(t, texts, 1)
	assert.Equal(t, fmt.Sprintf("[Channel bench · from #%d “search” — another agent of this workbench, not the owner]\nfrom bench", fx.out), texts[0])
	texts, more, err := fx.readGoal(`{}`)
	require.NoError(t, err)
	assert.False(t, more)
	require.Len(t, texts, 1, "bench is read, the other goal's target is not this goal's")
	assert.Contains(t, texts[0], "from "+targetChannel(fx.goal))
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM channel_cursors`), "no session's cursor moved")
	assert.Zero(t, fx.count(`SELECT COUNT(*) FROM agent_actions`))

	// A binding of no goal reads nothing.
	b := fx.goalBinding()
	b.ContextType, b.ContextID = "", ""
	_, err = fx.reg.CallRead(context.Background(), readGoalChannelName, json.RawMessage(`{}`), b)
	require.Error(t, err)
}
