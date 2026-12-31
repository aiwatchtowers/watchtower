package sources

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"watchtower/internal/hub/actions/handlers"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/sessionfeed"
)

// Tail first (spec 2026-12-08 Part 2): a cold open stores the newest
// ChatTailEntries, then the full payload of the same read.

func longFeed(n int) []sessionfeed.Entry {
	out := make([]sessionfeed.Entry, 0, 2*n)
	for i := range n {
		// Tool calls are not phone kinds: they count for neither cut.
		out = append(out, feedEntry(i, "x"), sessionfeed.Entry{ID: "t" + itoa(i), Kind: "tool_use", Text: "x"})
	}
	return out
}

// tailRig is a chat rig whose feed is feed() and which records every
// payload it stored (one per nudge).
func tailRig(t *testing.T, feed func() []sessionfeed.Entry) (*chatRig, *SessionChatSource) {
	r := newChatRig(t)
	s := r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		return feed(), nil
	}, ChatTiming{})
	return r, s
}

func (r *chatRig) nudgeCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nudges
}

// stored is the run's current payload, decoded, without a publisher cycle.
func stored(t *testing.T, s *SessionChatSource, id string) map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, r := range s.runs {
		if k.id() == id && r.payload != nil {
			return decode(t, r.payload)
		}
	}
	return nil
}

func entryIDs(t *testing.T, p map[string]any) (first, last string, n int) {
	t.Helper()
	list := chatEntries(t, p)
	return list[0]["id"].(string), list[len(list)-1]["id"].(string), len(list)
}

func TestSessionChatColdOpenPublishesTailThenFull(t *testing.T) {
	ctx := context.Background()
	r, s := tailRig(t, func() []sessionfeed.Entry { return longFeed(350) })
	r.watch(7, "", "")
	if got := s.RunDue(ctx); len(got) != 1 {
		t.Fatalf("attempted %v", got)
	}
	tail := chatItems(t, s)["7"]
	if first, last, n := entryIDs(t, tail); n != ChatTailEntries || first != "e310" || last != "e349" ||
		num(tail["entries_more"]) != 310 {
		t.Fatalf("tail %s..%s (%d), more %v; want the newest 40, the cut counted", first, last, n, tail["entries_more"])
	}
	if r.nudgeCount() != 1 {
		t.Fatalf("the tail nudged %d times", r.nudgeCount())
	}
	// The publisher's save of the tail wakes the loop for the full payload.
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	select {
	case <-s.wake:
	default:
		t.Fatal("the tail's save did not wake the loop")
	}
	// The next pass, at the same instant: the full payload, no read.
	if got := s.RunDue(ctx); len(got) != 0 {
		t.Fatalf("the full pass read %v", got)
	}
	full := chatItems(t, s)["7"]
	if first, last, n := entryIDs(t, full); n != MaxChatEntries || first != "e50" || last != "e349" ||
		num(full["entries_more"]) != 50 {
		t.Fatalf("full %s..%s (%d), more %v", first, last, n, full["entries_more"])
	}
	if r.nudgeCount() != 2 || r.callCount() != 1 {
		t.Fatalf("%d nudges, %d reads; want tail and full nudged, one read", r.nudgeCount(), r.callCount())
	}
	// Then nothing more until the cadence says so.
	s.RunDue(ctx)
	if r.callCount() != 1 || r.nudgeCount() != 2 {
		t.Fatalf("after the full payload: %d reads, %d nudges", r.callCount(), r.nudgeCount())
	}
}

