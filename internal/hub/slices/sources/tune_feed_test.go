package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"watchtower/internal/chatengine"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/providers"
	"watchtower/internal/tower/api"
)

// tuneSeed writes Inbox Tune rows as a composed `ai query --persist` turn
// leaves them: linear rows (no parent, no leaf), each turn's owner row and
// reply sharing its turn id.
type tuneSeed struct {
	t *testing.T
	d *db.DB
}

func (s tuneSeed) conversation(folder string) int64 {
	s.t.Helper()
	return execID(s.t, s.d, `INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', 'inbox_tuning', ?, 1, 1)`, folder)
}

func (s tuneSeed) turn(conv int64, turn, owner, reply, status string) (ownerID, replyID int64) {
	s.t.Helper()
	ownerID = execID(s.t, s.d, `INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', ?, 2, ?)`,
		conv, owner, turn)
	replyID = execID(s.t, s.d, `INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, status)
		VALUES (?, 'assistant', ?, 3, ?, ?)`, conv, reply, turn, status)
	return ownerID, replyID
}

func (s tuneSeed) step(message int64, seq int, summary string) {
	s.t.Helper()
	exec(s.t, s.d, `INSERT INTO chat_turn_steps (message_id, seq, tool_id, name, ok, summary, started_at)
		VALUES (?, ?, ?, 'inbox_overview', 1, ?, 3)`, message, seq, "tool-"+strconv.Itoa(seq), summary)
}

func (s tuneSeed) proposal(conv int64, turn, tool, status string) int64 {
	s.t.Helper()
	return execID(s.t, s.d, `INSERT INTO agent_actions (tool, args_json, surface, conversation_id, turn_id, status)
		VALUES (?, '{}', 'inbox_tuning', ?, ?, ?)`, tool, conv, turn, status)
}

// line is an applied line of a goal chat to an agent and its message row.
func (s tuneSeed) line(conv int64, turn string) (message int64) {
	s.t.Helper()
	wb, err := s.d.CreateWorkbench("acme", s.t.TempDir())
	if err != nil {
		s.t.Fatal(err)
	}
	message, err = s.d.InsertSessionMessage(context.Background(), db.SessionMessage{WorkbenchID: wb, Kind: "message", Text: "run the tests"})
	if err != nil {
		s.t.Fatal(err)
	}
	exec(s.t, s.d, `INSERT INTO agent_actions (tool, args_json, surface, conversation_id, turn_id, status, result_json)
		VALUES ('watchman_agent_line', '{}', 'watchman', ?, ?, 'applied', ?)`, conv, turn, fmt.Sprintf(`{"message_id":%d}`, message))
	return message
}

func (s tuneSeed) outcome(message, conv int64, outcome string, line int64) {
	s.t.Helper()
	var l any
	if line != 0 {
		l = line
	}
	exec(s.t, s.d, `INSERT INTO instruction_chat_outcomes (message_id, conversation_id, outcome, line_id, added_at)
		VALUES (?, ?, ?, ?, '2026-11-30T10:00:00Z')`, message, conv, outcome, l)
}

func (s tuneSeed) ledger(message, conv int64, line string) int64 {
	s.t.Helper()
	return execID(s.t, s.d, `INSERT INTO instruction_chat_lines (line, conversation_id, message_id, added_at)
		VALUES (?, ?, ?, '2026-11-30T10:00:00Z')`, line, conv, message)
}

// fakeTuneTurns is the runner's side of the record: which conversation's
// running turn is the hub's own, and the hub child's last save_error line.
type fakeTuneTurns struct {
	hub    map[int64]string
	notice map[int64]string
}

func (f fakeTuneTurns) HubTurn(conv int64) (turn, device string, ok bool) {
	turn, ok = f.hub[conv]
	if ok {
		device = "phone-" + turn
	}
	return turn, device, ok
}
func (f fakeTuneTurns) Notice(conv int64) string { return f.notice[conv] }

type tuneRig struct {
	d       *db.DB
	seed    tuneSeed
	w       *ChatWatches
	granted bool
	on      bool
	locks   string
	turns   fakeTuneTurns
}

func newTuneRig(t *testing.T) *tuneRig {
	t.Helper()
	d := openDB(t)
	return &tuneRig{d: d, seed: tuneSeed{t, d}, w: NewChatWatches(), granted: true, on: true, locks: t.TempDir(),
		turns: fakeTuneTurns{hub: map[int64]string{}, notice: map[int64]string{}}}
}

func (r *tuneRig) lockPath(conv int64) (string, error) {
	return filepath.Join(r.locks, "chat_turns", strconv.FormatInt(conv, 10)+".lock"), nil
}

func (r *tuneRig) source() *TuneFeedSource {
	return TuneFeed(r.d, TuneFeedOptions{
		Watches:   r.w,
		Grant:     func() (bool, error) { return r.granted, nil },
		Available: func() bool { return r.on },
		LockPath:  r.lockPath,
		Turns:     r.turns,
		Now:       func() time.Time { return chatNow },
	})
}

func (r *tuneRig) watch(conv int64) { r.w.Watch(conv, ChatPurposeOpen, chatNow.Add(ChatOpenWatch)) }

