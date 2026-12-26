package agentreport

import (
	"cmp"
	"maps"
	"slices"

	"watchtower/internal/harness"
)

// What the hints and the coach signals know of the sessions' agents. A rule
// or a text that depends on the agent asks its harness's row (reportRow);
// nothing here names an agent.

// defaultAgent is the agent of a session stored before agents were, and the
// one the texts without a variant are written for.
const defaultAgent = string(harness.DefaultID)

// neutralVariant is the suffix of the wording that names no agent's files,
// commands or tools.
const neutralVariant = ".any"

// agentOf is the agent of a session of the input.
func (in HintInput) agentOf(sid string) string {
	if a := in.Agents[sid]; a != "" {
		return a
	}
	if d := in.Spend[sid]; d != nil && d.period.agent != "" {
		return d.period.agent
	}
	return defaultAgent
}

// agentsOf are the agents of the given sessions, the default one first, then
// by name.
func (in HintInput) agentsOf(sids []string) []string {
	set := map[string]bool{}
	for _, sid := range sids {
		set[in.agentOf(sid)] = true
	}
	return sortedAgents(set)
}

// sessionsOf are the given sessions that ran one of agents.
func (in HintInput) sessionsOf(sids, agents []string) []string {
	var out []string
	for _, sid := range sids {
		if slices.Contains(agents, in.agentOf(sid)) {
			out = append(out, sid)
		}
	}
	return out
}

func sortedAgents(set map[string]bool) []string {
	return slices.SortedFunc(maps.Keys(set), func(a, b string) int {
		return cmp.Or(compareBool(b == defaultAgent, a == defaultAgent), cmp.Compare(a, b))
	})
}

// textVariant picks the wording of a text for the sessions of agents: the
// text itself for the default agent alone, an agent's own wording when the
// text has one, else the neutral wording: for several agents, for an agent no
// module registers, and for one with no setting known here. A text with no
// neutral wording names nothing of one agent and is the same for all.
func textVariant(key string, agents []string) string {
	if len(agents) == 0 || len(agents) == 1 && cmp.Or(agents[0], defaultAgent) == defaultAgent {
		return ""
	}
	if len(agents) == 1 {
		if v := reportRow(agents[0]).TextVariant; v != "" {
			if _, ok := msgs[key+v]; ok {
				return v
			}
		}
	}
	if _, ok := msgs[key+neutralVariant]; ok {
		return neutralVariant
	}
	return ""
}

// forAgents renders a text in its wording for agents (textVariant).
func (l Lang) forAgents(agents []string, key string, args ...any) string {
	return l.f(key+textVariant(key, agents), args...)
}

// agentPrefix names the agent of a hint that is given per agent, in a period
// that several agents worked in; "" with one.
func agentPrefix(period []string, agent string) string {
	if len(period) < 2 {
		return ""
	}
	return AgentTag(agent) + ": "
}

// AgentTag is an agent's short name; the id itself for one no module
// registers.
func AgentTag(agent string) string {
	if h, err := harness.Lookup(harness.ID(agent)); err == nil {
		return h.Info().Tag
	}
	return agent
}

// hintAgents are the agents whose sessions a hint rests on: those of its
// session evidence (uncut), else, when it cites a target or no session, every
// agent of the period. A hint that cites neither and rests on some agents
// only (S1) names them itself.
func (in HintInput) hintAgents(h Hint, period []string) []string {
	var sids []string
	for _, e := range h.Evidence {
		switch e.Kind {
		case "session":
			sids = append(sids, e.Ref)
		case "target":
			return period
		}
	}
	if len(sids) == 0 {
		return period
	}
	return in.agentsOf(sids)
}