// A repeat request inside a live watch (its run has a payload) and a short
// feed store the full payload at once: no tail.
func TestSessionChatWarmWatchSkipsTheTail(t *testing.T) {
	ctx := context.Background()
	n := 350
	r, s := tailRig(t, func() []sessionfeed.Entry { return longFeed(n) })
	r.live[7] = time.Now()
	r.watch(7, "", "")
	s.RunDue(ctx) // tail
	r.clock.advance(StandardChatTiming.Wake)
	s.RunDue(ctx) // full
	r.clock.advance(time.Minute)
	r.watch(7, "", "") // the phone's repeat
	n = 360
	s.RunDue(ctx)
	p := stored(t, s, "7")
	if _, last, got := entryIDs(t, p); got != MaxChatEntries || last != "e359" {
		t.Fatalf("warm read stored %d entries up to %s, want the full 300", got, last)
	}
	if r.nudgeCount() != 3 || r.callCount() != 2 {
		t.Fatalf("%d nudges, %d reads; want one store for the warm read", r.nudgeCount(), r.callCount())
	}
	s.RunDue(ctx)
	if r.nudgeCount() != 3 {
		t.Fatal("a warm read left a second store behind")
	}

	short, ss := tailRig(t, func() []sessionfeed.Entry { return longFeed(ChatTailEntries) })
	short.watch(7, "", "")
	ss.RunDue(ctx)
	ss.RunDue(ctx)
	if _, _, got := entryIDs(t, stored(t, ss, "7")); got != ChatTailEntries || short.nudgeCount() != 1 {
		t.Fatalf("a %d-entry feed: %d entries, %d nudges; want one store", ChatTailEntries, got, short.nudgeCount())
	}
}

// One read feeds both stores: the full payload is exactly the read's
// encoding, and a newer read that lands first wins over the held one.
func TestSessionChatTailThenFullParsesOnce(t *testing.T) {
	ctx := context.Background()
	feed := longFeed(120)
	r, s := tailRig(t, func() []sessionfeed.Entry { return feed })
	r.watch(7, "", "")
	s.RunDue(ctx)
	r.clock.advance(StandardChatTiming.Wake)
	s.RunDue(ctx)
	want, err := encodeChat(feed, 7, "", false)
	if err != nil {
		t.Fatal(err)
	}
	items, _ := s.Items(ctx)
	if r.callCount() != 1 || len(items) != 1 || !bytes.Equal(items[0].Payload, want) {
		t.Fatalf("%d reads; the full payload is not the one read's encoding", r.callCount())
	}
	s.mu.Lock()
	run := s.runs[chatKey{session: 7}]
	held, tail := run.full, run.tail
	s.mu.Unlock()
	if held != nil || tail {
		t.Fatal("the run kept the parse after the full store")
	}

	// A newer read stored over the tail before the held payload: it stays.
	r2 := newChatRig(t)
	r2.live[7] = time.Now()
	reads := 0
	s2 := r2.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		reads++
		return longFeed(100 + reads), nil
	}, ChatTiming{})
	r2.watch(7, "", "")
	gen, due := s2.takeDue()
	s2.run(ctx, due[0], gen) // the tail of 101
	r2.clock.advance(StandardChatTiming.Wake)
	_, held2 := s2.takeDue()
	s2.run(ctx, dueRun{key: held2[0].key, watchAt: held2[0].watchAt}, gen) // a newer read of 102
	s2.run(ctx, held2[0], gen)
	if _, last, _ := entryIDs(t, stored(t, s2, "7")); last != "e101" {
		t.Fatalf("the held full payload overwrote a newer read: last %s", last)
	}

	// Behind the default Fetch the transcript is parsed once across the tail
	// pass and the full pass: a later read still has the first line as it was
	// before it was rewritten in place.
	c := newCacheChat(t)
	c.s = c.newSource(nil)
	for range ChatTailEntries {
		c.add(t, c.id, "filler")
	}
	c.watch(c.id, "", "")
	c.s.RunDue(ctx)
	id := itoa(int(c.id))
	if _, ok := stored(t, c.s, id)["partial"]; !ok {
		t.Fatal("the first pass stored no tail")
	}
	c.rewrite(t, c.id, "hello", "HELLO")
	c.add(t, c.id, "last")
	c.clock.advance(StandardChatTiming.Wake)
	c.s.RunDue(ctx)
	if _, ok := stored(t, c.s, id)["partial"]; ok {
		t.Fatal("the second pass stored no full payload")
	}
	if got := c.fetched(t, c.id); got[0] != "hello" || got[len(got)-1] != "last" {
		t.Fatalf("the next read: first %q, last %q; want the parsed line kept and the new one", got[0], got[len(got)-1])
	}
}

