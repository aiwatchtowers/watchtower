package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"watchtower/internal/agentbus"
	"watchtower/internal/db"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/workbenchfolders"
)

type postToChannelArgs struct {
	Channel string `json:"channel" jsonschema:"bench (the whole workbench), target:<id> (a target of this workbench, e.g. an umbrella its lanes report to) or group:<name> (1-40 of a-z0-9-; the first post creates it)"`
	Text    string `json:"text" jsonschema:"the post, at most 4000 characters; readers see it marked as another agent's words, never the owner's"`
	Reason  string `json:"reason" jsonschema:"one sentence: why this session posts it"`
}

type readChannelArgs struct {
	Channel string `json:"channel,omitempty" jsonschema:"bench, target:<id> or group:<name>; omit for the unread posts of your home channels (bench, your target and its ancestors, groups you joined) plus the list of the workbench's groups"`
	SinceID *int64 `json:"since_id,omitempty" jsonschema:"re-read every post after this id (0 = from the start of the retention); moves no cursor"`
	Limit   *int   `json:"limit,omitempty" jsonschema:"posts to return, 1 to 100, default 30"`
}

// errNoChannelSession refuses post_to_channel outside a Watchtower terminal
// session: a post needs a sender to name.
var errNoChannelSession = &ValidationError{Msg: "post_to_channel needs a Watchtower terminal session"}

// NewPostToChannel posts to a channel of this workbench (spec 2026-12-13
// §4.2): broadcast for notes read at certain stages, never typed into a
// session.
func NewPostToChannel(sessionEnv func() string) *Tool {
	return &Tool{
		Name: "post_to_channel",
		Description: "Post a note to a channel of this workbench: bench (everyone), target:<id> (the agents of that " +
			"target, e.g. an umbrella its lanes report to) or group:<name> (made by its first post). Nothing is " +
			"typed into any session: others see unread counts at session start and read the posts with " +
			"read_channel. Use it for non-urgent notes; message one session with send_to_session instead. A post " +
			"is marked as another agent's words and carries no owner authority. Applied immediately.",
		InputSchema: mustSchema[postToChannelArgs]("post_to_channel"),
		Access:      AccessWrite,
		Surfaces:    sessionToolSurfaces,
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			var a postToChannelArgs
			if err := decodeStrict(raw, &a); err != nil {
				return err
			}
			if a.Channel == "" {
				return &ValidationError{Msg: "channel: required"}
			}
			_, err := cleanChannelText(a.Text)
			return err
		},
		Scope: func(ctx context.Context, d *db.DB, raw json.RawMessage, b Binding) error {
			var a postToChannelArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return &ValidationError{Msg: "invalid arguments"}
			}
			if _, err := channelSender(ctx, d, b, sessionEnv); err != nil {
				return err
			}
			_, err := agentbus.ParseChannel(ctx, d, b.WorkbenchID, a.Channel)
			return refusalAsValidation(err)
		},
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var a postToChannelArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, fmt.Errorf("decoding post_to_channel args: %w", err)
			}
			from, err := channelSender(ctx, d, call.Binding, sessionEnv)
			if err != nil {
				return nil, err
			}
			ch, err := agentbus.ParseChannel(ctx, d, call.Binding.WorkbenchID, a.Channel)
			if err != nil {
				return nil, refusalAsValidation(err)
			}
			id, err := agentbus.Post(ctx, d, call.Binding.WorkbenchID, from, ch, a.Text)
			if err != nil {
				return nil, refusalAsValidation(err)
			}
			return map[string]any{"post_id": id, "channel": ch.Name}, nil
		},
	}
}

// cleanChannelText is the text-only half of agentbus.Post's checks, so a
// refusal (empty, too_long) comes before the audit row.
func cleanChannelText(text string) (string, error) {
	s, err := sessionmsg.Clean(text)
	return s, refusalAsValidation(err)
}

