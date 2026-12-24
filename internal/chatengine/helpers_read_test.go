package chatengine

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
)

// addHelper adds a helper row of msg; its steps start at second 100.
func addHelper(t *testing.T, d *db.DB, msg int64, seq int, status string) int64 {
	t.Helper()
	var ended any
	if status != "running" {
		ended = 900
	}
	return mustExec(t, d, `INSERT INTO chat_turn_helpers (message_id, seq, tool_id, type, description, task, status, started_at, ended_at)
		VALUES (?, ?, ?, 'Explore', ?, 'the task', ?, 100, ?)`, msg, seq, fmt.Sprintf("tool-%d", seq), fmt.Sprintf("helper %d", seq), status, ended)
}

// addHelperStep adds a tool step; ended nil = it runs.
func addHelperStep(t *testing.T, d *db.DB, helper int64, seq int, name string, ended any, sources ...chat.Source) {
	t.Helper()
	raw := "[]"
	if len(sources) > 0 {
		raw = mustJSON(sources)
	}
	var ok any
	if ended != nil {
		ok = 1
	}
	mustExec(t, d, `INSERT INTO chat_turn_helper_events (helper_id, seq, event_key, kind, name, args_json, ok, sources_json, started_at, ended_at)
		VALUES (?, ?, ?, 'tool', ?, '{"file_path":"a.go"}', ?, ?, ?, ?)`, helper, seq, fmt.Sprintf("k%d", seq), name, ok, raw, 100+seq, ended)
}

// runHelperTurn gives conv a lease on turn t1 with this heartbeat.
func runHelperTurn(t *testing.T, d *db.DB, conv int64, turn string, beat time.Time) {
	t.Helper()
	mustExec(t, d, `INSERT OR REPLACE INTO chat_turn_leases (conversation_id, owner, owner_id, turn_id, started_at_ms, heartbeat_at_ms)
		VALUES (?, 'hub', 'x', ?, ?, ?)`, conv, turn, beat.UnixMilli(), beat.UnixMilli())
}

func readHelper(t *testing.T, d *db.DB, conv, helper, after int64) HelperPage {
	t.Helper()
	p, err := readHelperPage(context.Background(), d, conv, helper, after, editNow)
	require.NoError(t, err)
	return p
}

