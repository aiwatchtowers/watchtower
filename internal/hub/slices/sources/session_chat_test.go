package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlog"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/hub/actions/handlers"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/sessionfeed"
)

// Go twins of SessionChatSliceTests, SessionChatRunnerTests and
// SessionChatPayloadTests (FEED-05). The watch lives in
// handlers.ChatWatchRegistry; the source reads the feed in-process.

// chatClock is a settable clock shared by the registry's stamps and the
// source. A non-zero step moves it forward after every read.
type chatClock struct {
	mu   sync.Mutex
	now  time.Time
	step time.Duration
}

func newChatClock() *chatClock { return &chatClock{now: time.Unix(1_800_000_000, 0)} }

func (c *chatClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now
	c.now = c.now.Add(c.step)
	return now
}

// stepping makes every later read move the clock forward by d.
func (c *chatClock) stepping(d time.Duration) {
	c.mu.Lock()
	c.step = d
	c.mu.Unlock()
}

func (c *chatClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type chatRig struct {
	t       *testing.T
	clock   *chatClock
	watches *handlers.ChatWatchRegistry
	mu      sync.Mutex
	calls   []string // "<session>/<tool use id>"
	live    map[int64]time.Time
	active  bool
	nudges  int
	// liveRead is the source's Live (nil: no activity); liveCalls counts
	// its calls.
	liveRead  func(ctx context.Context, sessionID int64) (*sessionfeed.Live, error)
	liveCalls int
}

func newChatRig(t *testing.T) *chatRig {
	return &chatRig{t: t, clock: newChatClock(), watches: handlers.NewChatWatchRegistry(), live: map[int64]time.Time{}, active: true}
}

func feedEntry(i int, text string) sessionfeed.Entry {
	return sessionfeed.Entry{ID: "e" + itoa(i), Kind: sessionfeed.KindAgent, At: time.Unix(1_700_000_000+int64(i), 0), Text: text}
}

func itoa(i int) string { return strconv.Itoa(i) }

// source builds the session_chat source; fetch nil returns one owner entry.
func (r *chatRig) source(fetch ChatFetch, timing ChatTiming) *SessionChatSource {
	if fetch == nil {
		fetch = func(_ context.Context, id int64, toolUseID string) ([]sessionfeed.Entry, error) {
			return []sessionfeed.Entry{{ID: "e1", Kind: sessionfeed.KindOwner, At: time.Unix(1_700_000_000, 0), Text: "Hello"}}, nil
		}
	}
	return SessionChat(r.watches, nil, SessionChatOptions{
		Timing: timing,
		Fetch: func(ctx context.Context, id int64, toolUseID string) ([]sessionfeed.Entry, error) {
			r.mu.Lock()
			r.calls = append(r.calls, itoa(int(id))+"/"+toolUseID)
			r.mu.Unlock()
			return fetch(ctx, id, toolUseID)
		},
		Live: func(ctx context.Context, id int64) (*sessionfeed.Live, error) {
			r.mu.Lock()
			r.liveCalls++
			read := r.liveRead
			r.mu.Unlock()
			if read == nil {
				return nil, nil
			}
			return read(ctx, id)
		},
		Liveness: func() Liveness {
			r.mu.Lock()
			defer r.mu.Unlock()
			return Liveness{Runs: r.live}
		},
		Active: func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.active
		},
		OnChange: func() {
			r.mu.Lock()
			r.nudges++
			r.mu.Unlock()
		},
		Now: r.clock.Now,
	})
}

func (r *chatRig) watch(session int64, agent, toolUseID string) {
	r.watchAged(session, agent, toolUseID, 0)
}

// watchAged is a request the phone made age ago.
func (r *chatRig) watchAged(session int64, agent, toolUseID string, age time.Duration) {
	now := r.clock.Now()
	r.watches.Watch(handlers.ChatWatch{
		SessionID: session, AgentID: agent, ToolUseID: toolUseID, Expires: now.Add(handlers.ChatWatchLength),
		RequestedAt: now.Add(-age), ReceivedAt: now,
	})
}

func (r *chatRig) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func chatItems(t *testing.T, s *SessionChatSource) map[string]map[string]any {
	t.Helper()
	items, err := s.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, it := range items {
		out[it.ID] = decode(t, it.Payload)
	}
	return out
}

func chatEntries(t *testing.T, p map[string]any) []map[string]any {
	t.Helper()
	raw, ok := p["entries"].([]any)
	if !ok {
		t.Fatalf("entries = %v", p["entries"])
	}
	out := make([]map[string]any, len(raw))
	for i, e := range raw {
		out[i] = e.(map[string]any)
	}
	return out
}

func encodeChatJSON(t *testing.T, entries []sessionfeed.Entry, agent string) ([]byte, map[string]any) {
	t.Helper()
	b, err := encodeChat(entries, 7, agent, true)
	if err != nil {
		t.Fatal(err)
	}
	return b, decode(t, b)
}

// FEED-05 guards.

func TestFeed05_NoWatchPublishesNothing(t *testing.T) {
	r := newChatRig(t)
	s := r.source(nil, ChatTiming{})
	if s.Kind() != hubslices.KindSessionChat {
		t.Fatalf("kind %s", s.Kind())
	}
	s.RunDue(context.Background())
	if got := chatItems(t, s); len(got) != 0 || r.callCount() != 0 {
		t.Fatalf("no watch: items %v, %d reads", got, r.callCount())
	}
	r.watch(7, "", "")
	r.watch(7, "a1b2", "toolu_01a")
	s.RunDue(context.Background())
	got := chatItems(t, s)
	if len(got) != 2 || got["7"] == nil || got["7-a1b2"] == nil {
		t.Fatalf("records %v, want 7 and 7-a1b2", got)
	}
	if num(got["7"]["session_id"]) != 7 {
		t.Fatalf("session_id %v", got["7"]["session_id"])
	}
	if !slices.Contains(r.calls, "7/toolu_01a") {
		t.Fatalf("the subagent read gets the tool_use id: %v", r.calls)
	}
}

