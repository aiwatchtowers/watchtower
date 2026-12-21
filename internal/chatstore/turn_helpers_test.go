package chatstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/db"
)

const (
	allHelpers      = `SELECT * FROM chat_turn_helpers ORDER BY id`
	allHelperEvents = `SELECT * FROM chat_turn_helper_events ORDER BY id`
	helperSlackStep = "claude_ai_Slack:slack_read_thread"
)

func helperEv(typ, turn, helper string) chat.Event {
	e := ev(typ, turn)
	e.HelperID = helper
	return e
}

func helperText(turn, helper, key, text string) chat.Event {
	e := helperEv(chat.EventHelperText, turn, helper)
	e.EventKey, e.Text = key, text
	return e
}

func helperTool(turn, helper, id, name string) chat.Event {
	e := helperEv(chat.EventHelperToolStart, turn, helper)
	e.ID, e.Name = id, name
	return e
}

func helperToolEnd(turn, helper, id string, ok bool, summary string, sources ...chat.Source) chat.Event {
	e := helperEv(chat.EventHelperToolEnd, turn, helper)
	e.ID, e.OK, e.Summary, e.Sources = id, &ok, summary, sources
	return e
}

func helperWait(turn, helper, id string) chat.Event {
	e := helperEv(chat.EventHelperToolWait, turn, helper)
	e.ID, e.ActionID, e.Message = id, 41, chat.ToolWaitMessage
	return e
}

func helperStart(turn, helper string) chat.Event {
	e := helperEv(chat.EventHelperStart, turn, helper)
	e.AgentID, e.HelperType, e.Description, e.Task = "agent-"+helper, "Explore", "Read the acme notes", "Find the acme dates"
	return e
}

func helperEnd(turn, helper, status, result, failure string) chat.Event {
	e := helperEv(chat.EventHelperEnd, turn, helper)
	e.Status, e.Summary, e.Error = status, result, failure
	return e
}

func applyAll(t *testing.T, turn *Turn, events ...chat.Event) {
	t.Helper()
	for _, e := range events {
		require.NoError(t, turn.Apply(e), e.Type)
	}
}

type helperRow struct {
	Seq                                              int
	AgentID, Type, Description, Task, Status, Result string
	Error                                            string
	Dropped                                          int
	ExtraSources                                     string
	UsedLiveSlack                                    bool
	StartedAt                                        float64
	EndedAt                                          sql.NullFloat64
}

func readHelper(t *testing.T, d *db.DB, message int64, tool string) helperRow {
	t.Helper()
	var h helperRow
	require.NoError(t, d.QueryRow(`SELECT seq, agent_id, type, description, task, status, result, error, dropped,
		extra_sources_json, used_live_slack, started_at, ended_at FROM chat_turn_helpers WHERE message_id = ? AND tool_id = ?`,
		message, tool).Scan(&h.Seq, &h.AgentID, &h.Type, &h.Description, &h.Task, &h.Status, &h.Result, &h.Error, &h.Dropped,
		&h.ExtraSources, &h.UsedLiveSlack, &h.StartedAt, &h.EndedAt))
	return h
}

type helperEventRow struct {
	Seq                            int
	Key, Kind, Text, Name, Summary string
	OK                             sql.NullBool
	Waiting                        bool
	EndedAt                        sql.NullFloat64
}

func readHelperEvents(t *testing.T, d *db.DB, message int64, tool string) []helperEventRow {
	t.Helper()
	rows, err := d.Query(`SELECT e.seq, e.event_key, e.kind, e.text, e.name, e.summary, e.ok, e.waiting, e.ended_at
		FROM chat_turn_helper_events e JOIN chat_turn_helpers h ON h.id = e.helper_id
		WHERE h.message_id = ? AND h.tool_id = ? ORDER BY e.seq`, message, tool)
	require.NoError(t, err)
	defer rows.Close()
	var out []helperEventRow
	for rows.Next() {
		var r helperEventRow
		require.NoError(t, rows.Scan(&r.Seq, &r.Key, &r.Kind, &r.Text, &r.Name, &r.Summary, &r.OK, &r.Waiting, &r.EndedAt))
		out = append(out, r)
	}
	require.NoError(t, rows.Err())
	return out
}

func sourceList(t *testing.T, raw string) []chat.Source {
	t.Helper()
	var out []chat.Source
	require.NoError(t, json.Unmarshal([]byte(raw), &out))
	return out
}

func endedAt(clock *fakeClock) sql.NullFloat64 {
	return sql.NullFloat64{Float64: seconds(clock.now()), Valid: true}
}