// TestFeed_HelperNamesItsStep: a helper carries the place of the Agent step
// that started it, found by the call id: a denied call is a step with no
// helper, and a step past the limit leaves no place.
func TestFeed_HelperNamesItsStep(t *testing.T) {
	d := openDB(t)
	conv, msg := editAnswer(t, d, "partial")
	runHelperTurn(t, d, conv, "t1", editNow)
	for i, step := range []struct{ tool, name string }{{"denied", "Agent"}, {"read", "Read"}, {"tool-0", "Agent"}} {
		mustExec(t, d, `INSERT INTO chat_turn_steps (message_id, seq, tool_id, name, started_at) VALUES (?, ?, ?, ?, 1)`,
			msg, i, step.tool, step.name)
	}
	addHelper(t, d, msg, 0, "running")
	addHelper(t, d, msg, 1, "running")
	m := editFeed(t, d, conv, editNow).Messages[0]
	require.Len(t, m.Helpers, 2)
	require.NotNil(t, m.Helpers[0].Step)
	assert.Equal(t, 2, *m.Helpers[0].Step)
	assert.Nil(t, m.Helpers[1].Step, "its step is not held")
	b, err := json.Marshal(m)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"step":2`)
	assert.NotContains(t, string(b), "toolID")

	// The engine's live steps stand in for the stored ones.
	live := stepOverlay{steps: []chatstore.Step{
		{ToolID: "tool-1", Name: "Agent", State: chatstore.StepRunning}, {ToolID: "tool-0", Name: "Agent", State: chatstore.StepRunning},
	}}
	f, err := ReadFeed(context.Background(), d, conv, 0, editNow, live)
	require.NoError(t, err)
	m = f.Messages[0]
	require.NotNil(t, m.Helpers[0].Step)
	require.NotNil(t, m.Helpers[1].Step)
	assert.Equal(t, []int{1, 0}, []int{*m.Helpers[0].Step, *m.Helpers[1].Step})
}

// stepOverlay is a live turn t1 with these steps.
type stepOverlay struct{ steps []chatstore.Step }

func (o stepOverlay) LiveTurn(int64) (LiveTurn, bool) {
	return LiveTurn{TurnID: "t1", Steps: o.steps}, true
}
func (o stepOverlay) LiveRouting(int64) (LiveRouting, bool) { return LiveRouting{}, false }

// TestFeed_Helpers: an answer lists its helpers in the order they started,
// with the open step's label; rev moves with every change of a step; at most
// maxFeedHelpers are listed.
func TestFeed_Helpers(t *testing.T) {
	d := openDB(t)
	conv, msg := editAnswer(t, d, "partial")
	runHelperTurn(t, d, conv, "t1", editNow)
	b, err := json.Marshal(editFeed(t, d, conv, editNow).Messages[0])
	require.NoError(t, err)
	assert.NotContains(t, string(b), "helpers", "an answer without helpers sends neither field")

	second := addHelper(t, d, msg, 1, "done")
	first := addHelper(t, d, msg, 0, "running")
	mustExec(t, d, `UPDATE chat_turn_helpers SET description = ?, error = ? WHERE id = ?`,
		strings.Repeat("d", 300), strings.Repeat("e", 300), second)
	addHelperStep(t, d, first, 0, "Read", nil)
	addHelperStep(t, d, first, 1, "Grep", nil)
	mustExec(t, d, `INSERT INTO chat_turn_helper_events (helper_id, seq, event_key, kind, text, started_at)
		VALUES (?, 2, 'line:0', 'text', 'Looking.', 102)`, first)

	m := editFeed(t, d, conv, editNow).Messages[0]
	require.Len(t, m.Helpers, 2)
	assert.Equal(t, []int64{first, second}, []int64{m.Helpers[0].ID, m.Helpers[1].ID}, "by seq, not by id")
	h := m.Helpers[0]
	assert.Equal(t, "tool-0", h.ToolID)
	assert.Equal(t, "Explore", h.Type)
	assert.Equal(t, "helper 0", h.Description)
	assert.Equal(t, "running", h.Status)
	assert.Equal(t, "Grep", h.Action, "the newest open step")
	assert.Equal(t, 2, h.Steps, "a text is not a step")
	assert.Equal(t, int64(100), h.StartedAt.Unix())
	assert.Nil(t, h.EndedAt)
	clipped, _ := clipText(strings.Repeat("d", 300), maxLabel)
	assert.Equal(t, clipped, m.Helpers[1].Description)
	clipped, _ = clipText(strings.Repeat("e", 300), maxLabel)
	assert.Equal(t, clipped, m.Helpers[1].Error)
	assert.Equal(t, int64(900), m.Helpers[1].EndedAt.Unix())
	assert.Empty(t, m.Helpers[1].Action)

	// Each of these adds no event, and each is a reason to read again.
	revs := map[string]bool{h.Rev: true}
	for _, change := range []string{
		`UPDATE chat_turn_helper_events SET waiting = 1 WHERE helper_id = ? AND seq = 0`,
		`UPDATE chat_turn_helper_events SET waiting = 0, ok = 1, ended_at = 110 WHERE helper_id = ? AND seq = 0`,
		`UPDATE chat_turn_helper_events SET ok = 1, ended_at = 111 WHERE helper_id = ? AND seq = 1`,
		`UPDATE chat_turn_helpers SET dropped = 1 WHERE id = ?`,
		`UPDATE chat_turn_helpers SET status = 'done', ended_at = 112 WHERE id = ?`,
	} {
		mustExec(t, d, change, first)
		rev := editFeed(t, d, conv, editNow).Messages[0].Helpers[0].Rev
		assert.False(t, revs[rev], "rev %s after %s", rev, change)
		revs[rev] = true
	}

	// An older page lists them too.
	next := mustExec(t, d, `INSERT INTO chat_messages (conversation_id, parent_id, role, text, created_at, turn_id)
		VALUES (?, ?, 'user', 'thanks', 2, 't2')`, conv, msg)
	mustExec(t, d, `UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, next, conv)
	page, err := ReadFeed(context.Background(), d, conv, next, editNow, nil)
	require.NoError(t, err)
	require.Len(t, page.Messages, 1)
	assert.Len(t, page.Messages[0].Helpers, 2)

	many, answer := editAnswer(t, d, "complete")
	for i := range 51 {
		addHelper(t, d, answer, i, "done")
	}
	m = editFeed(t, d, many, editNow).Messages[0]
	require.Len(t, m.Helpers, 50)
	assert.Equal(t, 1, m.HelpersMore)
	assert.Equal(t, "tool-0", m.Helpers[0].ToolID)
	assert.Equal(t, "tool-49", m.Helpers[49].ToolID)
}

