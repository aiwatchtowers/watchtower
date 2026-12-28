package slices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/wire"
	"watchtower/internal/logcanary"
)

// The heartbeat's stamp waits neither for the other kinds nor for a slow main
// database (spec 2026-12-28 switch under a starved hub, G2).

// decodeHeartbeat decodes a heartbeat payload.
func decodeHeartbeat(t *testing.T, payload []byte) wire.Heartbeat {
	t.Helper()
	var hb wire.Heartbeat
	if err := json.Unmarshal(payload, &hb); err != nil {
		t.Fatal(err)
	}
	return hb
}

// liveHeartbeat is the heartbeat in the zone; ok is false when there is none.
func (r *rig) liveHeartbeat() (hb wire.Heartbeat, ok bool) {
	r.t.Helper()
	env, ok := r.live()["heartbeat"]
	if !ok {
		return wire.Heartbeat{}, false
	}
	return decodeHeartbeat(r.t, r.opened(env, "heartbeat").Payload), true
}

// An accounts read that hangs, or fails, does not hold a due stamp: it goes
// out with the accounts last read (none on a hub just started) after at most
// heartbeatAccountsTimeout. The next good read is carried at once.
func TestHeartbeatStampsWhenTheAccountsReadHangs(t *testing.T) {
	hang := func(ctx context.Context) ([]wire.HeartbeatAccount, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	fail := func(context.Context) ([]wire.HeartbeatAccount, error) { return nil, errors.New("db gone") }
	acme := []wire.HeartbeatAccount{{Kind: "slack", Label: "acme", Status: "ok"}}
	for _, tc := range []struct {
		name      string
		restarted bool // the first read is the bad one
		read      func(context.Context) ([]wire.HeartbeatAccount, error)
		took      time.Duration
		logged    string
	}{
		{"hangs", false, hang, 5 * time.Second, "(deadline)"},
		{"hangs after a restart", true, hang, 5 * time.Second, "(deadline)"},
		{"fails", false, fail, 0, "accounts read failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				logs := logcanary.Capture(t)
				good := func(context.Context) ([]wire.HeartbeatAccount, error) { return slices.Clone(acme), nil }
				read := good
				src := HeartbeatSource(heartbeatFacts(time.Now, func(ctx context.Context) ([]wire.HeartbeatAccount, error) { return read(ctx) }))
				want := []wire.HeartbeatAccount{}
				if !tc.restarted {
					onlyItem(t, src)
					want = acme
					time.Sleep(HeartbeatInterval) // the bubble's clock: the restamp is due
				}

				read = tc.read
				// Without a bound of its own the read ends with the cycle's
				// context, here after an hour.
				ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
				defer cancel()
				due := time.Now()
				items, err := src.Items(ctx)
				if err != nil || len(items) != 1 {
					t.Fatalf("Items = %d items, %v; want the stamp", len(items), err)
				}
				if took := time.Since(due); took != tc.took {
					t.Errorf("the stamp took %v, want %v", took, tc.took)
				}
				hb := decodeHeartbeat(t, items[0].Payload)
				if at := due.Add(tc.took); !hb.UpdatedAt.Equal(at) || !slices.Equal(hb.Accounts, want) {
					t.Errorf("heartbeat stamped %v with %v, want %v, when the read was over, with %v", hb.UpdatedAt, hb.Accounts, at, want)
				}
				if !strings.Contains(logs.String(), tc.logged) {
					t.Errorf("log = %q, want %q", logs.String(), tc.logged)
				}

				acme[0].Status = "revoked"
				defer func() { acme[0].Status = "ok" }()
				read = good
				if hb := decodeHeartbeat(t, onlyItem(t, src).Payload); !slices.Equal(hb.Accounts, acme) {
					t.Errorf("after the read recovered the heartbeat carries %v, want %v", hb.Accounts, acme)
				}
			})
		})
	}
}

// The same over the real read: somebody else holds the main database's only
// connection for good.
func TestHeartbeatStampsWhileTheMainDatabaseIsHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := db.OpenTestDB(t)
		if n := d.Stats().MaxOpenConnections; n != 1 {
			t.Fatalf("the main database has %d connections, want the one this test holds", n)
		}
		if _, err := d.Exec(`INSERT INTO slack_accounts (team_name, label, status) VALUES ('Acme', '', 'ok')`); err != nil {
			t.Fatal(err)
		}
		src := HeartbeatSource(heartbeatFacts(time.Now, DBAccounts(d)))
		first := decodeHeartbeat(t, onlyItem(t, src).Payload)
		time.Sleep(HeartbeatInterval)

		conn, err := d.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		due := time.Now()
		items, err := src.Items(ctx)
		if err != nil || len(items) != 1 {
			t.Fatalf("Items = %d items, %v; want the stamp", len(items), err)
		}
		if took := time.Since(due); took > heartbeatAccountsTimeout {
			t.Errorf("the stamp waited %v for the held database", took)
		}
		hb := decodeHeartbeat(t, items[0].Payload)
		if hb.UpdatedAt.Before(due) || len(hb.Accounts) != 1 || !slices.Equal(hb.Accounts, first.Accounts) {
			t.Errorf("heartbeat = %v with %v, want a new stamp with %v", hb.UpdatedAt, hb.Accounts, first.Accounts)
		}
	})
}

