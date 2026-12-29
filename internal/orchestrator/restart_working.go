package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/sessionstate"
	"watchtower/internal/tools"
	"watchtower/internal/watchmangoal"
)

// restart_session and a session that works (spec 2026-12-29-watchman-manager
// §5.4): a check-in never restarts one, and the yes of a long call's card
// restarts only the call it asks about.

// restartArgs are restart_session's. LongCallStartedAt makes the row the card
// of a long tool call; the stall watch alone files one (watchmanact), a
// model's value is dropped (dropLongCallArg).
type restartArgs struct {
	sessionArgs
	LongCallStartedAt string `json:"long_call_started_at,omitempty"`
}

func checkRestartArgs(a *restartArgs) error { return checkSessionArgs(&a.sessionArgs) }

// dropLongCallArg takes long_call_started_at out of what a model sees and
// sends: it is in no schema, and a call that gives it goes on without it.
// Every proposal passes Normalize; the stall watch writes its row itself.
func dropLongCallArg(t *tools.Tool) *tools.Tool {
	delete(t.InputSchema.Properties, db.WatchmanLongCallArg)
	t.InputSchema.PropertyOrder = slices.DeleteFunc(t.InputSchema.PropertyOrder,
		func(p string) bool { return p == db.WatchmanLongCallArg })
	// The strict decode still refuses every other unknown field.
	t.InputSchema.AdditionalProperties = nil
	normalize := t.Normalize
	t.Normalize = func(ctx context.Context, d *db.DB, raw json.RawMessage) (json.RawMessage, error) {
		raw, err := normalize(ctx, d, raw)
		if err != nil {
			return nil, err
		}
		var a restartArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, fmt.Errorf("reading the arguments: %w", err)
		}
		a.LongCallStartedAt = ""
		return json.Marshal(a)
	}
	return t
}

// activityOf is the session's open call in run, not Known when nothing here
// reads it. A call an earlier run left open is none.
func activityOf(ctx context.Context, deps ToolDeps, id int64, run askanswer.LiveRun) watchmangoal.Activity {
	if deps.Activity == nil {
		return watchmangoal.Activity{}
	}
	a := deps.Activity(ctx, id)
	if a.Since.Before(run.StartedAt) {
		a.Since = time.Time{}
	}
	return a
}

// notWorking refuses a check-in's restart of a session that works: a tool call
// is open or its turn runs, and the stall watch has not parked it. An activity
// that cannot be read leaves the session's own state to say it. The owner's
// turn is not limited. The answer is of this moment: a call that ends right
// after it costs one refusal, and the next check-in decides again.
func notWorking(ctx context.Context, d *db.DB, deps ToolDeps, b tools.Binding, id int64) error {
	if !b.Unattended {
		return nil
	}
	run, running, err := runOf(ctx, deps, id)
	if err != nil || !running {
		return err
	}
	stall, err := d.WatchmanStall(id)
	if err != nil {
		return fmt.Errorf("reading whether #%d stalled: %w", id, err)
	}
	if stall != nil && stall.ParkedAt != nil {
		return nil
	}
	now := deps.now()
	if a := activityOf(ctx, deps, id, run); !a.Since.IsZero() {
		what := watchmangoal.CallLabel(a)
		if took := watchmangoal.CallDuration(watchmangoal.CallMinutes(a, now)); took != "" {
			what += ", " + took
		}
		return &tools.ValidationError{Msg: fmt.Sprintf("#%d is working (%s), not stalled", id, what)}
	}
	state, _, fresh := askanswer.ReadState(ctx, d, id, run, now)
	if !fresh {
		return fmt.Errorf("whether #%d is working could not be read; nothing was stopped", id)
	}
	if sessionstate.IsWorking(state) {
		return &tools.ValidationError{Msg: fmt.Sprintf("#%d is working, not stalled", id)}
	}
	return nil
}

// longCallGone is the answer of a card whose session was deleted, nil for any
// other call: err is what the read of the session said.
func longCallGone(a restartArgs, err error) error {
	var refused *tools.ValidationError
	if a.LongCallStartedAt == "" || !errors.As(err, &refused) {
		return nil
	}
	return tools.Permanent(&tools.ValidationError{Msg: watchmangoal.CallSessionGone(a.SessionID)})
}

// longCallRuns refuses the yes of a long call's card when that call is no
// longer the session's open one: it ended, a newer one runs, or the agent
// exited. One that cannot be read restarts nothing either.
func longCallRuns(ctx context.Context, deps ToolDeps, a restartArgs, run askanswer.LiveRun, running bool) error {
	if a.LongCallStartedAt == "" {
		return nil
	}
	ended := tools.Permanent(&tools.ValidationError{Msg: watchmangoal.CallEnded(deps.now())})
	if !running {
		return ended
	}
	open := activityOf(ctx, deps, a.SessionID, run)
	if !open.Known {
		return fmt.Errorf("whether the call of #%d still runs could not be read; nothing was stopped", a.SessionID)
	}
	started, err := time.Parse(time.RFC3339Nano, a.LongCallStartedAt)
	if err != nil || open.Since.IsZero() || !open.Since.Equal(started) {
		return ended
	}
	return nil
}
