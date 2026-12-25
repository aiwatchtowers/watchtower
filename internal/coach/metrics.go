// Package coach measures how well the owner's coding agents work and judges
// the prompt additions the coach proposes against those measurements.
package coach

import (
	"fmt"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/db"
)

// Value is one measured number. Known is false when its denominator was zero
// (no tasks, no active time, no reviews): V is then 0 and means nothing. N is
// how many units the value averages over: tasks for Corrections, TaskHours and
// TaskCostUSD, sessions for OwnerLoop, reviews for SpecFindings, review rounds
// for ReviewComments.
type Value struct {
	V     float64
	N     int
	Known bool
}

// ptr is v's value, nil when not known.
func (v Value) ptr() *float64 {
	if !v.Known {
		return nil
	}
	return &v.V
}

// n is v's N, 0 when not known.
func (v Value) n() int {
	if !v.Known {
		return 0
	}
	return v.N
}

// Metrics are the four coach metrics (plus the two review counts) over one
// period. Sessions is how many agent sessions the period covers.
type Metrics struct {
	Corrections    Value // interrupts + rejected calls per task
	TaskHours      Value // agent hours per task
	TaskCostUSD    Value // agent cost per task
	OwnerLoop      Value // share of active time the owner was the one working
	SpecFindings   Value // findings per first-round spec review
	ReviewComments Value // comments per first-round diff review
	Sessions       int
	Signals        agentreport.SignalCounts // the coach v2 signal counts, summed over the workbenches
}

func ratio(num, den float64, n int) Value {
	if den <= 0 {
		return Value{}
	}
	return Value{V: num / den, N: n, Known: true}
}

// Measure computes the metrics over [since, until). workbenchID 0 is every
// workbench with analytics on: numerators and denominators are summed first
// and divided once, so a busy workbench weighs more than an idle one. With
// workbench 0 the agent metrics cover the analytics-on workbenches only, while
// the spec-review and review-comment counts cover every workbench. Sessions
// that start at or after until are left out. agent keeps one agent's sessions
// (agentreport.AgentAll, "claude" or "codex"; see AgentFor): it filters the
// four agent metrics only, the spec-review and review-comment counts belong to
// no agent.
func Measure(main *db.DB, al *agentlogdb.DB, workbenchID int64, since, until time.Time, agent string) (Metrics, error) {
	ids := []int64{workbenchID}
	if workbenchID == 0 {
		var err error
		if ids, err = main.AgentAnalyticsWorkbenchIDs(); err != nil {
			return Metrics{}, fmt.Errorf("listing workbenches with analytics: %w", err)
		}
	}
	var m Metrics
	var tasks int
	var corrections, agentMS, costUSD, ownerMS, activeMS float64
	for _, id := range ids {
		ov, err := agentreport.BuildOverview(main, al, id, since, until, agentreport.English, agent)
		if err != nil {
			return Metrics{}, fmt.Errorf("building overview of workbench %d: %w", id, err)
		}
		tasks += len(ov.Tasks) + ov.TasksMore
		corrections += float64(ov.Trouble.Interrupts + ov.Trouble.Rejections)
		agentMS += float64(ov.TasksAgentMS)
		costUSD += ov.TasksCostUSD
		ownerMS += float64(ov.Time.OwnerMS)
		activeMS += float64(ov.Time.ActiveMS)
		m.Sessions += ov.Totals.Sessions
		m.Signals.Add(ov.Signals)
	}
	m.Corrections = ratio(corrections, float64(tasks), tasks)
	m.TaskHours = ratio(agentMS/3.6e6, float64(tasks), tasks)
	m.TaskCostUSD = ratio(costUSD, float64(tasks), tasks)
	m.OwnerLoop = ratio(ownerMS, activeMS, m.Sessions)

	sum, n, err := main.FirstRoundSpecFindings(workbenchID, since, until)
	if err != nil {
		return Metrics{}, err
	}
	m.SpecFindings = ratio(float64(sum), float64(n), n)
	sum, n, err = main.FirstRoundReviewComments(workbenchID, since, until)
	if err != nil {
		return Metrics{}, err
	}
	m.ReviewComments = ratio(float64(sum), float64(n), n)
	return m, nil
}

// Of returns the value a proposal's target metric names; an unknown name is
// not known.
func (m Metrics) Of(metric string) Value {
	switch metric {
	case "corrections":
		return m.Corrections
	case "task_cost":
		return m.TaskCostUSD
	case "owner_loop":
		return m.OwnerLoop
	case "review_findings":
		return m.SpecFindings
	}
	return Value{}
}

// OfSignal returns the value of a proposal's signal: a counted signal's rate
// per session of its window (Signals.Per, Known only with some),
// owner_wait the OwnerLoop share and spec_findings the SpecFindings rate.
// none, an unknown id or an arg the id does not take is not known.
func (m Metrics) OfSignal(id, arg string) Value {
	if !agentreport.ValidSignal(id, arg) {
		return Value{}
	}
	switch id {
	case agentreport.SignalNone:
		return Value{}
	case agentreport.SignalOwnerWait:
		return m.OwnerLoop
	case agentreport.SignalSpecFindings:
		return m.SpecFindings
	}
	n := m.Signals.Per(id)
	return ratio(float64(m.Signals.Count(id, arg)), float64(n), n)
}

// AgentFor names the agent whose sessions measure a proposal of destination,
// baseline and verdict alike: a Codex text (the owner's Codex skills,
// AGENTS.md and rules, the workbench's AGENTS.md and .agents/skills) on Codex
// sessions; the texts both agents read — the session instructions and the
// target procedure (both agents' briefs, update_target), the skill pack
// overlay and the workbench's workflow.md — on every session (owner, ask
// #1196); every other destination on Claude sessions. The chat instructions
// stay on Claude: they reach the AI chats, not an agent session. A module
// destination is measured on its own harness's sessions.
func AgentFor(destination string) string {
	if h := ModuleDestinationAgent(destination); h != "" {
		return h
	}
	switch destination {
	case DestCodexSkillUser, DestCodexAgentsMDUser, DestCodexRulesAllow, DestRepoAgentsMD, DestRepoCodexSkill:
		return string(agentkind.Codex)
	case DestSession, DestProcedure, DestPackOverlay, DestRepoWorkflow:
		return agentreport.AgentAll
	}
	return string(agentkind.Claude)
}