// TestTurn_HelperEventBeforeStart: an event of a helper nobody announced is
// not lost; the start that comes later fills its row in place.
func TestTurn_HelperEventBeforeStart(t *testing.T) {
	d, s, clock := newStore(t)
	st := send(t, s, newConversation(t, d), "q")
	turn := s.Turn(st)
	began := seconds(clock.now())
	applyAll(t, turn, helperText(st.TurnID, "h1", "u1:0", "Reading"))
	assert.Equal(t, helperRow{Type: "Helper", Status: "running", ExtraSources: "[]", StartedAt: began},
		readHelper(t, d, st.AssistantMessageID, "h1"))

	clock.advance(time.Second)
	applyAll(t, turn, helperText(st.TurnID, "h2", "u2:0", "Other"), helperStart(st.TurnID, "h1"))
	assert.Equal(t, helperRow{AgentID: "agent-h1", Type: "Explore", Description: "Read the acme notes", Task: "Find the acme dates",
		Status: "running", ExtraSources: "[]", StartedAt: began}, readHelper(t, d, st.AssistantMessageID, "h1"))
	assert.Equal(t, 1, readHelper(t, d, st.AssistantMessageID, "h2").Seq)
	events := readHelperEvents(t, d, st.AssistantMessageID, "h1")
	require.Len(t, events, 1)
	assert.Equal(t, helperEventRow{Key: "u1:0", Kind: "text", Text: "Reading"}, events[0])
}

// TestTurn_HelperEventsOutOfOrder: a tool's end or wait before its start is
// still a step (CHAT-02), and the start that follows names it without
// opening it again.
func TestTurn_HelperEventsOutOfOrder(t *testing.T) {
	d, s, clock := newStore(t)
	st := send(t, s, newConversation(t, d), "q")
	turn := s.Turn(st)
	applyAll(t, turn, helperToolEnd(st.TurnID, "h1", "a", false, "no access"), helperWait(st.TurnID, "h1", "b"))
	ended := endedAt(clock)
	clock.advance(time.Second)
	applyAll(t, turn, helperTool(st.TurnID, "h1", "a", "search_knowledge"), helperTool(st.TurnID, "h1", "b", "list_targets"),
		helperWait(st.TurnID, "h1", "a"))
	assert.Equal(t, []helperEventRow{
		{Key: "a", Kind: "tool", Name: "search_knowledge", Summary: "no access", OK: sql.NullBool{Valid: true}, EndedAt: ended},
		{Seq: 1, Key: "b", Kind: "tool", Name: "list_targets", Waiting: true},
	}, readHelperEvents(t, d, st.AssistantMessageID, "h1"))
}

// TestTurn_HelperEventsTwiceAreOneRow: after a hub restart the running turn
// is replayed from its start through a new Turn. Nothing stored changes, and
// the events the first engine never saw are added.
func TestTurn_HelperEventsTwiceAreOneRow(t *testing.T) {
	d, s, clock := newStore(t)
	st := send(t, s, newConversation(t, d), "q")
	dropped := func(e chat.Event, n int, step bool) chat.Event {
		e.Dropped, e.DroppedStep = n, step
		return e
	}
	many := make([]chat.Source, 0, 250)
	for i := range 250 {
		many = append(many, chat.Source{Kind: "slack", Title: "t", URL: fmt.Sprintf("https://example.com/%d", i), Ref: "r"})
	}
	events := []chat.Event{
		helperStart(st.TurnID, "h1"),
		helperStart(st.TurnID, "h2"),
		helperText(st.TurnID, "h1", "u1:0", "First"),
		helperText(st.TurnID, "h2", "u2:0", "Second"),
		helperTool(st.TurnID, "h1", "a", "search_knowledge"),
		helperWait(st.TurnID, "h1", "a"),
		helperToolEnd(st.TurnID, "h1", "a", true, "3 hits", chat.Source{Kind: "jira", Title: "x", Ref: "ACME-1"}),
		helperTool(st.TurnID, "h2", "open", "list_targets"),
		dropped(helperTool(st.TurnID, "h1", "over", "search_knowledge"), 3, true),
		dropped(helperToolEnd(st.TurnID, "h1", "over", true, "", append(many[:2:2], many[0])...), 4, true),
		dropped(helperToolEnd(st.TurnID, "h1", "over2", true, "", many...), 5, true),
		helperEnd(st.TurnID, "h1", chat.HelperDone, "The dates", ""),
	}
	applyAll(t, s.Turn(st), events...)
	helpers, rows := rowsOf(t, d, allHelpers), rowsOf(t, d, allHelperEvents)
	require.Len(t, helpers, 2)
	require.Len(t, rows, 4)
	h1 := readHelper(t, d, st.AssistantMessageID, "h1")
	assert.Equal(t, 5, h1.Dropped, "the highest count")
	sources := sourceList(t, h1.ExtraSources)
	require.Len(t, sources, 200)
	assert.Equal(t, many[:200], sources, "in the order found, no repeats")

	clock.advance(time.Minute)
	replayed := s.Turn(st)
	applyAll(t, replayed, events...)
	assert.Equal(t, helpers, rowsOf(t, d, allHelpers))
	assert.Equal(t, rows, rowsOf(t, d, allHelperEvents))

	applyAll(t, replayed, helperToolEnd(st.TurnID, "h2", "open", true, "done"))
	got := readHelperEvents(t, d, st.AssistantMessageID, "h2")
	require.Len(t, got, 2)
	assert.Equal(t, endedAt(clock), got[1].EndedAt, "the step open at the restart ends")
}

