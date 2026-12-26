package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"watchtower/internal/agentkind"
	"watchtower/internal/harness"
	"watchtower/internal/sessionfeed"
)

// The main chat's activity line (spec phone-live-feedback §1): the agent's
// current or last tool and the turn's start, from sessionfeed.LiveOf.

var (
	activityTurnAt  = time.Unix(1_700_000_100, 0)
	activityStarted = time.Unix(1_700_000_110, 0)
	activityDone    = time.Unix(1_700_000_120, 0)
)

// liveSnapshot is a Live as LiveOf builds it, with every field the wire
// must leave out filled in.
func liveSnapshot(active bool) *sessionfeed.Live {
	l := &sessionfeed.Live{
		ObservedAt: time.Unix(1_800_000_000, 0), Conversation: "c1", TurnAt: activityTurnAt, TurnActive: active,
		Latest: &sessionfeed.LiveAction{ID: "y", Tool: "Read", Summary: "session_chat.go", StartedAt: activityTurnAt,
			CompletedAt: activityDone, More: 2, Detail: "secret detail"},
		Agents:      []sessionfeed.LiveAgent{{StartedAt: activityTurnAt}},
		AgentsState: "known",
		Steps:       []sessionfeed.LiveAction{{ID: "s1", Tool: "Read"}},
		StepsMore:   4,
	}
	if active {
		l.Current = &sessionfeed.LiveAction{ID: "x", Tool: "Bash", Summary: "go test", StartedAt: activityStarted, More: 3, Detail: "secret detail"}
	}
	return l
}

// liveRig is a rig whose session 7 is live and whose Live returns read().
func liveRig(t *testing.T, read func() (*sessionfeed.Live, error)) (*chatRig, *SessionChatSource) {
	t.Helper()
	r := newChatRig(t)
	r.live[7] = time.Unix(1_800_000_000, 0)
	r.liveRead = func(context.Context, int64) (*sessionfeed.Live, error) { return read() }
	return r, r.source(nil, ChatTiming{})
}

func (r *chatRig) liveCallCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.liveCalls
}

func activityOfPayload(t *testing.T, p map[string]any) map[string]any {
	t.Helper()
	if p == nil {
		t.Fatal("no payload stored")
	}
	a, ok := p["activity"].(map[string]any)
	if !ok {
		t.Fatalf("no activity object in %v", p)
	}
	return a
}

// keysAnywhere is every object key at any depth of v.
func keysAnywhere(v any, out map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			out[k] = true
			keysAnywhere(e, out)
		}
	case []any:
		for _, e := range x {
			keysAnywhere(e, out)
		}
	}
}

func TestSessionChatActivityOnLiveMainChat(t *testing.T) {
	r, s := liveRig(t, func() (*sessionfeed.Live, error) { return liveSnapshot(true), nil })
	r.watch(7, "", "")
	s.RunDue(context.Background())
	p := stored(t, s, "7")
	a := activityOfPayload(t, p)
	if a["turn_active"] != true || float(a["turn_at"]) != float64(activityTurnAt.Unix()) {
		t.Fatalf("activity %v", a)
	}
	cur, ok := a["current"].(map[string]any)
	if !ok || cur["tool"] != "Bash" || cur["summary"] != "go test" || float(cur["started_at"]) != float64(activityStarted.Unix()) {
		t.Fatalf("current %v", a["current"])
	}
	for _, k := range []string{"id", "more", "completed_at"} {
		if _, ok := cur[k]; ok {
			t.Errorf("current carries %s", k)
		}
	}
	keys := map[string]bool{}
	keysAnywhere(p, keys)
	for _, k := range []string{"observed_at", "steps", "agents", "agents_state", "steps_more", "conversation", "detail", "Detail"} {
		if keys[k] {
			t.Errorf("the payload carries %s", k)
		}
	}
	if strings.Contains(string(mustPayload(t, s, "7")), "secret detail") {
		t.Fatal("the tool detail left the hub")
	}
	if len(chatEntries(t, p)) != 1 {
		t.Fatalf("entries %v", p["entries"])
	}
}

func mustPayload(t *testing.T, s *SessionChatSource, id string) []byte {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, r := range s.runs {
		if k.id() == id && r.payload != nil {
			return bytes.Clone(r.payload)
		}
	}
	t.Fatalf("no payload for %s", id)
	return nil
}