// tuneFeedWire is the tune_feed payload as the phone decodes it.
type tuneFeedWire struct {
	Feed      chatengine.Feed `json:"feed"`
	Running   bool            `json:"running"`
	Stoppable bool            `json:"stoppable"`
	TurnID    string          `json:"turn_id"`
	StartedBy string          `json:"started_by"`
	// RunningMessageID is a pointer so a test tells an omitted key from 0.
	RunningMessageID *int64                  `json:"running_message_id"`
	Routing          *chatengine.FeedRouting `json:"routing"`
	Models           []chatengine.ChatModel  `json:"models"`
	Proposals        []struct {
		ActionID  int64  `json:"action_id"`
		Tool      string `json:"tool"`
		Status    string `json:"status"`
		MessageID int64  `json:"message_id"`
		Line      string `json:"line"`
		Previous  string `json:"previous"`
		StateText string `json:"state_text"`
		Card      string `json:"card"`
	} `json:"proposals"`
	Notice string `json:"notice"`
	More   bool   `json:"more"`
}

func (r *tuneRig) records(t *testing.T) map[string]tuneFeedWire {
	t.Helper()
	items, err := r.source().Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]tuneFeedWire{}
	for _, it := range items {
		var f tuneFeedWire
		if err := json.Unmarshal(it.Payload, &f); err != nil {
			t.Fatalf("record %s: %v", it.ID, err)
		}
		if len(it.Payload) > MaxTuneFeedBytes {
			t.Fatalf("record %s is %d bytes", it.ID, len(it.Payload))
		}
		out[it.ID] = f
	}
	return out
}

func partOf(m chatengine.FeedMessage, kind string) (chatengine.Part, bool) {
	for _, p := range m.Parts {
		if p.Kind == kind {
			return p, true
		}
	}
	return chatengine.Part{}, false
}

func TestTuneFeed_PublishedOnlyWhileWatchedAndGranted(t *testing.T) {
	r := newTuneRig(t)
	conv := r.seed.conversation("7")
	r.seed.turn(conv, "hub-a", "Show me the noise", "Here it is", "complete")
	if got := r.records(t); len(got) != 0 {
		t.Fatalf("unwatched: %v", got)
	}
	r.watch(conv)
	got := r.records(t)[idStr(conv)]
	if got.Feed.Conversation.ID != conv || len(got.Feed.Messages) != 2 {
		t.Fatalf("watched: %+v", got)
	}
	r.granted = false
	if got := r.records(t); len(got) != 0 {
		t.Fatalf("no phone holds chat: %v", got)
	}
	r.granted = true
	if got := r.records(t); len(got) != 0 {
		t.Fatalf("a grant given later sees no old watch: %v", got)
	}
	r.w.Watch(conv, ChatPurposePrefetch, chatNow.Add(ChatPrefetchHold))
	if got := r.records(t); len(got) != 1 {
		t.Fatalf("a prefetch publishes: %v", got)
	}
	lapsed := chatNow.Add(ChatOpenWatch)
	src := r.source()
	src.o.Now = func() time.Time { return lapsed }
	items, err := src.Items(context.Background())
	if err != nil || len(items) != 0 {
		t.Fatalf("a lapsed watch: %d items, %v", len(items), err)
	}
}

// TestTuneFeed_RefusesANonTuneConversation: a main chat or any other
// embedded chat is never published as a Tune record.
func TestTuneFeed_RefusesANonTuneConversation(t *testing.T) {
	r := newTuneRig(t)
	main := execID(t, r.d, `INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('Main', 1, 1)`)
	target := execID(t, r.d, `INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('Target', 'target', '7', 1, 1)`)
	for _, conv := range []int64{main, target} {
		exec(t, r.d, `INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id) VALUES (?, 'user', 'secret', 2, 't')`, conv)
		r.watch(conv)
	}
	r.watch(999)
	if got := r.records(t); len(got) != 0 {
		t.Fatalf("published %v", got)
	}
}

// The Watchman chat is served through the same record.
func TestTuneFeed_ServesTheWatchmanChat(t *testing.T) {
	r := newTuneRig(t)
	conv := r.seed.conversation("31")
	exec(t, r.d, `UPDATE chat_conversations SET context_type = 'watchman_goal' WHERE id = ?`, conv)
	r.seed.turn(conv, "hub-K1", "How far?", "Two criteria left", "complete")
	r.watch(conv)
	if got, ok := r.records(t)[idStr(conv)]; !ok || len(got.Feed.Messages) != 2 {
		t.Fatalf("record %+v", got)
	}
}

// A Watchman row whose key this build has no meaning for is a plain note on
// the phone: shown, listed in notes, and nothing of its key goes out for the
// phone to read a decision from.
func TestTuneFeed_UnknownWatchmanKeyIsAPlainNote(t *testing.T) {
	r := newTuneRig(t)
	conv := r.seed.conversation("31")
	exec(t, r.d, `UPDATE chat_conversations SET context_type = 'watchman_goal' WHERE id = ?`, conv)
	note := execID(t, r.d, `INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, client_key)
		VALUES (?, 'assistant', 'A line', 4, '', 'watchman:session:3:waiting:x')`, conv)
	r.watch(conv)
	items, err := r.source().Items(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("%d items, %v", len(items), err)
	}
	var got TuneFeedPayload
	if err := json.Unmarshal(items[0].Payload, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Feed.Messages) != 1 || got.Feed.Messages[0].ID != note || got.Feed.Messages[0].Text != "A line" {
		t.Errorf("messages %+v, want the note", got.Feed.Messages)
	}
	if !slices.Equal(got.Notes, []int64{note}) {
		t.Errorf("notes %v, want [%d]", got.Notes, note)
	}
	if len(got.Proposals) != 0 || strings.Contains(string(items[0].Payload), "waiting:x") {
		t.Errorf("payload %s, want no decision and no key", items[0].Payload)
	}
}