// TestTurn_HelperClosedWinsOverLateEvent: an event that meets a helper
// already closed never reopens it. What it says is kept, a step in it is
// stored as ended.
func TestTurn_HelperClosedWinsOverLateEvent(t *testing.T) {
	d, s, clock := newStore(t)
	st := send(t, s, newConversation(t, d), "q")
	turn := s.Turn(st)
	applyAll(t, turn, helperStart(st.TurnID, "h1"), helperTool(st.TurnID, "h1", "a", "search_knowledge"),
		helperWait(st.TurnID, "h1", "a"), helperEnd(st.TurnID, "h1", chat.HelperFailed, "half", "no access"))
	closed, at := readHelper(t, d, st.AssistantMessageID, "h1"), endedAt(clock)
	assert.Equal(t, "failed", closed.Status)
	assert.Equal(t, at, closed.EndedAt)
	a := helperEventRow{Key: "a", Kind: "tool", Name: "search_knowledge", EndedAt: at}
	assert.Equal(t, []helperEventRow{a}, readHelperEvents(t, d, st.AssistantMessageID, "h1"), "its open step ended with it")

	clock.advance(time.Second)
	late := []chat.Event{
		helperText(st.TurnID, "h1", "u9:0", "Late"),
		helperWait(st.TurnID, "h1", "a"),
		helperToolEnd(st.TurnID, "h1", "a", true, "2 hits"),
		helperTool(st.TurnID, "h1", "b", "list_targets"),
		helperWait(st.TurnID, "h1", "b"),
		helperEnd(st.TurnID, "h1", chat.HelperDone, "all", ""),
		helperStart(st.TurnID, "h1"),
	}
	applyAll(t, turn, late...)
	a.Summary, a.OK = "2 hits", sql.NullBool{Bool: true, Valid: true}
	want := []helperEventRow{a, {Seq: 1, Key: "u9:0", Kind: "text", Text: "Late"},
		{Seq: 2, Key: "b", Kind: "tool", Name: "list_targets", EndedAt: endedAt(clock)}}
	assert.Equal(t, closed, readHelper(t, d, st.AssistantMessageID, "h1"))
	assert.Equal(t, want, readHelperEvents(t, d, st.AssistantMessageID, "h1"))

	// After the answer's own end its events are ignored, as a step's are.
	require.NoError(t, turn.Finalize(StatusComplete, nil))
	applyAll(t, turn, helperText(st.TurnID, "h1", "u10:0", "Too late"), helperStart(st.TurnID, "h5"))
	assert.Equal(t, want, readHelperEvents(t, d, st.AssistantMessageID, "h1"))
	assert.Len(t, rowsOf(t, d, allHelpers), 1)
}

// TestTurn_LateStepResultThroughTheTranslator: the session's own lines, a
// step's result after its helper's end: the stored step gets its outcome, the
// helper stays as it ended.
func TestTurn_LateStepResultThroughTheTranslator(t *testing.T) {
	d, s, _ := newStore(t)
	st := send(t, s, newConversation(t, d), "q")
	turn := s.Turn(st)
	tr := chat.NewClaudeTranslator(func() string { return st.TurnID })
	feed := func(lines ...string) {
		t.Helper()
		for _, l := range lines {
			evs, err := tr.Feed([]byte(l))
			require.NoError(t, err)
			applyAll(t, turn, evs...)
		}
	}
	feed(`{"type":"system","subtype":"task_started","task_id":"task-a1","tool_use_id":"a1","task_type":"local_agent","subagent_type":"Explore","description":"Read acme","prompt":"Look"}`,
		`{"type":"assistant","parent_tool_use_id":"a1","uuid":"u1","message":{"role":"assistant","content":[{"type":"tool_use","id":"r1","name":"Read","input":{"file_path":"/tmp/acme/a.txt"}}]}}`,
		`{"type":"system","subtype":"task_notification","task_id":"task-a1","tool_use_id":"a1","status":"failed","summary":"no access"}`)
	ended := readHelper(t, d, st.AssistantMessageID, "a1")
	assert.Equal(t, "failed", ended.Status)
	require.False(t, readHelperEvents(t, d, st.AssistantMessageID, "a1")[0].OK.Valid, "no outcome yet")

	feed(`{"type":"user","parent_tool_use_id":"a1","uuid":"u2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"r1","content":"three lines","is_error":false}]}}`)
	steps := readHelperEvents(t, d, st.AssistantMessageID, "a1")
	require.Len(t, steps, 1)
	assert.Equal(t, sql.NullBool{Bool: true, Valid: true}, steps[0].OK)
	assert.Equal(t, ended, readHelper(t, d, st.AssistantMessageID, "a1"))
}