func TestSessionChatActivityTurnEnded(t *testing.T) {
	r, s := liveRig(t, func() (*sessionfeed.Live, error) { return liveSnapshot(false), nil })
	r.watch(7, "", "")
	s.RunDue(context.Background())
	a := activityOfPayload(t, stored(t, s, "7"))
	if a["turn_active"] != false {
		t.Fatalf("turn_active %v", a["turn_active"])
	}
	if _, ok := a["current"]; ok {
		t.Fatal("an ended turn carries current")
	}
	latest, ok := a["latest"].(map[string]any)
	if !ok || latest["tool"] != "Read" || float(latest["completed_at"]) != float64(activityDone.Unix()) {
		t.Fatalf("latest %v", a["latest"])
	}
}

// A failed Live read drops the activity and keeps the entries; the next run
// replaces it, and a later failure drops it again. The failure is logged once
// per watch.
func TestSessionChatActivityFailureDropsActivityKeepsEntries(t *testing.T) {
	var mu sync.Mutex
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&lockedWriter{mu: &mu, w: &buf})
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })

	fail := true
	r, s := liveRig(t, func() (*sessionfeed.Live, error) {
		if fail {
			return nil, errors.New("transcript gone")
		}
		return liveSnapshot(true), nil
	})
	ctx := context.Background()
	r.watch(7, "", "")
	s.RunDue(ctx)
	p := stored(t, s, "7")
	if p == nil || len(chatEntries(t, p)) != 1 {
		t.Fatalf("a failed Live read lost the entries: %v", p)
	}
	if _, ok := p["activity"]; ok {
		t.Fatal("a failed Live read stored an activity")
	}

	fail = false
	r.clock.advance(StandardChatTiming.Every)
	s.RunDue(ctx)
	activityOfPayload(t, stored(t, s, "7"))

	fail = true
	r.clock.advance(StandardChatTiming.Every)
	s.RunDue(ctx)
	p = stored(t, s, "7")
	if _, ok := p["activity"]; ok {
		t.Fatal("a failed Live read kept the previous activity")
	}
	if len(chatEntries(t, p)) != 1 {
		t.Fatalf("entries %v", p["entries"])
	}
	mu.Lock()
	logged := strings.Count(buf.String(), "activity of session 7")
	text := buf.String()
	mu.Unlock()
	if logged != 1 {
		t.Fatalf("the activity failure was logged %d times, want once per watch:\n%s", logged, text)
	}
	if strings.Contains(text, "transcript gone") {
		t.Fatal("the log carries the error text, not its class")
	}
}

func TestSessionChatActivityAbsentWhenNotLive(t *testing.T) {
	r, s := liveRig(t, func() (*sessionfeed.Live, error) { return liveSnapshot(true), nil })
	delete(r.live, 7)
	r.watch(7, "", "")
	s.RunDue(context.Background())
	p := stored(t, s, "7")
	if _, ok := p["activity"]; ok || p == nil {
		t.Fatalf("a session that is not live: %v", p)
	}
	if n := r.liveCallCount(); n != 0 {
		t.Fatalf("Live called %d times for a session that is not live", n)
	}
}

func TestSessionChatActivityOnlyOnMainChat(t *testing.T) {
	r, s := liveRig(t, func() (*sessionfeed.Live, error) { return liveSnapshot(true), nil })
	r.watch(7, "a1b2", "toolu_01a")
	s.RunDue(context.Background())
	p := stored(t, s, "7-a1b2")
	if _, ok := p["activity"]; ok || p == nil {
		t.Fatalf("a subagent payload: %v", p)
	}
	if n := r.liveCallCount(); n != 0 {
		t.Fatalf("Live called %d times for a subagent", n)
	}
}

func TestSessionChatActivityNotInTail(t *testing.T) {
	ctx := context.Background()
	r := newChatRig(t)
	r.live[7] = time.Unix(1_800_000_000, 0)
	r.liveRead = func(context.Context, int64) (*sessionfeed.Live, error) { return liveSnapshot(true), nil }
	s := r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) { return longFeed(100), nil }, ChatTiming{})
	r.watch(7, "", "")
	s.RunDue(ctx)
	tail := stored(t, s, "7")
	if tail["partial"] != true {
		t.Fatalf("the cold open stored no tail: %v", tail["partial"])
	}
	if _, ok := tail["activity"]; ok {
		t.Fatal("the tail carries activity")
	}
	r.clock.advance(StandardChatTiming.Wake)
	s.RunDue(ctx)
	full := stored(t, s, "7")
	if _, ok := full["partial"]; ok {
		t.Fatal("the full payload did not follow the tail")
	}
	activityOfPayload(t, full)
	if r.callCount() != 1 || r.liveCallCount() != 1 {
		t.Fatalf("%d feed reads, %d Live reads: the tail and the full payload are one read", r.callCount(), r.liveCallCount())
	}
}