func TestFeed05_ExpiredWatchLeavesWindow(t *testing.T) {
	r := newChatRig(t)
	s := r.source(nil, ChatTiming{})
	r.watch(7, "", "")
	s.RunDue(context.Background())
	r.clock.advance(299 * time.Second)
	if n := len(chatItems(t, s)); n != 1 {
		t.Fatalf("%d records before the watch ends", n)
	}
	r.clock.advance(2 * time.Second)
	if got := chatItems(t, s); len(got) != 0 {
		t.Fatalf("an expired watch still publishes %v: the publisher would not delete the record", got)
	}
	if len(s.runs) != 0 {
		t.Fatal("the watch's payload is not freed")
	}
	// A new request after expiry reads again.
	r.watch(7, "", "")
	s.RunDue(context.Background())
	if r.callCount() != 2 || len(chatItems(t, s)) != 1 {
		t.Fatalf("after a new request: %d reads", r.callCount())
	}
}

func TestFeed05_UnlinkedPhoneDropsPayloadsForGood(t *testing.T) {
	r := newChatRig(t)
	s := r.source(nil, ChatTiming{})
	r.watch(7, "", "")
	s.RunDue(context.Background())
	if len(chatItems(t, s)) != 1 {
		t.Fatal("no payload while linked")
	}
	r.active = false
	if got := chatItems(t, s); len(got) != 0 {
		t.Fatalf("unlinked: %v", got)
	}
	r.active = true
	if got := chatItems(t, s); len(got) != 0 {
		t.Fatalf("the old payload is resurrected: %v", got)
	}
	if w := r.watches.Active(r.clock.Now()); len(w) != 0 {
		t.Fatalf("the watches survived the unlink: %v", w)
	}
}