// TestTurn_HelperEndUnknownStatus: a status this engine does not know is a
// failure, not a lost end.
func TestTurn_HelperEndUnknownStatus(t *testing.T) {
	d, s, _ := newStore(t)
	st := send(t, s, newConversation(t, d), "q")
	applyAll(t, s.Turn(st), helperEnd(st.TurnID, "h1", "killed", "", ""))
	assert.Equal(t, "failed", readHelper(t, d, st.AssistantMessageID, "h1").Status)
}

// TestTurn_HelperOfAnotherTurn: another turn's event is ignored.
func TestTurn_HelperOfAnotherTurn(t *testing.T) {
	d, s, _ := newStore(t)
	st := send(t, s, newConversation(t, d), "q")
	applyAll(t, s.Turn(st), helperStart("turn-other", "h1"), helperTool("turn-other", "h1", "a", helperSlackStep))
	assert.Empty(t, rowsOf(t, d, allHelpers))
	assert.False(t, liveMark(t, d, st.ConversationID).Valid)
}

// TestTurn_StopMarksHelpersStopped: the answer's end closes the helpers
// still running, in its own transaction, by how the answer ended. One that
// had ended keeps its status.
func TestTurn_StopMarksHelpersStopped(t *testing.T) {
	turnDone := func(status string) func(*Turn, string) error {
		return func(turn *Turn, id string) error {
			e := ev(chat.EventTurnDone, id)
			e.Status = status
			return turn.Apply(e)
		}
	}
	cut := func(turn *Turn, _ string) error { return turn.Finalize(StatusPartial, nil) }
	interrupted := func(turn *Turn, _ string) error {
		return turn.Finalize(StatusError, &Failure{Code: chat.CodeInterrupted})
	}
	const unfinished, chatStopped = "the helper did not finish", "the chat stopped before it finished"
	for name, tc := range map[string]struct {
		ownerStop      bool
		end            func(*Turn, string) error
		status, reason string
	}{
		"stop":          {true, turnDone(chat.StatusInterrupted), "stopped", ""},
		"stop watchdog": {true, cut, "stopped", ""},
		"interrupted":   {true, interrupted, "stopped", ""},
		// The same ends without the owner's Stop: the app or the session closed.
		"session closed":      {false, turnDone(chat.StatusInterrupted), "failed", chatStopped},
		"shutdown":            {false, cut, "failed", chatStopped},
		"interrupted unasked": {false, interrupted, "failed", chatStopped},
		"complete":            {false, turnDone(chat.StatusComplete), "failed", unfinished},
		"complete after stop": {true, turnDone(chat.StatusComplete), "failed", unfinished},
		"process died": {false, func(turn *Turn, _ string) error {
			return turn.Finalize(StatusPartial, &Failure{Code: chat.CodeSessionLost})
		}, "failed", unfinished},
		"error": {false, func(turn *Turn, id string) error {
			e := ev(chat.EventError, id)
			e.Code = chat.CodeInternal
			return turn.Apply(e)
		}, "failed", unfinished},
	} {
		t.Run(name, func(t *testing.T) {
			d, s, clock := newStore(t)
			st := send(t, s, newConversation(t, d), "q")
			turn := s.Turn(st)
			applyAll(t, turn, helperStart(st.TurnID, "h1"), helperStart(st.TurnID, "h2"), helperStart(st.TurnID, "h3"),
				helperTool(st.TurnID, "h1", "a", "search_knowledge"), helperWait(st.TurnID, "h1", "a"),
				helperEnd(st.TurnID, "h3", chat.HelperDone, "ready", ""))
			done := readHelper(t, d, st.AssistantMessageID, "h3")
			clock.advance(time.Second)
			if tc.ownerStop {
				ok, err := d.RequestChatCancel(st.ConversationID, st.TurnID, clock.now().UnixMilli())
				require.NoError(t, err)
				require.True(t, ok)
			}
			require.NoError(t, tc.end(turn, st.TurnID))
			for _, id := range []string{"h1", "h2"} {
				h := readHelper(t, d, st.AssistantMessageID, id)
				assert.Equal(t, []any{tc.status, tc.reason, endedAt(clock)}, []any{h.Status, h.Error, h.EndedAt}, id)
			}
			steps := readHelperEvents(t, d, st.AssistantMessageID, "h1")
			require.Len(t, steps, 1)
			assert.Equal(t, endedAt(clock), steps[0].EndedAt)
			assert.False(t, steps[0].Waiting)
			assert.Equal(t, done, readHelper(t, d, st.AssistantMessageID, "h3"))
		})
	}
}