// TestHelpers_RunningWithoutALiveLeaseHasEnded: a helper's row can stay
// `running` after its turn (the closing write failed, or the host went away).
// With no live lease of that turn it shows as failed. Its open step keeps no
// end: the lease may come back (the Mac slept), and a client reads again from
// the steps it holds as open.
func TestHelpers_RunningWithoutALiveLeaseHasEnded(t *testing.T) {
	stale := editNow.Add(-(db.ChatLeaseStaleMS + 1) * time.Millisecond)
	for name, tc := range map[string]struct {
		turn string // "" = no lease
		beat time.Time
		live bool
	}{
		"no lease":                {},
		"a stale lease":           {turn: "t1", beat: stale},
		"another turn's lease":    {turn: "t9", beat: editNow},
		"the oldest live lease":   {turn: "t1", beat: stale.Add(time.Millisecond), live: true},
		"this turn's fresh lease": {turn: "t1", beat: editNow, live: true},
	} {
		t.Run(name, func(t *testing.T) {
			d := openDB(t)
			conv, msg := editAnswer(t, d, "partial")
			helper := addHelper(t, d, msg, 0, "running")
			addHelperStep(t, d, helper, 0, "Read", 130)
			addHelperStep(t, d, helper, 1, "Grep", nil)
			mustExec(t, d, `UPDATE chat_turn_helper_events SET waiting = 1 WHERE helper_id = ? AND seq = 1`, helper)
			if tc.turn != "" {
				runHelperTurn(t, d, conv, tc.turn, tc.beat)
			}
			h := editFeed(t, d, conv, editNow).Messages[0].Helpers[0]
			p := readHelper(t, d, conv, helper, -1)
			require.Len(t, p.Events, 2)
			assert.Nil(t, p.Events[1].EndedAt)
			if tc.live {
				assert.Equal(t, []string{"running", "", "Grep"}, []string{h.Status, h.Error, h.Action})
				assert.Nil(t, h.EndedAt)
				assert.Equal(t, []string{"running", ""}, []string{p.Status, p.Error})
				assert.True(t, p.Events[1].Waiting)
				return
			}
			assert.Equal(t, []string{"failed", db.ChatStoppedReason, ""}, []string{h.Status, h.Error, h.Action})
			require.NotNil(t, h.EndedAt)
			assert.Equal(t, int64(130), h.EndedAt.Unix(), "the last thing it did")
			assert.Equal(t, []string{"failed", db.ChatStoppedReason}, []string{p.Status, p.Error})
			assert.False(t, p.Events[1].Waiting, "nothing can answer it")

			runHelperTurn(t, d, conv, "t1", editNow)
			assert.NotEqual(t, h.Rev, editFeed(t, d, conv, editNow).Messages[0].Helpers[0].Rev, "its turn is live again")
		})
	}
}

