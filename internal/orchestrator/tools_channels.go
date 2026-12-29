package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/agentbus"
	"watchtower/internal/db"
	"watchtower/internal/sessionmsg/msgtext"
	"watchtower/internal/tools"
	"watchtower/internal/workbenchfolders"
)

const readGoalChannelName = "read_goal_channel"

type readGoalChannelArgs struct {
	Channel string `json:"channel,omitempty" jsonschema:"bench or target:<id>; empty = every channel of this goal"`
	SinceID *int64 `json:"since_id,omitempty" jsonschema:"re-read every post after this id (0 = from the start of the retention); marks nothing as read"`
}

// readGoalChannelTool reads the unread posts of the goal's channels by the
// goal's own cursors (spec 2026-12-29-watchman-manager §1.4), which is its
// only write. The cursors move only inside the goal's own running turn
// (Binding.TurnRunning): any other call still reads, as every read tool does,
// and marks nothing.
func readGoalChannelTool() *tools.Tool {
	schema, err := jsonschema.For[readGoalChannelArgs](nil)
	if err != nil {
		panic(readGoalChannelName + " schema: " + err.Error())
	}
	return &tools.Tool{
		Name: readGoalChannelName,
		Description: "Read the unread posts of this goal's channels, oldest first: bench, this goal's target and every target under it. " +
			"Each post is marked as another agent's words; your own posts are left out. Reading marks the returned posts as read for this chat only " +
			"(`marked_read: false`: nothing was marked). `more: true` says posts remain. " +
			"`started_from` is the id the read started after. If an earlier turn broke off after reading, its posts are no longer unread: " +
			"give since_id, that id or an earlier one (0 = everything retained), to read the posts after it again; this marks nothing. " +
			"With since_id and `more: true`, call again with since_id = the id of the last returned post.",
		InputSchema: schema, Access: tools.AccessRead, Surfaces: []string{tools.SurfaceWatchman},
		Execute: func(ctx context.Context, d *db.DB, call tools.Call) (any, error) {
			var a readGoalChannelArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, &tools.ValidationError{Msg: err.Error()}
			}
			b := call.Binding
			if b.GoalTargetID == 0 || b.WorkbenchID == 0 {
				return nil, &tools.ValidationError{Msg: readGoalChannelName + " works only from the Watchman chat of a goal on a workbench"}
			}
			var only *agentbus.Channel
			if name := strings.TrimSpace(a.Channel); name != "" {
				chans, err := agentbus.GoalChannels(ctx, d, b.GoalTargetID)
				if err != nil {
					return nil, err
				}
				only = &agentbus.Channel{Name: name}
				if !slices.Contains(chans, *only) {
					return nil, &tools.ValidationError{Msg: fmt.Sprintf("%q is not a channel of this goal: use bench or target:<id> of a target under it", name)}
				}
			}
			if a.SinceID != nil && *a.SinceID < 0 {
				return nil, &tools.ValidationError{Msg: "since_id must be 0 or more"}
			}
			marks := a.SinceID == nil && b.TurnRunning != nil && b.TurnRunning() == nil
			var res agentbus.ReadResult
			var err error
			if marks {
				res, err = agentbus.ReadForGoal(ctx, d, b.WorkbenchID, b.GoalTargetID, only, 0)
			} else {
				res, err = agentbus.PeekForGoal(ctx, d, b.WorkbenchID, b.GoalTargetID, only, a.SinceID, 0)
			}
			if err != nil {
				return nil, err
			}
			out := tools.WrapChannelRead(res)
			out["marked_read"] = marks
			return out, nil
		},
	}
}

type channelPostArgs struct {
	Channel string `json:"channel" jsonschema:"target:<id> of this goal's target or of one under it"`
	Text    string `json:"text" jsonschema:"the note"`
	Reason  string `json:"reason"`
}

type channelPostResult struct {
	Channel string `json:"channel"`
	PostID  int64  `json:"post_id"`
}

// channelPostTool posts to a channel of a target under the goal, as Watchman.
func channelPostTool(deps ToolDeps) *tools.Tool {
	return goalWriteTool("watchman_channel_post",
		"Post a note in the channel of a target under this goal, for every session that works on it. "+
			"A session sees it when it reads its channels; to tell one session what to do now, use message_session.",
		deps,
		func(a *channelPostArgs) error {
			if err := needReason(&a.Reason); err != nil {
				return err
			}
			// The words without control characters, which must not hide a
			// hard limit; the owner's card shows them. Not yet quoted: the
			// store quotes them once, and this check runs again before it.
			text, err := msgtext.Strip(a.Text)
			if err != nil {
				return err //nolint:wrapcheck // a refusal's own sentence
			}
			a.Text = text
			return checkHardLimit(text)
		},
		func(ctx context.Context, d *db.DB, a channelPostArgs, wb int64) error {
			_, err := postChannel(ctx, d, wb, a.Channel)
			return err
		},
		func(ctx context.Context, d *db.DB, a channelPostArgs, b tools.Binding) error {
			ch, err := postChannel(ctx, d, b.WorkbenchID, a.Channel)
			if err != nil {
				return err
			}
			in, err := d.InTicketSubtree(b.WorkbenchID, b.GoalTargetID, ch.TargetID())
			if err == nil && !in {
				err = &tools.ValidationError{Msg: fmt.Sprintf("target #%d is not under this goal", ch.TargetID())}
			}
			return err
		},
		func(ctx context.Context, d *db.DB, _ ToolDeps, a channelPostArgs, call tools.Call) (any, error) {
			ch, err := postChannel(ctx, d, call.Binding.WorkbenchID, a.Channel)
			if err != nil {
				return nil, err
			}
			id, err := agentbus.PostFromWatchman(ctx, d, call.Binding.WorkbenchID, call.Binding.GoalTargetID, ch, a.Text)
			if err != nil {
				return nil, err
			}
			return channelPostResult{Channel: ch.Name, PostID: id}, nil
		})
}

// postChannel is name as a channel a goal chat may post to: a target of the
// workbench, never bench or a group.
func postChannel(ctx context.Context, d *db.DB, wb int64, name string) (agentbus.Channel, error) {
	ch, err := agentbus.ParseChannel(ctx, d, wb, name)
	var refused *workbenchfolders.Refusal
	if errors.As(err, &refused) {
		return ch, &tools.ValidationError{Msg: refused.Detail}
	}
	if err != nil {
		return ch, err
	}
	if ch.TargetID() == 0 {
		return ch, &tools.ValidationError{Msg: ch.Name + " is not for this chat's posts: use target:<id> of a target under this goal"}
	}
	return ch, nil
}