func TestTuneFeed_RunningFollowsTheLock(t *testing.T) {
	r := newTuneRig(t)
	conv := r.seed.conversation("7")
	r.seed.turn(conv, "mac-1", "Tune it", "", "partial")
	r.watch(conv)
	if got := r.records(t)[idStr(conv)]; got.Running {
		t.Fatal("no lock file: running")
	}
	path, _ := r.lockPath(conv)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	release, err := fsutil.LockFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	got := r.records(t)[idStr(conv)]
	if !got.Running || got.Stoppable || got.TurnID != "" || got.StartedBy != "" {
		t.Fatalf("a Mac turn holds the lock: running %v stoppable %v turn %q", got.Running, got.Stoppable, got.TurnID)
	}
	r.turns.hub[conv] = "hub-K1"
	if got := r.records(t)[idStr(conv)]; !got.Stoppable || got.TurnID != "hub-K1" || got.StartedBy != "phone-hub-K1" {
		t.Fatalf("the hub's own turn is stoppable by its id, by the phone that sent it: %v %q %q", got.Stoppable, got.TurnID, got.StartedBy)
	}
	release()
	delete(r.turns.hub, conv)
	if got := r.records(t)[idStr(conv)]; got.Running {
		t.Fatal("a freed lock (the child died) still reads running")
	}
}

func TestTuneFeed_ProposalsOfTheConversation(t *testing.T) {
	r := newTuneRig(t)
	conv := r.seed.conversation("7")
	other := r.seed.conversation("8")
	_, reply := r.seed.turn(conv, "hub-a", "Route the noise", "Proposed", "complete")
	first := r.seed.proposal(conv, "hub-a", "propose_inbox_route", "pending")
	r.seed.proposal(other, "hub-b", "propose_inbox_route", "pending")
	for range MaxTuneProposals + 4 {
		r.seed.proposal(conv, "hub-a", "save_automation", "approved")
	}
	r.watch(conv)
	got := r.records(t)[idStr(conv)]
	if len(got.Proposals) != MaxTuneProposals {
		t.Fatalf("%d proposals, want the newest %d", len(got.Proposals), MaxTuneProposals)
	}
	for i, p := range got.Proposals {
		if p.ActionID == first {
			t.Fatal("the oldest proposal is kept over a newer one")
		}
		if p.MessageID != reply || p.Tool != "save_automation" || p.Status != "approved" {
			t.Fatalf("proposal %d = %+v (reply %d)", i, p, reply)
		}
		if i > 0 && p.ActionID <= got.Proposals[i-1].ActionID {
			t.Fatal("proposals are oldest first")
		}
	}
	for _, m := range got.Feed.Messages {
		if _, ok := partOf(m, chatengine.PartApproval); ok {
			t.Fatal("a proposal is drawn in the strip, never as a message part")
		}
	}
}

// A pending proposal carries its Needs approval card (#2985): the phone
// approves a Watchman chat's proposal in the chat while its Inbox has no
// record of the card yet. A decided one carries none, and only the newest
// MaxTuneProposalCards pending ones carry it.
func TestTuneFeed_PendingProposalCarriesItsCard(t *testing.T) {
	r := newTuneRig(t)
	conv := r.seed.conversation("31")
	exec(t, r.d, `UPDATE chat_conversations SET context_type = 'watchman_goal' WHERE id = ?`, conv)
	r.seed.turn(conv, "hub-K1", "Tell it to wrap up", "Proposed", "complete")
	pending := execID(t, r.d, `INSERT INTO agent_actions (tool, args_json, reason, surface, context_type, context_id,
		conversation_id, turn_id, status) VALUES ('watchman_agent_line', '{"session_id":12,"text":"wrap up"}', 'Owner asks',
		'watchman', 'watchman_goal', '31', ?, 'hub-K1', 'pending')`, conv)
	decided := r.seed.proposal(conv, "hub-K1", "watchman_goal_set", "applied")
	r.watch(conv)
	got := r.records(t)[idStr(conv)]
	cards := map[int64]string{}
	for _, p := range got.Proposals {
		cards[p.ActionID] = p.Card
	}
	if cards[decided] != "" {
		t.Fatal("a decided proposal carries a card")
	}
	var card api.Card
	if err := json.Unmarshal([]byte(cards[pending]), &card); err != nil {
		t.Fatalf("the pending proposal's card %q: %v", cards[pending], err)
	}
	if card.ID != "a"+idStr(pending) || card.CardKind != api.CardApprovalNative || card.Approval == nil ||
		card.Approval.Title != "Send a line to the agent" || card.Approval.ArgsSHA256 != card.ContentHash || card.ContentHash == "" {
		t.Fatalf("card %+v", card)
	}

	for range MaxTuneProposalCards + 2 {
		r.seed.proposal(conv, "hub-K1", "watchman_goal_set", "pending")
	}
	got, carried := r.records(t)[idStr(conv)], 0
	for i, p := range got.Proposals {
		if p.Card != "" {
			carried++
		} else if p.Status == "pending" && i >= len(got.Proposals)-MaxTuneProposalCards {
			t.Fatalf("newest pending proposal %d has no card", p.ActionID)
		}
	}
	if carried != MaxTuneProposalCards {
		t.Fatalf("%d cards, want %d", carried, MaxTuneProposalCards)
	}
}