// TestChatHelper_Pages: the operation pages a helper's events, and sends
// again an event the client held as open.
func TestChatHelper_Pages(t *testing.T) {
	d := openDB(t)
	conv, msg := editAnswer(t, d, "partial")
	runHelperTurn(t, d, conv, "t1", editNow)
	helper := addHelper(t, d, msg, 0, "running")
	for i := range 450 {
		var ended any = 500
		if i == 7 {
			ended = nil
		}
		addHelperStep(t, d, helper, i, "Read", ended)
	}
	mustExec(t, d, `UPDATE chat_turn_helpers SET result = 'found it', dropped = 3 WHERE id = ?`, helper)

	e := New(Config{DB: d, Dir: t.TempDir(), Clock: func() time.Time { return editNow }})
	call := func(params map[string]any) (HelperPage, error) {
		out, err := e.ops["chat_helper"](context.Background(), json.RawMessage(mustJSON(params)), Client{Kind: clientMac})
		if err != nil {
			return HelperPage{}, err
		}
		return out.(HelperPage), nil
	}

	params := map[string]any{"conversation_id": conv, "helper_id": helper} // no after_seq: from the start, seq 0
	var sizes []int
	var seqs []int64
	for {
		p, err := call(params)
		require.NoError(t, err)
		assert.Equal(t, []any{"the task", "running", "found it", 3}, []any{p.Task, p.Status, p.Result, p.Dropped})
		sizes = append(sizes, len(p.Events))
		for _, ev := range p.Events {
			seqs = append(seqs, ev.Seq)
		}
		params["after_seq"] = p.NextSeq
		if !p.HasMore {
			break
		}
	}
	assert.Equal(t, []int{200, 200, 50}, sizes)
	for i, seq := range seqs {
		require.Equal(t, int64(i), seq)
	}

	// Nothing new: the next read starts at the same place.
	p, err := call(params)
	require.NoError(t, err)
	assert.Empty(t, p.Events)
	assert.Equal(t, int64(449), p.NextSeq)
	assert.Contains(t, mustJSON(p), `"events":[]`)

	// Step 7 had no result at the last read and has one now: asking from the
	// lowest unsettled step less one sends it again.
	mustExec(t, d, `UPDATE chat_turn_helper_events SET ok = 0, summary = 'no such file', ended_at = 501 WHERE helper_id = ? AND seq = 7`, helper)
	p, err = call(map[string]any{"conversation_id": conv, "helper_id": helper, "after_seq": 6})
	require.NoError(t, err)
	ev := p.Events[0]
	assert.Equal(t, int64(7), ev.Seq)
	assert.Equal(t, "no such file", ev.Summary)
	require.NotNil(t, ev.OK)
	assert.False(t, *ev.OK)
	assert.Equal(t, int64(501), ev.EndedAt.Unix())
	assert.JSONEq(t, `{"file_path":"a.go"}`, string(ev.Args))
	assert.True(t, p.HasMore)

	other := newConversation(t, d)
	embedded, answer := editAnswer(t, d, "complete")
	mustExec(t, d, `UPDATE chat_conversations SET context_type = 'meeting', context_id = '7' WHERE id = ?`, embedded)
	embeddedHelper := addHelper(t, d, answer, 0, "done")
	for name, bad := range map[string]map[string]any{
		"another chat's helper": {"conversation_id": other, "helper_id": helper},
		"an unknown helper":     {"conversation_id": conv, "helper_id": helper + 1000},
		"an unknown chat":       {"conversation_id": embedded + 1, "helper_id": helper},
		"an embedded chat's":    {"conversation_id": embedded, "helper_id": embeddedHelper},
	} {
		_, err := call(bad)
		require.Error(t, err, name)
		assert.Equal(t, "not_found", ErrorCode(err), name)
	}
	for name, bad := range map[string]map[string]any{
		"no chat":     {"helper_id": helper},
		"no helper":   {"conversation_id": conv},
		"a wrong seq": {"conversation_id": conv, "helper_id": helper, "after_seq": -2},
	} {
		_, err := call(bad)
		assert.ErrorIs(t, err, errBadParams, name)
	}
}

