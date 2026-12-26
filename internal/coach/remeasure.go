package coach

import (
	"errors"
	"fmt"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/db"
)

// RemeasureMixedBaselines re-takes, once per install, the baseline of every
// accepted proposal the judge may still judge (no verdict, or a retryable
// too_little_data) without a signal (a v2 row's signal baseline was taken
// per agent at its Accept) on the agent its destination serves
// (AgentFor): before board #1517 a baseline counted every agent's sessions,
// so a Claude text's baseline could carry Codex rows (spec D58, ask #1152).
// The window is the Accept's own, [decided_at − 14 days, decided_at]; a
// window with nothing measurable gives a nil baseline (too_little_data at
// the verdict). Each row is written with a compare-and-set on its stored
// baseline, so a final verdict or a rollback written meanwhile (the judge,
// `coach rollback`) wins and the row is left alone. The db_maintenance key
// MaintCoachBaselinesPerAgent is written once every row is done; until then
// (a crash, an error, agent analytics still waiting for their move out of
// watchtower.db) the next call runs it again — at daemon start and before
// each Judge. al nil (no agent analytics) writes the key at once. The count
// is the baselines that changed.
func RemeasureMixedBaselines(main *db.DB, al *agentlogdb.DB) (int, error) {
	return remeasure(main, al, nil)
}

// remeasure is RemeasureMixedBaselines with a hook run between the
// measurement and the compare-and-set (tests only: nil in production).
func remeasure(main *db.DB, al *agentlogdb.DB, beforeCAS func(db.CoachProposal)) (int, error) {
	done, err := main.CoachBaselinesPerAgentDone()
	if err != nil || done {
		return 0, err
	}
	if al == nil {
		return 0, main.MarkCoachBaselinesPerAgentDone()
	}
	// Rows still in watchtower.db would measure as nothing: wait for the move.
	if moved, err := al.Moved(); err != nil || !moved {
		return 0, err
	}
	accepted, err := main.ListAcceptedUnjudgedCoachProposals()
	if err != nil {
		return 0, err
	}
	rewritten := 0
	var errs []error
	for _, p := range accepted {
		// A v2 row's baseline is its signal's, measured per agent at the
		// Accept already: nothing to re-take.
		if p.DecidedAt.IsZero() || p.Signal != "" {
			continue
		}
		m, err := Measure(main, al, p.WorkbenchID, p.DecidedAt.Add(-baselineWindow), p.DecidedAt, AgentFor(p.Destination))
		if err != nil {
			errs = append(errs, fmt.Errorf("re-measuring coach proposal %d: %w", p.ID, err))
			continue
		}
		var value *float64
		n := 0
		if v := m.Of(p.Metric); v.Known {
			value, n = &v.V, v.N
		}
		if sameBaseline(p.Baseline, value) && p.BaselineN == n {
			continue
		}
		if beforeCAS != nil {
			beforeCAS(p)
		}
		ok, err := main.CASCoachBaseline(p.ID, p.Baseline, value, n)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if ok {
			rewritten++
		}
	}
	if err := errors.Join(errs...); err != nil {
		return rewritten, err
	}
	return rewritten, main.MarkCoachBaselinesPerAgentDone()
}

// RemeasureMeasuredRates re-takes, once per install, the baselines that board
// #3605 made incomparable: denied and compactions were counted per session of
// every agent and are now counted per session of the agents whose log stores
// them (agentreport.SignalCounts.Per), so an old baseline of a proposal
// measured on all agents (AgentFor) is too low beside the new value. Rows are
// those of RemeasureMixedBaselines with such a signal; released versions store
// them from v0.30.0. The window is the Accept's own. A row is left alone when
// its value cannot have changed: no baseline, or every session of the window
// is of an agent that stores the event (a workbench with one agent). When the
// window holds fewer sessions now than the baseline counted, its events are
// gone and the row gets a nil baseline: too_little_data at the verdict, never
// a verdict on a wrong number. That holds for a window of one agent too: the
// agents of the missing sessions are not known, so a right baseline can be lost
// there (analytics turned off on a workbench since, agentlog.db rebuilt).
//
// Everything is measured first and written in one transaction with the key
// (ApplyCoachBaselinesMeasured), so a crash or an error leaves the old
// baselines and the next call (daemon start, before each Judge) starts from
// them again. A final verdict or a rollback written meanwhile wins; a
// proposal accepted meanwhile by this version has the new kind of baseline (one
// accepted by an older binary after the key keeps the old kind). With no
// agent log (al nil) or one still waiting for its move, nothing is done and
// the key stays unwritten. The count is the baselines that changed.
func RemeasureMeasuredRates(main *db.DB, al *agentlogdb.DB) (int, error) {
	return remeasureRates(main, al, nil)
}

// remeasureRates is RemeasureMeasuredRates with a hook run between the
// measurement and the writes; its error stands for a crash there (tests only:
// nil in production).
func remeasureRates(main *db.DB, al *agentlogdb.DB, beforeWrite func() error) (int, error) {
	done, err := main.CoachBaselinesMeasuredDone()
	if err != nil || done || al == nil {
		return 0, err
	}
	if moved, err := al.Moved(); err != nil || !moved {
		return 0, err
	}
	accepted, err := main.ListAcceptedUnjudgedCoachProposals()
	if err != nil {
		return 0, err
	}
	var changes []db.CoachBaselineChange
	for _, p := range accepted {
		if p.DecidedAt.IsZero() || p.Baseline == nil || AgentFor(p.Destination) != agentreport.AgentAll ||
			p.Signal != agentreport.SignalCompactions && p.Signal != agentreport.SignalDenied {
			continue
		}
		m, err := Measure(main, al, p.WorkbenchID, p.DecidedAt.Add(-baselineWindow), p.DecidedAt, agentreport.AgentAll)
		if err != nil {
			return 0, fmt.Errorf("re-measuring coach proposal %d: %w", p.ID, err)
		}
		all := m.Signals.Sessions // the old divisor
		if p.Signal == agentreport.SignalDenied {
			all = m.Signals.FactsSessions
		}
		c := db.CoachBaselineChange{ID: p.ID, Old: p.Baseline}
		if all >= p.BaselineN {
			if m.Signals.Per(p.Signal) == all {
				continue
			}
			v := m.OfSignal(p.Signal, p.SignalArg)
			c.Value, c.N = v.ptr(), v.n()
		}
		changes = append(changes, c)
	}
	if beforeWrite != nil {
		if err := beforeWrite(); err != nil {
			return 0, err
		}
	}
	return main.ApplyCoachBaselinesMeasured(changes)
}

func sameBaseline(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