func TestFeed05_MatchesKitFixtureKeys(t *testing.T) {
	fixture := kitFixture(t, "workbench/session_chat.json")
	_, main := encodeChatJSON(t, []sessionfeed.Entry{feedEntry(0, "hi")}, "")
	assertWireShape(t, main, fixture, "agent_id", "partial", "activity")
	if _, ok := main["agent_id"]; ok {
		t.Fatal("the main feed carries agent_id")
	}
	// A live main chat carries activity, every key of it (and of current and
	// latest, checked nested) in the fixture; a subagent's payload never.
	r, src := liveRig(t, func() (*sessionfeed.Live, error) { return liveSnapshot(true), nil })
	r.watch(7, "", "")
	r.watch(7, "a1b2", "toolu_01a")
	src.RunDue(context.Background())
	liveMain := stored(t, src, "7")
	assertWireShape(t, liveMain, fixture, "agent_id", "partial")
	if _, ok := liveMain["activity"].(map[string]any); !ok {
		t.Fatalf("a live main chat has no activity: %v", liveMain)
	}
	if _, ok := stored(t, src, "7-a1b2")["activity"]; ok {
		t.Fatal("a subagent payload carries activity")
	}
	// partial marks a cold open's tail only: absent on a short chat and on
	// the full payload of a long one.
	if _, ok := main["partial"]; ok {
		t.Fatal("a short chat is marked partial")
	}
	longChat := longFeed(ChatTailEntries + 10)
	tailBytes, err := encodeChatCut(longChat, 8, "", false, ChatTailEntries)
	if err != nil {
		t.Fatal(err)
	}
	tail := decode(t, tailBytes)
	assertWireShape(t, tail, fixture, "agent_id", "activity")
	if _, ok := tail["activity"]; ok {
		t.Fatal("the tail carries activity")
	}
	if tail["partial"] != true || len(chatEntries(t, tail)) != ChatTailEntries {
		t.Fatalf("tail partial %v, %d entries", tail["partial"], len(chatEntries(t, tail)))
	}
	fullBytes, err := encodeChat(longChat, 8, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := decode(t, fullBytes)["partial"]; ok {
		t.Fatal("the full payload is marked partial")
	}
	sub := kitFixture(t, "workbench/session_chat_subagent.json")
	_, subPayload := encodeChatJSON(t, []sessionfeed.Entry{feedEntry(0, "hi")}, "a1b2")
	assertWireShape(t, subPayload, sub)
	fixtureEntry := fixture["entries"].([]any)[0].(map[string]any)
	allowed := map[string]bool{"text_clipped": true, "title": true, "via": true, "ask_id": true, "subagent": true}
	for k := range fixtureEntry {
		allowed[k] = true
	}
	for k := range chatEntries(t, main)[0] {
		if !allowed[k] {
			t.Errorf("entry key %s is not in the Kit fixture", k)
		}
	}
	// A separator without a time carries id, kind and text only; dates are
	// unix seconds.
	_, sep := encodeChatJSON(t, []sessionfeed.Entry{{ID: "sep", Kind: sessionfeed.KindSeparator, Text: "Context compacted"}}, "")
	e := chatEntries(t, sep)[0]
	if len(e) != 3 || e["id"] == nil || e["kind"] == nil || e["text"] == nil {
		t.Fatalf("separator keys %v", e)
	}
	if float(chatEntries(t, main)[0]["at"]) != 1_700_000_000 {
		t.Fatalf("at %v", chatEntries(t, main)[0]["at"])
	}
	// The subagent marker keeps its selector, labels clipped at 200.
	long := strings.Repeat("b", 500)
	_, marker := encodeChatJSON(t, []sessionfeed.Entry{{ID: "s", Kind: sessionfeed.KindSubagent, Title: long,
		Subagent: &sessionfeed.SubagentRef{ToolUseID: "t", AgentID: "a1", Type: "Explore", Description: long, Status: "running"}}}, "")
	m := chatEntries(t, marker)[0]
	sa := m["subagent"].(map[string]any)
	if runes(sa["description"]) != 200 || runes(m["title"]) != 200 || sa["tool_use_id"] != "t" {
		t.Fatalf("marker %v", m)
	}
}

func TestFeed05_OnlyFeedKindsPublished(t *testing.T) {
	var entries []sessionfeed.Entry
	for i, k := range []string{"owner", "tool_use", "agent", "thinking", "hologram", "subagent", "event"} {
		entries = append(entries, sessionfeed.Entry{ID: "k" + itoa(i), Kind: sessionfeed.Kind(k), At: time.Unix(1_700_000_000+int64(i), 0), Text: k})
	}
	_, p := encodeChatJSON(t, entries, "")
	var kinds []string
	for _, e := range chatEntries(t, p) {
		kinds = append(kinds, e["kind"].(string))
	}
	if !slices.Equal(kinds, []string{"owner", "agent", "subagent"}) {
		t.Fatalf("kinds %v", kinds)
	}
	if num(p["entries_more"]) != 0 {
		t.Fatalf("dropped kinds counted as older entries: %v", p["entries_more"])
	}
	var many []sessionfeed.Entry
	for i := range 350 {
		many = append(many, feedEntry(i, "x"), sessionfeed.Entry{ID: "t" + itoa(i), Kind: "tool_use", Text: "x"})
	}
	_, capped := encodeChatJSON(t, many, "")
	if len(chatEntries(t, capped)) != 300 || num(capped["entries_more"]) != 50 {
		t.Fatalf("capped %d, more %v", len(chatEntries(t, capped)), capped["entries_more"])
	}
}

func TestSessionChatCaps(t *testing.T) {
	var entries []sessionfeed.Entry
	for i := range 301 {
		entries = append(entries, feedEntry(i, "hi"))
	}
	_, p := encodeChatJSON(t, entries, "")
	list := chatEntries(t, p)
	if len(list) != 300 || list[0]["id"] != "e1" || list[299]["id"] != "e300" || num(p["entries_more"]) != 1 {
		t.Fatalf("301 entries: %d kept, first %v, more %v", len(list), list[0]["id"], p["entries_more"])
	}

	_, clipped := encodeChatJSON(t, []sessionfeed.Entry{feedEntry(0, strings.Repeat("a", 4001))}, "")
	e := chatEntries(t, clipped)[0]
	if runes(e["text"]) != 4000 || e["text_clipped"] != true {
		t.Fatalf("4001-char text: %d runes, clipped %v", runes(e["text"]), e["text_clipped"])
	}

	big := strings.Repeat("x", 4000)
	entries = entries[:0]
	for i := range 300 {
		entries = append(entries, feedEntry(i, big))
	}
	b, fit := encodeChatJSON(t, entries, "")
	list = chatEntries(t, fit)
	if len(b) > MaxChatBytes || len(list) >= 300 {
		t.Fatalf("payload %d bytes, %d entries", len(b), len(list))
	}
	if list[len(list)-1]["id"] != "e299" || num(fit["entries_more"]) != int64(300-len(list)) {
		t.Fatalf("the oldest are dropped and counted: last %v, more %v", list[len(list)-1]["id"], fit["entries_more"])
	}
	again, _ := encodeChatJSON(t, entries, "")
	if string(again) != string(b) {
		t.Fatal("identical feeds encode differently")
	}
}

// The source holds no sidecar handle (its options have none) and the feed
// read only reads: a pass and a publish change no row of watchtower.db.
func TestSessionChatNeverWritesTheSidecarOrDB(t *testing.T) {
	fx := newFeedFixture(t)
	before := rowCounts(t, fx.d)
	r := newChatRig(t)
	s := SessionChat(r.watches, fx.d, SessionChatOptions{Env: fx.env, Now: r.clock.Now})
	r.watch(fx.session, "", "")
	s.RunDue(context.Background())
	got := chatItems(t, s)
	if len(got) != 1 || len(chatEntries(t, got[itoa(int(fx.session))])) != 2 {
		t.Fatalf("in-process feed read: %v", got)
	}
	if after := rowCounts(t, fx.d); !mapsEqual(before, after) {
		t.Fatalf("the chat wrote the database: %v -> %v", before, after)
	}
}

func TestSessionChatCadence(t *testing.T) {
	ctx := context.Background()
	r := newChatRig(t)
	r.live[7] = time.Now()
	s := r.source(nil, ChatTiming{})
	r.watch(7, "", "")
	s.RunDue(ctx)
	r.clock.advance(2 * time.Second)
	s.RunDue(ctx)
	if r.callCount() != 1 {
		t.Fatal("a live session ran before 3 s")
	}
	r.clock.advance(time.Second)
	s.RunDue(ctx)
	if r.callCount() != 2 {
		t.Fatal("a live session did not run at 3 s")
	}
	if r.nudges != 1 {
		t.Fatalf("an unchanged feed nudged: %d", r.nudges)
	}
	// It stopped being live: one more run publishes the end, then none.
	delete(r.live, 7)
	r.clock.advance(3 * time.Second)
	s.RunDue(ctx)
	r.clock.advance(60 * time.Second)
	s.RunDue(ctx)
	if r.callCount() != 3 {
		t.Fatalf("a finished session ran %d times, want 3", r.callCount())
	}

	// A cold open of a long feed: the tail read, the full payload a Wake
	// later without a read (the tail's save never came), and the read
	// cadence still counts from the tail's read.
	lr := newChatRig(t)
	lr.live[7] = time.Now()
	ls := lr.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		return longFeed(100), nil
	}, ChatTiming{})
	lr.watch(7, "", "")
	ls.RunDue(ctx)
	if _, _, n := entryIDs(t, stored(t, ls, "7")); n != ChatTailEntries || lr.callCount() != 1 {
		t.Fatalf("cold open stored %d entries after %d reads, want the tail after one", n, lr.callCount())
	}
	ls.RunDue(ctx) // another wake at once: the tail stays
	if _, _, n := entryIDs(t, stored(t, ls, "7")); n != ChatTailEntries {
		t.Fatalf("a pass before the tail's save or a Wake stored %d entries", n)
	}
	lr.clock.advance(StandardChatTiming.Wake)
	ls.RunDue(ctx)
	if _, _, n := entryIDs(t, stored(t, ls, "7")); n != 100 || lr.callCount() != 1 {
		t.Fatalf("a Wake later: %d entries after %d reads, want the full one, no read", n, lr.callCount())
	}
	lr.clock.advance(time.Second)
	ls.RunDue(ctx)
	if lr.callCount() != 2 || lr.nudgeCount() != 2 {
		t.Fatalf("at 3 s: %d reads, %d nudges; want 2 reads, tail and full nudged only", lr.callCount(), lr.nudgeCount())
	}
}

