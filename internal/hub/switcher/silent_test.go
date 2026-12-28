package switcher_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/switcher"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/wire"
)

// A person's switch to a CloudKit whose last three polls failed is refused
// (docs/superpowers/specs/2026-12-28-switch-under-starved-hub-design.md §5).

// onRelayWith is a hub moved to the relay by its one phone, with CloudKit
// polled well since.
func (w *world) onRelayWith() *hubtest.Phone {
	w.t.Helper()
	ph := w.addPhone(true)
	w.moveTo(ph, wire.TransportRelay)
	return ph
}

func (w *world) polls(n int) {
	for range n {
		w.sw.PollOther(w.ctx)
	}
}

// toCloudKit is ph's request toward CloudKit, read on the relay.
func (w *world) toCloudKit(ph *hubtest.Phone) error {
	return w.sw.Request(w.ctx, transport.KindRelay, ph.ID().String(), transport.KindCloudKit, "")
}

func (w *world) wantRefused(ph *hubtest.Phone) {
	w.t.Helper()
	err := w.toCloudKit(ph)
	var rej *actions.SwitchRejected
	if !errors.As(err, &rej) || rej.Reason != wire.SwitchUnavailable || rej.RetryAfter != actions.SwitchRetryAfter {
		w.t.Fatalf("a request toward a silent CloudKit: %v, want unavailable with retry_after_s", err)
	}
	if w.sw.Pending() {
		w.t.Fatal("the refused request is recorded")
	}
}

func (w *world) wantAccepted(ph *hubtest.Phone) {
	w.t.Helper()
	if err := w.toCloudKit(ph); err != nil {
		w.t.Fatalf("a request toward CloudKit: %v", err)
	}
	if !w.sw.Pending() {
		w.t.Fatal("the request is not recorded")
	}
}

// T12: three failed polls in a row refuse a person, one good poll accepts
// the next request.
func TestASilentCloudKitRefusesAPerson(t *testing.T) {
	eachFlavour(t, func(t *testing.T, w *world) {
		ph := w.onRelayWith()
		w.ckFake.SetAvailable(false)
		w.polls(3)
		w.wantRefused(ph)
		w.wantActive(transport.KindRelay)
		w.ckFake.SetAvailable(true)
		w.polls(1)
		w.wantAccepted(ph)
	})
}

// T12: a switch for the lapsed entitlement goes to a silent CloudKit all the
// same, the hub's own and the phone's.
func TestASilentCloudKitStillTakesALapse(t *testing.T) {
	for _, by := range []string{"hub", "phone"} {
		t.Run(by, func(t *testing.T) {
			eachFlavour(t, func(t *testing.T, w *world) {
				ph := w.onRelayWith()
				w.ckFake.SetAvailable(false)
				w.polls(3)
				w.wantRefused(ph)
				from, reason := wire.SwitchedByEntitlement, ""
				if by == "phone" {
					w.lapse(ph)
					from, reason = ph.ID().String(), wire.SwitchedByEntitlement
				}
				if err := w.sw.Request(w.ctx, transport.KindRelay, from, transport.KindCloudKit, reason); err != nil {
					t.Fatal(err)
				}
				_ = w.sw.Step(w.ctx) // the new side is down: only the move itself counts here
				w.wantActive(transport.KindCloudKit)
			})
		})
	}
}

// T13: the count is in memory only: after a restart the first request is
// accepted.
func TestARestartForgetsASilentCloudKit(t *testing.T) {
	eachFlavour(t, func(t *testing.T, w *world) {
		ph := w.onRelayWith()
		w.ckFake.SetAvailable(false)
		w.polls(3)
		w.wantRefused(ph)
		w.rebuild(nil)
		w.wantAccepted(ph)
	})
}

// Only failures in a row count: two, a good poll and two more refuse nobody.
func TestFailedPollsCountInARowOnly(t *testing.T) {
	eachFlavour(t, func(t *testing.T, w *world) {
		ph := w.onRelayWith()
		w.ckFake.SetAvailable(false)
		w.polls(2)
		w.ckFake.SetAvailable(true)
		w.polls(1)
		w.ckFake.SetAvailable(false)
		w.polls(2)
		w.wantAccepted(ph)
	})
}