// TestTurn_HelperSourcesPastLimit: a step over the limit has no row, its
// sources are kept for the answer's Sources.
func TestTurn_HelperSourcesPastLimit(t *testing.T) {
	d, s, _ := newStore(t)
	st := send(t, s, newConversation(t, d), "q")
	turn := s.Turn(st)
	link := chat.Source{Kind: "slack", Title: "x", URL: "https://example.com/1", Ref: "r"}
	noLink, sameRef := chat.Source{Kind: "jira", Title: "y", Ref: "ACME-1"}, chat.Source{Kind: "linear", Title: "z", Ref: "ACME-1"}
	start, end := helperTool(st.TurnID, "h1", "a", "search_knowledge"), helperToolEnd(st.TurnID, "h1", "a", true, "ok", link, noLink)
	start.DroppedStep, start.Dropped, end.DroppedStep, end.Dropped = true, 1, true, 2
	again := helperToolEnd(st.TurnID, "h1", "b", true, "ok", noLink, sameRef, link)
	again.DroppedStep, again.Dropped = true, 1
	applyAll(t, turn, start, end, again)
	h := readHelper(t, d, st.AssistantMessageID, "h1")
	assert.Equal(t, []chat.Source{link, noLink, sameRef}, sourceList(t, h.ExtraSources))
	assert.Equal(t, 2, h.Dropped)
	assert.Empty(t, rowsOf(t, d, allHelperEvents))

	// A step stored before the limit ends in its row, also when its end is past it.
	end = helperToolEnd(st.TurnID, "h1", "c", true, "3 hits", link)
	end.DroppedStep = true
	applyAll(t, turn, helperTool(st.TurnID, "h1", "c", "search_knowledge"), end)
	steps := readHelperEvents(t, d, st.AssistantMessageID, "h1")
	require.Len(t, steps, 1)
	assert.Equal(t, "3 hits", steps[0].Summary)
	assert.True(t, steps[0].EndedAt.Valid)
}

// TestTurn_HelperWriteFails: a failed write of a helper's event is returned
// and stops nothing: the next events and the answer's text are stored.
func TestTurn_HelperWriteFails(t *testing.T) {
	d, s, _ := newStore(t)
	st := send(t, s, newConversation(t, d), "q")
	turn := s.Turn(st)
	applyAll(t, turn, helperStart(st.TurnID, "h1"), deltaEv(st.TurnID, "Answer"))
	busy := errors.New("database is locked")
	s.failWrite = func() error { return busy }
	require.ErrorIs(t, turn.Apply(helperTool(st.TurnID, "h1", "a", "search_knowledge")), busy)
	s.failWrite = nil
	applyAll(t, turn, helperToolEnd(st.TurnID, "h1", "a", true, "3 hits"), helperEnd(st.TurnID, "h1", chat.HelperDone, "ok", ""))
	require.NoError(t, turn.Finalize(StatusComplete, nil))
	m, _ := message(t, d, st.AssistantMessageID)
	assert.Equal(t, msgState{Role: "assistant", Text: "Answer", Status: "complete", TurnID: st.TurnID}, m)
	assert.Equal(t, "done", readHelper(t, d, st.AssistantMessageID, "h1").Status)
	steps := readHelperEvents(t, d, st.AssistantMessageID, "h1")
	require.Len(t, steps, 1, "the end of a step whose start was not stored is still a step")
	assert.Equal(t, "3 hits", steps[0].Summary)
}

// TestTurn_HelperOfDeletedConversation: the rows go with the conversation; a
// later event writes none and answers ErrConversationGone, the sign the
// engine ends the turn on quietly, as for a chat's own step.
func TestTurn_HelperOfDeletedConversation(t *testing.T) {
	d, s, _ := newStore(t)
	conv := newConversation(t, d)
	st := send(t, s, conv, "q")
	turn := s.Turn(st)
	applyAll(t, turn, helperStart(st.TurnID, "h1"), helperTool(st.TurnID, "h1", "a", "search_knowledge"))
	_, err := d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, conv)
	require.NoError(t, err)
	assert.Empty(t, rowsOf(t, d, allHelpers))
	assert.Empty(t, rowsOf(t, d, allHelperEvents))
	for _, e := range []chat.Event{helperText(st.TurnID, "h1", "u1:0", "x"), helperStart(st.TurnID, "h2"),
		helperToolEnd(st.TurnID, "h1", "a", true, ""), helperEnd(st.TurnID, "h1", chat.HelperDone, "", "")} {
		assert.ErrorIs(t, turn.Apply(e), ErrConversationGone)
		assert.ErrorIs(t, s.Turn(st).Apply(e), ErrConversationGone, "a turn with no state yet")
	}
	assert.Empty(t, rowsOf(t, d, allHelpers))
	assert.Empty(t, rowsOf(t, d, allHelperEvents))
}

