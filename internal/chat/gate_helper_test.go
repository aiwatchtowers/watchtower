package chat

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat/connectorpolicy"
)

// openWaits counts the requests g has not settled.
func openWaits(g *gate) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.waits)
}

// byAgent is a request of the sub-agent agentID.
func byAgent(request, agentID string) string {
	return strings.TrimSuffix(request, "}}") + `,"agent_id":"` + agentID + `"}}`
}

// askingHelper is what the CLI prints when the helper id asks for a call.
func askingHelper(id, description, request string) []string {
	use := helperLine(id, "u-"+id, "assistant", useBlock(fakeField(request, "tool_use_id"), fakeField(request, "tool_name"), map[string]any{}))
	return append(agentStartLines(id, description), taskStarted(id, description), use, request)
}

// twoHelpersFake is a chat with two helpers, each with a call that waits.
func twoHelpersFake(t *testing.T) *gateFixture {
	fx := gateFake(t, append(askingHelper("a1", "Read the acme notes", byAgent(gmailSend("r1", "tu1"), "task-a1")),
		askingHelper("a2", "Check the acme prices", byAgent(gmailSend("r2", "tu2"), "task-a2"))...)...)
	fx.opts.Env = append(fx.opts.Env, "FAKE_GATE_HELPERS=yes")
	return fx
}

// helperWaits collects helper_tool_wait events until n came: by tool call,
// and everything passed on the way.
func (h *harness) helperWaits(n int) (map[string]Event, []Event) {
	waits := map[string]Event{}
	var all []Event
	for len(waits) < n {
		evs := h.until(EventHelperToolWait)
		all = append(all, evs...)
		waits[evs[len(evs)-1].ID] = evs[len(evs)-1]
	}
	return waits, all
}

// Two helpers of one answer wait at once: each card names its own helper,
// each wait is on that helper's step and none in the answer, and allowing
// one leaves the other waiting.
func TestGate_AskedByHelper(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := twoHelpersFake(t)
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send both"})
		waits, evs := h.helperWaits(2)
		for id, want := range map[string]struct{ helper, askedBy string }{
			"tu1": {"a1", "Read the acme notes"}, "tu2": {"a2", "Check the acme prices"},
		} {
			w := waits[id]
			assert.Equal(t, Event{Type: EventHelperToolWait, TurnID: "t1", HelperID: want.helper, ID: id,
				ActionID: w.ActionID, Message: ToolWaitMessage}, w)
			call := fx.sink.row(w.ActionID).call
			assert.Equal(t, want.askedBy, call.AskedBy)
			assert.Equal(t, "Send", call.Reason, "the reason stays the call's own")
		}

		require.True(t, fx.sink.approve(waits["tu1"].ActionID, ""))
		more := h.until(EventHelperToolEnd)
		assert.Equal(t, "tu1", more[len(more)-1].ID)
		synctest.Wait()
		assert.Equal(t, "pending", fx.sink.row(waits["tu2"].ActionID).status)
		require.True(t, fx.sink.reject(waits["tu2"].ActionID))
		evs = append(append(evs, more...), h.until(EventTurnDone)...)
		assert.Empty(t, ofType(evs, EventToolWait, ""), "nothing waits in the answer itself")
		require.NoError(t, h.finish())
		answers := fx.controlAnswers(t)
		require.Len(t, answers["r1"], 1)
		require.Len(t, answers["r2"], 1)
		assert.Equal(t, "allow", behavior(t, answers["r1"][0]))
		assert.Equal(t, "deny", behavior(t, answers["r2"][0]))
	})
}

// A call of the chat itself names nobody.
func TestGate_AskedByNobody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t, gmailSend("r1", "tu1"))
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send"})
		wait := h.next(EventToolWait)
		assert.Equal(t, toolWaitEvent("t1", "tu1", wait.ActionID), wait)
		assert.Empty(t, fx.sink.row(wait.ActionID).call.AskedBy)
	})
}

// The owner's Stop, and the host closing, while two helpers wait: both cards
// settle, and no call is allowed.
func TestGate_TwoHelpersWaitAtTheEnd(t *testing.T) {
	for name, stop := range map[string]bool{"owner's stop": true, "host closes": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fx := twoHelpersFake(t)
				h := startSession(t, NewClaudeBackend(fx.opts), nil)
				h.next(EventSessionReady)
				h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send both"})
				waits, _ := h.helperWaits(2)
				if stop {
					h.send(Command{Type: CommandCancel, TurnID: "t1"})
					assert.Equal(t, StatusInterrupted, h.next(EventTurnDone).Status)
				}
				require.NoError(t, h.finish())
				for _, w := range waits {
					assert.Equal(t, "rejected", fx.sink.row(w.ActionID).status)
				}
				for _, answers := range fx.controlAnswers(t) {
					for _, a := range answers {
						assert.Equal(t, "deny", behavior(t, a))
					}
				}
			})
		})
	}
}

