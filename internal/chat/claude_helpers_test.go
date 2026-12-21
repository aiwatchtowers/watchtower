package chat

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agentStartLines are the chat's own Agent call id, without its result.
func agentStartLines(id, description string) []string {
	input := fmt.Sprintf(`{"description":%q,"prompt":"Look at acme","subagent_type":"general-purpose"}`, description)
	return toolCallLines(id, "Agent", input, "", false)[:3]
}

// agentResultLine is the result of the Agent call id.
func agentResultLine(id, text string, isError bool) string {
	return toolCallLines(id, "Agent", "{}", text, isError)[3]
}

// taskLine is a system/task_* line of the helper id (its task is "task-"+id).
func taskLine(subtype, id string, fields map[string]any) string {
	m := map[string]any{"type": "system", "subtype": subtype, "task_id": "task-" + id, "tool_use_id": id,
		"session_id": "s1", "uuid": subtype + "-" + id}
	for k, v := range fields {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func taskStarted(id, description string) string {
	return taskLine("task_started", id, map[string]any{"task_type": "local_agent", "subagent_type": "Explore",
		"description": description, "prompt": "Look at acme"})
}

func taskEnded(id, status, summary string) string {
	return taskLine("task_notification", id, map[string]any{"status": status, "summary": summary,
		"output_file": "/tmp/acme/tasks/out.output"})
}

// helperLine is an assistant or user line of the helper parent.
func helperLine(parent, uuid, typ string, blocks ...map[string]any) string {
	m := map[string]any{"type": typ, "parent_tool_use_id": parent, "agent_id": "task-" + parent, "uuid": uuid,
		"message": map[string]any{"role": typ, "content": blocks}}
	if uuid == "" {
		delete(m, "uuid")
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func textBlock(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

func useBlock(id, name string, input any) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}
}

func resultBlock(id, text string, isError bool) map[string]any {
	return map[string]any{"type": "tool_result", "tool_use_id": id, "content": text, "is_error": isError}
}

// ofType are the events of type typ, of one helper when id is set.
func ofType(evs []Event, typ, id string) []Event {
	var out []Event
	for _, e := range evs {
		if e.Type == typ && (id == "" || e.HelperID == id) {
			out = append(out, e)
		}
	}
	return out
}

// helperEvents are every helper_* event; each must name its helper.
func helperEvents(t *testing.T, evs []Event) []Event {
	t.Helper()
	var out []Event
	for _, e := range evs {
		if strings.HasPrefix(e.Type, "helper_") {
			assert.NotEmpty(t, e.HelperID, "%s without a helper", e.Type)
			if e.Type == EventHelperText {
				assert.NotEmpty(t, e.EventKey)
			}
			out = append(out, e)
		}
	}
	return out
}

func TestClaudeTranslator_Helpers(t *testing.T) {
	evs := feedAll(t, NewClaudeTranslator(fixedTurn("t1")), readFixture(t, "claude_helpers.ndjson")...)
	const a, b = "toolu_fake01", "toolu_fake02"
	all := helperEvents(t, evs)
	for _, e := range all {
		assert.Equal(t, "t1", e.TurnID)
		assert.Contains(t, []string{a, b}, e.HelperID)
	}
	starts := ofType(evs, EventHelperStart, "")
	require.Len(t, starts, 2)
	assert.Equal(t, Event{Type: EventHelperStart, TurnID: "t1", HelperID: a, AgentID: "atask01", HelperType: "general-purpose",
		Description: "Read shipping note", Task: starts[0].Task}, starts[0])
	assert.Contains(t, starts[0].Task, "which day acme ships")
	assert.Equal(t, b, starts[1].HelperID)
	assert.Equal(t, "Read lid price", starts[1].Description)

	for id, want := range map[string]struct {
		texts, keys []string
		step, end   string
	}{
		a: {[]string{"I'll read ship.txt from the working folder and find which day Acme ships.", "Acme ships on Monday."},
			[]string{"00000000-0000-4000-8000-000000000039:0", "00000000-0000-4000-8000-000000000048:0"},
			"toolu_fake03", "Acme ships on Monday."},
		b: {[]string{"I'll read lids.txt from the working directory and then report what acme charges for a lid.",
			"Acme charges 3 dollars for a red lid, according to lids.txt."},
			[]string{"00000000-0000-4000-8000-000000000044:0", "00000000-0000-4000-8000-000000000052:0"},
			"toolu_fake04", "Acme charges 3 dollars for a red lid, according to lids.txt."},
	} {
		var texts, keys []string
		for _, e := range ofType(evs, EventHelperText, id) {
			texts, keys = append(texts, e.Text), append(keys, e.EventKey)
		}
		assert.Equal(t, want.texts, texts, "the helper's own words: no prompt, no thinking")
		assert.Equal(t, want.keys, keys)
		ts, te := ofType(evs, EventHelperToolStart, id), ofType(evs, EventHelperToolEnd, id)
		require.Len(t, ts, 1)
		require.Len(t, te, 1)
		assert.Equal(t, want.step, ts[0].ID)
		assert.Equal(t, "Read", ts[0].Name)
		assert.Contains(t, string(ts[0].Args), "file_path")
		assert.Equal(t, want.step, te[0].ID)
		require.NotNil(t, te[0].OK)
		assert.True(t, *te[0].OK)
		ends := ofType(evs, EventHelperEnd, id)
		require.Len(t, ends, 1)
		assert.Equal(t, HelperDone, ends[0].Status)
		assert.Equal(t, want.end, ends[0].Summary, "the result is the notification's summary")
		assert.Empty(t, ends[0].Error)
	}
	raw, err := json.Marshal(evs)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), ".output", "output_file is a local path")
	assert.NotContains(t, string(raw), "private thought")
	assert.Equal(t, "Acme ships on Monday, and it charges $3 for a red lid, according to the two files.", streamedText(evs))
	assert.Equal(t, StatusComplete, evs[len(evs)-1].Status)
}

// A helper's tool result was once a nameless step of the answer.
func TestChat02_HelperResultIsNotAChatStep(t *testing.T) {
	evs := feedAll(t, NewClaudeTranslator(fixedTurn("t1")), readFixture(t, "claude_helpers.ndjson")...)
	names := map[string]string{}
	for _, e := range ofType(evs, EventToolStart, "") {
		names[e.ID] = e.Name
	}
	assert.Equal(t, map[string]string{"toolu_fake01": "Agent", "toolu_fake02": "Agent"}, names)
	ends := ofType(evs, EventToolEnd, "")
	require.Len(t, ends, 2)
	for _, e := range ends {
		assert.NotEmpty(t, names[e.ID], "a tool_end with no named step")
	}
}

// A helper's line ahead of task_started starts it under what its Agent call
// says; task_started fills it in, and nothing after that takes it back.
func TestClaudeTranslator_HelperLineBeforeStart(t *testing.T) {
	tr := NewClaudeTranslator(fixedTurn("t1"))
	lines := agentStartLines("a1", "Find the lids")
	evs := feedAll(t, tr, append(lines, helperLine("a1", "u1", "assistant", textBlock("Looking.")))...)
	evs = helperEvents(t, evs)
	require.Equal(t, []string{EventHelperStart, EventHelperText}, types(evs))
	assert.Equal(t, "Helper", evs[0].HelperType)
	assert.Equal(t, "Find the lids", evs[0].Description)
	id, desc, ok := tr.HelperByAgent("task-a1")
	assert.True(t, ok, "the line itself names the agent")
	assert.Equal(t, "a1 Find the lids", id+" "+desc)

	evs = feedAll(t, tr, taskStarted("a1", "Find every lid"))
	require.Equal(t, []string{EventHelperStart}, types(evs))
	assert.Equal(t, "Explore", evs[0].HelperType)
	assert.Equal(t, "Find every lid", evs[0].Description)
	assert.Equal(t, "task-a1", evs[0].AgentID)
	assert.Equal(t, "Look at acme", evs[0].Task)

	evs = feedAll(t, tr, helperLine("a1", "u2", "assistant", textBlock("Still looking.")), taskStarted("a1", "Find every lid"),
		taskLine("task_started", "a1", map[string]any{"task_type": "local_agent"}))
	for _, e := range ofType(evs, EventHelperStart, "") {
		assert.Equal(t, "Explore", e.HelperType, "never announced under a lesser name again")
		assert.Equal(t, "Find every lid", e.Description)
	}
	_, desc, _ = tr.HelperByAgent("task-a1")
	assert.Equal(t, "Find every lid", desc)
	_, _, ok = tr.HelperByAgent("task-other")
	assert.False(t, ok)
	_, _, ok = tr.HelperByAgent("")
	assert.False(t, ok)
}

// A task that is no helper (a command in the background) starts none.
func TestClaudeTranslator_OtherTasksAreNoHelpers(t *testing.T) {
	lines := append(toolCallLines("b1", "Bash", `{"command":"make"}`, "", false)[:3],
		taskLine("task_started", "b1", map[string]any{"task_type": "local_bash", "description": "make"}),
		taskEnded("b1", "completed", "done"), lnResultOK)
	assert.Empty(t, helperEvents(t, feedAll(t, NewClaudeTranslator(fixedTurn("t1")), lines...)))
}

// A line without a uuid still gets a key, its own in the helper.
func TestClaudeTranslator_HelperKeysWithoutUUID(t *testing.T) {
	evs := feedAll(t, NewClaudeTranslator(fixedTurn("t1")), taskStarted("a1", "x"),
		helperLine("a1", "", "assistant", textBlock("one"), textBlock("two")), helperLine("a1", "", "assistant", textBlock("three")),
		helperLine("a1", "u9", "assistant", map[string]any{"type": "thinking", "thinking": "hm"}, textBlock("four")))
	keys := map[string]bool{}
	for _, e := range ofType(helperEvents(t, evs), EventHelperText, "a1") {
		keys[e.EventKey] = true
	}
	assert.Len(t, keys, 4)
	assert.True(t, keys["u9:1"], "the block's own index: %v", keys)
}

// handBack is an Agent call's result as the CLI frames it.
const handBack = "  <tools-used-before-summary>Read</tools-used-before-summary>\n  \n[Subagent hand-back] The text below is " +
	"the final report of a subagent. The report follows:\n  Three lids.\n    One is red.\n\n  agentId: none\n" +
	"agentId: atask01\n<usage>subagent_tokens: 100\ntool_uses: 1\nduration_ms: 100</usage>"

func TestClaudeTranslator_HelperResultFallback(t *testing.T) {
	said := helperLine("a1", "u1", "assistant", textBlock("Three lids."))
	for name, tc := range map[string]struct {
		lines             []string
		status, res, errs string
	}{
		"summary":                                {[]string{said, taskEnded("a1", "completed", "Final."), agentResultLine("a1", "raw", false)}, HelperDone, "Final.", ""},
		"last text":                              {[]string{said, taskEnded("a1", "completed", ""), agentResultLine("a1", "raw", false)}, HelperDone, "Three lids.", ""},
		"the call's result":                      {[]string{taskEnded("a1", "completed", ""), agentResultLine("a1", "raw", false)}, HelperDone, "raw", ""},
		"no result at all":                       {[]string{taskEnded("a1", "completed", ""), lnResultOK}, HelperDone, "", ""},
		"no notification":                        {[]string{said, agentResultLine("a1", "raw", false)}, HelperDone, "Three lids.", ""},
		"the call failed":                        {[]string{said, agentResultLine("a1", "API error", true)}, HelperFailed, "Three lids.", "API error"},
		"the helper failed":                      {[]string{said, taskEnded("a1", "failed", "API error")}, HelperFailed, "Three lids.", "API error"},
		"failed, no reason":                      {[]string{taskEnded("a1", "failed", "")}, HelperFailed, "", "the helper failed"},
		"stopped by the chat":                    {[]string{said, taskEnded("a1", "stopped", "")}, HelperStopped, "Three lids.", ""},
		"the call's report":                      {[]string{taskEnded("a1", "completed", ""), agentResultLine("a1", handBack, false)}, HelperDone, "Three lids.\n  One is red.\n\nagentId: none", ""},
		"a report cut to its trailer":            {[]string{agentResultLine("a1", "Three lids.\nagentId: atask01\n<usage>subagent_tokens: 100\ntool_uses: 1\nduration_ms: 100</usage>", false)}, HelperDone, "Three lids.", ""},
		"a trailer without a duration":           {[]string{agentResultLine("a1", "Three lids.\nagentId: atask01\n<usage>subagent_tokens: 100\ntool_uses: 1</usage>", false)}, HelperDone, "Three lids.", ""},
		"a usage block with no agent line":       {[]string{agentResultLine("a1", "Three lids.\n<usage>subagent_tokens: 100\ntool_uses: 1</usage>", false)}, HelperDone, "Three lids.\n<usage>subagent_tokens: 100\ntool_uses: 1</usage>", ""},
		"a report's own agent line":              {[]string{agentResultLine("a1", "Three lids.\nagentId: none", false)}, HelperDone, "Three lids.\nagentId: none", ""},
		"a report's own usage block":             {[]string{agentResultLine("a1", "Run it so:\n<usage>lids --red</usage>", false)}, HelperDone, "Run it so:\n<usage>lids --red</usage>", ""},
		"a report's own line before the trailer": {[]string{agentResultLine("a1", "Three lids.\nagentId: none\nagentId: atask01\n<usage>subagent_tokens: 100\ntool_uses: 1\nduration_ms: 100</usage>", false)}, HelperDone, "Three lids.\nagentId: none", ""},
		"a report that says usage":               {[]string{agentResultLine("a1", "Write <usage> first", false)}, HelperDone, "Write <usage> first", ""},
		"unknown status":                         {[]string{taskEnded("a1", "exploded", "")}, HelperFailed, "", "the helper failed"},
	} {
		t.Run(name, func(t *testing.T) {
			lines := append(append(agentStartLines("a1", "x"), taskStarted("a1", "x")), tc.lines...)
			ends := ofType(feedAll(t, NewClaudeTranslator(fixedTurn("t1")), lines...), EventHelperEnd, "a1")
			require.Len(t, ends, 1, "one end")
			assert.Equal(t, []string{tc.status, tc.res, tc.errs}, []string{ends[0].Status, ends[0].Summary, ends[0].Error})
		})
	}
}

// An old CLI may still run a helper in the background: the launch notice is
// its call's result, not its own.
func TestClaudeTranslator_BackgroundHelperOutlivesItsCall(t *testing.T) {
	started := taskLine("task_started", "a1", map[string]any{"task_type": "local_agent", "is_backgrounded": true})
	unmarked := taskLine("task_started", "a1", map[string]any{"task_type": "local_agent"})
	for name, lines := range map[string][]string{
		"marked":   {started, agentResultLine("a1", "Async agent launched", false)},
		"unmarked": {unmarked, agentResultLine("a1", "\n  Async agent launched successfully.", false)},
	} {
		t.Run(name, func(t *testing.T) {
			tr := NewClaudeTranslator(fixedTurn("t1"))
			assert.Empty(t, ofType(feedAll(t, tr, append(agentStartLines("a1", "x"), lines...)...), EventHelperEnd, ""))
			evs := feedAll(t, tr, taskEnded("a1", "completed", "Found."))
			require.Equal(t, []string{EventHelperEnd}, types(evs))
			assert.Equal(t, "Found.", evs[0].Summary)
		})
	}
}

// A step's result that comes after its helper's end still ends the step, once;
// the helper stays ended, and a call it never started ends nothing.
func TestClaudeTranslator_ResultAfterTheHelpersEnd(t *testing.T) {
	tr := NewClaudeTranslator(fixedTurn("t1"))
	feedAll(t, tr, append(agentStartLines("a1", "x"), taskStarted("a1", "x"),
		helperLine("a1", "u1", "assistant", useBlock("r1", "Read", map[string]any{"file_path": "/tmp/acme/a.txt"})),
		taskEnded("a1", "failed", "no access"))...)
	evs := feedAll(t, tr, helperLine("a1", "u2", "user", resultBlock("r1", "three lines", false)))
	require.Equal(t, []string{EventHelperToolEnd}, types(evs))
	assert.Equal(t, []any{"a1", "r1", true}, []any{evs[0].HelperID, evs[0].ID, *evs[0].OK})
	for name, line := range map[string]string{
		"twice":   helperLine("a1", "u3", "user", resultBlock("r1", "again", false)),
		"unknown": helperLine("a1", "u4", "user", resultBlock("r9", "what", false)),
		"text":    helperLine("a1", "u5", "assistant", textBlock("late"), useBlock("r2", "Read", map[string]any{})),
	} {
		assert.Empty(t, feedAll(t, tr, line), name)
	}
	assert.Empty(t, ofType(feedAll(t, tr, taskEnded("a1", "completed", "late")), EventHelperEnd, ""))
}

// A turn that ended by itself fails a helper without an end; an interrupted
// one leaves it to the store, which knows whether the owner pressed Stop —
// the CLI's own "stopped" notice on an interrupt included.
func TestClaudeTranslator_TurnEndClosesHelpers(t *testing.T) {
	const interrupted = `{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"s1"}`
	start := append(agentStartLines("a1", "x"), taskStarted("a1", "x"),
		helperLine("a1", "u1", "assistant", useBlock("r1", "Read", map[string]any{})))
	for name, result := range map[string]string{"complete": lnResultOK, "failed": interrupted} {
		t.Run(name, func(t *testing.T) {
			evs := feedAll(t, NewClaudeTranslator(fixedTurn("t1")), append(start[:len(start):len(start)], result)...)
			ends := ofType(evs, EventHelperEnd, "a1")
			require.Len(t, ends, 1)
			assert.Equal(t, HelperFailed, ends[0].Status)
			assert.Equal(t, "the helper did not finish", ends[0].Error)
			assert.True(t, isTerminal(evs[len(evs)-1]), "the turn's end comes last")
		})
	}
	t.Run("interrupted", func(t *testing.T) {
		tr := NewClaudeTranslator(fixedTurn("t1"))
		feedAll(t, tr, start...)
		tr.MarkInterrupted()
		evs := feedAll(t, tr, taskEnded("a1", "stopped", ""), agentResultLine("a1", "interrupted by the user", true), interrupted)
		assert.Empty(t, ofType(evs, EventHelperEnd, ""))
		assert.Equal(t, StatusInterrupted, evs[len(evs)-1].Status)
	})
	t.Run("interrupted, with texts dropped since the last event", func(t *testing.T) {
		tr := NewClaudeTranslator(fixedTurn("t1"))
		feedAll(t, tr, taskStarted("a1", "x"), helperLine("a1", "u1", "assistant", textBlock(strings.Repeat("a", maxHelperText))),
			helperLine("a1", "u2", "assistant", textBlock("b")), helperLine("a1", "u3", "assistant", textBlock("c")))
		tr.MarkInterrupted()
		evs := feedAll(t, tr, interrupted)
		require.Equal(t, []string{EventHelperStart, EventUsage, EventTurnDone}, types(evs), "the start again: the store keeps the highest count")
		assert.Equal(t, 2, evs[0].Dropped)
		assert.Equal(t, "Explore", evs[0].HelperType)
	})
	t.Run("a finished helper of an interrupted turn", func(t *testing.T) {
		tr := NewClaudeTranslator(fixedTurn("t1"))
		feedAll(t, tr, start...)
		tr.MarkInterrupted()
		ends := ofType(feedAll(t, tr, taskEnded("a1", "completed", "Found."), interrupted), EventHelperEnd, "a1")
		require.Len(t, ends, 1)
		assert.Equal(t, HelperDone, ends[0].Status)
	})
	t.Run("a skipped line ends the open steps", func(t *testing.T) {
		tr := NewClaudeTranslator(fixedTurn("t1"))
		feedAll(t, tr, start...)
		tr.MarkLineSkipped()
		f, err := tr.feed([]byte(lnResultOK))
		require.NoError(t, err)
		ends := ofType(f.events, EventHelperToolEnd, "a1")
		require.Len(t, ends, 1)
		assert.Equal(t, "r1", ends[0].ID)
		require.NotNil(t, ends[0].OK)
		assert.False(t, *ends[0].OK)
		assert.Equal(t, lostResultSummary, ends[0].Summary)
		assert.ElementsMatch(t, []string{"a1", "r1"}, f.lost, "the gate lets go of the helper's call too")
	})
}

// A line of an earlier turn's helper never lands in a later answer, nor does
// a helper it starts.
func TestClaudeTranslator_LateHelperLinesAreIgnored(t *testing.T) {
	for name, over := range map[string]func(*testing.T, *ClaudeTranslator){
		"the turn ended": func(t *testing.T, tr *ClaudeTranslator) { feedAll(t, tr, lnResultOK) },
		"the child died": func(_ *testing.T, tr *ClaudeTranslator) { tr.startTurn() },
	} {
		t.Run(name, func(t *testing.T) {
			turn := "t1"
			tr := NewClaudeTranslator(func() string { return turn })
			feedAll(t, tr, append(agentStartLines("a1", "x"), taskStarted("a1", "x"))...)
			over(t, tr)
			turn = "t2"
			f, err := tr.feed([]byte(helperLine("a1", "u2", "user", resultBlock("r1", "late", false))))
			require.NoError(t, err)
			assert.Empty(t, f.events)
			assert.Len(t, f.results, 1, "the gate still hears of a call it let run")
			assert.Empty(t, feedAll(t, tr, helperLine("a1", "u3", "assistant", textBlock("late"), useBlock("a2", "Agent", map[string]any{})),
				taskStarted("a2", "late"), taskEnded("a1", "completed", "late"), helperLine("a2", "u4", "assistant", textBlock("late"))))
			_, _, ok := tr.HelperByAgent("task-a1")
			assert.False(t, ok)
		})
	}
}

func TestClaudeTranslator_AgentCallFailedBeforeStart(t *testing.T) {
	lines := append(agentStartLines("a1", "x"), agentResultLine("a1", "Agent type 'x' not found", true), lnResultOK)
	evs := feedAll(t, NewClaudeTranslator(fixedTurn("t1")), lines...)
	assert.Empty(t, helperEvents(t, evs))
	ends := ofType(evs, EventToolEnd, "")
	require.Len(t, ends, 1)
	assert.Equal(t, "a1", ends[0].ID)
	assert.False(t, *ends[0].OK)
}

// A helper's helper is listed beside it; its Agent call is a step of the
// helper that made it.
func TestClaudeTranslator_NestedHelper(t *testing.T) {
	nested := taskLine("task_started", "a2", map[string]any{"task_type": "local_agent", "subagent_type": "Explore",
		"description": "Count lids", "parent_tool_use_id": "a1"})
	lines := append(agentStartLines("a1", "Find lids"), taskStarted("a1", "Find lids"),
		helperLine("a1", "u1", "assistant", useBlock("a2", "Agent", map[string]any{"description": "Count lids"})),
		nested, helperLine("a2", "u2", "assistant", textBlock("Seven.")), taskEnded("a2", "completed", "Seven."),
		helperLine("a1", "u3", "user", resultBlock("a2", "Seven.", false)), taskEnded("a1", "completed", "Seven lids."))
	evs := feedAll(t, NewClaudeTranslator(fixedTurn("t1")), lines...)
	starts := ofType(helperEvents(t, evs), EventHelperStart, "")
	require.Len(t, starts, 2)
	assert.Equal(t, "a2 Count lids", starts[1].HelperID+" "+starts[1].Description)
	steps := ofType(evs, EventHelperToolStart, "")
	require.Len(t, steps, 1)
	assert.Equal(t, "a1 a2", steps[0].HelperID+" "+steps[0].ID)
	require.Len(t, ofType(evs, EventHelperToolEnd, "a1"), 1)
	assert.Equal(t, "Seven.", ofType(evs, EventHelperEnd, "a2")[0].Summary)
	assert.Equal(t, "Seven lids.", ofType(evs, EventHelperEnd, "a1")[0].Summary)
	assert.Empty(t, ofType(evs, EventToolEnd, ""))
}

// BEHAVIOR LIVE-01 — a helper's Slack connector step carries the name a step
// of the chat carries, so the store marks the conversation by it.
func TestLIVE01_HelperSlackStepKeepsItsName(t *testing.T) {
	const raw = "mcp__claude_ai_Slack__slack_search_public"
	own := feedAll(t, NewClaudeTranslator(fixedTurn("t1")), toolCallLines("s1", raw, "{}", "ok", false)...)
	lines := []string{taskStarted("a1", "x"), helperLine("a1", "u1", "assistant", useBlock("s1", raw, map[string]any{}))}
	evs := ofType(feedAll(t, NewClaudeTranslator(fixedTurn("t1")), lines...), EventHelperToolStart, "a1")
	require.Len(t, evs, 1)
	assert.Equal(t, own[0].Name, evs[0].Name)
	assert.Equal(t, "claude_ai_Slack:slack_search_public", evs[0].Name)
}

// The CLI's own plumbing is no step; a helper's publishing is not the
// session's (the gate's own-page rule sees no new link).
func TestClaudeTranslator_HelperPlumbingAndLinks(t *testing.T) {
	tr := NewClaudeTranslator(fixedTurn("t1"))
	feedAll(t, tr, taskStarted("a1", "x"))
	assert.Empty(t, feedAll(t, tr, helperLine("a1", "u1", "assistant", useBlock("ts", "ToolSearch", map[string]any{})),
		helperLine("a1", "u2", "user", resultBlock("ts", "loaded", false))))
	feedAll(t, tr, helperLine("a1", "u3", "assistant", useBlock("p1", "Artifact", map[string]any{"action": "publish", "title": "Lids"})))
	f, err := tr.feed([]byte(helperLine("a1", "u4", "user", resultBlock("p1", "https://claude.ai/artifact/PrbbeQQQQQQQQQQQQQQQQQ", false))))
	require.NoError(t, err)
	require.Len(t, f.events, 1)
	assert.Equal(t, SourceKindPublished, f.events[0].Sources[0].Kind)
	require.Len(t, f.results, 1)
	assert.Empty(t, f.results[0].newLink)
}

func TestClaudeTranslator_HelperLimits(t *testing.T) {
	begin := func(t *testing.T) *ClaudeTranslator {
		tr := NewClaudeTranslator(fixedTurn("t1"))
		feedAll(t, tr, taskStarted("a1", "x"))
		return tr
	}
	say := func(t *testing.T, tr *ClaudeTranslator, n int, s string) []Event {
		return feedAll(t, tr, helperLine("a1", fmt.Sprintf("u%d", n), "assistant", textBlock(s)))
	}
	end := func(t *testing.T, tr *ClaudeTranslator, summary string) Event {
		return ofType(feedAll(t, tr, taskEnded("a1", "completed", summary)), EventHelperEnd, "a1")[0]
	}
	link := "https://claude.ai/artifact/PrbbeQQQQQQQQQQQQQQQQQ"
	overLimitTool := func(t *testing.T, tr *ClaudeTranslator, dropped int) {
		evs := feedAll(t, tr, helperLine("a1", "x1", "assistant", useBlock("p1", "Artifact", map[string]any{"title": "Lids"})),
			helperLine("a1", "x2", "user", resultBlock("p1", link, false)))
		require.Equal(t, []string{EventHelperToolStart, EventHelperToolEnd}, types(evs))
		assert.Equal(t, "Artifact", evs[0].Name)
		assert.Empty(t, evs[0].Args)
		assert.True(t, evs[0].DroppedStep && evs[1].DroppedStep)
		require.Len(t, evs[1].Sources, 1)
		assert.Equal(t, link, evs[1].Sources[0].URL)
		assert.Equal(t, dropped, evs[1].Dropped)
	}
	t.Run("events", func(t *testing.T) {
		tr := begin(t)
		feedAll(t, tr, helperLine("a1", "u0", "assistant", useBlock("r1", "Read", map[string]any{"file_path": "a"})))
		for i := 1; i < maxHelperEvents; i++ {
			require.Len(t, say(t, tr, i, "."), 1, "text %d", i)
		}
		assert.Empty(t, say(t, tr, maxHelperEvents, "one too many"))
		overLimitTool(t, tr, 2)
		evs := feedAll(t, tr, helperLine("a1", "e1", "user", resultBlock("r1", "ok", false)))
		require.Len(t, evs, 1)
		assert.False(t, evs[0].DroppedStep, "a step started within the limit gets its end")
		e := end(t, tr, "")
		assert.Equal(t, 2, e.Dropped)
		assert.Equal(t, "one too many", e.Summary, "the result is the last text, kept or not")
	})
	t.Run("text", func(t *testing.T) {
		tr := begin(t)
		require.Len(t, say(t, tr, 1, strings.Repeat("a", maxHelperText-2)), 1)
		require.Len(t, say(t, tr, 2, "bb"), 1, "exactly the limit passes")
		overLimitTool(t, tr, 1) // nothing is left for a call's arguments
		assert.Equal(t, 1, end(t, tr, "ok").Dropped)
	})
	t.Run("text cut before a letter", func(t *testing.T) {
		tr := begin(t)
		evs := say(t, tr, 1, strings.Repeat("a", maxHelperText-1)+"é")
		require.Len(t, evs, 1)
		assert.Len(t, evs[0].Text, maxHelperText-1)
		assert.True(t, utf8.ValidString(evs[0].Text))
		assert.Equal(t, 1, evs[0].Dropped)
		assert.Empty(t, say(t, tr, 2, "x"), "nothing after the cut")
		overLimitTool(t, tr, 3)
	})
	t.Run("task and result", func(t *testing.T) {
		long := strings.Repeat("a", maxHelperTask-1) + "é"
		tr := NewClaudeTranslator(fixedTurn("t1"))
		evs := feedAll(t, tr, taskLine("task_started", "a1", map[string]any{"task_type": "local_agent", "prompt": long}))
		for _, s := range []string{evs[0].Task, end(t, tr, long).Summary} {
			assert.Len(t, s, maxHelperTask-1)
			assert.True(t, utf8.ValidString(s))
		}
	})
}

// helperGateFake is a chat whose helper's call waits for the owner.
func helperGateFake(t *testing.T) *gateFixture {
	fx := gateFake(t, gmailSend("r1", "tu1"))
	fx.opts.Env = append(fx.opts.Env, "FAKE_GATE_HELPER=yes")
	return fx
}

// The owner's Stop denies the helper's waiting call first, and the CLI
// reports the helper failed before the interrupt reaches it: still no
// helper_end, the store ends the helper. The next turn is its own.
func TestClaudeBackend_StopWhileAHelperWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := helperGateFake(t)
		b := NewClaudeBackend(fx.opts).(*claudeBackend)
		// The CLI answers the deny while the Stop still waits for the calls.
		b.gate.haltedHook = synctest.Wait
		written := make(chan struct{})
		b.writeInterrupt = func(p *claudeProc, line []byte) error {
			defer close(written)
			return p.write(line)
		}
		_, err := b.Start(t.Context())
		require.NoError(t, err)
		t.Cleanup(func() { _ = b.Close() })
		waiting := make(chan struct{})
		turn := func(id string) <-chan []Event {
			out := make(chan []Event, 1)
			go func() {
				var evs []Event
				assert.NoError(t, b.Turn(t.Context(), Command{TurnID: id, Text: "send"}, func(e Event) {
					if evs = append(evs, e); e.Type == EventHelperToolWait {
						close(waiting)
					}
				}))
				out <- evs
			}()
			return out
		}
		first := turn("t1")
		<-waiting
		synctest.Wait()
		require.NoError(t, b.Cancel())
		evs := <-first
		assert.Len(t, ofType(evs, EventHelperStart, "a1"), 1)
		assert.Empty(t, ofType(evs, EventToolWait, ""), "nothing waits in the answer itself")
		assert.Empty(t, ofType(evs, EventHelperEnd, ""))
		assert.Equal(t, StatusInterrupted, evs[len(evs)-1].Status)

		evs = <-turn("t2")
		assert.Equal(t, EventError, evs[len(evs)-1].Type, "t2 failed by itself")
		<-written
		stdin := readStdin(t, fx)
		deny, interrupt := strings.Index(stdin, `"behavior":"deny"`), strings.Index(stdin, `"subtype":"interrupt"`)
		assert.True(t, deny >= 0 && interrupt > deny, "the interrupt is written after the deny")
	})
}