// channelCaller is the calling terminal session (0 = none: no env var, or a
// row that is gone). A terminal of another workbench is refused, never read
// as "no terminal": it would see this workbench's posts as the owner does.
func channelCaller(d *db.DB, workbenchID int64, sessionEnv func() string) (int64, error) {
	id, ok := parseRowID(sessionEnv())
	if !ok {
		return 0, nil
	}
	s, err := d.GetTerminalSession(id)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("loading terminal session %d: %w", id, err)
	}
	if s.WorkbenchID.Int64 != workbenchID {
		return 0, refusalAsValidation(&workbenchfolders.Refusal{Code: "foreign_session",
			Detail: fmt.Sprintf("terminal session %d belongs to another workbench; channels are this workbench's only.", id)})
	}
	return id, nil
}

// channelSender is the calling terminal session of the bound workbench, which
// a post needs.
func channelSender(ctx context.Context, d *db.DB, b Binding, sessionEnv func() string) (int64, error) {
	p, err := workbenchOf(ctx, d, b)
	if err != nil {
		return 0, err
	}
	session, err := channelCaller(d, p.ID, sessionEnv)
	if err != nil {
		return 0, err
	}
	if session == 0 {
		return 0, errNoChannelSession
	}
	return session, nil
}

// readBounds refuses a since_id or limit outside its range; it runs in
// Execute, as the MCP path skips Validate.
func readBounds(a readChannelArgs) error {
	bad := func(detail string) error {
		return refusalAsValidation(&workbenchfolders.Refusal{Code: "invalid_argument", Detail: detail})
	}
	if a.SinceID != nil && *a.SinceID < 0 {
		return bad("since_id must be 0 or more.")
	}
	if a.Limit != nil && (*a.Limit < 1 || *a.Limit > agentbus.MaxLimit) {
		return bad(fmt.Sprintf("limit must be 1 to %d.", agentbus.MaxLimit))
	}
	return nil
}

// NewReadChannel reads the posts of this workbench's channels (spec
// 2026-12-13 §4.2). It moves the caller's cursors, which is its only write.
func NewReadChannel(sessionEnv func() string) *Tool {
	return &Tool{
		Name: "read_channel",
		Description: "Read posts of this workbench's channels, oldest first, each marked as another agent's words. " +
			"Without channel: the unread posts of your home channels (bench, your target and its ancestors, groups " +
			"you joined) and the list of the workbench's groups with their post counts. Reading moves your unread " +
			"mark past the posts returned, unless since_id is given (a re-read). `more: true` says unread posts " +
			"remain. Reading a group joins it.",
		InputSchema: mustSchema[readChannelArgs]("read_channel"),
		Access:      AccessRead,
		Surfaces:    sessionToolSurfaces,
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			var a readChannelArgs
			if err := decodeStrict(raw, &a); err != nil {
				return err
			}
			return readBounds(a)
		},
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var a readChannelArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, fmt.Errorf("decoding read_channel args: %w", err)
			}
			if err := readBounds(a); err != nil {
				return nil, err
			}
			p, err := workbenchOf(ctx, d, call.Binding)
			if err != nil {
				return nil, err
			}
			// No session (a caller outside a terminal) reads without a cursor;
			// a terminal of another workbench is refused.
			session, err := channelCaller(d, p.ID, sessionEnv)
			if err != nil {
				return nil, err
			}
			var ch *agentbus.Channel
			if a.Channel != "" {
				c, err := agentbus.ParseChannel(ctx, d, p.ID, a.Channel)
				if err != nil {
					return nil, refusalAsValidation(err)
				}
				ch = &c
			}
			limit := 0
			if a.Limit != nil {
				limit = *a.Limit
			}
			res, err := agentbus.Read(ctx, d, p.ID, session, ch, a.SinceID, limit)
			if err != nil {
				return nil, err
			}
			return WrapChannelRead(res), nil
		},
	}
}

// WrapChannelRead is res as read_channel and the goal chat's
// read_goal_channel answer: each post's text is the marked, wrapped form,
// which names its author.
func WrapChannelRead(res agentbus.ReadResult) map[string]any {
	posts := make([]agentbus.ChannelPost, len(res.Posts))
	for i, p := range res.Posts {
		p.Text = agentbus.WrapPost(p)
		posts[i] = p
	}
	out := map[string]any{"posts": posts, "more": res.More}
	if res.Groups != nil {
		out["groups"] = res.Groups
	}
	if res.StartedFrom != nil {
		out["started_from"] = *res.StartedFrom
	}
	return out
}