// A later kind whose read blocks, urgent or not, finds the heartbeat already
// in the zone: on a running hub whose restamp is due and in the first cycle
// after a restart.
func TestABlockedLaterKindDoesNotDelayTheHeartbeat(t *testing.T) {
	for _, kind := range []Kind{"target", "owner_ask"} {
		for _, restart := range []bool{false, true} {
			name := string(kind)
			if restart {
				name += " after a restart"
			}
			t.Run(name, func(t *testing.T) {
				r := newRig(t, transport.KindRelay)
				later := &fakeSource{kind: kind}
				later.set(item("1", `{"v":1}`))
				start := func() *Publisher { return r.publisher(later, HeartbeatSource(heartbeatFacts(r.clock, nil))) }
				p := start()
				r.cycle(p)
				if restart {
					r.advance(time.Minute) // no restamp is due but the restart's own
					p = start()
				} else {
					r.advance(HeartbeatInterval)
				}

				blocked, release := make(chan struct{}), make(chan struct{})
				later.during = func() {
					close(blocked)
					<-release
				}
				var cycleErr error
				done := make(chan struct{})
				go func() {
					defer close(done)
					_, cycleErr = p.Cycle(context.Background(), nil)
				}()
				finish := sync.OnceFunc(func() {
					close(release)
					<-done
				})
				t.Cleanup(finish) // before the rig closes its store
				select {
				case <-blocked:
				case <-done:
					t.Fatalf("the cycle ended without reading %s: %v", kind, cycleErr)
				}
				hb, ok := r.liveHeartbeat()
				finish()
				if cycleErr != nil {
					t.Fatal(cycleErr)
				}
				if !ok || !hb.UpdatedAt.Equal(r.clock()) {
					t.Errorf("while %s was read the zone's heartbeat was stamped %v (there: %v), want %v", kind, hb.UpdatedAt, ok, r.clock())
				}
			})
		}
	}
}

// endSlotRig is a running hub's publisher, its heartbeat stamped once, whose
// next stamp is due one second from now. later is a kind published after the
// heartbeat; reads counts the accounts reads, 1 so far.
type endSlotRig struct {
	*rig
	p       *Publisher
	src     Source
	later   *fakeSource
	reads   int
	during  func() // run in each accounts read, with the cycle's context after it
	saved   func() // run once later's record is saved, the last thing its publish does
	stamped time.Time
}

func newEndSlotRig(t *testing.T, every time.Duration) *endSlotRig {
	t.Helper()
	e := &endSlotRig{rig: newRig(t, transport.KindRelay), later: &fakeSource{kind: "target"}, during: func() {}, saved: func() {}}
	f := heartbeatFacts(e.clock, func(ctx context.Context) ([]wire.HeartbeatAccount, error) {
		e.reads++
		e.during()
		return []wire.HeartbeatAccount{}, ctx.Err()
	})
	f.AOHHost = func() bool { return every == AOHHeartbeatInterval }
	f.LastPublishAt = func() (time.Time, bool) { return e.p.LastPublishAt() }
	e.src = HeartbeatSource(f)
	e.later.set(item("1", `{"v":1}`))
	e.p = e.publisherWith(Config{OnSaved: func(k Kind, _ string, _ time.Time, _ bool) {
		if k == e.later.kind {
			e.saved()
		}
	}}, e.src, e.later)
	e.cycle(e.p)
	e.stamped = e.clock()
	e.advance(every - time.Second)
	return e
}

// wantStamp fails unless the source and the zone both carry the stamp at.
func (e *endSlotRig) wantStamp(what string, at time.Time) {
	e.t.Helper()
	hb, ok := e.liveHeartbeat()
	if src := e.src.(HeartbeatStamper).Stamped(); !ok || !hb.UpdatedAt.Equal(at) || !src.Equal(at) {
		e.t.Errorf("%s: heartbeat stamped %v in the zone (there: %v), %v in the source; want %v", what, hb.UpdatedAt, ok, src, at)
	}
}

