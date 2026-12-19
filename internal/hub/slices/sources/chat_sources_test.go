package sources

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	stdslices "slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rivo/uniseg"

	"watchtower/internal/chat"
	"watchtower/internal/chatengine"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
)

// chatNow is the chat tests' fake clock: every lease heartbeat and request
// is stamped from it, nothing waits on the wall clock.
var chatNow = time.Unix(1_700_000_500, 0)

func chatGranted() (bool, error) { return true, nil }

type fakeLive struct {
	conv    int64
	turnID  string
	text    string
	steps   []chatstore.Step
	waiting bool
}

func (f fakeLive) LiveTurn(conv int64) (chatengine.LiveTurn, bool) {
	if conv != f.conv {
		return chatengine.LiveTurn{}, false
	}
	return chatengine.LiveTurn{TurnID: f.turnID, Text: f.text, Steps: f.steps, WaitingSlot: f.waiting}, true
}

func (fakeLive) LiveRouting(int64) (chatengine.LiveRouting, bool) {
	return chatengine.LiveRouting{}, false
}

// chatSeed writes chat rows as the Swift and Go turn stores leave them.
type chatSeed struct {
	t *testing.T
	d *db.DB
}

func (s chatSeed) conversation(title string, updated float64, extra string, args ...any) int64 {
	s.t.Helper()
	id := execID(s.t, s.d, `INSERT INTO chat_conversations (title, created_at, updated_at) VALUES (?, ?, ?)`, title, updated, updated)
	if extra != "" {
		exec(s.t, s.d, `UPDATE chat_conversations SET `+extra+` WHERE id = ?`, append(args, id)...)
	}
	return id
}

func (s chatSeed) message(conv int64, parent int64, role, text, status, turn string, created float64) int64 {
	s.t.Helper()
	var p any
	if parent != 0 {
		p = parent
	}
	id := execID(s.t, s.d, `INSERT INTO chat_messages (conversation_id, parent_id, role, text, status, turn_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, conv, p, role, text, status, turn, created)
	exec(s.t, s.d, `UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, id, conv)
	return id
}

func (s chatSeed) lease(conv int64, owner, turn string, heartbeat time.Time) {
	exec(s.t, s.d, `INSERT INTO chat_turn_leases (conversation_id, owner, owner_id, turn_id, started_at_ms, heartbeat_at_ms)
		VALUES (?, ?, 'x', ?, ?, ?)`, conv, owner, turn, heartbeat.UnixMilli(), heartbeat.UnixMilli())
}

func (s chatSeed) action(conv int64, turn, status, args, reason string) int64 {
	return execID(s.t, s.d, `INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, turn_id, status)
		VALUES ('send_slack_message', ?, ?, 'main', ?, ?, ?)`, args, reason, conv, turn, status)
}

func chatRecords(t *testing.T, src slices.Source) map[string]map[string]any {
	t.Helper()
	items, err := src.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, it := range items {
		out[it.ID] = decode(t, it.Payload)
	}
	return out
}

func chatFeedOpts(w *ChatWatches) ChatFeedOptions {
	return ChatFeedOptions{Watches: w, Grant: chatGranted, Now: func() time.Time { return chatNow }}
}

// chatReader reads the database as the engine does (its Feed, List and
// Search), at chatNow, with live (nil = none) as the engine's live turns.
type chatReader struct {
	d    *db.DB
	live chatengine.Overlay
}

func chatReaderOf(d *db.DB, live chatengine.Overlay) chatReader { return chatReader{d: d, live: live} }

func (r chatReader) Feed(ctx context.Context, conv, before int64) (chatengine.Feed, error) {
	return chatengine.ReadFeed(ctx, r.d, conv, before, chatNow, r.live)
}

func (r chatReader) List(ctx context.Context) (chatengine.List, error) {
	return chatengine.ReadList(ctx, r.d, chatNow)
}

func (r chatReader) Search(_ context.Context, q string) (chatengine.SearchResult, error) {
	return chatengine.ReadSearch(r.d, q)
}

func TestChatList_PayloadMatchesKitFixture(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	project := execID(t, d, `INSERT INTO chat_projects (name, created_at, updated_at) VALUES ('Acme launch', 1, 1)`)
	conv := s.conversation("Payments rollout", 1_700_000_300, "pinned = 1, project_id = ?", project)
	s.message(conv, 0, "assistant", "## The rollout slipped to **Friday**.\nMore.", "complete", "turn-1", 1_700_000_010)
	s.lease(conv, "hub", "turn-2", chatNow.Add(-time.Second))
	src := ChatList(chatReaderOf(d, nil), ChatListOptions{Grant: chatGranted, Models: func() []ChatModel {
		return []ChatModel{{Provider: "claude", Model: "opus", DisplayName: "Claude", Images: true, PDF: true}}
	}})
	got := chatRecords(t, src)[ChatListID]
	if got == nil {
		t.Fatal("no chat_list record")
	}
	assertWireShape(t, got, kitFixture(t, "workbench/chat_list.json"), "error")
	c := got["conversations"].([]any)[0].(map[string]any)
	if c["last_line"] != "The rollout slipped to Friday." || c["state"] != ChatStateAnswering || c["lease_owner"] != "hub" {
		t.Errorf("row = %v", c)
	}
}

// waiting > answering > unread > read (ChatPanelRowState).
func TestChatList_StatePrecedence(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	all := s.conversation("all", 1, "")
	s.message(all, 0, "assistant", "a", "complete", "turn-a", 10)
	s.lease(all, "desktop", "turn-a", chatNow)
	s.action(all, "turn-a", "pending", "{}", "")

	oldTurn := s.conversation("old turn pending", 2, "")
	s.message(oldTurn, 0, "assistant", "a", "complete", "turn-b", 10)
	s.lease(oldTurn, "hub", "turn-b", chatNow.Add(-59*time.Second))
	s.action(oldTurn, "turn-old", "pending", "{}", "") // any pending row waits, as on the Mac

	answering := s.conversation("answering", 2, "")
	s.message(answering, 0, "assistant", "a", "complete", "turn-f", 10)
	s.lease(answering, "hub", "turn-f", chatNow.Add(-59*time.Second))
	s.action(answering, "turn-f", "applied", "{}", "")

	unread := s.conversation("unread", 3, "read_at = 5")
	s.message(unread, 0, "assistant", "a", "complete", "turn-c", 10)
	s.lease(unread, "hub", "turn-c", chatNow.Add(-61*time.Second)) // stale

	read := s.conversation("read", 4, "read_at = 10")
	s.message(read, 0, "assistant", "a", "complete", "turn-d", 10)
	s.action(read, "turn-d", "applied", "{}", "")

	never := s.conversation("no answer", 5, "")
	s.message(never, 0, "user", "q", "complete", "turn-e", 10)

	s.conversation("archived", 6, "archived_at = 1")
	s.conversation("discuss", 7, "context_type = 'target'")

	got := chatRecords(t, ChatList(chatReaderOf(d, nil), ChatListOptions{Grant: chatGranted, Models: func() []ChatModel { return nil }}))[ChatListID]
	states := map[string]string{}
	for _, c := range got["conversations"].([]any) {
		m := c.(map[string]any)
		states[m["title"].(string)] = m["state"].(string)
	}
	want := map[string]string{"all": "waiting", "old turn pending": "waiting", "answering": "answering", "unread": "unread", "read": "read", "no answer": "read"}
	if len(states) != len(want) {
		t.Fatalf("listed %v", states)
	}
	for k, v := range want {
		if states[k] != v {
			t.Errorf("%s: state %s, want %s", k, states[k], v)
		}
	}
}