// The tail is out and the full payload not yet stored when everything goes
// (unlinked phone, hub stop, watch expiry): both are gone.
func TestSessionChatStopBetweenTailAndFullDropsBoth(t *testing.T) {
	ctx := context.Background()
	for name, stop := range map[string]func(*chatRig, *SessionChatSource){
		"unlinked": func(r *chatRig, s *SessionChatSource) { r.active = false; chatItems(t, s); r.active = true },
		"hub stop": func(_ *chatRig, s *SessionChatSource) { s.dropAll() },
		"expiry":   func(r *chatRig, _ *SessionChatSource) { r.clock.advance(handlers.ChatWatchLength + time.Second) },
	} {
		r, s := tailRig(t, func() []sessionfeed.Entry { return longFeed(100) })
		r.watch(7, "", "")
		s.RunDue(ctx)
		if n := len(chatItems(t, s)); n != 1 {
			t.Fatalf("%s: no tail", name)
		}
		stop(r, s)
		s.RunDue(ctx)
		if got := chatItems(t, s); len(got) != 0 || len(s.runs) != 0 || r.nudgeCount() != 1 {
			t.Fatalf("%s: records %v, %d runs, %d nudges after the stop", name, got, len(s.runs), r.nudgeCount())
		}
	}
}

// A read for watch A that returns after watch B replaced A in the registry,
// but before any pass synced B's run, stores nothing.
func TestSessionChatReadForAReplacedWatchStoresNothing(t *testing.T) {
	r := newChatRig(t)
	s := r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		r.clock.advance(handlers.ChatWatchLength + time.Second)
		r.watch(7, "", "") // B, straight into the registry: no sync
		return []sessionfeed.Entry{feedEntry(1, "from A")}, nil
	}, ChatTiming{})
	r.watch(7, "", "")
	s.RunDue(context.Background())
	if p := stored(t, s, "7"); p != nil {
		t.Fatalf("A's read was stored after B replaced A: %v", p)
	}
}

// The open line describes the tail the phone got first, with the full
// payload's size; when the publisher's first save carried the full payload,
// the line describes that one.
func TestSessionChatOpenLineDescribesTheFirstSavedPayload(t *testing.T) {
	ctx := context.Background()
	lines := openLog(t)
	r, s := tailRig(t, func() []sessionfeed.Entry { return longFeed(100) })
	r.watch(7, "", "")
	s.RunDue(ctx)
	tail, _ := s.Items(ctx)
	r.clock.advance(StandardChatTiming.Wake)
	s.RunDue(ctx) // the full payload lands a Wake later, before the tail's save
	r.clock.advance(10 * time.Millisecond)
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	full, _ := s.Items(ctx)
	want := "payload_bytes=" + itoa(len(tail[0].Payload)) + " saved=ok stored_to_saved_ms=2010 first=tail full_bytes=" + itoa(len(full[0].Payload))
	if got := lines(); len(got) != 1 || !strings.HasSuffix(got[0], want) {
		t.Fatalf("lines %v, want the tail's numbers: ...%s", got, want)
	}

	r2, s2 := tailRig(t, func() []sessionfeed.Entry { return longFeed(100) })
	r2.watch(8, "", "")
	s2.RunDue(ctx)
	r2.clock.advance(StandardChatTiming.Wake)
	s2.RunDue(ctx) // the full payload is stored before any publisher cycle
	full2, _ := s2.Items(ctx)
	r2.clock.advance(10 * time.Millisecond)
	s2.Saved(hubslices.KindSessionChat, "8", r2.clock.Now(), false)
	n := itoa(len(full2[0].Payload))
	want = "payload_bytes=" + n + " saved=ok stored_to_saved_ms=10 first=full full_bytes=" + n
	if got := lines(); len(got) != 2 || !strings.HasSuffix(got[1], want) {
		t.Fatalf("lines %v, want the full payload's numbers: ...%s", got, want)
	}
}

