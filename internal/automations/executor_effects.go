package automations

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"watchtower/internal/automations/blocks"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// beforeEffect is tools.Binding.BeforeEffect for a's run claimed under how:
// nil for a workbench recipe's run (never journalled, nothing to hand over).
// Otherwise, right before an External tool's effect: the writer lease is
// held under the run's epoch (else errLeaseMoved), the begun record — the
// run row and the agent_actions row Apply claimed executing — ships
// (ExecutorOptions.ShipThrough, when set: a host with a workspace link),
// and the lease is asked again — a lease lost while the barrier waited
// voids the unshipped rows, which would read as shipped. Any error leaves
// the effect unmade (the registry fails the row with EffectNotMadePrefix).
//
// Failure cases: the host dies before the ship → no effect was made, and
// the holder that takes over sweeps the run (its open step is not a
// resumable wait) — the effect never ran; the host dies after the ship
// (mid-effect, or after it before the result ships) → the holder sees the
// row executing and settles it (settleStrandedEffects).
func (e *Executor) beforeEffect(a *db.Automation, runID int64, how claimKind) func(context.Context, int64) error {
	if a.Scope == string(ScopeWorkbench) {
		return nil
	}
	return func(ctx context.Context, actionID int64) error {
		if e.effectFenced(how) {
			return errLeaseMoved
		}
		if e.shipThrough == nil {
			return nil
		}
		if err := e.shipThrough(ctx, []db.JournalRow{{Table: "automation_runs", ID: runID}, {Table: "agent_actions", ID: actionID}}, how.voidMark); err != nil {
			return fmt.Errorf("the run's journal did not ship before the effect: %w", err)
		}
		if e.effectFenced(how) {
			return errLeaseMoved
		}
		return nil
	}
}

// voidMark is a run's claimKind.voidMark, read right before its claim: 0
// with no barrier (nothing is journalled), -1 when the read fails, so the
// barrier counts every fenced void (fail closed: an old void then refuses
// the run's effects, never lets one through).
func (e *Executor) voidMark() int64 {
	if e.shipThrough == nil {
		return 0
	}
	mark, err := e.db.HandbackSkipMark()
	if err != nil {
		e.logger.Printf("automations: %v; every fenced void refuses this run's effects", err)
		return -1
	}
	return mark
}

// effectFence is tools.Binding.Fence for a's run claimed under how: nil
// for a workbench recipe's run and on an install with no always-on hub link
// (the lease held at epoch 0 when the run starts: Apply
// then records the end in autocommit, as without the feature), else
// errLeaseMoved once effectFenced. Apply asks it inside the transaction that
// records the claimed row's end, so a fenced run writes nothing there:
// agent_actions ships whoever holds the lease (JournalOwner, never voided),
// and the holder settles the row. A link made while such a run runs leaves
// that run's end unfenced; its External effect still waits at beforeEffect.
func (e *Executor) effectFence(a *db.Automation, how claimKind) func() error {
	if a.Scope == string(ScopeWorkbench) || e.unlinked(how) {
		return nil
	}
	return func() error {
		if e.effectFenced(how) {
			return errLeaseMoved
		}
		return nil
	}
}

// unlinked reports whether this install has no always-on hub link now, by
// the lease effectFenced reads for how: held at epoch 0.
func (e *Executor) unlinked(how claimKind) bool {
	l := e.leaseNow()
	if e.effectLease != nil && how.inline {
		l = e.effectLease()
	}
	return l.Held && l.Epoch == 0
}

// effectFenced reports whether a journalled run claimed under how may no
// longer make or record an External effect: against EffectLease and the
// epoch its inline claim recorded when the executor has one (the slot
// executor), else the run fence against LeaseNow. An install unlinked
// meanwhile (held at epoch 0) is not fenced: no other host can hold the
// lease, and a made effect's result is recorded (an unlinked install
// never settles a row left executing).
func (e *Executor) effectFenced(how claimKind) bool {
	l, epoch := e.leaseNow(), how.epoch
	if e.effectLease != nil && how.inline {
		l, epoch = e.effectLease(), how.effectEpoch
	}
	if l.Held && l.Epoch == 0 {
		return false
	}
	return !l.Held || l.Epoch != epoch
}

// strandedSettler is the registry's lookup of a stranded call's effect
// (*tools.Registry.SettleStranded).
type strandedSettler interface {
	SettleStranded(ctx context.Context, row db.AgentAction, fence func() error) (bool, error)
}

// settleLookupTimeout bounds one stranded call's lookup (a Slack history
// read): the sweep runs in the executor's poll.
const settleLookupTimeout = 30 * time.Second

// settleRetryGap spaces the settle passes after one that failed on a write
// or a list (effectsUnsettled, settleRetryAt).
const settleRetryGap = 5 * time.Minute

// OutcomeUnknownCardKey is the system card key of a stranded effect whose
// outcome is unknown: one card per action row.
func OutcomeUnknownCardKey(actionID int64) string {
	return db.SystemOutputKeyPrefix + "outcome_unknown:" + strconv.FormatInt(actionID, 10)
}