// The panel's words beside the state (final re-review I5): the oldest
// pending approval's tool, the last answer's time (not updated_at, which a
// rename or a turn start moves) and unread whatever the state shows first.
func TestChatList_CarriesPendingToolLastAnswerAndUnread(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	waiting := s.conversation("waiting", 50, "")
	s.message(waiting, 0, "assistant", "a", "complete", "turn-a", 10)
	execID(t, d, `INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, turn_id, status, created_at)
		VALUES ('create_jira_issue', '{}', '', 'main', ?, 'turn-a', 'pending', '2000-01-02')`, waiting)
	execID(t, d, `INSERT INTO agent_actions (tool, args_json, reason, surface, conversation_id, turn_id, status, created_at)
		VALUES ('send_slack_message', '{}', '', 'main', ?, 'turn-a', 'pending', '2000-01-01')`, waiting)
	read := s.conversation("read", 40, "read_at = 30")
	s.message(read, 0, "assistant", "a", "complete", "turn-b", 20)
	never := s.conversation("no answer", 30, "")
	s.message(never, 0, "user", "q", "complete", "turn-c", 10)

	got := chatRecords(t, ChatList(chatReaderOf(d, nil), ChatListOptions{Grant: chatGranted, Models: func() []ChatModel { return nil }}))[ChatListID]
	rows := map[string]map[string]any{}
	for _, c := range got["conversations"].([]any) {
		m := c.(map[string]any)
		rows[m["title"].(string)] = m
	}
	w := rows["waiting"]
	if w["state"] != ChatStateWaiting || w["pending_tool"] != "send_slack_message" || w["unread"] != true || fmt.Sprint(w["last_answer_at"]) != "10" {
		t.Errorf("waiting row %v", w)
	}
	r := rows["read"]
	if fmt.Sprint(r["last_answer_at"]) != "20" || r["unread"] != nil || r["pending_tool"] != nil {
		t.Errorf("read row %v", r)
	}
	n := rows["no answer"]
	if n["last_answer_at"] != nil || n["unread"] != nil {
		t.Errorf("unanswered row %v", n)
	}
}

func TestChatList_ReadFailurePublishesError(t *testing.T) {
	d := openDB(t)
	src := ChatList(chatReaderOf(d, nil), ChatListOptions{Grant: chatGranted, Models: func() []ChatModel { return nil }})
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	got := chatRecords(t, src)[ChatListID]
	if got["error"] != chatListReadFailed || len(got["conversations"].([]any)) != 0 {
		t.Fatalf("payload = %v", got)
	}
}

// feedRig is the conversation chat_feed.json shows.
func feedRig(t *testing.T) (*db.DB, chatSeed, int64) {
	t.Helper()
	d := openDB(t)
	s := chatSeed{t, d}
	project := execID(t, d, `INSERT INTO chat_projects (name, created_at, updated_at) VALUES ('Acme launch', 1, 1)`)
	conv := s.conversation("Payments rollout", 1_700_000_300,
		"project_id = ?, routing_mode = 'pinned', provider = 'claude', model = 'opus', actual_provider = 'claude', actual_model = 'opus'", project)
	u1 := s.message(conv, 0, "user", "When does the payments rollout start?", "complete", "turn-1", 1_700_000_010)
	exec(t, d, `INSERT INTO chat_attachments (conversation_id, message_id, name, mime, size, path, sha256, created_at)
		VALUES (?, ?, 'plan.pdf', 'application/pdf', 2048, 'x', 'y', 1)`, conv, u1)
	s.message(conv, u1, "assistant", "An older answer.", "complete", "turn-0", 1_700_000_015)
	a1 := s.message(conv, u1, "assistant", "It slipped to Friday.", "complete", "turn-1", 1_700_000_020)
	exec(t, d, `INSERT INTO chat_turn_steps (message_id, seq, tool_id, name, ok, summary, sources_json, started_at)
		VALUES (?, 1, 't1', 'search_knowledge', 1, '2 results', ?, 1)`, a1, `[{"kind":"slack","title":"#payments","url":"https://example.com/p1","ref":"msg-1"}]`)
	exec(t, d, `UPDATE chat_conversations SET live_slack_since = ? WHERE id = ?`, a1, conv)
	u2 := s.message(conv, a1, "user", "Tell the team.", "complete", "turn-2", 1_700_000_030)
	a2 := s.message(conv, u2, "assistant", "I will post it once you approve.", "partial", "turn-2", 1_700_000_040)
	exec(t, d, `UPDATE chat_messages SET error_code = 'session_lost', error_message = 'The session ended.' WHERE id = ?`, a2)
	s.lease(conv, "hub", "turn-2", chatNow)
	s.action(conv, "turn-2", "pending", `{"text":"The rollout moved to Friday."}`, "Tell the team about the new date")
	s.action(conv, "turn-other", "pending", `{}`, "") // another turn: not in this feed
	exec(t, d, `INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content, created_at)
		VALUES (?, ?, 'rollout-plan', 1, 'document', 'Rollout plan', 'old', 1),
		       (?, ?, 'rollout-plan', 2, 'document', 'Rollout plan', '# Rollout plan', 2)`, conv, a1, conv, a2)
	return d, s, conv
}

func TestChatFeed_PayloadMatchesKitFixture(t *testing.T) {
	d, _, conv := feedRig(t)
	w := NewChatWatches()
	w.Watch(conv, ChatPurposeOpen, chatNow.Add(ChatOpenWatch))
	got := chatRecords(t, ChatFeed(chatReaderOf(d, nil), chatFeedOpts(w)))
	feed := got[idStr(conv)]
	if feed == nil {
		t.Fatalf("records %v", got)
	}
	assertWireShape(t, feed, kitFixture(t, "workbench/chat_feed.json"))
	msgs := feed["messages"].([]any)
	if len(msgs) != 4 || feed["has_more"] != false {
		t.Fatalf("%d messages, has_more %v", len(msgs), feed["has_more"])
	}
	answer := msgs[1].(map[string]any)
	if sib := answer["siblings"].(map[string]any); num(sib["index"]) != 2 || num(sib["count"]) != 2 {
		t.Errorf("siblings %v", sib)
	} else if ids, _ := sib["ids"].([]any); len(ids) != 2 || num(ids[1]) != num(answer["id"]) {
		t.Errorf("sibling ids %v, answer %v", sib["ids"], answer["id"])
	}
	if _, ok := msgs[0].(map[string]any)["siblings"].(map[string]any)["ids"]; ok {
		t.Error("an only child carries sibling ids")
	}
	actions := feed["actions"].([]any)
	if len(actions) != 1 || actions[0].(map[string]any)["args_sha256"] == "" {
		t.Errorf("actions %v", actions)
	}
	arts := feed["artifacts"].([]any)
	if len(arts) != 1 || num(arts[0].(map[string]any)["version"]) != 2 {
		t.Errorf("artifacts %v", arts)
	}
}