// TestChat02_HelperStepsPersistedOnStart: a helper's step is on disk when it
// starts, for any reader, and is no step of the answer (BEHAVIOR CHAT-02 —
// see docs/inventory/chat.md).
func TestChat02_HelperStepsPersistedOnStart(t *testing.T) {
	d, s, _ := newStore(t)
	st := send(t, s, newConversation(t, d), "q")
	turn := s.Turn(st)
	applyAll(t, turn, toolStart(st.TurnID, "h1", "Agent"), helperTool(st.TurnID, "h1", "a", "search_knowledge"))
	var path string
	require.NoError(t, d.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path))
	second, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { second.Close() })
	assert.Equal(t, []helperEventRow{{Key: "a", Kind: "tool", Name: "search_knowledge"}},
		readHelperEvents(t, second, st.AssistantMessageID, "h1"))
	steps := stepRows(t, s, st.AssistantMessageID)
	require.Len(t, steps, 1)
	assert.Equal(t, "Agent", steps[0].Name)
	assert.Len(t, turn.Steps(), 1)
}

// TestLIVE01_HelperSlackStepMarksOnStart: a helper's Slack connector step
// marks the chat when it starts, so a crash right after leaves it marked;
// the first mark is kept (BEHAVIOR LIVE-01 — see docs/inventory/chat.md).
func TestLIVE01_HelperSlackStepMarksOnStart(t *testing.T) {
	d, s, _ := newStore(t)
	for _, name := range goSlackStepNames(t) {
		conv := newConversation(t, d)
		st := send(t, s, conv, "q")
		turn := s.Turn(st)
		applyAll(t, turn, helperTool(st.TurnID, "h1", "a", "search_knowledge"))
		assert.False(t, liveMark(t, d, conv).Valid)
		assert.False(t, readHelper(t, d, st.AssistantMessageID, "h1").UsedLiveSlack)
		applyAll(t, turn, helperTool(st.TurnID, "h1", "b", name))
		assert.Equal(t, sql.NullInt64{Int64: st.AssistantMessageID, Valid: true}, liveMark(t, d, conv), name)
		assert.True(t, readHelper(t, d, st.AssistantMessageID, "h1").UsedLiveSlack, name)
	}

	conv := newConversation(t, d)
	st := send(t, s, conv, "q")
	_, err := d.Exec(`UPDATE chat_conversations SET live_slack_since = 1 WHERE id = ?`, conv)
	require.NoError(t, err)
	applyAll(t, s.Turn(st), helperTool(st.TurnID, "h1", "a", helperSlackStep))
	assert.Equal(t, sql.NullInt64{Int64: 1, Valid: true}, liveMark(t, d, conv))
}

// TestLIVE01_HelperStepOverLimitMarks: a Slack step over the helper's limit
// has no row and still marks, also in a helper already closed (BEHAVIOR
// LIVE-01 — see docs/inventory/chat.md).
func TestLIVE01_HelperStepOverLimitMarks(t *testing.T) {
	for _, closed := range []bool{false, true} {
		d, s, _ := newStore(t)
		conv := newConversation(t, d)
		st := send(t, s, conv, "q")
		turn := s.Turn(st)
		if closed {
			applyAll(t, turn, helperEnd(st.TurnID, "h1", chat.HelperDone, "", ""))
		}
		step := helperTool(st.TurnID, "h1", "a", helperSlackStep)
		step.Dropped, step.DroppedStep = 1, true
		applyAll(t, turn, step)
		assert.Empty(t, rowsOf(t, d, allHelperEvents))
		assert.True(t, readHelper(t, d, st.AssistantMessageID, "h1").UsedLiveSlack)
		assert.Equal(t, sql.NullInt64{Int64: st.AssistantMessageID, Valid: true}, liveMark(t, d, conv))
	}
}