// TestChatHelper_EventShapes: a text has no step fields, and a row whose JSON
// is broken still reads.
func TestChatHelper_EventShapes(t *testing.T) {
	d := openDB(t)
	conv, msg := editAnswer(t, d, "complete")
	helper := addHelper(t, d, msg, 0, "done")
	src := chat.Source{Kind: "slack", Title: "S", Ref: "r"}
	mustExec(t, d, `INSERT INTO chat_turn_helper_events (helper_id, seq, event_key, kind, text, started_at)
		VALUES (?, 0, 'line:0', 'text', 'Looking.', 100)`, helper)
	addHelperStep(t, d, helper, 1, "Read", 102, src)
	addHelperStep(t, d, helper, 2, "Grep", 103)
	mustExec(t, d, `UPDATE chat_turn_helper_events SET args_json = '{', sources_json = '{' WHERE helper_id = ? AND seq = 2`, helper)
	p := readHelper(t, d, conv, helper, -1)
	require.Len(t, p.Events, 3)
	assert.JSONEq(t, `{"seq":0,"kind":"text","text":"Looking.","started_at":100}`, mustJSON(p.Events[0]))
	assert.Equal(t, []chat.Source{src}, p.Events[1].Sources)
	assert.Empty(t, p.Events[2].Args)
	assert.Empty(t, p.Events[2].Sources)
	assert.NotEmpty(t, mustJSON(p))
}

// TestSourcesPart_Helpers: the chat's own sources first, then its helpers'
// steps', then those of their steps past the limit, each once.
func TestSourcesPart_Helpers(t *testing.T) {
	d := openDB(t)
	conv, msg := editAnswer(t, d, "complete")
	src := func(ref string) chat.Source {
		return chat.Source{Kind: "slack", Title: ref, Ref: ref, URL: "https://example.com/" + ref}
	}
	mustExec(t, d, `INSERT INTO chat_turn_steps (message_id, seq, tool_id, name, ok, sources_json, started_at)
		VALUES (?, 0, 'tool-0', 'Agent', 1, ?, 1)`, msg, mustJSON([]chat.Source{src("chat"), src("both")}))
	one, two := addHelper(t, d, msg, 0, "done"), addHelper(t, d, msg, 1, "done")
	mustExec(t, d, `UPDATE chat_turn_helpers SET extra_sources_json = ? WHERE id = ?`,
		mustJSON([]chat.Source{src("extra"), src("one")}), one)
	addHelperStep(t, d, two, 0, "Read", 101, src("two"), src("one"))
	sameLink := src("one")
	sameLink.Kind = "web"
	addHelperStep(t, d, one, 0, "Read", 101, src("both"), src("one"), sameLink,
		chat.Source{Kind: chat.SourceKindPublished, Title: "p", URL: "https://example.com/p"})

	titles := func(m FeedMessage) []string {
		var out []string
		for _, p := range m.Parts {
			if p.Kind != PartSources {
				continue
			}
			var v struct{ Sources []chat.Source }
			require.NoError(t, json.Unmarshal(p.Payload, &v))
			for _, s := range v.Sources {
				out = append(out, s.Title)
			}
		}
		return out
	}
	m := editFeed(t, d, conv, editNow).Messages[0]
	assert.Equal(t, []string{"chat", "both", "one", "two", "extra"}, titles(m))
	m.RefitParts()
	assert.Equal(t, []string{"chat", "both", "one", "two", "extra"}, titles(m), "a refit keeps them")
	assert.True(t, m.DropHelperSources())
	assert.Equal(t, []string{"chat", "both"}, titles(m))
	assert.False(t, m.DropHelperSources(), "nothing left to drop")

	// The Agent step of a helper can be past the answer's step limit.
	mustExec(t, d, `DELETE FROM chat_turn_steps WHERE message_id = ?`, msg)
	m = editFeed(t, d, conv, editNow).Messages[0]
	assert.Equal(t, []string{"both", "one", "two", "extra"}, titles(m), "an answer with no step of its own")
	assert.Equal(t, []string{PartText, PartSources}, kindsOf(m.Parts))
	assert.True(t, m.DropHelperSources())
	assert.Equal(t, []string{PartText}, kindsOf(m.Parts), "neither steps nor sources")
}