// A stamp that falls due while later kinds hold the cycle goes out at the end
// of that cycle, not with the next one, whether the later kind then answers or
// fails (the incident's source timeouts). The next cycle does not repeat it.
func TestHeartbeatDueDuringTheCycleStampsAtItsEnd(t *testing.T) {
	for name, every := range map[string]time.Duration{"mac": HeartbeatInterval, "always-on host": AOHHeartbeatInterval} {
		for _, fails := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, later kind fails %v", name, fails), func(t *testing.T) {
				e := newEndSlotRig(t, every)
				e.later.during = func() { e.advance(5 * time.Minute) }
				if fails {
					e.later.fail(errors.New("db busy"))
				}
				e.cycle(e.p)
				e.wantStamp("after the long cycle", e.clock())

				e.later.during = nil
				at, sent := e.clock(), len(e.tr.Frames())
				e.advance(time.Second)
				e.cycle(e.p)
				e.wantStamp("after the next cycle", at)
				if n := len(e.tr.Frames()); n != sent {
					t.Errorf("the next cycle sent %d frames, want none", n-sent)
				}
			})
		}
	}
}

// The end's stamp carries its own cycle's publish time: the stamp starts the
// interval anew, so an older time would stand on the phone for all of it.
func TestHeartbeatAtTheEndCarriesItsCyclesPublishTime(t *testing.T) {
	e := newEndSlotRig(t, HeartbeatInterval)
	e.later.during = func() { e.advance(time.Minute) }
	e.cycle(e.p)
	e.wantStamp("after the cycle", e.clock())
	hb, _ := e.liveHeartbeat()
	if hb.LastPublishAt == nil || !hb.LastPublishAt.Equal(e.clock()) {
		t.Errorf("last_publish_at = %v, want this cycle's %v", hb.LastPublishAt, e.clock())
	}
}

// A cycle in which no stamp falls due publishes the heartbeat once: no second
// accounts read.
func TestHeartbeatNotDueIsPublishedOncePerCycle(t *testing.T) {
	e := newEndSlotRig(t, HeartbeatInterval)
	e.later.during = func() { e.advance(time.Second / 2) }
	sent := len(e.tr.Frames())
	e.cycle(e.p)
	if e.reads != 2 {
		t.Errorf("the cycle read the accounts %d times, want once", e.reads-1)
	}
	e.wantStamp("after the cycle", e.stamped)
	if n := len(e.tr.Frames()); n != sent {
		t.Errorf("the cycle sent %d frames, want none", n-sent)
	}
}

// A cycle that a pause or a stop ends stamps nothing at its end, whether it
// ends in a later kind or in the end's own accounts read. The cycle after it
// stamps.
func TestAnEndedCycleDoesNotStampAtItsEnd(t *testing.T) {
	for _, by := range []string{"pause", "stop"} {
		for _, in := range []string{"later kind", "accounts read"} {
			t.Run(by+" in the "+in, func(t *testing.T) {
				logs := logcanary.Capture(t)
				e := newEndSlotRig(t, HeartbeatInterval)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				end, ended := cancel, make(chan struct{})
				if by == "pause" {
					end, ended = pauseOnce(&e.p)
				} else {
					close(ended)
				}
				e.later.during = func() {
					e.advance(time.Minute)
					if in == "later kind" {
						end()
					}
				}
				e.during = func() {
					if in == "accounts read" && e.reads == 3 { // the end's: 1 the rig's, 2 the start's
						end()
					}
				}
				sent := len(e.tr.Frames())
				rep, err := e.p.Cycle(ctx, nil)
				if in == "accounts read" && e.reads != 3 {
					t.Fatalf("the cycle read the accounts %d times, want at its start and its end", e.reads-1)
				}
				<-ended
				if stopped := errors.Is(err, context.Canceled); stopped != (by == "stop") || rep.Aborted != (by == "pause") {
					t.Errorf("Cycle = %+v, %v after a %s", rep, err, by)
				}
				if in == "accounts read" {
					if !slices.Equal(rep.Unfinished, []Kind{KindHeartbeat}) {
						t.Errorf("Unfinished = %v, want the heartbeat", rep.Unfinished)
					}
					// The other kinds were published all the same.
					if at, ok := e.p.LastPublishAt(); !ok || !at.Equal(e.clock()) {
						t.Errorf("LastPublishAt = %v (%v), want %v", at, ok, e.clock())
					}
				}
				e.wantStamp("after the ended cycle", e.stamped)
				if n := len(e.tr.Frames()); n != sent {
					t.Errorf("the ended cycle sent %d frames, want none", n-sent)
				}
				if strings.Contains(logs.String(), "accounts read failed") {
					t.Errorf("the %s was logged as a failed read: %q", by, logs.String())
				}

				e.later.during, e.during = nil, func() {}
				e.p.ResumeFor("switch")
				e.cycle(e.p)
				e.wantStamp("after the next cycle", e.clock())
			})
		}
	}
}