// A Stop that lands when the turn has just ended by itself marks nothing in
// the next turn.
func TestClaudeBackend_StopAtTheTurnsEndStaysInIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		opts, _ := fakeClaude(t, "error_always")
		b := NewClaudeBackend(opts).(*claudeBackend)
		_, err := b.Start(t.Context())
		require.NoError(t, err)
		t.Cleanup(func() { _ = b.Close() })
		turn := func(id string, stop bool) (last Event) {
			require.NoError(t, b.Turn(t.Context(), Command{TurnID: id, Text: "x"}, func(e Event) {
				if last = e; stop && isTerminal(e) {
					require.NoError(t, b.Cancel())
					assert.True(t, b.tr.interrupted, "the Stop came in time to be marked")
				}
			}))
			return last
		}
		assert.Equal(t, EventError, turn("t1", true).Type)
		assert.Equal(t, EventError, turn("t2", false).Type)

		require.NoError(t, b.Cancel())
		assert.False(t, b.tr.interrupted, "no turn at the child, nothing to mark")
	})
}

// A Stop still letting the waiting calls go holds the next turn back: it
// must not stop that turn's calls.
func TestClaudeBackend_LateHaltStaysInItsTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t)
		b := NewClaudeBackend(fx.opts).(*claudeBackend)
		_, err := b.Start(t.Context())
		require.NoError(t, err)
		t.Cleanup(func() { _ = b.Close() })
		written := make(chan struct{})
		b.proc.interruptDone = written // a Stop of the last turn, still at work
		done := make(chan error, 1)
		go func() { done <- b.Turn(t.Context(), Command{TurnID: "t2", Text: "x"}, func(Event) {}) }()
		synctest.Wait()
		b.gate.halt(false)
		close(written)
		require.NoError(t, <-done)
		b.gate.mu.Lock()
		defer b.gate.mu.Unlock()
		assert.False(t, b.gate.halted)
	})
}