func TestChatFeed_CapsDropOldestThenArtifacts(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	conv := s.conversation("big", 1, "")
	var parent, last int64
	for i := range 60 {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		parent = s.message(conv, parent, role, strings.Repeat("x", 30_000), "complete", "turn", float64(i))
		last = parent
	}
	for i := range 4 {
		exec(t, d, `INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content, created_at)
			VALUES (?, ?, ?, 1, 'document', 'A', ?, 1)`, conv, last, "k"+idStr(int64(i)), strings.Repeat("y", 200_000))
	}
	w := NewChatWatches()
	w.Watch(conv, ChatPurposeOpen, chatNow.Add(ChatOpenWatch))
	items, err := ChatFeed(chatReaderOf(d, nil), chatFeedOpts(w)).Items(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("%d items, %v", len(items), err)
	}
	if n := len(items[0].Payload); n > MaxChatFeedBytes {
		t.Fatalf("payload %d bytes", n)
	}
	feed := decode(t, items[0].Payload)
	msgs := feed["messages"].([]any)
	if feed["has_more"] != true || len(msgs) == 0 || num(msgs[len(msgs)-1].(map[string]any)["id"]) != last {
		t.Fatalf("has_more %v, %d messages", feed["has_more"], len(msgs))
	}
	cut := 0
	for _, a := range feed["artifacts"].([]any) {
		if a.(map[string]any)["content_cut"] == true {
			cut++
			if _, ok := a.(map[string]any)["content"]; ok {
				t.Error("a cut artifact keeps its content")
			}
		}
	}
	if cut == 0 || cut == 4 {
		t.Errorf("%d of 4 artifacts cut", cut)
	}
}

func TestChatFeed_MessageTextCut40000(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	conv := s.conversation("long", 1, "")
	s.message(conv, 0, "assistant", strings.Repeat("é", 40_001), "complete", "turn", 1)
	w := NewChatWatches()
	w.Watch(conv, ChatPurposeOpen, chatNow.Add(ChatOpenWatch))
	m := chatRecords(t, ChatFeed(chatReaderOf(d, nil), chatFeedOpts(w)))[idStr(conv)]["messages"].([]any)[0].(map[string]any)
	if m["text_cut"] != true || runes(m["text"]) != MaxChatMessageText {
		t.Fatalf("text_cut %v, %d runes", m["text_cut"], runes(m["text"]))
	}
}

func liveFeedRig(t *testing.T, owner string) (*db.DB, int64, int64) {
	t.Helper()
	d := openDB(t)
	s := chatSeed{t, d}
	conv := s.conversation("live", 1, "")
	u := s.message(conv, 0, "user", "q", "complete", "turn-9", 1)
	a := s.message(conv, u, "assistant", "flushed", "partial", "turn-9", 2)
	exec(t, d, `INSERT INTO chat_turn_steps (message_id, seq, tool_id, name, summary, started_at) VALUES (?, 1, 't', 'old_step', '', 1)`, a)
	s.lease(conv, owner, "turn-9", chatNow)
	return d, conv, a
}

func TestChatFeed_HubTurnUsesLiveText(t *testing.T) {
	d, conv, _ := liveFeedRig(t, "hub")
	live := fakeLive{conv: conv, turnID: "turn-9", text: "streaming now", waiting: true, steps: []chatstore.Step{
		{Name: "search_knowledge", State: chatstore.StepSucceeded, Summary: "1 result", Sources: []chat.Source{{Kind: "kb", Title: "Doc", Ref: "r"}}},
		{Name: "list_messages", State: chatstore.StepRunning},
	}}
	w := NewChatWatches()
	w.Watch(conv, ChatPurposeOpen, chatNow.Add(ChatOpenWatch))
	feed := chatRecords(t, ChatFeed(chatReaderOf(d, live), chatFeedOpts(w)))[idStr(conv)]
	m := feed["messages"].([]any)[1].(map[string]any)
	steps := m["steps"].([]any)
	if m["text"] != "streaming now" || len(steps) != 2 || steps[0].(map[string]any)["ok"] != true {
		t.Fatalf("message %v", m)
	}
	if _, ok := steps[1].(map[string]any)["ok"]; ok {
		t.Error("a running step has no ok")
	}
	if lease := feed["conversation"].(map[string]any)["lease"].(map[string]any); lease["waiting_slot"] != true {
		t.Errorf("lease %v", lease)
	}
}

func TestChatFeed_DesktopTurnReadsDB(t *testing.T) {
	d, conv, _ := liveFeedRig(t, "desktop")
	w := NewChatWatches()
	w.Watch(conv, ChatPurposeOpen, chatNow.Add(ChatOpenWatch))
	feed := chatRecords(t, ChatFeed(chatReaderOf(d, fakeLive{conv: conv, turnID: "turn-other", text: "not this"}), chatFeedOpts(w)))[idStr(conv)]
	m := feed["messages"].([]any)[1].(map[string]any)
	if m["text"] != "flushed" || m["steps"].([]any)[0].(map[string]any)["name"] != "old_step" {
		t.Fatalf("message %v", m)
	}
}

// With no phone holding the chat grant (unlinked, or the grant turned off)
// every watch, page and search is dropped, so they are not back once a
// phone is granted again.
func TestChatFeed_UnlinkDropsWatches(t *testing.T) {
	d, _, conv := feedRig(t)
	granted := true
	w := NewChatWatches()
	o := chatFeedOpts(w)
	o.Grant = func() (bool, error) { return granted, nil }
	feed, page, search := ChatFeed(chatReaderOf(d, nil), o), ChatPage(chatReaderOf(d, nil), o), ChatSearch(chatReaderOf(d, nil), o)
	w.Watch(conv, ChatPurposeOpen, chatNow.Add(ChatOpenWatch))
	w.Pages.Request(ChatPageKey{Conversation: conv, Before: 12}, chatNow.Add(ChatRequestHold))
	w.Searches.Request("payments", chatNow.Add(ChatRequestHold))
	for _, src := range []slices.Source{feed, page, search} {
		if len(chatRecords(t, src)) != 1 {
			t.Fatalf("%s: not published while granted", src.Kind())
		}
	}
	granted = false
	for _, src := range []slices.Source{feed, page, search} {
		if len(chatRecords(t, src)) != 0 {
			t.Fatalf("%s: published without a chat phone", src.Kind())
		}
	}
	granted = true
	for _, src := range []slices.Source{feed, page, search} {
		if len(chatRecords(t, src)) != 0 {
			t.Fatalf("%s: a dropped request came back", src.Kind())
		}
	}
	if w.Open(conv, chatNow.Add(-time.Minute)) {
		t.Error("the open watch survived")
	}
}

func TestChatFeed_PrefetchRecordGoneAfter2Min(t *testing.T) {
	d, _, conv := feedRig(t)
	now := chatNow
	w := NewChatWatches()
	o := chatFeedOpts(w)
	o.Now = func() time.Time { return now }
	src := ChatFeed(chatReaderOf(d, nil), o)
	w.Watch(conv, ChatPurposePrefetch, chatNow.Add(ChatPrefetchHold))
	if w.Open(conv, chatNow.Add(-time.Minute)) {
		t.Fatal("a prefetch counts as looking")
	}
	now = chatNow.Add(ChatPrefetchHold - time.Second)
	if len(chatRecords(t, src)) != 1 {
		t.Fatal("the prefetched feed is not published")
	}
	now = chatNow.Add(ChatPrefetchHold)
	if len(chatRecords(t, src)) != 0 {
		t.Fatal("the prefetched feed outlived 2 minutes")
	}
}