// TestFilterFeed_PhoneHasNoHelpers: the phone gets the feed as it was before
// helpers, whatever part kinds it names; the engine's own copy keeps them.
func TestFilterFeed_PhoneHasNoHelpers(t *testing.T) {
	d := openDB(t)
	conv, msg := editAnswer(t, d, "complete")
	for i := range 51 {
		addHelper(t, d, msg, i, "done")
	}
	f := editFeed(t, d, conv, editNow)
	require.Len(t, f.Messages[0].Helpers, 50)
	for name, kinds := range map[string]map[string]bool{"no kinds named": nil, "kinds named": {PartText: true}} {
		got := FilterFeed(f, Client{Kind: clientPhone, PartKinds: kinds})
		assert.NotContains(t, mustJSON(got), "helpers", name)
		assert.Len(t, FilterFeed(f, Client{Kind: clientMac, PartKinds: kinds}).Messages[0].Helpers, 50, name)
	}
	assert.Len(t, f.Messages[0].Helpers, 50, "the input is not changed")
}

// helperReplay is a turn with one helper that has ended and one still at
// work; done adds the rest of it.
func helperReplay(turnID string, done bool) []chat.Event {
	ok := true
	ev := func(typ, helper, id string) chat.Event {
		return chat.Event{Type: typ, TurnID: turnID, HelperID: helper, ID: id}
	}
	start := func(helper string) chat.Event {
		e := ev(chat.EventHelperStart, helper, "")
		e.HelperType, e.Description, e.Task = "Explore", "Read "+helper, "the task"
		return e
	}
	tool := func(helper, id string) chat.Event {
		e := ev(chat.EventHelperToolStart, helper, id)
		e.Name, e.Args = "Read", json.RawMessage(`{"file_path":"a.go"}`)
		return e
	}
	toolEnd := func(helper, id string) chat.Event {
		e := ev(chat.EventHelperToolEnd, helper, id)
		e.OK, e.Summary, e.Sources = &ok, "read", []chat.Source{{Kind: "slack", Title: id, Ref: id}}
		return e
	}
	end := func(helper string) chat.Event {
		e := ev(chat.EventHelperEnd, helper, "")
		e.Status, e.Summary = chat.HelperDone, "the result"
		return e
	}
	text := ev(chat.EventHelperText, "h1", "")
	text.EventKey, text.Text = "line:0", "Looking."
	past := toolEnd("h2", "past")
	past.DroppedStep, past.Dropped = true, 1
	evs := []chat.Event{
		{Type: chat.EventSessionReady, SessionID: "sid", Provider: "claude", Model: "m"},
		{Type: chat.EventTurnStart, TurnID: turnID},
		start("h1"), start("h2"), text, tool("h1", "a"), tool("h2", "b"), toolEnd("h1", "a"), end("h1"), past, tool("h2", "c"),
	}
	if done {
		evs = append(evs, toolEnd("h2", "c"), toolEnd("h2", "b"), end("h2"),
			chat.Event{Type: chat.EventTurnDone, TurnID: turnID, Status: chat.StatusComplete})
	}
	return evs
}