// Past the budget the proposals' cards go first, oldest first, before any
// of the chat's own text: the Inbox's record brings them too.
func TestTuneFeed_CardsDropBeforeTheChat(t *testing.T) {
	card := strings.Repeat("c", MaxTuneFeedBytes/3)
	reply := strings.Repeat("r", MaxTuneFeedBytes/3)
	p := TuneFeedPayload{Feed: chatengine.Feed{Messages: []chatengine.FeedMessage{
		{ID: 1, Role: "user", Text: "hi"}, {ID: 2, Role: "assistant", Text: reply}}}}
	for i := range 3 {
		p.Proposals = append(p.Proposals, TuneProposal{TuneProposal: chatengine.TuneProposal{ActionID: int64(i + 1)}, Card: card})
	}
	b, err := encodeTuneFeed(p)
	if err != nil {
		t.Fatal(err)
	}
	var got tuneFeedWire
	if err := json.Unmarshal(b, &got); err != nil || len(b) > MaxTuneFeedBytes {
		t.Fatalf("%d bytes, %v", len(b), err)
	}
	if len(got.Proposals) != 3 || got.Proposals[0].Card != "" || got.Proposals[2].Card == "" {
		t.Fatal("the oldest cards go first, the newest stays")
	}
	if got.More || len(got.Feed.Messages) != 2 || got.Feed.Messages[1].Text != reply {
		t.Fatal("the chat lost text while a card was left to drop")
	}
	if p.Proposals[0].Card == "" {
		t.Fatal("the caller's payload was changed")
	}
}

func TestTuneFeed_WholeRecordStaysUnderTheBudget(t *testing.T) {
	r := newTuneRig(t)
	conv := r.seed.conversation("7")
	big := strings.Repeat("x", 30_000)
	var newest int64
	for i := range 30 {
		_, newest = r.seed.turn(conv, "t-"+strconv.Itoa(i), "ask "+strconv.Itoa(i), big, "complete")
	}
	for range 120 {
		r.seed.proposal(conv, "t-29", "save_automation", "pending")
	}
	r.turns.notice[conv] = strings.Repeat("é", 5_000)
	r.watch(conv)
	got := r.records(t)[idStr(conv)]
	if !got.More {
		t.Fatal("older messages were cut: more")
	}
	if last := got.Feed.Messages[len(got.Feed.Messages)-1]; last.ID != newest || last.Text != big {
		t.Fatalf("the newest message %d is kept whole (got %d)", newest, last.ID)
	}
	if len(got.Notice) > MaxTuneNotice || !strings.HasPrefix(got.Notice, "éé") {
		t.Fatalf("notice is %d bytes", len(got.Notice))
	}
	if len(got.Proposals) != MaxTuneProposals {
		t.Fatalf("%d proposals", len(got.Proposals))
	}
}

func TestTuneFeed_OversizedStepsAreCleared(t *testing.T) {
	r := newTuneRig(t)
	conv := r.seed.conversation("7")
	_, reply := r.seed.turn(conv, "hub-a", "Look at everything", "Done", "complete")
	for i := range 80 {
		r.seed.step(reply, i, strings.Repeat("s", 9_000))
	}
	r.watch(conv)
	got := r.records(t)[idStr(conv)]
	// chat_feed's last resort: the texts are cut first, then the largest
	// steps cleared; the newest message itself stays.
	last := got.Feed.Messages[len(got.Feed.Messages)-1]
	if last.ID != reply || len(last.Steps) != 0 {
		t.Fatalf("newest = %d, %d steps", last.ID, len(last.Steps))
	}
	if _, ok := partOf(last, chatengine.PartSteps); ok {
		t.Fatal("the steps part is rebuilt without the cleared steps")
	}
}

func TestTuneFeed_NoItemsWhileChatIsOff(t *testing.T) {
	r := newTuneRig(t)
	conv := r.seed.conversation("7")
	r.watch(conv)
	r.on = false
	if got := r.records(t); len(got) != 0 {
		t.Fatalf("chat off: %v", got)
	}
	r.on = true
	if got := r.records(t); len(got) != 1 {
		t.Fatalf("chat back on: %v", got)
	}
}

func TestTuneFeed_OwnerMessageKeepsItsTextBesideTheMark(t *testing.T) {
	r := newTuneRig(t)
	conv := r.seed.conversation("7")
	owner, _ := r.seed.turn(conv, "hub-a", "remember: keep replies short", "Noted", "complete")
	line := r.seed.ledger(owner, conv, "keep replies short")
	r.seed.outcome(owner, conv, "added", line)
	r.watch(conv)
	msg := r.records(t)[idStr(conv)].Feed.Messages[0]
	text, ok := partOf(msg, chatengine.PartText)
	if !ok || !strings.Contains(string(text.Payload), "remember: keep replies short") {
		t.Fatalf("text part %+v", text)
	}
	mark, ok := partOf(msg, chatengine.PartRememberMark)
	if !ok {
		t.Fatalf("parts %+v: no remember mark", msg.Parts)
	}
	var p struct{ Rule, Outcome string }
	if err := json.Unmarshal(mark.Payload, &p); err != nil || p.Rule != "keep replies short" || p.Outcome != "added" {
		t.Fatalf("mark payload %s (%v)", mark.Payload, err)
	}
}