// The payloads are memory-only: a new source (a restarted hub) over the same
// watch rebuilds the activity on its first run.
func TestSessionChatActivityRebuiltAfterRestart(t *testing.T) {
	r, s := liveRig(t, func() (*sessionfeed.Live, error) { return liveSnapshot(true), nil })
	r.watch(7, "", "")
	s.RunDue(context.Background())
	activityOfPayload(t, stored(t, s, "7"))
	again := r.source(nil, ChatTiming{})
	if stored(t, again, "7") != nil {
		t.Fatal("a new source starts with a payload")
	}
	again.RunDue(context.Background())
	activityOfPayload(t, stored(t, again, "7"))
}

func TestSessionChatActivitySummaryClipped(t *testing.T) {
	long := strings.Repeat("é", 10_000)
	r, s := liveRig(t, func() (*sessionfeed.Live, error) {
		l := liveSnapshot(true)
		l.Current.Summary, l.Latest.Summary = long, long
		return l, nil
	})
	r.watch(7, "", "")
	s.RunDue(context.Background())
	a := activityOfPayload(t, stored(t, s, "7"))
	for _, k := range []string{"current", "latest"} {
		sum, _ := a[k].(map[string]any)["summary"].(string)
		if n := utf8.RuneCountInString(sum); n == 0 || n > maxChatLabel {
			t.Fatalf("%s summary has %d runes, want 1..%d", k, n, maxChatLabel)
		}
	}
}

// The activity carries no clock of its own: an unchanged chat and activity
// encode to the same bytes, so the second run nudges nothing.
func TestSessionChatActivityStableBytes(t *testing.T) {
	r, s := liveRig(t, func() (*sessionfeed.Live, error) {
		l := liveSnapshot(true)
		l.ObservedAt = time.Now() // differs on every read; never on the wire
		return l, nil
	})
	ctx := context.Background()
	r.watch(7, "", "")
	s.RunDue(ctx)
	first := mustPayload(t, s, "7")
	nudges := r.nudgeCount()
	r.clock.advance(StandardChatTiming.Every)
	s.RunDue(ctx)
	if !bytes.Equal(first, mustPayload(t, s, "7")) {
		t.Fatal("the same chat and activity encoded to other bytes")
	}
	if r.liveCallCount() != 2 || r.nudgeCount() != nudges {
		t.Fatalf("%d Live reads, %d nudges after an unchanged re-read (was %d)", r.liveCallCount(), r.nudgeCount(), nudges)
	}
}

// With Live nil the source reads the session's transcript in-process
// (sessionagent.ReadSessionLive under Env).
func TestSessionChatActivityInProcessReader(t *testing.T) {
	fx := newFeedFixture(t)
	r := newChatRig(t)
	r.live[fx.session] = time.Unix(1_800_000_000, 0)
	s := SessionChat(r.watches, fx.d, SessionChatOptions{
		Env: fx.env, Now: r.clock.Now,
		Liveness: func() Liveness { return Liveness{Runs: r.live} },
	})
	r.watch(fx.session, "", "")
	s.RunDue(context.Background())
	a := activityOfPayload(t, stored(t, s, itoa(int(fx.session))))
	if _, ok := a["turn_active"].(bool); !ok {
		t.Fatalf("activity %v", a)
	}
}

// A cold open's tail is stored before the activity read: a Live read that
// has not returned yet does not hold it back. The fake records what it saw
// without blocking on the test, so a skipped Live read fails, never hangs.
func TestSessionChatActivityDoesNotHoldBackTail(t *testing.T) {
	ctx := context.Background()
	r := newChatRig(t)
	r.live[7] = time.Unix(1_800_000_000, 0)
	s := (*SessionChatSource)(nil)
	seen := make(chan map[string]any, 1)
	nudged := make(chan int, 1)
	r.liveRead = func(context.Context, int64) (*sessionfeed.Live, error) {
		seen <- stored(t, s, "7")
		nudged <- r.nudgeCount()
		return liveSnapshot(true), nil
	}
	s = r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) { return longFeed(100), nil }, ChatTiming{})
	r.watch(7, "", "")
	s.RunDue(ctx)
	select {
	case tail := <-seen:
		if tail == nil || tail["partial"] != true {
			t.Fatalf("the tail was not stored before the activity read: %v", tail)
		}
		if n := <-nudged; n < 1 {
			t.Fatal("the tail did not nudge the publisher before the activity read")
		}
	default:
		t.Fatal("the activity was never read")
	}
	r.clock.advance(StandardChatTiming.Wake)
	s.RunDue(ctx)
	activityOfPayload(t, stored(t, s, "7"))
}

