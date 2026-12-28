package agy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/sessionfeed"
)

// liveState is what LiveLines keeps between two lines.
type liveState struct {
	n    int // lines seen: an action's id
	idle bool
	// ended: an answer, a refusal or an interrupt ended the turn. Late
	// results of its calls do not start it again.
	ended bool
	calls calls
	// compacting: the owner typed /compact, whose turn has no answer.
	compacting bool
	open       string // the action that runs
	kids       map[string]sessionfeed.SubagentRef
}

// LiveLines implements sessionfeed.PulledFeed. A step is written when it ends,
// so after an answer with calls the first call without a result is the one that
// runs; calls agy runs side by side show one after the other.
func (module) LiveLines(sessionfeed.Conversation) func([]byte) (sessionfeed.LiveEvent, error) {
	st := &liveState{idle: true, kids: map[string]sessionfeed.SubagentRef{}}
	return func(line []byte) (sessionfeed.LiveEvent, error) {
		s, kind := decodeStep(line)
		if kind != lineStep {
			if len(bytes.TrimSpace(line)) > 0 {
				st.calls.missed(s.Type)
			}
			return sessionfeed.LiveEvent{}, nil
		}
		return st.step(s), nil
	}
}

func (st *liveState) step(s feedStep) sessionfeed.LiveEvent {
	st.n++
	e := sessionfeed.LiveEvent{Known: true, At: s.at()}
	switch s.Type {
	case stepUser:
		e.TurnStart = true
		st.calls, st.open = calls{}, ""
		cmd, _, _ := strings.Cut(strings.TrimSpace(s.ownerText()), " ")
		st.compacting = cmd == "/compact"
	case stepModel:
		e.Done, st.open = st.open, ""
		st.calls, st.compacting = callsOf(s), false
		if s.declined() || len(st.calls.all) == 0 {
			e.TurnEnd = true
			break
		}
		e.Working = true
		e.Start = st.next(s)
		for _, c := range st.calls.all {
			if ref, ok := st.kids[c.text("Recipient")]; ok && c.name == toolMessage {
				e.Agents = append(e.Agents, st.agent(ref, sessionfeed.StatusRunning))
			}
		}
	case stepResult:
		e.Done, st.open = st.open, ""
		e.At = s.ended()
		if c, child, ok := st.calls.result(s); ok {
			e.Agents = append(e.Agents, st.agent(newRef(c, child, s.at()), sessionfeed.StatusRunning))
		}
		if s.declined() || st.ended {
			e.TurnEnd = true
			break
		}
		e.Working = true
		e.Start = st.next(s)
	case stepCompact:
		e.TurnEnd, st.compacting = st.compacting, false
	case stepSystem:
		sender, text, ok := s.message()
		switch {
		case !ok:
		case sender != "system":
			// A message from another agent wakes the model.
			e.TurnStart, e.Working = st.idle, true
			if ref, ok := st.kids[sender]; ok {
				e.Agents = append(e.Agents, st.agent(ref, sessionfeed.StatusFinished))
			}
		case strings.HasPrefix(text, stoppedNotice):
			for _, id := range slices.Sorted(maps.Keys(st.kids)) {
				e.Agents = append(e.Agents, st.agent(st.kids[id], sessionfeed.StatusFinished))
			}
		}
	}
	if e.TurnStart || e.Working || e.TurnEnd {
		st.idle, st.ended = e.TurnEnd, e.TurnEnd
	}
	return e
}

func (st *liveState) agent(ref sessionfeed.SubagentRef, status string) sessionfeed.LiveAgent {
	ref.Status = status
	st.kids[ref.AgentID] = ref
	return sessionfeed.LiveAgent{Ref: ref, StartedAt: ref.StartedAt}
}

// next is the first call without a result, nil when every call has one.
func (st *liveState) next(s feedStep) *sessionfeed.LiveAction {
	i := st.calls.next()
	if i < 0 {
		return nil
	}
	st.open = strconv.Itoa(st.n)
	tool, summary := st.calls.all[i].shown()
	return &sessionfeed.LiveAction{ID: st.open, Tool: tool, Summary: summary, StartedAt: s.at()}
}

// shown is a call's tool, by Claude Code's name where the app has one, and
// its summary.
func (c call) shown() (tool, summary string) {
	input := map[string]string{}
	tool = c.name
	switch c.name {
	case "run_command":
		tool, input["command"], input["description"] = "Bash", c.text("CommandLine"), c.text("toolSummary")
	case "read_file":
		tool, input["file_path"] = "Read", c.text("Path")
	case "call_mcp_tool":
		tool = fmt.Sprintf("mcp__%s__%s", c.text("ServerName"), c.text("ToolName"))
	case toolSubagent:
		tool, input["description"] = "Agent", first(c.text("Role"), c.text("Prompt"))
	default:
		if s := c.text("toolSummary"); s != "" {
			return tool, sessionfeed.ClipSummary(s)
		}
	}
	raw, _ := json.Marshal(input)
	return tool, sessionfeed.ToolSummary(tool, raw)
}