// TestLIVE01_HelperBackstopAtFinalize: the end of the answer marks again
// from what its helpers used. A fresh Turn ends it, so that only the stored
// rows can tell (BEHAVIOR LIVE-01 — see docs/inventory/chat.md).
func TestLIVE01_HelperBackstopAtFinalize(t *testing.T) {
	d, s, _ := newStore(t)
	for _, step := range []string{helperSlackStep, "search_knowledge"} {
		conv := newConversation(t, d)
		st := send(t, s, conv, "q")
		applyAll(t, s.Turn(st), helperTool(st.TurnID, "h1", "a", step))
		_, err := d.Exec(`UPDATE chat_conversations SET live_slack_since = NULL WHERE id = ?`, conv)
		require.NoError(t, err)
		require.NoError(t, s.Turn(st).Finalize(StatusComplete, nil))
		slack := step == helperSlackStep
		assert.Equal(t, sql.NullInt64{Int64: map[bool]int64{true: st.AssistantMessageID}[slack], Valid: slack}, liveMark(t, d, conv), step)
	}
}

// TestLIVE01_FailedStartWriteMarksAtFinalize: the write of a Slack step's
// start fails, so neither its row nor its mark is stored; the answer's end
// still marks the chat, for a step of the chat and of a helper (BEHAVIOR
// LIVE-01 — see docs/inventory/chat.md).
func TestLIVE01_FailedStartWriteMarksAtFinalize(t *testing.T) {
	for name, tc := range map[string]struct {
		table string
		start func(turn, step string) chat.Event
	}{
		"chat":   {"chat_turn_steps", func(turn, step string) chat.Event { return toolStart(turn, "a", step) }},
		"helper": {"chat_turn_helpers", func(turn, step string) chat.Event { return helperTool(turn, "h1", "a", step) }},
		"helper, past the limit": {"chat_turn_helpers", func(turn, step string) chat.Event {
			e := helperTool(turn, "h1", "a", step)
			e.DroppedStep, e.Dropped = true, 1
			return e
		}},
	} {
		t.Run(name, func(t *testing.T) {
			d, s, _ := newStore(t)
			for _, step := range []string{helperSlackStep, "search_knowledge"} {
				conv := newConversation(t, d)
				st := send(t, s, conv, "q")
				turn := s.Turn(st)
				_, err := d.Exec(`CREATE TRIGGER refuse BEFORE INSERT ON ` + tc.table + ` BEGIN SELECT RAISE(ABORT, 'refused'); END`)
				require.NoError(t, err)
				require.ErrorContains(t, turn.Apply(tc.start(st.TurnID, step)), "refused")
				_, err = d.Exec(`DROP TRIGGER refuse`)
				require.NoError(t, err)
				require.False(t, liveMark(t, d, conv).Valid, "the mark rolled back with the step")
				require.NoError(t, turn.Finalize(StatusComplete, nil))
				slack := step == helperSlackStep
				assert.Equal(t, sql.NullInt64{Int64: map[bool]int64{true: st.AssistantMessageID}[slack], Valid: slack}, liveMark(t, d, conv), step)
			}
		})
	}
}

// TestTurn_HelperWaitPastLimit: the wait of a step stored before the limit
// shows on its row also when the wait itself is past it; a step with no row
// gets none, and an ended one does not wait.
func TestTurn_HelperWaitPastLimit(t *testing.T) {
	d, s, _ := newStore(t)
	st := send(t, s, newConversation(t, d), "q")
	past := func(id string) chat.Event {
		e := helperWait(st.TurnID, "h1", id)
		e.DroppedStep, e.Dropped = true, 1
		return e
	}
	applyAll(t, s.Turn(st), helperTool(st.TurnID, "h1", "open", "search_knowledge"),
		helperTool(st.TurnID, "h1", "ended", "search_knowledge"), helperToolEnd(st.TurnID, "h1", "ended", true, "ok"),
		past("open"), past("ended"), past("unknown"))
	waiting := map[string]bool{}
	for _, e := range readHelperEvents(t, d, st.AssistantMessageID, "h1") {
		waiting[e.Key] = e.Waiting
	}
	assert.Equal(t, map[string]bool{"open": true, "ended": false}, waiting)
}

