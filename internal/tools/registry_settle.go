package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"watchtower/internal/db"
)

// ErrNoTrace reports that a stranded call's lookup found no trace of its effect. That
// does not prove it was never made: the holder that stopped may still be
// inside Execute (a lease that moved fences it only at its next check), so
// the caller settles the row outcome_unknown rather than "not made".
var ErrNoTrace = errors.New("no trace of the effect found (it may still land)")

// SettleStranded settles row, an External write an automation run left
// executing when it stopped (AOH Task 20), through its tool's Settle: the
// effect found → applied with its result. handled false (nothing written)
// when the tool has no Settle, finds nothing (ErrNoTrace) or cannot tell
// (err): the caller settles the row outcome_unknown. fence runs after the
// lookup, right before the write: an error from it writes nothing and is
// returned (handled false); it is asked again inside the write's
// transaction, where an error is returned with handled true. The write is
// a compare-and-set from the claim the list saw
// (db.SettleStrandedEffectApplied: executing, never finished before), so a row another writer moved meanwhile — an owner's
// `actions apply --force` reclaim included — is left as it is
// (ErrBadTransition, handled true).
func (r *Registry) SettleStranded(ctx context.Context, row db.AgentAction, fence func() error) (handled bool, err error) {
	t, ok := r.Get(row.Tool)
	if !ok || t.Settle == nil {
		return false, nil
	}
	call := Call{ActionID: row.ID, Args: json.RawMessage(row.ArgsJSON), Binding: bindingOf(r.db, &row), Retry: true}
	result, landed, err := t.Settle(ctx, r.db, call)
	if err != nil {
		return false, err
	}
	if !landed {
		return false, ErrNoTrace
	}
	if err := fence(); err != nil {
		return false, err // not handled: the caller stops its pass
	}
	resultJSON, err := json.Marshal(result)
	if err != nil {
		return true, fmt.Errorf("settling #%d: encoding the result: %w", row.ID, err)
	}
	settled, err := r.db.SettleStrandedEffectApplied(row.ID, string(resultJSON), fence)
	if err == nil && !settled {
		err = fmt.Errorf("%w: #%d changed state before it could be settled", ErrBadTransition, row.ID)
	}
	return true, err
}