var helperTimes = regexp.MustCompile(`(?m)^(started_at|ended_at)=.+$`)

// TestReattach_HelperReplayIsIdempotent: the engine goes away in the middle
// of a turn with helpers and the child replays the turn to the next engine:
// no row is doubled or changed, a half-done helper goes on, and the end
// leaves the rows of a turn that was never interrupted.
func TestReattach_HelperReplayIsIdempotent(t *testing.T) {
	rows := func(g *replayRig) string {
		return dumpRows(t, g.d, "chat_turn_helpers") + dumpRows(t, g.d, "chat_turn_helper_events")
	}
	var whole, replayed string
	synctest.Test(t, func(t *testing.T) {
		g := newReplayRig(t)
		e, p := g.attach(t, helperReplay(g.st.TurnID, true))
		<-p.Exited()
		require.NoError(t, e.Detach(context.Background()))
		whole = rows(g)
	})
	synctest.Test(t, func(t *testing.T) {
		g := newReplayRig(t)
		b, _ := g.attach(t, helperReplay(g.st.TurnID, false))
		require.NoError(t, b.Detach(context.Background()))
		first := rows(g)
		require.Contains(t, first, "status=running", "a helper is at work when the engine goes away")

		time.Sleep(time.Second) // the replay is later than the rows
		c, _ := g.attach(t, helperReplay(g.st.TurnID, false))
		assert.Equal(t, first, rows(g), "a replay changes no row, the times included")
		require.NoError(t, c.Detach(context.Background()))

		f, p := g.attach(t, helperReplay(g.st.TurnID, true))
		<-p.Exited()
		require.NoError(t, f.Detach(context.Background()))
		replayed = rows(g)
		feed, err := ReadFeed(context.Background(), g.d, g.st.ConversationID, 0, time.Now(), nil)
		require.NoError(t, err)
		helpers := feed.Messages[len(feed.Messages)-1].Helpers
		require.Len(t, helpers, 2)
		for _, h := range helpers {
			assert.Equal(t, "done", h.Status)
		}
	})
	require.NotEmpty(t, whole)
	assert.Equal(t, helperTimes.ReplaceAllString(whole, "$1=t"), helperTimes.ReplaceAllString(replayed, "$1=t"))
}

// nextHelperRead is the client's rule (opHelper): the lowest tool step not
// settled, less one; with every step settled, the last page's next_seq.
func nextHelperRead(p HelperPage) int64 {
	for _, ev := range p.Events {
		if ev.Kind == "tool" && (ev.OK == nil || ev.Name == "") {
			return ev.Seq - 1
		}
	}
	return p.NextSeq
}