func TestChatWatches_OpenAndRepeat(t *testing.T) {
	w := NewChatWatches()
	w.Watch(4, "", chatNow.Add(ChatOpenWatch)) // a missing purpose is open
	if !w.Open(4, chatNow) || w.Open(4, chatNow.Add(time.Second)) || w.Open(5, chatNow) {
		t.Fatal("open request time")
	}
	w.Watch(4, ChatPurposePrefetch, chatNow.Add(time.Hour))
	if w.Open(4, chatNow.Add(time.Second)) {
		t.Fatal("a later prefetch moved the open time")
	}
	w.Watch(4, ChatPurposeOpen, chatNow.Add(-time.Hour)) // an old repeat never shortens
	if got := w.activeFeeds(chatNow.Add(time.Hour - time.Second)); len(got) != 1 {
		t.Fatalf("active %v", got)
	}
}

func TestChatPage_SixtyBeforeID(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	conv := s.conversation("long", 1, "")
	var ids []int64
	var parent int64
	for i := range 150 {
		parent = s.message(conv, parent, "user", "m"+idStr(int64(i)), "complete", "t", float64(i))
		ids = append(ids, parent)
	}
	w := NewChatWatches()
	page := ChatPage(chatReaderOf(d, nil), chatFeedOpts(w))
	k := ChatPageKey{Conversation: conv, Before: ids[90]}
	w.Pages.Request(k, chatNow.Add(ChatRequestHold))
	w.Pages.Request(ChatPageKey{Conversation: conv, Before: ids[30]}, chatNow.Add(ChatRequestHold))
	got := chatRecords(t, page)
	p := got[ChatPageID(k)]
	msgs := p["messages"].([]any)
	if len(msgs) != 60 || num(msgs[0].(map[string]any)["id"]) != ids[30] || num(msgs[59].(map[string]any)["id"]) != ids[89] || p["has_more"] != true {
		t.Fatalf("page of %d, has_more %v", len(msgs), p["has_more"])
	}
	assertWireShape(t, p, kitFixture(t, "workbench/chat_page.json"))
	first := got[ChatPageID(ChatPageKey{Conversation: conv, Before: ids[30]})]
	if len(first["messages"].([]any)) != 30 || first["has_more"] != false {
		t.Fatalf("first page %v", first["has_more"])
	}
}

func TestChatSearch_RecordShape(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	conv := s.conversation("Rollout", 1, "")
	s.message(conv, 0, "assistant", "The payments rollout slipped to Friday. "+strings.Repeat("filler words here ", 30), "complete", "t", 1_700_000_020)
	notes := s.conversation("Weekly notes", 1_700_000_200, "")
	s.message(notes, 0, "user", "payments again", "complete", "t", 1)
	w := NewChatWatches()
	w.Searches.Request("payments", chatNow.Add(ChatRequestHold))
	got := chatRecords(t, ChatSearch(chatReaderOf(d, nil), chatFeedOpts(w)))[ChatSearchID("payments")]
	if got == nil {
		t.Fatal("no chat_search record")
	}
	assertWireShape(t, got, kitFixture(t, "workbench/chat_search.json"))
	hits := got["hits"].([]any)
	if len(hits) != 2 || got["query"] != "payments" {
		t.Fatalf("hits %v", hits)
	}
	for _, h := range hits {
		if runes(h.(map[string]any)["snippet"]) > MaxChatSearchSnippet {
			t.Errorf("snippet over the cap: %v", h)
		}
	}
	if ChatSearchID("payments") != "df384ae97c77ad30" {
		t.Errorf("ChatSearchID = %s (the Kit's ChatSearch.recordName must agree)", ChatSearchID("payments"))
	}
}