func TestSessionChatFailureAndTimeoutKeepTheLastPayload(t *testing.T) {
	ctx := context.Background()
	r := newChatRig(t)
	r.live[7] = time.Now()
	failing := false
	s := r.source(func(_ context.Context, _ int64, _ string) ([]sessionfeed.Entry, error) {
		if failing {
			return nil, errors.New("unreadable")
		}
		return []sessionfeed.Entry{feedEntry(0, "hi")}, nil
	}, ChatTiming{})
	r.watch(7, "", "")
	s.RunDue(ctx)
	first := chatItems(t, s)["7"]
	failing = true
	r.clock.advance(10 * time.Second)
	if n := len(s.RunDue(ctx)); n != 1 {
		t.Fatalf("%d attempted", n)
	}
	if got := chatItems(t, s)["7"]; !reflect.DeepEqual(got, first) {
		t.Fatal("a failure dropped the last payload")
	}

	hung := newChatRig(t)
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	hs := hung.source(func(ctx context.Context, _ int64, _ string) ([]sessionfeed.Entry, error) {
		<-block
		return nil, nil
	}, ChatTiming{Every: 3 * time.Second, Timeout: 50 * time.Millisecond, Wake: time.Second})
	hung.watch(7, "", "")
	hs.RunDue(ctx)
	if len(chatItems(t, hs)) != 0 {
		t.Fatal("a hung read stored a payload")
	}
}

func TestSessionChatReadCutByStopOrExpiryStoresNothing(t *testing.T) {
	r := newChatRig(t)
	s := r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		r.clock.advance(301 * time.Second)
		return []sessionfeed.Entry{feedEntry(0, "hi")}, nil
	}, ChatTiming{})
	r.watch(7, "", "")
	s.RunDue(context.Background())
	if len(chatItems(t, s)) != 0 || len(s.runs) != 0 {
		t.Fatal("a read that outlived its watch stored a payload")
	}

	r2 := newChatRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	s2 := r2.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		cancel()
		return []sessionfeed.Entry{feedEntry(0, "hi")}, nil
	}, ChatTiming{})
	r2.watch(7, "", "")
	s2.RunDue(ctx)
	if len(chatItems(t, s2)) != 0 {
		t.Fatal("the read cut by the hub's stop stored a payload")
	}
}

func TestSessionChatRunDropsEverythingOnStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newChatRig(t)
		s := r.source(nil, ChatTiming{Every: 3 * time.Second, Timeout: time.Second, Wake: 10 * time.Millisecond})
		r.watch(7, "", "")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- s.Run(ctx) }()
		for len(chatItems(t, s)) == 0 { // bubble time: one wake per step
			time.Sleep(10 * time.Millisecond)
			synctest.Wait()
		}
		cancel()
		<-done
		if len(chatItems(t, s)) != 0 || len(r.watches.Active(r.clock.Now())) != 0 {
			t.Fatal("the chat outlived the hub")
		}
	})
}

func TestSessionChatIsUrgentAfterTheAskKinds(t *testing.T) {
	if !slices.Contains(hubslices.UrgentKinds, hubslices.KindSessionChat) {
		t.Fatal("session_chat is not urgent")
	}
	if StandardChatTiming.Every != 3*time.Second || handlers.ChatWatchLength != 5*time.Minute {
		t.Fatal("the chat cadence changed")
	}
}

// feedFixture is a workbench with one Claude session whose transcript holds
// an owner line and an agent line.
type feedFixture struct {
	d       *db.DB
	env     harness.Env
	session int64
}

func newFeedFixture(t *testing.T) feedFixture {
	t.Helper()
	d := db.OpenTestDB(t)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	claude := t.TempDir()
	dir := filepath.Join(claude, "projects", agentlog.Slug(folder))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	project := insertWorkbench(t, d, "acme", folder)
	conv := "00000000-0000-4000-8000-00000000f00d"
	session := lastID(t, exec(t, d, `INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		VALUES (?, 'claude', 'T', ?, ?)`, project, folder, conv))
	lines := []map[string]any{
		{"type": "user", "uuid": "u1", "timestamp": "2026-10-01T10:00:00Z", "message": map[string]any{"role": "user", "content": "hello"}},
		{"type": "assistant", "uuid": "a1", "timestamp": "2026-10-01T10:00:05Z", "message": map[string]any{
			"id": "m1", "role": "assistant", "content": []map[string]any{{"type": "text", "text": "hi there"}}}},
	}
	var b strings.Builder
	for _, l := range lines {
		raw, _ := json.Marshal(l)
		b.Write(raw)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, conv+".jsonl"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return feedFixture{d: d, env: feedEnv(claude, t.TempDir()), session: session}
}

// rowCounts is every table's row count.
func rowCounts(t *testing.T, d *db.DB) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, n := range tableNames(t, d) {
		var c int64
		if err := d.QueryRow(`SELECT COUNT(*) FROM "` + n + `"`).Scan(&c); err != nil {
			continue // a virtual table without its module
		}
		out[n] = c
	}
	return out
}

func tableNames(t *testing.T, d *db.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return names
}

func mapsEqual(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// The pass stops at the next feed once everything was dropped mid-pass
// (Swift runDue's isCurrent check).
func TestSessionChatPassStopsWhenDroppedMidPass(t *testing.T) {
	r := newChatRig(t)
	var s *SessionChatSource
	s = r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		s.dropAll()
		return []sessionfeed.Entry{feedEntry(0, "hi")}, nil
	}, ChatTiming{})
	r.watch(7, "", "")
	r.watch(8, "", "")
	if got := s.RunDue(context.Background()); len(got) != 1 || r.callCount() != 1 {
		t.Fatalf("attempted %v, %d reads: the pass went on after the drop", got, r.callCount())
	}
	if len(chatItems(t, s)) != 0 {
		t.Fatal("the cut read stored a payload")
	}
}

