package watchmangoal

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/tools"
	"watchtower/internal/watchman"
)

// What a session answered (spec 2026-12-29-watchman-manager §5.3, D28): the
// tool session_replies and last_reply in the turn's data. Both read the text
// with one RepliesFunc, write nothing and never read it in a transaction: a
// session that writes at the same time is seen up to its last whole record.

const sessionRepliesName = "session_replies"

const (
	defaultReplies = 3
	maxReplies     = 5
	maxReplyRunes  = 2000 // one reply of session_replies
	lastReplyRunes = 300  // last_reply
	// RepliesFor is the limit the reads of one group share: after it none
	// starts and a late result is dropped. The groups, each with its own limit:
	// the last_reply reads of one turn, those of one digest, the start turn's
	// session_reply reads (every conversation of each asked session), and one
	// call of session_replies. So a start turn has two. A reader that ignores
	// its ctx is not interrupted, so the wait itself can be longer.
	RepliesFor = 5 * time.Second
)

// Reply is one text of a session's agent to the person at its terminal.
type Reply struct {
	At   time.Time `json:"at,omitzero"`
	Text string    `json:"text"`
}

// RepliesFunc reads the texts a session's agent wrote in its current
// conversation, oldest first; none without an error = nothing is there to read
// (no transcript yet, or an agent that keeps none).
type RepliesFunc func(ctx context.Context, sessionID int64) ([]Reply, error)

// SessionReplies is the reader of last_reply. cmd sets it, as it does
// SessionReplyText; nil: no reply is read.
var SessionReplies RepliesFunc

// newest is the last n replies with text, newest first, each redacted and then
// cut to runes: half a secret may not match.
func newest(all []Reply, n, runes int) []Reply {
	out := []Reply{}
	for i := len(all) - 1; i >= 0 && len(out) < n; i-- {
		if text := strings.TrimSpace(all[i].Text); text != "" {
			out = append(out, Reply{At: all[i].At, Text: watchman.Clip(watchman.Redact(text), runes)})
		}
	}
	return out
}

// LastReplies is the last reply of each of the sessions that has one, for a
// turn's data and for the check-in digest. All reads share the time within:
// after it no read starts, and what a read that ignores its ctx still brings is
// dropped. unread are the sessions whose read failed or did not end in time,
// logged by id and kind: whether they have a reply is not known. The error is a
// done ctx.
func LastReplies(ctx context.Context, read RepliesFunc, sessions []int64, within time.Duration, logf func(string, ...any)) (last map[int64]Reply, unread []int64, err error) {
	last = map[int64]Reply{}
	if read == nil {
		return last, nil, ctx.Err()
	}
	reads, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	for _, id := range sessions {
		all, err := readWithin(reads, func(ctx context.Context) ([]Reply, error) { return read(ctx, id) })
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if err != nil {
			unread = append(unread, id)
			if logf != nil {
				logf("watchman: the last reply of session %d was not read (%s)", id, logredact.Class(err))
			}
			continue
		}
		if one := newest(all, 1, lastReplyRunes); len(one) > 0 {
			last[id] = one[0]
		}
	}
	return last, unread, ctx.Err()
}

// readWithin is one read under ctx's limit: none starts after its end, and one
// that ends later is that error, whatever it brings. Its text may name a file:
// log its class only (FILES-01).
func readWithin[T any](ctx context.Context, read func(context.Context) (T, error)) (T, error) {
	var none T
	if ctx.Err() != nil {
		return none, ctx.Err()
	}
	got, err := read(ctx)
	if err = cmp.Or(ctx.Err(), err); err != nil {
		return none, err
	}
	return got, nil
}

// addLastReplies fills last_reply of the block's sessions, after the snapshot.
// A session taken back while its text was read gets none. Only a done ctx is
// an error.
func (data *goalData) addLastReplies(ctx context.Context, d *db.DB, logf func(string, ...any)) error {
	ids := make([]int64, 0, len(data.Sessions))
	for _, s := range data.Sessions {
		ids = append(ids, s.ID)
	}
	last, _, err := LastReplies(ctx, SessionReplies, ids, RepliesFor, logf)
	if err != nil {
		return err
	}
	if len(last) == 0 {
		return nil
	}
	held, err := heldSessions(ctx, d, data.TargetID)
	if err != nil {
		if logf != nil {
			logf("watchman: target %d: its sessions were not read again; the turn goes without their last replies", data.TargetID)
		}
		return ctx.Err()
	}
	for i := range data.Sessions {
		s := &data.Sessions[i]
		if r, ok := last[s.ID]; ok && slices.Contains(held, s.ID) {
			s.LastReply = &r
		}
	}
	return nil
}

