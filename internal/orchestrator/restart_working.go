package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/sessionstate"
	"watchtower/internal/tools"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// restart_session and a session that works (spec 2026-12-29-watchman-manager
// §5.4): a check-in never restarts one, and the yes of a long call's card
// restarts only the call it asks about.

// restartArgs are restart_session's. LongCallStartedAt and LongCallID make the
// row the card of a long tool call; the stall watch alone files one
// (watchmanact), a model's values are dropped (dropLongCallArg).
type restartArgs struct {
	sessionArgs
	LongCallStartedAt string `json:"long_call_started_at,omitempty"`
	LongCallID        string `json:"long_call_id,omitempty"`
}

func checkRestartArgs(a *restartArgs) error { return checkSessionArgs(&a.sessionArgs) }

// longCallArg is whether key names an argument of the long call's card, in any
// case, as encoding/json matches it.
func longCallArg(key string) bool {
	return strings.EqualFold(key, db.WatchmanLongCallArg) || strings.EqualFold(key, db.WatchmanLongCallIDArg)
}

// dropLongCallArg takes the card's arguments out of what a model sees and
// sends: they are in no schema, and a call that gives one, of any type, goes
// on without it. Every proposal passes Validate and Normalize; the stall watch
// writes its row itself.
func dropLongCallArg(t *tools.Tool) *tools.Tool {
	maps.DeleteFunc(t.InputSchema.Properties, func(p string, _ *jsonschema.Schema) bool { return longCallArg(p) })
	t.InputSchema.PropertyOrder = slices.DeleteFunc(t.InputSchema.PropertyOrder, longCallArg)
	// The strict decode still refuses every other unknown field.
	t.InputSchema.AdditionalProperties = nil
	validate, normalize := t.Validate, t.Normalize
	t.Validate = func(ctx context.Context, d *db.DB, raw json.RawMessage) error {
		return validate(ctx, d, withoutLongCall(raw))
	}
	t.Normalize = func(ctx context.Context, d *db.DB, raw json.RawMessage) (json.RawMessage, error) {
		return normalize(ctx, d, withoutLongCall(raw))
	}
	return t
}

// withoutLongCall is raw without the card's arguments. What is no JSON object
// comes back as it is, for the strict decode to refuse.
func withoutLongCall(raw json.RawMessage) json.RawMessage {
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil {
		return raw
	}
	given := len(args)
	maps.DeleteFunc(args, func(key string, _ json.RawMessage) bool { return longCallArg(key) })
	if len(args) == given {
		return raw
	}
	out, err := json.Marshal(args)
	if err != nil {
		return raw
	}
	return out
}

// activityOf is what the session's agent does in run, not Known when nothing
// here reads it. A call an earlier run left open is none.
func activityOf(ctx context.Context, deps ToolDeps, id int64, run askanswer.LiveRun) watchmangoal.Activity {
	if deps.Activity == nil {
		return watchmangoal.Activity{}
	}
	return deps.Activity(ctx, id).OfRun(run.StartedAt)
}

// turnSignFor is how long after its last sign a turn without an open call
// counts as running, whatever the hook state says: as long as a stop must last
// before the stall watch acts on it.
const turnSignFor = watchmanact.StallAfter

// notWorking refuses a check-in's restart of a session that works: a tool call
// is open or its turn runs. A parked stall does not allow it: its row outlives
// the stall, so a session that works again still has one. An activity that
// cannot be read leaves the session's own state to say it. The owner's turn is
// not limited. The hook state may lag at "waiting" behind a turn that runs and
// has no call open; the agent's log tells of it, for turnSignFor after its last
// sign: a turn that hangs longer does not hold the restart. The answer is of
// this moment: a call that ends right after it costs one refusal, and the next
// check-in decides again.
func notWorking(ctx context.Context, d *db.DB, deps ToolDeps, b tools.Binding, id int64) error {
	if !b.Unattended {
		return nil
	}
	run, running, err := runOf(ctx, deps, id)
	if err != nil || !running {
		return err
	}
	now := deps.now()
	a := activityOf(ctx, deps, id, run)
	if !a.Since.IsZero() {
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
	turnRuns := !a.TurnAt.IsZero() && now.Sub(a.TurnAt) < turnSignFor
	if turnRuns || sessionstate.IsWorking(state) {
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
// longer open: it ended, or the agent exited. The other open calls do not
// count, but one of the same start may now be asked about. One that cannot be
// read restarts nothing either.
func longCallRuns(ctx context.Context, d *db.DB, deps ToolDeps, a restartArgs, run askanswer.LiveRun, running bool) error {
	if a.LongCallStartedAt == "" {
		return nil
	}
	ended := tools.Permanent(&tools.ValidationError{Msg: watchmangoal.CallEnded(deps.now())})
	if !running {
		return ended
	}
	open := activityOf(ctx, deps, a.SessionID, run)
	if !open.Known {
		return uncheckedYes(d, a)
	}
	started, err := time.Parse(time.RFC3339Nano, a.LongCallStartedAt)
	if err != nil {
		return ended
	}
	if open.HasOpen(a.LongCallID, started) {
		return nil
	}
	if open.OpenedAt(started) {
		forgetLongCall(d, a)
	}
	return ended
}

// uncheckedYes is the answer of a card whose yes could not be checked, before
// anything was stopped. The call's row goes, so the stall watch's next pass
// asks again and this card waits on nobody; while the row stays, the card is
// the only one, so it stays with the owner.
func uncheckedYes(d *db.DB, a restartArgs) error {
	err := fmt.Errorf("the state of #%d could not be read; nothing was stopped", a.SessionID)
	if forgetLongCall(d, a) {
		return tools.Permanent(err)
	}
	return err
}

// forgetLongCall deletes the row that keeps the stall watch from asking about
// the card's call again; false (logged) when it could not.
func forgetLongCall(d *db.DB, a restartArgs) bool {
	started, err := time.Parse(time.RFC3339Nano, a.LongCallStartedAt)
	if err == nil {
		err = d.WithTx(func(tx *sql.Tx) error { return db.DeleteWatchmanLongCallTx(tx, a.SessionID, started) })
	}
	if err != nil {
		log.Printf("orchestrator: restart_session: the long call of #%d is not asked about again (%T)", a.SessionID, err)
	}
	return err == nil
}