// twin of SessionChatRunnerTests.testAChangedFeedNudgesTheChatKind: the
// first payload is a change, and a feed that changed nudges again.
func TestSessionChatAChangedFeedNudges(t *testing.T) {
	ctx := context.Background()
	r := newChatRig(t)
	r.live[7] = time.Now()
	text := "Hello"
	s := r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		return []sessionfeed.Entry{feedEntry(0, text)}, nil
	}, ChatTiming{})
	r.watch(7, "", "")
	s.RunDue(ctx)
	if r.nudges != 1 {
		t.Fatalf("the first payload nudged %d times, want 1", r.nudges)
	}
	text = "Hello again"
	r.clock.advance(3 * time.Second)
	s.RunDue(ctx)
	if r.nudges != 2 {
		t.Fatalf("a changed feed: %d nudges, want 2", r.nudges)
	}

	// A cold open of a long feed nudges for the tail, then for the full
	// payload, then for a change.
	lr := newChatRig(t)
	lr.live[7] = time.Now()
	n := 100
	ls := lr.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		return longFeed(n), nil
	}, ChatTiming{})
	lr.watch(7, "", "")
	ls.RunDue(ctx)
	if lr.nudgeCount() != 1 {
		t.Fatalf("the tail nudged %d times, want 1", lr.nudgeCount())
	}
	lr.clock.advance(StandardChatTiming.Wake)
	ls.RunDue(ctx)
	if lr.nudgeCount() != 2 {
		t.Fatalf("the full payload: %d nudges, want 2", lr.nudgeCount())
	}
	n = 101
	lr.clock.advance(time.Second)
	ls.RunDue(ctx)
	if lr.nudgeCount() != 3 {
		t.Fatalf("a changed long feed: %d nudges, want 3", lr.nudgeCount())
	}
}

// twin of SessionChatRunnerTests.testRepeatRequestExtendsWatch: a repeated
// request extends the 5-minute watch from the last request.
func TestSessionChatRepeatRequestExtendsTheWatch(t *testing.T) {
	r := newChatRig(t)
	s := r.source(nil, ChatTiming{})
	r.watch(7, "", "")
	s.RunDue(context.Background())
	r.clock.advance(200 * time.Second)
	r.watch(7, "", "")
	r.clock.advance(200 * time.Second)
	if n := len(chatItems(t, s)); n != 1 {
		t.Fatalf("400 s after the first request, 200 s after the last: %d records, want 1", n)
	}
	r.clock.advance(101 * time.Second)
	if got := chatItems(t, s); len(got) != 0 {
		t.Fatalf("the extended watch outlived its 5 minutes: %v", got)
	}
}

// twin of SessionChatRunnerTests.testLoopRunsOnlyWhilePhoneIsLinked: with no
// linked phone the loop wakes but reads no feed.
func TestSessionChatLoopReadsNothingWhileUnlinked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newChatRig(t)
		var checks atomic.Int32
		s := SessionChat(r.watches, nil, SessionChatOptions{
			Timing: ChatTiming{Every: 10 * time.Second, Timeout: 5 * time.Second, Wake: 10 * time.Millisecond},
			Fetch: func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
				r.mu.Lock()
				r.calls = append(r.calls, "read")
				r.mu.Unlock()
				return []sessionfeed.Entry{feedEntry(0, "hi")}, nil
			},
			Active: func() bool {
				checks.Add(1)
				return false
			},
			Now: r.clock.Now,
		})
		r.watch(7, "", "")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- s.Run(ctx) }()
		for checks.Load() < 3 { // bubble time: one wake per step
			time.Sleep(10 * time.Millisecond)
			synctest.Wait()
		}
		cancel()
		<-done
		if n := r.callCount(); n != 0 {
			t.Fatalf("the loop read %d feeds with no linked phone", n)
		}
	})
}

// Runners on request (#1996): a watch the phone opens through the source's
// RequestWatches wakes the loop at once, not on its next 2 s tick.
func TestSessionChatARequestWakesTheLoopAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newChatRig(t)
		s := r.source(nil, ChatTiming{})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- s.Run(ctx) }()
		defer func() { cancel(); <-done }()
		synctest.Wait() // the first pass: no watch, nothing read
		s.RequestWatches().Watch(handlers.ChatWatch{SessionID: 7, Expires: r.clock.Now().Add(handlers.ChatWatchLength)})
		synctest.Wait()
		if n := r.callCount(); n != 1 {
			t.Fatalf("%d reads right after the request, want 1", n)
		}
		if len(r.watches.Active(r.clock.Now())) != 1 {
			t.Fatal("the request opened no watch")
		}
		// A burst of requests while nothing is due reads nothing more.
		for range 5 {
			s.RequestWatches().Watch(handlers.ChatWatch{SessionID: 7, Expires: r.clock.Now().Add(handlers.ChatWatchLength)})
		}
		synctest.Wait()
		if n := r.callCount(); n != 1 {
			t.Fatalf("%d reads after a burst inside Every, want 1", n)
		}
	})
}

// openLog collects the standard logger's lines until the test ends.
func openLog(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&lockedWriter{mu: &mu, w: &buf})
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		var out []string
		for _, l := range strings.Split(buf.String(), "\n") {
			if strings.HasPrefix(l, "hub slices: session chat open:") {
				out = append(out, l)
			}
		}
		return out
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// openRig is a chat rig whose fetch takes 25 ms on the rig's clock and
// returns two entries carrying marker.
func openRig(t *testing.T, marker string) (*chatRig, *SessionChatSource) {
	r := newChatRig(t)
	s := r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		r.clock.advance(25 * time.Millisecond)
		return []sessionfeed.Entry{feedEntry(1, marker), feedEntry(2, marker)}, nil
	}, ChatTiming{})
	return r, s
}

// offer is a publisher cycle that read the source's items.
func offer(t *testing.T, s *SessionChatSource) int {
	t.Helper()
	n := 0
	for _, it := range chatItems(t, s) {
		n += len(chatEntries(t, it))
	}
	return n
}