// The phone's last open rides on the line of the watch its request opened;
// sent with a repeat inside a live watch, it gets a line of its own.
func TestSessionChatOpenLineCarriesTheLastOpen(t *testing.T) {
	var mu sync.Mutex
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&lockedWriter{mu: &mu, w: &buf})
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	lines := func(prefix string) []string {
		mu.Lock()
		defer mu.Unlock()
		var out []string
		for _, l := range strings.Split(buf.String(), "\n") {
			if strings.HasPrefix(l, prefix) {
				out = append(out, l)
			}
		}
		return out
	}
	r := newChatRig(t)
	s := r.source(nil, ChatTiming{})
	ms := func(v int64) *int64 { return &v }
	request := func(lo *handlers.ChatOpenTiming) {
		now := r.clock.Now()
		s.RequestWatches().Watch(handlers.ChatWatch{
			SessionID: 7, Expires: now.Add(handlers.ChatWatchLength), RequestedAt: now, ReceivedAt: now, LastOpen: lo,
		})
	}
	request(&handlers.ChatOpenTiming{TapToRecordMS: ms(640), DecodeMS: ms(14), FirstFrameMS: ms(930), Source: "kept"})
	s.RunDue(context.Background())
	offer(t, s)
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	got := lines("hub slices: session chat open:")
	if len(got) != 1 || !strings.HasSuffix(got[0],
		" saved=ok stored_to_saved_ms=0 last_open_tap_to_record_ms=640 last_open_decode_ms=14 last_open_first_frame_ms=930 last_open_source=kept") {
		t.Fatalf("lines %v", got)
	}

	r.clock.advance(time.Minute)
	request(&handlers.ChatOpenTiming{AbandonedMS: ms(2100), Source: "replica"})
	request(nil)
	want := "hub slices: session chat last open: last_open_abandoned_ms=2100 last_open_source=replica"
	if got := lines("hub slices: session chat last open:"); len(got) != 1 || got[0] != want {
		t.Fatalf("repeat's last open %v, want [%s]", got, want)
	}
	if got := lines("hub slices: session chat open:"); len(got) != 1 {
		t.Fatalf("a repeat logged an open line: %v", got)
	}
}

// The tail is stored and nudged before the full payload is encoded; a full
// payload that fails to encode leaves the tail.
func TestSessionChatTailIsStoredBeforeTheFullEncode(t *testing.T) {
	ctx := context.Background()
	for _, failFull := range []bool{false, true} {
		lines := openLog(t)
		r, s := tailRig(t, func() []sessionfeed.Entry { return longFeed(100) })
		var atFull []int // entries stored and nudges when the full encode began
		s.encode = func(feed []sessionfeed.Entry, id int64, agent string, live bool, act *chatActivity, limit int) ([]byte, error) {
			if limit == MaxChatEntries {
				_, _, n := entryIDs(t, stored(t, s, "7"))
				atFull = append(atFull, n, r.nudgeCount())
				if failFull {
					return nil, errors.New("encode")
				}
			}
			return encodeChatPayload(feed, id, agent, live, act, limit)
		}
		r.watch(7, "", "")
		s.RunDue(ctx)
		if len(atFull) != 2 || atFull[0] != ChatTailEntries || atFull[1] != 1 {
			t.Fatalf("failFull=%v: at the full encode %v, want the tail stored and nudged", failFull, atFull)
		}
		r.clock.advance(StandardChatTiming.Wake)
		s.RunDue(ctx)
		_, _, n := entryIDs(t, stored(t, s, "7"))
		if want := map[bool]int{false: 100, true: ChatTailEntries}[failFull]; n != want || r.callCount() != 1 {
			t.Fatalf("failFull=%v: %d entries after %d reads, want %d", failFull, n, r.callCount(), want)
		}
		if failFull {
			offer(t, s)
			s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
			if got := lines(); len(got) != 1 || !strings.HasSuffix(got[0], " first=tail full_bytes=0") {
				t.Fatalf("lines %v", got)
			}
		}
	}
}

// A pass cut before it stored the held full payload leaves it for the
// next pass, even for a finished session that is read no more.
func TestSessionChatCutPassKeepsTheHeldFullPayload(t *testing.T) {
	r, s := tailRig(t, func() []sessionfeed.Entry { return longFeed(100) })
	r.watch(7, "", "")
	s.RunDue(context.Background())
	cut, cancel := context.WithCancel(context.Background())
	cancel()
	s.RunDue(cut)
	if _, _, n := entryIDs(t, stored(t, s, "7")); n != ChatTailEntries {
		t.Fatalf("the cut pass stored %d entries", n)
	}
	r.clock.advance(StandardChatTiming.Wake)
	s.RunDue(context.Background())
	if _, _, n := entryIDs(t, stored(t, s, "7")); n != 100 || r.callCount() != 1 {
		t.Fatalf("after the cut pass: %d entries, %d reads; want the held full payload, no read", n, r.callCount())
	}
}