// The phone hears the refusal, and its copy of the request in the iCloud
// mailbox (the same control id, so decided already), read once CloudKit is back,
// does not move the hub after the phone was told no; its next request does.
func TestTheICloudCopyOfARefusedRequestMovesNothing(t *testing.T) {
	eachFlavour(t, func(t *testing.T, w *world) {
		ph := w.onRelayWith()
		w.ckFake.SetAvailable(false)
		w.polls(3)
		target := wire.TransportCloudKit
		id, err := ph.WriteControl(wire.Control{Kind: wire.ControlSwitch, Target: &target})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.sw.ActiveProcessor().Pass(w.ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := ph.Sync(); err != nil {
			t.Fatal(err)
		}
		if n := count(ph, wire.ControlSwitchRejected); n != 1 {
			t.Fatalf("%d transport_switch_rejected, want 1", n)
		}
		for _, c := range ph.Controls {
			if c.Kind == wire.ControlSwitchRejected && (c.Reason == nil || *c.Reason != wire.SwitchUnavailable) {
				t.Fatalf("rejected with %+v, want unavailable", c)
			}
		}

		w.ckFake.SetAvailable(true)
		w.onCloudKit(ph)
		if _, err := ph.WriteControl(wire.Control{ID: id, Kind: wire.ControlSwitch, Target: &target}); err != nil {
			t.Fatal(err)
		}
		w.onRelay(ph)
		w.settle(ph)
		w.wantActive(transport.KindRelay)
		w.onCloudKit(ph)
		if _, err := ph.Sync(); err != nil {
			t.Fatal(err)
		}
		w.onRelay(ph)
		if n := count(ph, wire.ControlSwitchRejected); n != 1 {
			t.Fatalf("%d transport_switch_rejected after the copy was read, want the first one only", n)
		}
		w.moveTo(ph, wire.TransportCloudKit)
	})
}

// A request read on iCloud proves iCloud answers: one written there alone during
// the outage is taken by the first good poll, whatever was counted before it.
func TestARequestReadOnICloudIsTaken(t *testing.T) {
	eachFlavour(t, func(t *testing.T, w *world) {
		ph := w.onRelayWith()
		w.ckFake.SetAvailable(false)
		w.polls(3)
		w.wantRefused(ph)
		w.ckFake.SetAvailable(true)
		w.onCloudKit(ph)
		w.ask(ph, wire.TransportCloudKit)
		w.settle(ph)
		w.wantActive(transport.KindCloudKit)
		if n := count(ph, wire.ControlSwitchRejected); n != 0 {
			t.Fatalf("%d transport_switch_rejected on iCloud, want none", n)
		}
	})
}

// ckProc is CloudKit's processor, the one an unusable iCloud account or a
// CloudKit reset holds.
func (w *world) ckProc() *actions.Processor { return w.sw.Processor(transport.KindCloudKit) }

// A Mac whose iCloud account cannot be used reads nothing there: each such poll
// is a failed one, until the account is back and a poll reads.
func TestASignedOutICloudIsSilent(t *testing.T) {
	eachFlavour(t, func(t *testing.T, w *world) {
		ph := w.onRelayWith()
		w.ckProc().PauseFor(actions.PauseNoICloud)
		w.polls(3)
		w.wantRefused(ph)
		w.ckProc().ResumeFor(actions.PauseNoICloud)
		w.polls(1)
		w.wantAccepted(ph)
	})
}

// A poll held for another reason (a CloudKit reset) read nothing and says
// nothing: it neither clears the failures before it nor counts as one.
func TestAPausedPollNeitherCountsNorClears(t *testing.T) {
	for name, tc := range map[string]struct {
		failed  int
		refused bool
	}{"after two failures": {2, false}, "after three failures": {3, true}} {
		t.Run(name, func(t *testing.T) {
			eachFlavour(t, func(t *testing.T, w *world) {
				ph := w.onRelayWith()
				w.ckFake.SetAvailable(false)
				w.polls(tc.failed)
				w.ckFake.SetAvailable(true)
				w.ckProc().PauseFor("cloudkit_reset")
				w.polls(3)
				if tc.refused {
					w.wantRefused(ph)
				} else {
					w.wantAccepted(ph)
				}
			})
		})
	}
}

func (w *world) exec(q string) {
	w.t.Helper()
	if err := w.st.WithTx(w.ctx, func(tx *sql.Tx) error { _, err := tx.Exec(q); return err }); err != nil {
		w.t.Fatal(err)
	}
}

// The hub's own store failing before a mailbox is read says nothing about
// CloudKit: such a poll neither counts nor clears.
func TestAStoreErrorIsNotCloudKitsFailure(t *testing.T) {
	eachFlavour(t, func(t *testing.T, w *world) {
		ph := w.onRelayWith()
		broken := func(n int) {
			w.exec(`ALTER TABLE devices RENAME TO devices_away`)
			w.polls(n)
			w.exec(`ALTER TABLE devices_away RENAME TO devices`)
		}
		w.ckFake.SetAvailable(false)
		w.polls(3)
		w.ckFake.SetAvailable(true)
		broken(1)
		w.wantRefused(ph)
		w.polls(1)
		broken(3)
		w.wantAccepted(ph)
	})
}

// A held-back hello is one record's failure, even one that met an unavailable
// service of its own: the mailbox was read, so it does not count (it clears,
// TestAnAnsweredPollWithARecordErrorClears).
func TestAHeldBackHelloIsNotCloudKitsFailure(t *testing.T) {
	eachFlavour(t, func(t *testing.T, w *world) {
		seen := 0
		w.rebuild(func(c *switcher.Config) {
			c.Actions.Hello = func(context.Context, transport.Stored) error {
				seen++
				return fmt.Errorf("the relay account: %w", transport.ErrUnavailable)
			}
		})
		ph := w.onRelayWith()
		w.onCloudKit(ph)
		if err := ph.Hello(transport.SharedMailboxZone(hubRelayID)); err != nil {
			t.Fatal(err)
		}
		seen = 0
		w.polls(3)
		if seen != 3 {
			t.Fatalf("the hello was tried %d times in 3 polls", seen)
		}
		w.wantAccepted(ph)
	})
}

// CloudKit answering ends its silence even while one phone's record fails every
// poll: a record that never goes through does not keep the switch refused.
func TestAnAnsweredPollWithARecordErrorClears(t *testing.T) {
	eachFlavour(t, func(t *testing.T, w *world) {
		seen := 0
		w.rebuild(func(c *switcher.Config) {
			c.Actions.Hello = func(context.Context, transport.Stored) error {
				seen++
				return errors.New("this phone's record does not go through")
			}
		})
		ph := w.onRelayWith()
		w.onCloudKit(ph)
		if err := ph.Hello(transport.SharedMailboxZone(hubRelayID)); err != nil {
			t.Fatal(err)
		}
		w.ckFake.SetAvailable(false)
		w.polls(3)
		w.wantRefused(ph)
		w.ckFake.SetAvailable(true)
		seen = 0
		if _, err := w.ckProc().Pass(w.ctx); err == nil || seen != 1 {
			t.Fatalf("the pass read %d hellos and returned %v, want 1 and its error", seen, err)
		}
		w.polls(1)
		w.wantAccepted(ph)
	})
}

// A poll that used up the old-side timeout is a failed one, even when what hung
// was only logged (the delete of a control the hub read).
func TestAPollOutOfTimeCountsWithNoError(t *testing.T) {
	eachFlavourHung(t, func(t *testing.T, w *world) {
		h := w.hookCloudKit(nil)
		ph := w.onRelayWith()
		w.onCloudKit(ph)
		h.hangDeletes(true)
		nowhere := "nowhere" // a switch to no transport: read with no effect, then deleted
		for range 3 {
			if _, err := ph.WriteControl(wire.Control{Kind: wire.ControlSwitch, Target: &nowhere}); err != nil {
				t.Fatal(err)
			}
			w.polls(1)
		}
		if n := h.deleted(); n != 3 {
			t.Fatalf("%d deletes hung in 3 polls, want 3", n)
		}
		w.wantRefused(ph)
	})
}

// A hub already heading to CloudKit (a lapse accepted, not carried out) tells
// a person where it runs, as before; nothing is refused.
func TestARequestToTheSideTheHubHeadsToIsNotRefused(t *testing.T) {
	eachFlavour(t, func(t *testing.T, w *world) {
		ph := w.onRelayWith()
		w.ckFake.SetAvailable(false)
		w.polls(3)
		if err := w.sw.Request(w.ctx, transport.KindRelay, wire.SwitchedByEntitlement, transport.KindCloudKit, ""); err != nil {
			t.Fatal(err)
		}
		if err := w.toCloudKit(ph); err != nil {
			t.Fatalf("a request toward the side the hub is heading to: %v", err)
		}
	})
}

// A silent relay refuses nobody here: the Step decides a request toward it.
func TestASilentRelayStillTakesARequest(t *testing.T) {
	eachFlavour(t, func(t *testing.T, w *world) {
		ph := w.addPhone(true)
		w.relay.SetAvailable(false)
		w.polls(4)
		if err := w.sw.Request(w.ctx, transport.KindCloudKit, ph.ID().String(), transport.KindRelay, ""); err != nil {
			t.Fatal(err)
		}
		_ = w.sw.Step(w.ctx) // the relay is down: only the move itself counts here
		w.wantActive(transport.KindRelay)
	})
}

// A poll the old-side timeout cut off (CloudKit hangs) is a failed one.
func TestAHangingCloudKitIsSilent(t *testing.T) {
	eachFlavourHung(t, func(t *testing.T, w *world) {
		ph := w.onRelayWith()
		w.ckFake.SetHanging(true)
		defer w.ckFake.SetHanging(false)
		w.polls(3)
		w.wantRefused(ph)
	})
}

// The host closing mid-poll says nothing about CloudKit: a cancelled poll
// neither counts as a failure nor clears the ones before it.
func TestACancelledPollDoesNotCount(t *testing.T) {
	for name, tc := range map[string]struct {
		failed  int
		refused bool
	}{"after two failures": {2, false}, "after three failures": {3, true}} {
		t.Run(name, func(t *testing.T) {
			eachFlavourHung(t, func(t *testing.T, w *world) {
				ph := w.onRelayWith()
				w.ckFake.SetAvailable(false)
				w.polls(tc.failed)
				w.ckFake.SetAvailable(true)
				w.ckFake.SetHanging(true)
				defer w.ckFake.SetHanging(false)
				for range 3 {
					ctx, cancel := context.WithCancel(w.ctx)
					done := make(chan struct{})
					go func() { defer close(done); w.sw.PollOther(ctx) }()
					synctest.Wait() // the poll is waiting for CloudKit
					cancel()
					<-done
				}
				if tc.refused {
					w.wantRefused(ph)
				} else {
					w.wantAccepted(ph)
				}
			})
		})
	}
}

// hookedCloudKit is the CloudKit side with a hook in front of Changes.
type hookedCloudKit struct {
	transport.Transport
	mu   sync.Mutex
	hook func(call int) (more bool, err error) // nil = pass through
	n    int
	hang bool // Delete waits for its context's end
	dels int
}

func (h *hookedCloudKit) reads() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

func (h *hookedCloudKit) hangDeletes(on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hang, h.dels = on, 0
}

func (h *hookedCloudKit) deleted() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.dels
}

