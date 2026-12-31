package sources

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/actions/handlers"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/sessionfeed"
)

// The order of one serial pass: feeds with no payload first, and a feed
// requested while the pass runs right after the read in flight.

// orderChat is the live sessions 7 and 8, watched, read once and due again.
type orderChat struct {
	*chatRig
	s *SessionChatSource
	// onRead runs inside every read made after newOrderChat returned.
	onRead func(id int64)
}

// newOrderChat is called inside the test's synctest bubble. feed is every
// session's feed.
func newOrderChat(t *testing.T, feed []sessionfeed.Entry) *orderChat {
	t.Helper()
	o := &orderChat{chatRig: newChatRig(t)}
	o.live[7], o.live[8] = o.clock.Now(), o.clock.Now()
	o.s = o.source(func(_ context.Context, id int64, _ string) ([]sessionfeed.Entry, error) {
		if o.onRead != nil {
			o.onRead(id)
		}
		return feed, nil
	}, kickTiming)
	o.watch(7, "", "")
	o.watch(8, "", "")
	o.s.RunDue(context.Background())
	o.clock.advance(kickTiming.Every)
	o.calls = nil
	return o
}

// request is the phone's session_chat_request, as the handler applies it.
func (o *orderChat) request(session int64) {
	now := o.clock.Now()
	o.s.RequestWatches().Watch(handlers.ChatWatch{SessionID: session, Expires: now.Add(handlers.ChatWatchLength), ReceivedAt: now})
}

func (o *orderChat) wantReads(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(o.calls, want) {
		t.Fatalf("reads %v, want %v", o.calls, want)
	}
}

func shortFeed() []sessionfeed.Entry { return []sessionfeed.Entry{feedEntry(1, "hi")} }

func TestSessionChatANewFeedIsReadFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrderChat(t, shortFeed())
		o.request(9)
		if got := o.s.RunDue(context.Background()); !slices.Equal(got, []string{"9", "7", "8"}) {
			t.Fatalf("attempted %v, want the new feed first", got)
		}
		o.wantReads(t, "9/", "7/", "8/")
	})
}

func TestSessionChatAFeedRequestedMidPassIsReadNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrderChat(t, shortFeed())
		o.onRead = func(id int64) {
			if id == 7 {
				o.request(9)
			}
		}
		if got := o.s.RunDue(context.Background()); !slices.Equal(got, []string{"7", "9", "8"}) {
			t.Fatalf("attempted %v, want the late joiner after the read in flight", got)
		}
		o.wantReads(t, "7/", "9/", "8/")
		if stored(t, o.s, "9") == nil {
			t.Fatal("the late joiner's payload was not stored")
		}
	})
}

// A request during the pass's last read joins the pass too.
func TestSessionChatAFeedRequestedInTheLastReadIsReadNext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrderChat(t, shortFeed())
		o.onRead = func(id int64) {
			if id == 8 {
				o.request(9)
			}
		}
		o.s.RunDue(context.Background())
		o.wantReads(t, "7/", "8/", "9/")
	})
}

func TestSessionChatALateJoinerStopsWithTheDrop(t *testing.T) {
	for name, cut := range map[string]func(o *orderChat){
		"requested, then dropped": func(o *orderChat) { o.request(9); o.s.dropAll() },
		// A phone linked again at once: its watch is open, but it belongs to
		// the next pass.
		"dropped, then requested": func(o *orderChat) { o.s.dropAll(); o.request(9) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := newOrderChat(t, shortFeed())
				o.onRead = func(int64) { cut(o) }
				o.s.RunDue(context.Background())
				o.wantReads(t, "7/")
				if n := len(chatItems(t, o.s)); n != 0 {
					t.Fatalf("%d payloads after the drop", n)
				}
			})
		})
	}
}

func TestSessionChatALateJoinerStopsWithTheContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrderChat(t, shortFeed())
		before := o.nudgeCount()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		o.onRead = func(int64) {
			o.request(9)
			cancel()
		}
		if got := o.s.RunDue(ctx); !slices.Equal(got, []string{"7"}) {
			t.Fatalf("attempted %v after the stop, want the read in flight only", got)
		}
		synctest.Wait() // a cut read's goroutine outlives the pass
		o.wantReads(t, "7/")
		if stored(t, o.s, "9") != nil || o.nudgeCount() != before {
			t.Fatal("the cut pass stored a payload")
		}
	})
}

// Every read of the pass asks for session 9 again: it is read once, the rest
// of the queue gets its turn, and the tail is followed by the full payload of
// the same read on the next pass.
func TestSessionChatALateJoinerIsReadOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		o := newOrderChat(t, longFeed(100))
		// The setup's opens stored tails: release them, then make 7 and 8 due.
		o.s.RunDue(ctx)
		o.wantReads(t)
		o.onRead = func(int64) { o.request(9) }
		o.s.RunDue(ctx)
		o.wantReads(t, "7/", "9/", "8/")
		if _, _, n := entryIDs(t, stored(t, o.s, "9")); n != ChatTailEntries {
			t.Fatalf("the late joiner stored %d entries, want its tail", n)
		}

		o.s.RunDue(ctx) // the wake its request left: the tail stays
		if _, _, n := entryIDs(t, stored(t, o.s, "9")); n != ChatTailEntries {
			t.Fatalf("a pass before the tail's save stored %d entries", n)
		}
		chatItems(t, o.s) // the publisher takes the tail and saves it
		o.s.Saved(hubslices.KindSessionChat, "9", o.clock.Now(), false)
		o.s.RunDue(ctx)
		if _, _, n := entryIDs(t, stored(t, o.s, "9")); n != 100 {
			t.Fatalf("after the tail's save %d entries, want the full payload", n)
		}
		o.wantReads(t, "7/", "9/", "8/")
	})
}

// A watch that ended while its feed waited its turn and was opened again is a
// new request: its feed is read next and once, for the new watch.
func TestSessionChatAReplacedWatchIsReadNextAndOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		o := newOrderChat(t, shortFeed())
		now := o.clock.Now()
		o.live[9] = now
		o.watches.Watch(handlers.ChatWatch{SessionID: 9, Expires: now.Add(10 * time.Second), ReceivedAt: now})
		o.s.RunDue(ctx)
		o.clock.advance(kickTiming.Every)
		o.calls = nil
		o.onRead = func(id int64) {
			if id == 7 {
				o.clock.advance(10 * time.Second) // 9's watch ends
				o.request(9)
			}
		}
		o.s.RunDue(ctx)
		o.wantReads(t, "7/", "9/", "8/")
		if stored(t, o.s, "9") == nil {
			t.Fatal("the read was not stored for the new watch")
		}
	})
}
