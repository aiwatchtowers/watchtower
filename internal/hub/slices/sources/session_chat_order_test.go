package sources

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/actions/handlers"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/sessionfeed"
)

// The order of one serial pass: held full payloads (no read), new requests,
// first reads that failed before, the rest; and a feed requested while the
// pass runs right after the read in flight.

// orderChat is the live sessions 7 and 8, watched, read once and due again.
type orderChat struct {
	*chatRig
	s *SessionChatSource
	// onRead runs inside every read made after newOrderChat returned.
	onRead func(id int64)
	// failing is the session whose reads fail (0: none).
	failing int64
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
		if id == o.failing {
			return nil, errors.New("unreadable")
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

// saveTail is the publisher taking what is stored and saving session's tail.
func (o *orderChat) saveTail(t *testing.T, session int64) {
	t.Helper()
	chatItems(t, o.s)
	o.s.Saved(hubslices.KindSessionChat, itoa(int(session)), o.clock.Now(), false)
}

// wantFull fails unless session's stored payload is a full 100-entry feed.
func (o *orderChat) wantFull(t *testing.T, when string, session int64) {
	t.Helper()
	if _, _, n := entryIDs(t, stored(t, o.s, itoa(int(session)))); n != 100 {
		t.Errorf("%s: session %d has %d entries stored, want the full 100", when, session, n)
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
		// The joiner counts as taken: past the floor and before Every no pass
		// reads it again.
		o.onRead = nil
		o.clock.advance(kickTiming.MinGap)
		o.s.RunDue(context.Background())
		o.wantReads(t, "7/", "9/", "8/")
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
		nextPass := []string{"7/"}
		if name == "dropped, then requested" {
			nextPass = append(nextPass, "9/")
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := newOrderChat(t, shortFeed())
				o.onRead = func(int64) { cut(o) }
				o.s.RunDue(context.Background())
				o.wantReads(t, "7/")
				if n := len(chatItems(t, o.s)); n != 0 {
					t.Fatalf("%d payloads after the drop", n)
				}
				// The cut pass left no mark on a watch opened after the drop:
				// the next pass reads it at once.
				o.onRead = nil
				o.s.RunDue(context.Background())
				o.wantReads(t, nextPass...)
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
		o.saveTail(t, 9)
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

// A watch replaced after its feed had its turn waits for the next pass, so
// requests cannot keep a pass from its queue.
func TestSessionChatAReplacedWatchThatHadItsTurnWaitsForTheNextPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		o := newOrderChat(t, shortFeed())
		now := o.clock.Now()
		o.live[9] = now
		o.watches.Watch(handlers.ChatWatch{SessionID: 9, Expires: now.Add(10 * time.Second), ReceivedAt: now})
		o.onRead = func(id int64) {
			if id == 7 {
				o.clock.advance(10 * time.Second) // 9's watch ends
				o.request(9)
			}
		}
		o.s.RunDue(ctx)
		o.wantReads(t, "9/", "7/", "8/")
		o.onRead = nil
		o.calls = nil
		// The next pass takes it as new, ahead of 7; 8 was read after the clock
		// moved, so it is not due yet (the MinGap floor).
		o.s.RunDue(ctx)
		o.wantReads(t, "9/", "7/")
	})
}

// Inside a group the order is session then agent, for the new feeds of a pass
// and for the joiners of one batch; a later batch goes ahead of what is left
// of an earlier one.
func TestSessionChatFeedsOfOneGroupGoBySessionThenAgent(t *testing.T) {
	t.Run("new feeds", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			o := newOrderChat(t, shortFeed())
			o.watch(12, "", "")
			o.watch(11, "b", "tool-b")
			o.watch(10, "", "")
			o.watch(11, "a", "tool-a")
			o.watch(9, "", "")
			o.s.RunDue(context.Background())
			o.wantReads(t, "9/", "10/", "11/tool-a", "11/tool-b", "12/", "7/", "8/")
		})
	})
	t.Run("joiners", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			o := newOrderChat(t, shortFeed())
			o.onRead = func(id int64) {
				switch id {
				case 7:
					o.watch(12, "", "")
					o.watch(11, "b", "tool-b")
					o.watch(10, "", "")
					o.watch(11, "a", "tool-a")
				case 10:
					o.watch(20, "", "")
				}
			}
			o.s.RunDue(context.Background())
			o.wantReads(t, "7/", "10/", "20/", "11/tool-a", "11/tool-b", "12/", "8/")
		})
	})
}

// Storing a held full payload costs no read, so it does not wait behind one.
func TestSessionChatAHeldFullPayloadGoesBeforeAColdRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newOrderChat(t, longFeed(100)) // 7 and 8 hold theirs, both due
		o.request(5)
		o.onRead = func(int64) {
			o.wantFull(t, "at the cold read", 7)
			o.wantFull(t, "at the cold read", 8)
		}
		o.s.RunDue(context.Background())
		o.wantReads(t, "5/")
	})
}

// The failed first read is of the highest session id, so only its group puts
// it between the new request and the feeds that have a payload.
func TestSessionChatANewFeedGoesBeforeAFailedFirstRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		o := newOrderChat(t, shortFeed())
		o.failing = 9
		o.request(9)
		o.s.RunDue(ctx)
		o.wantReads(t, "9/", "7/", "8/")
		o.clock.advance(kickTiming.Every)
		o.calls = nil
		o.request(5)
		o.s.RunDue(ctx)
		o.wantReads(t, "5/", "9/", "7/", "8/")
	})
}

// The publisher saved a tail while the pass read: the full payload is stored
// before the next read, a new request's too.
func TestSessionChatAFullPayloadReleasedMidPassGoesBeforeTheJoiner(t *testing.T) {
	for name, savedInItsOwnRead := range map[string]bool{"saved in its own read": true, "saved in the next read": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				o := newOrderChat(t, longFeed(100))
				o.s.RunDue(ctx) // the setup's full payloads
				o.wantReads(t)
				o.request(5)
				saveAndRequest := func() {
					o.saveTail(t, 5)
					o.request(9)
				}
				if savedInItsOwnRead {
					encode := o.s.encode
					o.s.encode = func(feed []sessionfeed.Entry, id int64, agent string, live bool, act *chatActivity, limit int) ([]byte, error) {
						if id == 5 && limit == MaxChatEntries {
							saveAndRequest()
						}
						return encode(feed, id, agent, live, act, limit)
					}
				}
				o.onRead = func(id int64) {
					if id == 7 && !savedInItsOwnRead {
						saveAndRequest()
					}
					if id == 9 {
						o.wantFull(t, "at the joiner's read", 5)
					}
				}
				o.s.RunDue(ctx)
				want := []string{"5/", "7/", "9/", "8/"}
				if savedInItsOwnRead {
					want = []string{"5/", "9/", "7/", "8/"}
				}
				o.wantReads(t, want...)
			})
		})
	}
}

// A queued feed whose watch ended during the read in flight is not read.
func TestSessionChatAnEndedWatchLosesItsQueuedTurn(t *testing.T) {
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
				o.clock.advance(10 * time.Second)
			}
		}
		if got := o.s.RunDue(ctx); !slices.Equal(got, []string{"7", "8"}) {
			t.Fatalf("attempted %v, want no read of the ended watch", got)
		}
		o.wantReads(t, "7/", "8/")
	})
}