func TestTuneFeed_RefusedRememberShowsItsLabel(t *testing.T) {
	r := newTuneRig(t)
	conv := r.seed.conversation("7")
	full, _ := r.seed.turn(conv, "t1", "remember: one more rule", "ok", "complete")
	r.seed.outcome(full, conv, "too_long", 0)
	crashed, _ := r.seed.turn(conv, "t2", "remember: saved before the crash", "ok", "complete")
	r.seed.ledger(crashed, conv, "saved before the crash")
	unrecorded, _ := r.seed.turn(conv, "t3", "remember: never recorded", "ok", "complete")
	knowledge, _ := r.seed.turn(conv, "t4", "decision: ship on Friday", "ok", "complete")
	r.watch(conv)
	marks := map[int64]chatengine.Part{}
	for _, m := range r.records(t)[idStr(conv)].Feed.Messages {
		if p, ok := partOf(m, chatengine.PartRememberMark); ok {
			marks[m.ID] = p
		}
		if _, ok := partOf(m, chatengine.PartKnowledgeMark); ok {
			t.Fatalf("message %d: a Tune chat saves no knowledge", m.ID)
		}
	}
	outcome := func(p chatengine.Part) string {
		var v struct{ Outcome string }
		_ = json.Unmarshal(p.Payload, &v)
		return v.Outcome
	}
	if p := marks[full]; outcome(p) != "too_long" || !strings.Contains(p.Fallback.Text, "full") {
		t.Fatalf("full store: %s / %q", p.Payload, p.Fallback.Text)
	}
	if p := marks[crashed]; outcome(p) != "added" {
		t.Fatalf("a ledger line without its outcome row reads as added: %s", p.Payload)
	}
	if _, ok := marks[unrecorded]; ok {
		t.Fatal("no recorded outcome: no mark, never a promise")
	}
	if _, ok := marks[knowledge]; ok {
		t.Fatal("not a remember line")
	}
}

// TestTuneTurn_ErrorAfterStartShowsInTheFeed: a child that failed after
// `started` wrote its error end itself; the record shows the error part,
// and the hub child's save_error line rides as the notice.
func TestTuneTurn_ErrorAfterStartShowsInTheFeed(t *testing.T) {
	r := newTuneRig(t)
	conv := r.seed.conversation("7")
	_, reply := r.seed.turn(conv, "hub-a", "Tune it", "partial text", "error")
	exec(t, r.d, `UPDATE chat_messages SET error_code = 'provider_unavailable', error_message = 'Claude is down' WHERE id = ?`, reply)
	r.turns.notice[conv] = "Your Mac could not save the end of this reply"
	r.watch(conv)
	got := r.records(t)[idStr(conv)]
	last := got.Feed.Messages[len(got.Feed.Messages)-1]
	if _, ok := partOf(last, chatengine.PartError); !ok || last.Status != "error" {
		t.Fatalf("reply %+v", last)
	}
	if got.Notice != "Your Mac could not save the end of this reply" {
		t.Fatalf("notice %q", got.Notice)
	}
}

// TestTuneFeed_PayloadMatchesTheKitFixture: the record has the shape of the
// shared fixture the phone's TuneWireTests decode.
func TestTuneFeed_PayloadMatchesTheKitFixture(t *testing.T) {
	r := newTuneRig(t)
	conv := r.seed.conversation("7")
	owner, reply := r.seed.turn(conv, "hub-a", "remember: keep replies short", "Noted.", "complete")
	r.seed.outcome(owner, conv, "added", r.seed.ledger(owner, conv, "keep replies short"))
	r.seed.step(reply, 0, "Read the Inbox")
	r.seed.proposal(conv, "hub-a", "propose_inbox_route", "pending")
	r.turns.notice[conv] = "Your Mac could not save the end of this reply"
	r.turns.hub[conv] = "hub-a"
	path, _ := r.lockPath(conv)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	release, err := fsutil.LockFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	r.watch(conv)
	items, err := r.source().Items(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("%d items, %v", len(items), err)
	}
	fixture := kitFixture(t, "chat/tune.json")["tune_feed"].(map[string]any)
	payload := decode(t, items[0].Payload)
	assertWireShape(t, payload, fixture)
	// The carried card is a string on the wire; the phone decodes its inside
	// as the interface's Card, so that shape is pinned too.
	card := func(m map[string]any) map[string]any {
		s := m["proposals"].([]any)[0].(map[string]any)["card"].(string)
		var c map[string]any
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			t.Fatalf("card %q: %v", s, err)
		}
		return c
	}
	assertWireShape(t, card(payload), card(fixture))
}

// TestTuneFeed_MultiByteTitleStillFits: a title within the grapheme cap can
// still be over the byte budget (combining marks); the last fallback cuts
// it by bytes.
func TestTuneFeed_MultiByteTitleStillFits(t *testing.T) {
	r := newTuneRig(t)
	conv := r.seed.conversation("7")
	grapheme := "e" + strings.Repeat("\u0301", 20_000)
	exec(t, r.d, `UPDATE chat_conversations SET title = ? WHERE id = ?`, strings.Repeat(grapheme, 40), conv)
	r.seed.turn(conv, "hub-a", "Hi", "Hello", "complete")
	r.watch(conv)
	got := r.records(t)[idStr(conv)] // records fails on a record over the budget
	if len(got.Feed.Messages) == 0 {
		t.Fatal("no messages")
	}
}

// TestTuneFeed_ReadsOnlyTheNewestPage: a long chat publishes its newest
// PageSize messages with more, in order.
func TestTuneFeed_ReadsOnlyTheNewestPage(t *testing.T) {
	r := newTuneRig(t)
	conv := r.seed.conversation("7")
	var newest int64
	for i := range chatengine.PageSize {
		_, newest = r.seed.turn(conv, "t-"+strconv.Itoa(i), "q", "a", "complete")
	}
	r.watch(conv)
	got := r.records(t)[idStr(conv)]
	msgs := got.Feed.Messages
	if len(msgs) != chatengine.PageSize || !got.More || msgs[len(msgs)-1].ID != newest {
		t.Fatalf("%d messages, more %v, last %d (want %d)", len(msgs), got.More, msgs[len(msgs)-1].ID, newest)
	}
	for i := 1; i < len(msgs); i++ {
		if msgs[i].ID <= msgs[i-1].ID || msgs[i].Siblings.Count != 1 {
			t.Fatalf("message %d out of order or branched", i)
		}
	}
}