// TestChatHelper_LateWrites: what the writer stores late, through chatstore.
// Each write changes rev, and the page a client asks for by its rule carries
// the step that changed.
func TestChatHelper_LateWrites(t *testing.T) {
	ok, failed := true, false
	first := chat.Event{Type: chat.EventHelperText, EventKey: "line:0", Text: "Looking."}
	start := chat.Event{Type: chat.EventHelperStart, HelperType: "Explore", Task: "the task"}
	tool := chat.Event{Type: chat.EventHelperToolStart, ID: "a", Name: "Read", Args: json.RawMessage(`{"file_path":"a.go"}`)}
	toolEnd := chat.Event{Type: chat.EventHelperToolEnd, ID: "a", OK: &ok, Summary: "read"}
	toolFailed := chat.Event{Type: chat.EventHelperToolEnd, ID: "a", OK: &failed, Summary: "no such file"}
	wait := chat.Event{Type: chat.EventHelperToolWait, ID: "a", ActionID: 41, Message: chat.ToolWaitMessage}
	end := chat.Event{Type: chat.EventHelperEnd, Status: chat.HelperDone, Summary: "found it"}
	for name, tc := range map[string]struct {
		before []chat.Event
		late   chat.Event
		check  func(*testing.T, HelperPage)
	}{
		"the task after the first line": {[]chat.Event{first}, start, func(t *testing.T, p HelperPage) {
			assert.Equal(t, "the task", p.Task)
		}},
		"a start after its end": {[]chat.Event{first, start, toolEnd}, tool, func(t *testing.T, p HelperPage) {
			require.Len(t, p.Events, 1)
			assert.Equal(t, "Read", p.Events[0].Name)
			assert.JSONEq(t, `{"file_path":"a.go"}`, string(p.Events[0].Args))
		}},
		"a start after its wait": {[]chat.Event{first, start, wait}, tool, func(t *testing.T, p HelperPage) {
			require.Len(t, p.Events, 1)
			assert.Equal(t, "Read", p.Events[0].Name)
		}},
		"a result after the helper's end": {[]chat.Event{first, start, tool, end}, toolFailed, func(t *testing.T, p HelperPage) {
			require.Len(t, p.Events, 1)
			require.NotNil(t, p.Events[0].OK)
			assert.Equal(t, "no such file", p.Events[0].Summary)
		}},
		"a result after the helper's end, its start lost": {[]chat.Event{first, start, wait, end}, toolEnd, func(t *testing.T, p HelperPage) {
			require.Len(t, p.Events, 1)
			assert.Equal(t, "read", p.Events[0].Summary)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			d := openDB(t)
			conv := newConversation(t, d)
			store := chatstore.New(d, db.ChatLeaseHub, "h")
			st, err := store.Start(context.Background(), chatstore.StartRequest{ConversationID: conv, Mode: chatstore.ModeSend, Text: "Look"})
			require.NoError(t, err)
			turn := store.Turn(st)
			apply := func(ev chat.Event) {
				ev.TurnID, ev.HelperID = st.TurnID, "h1"
				require.NoError(t, turn.Apply(ev), ev.Type)
			}
			read := func() FeedHelper {
				f, err := ReadFeed(context.Background(), d, conv, 0, time.Now(), nil)
				require.NoError(t, err)
				hs := f.Messages[len(f.Messages)-1].Helpers
				require.Len(t, hs, 1)
				return hs[0]
			}
			for _, ev := range tc.before {
				apply(ev)
			}
			h := read()
			held := readHelper(t, d, conv, h.ID, -1)
			assert.Equal(t, h.Rev, read().Rev, "no write, no new rev")
			apply(tc.late)
			assert.NotEqual(t, h.Rev, read().Rev)
			tc.check(t, readHelper(t, d, conv, h.ID, nextHelperRead(held)))
			rev := read().Rev
			apply(tc.late)
			assert.Equal(t, rev, read().Rev, "a replay changes nothing")
		})
	}
}

// TestHelpers_RevOfAStaleHelperThatEnds: a helper shown as failed for want of
// a live lease, then closed as failed for real, has a new error and result.
func TestHelpers_RevOfAStaleHelperThatEnds(t *testing.T) {
	d := openDB(t)
	conv, msg := editAnswer(t, d, "partial")
	helper := addHelper(t, d, msg, 0, "running")
	rev := func() string { return editFeed(t, d, conv, editNow).Messages[0].Helpers[0].Rev }
	shown := rev()
	mustExec(t, d, `UPDATE chat_turn_helpers SET status = 'failed', error = ?, ended_at = 900 WHERE id = ?`, db.ChatStoppedReason, helper)
	assert.Equal(t, shown, rev(), "stored as it was shown")
	mustExec(t, d, `UPDATE chat_turn_helpers SET error = 'out of turns' WHERE id = ?`, helper)
	failed := rev()
	assert.NotEqual(t, shown, failed)
	mustExec(t, d, `UPDATE chat_turn_helpers SET result = 'half of it' WHERE id = ?`, helper)
	assert.NotEqual(t, failed, rev())
}