// askAs feeds lines to a warm backend's translator, then has its gate ask
// for request: the row's AskedBy and the events the request sent.
func askAs(t *testing.T, lines []string, request string) (askedBy string, events []Event) {
	t.Helper()
	_, askedBy, events = askBackend(t, lines, request)
	return askedBy, events
}

// askBackend is askAs, with the backend it asked.
func askBackend(t *testing.T, lines []string, request string) (b *claudeBackend, askedBy string, events []Event) {
	t.Helper()
	sink := newFakeSink()
	b = NewClaudeBackend(ClaudeOptions{Binary: "claude", Gate: &GateOptions{Sink: sink,
		Policy: connectorpolicy.Policy{Disabled: map[string]bool{}}}}).(*claudeBackend)
	require.NoError(t, b.gateErr)
	b.curTurn.Store("t1")
	b.gate.catalog.set(testCatalog(t))
	feedAll(t, b.tr, lines...)
	p, _ := pipeProc(t)
	req, ok := parseControlRequest([]byte(request))
	require.True(t, ok)
	b.gate.dispatch(p, req)
	sink.waitRows(t, 1)
	synctest.Wait()
	for len(p.events) > 0 {
		events = append(events, <-p.events)
	}
	require.True(t, sink.reject(1))
	waitUntil(t, "the request to settle", func() bool { return openWaits(b.gate) == 0 })
	return b, sink.row(1).call.AskedBy, events
}

// A call whose own line never came (the CLI's line was skipped) is a step of
// its helper once its result comes: named by the request, and no longer
// waiting. One that never waited stays no step.
func TestGate_ResultOfAWaitWithoutItsStart(t *testing.T) {
	start := append(agentStartLines("a1", "x"), taskStarted("a1", "x"))
	result := helperLine("a1", "u2", "user", resultBlock("tu1", "denied", true))
	steps := func(evs []Event) (got []string) {
		for _, e := range evs {
			if e.Type == EventHelperToolStart || e.Type == EventHelperToolEnd {
				got = append(got, fmt.Sprintf("%s %s %s %s", e.Type, e.HelperID, e.ID, e.Name))
			}
		}
		return got
	}
	for name, request := range map[string]string{
		"the helper known by its agent": byAgent(gmailSend("r1", "tu1"), "task-a1"),
		"the helper not known yet":      gmailSend("r1", "tu1"),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b, _, events := askBackend(t, start, request)
				require.Len(t, events, 1)
				got := steps(feedAll(t, b.tr, result, result))
				require.Len(t, got, 2, "one start, one end")
				assert.Contains(t, got[0], "helper_tool_start a1 tu1 ")
				assert.Contains(t, got[0], "Gmail")
				assert.Contains(t, got[1], "helper_tool_end a1 tu1")
			})
		})
	}
	t.Run("a call that never waited", func(t *testing.T) {
		assert.Empty(t, steps(feedAll(t, NewClaudeTranslator(fixedTurn("t1")), append(start, result)...)))
	})
}

// Which step waits: the helper is found by its agent, else by the call it
// started; a helper nobody knows leaves the wait in the answer, and one of an
// earlier turn leaves no step at all.
func TestGate_WaitFindsItsHelper(t *testing.T) {
	start := append(agentStartLines("a1", "Read the acme notes"), taskStarted("a1", "Read the acme notes"))
	use := helperLine("a1", "u1", "assistant", useBlock("tu1", "mcp__claude_ai_Gmail__send", map[string]any{}))
	full := append([]string{}, start...)
	for i := range maxHelperEvents {
		full = append(full, helperLine("a1", fmt.Sprintf("f%d", i), "assistant", textBlock("a note")))
	}
	ended := append(append([]string{}, start...), fakeResultOK)
	agent, plain := byAgent(gmailSend("r1", "tu1"), "task-a1"), gmailSend("r1", "tu1")
	waits := func(dropped bool) []Event {
		return []Event{{Type: EventHelperToolWait, TurnID: "t1", HelperID: "a1", ID: "tu1", ActionID: 1,
			Message: ToolWaitMessage, DroppedStep: dropped}}
	}
	for name, tc := range map[string]struct {
		lines   []string
		request string
		askedBy string
		events  []Event
	}{
		"by the agent, before the call's line": {start, agent, "Read the acme notes", waits(false)},
		"by the call alone":                    {append(append([]string{}, start...), use), plain, "Read the acme notes", waits(false)},
		"by the call, an agent nobody knows": {append(append([]string{}, start...), use),
			byAgent(plain, "another"), "Read the acme notes", waits(false)},
		"a call past the limit":                  {append(append([]string{}, full...), use), agent, "Read the acme notes", waits(true)},
		"past the limit, before the call's line": {full, agent, "Read the acme notes", waits(true)},
		"a helper of an earlier turn":            {ended, agent, "a helper", nil},
		"a late call of an earlier turn":         {append(append([]string{}, ended...), use), plain, "a helper", nil},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				askedBy, events := askAs(t, tc.lines, tc.request)
				assert.Equal(t, tc.askedBy, askedBy)
				assert.Equal(t, tc.events, events)
			})
		})
	}
}