// TestTuneFeed_BranchesOnlyOnTheWatchmanChat: the record says "branches":
// true for a Watchman goal chat only (#3014 D6b). An Inbox Tune chat's
// record has no such key, as an older tower's Watchman record has none:
// the phone offers Edit, Regenerate and the arrows only on the flag, since
// older towers already send siblings {1,1}.
func TestTuneFeed_BranchesOnlyOnTheWatchmanChat(t *testing.T) {
	r := newTuneRig(t)
	goal := r.seed.conversation("31")
	exec(t, r.d, `UPDATE chat_conversations SET context_type = 'watchman_goal' WHERE id = ?`, goal)
	r.seed.turn(goal, "hub-K1", "How far?", "Two criteria left", "complete")
	tune := r.seed.conversation("7")
	r.seed.turn(tune, "hub-K2", "Why?", "Because", "complete")
	r.watch(goal)
	r.watch(tune)
	items, err := r.source().Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, it := range items {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(it.Payload, &raw); err != nil {
			t.Fatal(err)
		}
		branches, has := raw["branches"]
		switch it.ID {
		case idStr(goal):
			seen++
			if string(branches) != "true" {
				t.Errorf("the Watchman record's branches: %q", branches)
			}
		case idStr(tune):
			seen++
			if has {
				t.Errorf("the Inbox Tune record carries branches: %q", branches)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("%d of 2 records", seen)
	}
}

// TestTuneFeed_RoutingAndModelsOnlyOnTheWatchmanChat: a Watchman goal
// chat's record carries its pick and the pickable models (#3014 D-M5); an
// Inbox Tune chat's record has neither key.
func TestTuneFeed_RoutingAndModelsOnlyOnTheWatchmanChat(t *testing.T) {
	r := newTuneRig(t)
	goal := r.seed.conversation("31")
	exec(t, r.d, `UPDATE chat_conversations SET context_type = 'watchman_goal', provider = 'codex', model = 'gpt-x' WHERE id = ?`, goal)
	r.seed.turn(goal, "hub-K1", "How far?", "Two criteria left", "complete")
	tune := r.seed.conversation("7")
	r.seed.turn(tune, "hub-K2", "Why?", "Because", "complete")
	r.watch(goal)
	r.watch(tune)
	got := r.records(t)
	g := got[idStr(goal)]
	if g.Routing == nil || g.Routing.Mode != "pinned" || g.Routing.Provider == nil || *g.Routing.Provider != "codex" ||
		g.Routing.Model == nil || *g.Routing.Model != "gpt-x" {
		t.Errorf("the Watchman record's routing: %+v", g.Routing)
	}
	if len(g.Models) == 0 {
		t.Error("the Watchman record carries no models")
	}
	for _, m := range g.Models {
		if !providers.RunsChild(m.Provider) {
			t.Errorf("model %s/%s runs no child", m.Provider, m.Model)
		}
	}
	if in := got[idStr(tune)]; in.Routing != nil || in.Models != nil {
		t.Errorf("the Inbox Tune record carries a pick: %+v %v", in.Routing, in.Models)
	}
}

// TestTuneFeed_GoalChatProposalCarriesItsLine: the phone's goal chat reads
// this feed (no approval parts), so an applied Watchman session tool's
// result line rides on its proposal; a pending row, another tool or another
// surface carries none (#2986).
func TestTuneFeed_GoalChatProposalCarriesItsLine(t *testing.T) {
	r := newTuneRig(t)
	conv := execID(t, r.seed.d, `INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', 'watchman_goal', '7', 1, 1)`)
	r.seed.turn(conv, "hub-a", "Close it", "Closed", "complete")
	row := func(tool, surface, status, result string) int64 {
		return execID(t, r.seed.d, `INSERT INTO agent_actions (tool, args_json, surface, conversation_id, turn_id, status, result_json)
			VALUES (?, '{}', ?, ?, 'hub-a', ?, ?)`, tool, surface, conv, status, result)
	}
	closed := row("close_session", "watchman", "applied", `{"line":"Closed #12: worktree removed"}`)
	pending := row("close_session", "watchman", "pending", `{"line":"never"}`)
	other := row("create_jira_issue", "main", "applied", `{"line":"Closed #99"}`)
	wrongSurface := row("close_session", "main", "applied", `{"line":"Closed #98"}`)
	r.watch(conv)
	got := map[int64]string{}
	for _, p := range r.records(t)[idStr(conv)].Proposals {
		got[p.ActionID] = p.Line
	}
	want := map[int64]string{closed: "Closed #12: worktree removed", pending: "", other: "", wrongSurface: ""}
	for id, line := range want {
		if _, ok := got[id]; !ok {
			t.Errorf("proposal %d is missing from the feed", id)
		}
		if got[id] != line {
			t.Errorf("proposal %d line = %q, want %q", id, got[id], line)
		}
	}
}

// TestTuneFeed_GoalChatProposalCarriesWhatItReplaced: an applied goal chat
// watchman_goal_set or watchman_instruction_set carries what it replaced, as
// the Mac card's "Was:" row (a goal with its criteria as one line, clipped
// to 512 bytes ending "…"); a pending row, another tool, another surface or
// an empty previous carries none (#2986).
func TestTuneFeed_GoalChatProposalCarriesWhatItReplaced(t *testing.T) {
	r := newTuneRig(t)
	conv := execID(t, r.seed.d, `INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', 'watchman_goal', '7', 1, 1)`)
	r.seed.turn(conv, "hub-a", "Change it", "Changed", "complete")
	row := func(tool, surface, status, result string) int64 {
		return execID(t, r.seed.d, `INSERT INTO agent_actions (tool, args_json, surface, conversation_id, turn_id, status, result_json)
			VALUES (?, '{}', ?, ?, 'hub-a', ?, ?)`, tool, surface, conv, status, result)
	}
	long := strings.Repeat("a", 600)
	goal := row("watchman_goal_set", "watchman", "applied", `{"target_id":7,"previous":{"goal":"Ship v1","criteria":["tests pass","lint clean"]}}`)
	instr := row("watchman_instruction_set", "watchman", "applied", `{"scope":"target","ref_id":7,"previous":"`+long+`"}`)
	pending := row("watchman_instruction_set", "watchman", "pending", `{"previous":"never"}`)
	empty := row("watchman_instruction_set", "watchman", "applied", `{"scope":"target","ref_id":7,"previous":""}`)
	other := row("close_session", "watchman", "applied", `{"line":"Closed #12","previous":"never"}`)
	wrongSurface := row("watchman_goal_set", "main", "applied", `{"previous":"never"}`)
	r.watch(conv)
	got := map[int64]string{}
	for _, p := range r.records(t)[idStr(conv)].Proposals {
		got[p.ActionID] = p.Previous
	}
	want := map[int64]string{
		goal: "Ship v1 — done when: tests pass; lint clean", instr: strings.Repeat("a", 512-len("…")) + "…",
		pending: "", empty: "", other: "", wrongSurface: "",
	}
	for id, previous := range want {
		if _, ok := got[id]; !ok {
			t.Errorf("proposal %d is missing from the feed", id)
		}
		if got[id] != previous {
			t.Errorf("proposal %d previous = %q, want %q", id, got[id], previous)
		}
	}
}

// holdTurnLock takes conv's turn lock as a composed child does; name
// records turnID as its holder (chatstore.WriteTurnLockHolder), as the
// child does once past its dedupe.
func (r *tuneRig) holdTurnLock(t *testing.T, conv int64) (path string, release func()) {
	t.Helper()
	path, _ = r.lockPath(conv)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	release, err := fsutil.LockFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return path, release
}

func nameHolder(t *testing.T, path, turnID string) {
	t.Helper()
	if err := chatstore.WriteTurnLockHolder(path, turnID); err != nil {
		t.Fatal(err)
	}
}

// branchedGoalFeedChat is a goal chat whose shown branch ends in a stopped
// (partial) reply of turn "hub-K1".
func branchedGoalFeedChat(t *testing.T, r *tuneRig) (conv, owner, stopped int64) {
	t.Helper()
	conv = r.seed.conversation("31")
	exec(t, r.d, `UPDATE chat_conversations SET context_type = 'watchman_goal' WHERE id = ?`, conv)
	owner, stopped = r.seed.turn(conv, "hub-K1", "How far?", "Two crit", "partial")
	exec(t, r.d, `UPDATE chat_messages SET parent_id = ? WHERE id = ?`, owner, stopped)
	exec(t, r.d, `UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, stopped, conv)
	r.watch(conv)
	return conv, owner, stopped
}

// TestTuneFeed_NoRunningReplyBeforeTheHolderWritesIt: a new turn took the
// lock after a stopped reply. Before it names itself, and after it named
// itself but before its reply is written, no reply is named — never the
// stopped one — while running stays true (#3014 F-485-1). A holder that
// names the stopped reply's own turn is only possible for a killed holder,
// whose gone process is ignored. Mac and hub turns read the lock the same
// way.
func TestTuneFeed_NoRunningReplyBeforeTheHolderWritesIt(t *testing.T) {
	for _, hubTurn := range []bool{false, true} {
		t.Run(map[bool]string{false: "mac", true: "hub"}[hubTurn], func(t *testing.T) {
			r := newTuneRig(t)
			conv, _, _ := branchedGoalFeedChat(t, r)
			path, _ := r.holdTurnLock(t, conv)
			if hubTurn {
				r.turns.hub[conv] = "hub-K2"
			}
			check := func(when string) {
				t.Helper()
				got := r.records(t)[idStr(conv)]
				if !got.Running || got.RunningMessageID != nil {
					t.Fatalf("%s: running %v, running reply %v", when, got.Running, got.RunningMessageID)
				}
			}
			check("the holder has not named itself")
			nameHolder(t, path, "hub-K2")
			check("the holder's reply is not written")
			// A killed holder of the stopped turn left its name: its
			// process is gone, so the name is ignored.
			if err := os.WriteFile(path, []byte("999999 hub-K1"), 0o600); err != nil {
				t.Fatal(err)
			}
			check("a gone holder's name")
		})
	}
}

// TestTuneFeed_RunningReplyOffTheVisibleBranch: once the holder wrote its
// reply — a regenerate on the other branch than the shown one, which ends
// in a stopped reply (spec D5b) — the record names it, for a Mac turn and a
// hub turn alike; a cleared holder, an ended reply and a freed lock name
// none (#3014 F-485-1).
func TestTuneFeed_RunningReplyOffTheVisibleBranch(t *testing.T) {
	for _, hubTurn := range []bool{false, true} {
		t.Run(map[bool]string{false: "mac", true: "hub"}[hubTurn], func(t *testing.T) {
			r := newTuneRig(t)
			conv, owner, stopped := branchedGoalFeedChat(t, r)
			if got := r.records(t)[idStr(conv)]; got.Running || got.RunningMessageID != nil {
				t.Fatalf("no lock: running %v, running reply %v", got.Running, got.RunningMessageID)
			}
			path, release := r.holdTurnLock(t, conv)
			if hubTurn {
				r.turns.hub[conv] = "hub-K2"
			}
			nameHolder(t, path, "hub-K2")
			streaming := execID(t, r.d, `INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, status, parent_id)
				VALUES (?, 'assistant', 'Three', 4, 'hub-K2', 'partial', ?)`, conv, owner)
			got := r.records(t)[idStr(conv)]
			if !got.Running || got.RunningMessageID == nil || *got.RunningMessageID != streaming {
				t.Fatalf("running %v, running reply %v, want %d", got.Running, got.RunningMessageID, streaming)
			}
			ids := []int64{}
			for _, m := range got.Feed.Messages {
				ids = append(ids, m.ID)
			}
			if len(ids) != 2 || ids[1] != stopped {
				t.Fatalf("the shown branch %v ends in the stopped reply %d", ids, stopped)
			}

			exec(t, r.d, `UPDATE chat_messages SET status = 'complete' WHERE id = ?`, streaming)
			if got := r.records(t)[idStr(conv)]; got.RunningMessageID != nil {
				t.Fatalf("an ended reply is named: %d", *got.RunningMessageID)
			}
			exec(t, r.d, `UPDATE chat_messages SET status = 'partial' WHERE id = ?`, streaming)
			if err := chatstore.ClearTurnLockHolder(path); err != nil {
				t.Fatal(err)
			}
			if got := r.records(t)[idStr(conv)]; got.RunningMessageID != nil {
				t.Fatalf("a cleared holder names %d", *got.RunningMessageID)
			}
			nameHolder(t, path, "hub-K2")
			release()
			delete(r.turns.hub, conv)
			if got := r.records(t)[idStr(conv)]; got.Running || got.RunningMessageID != nil {
				t.Fatalf("a freed lock: running %v, running reply %v", got.Running, got.RunningMessageID)
			}
		})
	}
}

// TestTuneFeed_AgentLineStateRepublishes: the proposal of a goal chat's line
// to an agent carries what became of the line, and the deliverer's write of
// the message row alone republishes the record.
func TestTuneFeed_AgentLineStateRepublishes(t *testing.T) {
	r := newTuneRig(t)
	conv, _, _ := branchedGoalFeedChat(t, r)
	id := r.seed.line(conv, "hub-K1")
	state := func() string { return r.records(t)[idStr(conv)].Proposals[0].StateText }
	if got := state(); got != "waiting" {
		t.Fatalf("queued: %q", got)
	}
	if err := r.d.SetSessionMessageHold(context.Background(), id, "agent_busy"); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != "waiting: the agent is busy" {
		t.Fatalf("held: %q", got)
	}
	if err := r.d.SettleSessionMessage(context.Background(), id, db.SessionMessageDelivered, "", chatNow); err != nil {
		t.Fatal(err)
	}
	if got, want := state(), "delivered "+chatNow.Format("15:04"); got != want {
		t.Fatalf("delivered: %q, want %q", got, want)
	}
	if !containsKind(ChangeTables["session_messages"], hubslices.KindTuneFeed) {
		t.Fatalf("session_messages feeds %v", ChangeTables["session_messages"])
	}
}

// TestTuneFeed_WatchmanPayloadMatchesTheKitFixture: a Watchman goal chat's
// record — branches, a reply with its siblings' ids, the running reply on
// the other branch, the model pick and the pickable models (#3014 D8b,
// D-M5) — has the shape of the shared fixture's watchman_tune_feed, which
// the phone's TuneWireTests decode.
func TestTuneFeed_WatchmanPayloadMatchesTheKitFixture(t *testing.T) {
	r := newTuneRig(t)
	conv, owner, stopped := branchedGoalFeedChat(t, r)
	exec(t, r.d, `UPDATE chat_conversations SET provider = 'codex', model = 'gpt-x' WHERE id = ?`, conv)
	path, _ := r.holdTurnLock(t, conv)
	r.turns.hub[conv] = "hub-K2"
	nameHolder(t, path, "hub-K2")
	execID(t, r.d, `INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, status, parent_id)
		VALUES (?, 'assistant', 'Three', 4, 'hub-K2', 'partial', ?)`, conv, owner)
	note := execID(t, r.d, `INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, status, parent_id, client_key)
		VALUES (?, 'assistant', 'Goal reached', 5, '', 'complete', ?, 'watchman:goal-reached:1')`, conv, stopped)
	exec(t, r.d, `UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, note, conv)
	r.seed.line(conv, "hub-K1")
	items, err := r.source().Items(context.Background())
	if err != nil || len(items) != 1 {
		t.Fatalf("%d items, %v", len(items), err)
	}
	payload := decode(t, items[0].Payload)
	assertWireShape(t, payload, kitFixture(t, "chat/tune.json")["watchman_tune_feed"].(map[string]any))
	if got := fmt.Sprint(payload["notes"]); got != fmt.Sprint([]int64{note}) {
		t.Errorf("notes %v, want [%d]: only the Watchman note, never the reply", got, note)
	}
}