// TestTurn_WaitOfAHelpersCallLeavesNoStep: a plain wait whose call turns out
// to be a helper's is that helper's waiting step, in either order, and the
// answer keeps no step of it — live, stored, or after a replay of the turn.
func TestTurn_WaitOfAHelpersCallLeavesNoStep(t *testing.T) {
	over := func(e chat.Event) chat.Event {
		e.DroppedStep = true
		return e
	}
	waiting := []helperEventRow{{Key: "w", Kind: "tool", Name: "Gmail:send", Waiting: true}}
	for name, tc := range map[string]struct {
		events func(turn string) []chat.Event
		want   []helperEventRow
	}{
		"the wait, then the call": {func(turn string) []chat.Event {
			return []chat.Event{toolWait(turn, "w", 41), helperTool(turn, "h1", "w", "Gmail:send")}
		}, waiting},
		"the call, then the wait": {func(turn string) []chat.Event {
			return []chat.Event{helperTool(turn, "h1", "w", "Gmail:send"), toolWait(turn, "w", 41)}
		}, waiting},
		"both waits": {func(turn string) []chat.Event {
			return []chat.Event{toolWait(turn, "w", 41), helperWait(turn, "h1", "w"), helperTool(turn, "h1", "w", "Gmail:send")}
		}, waiting},
		"the wait, then a call past the limit": {func(turn string) []chat.Event {
			return []chat.Event{toolWait(turn, "w", 41), over(helperTool(turn, "h1", "w", "Gmail:send"))}
		}, nil},
		"a call past the limit, then the wait": {func(turn string) []chat.Event {
			return []chat.Event{over(helperTool(turn, "h1", "w", "Gmail:send")), toolWait(turn, "w", 41)}
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			d, s, _ := newStore(t)
			st := send(t, s, newConversation(t, d), "q")
			events := append([]chat.Event{toolStart(st.TurnID, "own", "search_knowledge")}, tc.events(st.TurnID)...)
			events = append(events, toolStart(st.TurnID, "later", "list_targets"))
			for _, run := range []string{"the first run", "a replay"} {
				turn := s.Turn(st)
				applyAll(t, turn, events...)
				var live, stored []string
				for _, step := range turn.Steps() {
					live = append(live, step.ToolID)
				}
				for _, r := range stepRows(t, s, st.AssistantMessageID) {
					stored = append(stored, r.ToolID)
				}
				assert.Equal(t, []string{"own", "later"}, live, run)
				assert.Equal(t, []string{"own", "later"}, stored, run)
				assert.Equal(t, tc.want, readHelperEvents(t, d, st.AssistantMessageID, "h1"), run)
			}
		})
	}
}

// TestTurn_DroppedStartNamesItsWait: a wait under the limit stores the row;
// when the call's own line comes past the limit, the row still gets its name,
// and no second one is made.
func TestTurn_DroppedStartNamesItsWait(t *testing.T) {
	d, s, _ := newStore(t)
	st := send(t, s, newConversation(t, d), "q")
	past := helperTool(st.TurnID, "h1", "w", "Gmail:send")
	past.DroppedStep, past.Dropped, past.Args = true, 1, nil
	for _, run := range []string{"the first run", "a replay"} {
		applyAll(t, s.Turn(st), helperWait(st.TurnID, "h1", "w"), past)
		assert.Equal(t, []helperEventRow{{Key: "w", Kind: "tool", Name: "Gmail:send", Waiting: true}},
			readHelperEvents(t, d, st.AssistantMessageID, "h1"), run)
	}
}

// TestTurn_HelpersCallTakesNoNamedStep: only the nameless step of an early
// wait moves; a step of the answer, and an ended one, stay.
func TestTurn_HelpersCallTakesNoNamedStep(t *testing.T) {
	d, s, _ := newStore(t)
	st := send(t, s, newConversation(t, d), "q")
	turn := s.Turn(st)
	applyAll(t, turn, toolStart(st.TurnID, "named", "search_knowledge"), toolWait(st.TurnID, "named", 41),
		toolEnd(st.TurnID, "ended", true, "3 hits"),
		helperTool(st.TurnID, "h1", "named", "x"), helperTool(st.TurnID, "h1", "ended", "x"))
	assert.Len(t, stepRows(t, s, st.AssistantMessageID), 2)
	live := turn.Steps()
	require.Len(t, live, 2)
	assert.Equal(t, StepWaiting, live[0].State)
}

// TestTurn_FailedMoveKeepsTheWait: the write that moves a wait to its helper
// fails: the answer still shows it, and the next event of the call moves it.
func TestTurn_FailedMoveKeepsTheWait(t *testing.T) {
	d, s, _ := newStore(t)
	st := send(t, s, newConversation(t, d), "q")
	turn := s.Turn(st)
	applyAll(t, turn, toolWait(st.TurnID, "w", 41))
	busy := errors.New("database is locked")
	s.failWrite = func() error { return busy }
	require.ErrorIs(t, turn.Apply(helperTool(st.TurnID, "h1", "w", "Gmail:send")), busy)
	s.failWrite = nil
	require.Len(t, turn.Steps(), 1)
	assert.Equal(t, StepWaiting, turn.Steps()[0].State)
	require.Len(t, stepRows(t, s, st.AssistantMessageID), 1)
	applyAll(t, turn, helperToolEnd(st.TurnID, "h1", "w", true, "sent"))
	assert.Empty(t, turn.Steps())
	assert.Empty(t, stepRows(t, s, st.AssistantMessageID))
	steps := readHelperEvents(t, d, st.AssistantMessageID, "h1")
	require.Len(t, steps, 1)
	assert.Equal(t, "sent", steps[0].Summary)
	assert.False(t, steps[0].Waiting)
}