func TestSessionChatOpenLogsOneLinePerWatch(t *testing.T) {
	lines := openLog(t)
	const marker = "UNIQUE-MARKER-4f2a"
	r, s := openRig(t, marker)
	ctx := context.Background()

	r.watchAged(7, "", "", 1500*time.Millisecond)
	s.RunDue(ctx)
	items, _ := s.Items(ctx)
	if len(items) != 1 {
		t.Fatalf("items %d", len(items))
	}
	if got := lines(); len(got) != 0 {
		t.Fatalf("a line before the publisher saved the record: %v", got)
	}
	r.clock.advance(40 * time.Millisecond)
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	got := lines()
	want := "hub slices: session chat open: request_age_ms=1500 read_ms=25 entries=2 payload_bytes=" +
		itoa(len(items[0].Payload)) + " saved=ok stored_to_saved_ms=40"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("lines %v, want [%s]", got, want)
	}

	// A repeat inside the live watch and a resave log nothing more.
	r.clock.advance(time.Minute)
	r.watch(7, "", "")
	r.clock.advance(handlers.ChatWatchLength / 2)
	s.RunDue(ctx)
	offer(t, s)
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	s.Saved(hubslices.KindChatList, "7", r.clock.Now(), false)
	if got := lines(); len(got) != 1 {
		t.Fatalf("a repeat or a resave logged again: %v", got)
	}

	// The watch expired; a request after it opens a new one.
	r.clock.advance(handlers.ChatWatchLength + time.Second)
	if n := offer(t, s); n != 0 {
		t.Fatalf("expired watch still publishes: %d", n)
	}
	r.watchAged(7, "", "", 0)
	s.RunDue(ctx)
	offer(t, s)
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	got = lines()
	if len(got) != 2 || !strings.HasPrefix(got[1], "hub slices: session chat open: request_age_ms=0 read_ms=25 ") {
		t.Fatalf("lines after the new watch %v, want 2", got)
	}
	for _, l := range got {
		if strings.Contains(l, marker) {
			t.Fatalf("the line holds entry text: %q", l)
		}
	}
}

func TestSessionChatOpenClampsANegativeRequestAge(t *testing.T) {
	lines := openLog(t)
	r := newChatRig(t)
	s := r.source(nil, ChatTiming{})
	r.watchAged(7, "", "", -time.Hour) // the phone's clock is ahead
	s.RunDue(context.Background())
	offer(t, s)
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	if got := lines(); len(got) != 1 || !strings.Contains(got[0], "request_age_ms=0 ") {
		t.Fatalf("lines %v", got)
	}
}

func TestSessionChatOpenLogsAFailedReadOnce(t *testing.T) {
	lines := openLog(t)
	r := newChatRig(t)
	calls := 0
	s := r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		calls++
		if calls <= 2 {
			return nil, errors.New("secret detail of the failure")
		}
		return []sessionfeed.Entry{feedEntry(1, "hi")}, nil
	}, ChatTiming{})
	r.watch(7, "", "")
	s.RunDue(context.Background())
	r.clock.advance(time.Minute)
	s.RunDue(context.Background())
	r.clock.advance(time.Minute)
	s.RunDue(context.Background())
	offer(t, s)
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	got := lines()
	if len(got) != 1 || !strings.Contains(got[0], "read_failed=") || strings.Contains(got[0], "secret") {
		t.Fatalf("lines %v, want one read_failed line without the error text", got)
	}
}

// A watch that expired and was asked for again before any pass pruned the
// first one is a new watch: its own opening read and its own line.
func TestSessionChatOpenQuickReRequestIsANewWatch(t *testing.T) {
	lines := openLog(t)
	r, s := openRig(t, "x")
	ctx := context.Background()
	r.watch(7, "", "")
	s.RunDue(ctx)
	offer(t, s)
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	reads := r.callCount()

	r.clock.advance(handlers.ChatWatchLength + time.Second)
	r.watch(7, "", "") // no Items or RunDue in between
	s.RunDue(ctx)
	if r.callCount() != reads+1 {
		t.Fatalf("the new watch did not read: %d calls after %d", r.callCount(), reads)
	}
	offer(t, s)
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	if got := lines(); len(got) != 2 || !strings.Contains(got[1], "saved=ok") {
		t.Fatalf("lines %v, want one per watch", got)
	}
}

// A save in flight when its watch expired is not the new watch's save.
func TestSessionChatOpenIgnoresTheSaveOfAnEndedWatch(t *testing.T) {
	lines := openLog(t)
	r, s := openRig(t, "x")
	ctx := context.Background()
	r.watch(7, "", "")
	s.RunDue(ctx)
	offer(t, s) // the publisher holds watch A's payload

	r.clock.advance(handlers.ChatWatchLength + time.Second)
	r.watch(7, "", "")
	s.RunDue(ctx) // watch B read and stored; A ended unsaved
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	got := lines()
	if len(got) != 1 || !strings.HasSuffix(got[0], " saved=none") {
		t.Fatalf("lines %v, want only A's saved=none", got)
	}
	offer(t, s)
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	if got = lines(); len(got) != 2 || !strings.Contains(got[1], "saved=ok") {
		t.Fatalf("lines %v, want B's own line", got)
	}
}

// An unchanged, already published payload closes the line without a write.
func TestSessionChatOpenLogsAnUnchangedPayload(t *testing.T) {
	lines := openLog(t)
	r, s := openRig(t, "x")
	r.watch(7, "", "")
	s.RunDue(context.Background())
	offer(t, s)
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), true)
	if got := lines(); len(got) != 1 || !strings.HasSuffix(got[0], " saved=unchanged") {
		t.Fatalf("lines %v", got)
	}
}

// A watch that ends before its payload was saved, or before it was read,
// still says so.
func TestSessionChatOpenLogsAWatchThatEndedUnsaved(t *testing.T) {
	lines := openLog(t)
	r, s := openRig(t, "x")
	ctx := context.Background()
	r.watch(7, "", "")
	s.RunDue(ctx)
	offer(t, s)
	r.watch(8, "", "")
	cut, cancel := context.WithCancel(ctx)
	cancel()
	s.RunDue(cut) // watch 8 is due but nothing was read
	r.clock.advance(handlers.ChatWatchLength + time.Second)
	offer(t, s)
	got := lines()
	if len(got) != 2 {
		t.Fatalf("lines %v, want 2", got)
	}
	slices.Sort(got)
	if !strings.Contains(got[0], "read=none saved=none") || !strings.Contains(got[1], "read_ms=25 entries=2 ") || !strings.HasSuffix(got[1], " saved=none") {
		t.Fatalf("lines %v", got)
	}
}