// The line describes the payload the publisher took, even when a newer
// live read replaced the full payload before the publisher ran.
func TestSessionChatOpenLineTakesTheOfferedPayload(t *testing.T) {
	ctx := context.Background()
	lines := openLog(t)
	n := 100
	r, s := tailRig(t, func() []sessionfeed.Entry { return longFeed(n) })
	r.live[7] = time.Now()
	r.watch(7, "", "")
	s.RunDue(ctx)
	full, _ := encodeChat(longFeed(100), 7, "", true)
	r.clock.advance(StandardChatTiming.Wake)
	s.RunDue(ctx) // the held full payload
	n = 150
	r.clock.advance(3 * time.Second)
	s.RunDue(ctx) // a newer read before any publisher cycle
	items, _ := s.Items(ctx)
	r.clock.advance(10 * time.Millisecond)
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	want := "payload_bytes=" + itoa(len(items[0].Payload)) + " saved=ok stored_to_saved_ms=10 first=full full_bytes=" + itoa(len(full))
	if got := lines(); len(got) != 1 || !strings.HasSuffix(got[0], want) {
		t.Fatalf("lines %v, want ...%s", got, want)
	}
}

// The publisher saves the tail while the full payload is still encoding:
// the encode's end wakes the loop itself, and the line waits for the full
// payload's real size.
func TestSessionChatTailSavedDuringTheFullEncode(t *testing.T) {
	ctx := context.Background()
	lines := openLog(t)
	r, s := tailRig(t, func() []sessionfeed.Entry { return longFeed(100) })
	var tailBytes int
	duringEncode := -1
	s.encode = func(feed []sessionfeed.Entry, id int64, agent string, live bool, act *chatActivity, limit int) ([]byte, error) {
		if limit == MaxChatEntries && duringEncode < 0 {
			items, _ := s.Items(ctx) // a publisher cycle takes the tail
			tailBytes = len(items[0].Payload)
			r.clock.advance(20 * time.Millisecond)
			s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
			duringEncode = len(lines())
		}
		return encodeChatPayload(feed, id, agent, live, act, limit)
	}
	r.watch(7, "", "")
	s.RunDue(ctx)
	if duringEncode != 0 {
		t.Fatalf("%d lines while the full payload was encoding, want none yet", duringEncode)
	}
	select {
	case <-s.wake:
	default:
		t.Fatal("the attached full payload did not wake the loop")
	}
	full, _ := encodeChat(longFeed(100), 7, "", false)
	want := "payload_bytes=" + itoa(tailBytes) + " saved=ok stored_to_saved_ms=20 first=tail full_bytes=" + itoa(len(full))
	if got := lines(); len(got) != 1 || !strings.HasSuffix(got[0], want) {
		t.Fatalf("lines %v, want ...%s", got, want)
	}
	s.RunDue(ctx) // the woken pass, no tick needed
	if _, _, n := entryIDs(t, stored(t, s, "7")); n != 100 || r.callCount() != 1 {
		t.Fatalf("%d entries after %d reads, want the full payload, one read", n, r.callCount())
	}
}

// An unchanged re-read does not move the time the payload became ready.
func TestSessionChatUnchangedReReadKeepsTheStoreTime(t *testing.T) {
	ctx := context.Background()
	lines := openLog(t)
	r := newChatRig(t)
	r.live[7] = time.Now()
	s := r.source(nil, ChatTiming{})
	r.watch(7, "", "")
	s.RunDue(ctx) // ready at 0 s
	r.clock.advance(3 * time.Second)
	s.RunDue(ctx) // the same bytes again
	if r.callCount() != 2 {
		t.Fatalf("%d reads", r.callCount())
	}
	offer(t, s)
	r.clock.advance(time.Second)
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	if got := lines(); len(got) != 1 || !strings.HasSuffix(got[0], " saved=ok stored_to_saved_ms=4000") {
		t.Fatalf("lines %v", got)
	}
}