// heldSessions are the ids of the sessions Watchman has for the goal now.
func heldSessions(ctx context.Context, d *db.DB, goal int64) (ids []int64, err error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("reading the sessions of target %d: %w", goal, err)
	}
	defer func() { _ = tx.Rollback() }()
	all, err := db.WatchmanGoalSessionsTx(tx, goal)
	if err != nil {
		return nil, err
	}
	for _, s := range all {
		ids = append(ids, s.ID)
	}
	return ids, nil
}

type sessionRepliesInput struct {
	SessionID int64 `json:"session_id" jsonschema:"a session in session_tree"`
	Limit     *int  `json:"limit,omitempty" jsonschema:"how many of the newest replies, 1 to 5; 3 when left out"`
}

// sessionReplies is the tool's result. Note says that nothing could be read.
type sessionReplies struct {
	SessionID int64   `json:"session_id"`
	Replies   []Reply `json:"replies"` // newest first
	Note      string  `json:"note,omitempty"`
}

// ReadTools are the goal chat's own reads. The scope is that of session_work:
// a session of the goal's tree, and in a check-in only one that Watchman has
// now. The MCP server fences the result, as every read's.
func ReadTools(deps ChatDeps) []*tools.Tool {
	schema, err := jsonschema.For[sessionRepliesInput](nil)
	if err != nil {
		panic(sessionRepliesName + " schema: " + err.Error())
	}
	return []*tools.Tool{tools.NeedsWorkbench(&tools.Tool{
		Name: sessionRepliesName,
		Description: "Read what a session of this goal answered: the newest text replies of its agent in its current conversation, " +
			"newest first, each cut to 2000 characters, with its time. It holds no tool output. note says when nothing can be read.",
		InputSchema: schema, Access: tools.AccessRead, Surfaces: []string{ChatSurface},
		Execute: func(ctx context.Context, d *db.DB, call tools.Call) (any, error) {
			in := sessionRepliesInput{}
			dec := json.NewDecoder(bytes.NewReader(call.Args))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&in); err != nil {
				return nil, &tools.ValidationError{Msg: err.Error()}
			}
			limit := defaultReplies
			if in.Limit != nil {
				limit = *in.Limit
			}
			if limit < 1 || limit > maxReplies {
				return nil, &tools.ValidationError{Msg: fmt.Sprintf("limit must be 1 to %d", maxReplies)}
			}
			if err := repliesScope(ctx, d, call.Binding, in.SessionID); err != nil {
				return nil, err
			}
			out := sessionReplies{SessionID: in.SessionID, Replies: []Reply{}}
			if deps.Replies != nil {
				reads, cancel := context.WithTimeout(ctx, RepliesFor)
				defer cancel()
				all, err := readWithin(reads, func(ctx context.Context) ([]Reply, error) { return deps.Replies(ctx, in.SessionID) })
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if err != nil {
					log.Printf("watchman: the replies of session %d were not read (%s)", in.SessionID, logredact.Class(err))
				}
				out.Replies = newest(all, limit, maxReplyRunes)
			}
			if len(out.Replies) == 0 {
				out.Note = fmt.Sprintf("no reply text can be read for #%d", in.SessionID)
				return out, nil
			}
			// The owner's Take back during the read wins: the text is not
			// handed over.
			if err := repliesScope(ctx, d, call.Binding, in.SessionID); err != nil {
				return nil, err
			}
			return out, nil
		},
	})}
}

// repliesScope refuses a session the call may not read, in one read-only
// transaction that ends before the transcript is read.
func repliesScope(ctx context.Context, d *db.DB, b tools.Binding, session int64) error {
	if b.GoalTargetID == 0 {
		return &tools.ValidationError{Msg: sessionRepliesName + " works only from a goal's Watchman chat"}
	}
	if b.WorkbenchID == 0 {
		return &tools.ValidationError{Msg: "this goal's target is in no workbench"}
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("reading the goal's sessions: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	in, err := db.InGoalSessionTreeTx(tx, b.GoalTargetID, session)
	if err != nil {
		return err
	}
	if !in {
		return &tools.ValidationError{Msg: fmt.Sprintf("session #%d is not in this goal's sessions", session)}
	}
	if !b.Unattended {
		return nil
	}
	held, err := db.WatchmanGoalSessionsTx(tx, b.GoalTargetID)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(held, func(s db.WatchmanGoalSession) bool { return s.ID == session }) {
		return &tools.ValidationError{Msg: fmt.Sprintf("session #%d is not handed to Watchman; report it", session)}
	}
	return nil
}