const (
	outcomeUnknownCardTitle = "Check whether %s's %s went through"
	outcomeUnknownCardBody  = "%s stopped while it was making this change (%s), before it could record the result. " +
		"Watchtower cannot tell whether the change was made, so it does not try again.\n\n" +
		"Check it where it was going and redo it yourself if it is not there."
	outcomeUnknownStopped = "the automation run stopped while the effect was under way"
)

// settleStrandedEffects settles the External writes the ended journalled
// runs left executing (AOH spec §6.3, Task 20), right after a sweep that
// ended their runs while this host holds the writer lease under epoch: the
// run's process is gone (a daemon start) or fenced (the lease moved), so
// its Apply will never record the result. A tool that can look its effect
// up (Slack) and finds it settles it applied; every other one — or a
// lookup that finds nothing or cannot tell — is settled failed with
// db.OutcomeUnknownPrefix and one Inbox card, in one transaction. Nothing
// is retried. The runs in flight here are left out. It reports whether
// every row was settled; the executor tries again at its next poll holding
// the lease (effectsUnsettled) otherwise — after settleRetryGap when a
// write or the list failed. With nothing pending a poll holding the lease
// still runs a pass every settleRetryGap (settleNextAt): the slot
// executor never polls, and its run whose result write was fenced under
// an unchanged epoch (a lease answer that blinked) is followed by no sweep.
//
// Only on a linked host (epoch > 0): an unlinked install keeps AGENT-05's
// rule that a stranded row waits for the owner's `actions apply --force`.
//
// Writers: the run's own Apply, `actions apply --force` (the owner's) and
// this — each a compare-and-set from executing, the first wins; an owner's
// retry that ran already (applied_at set) is never picked up. Before each
// write the lease is asked again (fence): a lease that moved to the other
// host meanwhile stops the pass, whose rows that host settles. Known
// limits: a run of an old holder still inside Execute when the lease moved
// (fenced only at its next check) may land its effect after this settled
// it outcome_unknown — the card says to check, so the owner sees it either
// way; the lookups run one after another, each up to settleLookupTimeout,
// inside the poll.
func (e *Executor) settleStrandedEffects(ctx context.Context, epoch uint64) bool {
	if epoch == 0 {
		return true
	}
	fence := func() error {
		if l := e.leaseNow(); !l.Held || l.Epoch != epoch {
			return errLeaseMoved
		}
		return nil
	}
	e.settleRetryAt.Store(0) // a fresh pass: only its own failures back off
	e.settleNextAt.Store(e.clock.Now().Add(settleRetryGap).UnixNano())
	list, err := e.db.ListStrandedAutomationEffects(processLive.ids(e.db))
	if err != nil {
		e.logger.Printf("automations: settling stranded effects: %v", err)
		e.settleRetryAt.Store(e.clock.Now().Add(settleRetryGap).UnixNano())
		return false
	}
	reg, canLook := e.b.Registry.(strandedSettler)
	ok := true
	for _, s := range list {
		if ctx.Err() != nil || fence() != nil {
			return false
		}
		reason := outcomeUnknownStopped
		if canLook {
			lctx, cancel := context.WithTimeout(ctx, settleLookupTimeout)
			handled, err := reg.SettleStranded(lctx, s.Action, fence)
			cancel()
			if handled {
				if errors.Is(err, errLeaseMoved) {
					return false
				}
				if err != nil && !errors.Is(err, tools.ErrBadTransition) {
					e.logger.Printf("automations: settling stranded effect #%d: %v", s.Action.ID, err)
					e.settleRetryAt.Store(e.clock.Now().Add(settleRetryGap).UnixNano())
					ok = false
				}
				continue
			}
			switch {
			case errors.Is(err, errLeaseMoved):
				return false
			case errors.Is(err, tools.ErrNoTrace):
				reason += "; " + err.Error()
			case err != nil:
				reason += "; the check whether it landed failed: " + err.Error()
			}
		}
		card := e.outcomeUnknownCard(s)
		if _, err := e.db.SettleStrandedEffectUnknown(e.clock.Now(), s, reason, card, fence); err != nil {
			if errors.Is(err, errLeaseMoved) {
				return false
			}
			e.logger.Printf("automations: settling stranded effect #%d: %v", s.Action.ID, err)
			e.settleRetryAt.Store(e.clock.Now().Add(settleRetryGap).UnixNano())
			ok = false
		}
	}
	return ok
}

// outcomeUnknownCard is the Inbox card of a stranded effect whose outcome
// is unknown.
func (e *Executor) outcomeUnknownCard(s db.StrandedEffect) db.AutomationOutput {
	name := "An automation"
	if a, err := e.db.GetAutomation(s.AutomationID); err == nil && a != nil {
		switch {
		case a.Name != "":
			name = a.Name
		case a.Slug != "":
			name = a.Slug
		}
	}
	o := db.AutomationOutput{Kind: outputKindInbox, AutomationID: s.AutomationID, RunID: s.RunID,
		OutputKey: OutcomeUnknownCardKey(s.Action.ID),
		Title:     fmt.Sprintf(outcomeUnknownCardTitle, name, s.Action.Tool),
		Body:      fmt.Sprintf(outcomeUnknownCardBody, name, s.Action.Tool)}
	o.ContentHash = blocks.ContentHash(o.Title, o.Body, nil, o.Priority, o.Link, o.Actions)
	return o
}