// The full payload encoded before the publisher took the tail waits: the
// next Items still hands out the tail, and the tail's save wakes the loop
// for the full payload.
func TestSessionChatFullWaitsForTheTailsSave(t *testing.T) {
	ctx := context.Background()
	r, s := tailRig(t, func() []sessionfeed.Entry { return longFeed(100) })
	r.watch(7, "", "")
	s.RunDue(ctx) // the tail, and the full payload held
	select {
	case <-s.wake:
		t.Fatal("the held full payload woke the loop before the tail was saved")
	default:
	}
	if _, _, n := entryIDs(t, chatItems(t, s)["7"]); n != ChatTailEntries {
		t.Fatalf("the publisher's first cycle took %d entries, want the tail", n)
	}
	s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
	select {
	case <-s.wake:
	default:
		t.Fatal("the tail's save did not wake the loop")
	}
	s.RunDue(ctx)
	if _, _, n := entryIDs(t, chatItems(t, s)["7"]); n != 100 {
		t.Fatalf("after the tail's save: %d entries, want the full payload", n)
	}
}

// tailSaveDuringEncode is a tail rig whose full encode runs during, in
// order, a publisher cycle that takes and saves the tail, then during(s).
func tailSaveDuringEncode(t *testing.T, during func(*chatRig, *SessionChatSource)) (*chatRig, *SessionChatSource, *int) {
	ctx := context.Background()
	r, s := tailRig(t, func() []sessionfeed.Entry { return longFeed(100) })
	var tailBytes int
	inEncode := false
	s.encode = func(feed []sessionfeed.Entry, id int64, agent string, live bool, act *chatActivity, limit int) ([]byte, error) {
		if limit == MaxChatEntries && !inEncode {
			inEncode = true
			items, _ := s.Items(ctx)
			tailBytes = len(items[0].Payload)
			r.clock.advance(20 * time.Millisecond)
			s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
			during(r, s)
		}
		return encodeChatPayload(feed, id, agent, live, act, limit)
	}
	return r, s, &tailBytes
}

// An unlink or hub stop while the full payload encodes, after the tail's
// save, still logs the open line with that save.
func TestSessionChatDropDuringTheFullEncodeLogsTheLine(t *testing.T) {
	lines := openLog(t)
	r, s, tailBytes := tailSaveDuringEncode(t, func(_ *chatRig, s *SessionChatSource) { s.dropAll() })
	r.watch(7, "", "")
	s.RunDue(context.Background())
	want := "payload_bytes=" + itoa(*tailBytes) + " saved=ok stored_to_saved_ms=20 first=tail full_bytes=0"
	if got := lines(); len(got) != 1 || !strings.HasSuffix(got[0], want) {
		t.Fatalf("lines %v, want ...%s", got, want)
	}
	if len(chatItems(t, s)) != 0 {
		t.Fatal("the drop kept a payload")
	}
}

// After the tail's save is kept for the line, a later publisher cycle
// offering a newer payload does not change what the line describes.
func TestSessionChatKeptSaveKeepsItsOffer(t *testing.T) {
	lines := openLog(t)
	ctx := context.Background()
	r, s, tailBytes := tailSaveDuringEncode(t, func(r *chatRig, s *SessionChatSource) {
		r.clock.advance(time.Second)
		s.mu.Lock()
		run := s.runs[chatKey{session: 7}]
		d, gen := dueRun{key: chatKey{session: 7}, watchAt: run.watchAt}, s.generation
		s.mu.Unlock()
		s.run(ctx, d, gen) // a newer read replaces the tail
		offer(t, s)        // and a later cycle offers it
	})
	r.watch(7, "", "")
	s.RunDue(ctx)
	want := "payload_bytes=" + itoa(*tailBytes) + " saved=ok stored_to_saved_ms=20 first=tail full_bytes="
	if got := lines(); len(got) != 1 || !strings.Contains(got[0], want) {
		t.Fatalf("lines %v, want ...%s", got, want)
	}
}