// lockProbe is a registry that notes whether the source's lock was held
// whenever it was asked for the open watches.
type lockProbe struct {
	handlers.ChatWatches
	s    *SessionChatSource
	free atomic.Int32 // Active calls that found s.mu free
	held atomic.Int32
}

func (p *lockProbe) Active(now time.Time) []handlers.ChatWatch {
	if p.s.mu.TryLock() {
		p.s.mu.Unlock()
		p.free.Add(1)
	} else {
		p.held.Add(1)
	}
	return p.ChatWatches.Active(now)
}

// The registry snapshot is taken under the source's lock, so a pass cannot
// prune with a snapshot another pass has outdated.
func TestSessionChatSnapshotsTheRegistryUnderItsLock(t *testing.T) {
	r := newChatRig(t)
	probe := &lockProbe{ChatWatches: r.watches}
	s := SessionChat(probe, nil, SessionChatOptions{
		Fetch: func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
			return []sessionfeed.Entry{feedEntry(1, "x")}, nil
		},
		Now: r.clock.Now,
	})
	probe.s = s
	ctx := context.Background()
	s.RequestWatches().Watch(handlers.ChatWatch{SessionID: 7, Expires: r.clock.Now().Add(time.Minute)})
	s.RunDue(ctx)
	if _, err := s.Items(ctx); err != nil {
		t.Fatal(err)
	}
	if probe.free.Load() != 0 || probe.held.Load() < 4 {
		t.Fatalf("registry read with the lock free %d times, held %d", probe.free.Load(), probe.held.Load())
	}
}

// A read begun for watch A that ends after watch B took the key over stores
// nothing and stamps nothing on B.
func TestSessionChatReadOfAnEndedWatchIsNotTheNewWatchs(t *testing.T) {
	lines := openLog(t)
	r := newChatRig(t)
	var s *SessionChatSource
	calls := 0
	s = r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		calls++
		if calls == 1 {
			r.clock.advance(handlers.ChatWatchLength + time.Second)
			r.watch(7, "", "") // B opens while A's read is in flight
			s.takeDue()        // and the pass that installs B's run
			return []sessionfeed.Entry{feedEntry(1, "from A")}, nil
		}
		r.clock.advance(25 * time.Millisecond)
		return []sessionfeed.Entry{feedEntry(1, "from B")}, nil
	}, ChatTiming{})
	ctx := context.Background()
	r.watch(7, "", "")
	s.RunDue(ctx)
	if n := offer(t, s); n != 0 {
		t.Fatalf("A's read was stored for B: %d entries", n)
	}
	if got := lines(); len(got) != 1 || !strings.HasSuffix(got[0], " read=none saved=none") {
		t.Fatalf("lines %v, want only A's read=none", got)
	}
	r.clock.advance(handlers.ChatWatchLength / 10) // past Every, inside B's watch
	s.RunDue(ctx)
	offer(t, s)
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	got := lines()
	if len(got) != 2 || !strings.Contains(got[1], " read_ms=25 entries=1 ") || !strings.Contains(got[1], "saved=ok") {
		t.Fatalf("lines %v, want B's own read", got)
	}
}

// A watch that ends before the runner's first pass still logs its line.
func TestSessionChatOpenLogsAWatchThatEndedBeforeAnyPass(t *testing.T) {
	lines := openLog(t)
	r := newChatRig(t)
	s := r.source(nil, ChatTiming{})
	now := r.clock.Now()
	s.RequestWatches().Watch(handlers.ChatWatch{
		SessionID: 7, Expires: now.Add(time.Minute), RequestedAt: now.Add(-time.Second), ReceivedAt: now,
	})
	r.clock.advance(2 * time.Minute)
	offer(t, s)
	got := lines()
	if len(got) != 1 || got[0] != "hub slices: session chat open: request_age_ms=1000 read=none saved=none" {
		t.Fatalf("lines %v", got)
	}
}

// feedEnv points the Claude and Codex modules at the fixture's homes.
func feedEnv(claudeHome, codexHome string) harness.Env {
	return harness.Env{Overrides: map[harness.ID]harness.Override{
		harness.ID(agentkind.Claude): {Home: func() string { return claudeHome }},
		harness.ID(agentkind.Codex):  {Home: func() string { return codexHome }},
	}}
}

// Item.ReadAt is the start of the read behind the payload beside it: taken
// with the payload copy, unmoved by a read in flight or a failed one.
func TestSessionChatItemsCarryReadAt(t *testing.T) {
	ctx := context.Background()
	r := newChatRig(t)
	var fail error
	var block, started chan struct{}
	text := "one"
	s := r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		if block != nil {
			close(started)
			<-block
		}
		return []sessionfeed.Entry{feedEntry(1, text)}, fail
	}, ChatTiming{})
	// check compares each item's ReadAt and, so the pairing is pinned, its text.
	check := func(when string, at map[string]time.Time, texts map[string]string) {
		t.Helper()
		items, err := s.Items(ctx)
		if err != nil || len(items) != len(at) {
			t.Fatalf("%s: %d items, %v", when, len(items), err)
		}
		for _, it := range items {
			got := chatEntries(t, decode(t, it.Payload))[0]["text"]
			if it.Keep || !it.ReadAt.Equal(at[it.ID]) || got != texts[it.ID] {
				t.Fatalf("%s: item %s keep=%v read at %v text %v; want %v %q",
					when, it.ID, it.Keep, it.ReadAt, got, at[it.ID], texts[it.ID])
			}
		}
	}

	r.watch(7, "", "")
	t1 := r.clock.Now()
	s.RunDue(ctx)
	r.clock.advance(time.Second)
	text = "two"
	r.watch(8, "", "")
	t2 := r.clock.Now()
	s.RunDue(ctx)
	check("two records", map[string]time.Time{"7": t1, "8": t2}, map[string]string{"7": "one", "8": "two"})

	// A second read of session 7 in flight: still the first payload and start.
	r.live[7] = r.clock.Now()
	r.clock.advance(StandardChatTiming.Every)
	t3 := r.clock.Now()
	text = "three"
	block, started = make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	release := sync.OnceFunc(func() { close(block) })
	t.Cleanup(func() { release(); <-done })
	go func() {
		defer close(done)
		s.RunDue(ctx)
	}()
	waitEntered(t, started, done)
	check("read in flight", map[string]time.Time{"7": t1, "8": t2}, map[string]string{"7": "one", "8": "two"})
	r.clock.advance(time.Second)
	release()
	<-done
	check("after it", map[string]time.Time{"7": t3, "8": t2}, map[string]string{"7": "three", "8": "two"})

	// An unchanged re-read is the read behind the payload now; a failed one
	// is not.
	block = nil
	r.clock.advance(StandardChatTiming.Every)
	t4 := r.clock.Now()
	s.RunDue(ctx)
	check("unchanged re-read", map[string]time.Time{"7": t4, "8": t2}, map[string]string{"7": "three", "8": "two"})
	fail = errors.New("boom")
	r.clock.advance(StandardChatTiming.Every)
	s.RunDue(ctx)
	if r.callCount() != 5 {
		t.Fatalf("%d reads, want 5", r.callCount())
	}
	check("failed read", map[string]time.Time{"7": t4, "8": t2}, map[string]string{"7": "three", "8": "two"})

	// The copy a failed read stores without the activity keeps the good
	// read's start.
	m := newActivityRig(t)
	at := m.clock.Now()
	m.src.RunDue(ctx)
	m.failNext()
	m.src.RunDue(ctx)
	items, err := m.src.Items(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("after the failed read: %d items, %v", len(items), err)
	}
	if _, ok := decode(t, items[0].Payload)["activity"]; ok || !items[0].ReadAt.Equal(at) {
		t.Fatalf("stripped payload %s read at %v, want no activity and %v", items[0].Payload, items[0].ReadAt, at)
	}
}