// A heartbeat whose save failed at the start of the cycle, the call as a whole
// or its record alone, waits for its own time: the end of the same cycle does
// not send it again.
func TestHeartbeatRefusedAtTheStartIsNotResentAtTheEnd(t *testing.T) {
	due := func(t *testing.T) *endSlotRig {
		e := newEndSlotRig(t, HeartbeatInterval)
		e.advance(time.Second) // the start's place sends it
		e.later.during = func() { e.advance(2 * HeartbeatInterval) }
		return e
	}
	t.Run("whole call", func(t *testing.T) {
		e := due(t)
		e.tr.FailNext("save", transport.ErrRecordTooLarge)
		sent := len(e.tr.Frames())
		rep, err := e.p.Cycle(context.Background(), nil)
		if !errors.Is(err, transport.ErrRecordTooLarge) || !slices.Equal(rep.Unfinished, []Kind{KindHeartbeat}) {
			t.Errorf("Cycle = %+v, %v; want the heartbeat left for its retry", rep, err)
		}
		if e.reads != 2 || len(e.tr.Frames()) != sent {
			t.Errorf("the cycle read the accounts %d times and sent %d frames, want one read and none", e.reads-1, len(e.tr.Frames())-sent)
		}
	})
	t.Run("its record", func(t *testing.T) {
		e := due(t)
		e.tr.RefuseWrites(testZone, transport.ErrRecordTooLarge)
		sent := len(e.tr.Frames())
		rep := e.cycle(e.p)
		if !slices.Equal(rep.Skipped, []string{"heartbeat"}) {
			t.Errorf("Skipped = %v, want the heartbeat once", rep.Skipped)
		}
		// The refused record is a frame too.
		if e.reads != 2 || len(e.tr.Frames()) != sent+1 {
			t.Errorf("the cycle read the accounts %d times and sent %d frames, want one of each", e.reads-1, len(e.tr.Frames())-sent)
		}
		e.tr.RefuseWrites(testZone, nil)
		e.later.during = nil
		e.cycle(e.p)
		e.wantStamp("after the next cycle", e.clock())
	})
}

// A pause or a stop that lands once the last kind is done leaves nothing
// unfinished: the cycle ends as a whole one, without a stamp at its end.
func TestACycleEndedAfterItsLastKindIsWhole(t *testing.T) {
	for _, by := range []string{"pause", "stop"} {
		t.Run(by, func(t *testing.T) {
			e := newEndSlotRig(t, HeartbeatInterval)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			end, ended := cancel, make(chan struct{})
			if by == "pause" {
				end, ended = pauseOnce(&e.p)
			} else {
				close(ended)
			}
			reached := false
			e.later.set(item("1", `{"v":2}`))
			e.later.during = func() { e.advance(time.Minute) }
			e.saved = func() {
				reached = true
				end()
			}
			rep, err := e.p.Cycle(ctx, nil)
			if !reached {
				t.Fatal("the later kind was not saved")
			}
			<-ended
			if err != nil || rep.Aborted || len(rep.Unfinished) != 0 {
				t.Errorf("Cycle = %+v, %v; want a whole cycle", rep, err)
			}
			if e.reads != 2 {
				t.Errorf("the cycle read the accounts %d times, want once", e.reads-1)
			}
			e.wantStamp("after the ended cycle", e.stamped)

			e.later.during, e.saved = nil, func() {}
			e.p.ResumeFor("switch")
			e.cycle(e.p)
			e.wantStamp("after the next cycle", e.clock())
		})
	}
}

// A heartbeat the spacing deferred at the start has its own time in Run: the
// end of the cycle does not publish it, however due it is by then.
func TestHeartbeatDeferredAtTheStartIsNotPublishedAtTheEnd(t *testing.T) {
	e := newEndSlotRig(t, HeartbeatInterval)
	e.advance(time.Second)
	e.cycle(e.p)
	stamped := e.clock()
	e.wantStamp("before the cycle", stamped)
	e.advance(RelaySpacing / 2)
	e.later.during = func() { e.advance(HeartbeatInterval) }
	rep := e.cycle(e.p)
	if at, ok := rep.Deferred[KindHeartbeat]; !ok || !at.Equal(stamped.Add(RelaySpacing)) {
		t.Errorf("Deferred = %v, want the heartbeat at %v", rep.Deferred, stamped.Add(RelaySpacing))
	}
	if e.reads != 2 {
		t.Errorf("the cycle read the accounts %d times, want none", e.reads-2)
	}
	e.wantStamp("after the cycle", stamped)
}