func (h *hookedCloudKit) Delete(ctx context.Context, zone string, items []transport.DeleteItem) ([]transport.Outcome, error) {
	h.mu.Lock()
	h.dels++
	hang := h.hang
	h.mu.Unlock()
	if hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return h.Transport.Delete(ctx, zone, items)
}

func (h *hookedCloudKit) set(hook func(int) (bool, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hook, h.n = hook, 0
}

func (h *hookedCloudKit) MailboxFor(hub, device string) string {
	return sharedMailbox{h.Transport}.MailboxFor(hub, device)
}

func (h *hookedCloudKit) Changes(ctx context.Context, zone string, since uint64) (transport.Batch, error) {
	h.mu.Lock()
	hook := h.hook
	h.n++
	n := h.n
	h.mu.Unlock()
	if hook == nil {
		return h.Transport.Changes(ctx, zone, since)
	}
	more, err := hook(n)
	if err != nil {
		return transport.Batch{}, err
	}
	b, err := h.Transport.Changes(ctx, zone, since)
	b.More = b.More || more
	return b, err
}

func (w *world) hookCloudKit(mut func(*switcher.Config)) *hookedCloudKit {
	h := &hookedCloudKit{Transport: w.ck}
	w.rebuild(func(c *switcher.Config) {
		c.CloudKit = h
		if mut != nil {
			mut(c)
		}
	})
	return h
}

// A poll that read one page and failed on the next is a failed one.
func TestAPollThatFailsPartWayIsAFailure(t *testing.T) {
	eachFlavour(t, func(t *testing.T, w *world) {
		h := w.hookCloudKit(nil)
		ph := w.onRelayWith()
		h.set(func(call int) (bool, error) {
			if call%2 == 0 {
				return false, transport.ErrUnavailable
			}
			return true, nil
		})
		w.polls(3)
		if n := h.reads(); n != 6 {
			t.Fatalf("%d reads in 3 polls, want two pages each", n)
		}
		w.wantRefused(ph)
	})
}

// backToRelay moves a hub on CloudKit to the relay with CloudKit still down.
func (w *world) backToRelay(ph *hubtest.Phone) {
	w.t.Helper()
	w.advance(switcher.AntiFlap + time.Second)
	if err := w.sw.Request(w.ctx, transport.KindCloudKit, ph.ID().String(), transport.KindRelay, ""); err != nil {
		w.t.Fatal(err)
	}
	_ = w.sw.Step(w.ctx)
	w.wantActive(transport.KindRelay)
}

// The hub moving to CloudKit starts its count over: failures from before the
// move refuse nobody after the hub left it again.
func TestAMoveToCloudKitClearsItsCount(t *testing.T) {
	eachFlavour(t, func(t *testing.T, w *world) {
		ph := w.onRelayWith()
		w.ckFake.SetAvailable(false)
		w.polls(3)
		if err := w.sw.Request(w.ctx, transport.KindRelay, wire.SwitchedByEntitlement, transport.KindCloudKit, ""); err != nil {
			t.Fatal(err)
		}
		_ = w.sw.Step(w.ctx)
		w.wantActive(transport.KindCloudKit)
		w.backToRelay(ph)
		w.polls(2)
		w.wantAccepted(ph)
	})
}

// A poll of CloudKit that ends after the hub moved there is not counted: it
// was started on the inactive side and says nothing about that side any more.
func TestAPollEndingAfterTheSwitchIsNotCounted(t *testing.T) {
	eachFlavour(t, func(t *testing.T, w *world) {
		moved := make(chan struct{}, 4)
		h := w.hookCloudKit(func(c *switcher.Config) {
			c.OldSideTimeout = time.Minute // the poll ends by its own error, never by this
			c.OnSwitched = func(transport.Kind) { moved <- struct{}{} }
		})
		ph := w.onRelayWith()
		for len(moved) > 0 {
			<-moved
		}
		if err := w.sw.Request(w.ctx, transport.KindRelay, wire.SwitchedByEntitlement, transport.KindCloudKit, ""); err != nil {
			t.Fatal(err)
		}
		stepped := make(chan struct{})
		h.set(func(call int) (bool, error) {
			if call == 1 { // inside the poll: the switch commits before it ends
				go func() { defer close(stepped); _ = w.sw.Step(w.ctx) }()
				<-moved
			}
			return false, transport.ErrUnavailable
		})
		w.polls(1)
		<-stepped
		w.wantActive(transport.KindCloudKit)
		w.backToRelay(ph)
		w.polls(2)
		w.wantAccepted(ph)
	})
}

// Polls and requests at once: a request sees the count before or after a
// poll, so it is taken or refused as unavailable, never anything else.
func TestPollsAndRequestsAtOnce(t *testing.T) {
	eachFlavour(t, func(t *testing.T, w *world) {
		ph := w.onRelayWith()
		w.ckFake.SetAvailable(false)
		w.polls(1)
		var wg sync.WaitGroup
		const pollers, each = 2, 20
		errs := make(chan error, pollers*each)
		for range pollers {
			wg.Go(func() { w.polls(each) })
			wg.Go(func() {
				for range each {
					errs <- w.toCloudKit(ph)
				}
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			var rej *actions.SwitchRejected
			if err != nil && (!errors.As(err, &rej) || rej.Reason != wire.SwitchUnavailable) {
				t.Fatalf("a request during the polls: %v", err)
			}
		}
	})
}