// Every chat source publishes only while a linked phone holds the chat
// grant (state.Store.AnyChatPhone).
func TestChatSources_OnlyWithChatGrant(t *testing.T) {
	d, _, conv := feedRig(t)
	dir := filepath.Join(t.TempDir(), "hub")
	st, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	w := NewChatWatches()
	o := ChatFeedOptions{Watches: w, Grant: st.AnyChatPhone, Now: func() time.Time { return chatNow }}
	list := ChatList(chatReaderOf(d, nil), ChatListOptions{Grant: st.AnyChatPhone, Models: func() []ChatModel { return nil }})
	srcs := []slices.Source{list, ChatFeed(chatReaderOf(d, nil), o), ChatPage(chatReaderOf(d, nil), o), ChatSearch(chatReaderOf(d, nil), o)}
	request := func() {
		w.Watch(conv, ChatPurposeOpen, chatNow.Add(ChatOpenWatch))
		w.Pages.Request(ChatPageKey{Conversation: conv, Before: 12}, chatNow.Add(ChatRequestHold))
		w.Searches.Request("payments", chatNow.Add(ChatRequestHold))
	}
	published := func() int {
		n := 0
		for _, s := range srcs {
			n += len(chatRecords(t, s))
		}
		return n
	}
	request()
	if n := published(); n != 0 {
		t.Fatalf("no phone linked: %d records", n)
	}
	if err := st.WithTx(context.Background(), func(tx *sql.Tx) error {
		return state.LinkDevice(tx, state.Device{ID: "AAAAAAAA-0000-4000-8000-0000000000C1", Name: "p", Scope: "private", LinkedAt: time.Unix(1, 0)})
	}); err != nil {
		t.Fatal(err)
	}
	request()
	if n := published(); n != 4 {
		t.Fatalf("a chat phone linked: %d records, want 4", n)
	}
	raw, err := sql.Open("sqlite3", filepath.Join(dir, state.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	if _, err := raw.Exec(`UPDATE devices SET chat_allowed = 0`); err != nil {
		t.Fatal(err)
	}
	if n := published(); n != 0 {
		t.Fatalf("the grant turned off: %d records", n)
	}
}

func idStr(v int64) string { return strconv.FormatInt(v, 10) }

// zwj is one grapheme of 25 UTF-8 bytes (a family emoji).
const zwj = "👩‍👩‍👧‍👦"

func feedRecord(t *testing.T, d *db.DB, conv int64) []byte {
	t.Helper()
	w := NewChatWatches()
	w.Watch(conv, ChatPurposeOpen, chatNow.Add(ChatOpenWatch))
	items, err := ChatFeed(chatReaderOf(d, nil), chatFeedOpts(w)).Items(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("%d items, %v", len(items), err)
	}
	if n := len(items[0].Payload); n > MaxChatFeedBytes {
		t.Fatalf("feed record %d bytes, over %d", n, MaxChatFeedBytes)
	}
	return items[0].Payload
}

// A newest message of 40 000 wide graphemes (~1 MB) alone is over the cap:
// its text is cut further by encoded bytes, never the record refused.
func TestChatFeed_WideGraphemesStayUnderCap(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	conv := s.conversation("wide", 1, "")
	u := s.message(conv, 0, "user", strings.Repeat(zwj, 1000), "complete", "turn-1", 1)
	a := s.message(conv, u, "assistant", strings.Repeat(zwj, 40_001), "complete", "turn-1", 2)
	feed := decode(t, feedRecord(t, d, conv))
	msgs := feed["messages"].([]any)
	last := msgs[len(msgs)-1].(map[string]any)
	if num(last["id"]) != a || last["text_cut"] != true || runes(last["text"]) == 0 {
		t.Fatalf("newest message %v cut %v", last["id"], last["text_cut"])
	}
}

// Escaped control characters (6 bytes each) in the text, the actions and
// the steps of one turn: the actions of dropped turns go, then the text is
// cut, the steps emptied and actions dropped until the record fits.
func TestChatFeed_EscapedTextActionsAndStepsStayUnderCap(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	conv := s.conversation("escaped", 1, "")
	ctl := strings.Repeat("\x01", 40_000)
	old := s.message(conv, 0, "user", ctl, "complete", "turn-old", 1)
	s.action(conv, "turn-old", "applied", `{"text":"old"}`, "")
	oldAnswer := s.message(conv, old, "assistant", ctl, "complete", "turn-old", 2)
	u := s.message(conv, oldAnswer, "user", ctl, "complete", "turn-new", 3)
	a := s.message(conv, u, "assistant", ctl, "partial", "turn-new", 4)
	for i := range 60 {
		exec(t, d, `INSERT INTO chat_turn_steps (message_id, seq, tool_id, name, summary, started_at) VALUES (?, ?, ?, 'step', ?, 1)`,
			a, i, "t"+idStr(int64(i)), strings.Repeat("\x02", 3000))
		s.action(conv, "turn-new", "pending", `{"text":"`+strings.Repeat(`\u0003`, 4000)+`"}`, "")
	}
	feed := decode(t, feedRecord(t, d, conv))
	msgs := feed["messages"].([]any)
	if feed["has_more"] != true || num(msgs[len(msgs)-1].(map[string]any)["id"]) != a {
		t.Fatalf("has_more %v, %d messages", feed["has_more"], len(msgs))
	}
	for _, x := range feed["actions"].([]any) {
		if strings.Contains(x.(map[string]any)["args_display"].(string), "old") {
			t.Error("an action of a dropped turn stayed")
		}
	}
}

// The edit cards of one answer alone are over the cap (a grapheme of a title
// may be many bytes): they go, the answer, its steps and its actions stay.
func TestChatEditedArtifactsStayUnderCap(t *testing.T) {
	title := strings.Repeat("e"+strings.Repeat("\u0301", 200), 200)
	msgs := func() []chatengine.FeedMessage {
		m := chatengine.FeedMessage{ID: 2, Role: "assistant", Text: "Changed it.", Status: "complete",
			Steps: []chatengine.FeedStep{{Name: "artifact_edit", Summary: "Edit"}}}
		m.RefitParts()
		for i := range 20 {
			m.EditedArtifacts = append(m.EditedArtifacts, chatengine.FeedEditedArtifact{
				Key: "k" + idStr(int64(i)), Kind: "document", Title: title, Version: 2, Passages: 1,
			})
		}
		return []chatengine.FeedMessage{m}
	}
	check := func(b []byte, err error) map[string]any {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if len(b) > MaxChatFeedBytes {
			t.Fatalf("record %d bytes, over %d", len(b), MaxChatFeedBytes)
		}
		rec := decode(t, b)
		m := rec["messages"].([]any)[0].(map[string]any)
		if m["text"] != "Changed it." || m["text_cut"] == true || len(m["steps"].([]any)) != 1 {
			t.Fatalf("the answer was cut before its edit cards: text %v, steps %v", m["text"], m["steps"])
		}
		if _, ok := m["edited_artifacts"]; ok {
			t.Error("the edit cards stayed")
		}
		return rec
	}
	in := msgs()
	if rec := check(encodeChatFeed(chatengine.Feed{Messages: in, Actions: []chatengine.FeedAction{{ID: 7}}})); len(rec["actions"].([]any)) != 1 {
		t.Error("an action was dropped before the edit cards")
	}
	if len(in[0].EditedArtifacts) != 20 {
		t.Error("the caller's messages were changed")
	}
	check(encodeChatPage(chatPagePayload{Messages: msgs()}))
}

func TestChatPage_WideGraphemesStayUnderCap(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	conv := s.conversation("wide page", 1, "")
	var parent int64
	var ids []int64
	for i := range 4 {
		parent = s.message(conv, parent, "user", strings.Repeat(zwj, 40_001), "complete", "t", float64(i))
		ids = append(ids, parent)
	}
	w := NewChatWatches()
	k := ChatPageKey{Conversation: conv, Before: ids[3]}
	w.Pages.Request(k, chatNow.Add(ChatRequestHold))
	items, err := ChatPage(chatReaderOf(d, nil), chatFeedOpts(w)).Items(context.Background())
	if err != nil || len(items) != 1 || len(items[0].Payload) > MaxChatFeedBytes {
		t.Fatalf("%d items, %v", len(items), err)
	}
	p := decode(t, items[0].Payload)
	msgs := p["messages"].([]any)
	if p["has_more"] != true || num(msgs[len(msgs)-1].(map[string]any)["id"]) != ids[2] {
		t.Fatalf("page %v", p["has_more"])
	}
}

func TestChatSearch_WideTitlesStayUnderCap(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	for i := range 60 {
		conv := s.conversation("payments "+strings.Repeat(zwj, 5000), float64(i), "")
		s.message(conv, 0, "user", "payments "+strings.Repeat(zwj+" \x01", 2000), "complete", "t", 1)
	}
	w := NewChatWatches()
	w.Searches.Request("payments", chatNow.Add(ChatRequestHold))
	items, err := ChatSearch(chatReaderOf(d, nil), chatFeedOpts(w)).Items(context.Background())
	if err != nil || len(items) != 1 || len(items[0].Payload) > MaxChatFeedBytes {
		t.Fatalf("%d items, %v, %d bytes", len(items), err, len(items[0].Payload))
	}
	for _, h := range decode(t, items[0].Payload)["hits"].([]any) {
		if uniseg.GraphemeClusterCount(h.(map[string]any)["title"].(string)) > maxChatLabel {
			t.Fatal("title not clipped")
		}
	}
}

// 200 conversations with very long titles of wide graphemes: titles and
// project names are clipped at 200 and the record stays within the cap.
func TestChatList_WideTitlesStayUnderCap(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	project := execID(t, d, `INSERT INTO chat_projects (name, created_at, updated_at) VALUES (?, 1, 1)`, strings.Repeat(zwj, 5000))
	for i := range 210 {
		conv := s.conversation(strings.Repeat(zwj, 5000), float64(i), "project_id = ?", project)
		s.message(conv, 0, "assistant", strings.Repeat(zwj, 500), "complete", "t", 1)
	}
	src := ChatList(chatReaderOf(d, nil), ChatListOptions{Grant: chatGranted, Models: func() []ChatModel { return nil }})
	items, err := src.Items(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("%d items, %v", len(items), err)
	}
	if n := len(items[0].Payload); n > MaxChatFeedBytes {
		t.Fatalf("chat_list record %d bytes, over %d", n, MaxChatFeedBytes)
	}
	list := decode(t, items[0].Payload)
	convs := list["conversations"].([]any)
	if len(convs) == 0 {
		t.Fatal("no conversation kept")
	}
	first := convs[0].(map[string]any)
	if uniseg.GraphemeClusterCount(first["title"].(string)) > maxChatLabel ||
		uniseg.GraphemeClusterCount(first["project"].(map[string]any)["name"].(string)) > maxChatLabel ||
		uniseg.GraphemeClusterCount(first["last_line"].(string)) > MaxChatLastLine {
		t.Fatal("a text is not clipped")
	}
	if num(first["id"]) != 210 {
		t.Errorf("the newest conversation must stay first, got %v", first["id"])
	}
}

// TestChatRequests_RepeatRebuilds: a chat_page or chat_search asked again
// within its hold (a Retry, a reopened screen) is built anew from the
// database, never the first request's copy (T5 handoff item 12).
func TestChatRequests_RepeatRebuilds(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	conv := s.conversation("Rollout", 1, "")
	s.message(conv, 0, "user", "payments first", "complete", "t", 1_700_000_020)
	w := NewChatWatches()
	src := ChatSearch(chatReaderOf(d, nil), chatFeedOpts(w))
	w.Searches.Request("payments", chatNow.Add(ChatRequestHold))
	hits := func() int {
		return len(chatRecords(t, src)[ChatSearchID("payments")]["hits"].([]any))
	}
	if n := hits(); n != 1 {
		t.Fatalf("first build: %d hits", n)
	}
	other := s.conversation("Notes", 2, "")
	s.message(other, 0, "user", "payments second", "complete", "t", 1_700_000_030)
	if n := hits(); n != 1 {
		t.Fatalf("a publish of the same request rebuilt it: %d hits", n)
	}
	w.Searches.Request("payments", chatNow.Add(ChatRequestHold))
	if n := hits(); n != 2 {
		t.Fatalf("the repeated request served the old record: %d hits", n)
	}
}

// TestChatRequests_ExpiredThenRepeatedRebuilds: a key that expired (its
// generation dropped by an Active read, e.g. the hub's chat timer) and is
// asked again before the source prunes its cache gets a new record, never
// the expired request's copy.
func TestChatRequests_ExpiredThenRepeatedRebuilds(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	conv := s.conversation("Rollout", 1, "")
	s.message(conv, 0, "user", "payments first", "complete", "t", 1_700_000_020)
	w := NewChatWatches()
	now := chatNow
	o := chatFeedOpts(w)
	o.Now = func() time.Time { return now }
	src := ChatSearch(chatReaderOf(d, nil), o)
	w.Searches.Request("payments", now.Add(ChatRequestHold))
	if n := len(chatRecords(t, src)[ChatSearchID("payments")]["hits"].([]any)); n != 1 {
		t.Fatalf("first build: %d hits", n)
	}
	other := s.conversation("Notes", 2, "")
	s.message(other, 0, "user", "payments second", "complete", "t", 1_700_000_030)
	now = now.Add(ChatRequestHold)
	if got := w.Searches.Active(now); len(got) != 0 { // expired: its generation goes
		t.Fatalf("still active: %v", got)
	}
	w.Searches.Request("payments", now.Add(ChatRequestHold))
	if n := len(chatRecords(t, src)[ChatSearchID("payments")]["hits"].([]any)); n != 2 {
		t.Fatalf("the repeat after expiry served the old record: %d hits", n)
	}
}

// A Discuss chat (context_type set) is not a main chat: a watch on its id
// publishes no feed record and a page request gets an empty page (iPhone
// chat spec §1).
func TestChatFeedAndPage_DiscussChatNotPublished(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	conv := s.conversation("Standup", 1, "context_type = 'meeting', context_id = '7'")
	u := s.message(conv, 0, "user", "q", "complete", "t", 1)
	a := s.message(conv, u, "assistant", "secret answer", "complete", "t", 2)
	w := NewChatWatches()
	w.Watch(conv, ChatPurposeOpen, chatNow.Add(ChatOpenWatch))
	if got := chatRecords(t, ChatFeed(chatReaderOf(d, nil), chatFeedOpts(w))); len(got) != 0 {
		t.Fatalf("feed records %v", got)
	}
	k := ChatPageKey{Conversation: conv, Before: a}
	w.Pages.Request(k, chatNow.Add(ChatRequestHold))
	page := chatRecords(t, ChatPage(chatReaderOf(d, nil), chatFeedOpts(w)))[ChatPageID(k)]
	if msgs := page["messages"].([]any); len(msgs) != 0 {
		t.Fatalf("page of a Discuss chat has %d messages", len(msgs))
	}
}

// An oversized artifact title, attachment name and error message (each
// alone over the cap) are clipped at maxChatLabel graphemes and an artifact
// with an oversized key is left out (keys stay exact), so the feed and the
// page stay under MaxChatFeedBytes.
func TestChatFeed_OversizedLabelsClipped(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	conv := s.conversation("labels", 1, "")
	huge := strings.Repeat(zwj, 30_000) // ~750 KB
	u := s.message(conv, 0, "user", "q", "complete", "turn-1", 1)
	exec(t, d, `INSERT INTO chat_attachments (conversation_id, message_id, name, mime, size, path, sha256, created_at)
		VALUES (?, ?, ?, 'text/plain', 1, 'x', 'y', 1)`, conv, u, huge)
	a := s.message(conv, u, "assistant", "a", "error", "turn-1", 2)
	exec(t, d, `UPDATE chat_messages SET error_code = 'provider_error', error_message = ? WHERE id = ?`, huge, a)
	exec(t, d, `INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content, created_at)
		VALUES (?, ?, ?, 1, 'document', 'Too long a key', 'x', 1),
		       (?, ?, 'rollout-plan', 1, 'document', ?, 'x', 2)`, conv, a, huge, conv, a, huge)
	last := s.message(conv, a, "user", "next", "complete", "turn-2", 3)

	feed := decode(t, feedRecord(t, d, conv))
	arts := feed["artifacts"].([]any)
	if len(arts) != 1 {
		t.Fatalf("%d artifacts: the row with an oversized key is left out", len(arts))
	}
	art := arts[0].(map[string]any)
	if art["key"] != "rollout-plan" {
		t.Fatalf("key %v: a normal key stays exact", art["key"])
	}
	msgs := feed["messages"].([]any)
	att := msgs[0].(map[string]any)["attachments"].([]any)[0].(map[string]any)
	for name, v := range map[string]any{
		"artifact title": art["title"], "attachment name": att["name"],
		"error message": msgs[1].(map[string]any)["error_message"],
	} {
		if n := uniseg.GraphemeClusterCount(v.(string)); n != maxChatLabel {
			t.Errorf("%s: %d graphemes", name, n)
		}
	}

	w := NewChatWatches()
	k := ChatPageKey{Conversation: conv, Before: last}
	w.Pages.Request(k, chatNow.Add(ChatRequestHold))
	items, err := ChatPage(chatReaderOf(d, nil), chatFeedOpts(w)).Items(context.Background())
	if err != nil || len(items) != 1 || len(items[0].Payload) > MaxChatFeedBytes {
		t.Fatalf("page: %d items, %v", len(items), err)
	}
}

func approvalIDs(msgs []any) map[int64]bool {
	out := map[int64]bool{}
	for _, m := range msgs {
		for _, p := range m.(map[string]any)["parts"].([]any) {
			part := p.(map[string]any)
			if part["kind"] == "approval" {
				out[num(part["payload"].(map[string]any)["id"])] = true
			}
		}
	}
	return out
}

// Many large approvals on one turn: the flat actions are dropped to fit and
// their copies in the approval parts go with them, so the record stays under
// the cap and the two agree.
func TestChatFeed_ManyLargeApprovalsStayUnderCap(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	conv := s.conversation("approvals", 1, "")
	u := s.message(conv, 0, "user", "do it", "complete", "turn-1", 1)
	s.message(conv, u, "assistant", "proposals", "complete", "turn-1", 2)
	for range 200 {
		s.action(conv, "turn-1", "pending", `{"text":"`+strings.Repeat(`\u0003`, 4000)+`"}`, "")
	}
	rec := feedRecord(t, d, conv)
	if len(rec) > MaxChatFeedBytes {
		t.Fatalf("feed record %d bytes, over %d", len(rec), MaxChatFeedBytes)
	}
	feed := decode(t, rec)
	flat := map[int64]bool{}
	for _, a := range feed["actions"].([]any) {
		flat[num(a.(map[string]any)["id"])] = true
	}
	parts := approvalIDs(feed["messages"].([]any))
	for id := range parts {
		if !flat[id] {
			t.Errorf("approval part %d outlived its dropped flat action", id)
		}
	}
	if len(flat) == 0 || len(flat) == 200 {
		t.Fatalf("%d actions kept: the test must exercise the cut", len(flat))
	}
}

// A page has no flat actions: its approval parts are cut themselves.
func TestChatPage_ManyLargeApprovalsStayUnderCap(t *testing.T) {
	d := openDB(t)
	s := chatSeed{t, d}
	conv := s.conversation("approvals page", 1, "")
	var parent int64
	var ids []int64
	for i := range 3 {
		turn := "turn-" + idStr(int64(i))
		parent = s.message(conv, parent, "assistant", "x", "complete", turn, float64(i))
		ids = append(ids, parent)
		for range 200 {
			s.action(conv, turn, "pending", `{"text":"`+strings.Repeat(`\u0003`, 4000)+`"}`, "")
		}
	}
	w := NewChatWatches()
	w.Pages.Request(ChatPageKey{Conversation: conv, Before: ids[2]}, chatNow.Add(ChatRequestHold))
	items, err := ChatPage(chatReaderOf(d, nil), chatFeedOpts(w)).Items(context.Background())
	if err != nil || len(items) != 1 || len(items[0].Payload) > MaxChatFeedBytes {
		t.Fatalf("%d items, %v", len(items), err)
	}
}

// TestChatSources_NoChatTablesInChangeWatch: the data_version watch reads no
// chat_* table (every chat write goes through the daemon's engine, whose
// OnChange publishes the chat kinds); agent_actions stays, as a session's
// MCP process writes a proposal.
func TestChatSources_NoChatTablesInChangeWatch(t *testing.T) {
	for table := range ChangeTables {
		if strings.HasPrefix(table, "chat_") {
			t.Errorf("ChangeTables watches %s", table)
		}
	}
	feeds := map[slices.Kind]bool{}
	for _, k := range ChangeTables["agent_actions"] {
		feeds[k] = true
	}
	if !feeds[slices.KindChatFeed] || !feeds[slices.KindChatList] {
		t.Fatalf("agent_actions feeds %v", ChangeTables["agent_actions"])
	}
}

// TestChatFeedSource_PartsWithPayloadAndFlatFields: the relay's chat_feed is
// read from the engine with every part's payload and fallback and the flat
// fields beside them (D21: the relay phone is a nil Client).
func TestChatFeedSource_PartsWithPayloadAndFlatFields(t *testing.T) {
	d, _, conv := feedRig(t)
	eng := chatengine.New(chatengine.Config{Exe: "/usr/bin/false", DB: d, Clock: func() time.Time { return chatNow }})
	t.Cleanup(func() { _ = eng.Close(context.Background()) })
	w := NewChatWatches()
	w.Watch(conv, ChatPurposeOpen, chatNow.Add(ChatOpenWatch))
	feed := chatRecords(t, ChatFeed(eng, chatFeedOpts(w)))[idStr(conv)]
	if feed == nil {
		t.Fatal("no feed record")
	}
	if acts, _ := feed["actions"].([]any); len(acts) != 1 {
		t.Fatalf("flat actions %v", feed["actions"])
	}
	kinds := map[string]bool{}
	for _, m := range feed["messages"].([]any) {
		msg := m.(map[string]any)
		if _, ok := msg["text"].(string); !ok {
			t.Errorf("message %v has no flat text", msg["id"])
		}
		parts, _ := msg["parts"].([]any)
		if len(parts) == 0 {
			t.Errorf("message %v has no parts", msg["id"])
		}
		for _, p := range parts {
			part := p.(map[string]any)
			kind, _ := part["kind"].(string)
			if part["payload"] == nil {
				t.Errorf("message %v: part %s without its payload", msg["id"], kind)
			}
			if part["fallback"] == nil {
				t.Errorf("message %v: part %s without its fallback", msg["id"], kind)
			}
			kinds[kind] = true
		}
	}
	if !kinds["text"] || !kinds["approval"] {
		t.Errorf("part kinds %v: want text and the turn's approval", kinds)
	}
}

// helperFeed is a chat whose answer has text, one step and two helpers with
// sources.
func helperFeed(t *testing.T, helperTitle string) chatengine.Feed {
	t.Helper()
	d := openDB(t)
	s := chatSeed{t, d}
	conv := s.conversation("notes", 1, "")
	msg := s.message(conv, 0, "assistant", strings.Repeat("x", 30_000), "complete", "turn", 1)
	exec(t, d, `INSERT INTO chat_turn_steps (message_id, seq, tool_id, name, ok, started_at) VALUES (?, 0, 'h0', 'Agent', 1, 1)`, msg)
	for i := range 2 {
		h := execID(t, d, `INSERT INTO chat_turn_helpers (message_id, seq, tool_id, description, status, started_at, ended_at)
			VALUES (?, ?, ?, 'Read the notes', 'done', 1, 2)`, msg, i, "h"+idStr(int64(i)))
		exec(t, d, `INSERT INTO chat_turn_helper_events (helper_id, seq, event_key, kind, name, ok, sources_json, started_at, ended_at)
			VALUES (?, 0, 'k', 'tool', 'Read', 1, ?, 1, 2)`, h, `[{"kind":"slack","title":"`+helperTitle+`","ref":"r`+idStr(int64(i))+`"}]`)
	}
	f, err := chatReaderOf(d, nil).Feed(context.Background(), conv, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Messages[0].Helpers) != 2 {
		t.Fatalf("%d helpers read", len(f.Messages[0].Helpers))
	}
	return f
}

// withoutHelperData is msgs as if the answers had started no helper.
func withoutHelperData(msgs []chatengine.FeedMessage) []chatengine.FeedMessage {
	out := append([]chatengine.FeedMessage(nil), msgs...)
	for i := range out {
		out[i].Helpers, out[i].HelpersMore = nil, 0
		out[i].DropHelperSources()
	}
	return out
}

// cutSourcesParts takes the sources parts out of a decoded feed or page and
// counts them.
func cutSourcesParts(payload map[string]any) int {
	n := 0
	for _, m := range payload["messages"].([]any) {
		msg := m.(map[string]any)
		parts := msg["parts"].([]any)
		msg["parts"] = stdslices.DeleteFunc(parts, func(p any) bool { return p.(map[string]any)["kind"] == chatengine.PartSources })
		n += len(parts) - len(msg["parts"].([]any))
	}
	return n
}

var chatEncoders = map[string]func(chatengine.Feed) ([]byte, error){
	"feed": encodeChatFeed,
	"page": func(f chatengine.Feed) ([]byte, error) { return encodeChatPage(chatPagePayload{Messages: f.Messages}) },
}

// TestChatFeedSource_NoHelpers: the phone's feed and pages carry no helper,
// and the size limit never sees one: but for the sources its helpers read,
// the record is that of the same chat without helpers.
func TestChatFeedSource_NoHelpers(t *testing.T) {
	small := helperFeed(t, "Notes")
	// Helpers alone over the record's limit must not cost the phone a message.
	big := helperFeed(t, "Notes")
	for range 50 {
		h := big.Messages[0].Helpers[0]
		h.Description = strings.Repeat("d", MaxChatFeedBytes/40)
		big.Messages[0].Helpers = append(big.Messages[0].Helpers, h)
	}
	big.Messages[0].HelpersMore = 3
	first := withoutHelperData(big.Messages)[0]
	big.Messages = append([]chatengine.FeedMessage{first}, big.Messages...)
	for name, f := range map[string]chatengine.Feed{"small": small, "helpers over the limit": big} {
		bare := f
		bare.Messages = withoutHelperData(f.Messages)
		for kind, encode := range chatEncoders {
			with, err := encode(f)
			if err != nil {
				t.Fatal(err)
			}
			without, err := encode(bare)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(with), `"helpers`) {
				t.Errorf("%s %s carries helpers", name, kind)
			}
			got, want := decode(t, with), decode(t, without)
			if g, w := cutSourcesParts(got), cutSourcesParts(want); g != 1 || w != 0 {
				t.Errorf("%s %s: %d sources parts, %d in the bare copy: want 1 and 0", name, kind, g, w)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s %s: %d bytes with helpers, %d without, and more than the sources differs", name, kind, len(with), len(without))
			}
		}
		if len(f.Messages[len(f.Messages)-1].Helpers) == 0 {
			t.Errorf("%s: the engine's copy lost its helpers", name)
		}
	}
}

// TestChatFeed_HelperSourcesGoFirst: over the limit, the sources only helpers
// read are dropped before a message, an artifact's content or any text is.
// These are too large to come back, so the bytes are those of the chat
// without them.
func TestChatFeed_HelperSourcesGoFirst(t *testing.T) {
	f := helperFeed(t, strings.Repeat("s", MaxChatFeedBytes/3))
	older := withoutHelperData(f.Messages)[0]
	f.Messages = []chatengine.FeedMessage{older, older, f.Messages[0]}
	content := strings.Repeat("c", 120_000)
	f.Artifacts = []chatengine.FeedArtifact{{Key: "plan", Kind: "document", Title: "Plan", Version: 1, Content: &content}}
	bare := f
	bare.Messages = withoutHelperData(f.Messages)
	for kind, encode := range chatEncoders {
		b, err := encode(f)
		if err != nil {
			t.Fatal(err)
		}
		want, err := encode(bare)
		if err != nil {
			t.Fatal(err)
		}
		got := decode(t, b)
		if string(b) != string(want) {
			t.Errorf("%s: %d messages in %d bytes; the same chat without the sources has %d bytes", kind, len(got["messages"].([]any)), len(b), len(want))
		}
		if len(got["messages"].([]any)) != 3 || got["has_more"] != false || strings.Contains(string(b), `"content_cut":true`) || strings.Contains(string(b), `"text_cut":true`) {
			t.Errorf("%s: something was cut though the chat fits without the sources", kind)
		}
		if kind == "feed" && !strings.Contains(string(b), content) {
			t.Error("the artifact's content was cut")
		}
	}
	if c := f.Messages[2]; !c.DropHelperSources() {
		t.Error("the engine's copy lost its sources")
	}
}

// TestChatFeed_HelperSourcesComeBack: over the limit, the messages and their
// contents are cut as if no helper had read a source; then each message, the
// newest first, gets its helpers' sources back if they still fit whole.
func TestChatFeed_HelperSourcesComeBack(t *testing.T) {
	const none, small, half, huge = 0, 8_000, MaxChatFeedBytes / 10, MaxChatFeedBytes / 2
	times := func(n, v int) []int { return stdslices.Repeat([]int{v}, n) }
	for name, tc := range map[string]struct {
		titles   []int // a source title's length, by message, oldest first
		artifact int
		kept     int
		want     []bool // of the kept messages of the feed: has its sources
	}{
		"slightly over: the newest keeps them":    {titles: []int{half, half}, kept: 2, want: []bool{false, true}},
		"the newest's do not fit, the older's do": {titles: []int{small, none, huge}, kept: 3, want: []bool{true, false, false}},
		"old messages go, the newest keeps them":  {titles: times(10, small), kept: 6, want: []bool{false, false, false, false, false, true}},
		"an artifact is cut, not for a source":    {titles: []int{small}, artifact: MaxChatFeedBytes, kept: 1, want: []bool{true}},
	} {
		var f chatengine.Feed
		for _, n := range tc.titles {
			one := helperFeed(t, strings.Repeat("s", n))
			if n == none {
				one.Messages = withoutHelperData(one.Messages)
			}
			f.Messages = append(f.Messages, one.Messages...)
		}
		if tc.artifact > 0 {
			content := strings.Repeat("c", tc.artifact)
			f.Artifacts = []chatengine.FeedArtifact{{Key: "plan", Kind: "document", Title: "Plan", Version: 1, Content: &content}}
		}
		bare := f
		bare.Messages = withoutHelperData(f.Messages)
		for kind, encode := range chatEncoders {
			b, err := encode(f)
			if err != nil {
				t.Fatal(err)
			}
			if len(b) > MaxChatFeedBytes {
				t.Errorf("%s, %s: %d bytes", name, kind, len(b))
			}
			want, err := encode(bare)
			if err != nil {
				t.Fatal(err)
			}
			got, without := decode(t, b), decode(t, want)
			var has []bool
			for _, m := range got["messages"].([]any) {
				has = append(has, cutSourcesParts(map[string]any{"messages": []any{m}}) == 1)
			}
			if len(has) != tc.kept || !stdslices.Equal(has, tc.want) {
				t.Errorf("%s, %s: the messages sent have sources %v, want %v (%d bytes, %d without)", name, kind, has, tc.want, len(b), len(want))
			}
			if !reflect.DeepEqual(got, without) {
				t.Errorf("%s, %s: more than the sources differs from the chat without them", name, kind)
			}
		}
		for i, n := range tc.titles {
			if c := f.Messages[i]; c.DropHelperSources() != (n != none) {
				t.Errorf("%s: the engine's copy of message %d lost its sources", name, i)
			}
		}
	}
}

// TestChatFeed_HelperSourcesGoBeforeText: over the limit, the sources of the
// helpers are dropped before any text of the answer is cut.
func TestChatFeed_HelperSourcesGoBeforeText(t *testing.T) {
	f := helperFeed(t, strings.Repeat("s", MaxChatFeedBytes/3))
	for kind, encode := range map[string]func() ([]byte, error){
		"feed": func() ([]byte, error) { return encodeChatFeed(f) },
		"page": func() ([]byte, error) { return encodeChatPage(chatPagePayload{Messages: f.Messages}) },
	} {
		b, err := encode()
		if err != nil {
			t.Fatal(err)
		}
		if len(b) > MaxChatFeedBytes {
			t.Errorf("%s: %d bytes", kind, len(b))
		}
		m := decode(t, b)["messages"].([]any)[0].(map[string]any)
		if runes(m["text"]) != 30_000 || m["text_cut"] != false || len(m["steps"].([]any)) != 1 {
			t.Errorf("%s: text %d runes, cut %v, steps %v", kind, runes(m["text"]), m["text_cut"], m["steps"])
		}
	}
}