// activityRig is a live main chat whose payload carries activity; failNext
// advances to the next cadence and makes that read fail.
type activityRig struct {
	*chatRig
	src  *SessionChatSource
	fail error
}

func newActivityRig(t *testing.T) *activityRig {
	m := &activityRig{chatRig: newChatRig(t)}
	m.live[7] = m.clock.Now()
	m.liveRead = func(context.Context, int64) (*sessionfeed.Live, error) {
		return &sessionfeed.Live{TurnActive: true}, nil
	}
	m.src = m.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		return []sessionfeed.Entry{feedEntry(1, "one")}, m.fail
	}, ChatTiming{})
	m.watch(7, "", "")
	return m
}

func (m *activityRig) failNext() {
	m.fail = errors.New("boom")
	m.clock.advance(StandardChatTiming.Every)
}

type chatReadCall struct {
	id      string
	readAt  time.Time
	changed bool
}

func TestSessionChatOnRead(t *testing.T) {
	ctx := context.Background()
	r := newChatRig(t)
	r.live[7] = r.clock.Now()
	n := 100
	var fail error
	s := r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		return longFeed(n), fail
	}, ChatTiming{})
	var calls []chatReadCall
	s.o.OnRead = func(id string, readAt time.Time, changed bool) {
		calls = append(calls, chatReadCall{id, readAt, changed})
		if !s.mu.TryLock() {
			t.Error("OnRead was called under the source's mutex")
			return
		}
		s.mu.Unlock()
		// The read's full payload is already what Items returns.
		items, err := s.Items(ctx)
		if err != nil || len(items) != 1 || items[0].ID != id || !items[0].ReadAt.Equal(readAt) {
			t.Errorf("inside OnRead: %d items, %v; want %s read at %v", len(items), err, id, readAt)
			return
		}
		p := decode(t, items[0].Payload)
		if _, partial := p["partial"]; partial || len(chatEntries(t, p)) != n {
			t.Errorf("inside OnRead: partial=%v, %d entries, want the full %d", partial, len(chatEntries(t, p)), n)
		}
	}
	want := func(when string, w ...chatReadCall) {
		t.Helper()
		if !slices.EqualFunc(calls, w, func(a, b chatReadCall) bool {
			return a.id == b.id && a.changed == b.changed && a.readAt.Equal(b.readAt)
		}) {
			t.Fatalf("%s: calls %v, want %v", when, calls, w)
		}
		calls = nil
	}

	r.watch(7, "agent", "toolu_1")
	coldAt := r.clock.Now()
	s.RunDue(ctx)
	want("after the tail")
	r.clock.advance(StandardChatTiming.Wake)
	s.RunDue(ctx)
	want("after the full payload", chatReadCall{"7-agent", coldAt, true})
	if r.callCount() != 1 {
		t.Fatalf("%d reads, want 1", r.callCount())
	}
	items, err := s.Items(ctx)
	if err != nil || len(items) != 1 || !items[0].ReadAt.Equal(coldAt) {
		t.Fatalf("the full payload of a cold open: %d items, %v; want the cold read's start", len(items), err)
	}

	r.clock.advance(StandardChatTiming.Every)
	at := r.clock.Now()
	s.RunDue(ctx)
	want("unchanged read", chatReadCall{"7-agent", at, false})

	n = 101
	r.clock.advance(StandardChatTiming.Every)
	at = r.clock.Now()
	s.RunDue(ctx)
	want("changed read", chatReadCall{"7-agent", at, true})

	fail = errors.New("boom")
	r.clock.advance(StandardChatTiming.Every)
	s.RunDue(ctx)
	if r.callCount() != 4 {
		t.Fatalf("%d reads, want 4", r.callCount())
	}
	want("failed read")

	// A failed read of a live main chat also stores, without the activity:
	// still no call.
	m := newActivityRig(t)
	reads := 0
	m.src.o.OnRead = func(string, time.Time, bool) { reads++ }
	m.src.RunDue(ctx)
	if _, ok := stored(t, m.src, "7")["activity"]; !ok || reads != 1 {
		t.Fatalf("the good read: activity %v, %d calls", ok, reads)
	}
	m.failNext()
	m.src.RunDue(ctx)
	if _, ok := stored(t, m.src, "7")["activity"]; ok || reads != 1 {
		t.Fatalf("the failed read: activity kept %v, %d calls", ok, reads)
	}
}