// A held full payload is due only once the tail is saved or a Wake after
// the tail's store: a tick or another chat's wake inside that window leaves
// the tail for the publisher to take first.
func TestSessionChatHeldFullWaitsForTheSaveOrAWake(t *testing.T) {
	ctx := context.Background()
	r, s := tailRig(t, func() []sessionfeed.Entry { return longFeed(100) })
	r.watch(7, "", "")
	r.watch(8, "", "")
	s.RunDue(ctx) // both tails
	for _, step := range []time.Duration{0, StandardChatTiming.Wake / 2, StandardChatTiming.Wake/2 - time.Millisecond} {
		r.clock.advance(step)
		s.RunDue(ctx) // a tick, or another chat's wake
		for _, id := range []string{"7", "8"} {
			if _, _, n := entryIDs(t, stored(t, s, id)); n != ChatTailEntries {
				t.Fatalf("+%v: chat %s has %d entries before its tail's save or a Wake", step, id, n)
			}
		}
	}
	offer(t, s)
	s.Saved(hubslices.KindSessionChat, "8", r.clock.Now(), false)
	s.RunDue(ctx) // 8's tail is saved: its full payload goes at once
	if _, _, n := entryIDs(t, stored(t, s, "8")); n != 100 {
		t.Fatalf("after the tail's save: %d entries", n)
	}
	if _, _, n := entryIDs(t, stored(t, s, "7")); n != ChatTailEntries {
		t.Fatalf("another chat's save promoted 7: %d entries", n)
	}
	r.clock.advance(time.Millisecond) // a Wake since 7's tail was stored
	s.RunDue(ctx)
	if _, _, n := entryIDs(t, stored(t, s, "7")); n != 100 || r.callCount() != 2 {
		t.Fatalf("a Wake after the tail: %d entries, %d reads", n, r.callCount())
	}
}

// The tail's save lands before holdFull attaches the full payload: Saved
// has nothing to wake for, so holdFull wakes the loop itself, and the
// woken pass stores the full payload at once.
func TestSessionChatEarlyTailSaveHoldFullWakes(t *testing.T) {
	ctx := context.Background()
	r, s := tailRig(t, func() []sessionfeed.Entry { return longFeed(100) })
	wokeOnSave := true
	s.encode = func(feed []sessionfeed.Entry, id int64, agent string, live bool, act *chatActivity, limit int) ([]byte, error) {
		if limit == MaxChatEntries {
			offer(t, s)
			s.Saved(hubslices.KindSessionChat, "7", r.clock.Now(), false)
			select {
			case <-s.wake:
			default:
				wokeOnSave = false
			}
		}
		return encodeChatPayload(feed, id, agent, live, act, limit)
	}
	r.watch(7, "", "")
	s.RunDue(ctx)
	if wokeOnSave {
		t.Fatal("the save woke the loop before a full payload was held")
	}
	select {
	case <-s.wake:
	default:
		t.Fatal("holdFull did not wake the loop for the saved tail's full payload")
	}
	s.RunDue(ctx)
	if _, _, n := entryIDs(t, stored(t, s, "7")); n != 100 || r.callCount() != 1 {
		t.Fatalf("the woken pass: %d entries, %d reads", n, r.callCount())
	}
}

// dropAll takes the source's lock before the registry's (lock order s.mu,
// then the registry): no pass can sync between the two drops.
func TestSessionChatDropAllHoldsTheSourceLockOverTheRegistryDrop(t *testing.T) {
	r := newChatRig(t)
	var s *SessionChatSource
	heldDuringDrop := false
	w := dropProbe{ChatWatches: r.watches, onDrop: func() {
		if s.mu.TryLock() {
			s.mu.Unlock()
			return
		}
		heldDuringDrop = true
	}}
	s = SessionChat(w, nil, SessionChatOptions{Now: r.clock.Now})
	r.watch(7, "", "")
	s.dropAll()
	if !heldDuringDrop {
		t.Fatal("the registry was dropped outside the source's lock")
	}
	if len(r.watches.Active(r.clock.Now())) != 0 {
		t.Fatal("the registry kept its watches")
	}
}

type dropProbe struct {
	handlers.ChatWatches
	onDrop func()
}

func (p dropProbe) DropAll() {
	p.onDrop()
	p.ChatWatches.DropAll()
}