// failingRig is a live session 7 with activity whose entry read returns
// feed until fail is called.
func failingRig(t *testing.T, feed []sessionfeed.Entry) (*chatRig, *SessionChatSource, func()) {
	t.Helper()
	r := newChatRig(t)
	r.live[7] = time.Unix(1_800_000_000, 0)
	r.liveRead = func(context.Context, int64) (*sessionfeed.Live, error) { return liveSnapshot(true), nil }
	var mu sync.Mutex
	failing := false
	s := r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		mu.Lock()
		defer mu.Unlock()
		if failing {
			return nil, errors.New("transcript gone")
		}
		return feed, nil
	}, ChatTiming{})
	return r, s, func() {
		mu.Lock()
		failing = true
		mu.Unlock()
	}
}

// byteCapFeed is a feed whose full payload keeps every entry without the
// activity of liveSnapshot(true) and drops its oldest one with it: the byte
// cap, not the entry cap, decides.
func byteCapFeed(t *testing.T) []sessionfeed.Entry {
	t.Helper()
	encode := func(feed []sessionfeed.Entry) []byte {
		b, err := encodeChatPayload(feed, 7, "", true, nil, MaxChatEntries)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var feed []sessionfeed.Entry
	for len(encode(feed)) <= MaxChatBytes-4000 {
		feed = append(feed, feedEntry(len(feed), strings.Repeat("x", 3000)))
	}
	pad := MaxChatBytes - 5 - len(encode(append(feed, feedEntry(len(feed), ""))))
	if pad < 0 || pad > MaxChatText {
		t.Fatalf("pad %d", pad)
	}
	return append(feed, feedEntry(len(feed), strings.Repeat("x", pad)))
}

// A failed entry read keeps the dialog byte for byte (FEED-05: entries and
// entries_more) but drops the activity it can no longer vouch for,
// publishing once for a run of failures. The chat sits at the byte cap, so
// re-rendering it without the activity would let its oldest entry back in.
func TestSessionChatActivityDroppedWhenEntryReadFails(t *testing.T) {
	ctx := context.Background()
	feed := byteCapFeed(t)
	if len(feed) >= MaxChatEntries {
		t.Fatalf("%d entries: the entry cap would decide", len(feed))
	}
	withAct, err := encodeChatPayload(feed, 7, "", true, activityOf(liveSnapshot(true)), MaxChatEntries)
	if err != nil {
		t.Fatal(err)
	}
	without, err := encodeChatPayload(feed, 7, "", true, nil, MaxChatEntries)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(rawFields(t, withAct)["entries_more"], rawFields(t, without)["entries_more"]) {
		t.Fatal("the fixture does not sit at the byte cap: a re-render would keep the same entries")
	}

	r, s, fail := failingRig(t, feed)
	r.watch(7, "", "")
	s.RunDue(ctx) // the tail
	r.clock.advance(StandardChatTiming.Wake)
	s.RunDue(ctx) // the held full, with activity
	before := rawFields(t, mustPayload(t, s, "7"))
	if before["activity"] == nil || string(before["entries_more"]) != "1" || before["partial"] != nil {
		t.Fatalf("want a full payload with activity that cut one entry, got entries_more=%s keys %v", before["entries_more"], rawKeys(before))
	}
	nudges := r.nudgeCount()

	fail()
	for range 3 {
		r.clock.advance(StandardChatTiming.Every)
		s.RunDue(ctx)
	}
	after := rawFields(t, mustPayload(t, s, "7"))
	if after["activity"] != nil {
		t.Fatalf("a failed read kept the activity: %s", after["activity"])
	}
	delete(before, "activity")
	for k, v := range before {
		if !bytes.Equal(v, after[k]) {
			t.Errorf("%s changed: %.80s -> %.80s", k, v, after[k])
		}
	}
	if len(after) != len(before) {
		t.Errorf("keys %v, want %v", rawKeys(after), rawKeys(before))
	}
	if got := r.nudgeCount() - nudges; got != 1 {
		t.Fatalf("three failed reads nudged %d times, want once", got)
	}
}

// A failed read of a chat whose payload has no activity (the session is not
// live) stores nothing and nudges nobody.
func TestSessionChatActivityFailedReadWithoutActivityStoresNothing(t *testing.T) {
	ctx := context.Background()
	r, s, fail := failingRig(t, []sessionfeed.Entry{feedEntry(1, "Hello")})
	delete(r.live, 7)
	r.watch(7, "", "")
	s.RunDue(ctx)
	before := mustPayload(t, s, "7")
	if rawFields(t, before)["activity"] != nil {
		t.Fatal("a session that is not live got activity")
	}
	nudges := r.nudgeCount()
	r.mu.Lock()
	r.live[7] = time.Unix(1_800_000_000, 0) // live again, so it is read
	r.mu.Unlock()
	fail()
	r.clock.advance(StandardChatTiming.Every)
	s.RunDue(ctx)
	if r.callCount() != 2 {
		t.Fatalf("%d reads, want the failed one too", r.callCount())
	}
	if !bytes.Equal(before, mustPayload(t, s, "7")) || r.nudgeCount() != nudges {
		t.Fatal("a failed read re-stored a payload that had no activity")
	}
}

// A chat with activity and no dialog entries yet still drops its activity
// on a failed read: the stored payload decides, not the entries.
func TestSessionChatActivityDroppedWithNoEntries(t *testing.T) {
	ctx := context.Background()
	r, s, fail := failingRig(t, nil)
	r.watch(7, "", "")
	s.RunDue(ctx)
	before := rawFields(t, mustPayload(t, s, "7"))
	if before["activity"] == nil {
		t.Fatalf("no activity stored: keys %v", rawKeys(before))
	}
	fail()
	r.clock.advance(StandardChatTiming.Every)
	s.RunDue(ctx)
	after := rawFields(t, mustPayload(t, s, "7"))
	if after["activity"] != nil {
		t.Fatalf("a failed read kept the activity: %s", after["activity"])
	}
	if !bytes.Equal(before["entries"], after["entries"]) {
		t.Fatalf("entries %s -> %s", before["entries"], after["entries"])
	}
}

// A real transcript whose turn ended still carries its last completed
// action as latest (LiveOf's Latest is nil then).
func TestSessionChatActivityEndedTurnKeepsLatest(t *testing.T) {
	fx := newFeedFixture(t)
	paths, err := filepath.Glob(filepath.Join(fx.env.Overrides[harness.ID(agentkind.Claude)].Home(), "projects", "*", "*.jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("transcripts %v: %v", paths, err)
	}
	more := `{"type":"assistant","uuid":"a2","timestamp":"2026-10-01T10:00:06Z","message":{"id":"m2","role":"assistant","content":[{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"go test"}}]}}
{"type":"user","uuid":"u2","timestamp":"2026-10-01T10:00:08Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"ok"}]}}
{"type":"assistant","uuid":"a3","timestamp":"2026-10-01T10:00:09Z","message":{"id":"m3","role":"assistant","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn"}}
`
	f, err := os.OpenFile(paths[0], os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(more); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	r := newChatRig(t)
	r.live[fx.session] = time.Unix(1_800_000_000, 0)
	s := SessionChat(r.watches, fx.d, SessionChatOptions{
		Env: fx.env, Now: r.clock.Now,
		Liveness: func() Liveness { return Liveness{Runs: r.live} },
	})
	r.watch(fx.session, "", "")
	s.RunDue(context.Background())
	a := activityOfPayload(t, stored(t, s, itoa(int(fx.session))))
	if a["turn_active"] != false {
		t.Fatalf("turn_active %v", a["turn_active"])
	}
	if _, ok := a["current"]; ok {
		t.Fatalf("an ended turn has a current action: %v", a["current"])
	}
	latest, ok := a["latest"].(map[string]any)
	if !ok || latest["tool"] != "Bash" || latest["summary"] != "go test" ||
		float(latest["completed_at"]) != float64(time.Date(2026, 10, 1, 10, 0, 8, 0, time.UTC).Unix()) {
		t.Fatalf("latest %v", a["latest"])
	}
}

// rawFields is a payload's top-level values as their exact bytes.
func rawFields(t *testing.T, payload []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(payload, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func rawKeys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