// An epoch rotation or a refusal of the whole transport ends the cycle at the
// kind it hit, with no stamp at the end.
func TestACutCycleDoesNotStampAtItsEnd(t *testing.T) {
	for name, cut := range map[string]func(*endSlotRig) error{
		"rotation": func(e *endSlotRig) error { return e.kr.Rotate(identity.ReasonManual) },
		"transport refused": func(e *endSlotRig) error {
			e.tr.FailNext("save", transport.ErrUnavailable)
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEndSlotRig(t, HeartbeatInterval)
			e.later.set(item("1", `{"v":2}`))
			e.later.during = func() {
				e.advance(time.Minute)
				if err := cut(e); err != nil {
					t.Error(err)
				}
			}
			rep, _ := e.p.Cycle(context.Background(), nil)
			if !slices.Equal(rep.Unfinished, []Kind{"target"}) {
				t.Errorf("Unfinished = %v, want the cut kind", rep.Unfinished)
			}
			if e.reads != 2 {
				t.Errorf("the cycle read the accounts %d times, want once", e.reads-1)
			}
			if at := e.src.(HeartbeatStamper).Stamped(); !at.Equal(e.stamped) {
				t.Errorf("the cut cycle stamped the heartbeat at %v", at)
			}
		})
	}
}

// A pause during the heartbeat's accounts read is no slow read: nothing is
// stamped, written or logged as a failure, and the cycle after Resume stamps.
func TestPauseDuringTheHeartbeatsAccountsReadStampsNothing(t *testing.T) {
	logs := logcanary.Capture(t)
	r := newRig(t, transport.KindRelay)
	var p *Publisher
	during, paused := pauseOnce(&p)
	hang := true
	src := HeartbeatSource(heartbeatFacts(r.clock, func(ctx context.Context) ([]wire.HeartbeatAccount, error) {
		if hang {
			during()
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return []wire.HeartbeatAccount{{Kind: "slack", Label: "acme", Status: "ok"}}, nil
	}))
	later := &fakeSource{kind: "target"}
	later.set(item("1", `{"v":1}`))
	p = r.publisher(src, later)

	rep, err := p.Cycle(context.Background(), nil)
	<-paused
	if err != nil || !rep.Aborted || !slices.Equal(rep.Unfinished, []Kind{KindHeartbeat, "target"}) {
		t.Errorf("Cycle = %+v, %v; want a paused cycle with both kinds left", rep, err)
	}
	if at := src.(HeartbeatStamper).Stamped(); !at.IsZero() {
		t.Errorf("a read cut by a pause stamped the heartbeat at %v", at)
	}
	if n := len(r.tr.Frames()); n != 0 {
		t.Errorf("%d frames went out", n)
	}
	if strings.Contains(logs.String(), "accounts read failed") {
		t.Errorf("the pause was logged as a failed read: %q", logs.String())
	}

	hang = false
	p.ResumeFor("switch")
	r.advance(time.Second)
	r.cycle(p)
	if hb, ok := r.liveHeartbeat(); !ok || !hb.UpdatedAt.Equal(r.clock()) || len(hb.Accounts) != 1 {
		t.Errorf("heartbeat after Resume = %+v (there: %v), want one stamped %v with its account", hb, ok, r.clock())
	}
}

// The heartbeat leads a full diff without being urgent (a nudge of the urgent
// kinds does not restamp it); a newly linked phone's cycle still answers the
// link first (first_load.go).
func TestHeartbeatPlaceInThePublishOrder(t *testing.T) {
	if publishOrder[0] != KindHeartbeat || slices.Contains(UrgentKinds, KindHeartbeat) {
		t.Errorf("publishOrder = %v, UrgentKinds = %v; want the heartbeat first and not urgent", publishOrder, UrgentKinds)
	}
	if got := slices.Index(fillOrder, KindHeartbeat); got != len(UrgentKinds) {
		t.Errorf("the heartbeat is at %d of fillOrder %v, want right after the %d urgent kinds", got, fillOrder, len(UrgentKinds))
	}
	for name, order := range map[string][]Kind{"publishOrder": publishOrder, "fillOrder": fillOrder} {
		if got, want := slices.Sorted(slices.Values(order)), slices.Sorted(slices.Values(AllKinds)); !slices.Equal(got, want) {
			t.Errorf("%s = %v, want every kind once", name, order)
		}
	}
}