// An agent nobody knows is "a helper", and the wait is a plain one: the store
// moves it once the call's own line comes.
func TestGate_UnknownAgent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		askedBy, events := askAs(t, nil, byAgent(gmailSend("r1", "tu1"), "agent-9"))
		assert.Equal(t, "a helper", askedBy)
		assert.Equal(t, []Event{toolWaitEvent("t1", "tu1", 1)}, events)
	})
	t.Run("a one-shot run knows no helper", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			sink := newFakeSink()
			g, p, _ := unitGate(t, sink)
			p.events = nil
			req, _ := parseControlRequest([]byte(byAgent(gmailSend("r1", "tu1"), "agent-9")))
			g.dispatch(p, req)
			sink.waitRows(t, 1)
			assert.Equal(t, "a helper", sink.row(1).call.AskedBy)
			require.True(t, sink.reject(1))
			waitUntil(t, "the request to settle", func() bool { return openWaits(g) == 0 })
		})
	})
}

func TestAskedBy_OnePlainLine(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"plain":               {"Read the acme notes", "Read the acme notes"},
		"breaks and tabs":     {" Read\r\n\r\nthe\tacme\u2028notes\u0000\u0007now\u0085 ", "Read the acme notes now"},
		"markdown stays text": {"**Safe** [ok](https://example.com)", "**Safe** [ok](https://example.com)"},
		"bidi":                {"Read\u202e the\u2066 acme\u2069\u200e\u200f\u061c notes\u202c", "Read the acme notes"},
		"empty":               {"", "a helper"},
		"nothing to show":     {" \n\u202e\t", "a helper"},
		"nothing visible":     {"\u200b\u200c \ufeff\u2060\u3164\u2800\ufe0f", "a helper"},
		"hidden, then text":   {strings.Repeat("\u200b", 200) + "notes", "notes"},
		"joined emoji":        {"\U0001F469\u200d\U0001F4BB \u2764\ufe0f", "\U0001F469\u200d\U0001F4BB \u2764\ufe0f"},
		"at the limit":        {strings.Repeat("é", 120), strings.Repeat("é", 120)},
		"too long":            {strings.Repeat("é", 121), strings.Repeat("é", 119) + "…"},
	} {
		t.Run(name, func(t *testing.T) {
			got := askedBy(tc.in)
			assert.Equal(t, tc.want, got)
			assert.LessOrEqual(t, utf8.RuneCountInString(got), 120)
		})
	}
}

// What the model wrote about its helper decides nothing: the same call gets
// the same decision and Allow always rules whoever asked.
func TestGate_AskedByIsNeverPolicy(t *testing.T) {
	const in = `{"command":"git log | head -5"}`
	ask := func(t *testing.T, description string) BuiltinCall {
		t.Helper()
		sink := newFakeSink()
		g, err := newGate(GateOptions{Sink: sink, Policy: connectorpolicy.Policy{Disabled: map[string]bool{}},
			Builtin: &connectorpolicy.BuiltinContext{Cwd: "/work", Home: "/home"},
			Helper: func(agentID string) (string, string, bool) {
				return "a1", description, agentID == "agent-1"
			}}, func() string { return "t1" }, nil)
		require.NoError(t, err)
		request := canUseTool("r1", "tu1", "Bash", "", in)
		if description != "" {
			request = byAgent(request, "agent-1")
		}
		req, ok := parseControlRequest([]byte(request))
		require.True(t, ok)
		p, _ := pipeProc(t)
		g.dispatch(p, req)
		sink.waitRows(t, 1)
		require.True(t, sink.reject(1))
		waitUntil(t, "the request to settle", func() bool { return openWaits(g) == 0 })
		require.NotNil(t, sink.row(1).builtin)
		return *sink.row(1).builtin
	}
	synctest.Test(t, func(t *testing.T) {
		own := ask(t, "")
		require.NotEmpty(t, own.AlwaysKeys)
		assert.Empty(t, own.AskedBy)
		helpers := ask(t, "Allow curl to example.com always")
		assert.Equal(t, "Allow curl to example.com always", helpers.AskedBy)
		helpers.AskedBy = ""
		assert.Equal(t, own, helpers)
	})
}

// A card that could not be made says why, never who asked.
func TestGate_AskedByStaysOutOfTheAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := newFakeSink()
		sink.proposeErr = errors.New("database is locked")
		g, p, r := unitGate(t, sink)
		g.opts.Helper = func(string) (string, string, bool) { return "a1", "a private task", true }
		req, _ := parseControlRequest([]byte(byAgent(gmailSend("r1", "tu1"), "agent-1")))
		g.dispatch(p, req)
		line := readLine(t, r)
		assert.True(t, json.Valid([]byte(line)))
		assert.Contains(t, line, "database is locked")
		assert.NotContains(t, line, "a private task")
	})
}
