package hub

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/relaytest"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/switcher"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/relay/client"
	"watchtower/internal/hub/transport/relay/relayv1"
	"watchtower/internal/hub/wire"
	"watchtower/internal/policy/policytest"
)

// What a Mac's hub sees after a phone deletes its relay account (the relay's
// delete_account). The account stops paying at once, as at a subscription
// end; the phone's slot stays for a read window (the relay's 7 days,
// relaytest's EndReadWindow ends it), then each hub gets SLOT_REMOVED. No
// hub code changed for it: the hub decides on whether a phone pays, never on
// the slot existing.

// waitSpan is the longest a wait of these tests runs, on the bubble's clock:
// a condition that never holds fails with its name instead of hanging.
const waitSpan = 10 * time.Minute

// pollEvery is the period of awaitTrue's checks on the bubble's clock; it
// is above the hub's own passes (the link upkeep ticks every 100 ms), so
// each check sees what a pass left, and a wait that never ends costs
// waitSpan/pollEvery = 600 checks, not tens of thousands.
const pollEvery = time.Second

// awaitTrue polls cond until it holds, or fails with what after waitSpan.
func awaitTrue(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitSpan)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("gave up waiting for %s", what)
		}
		time.Sleep(pollEvery)
	}
}

// stateWithin waits for the hub's status (any state when state is ""), failing with the last one seen
// after waitSpan.
func stateWithin(t *testing.T, r *vouchRig, state, reason string) {
	t.Helper()
	deadline := time.After(waitSpan)
	for {
		s, changed := r.rec.lastAndChanged()
		if (state == "" || s.State == state) && s.Reason == reason {
			return
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("the hub stays %s/%s, want %s/%s", s.State, s.Reason, state, reason)
		}
	}
}

// statusCount is how many statuses the hub has reported so far.
func statusCount(r *vouchRig) int {
	r.rec.mu.Lock()
	defer r.rec.mu.Unlock()
	return len(r.rec.all)
}

// statusesSince are the statuses reported after the first n.
func statusesSince(r *vouchRig, n int) []Status {
	r.rec.mu.Lock()
	defer r.rec.mu.Unlock()
	return slices.Clone(r.rec.all[n:])
}

// deletePhoneAccount is the phone's delete_account; the relay answers Ok.
func deletePhoneAccount(t *testing.T, l linkedPhone) {
	t.Helper()
	if err := l.store.C.DeleteAccount(t.Context()); err != nil {
		t.Fatalf("delete_account: %v", err)
	}
}

// addPayingPhone slots the hub of l under another phone of its own, as a
// second linked phone would: its vouch, then add_slot. It pays.
func addPayingPhone(t *testing.T, r *vouchRig, l linkedPhone) {
	t.Helper()
	store := &hubtest.RelayStore{}
	phone, err := hubtest.FromLink(l.lp, store, r.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	store.C = hubtest.NewPhoneClient(r.srv.URL, phone, client.WithHTTPClient(r.srv.HTTPClient()))
	if _, err := store.Register(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := phone.VouchLink(t.Context(), l.lp); err != nil {
		t.Fatal(err)
	}
	if _, err := store.C.Do(t.Context(), &relayv1.Request{Op: &relayv1.Request_AddSlot{AddSlot: &relayv1.AddMacSlot{
		MacDeviceId: l.lp.RelayDeviceID,
	}}}); err != nil {
		t.Fatal(err)
	}
}

// writeRecord is the phone's device record (a rename, or the farewell when
// unlinked), written to the relay under the hub's mailbox rules.
func writeRecord(t *testing.T, l linkedPhone, now time.Time, name string, unlinked bool) {
	t.Helper()
	p := wire.DevicePayload{DeviceID: l.phone.ID().String(), Name: name, Scope: wire.ScopePrivate, StartSessions: true,
		UpdatedAt: wire.Time{Time: now}}
	if unlinked {
		p.Unlinked = &unlinked
	}
	if _, err := l.phone.WriteDeviceRecord(p, ""); err != nil {
		t.Fatal(err)
	}
}

// restartAfter stops r's hub and starts it again on the same relay.
func restartAfter(t *testing.T, r *vouchRig) *vouchRig {
	t.Helper()
	r.clock.Advance(time.Second)
	return r.restart(t)
}

func deviceCount(t *testing.T, r *vouchRig) int {
	t.Helper()
	st, err := state.OpenReadOnly(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ds, err := st.Devices()
	if err != nil {
		t.Fatal(err)
	}
	return len(ds)
}

// The phone deleted, another phone still pays: the hub stays on the relay
// through the read window and after it; the deleted phone just drops out.
func TestHubAfterPhoneAccountDeleted_OtherPayerKeepsRelay(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := startOnRelay(t, true)
		l := r.link()
		r.admit(l)
		addPayingPhone(t, r, l)
		r.waitState(StateRunning, "")
		hubID := l.lp.RelayDeviceID
		since := statusCount(r)

		// The deletion: the relay lists the phone as not paying, and the
		// hub reads its account afresh.
		synctest.Wait() // settled: no read in flight, no hold active
		reads := r.accountReads()
		deletePhoneAccount(t, l)
		if st := r.srv.AccountStateOf(hubID); len(st.GetPhones()) != 2 || payingIn(st) != 1 {
			t.Fatalf("the relay's account state after the deletion: %v, want two phones, one paying", st)
		}
		awaitTrue(t, "a fresh account read after the deletion", func() bool { return r.accountReads() > reads })
		synctest.Wait() // the hub has processed it

		// The end of the window: the slot goes, only the other phone is left.
		reads = r.accountReads()
		r.srv.EndReadWindow(l.phone.RelayDeviceID())
		if st := r.srv.AccountStateOf(hubID); len(st.GetPhones()) != 1 || payingIn(st) != 1 {
			t.Fatalf("the relay's account state after the window: %v, want the other phone only", st)
		}
		awaitTrue(t, "a fresh account read after the window", func() bool { return r.accountReads() > reads })
		synctest.Wait() // the hub has processed it
		for _, s := range statusesSince(r, since) {
			if s.State != StateRunning || s.Reason != "" {
				t.Fatalf("the hub reported %s/%s with another phone paying", s.State, s.Reason)
			}
		}
		if s := r.rec.last(); s.State != StateRunning || s.Reason != "" {
			t.Fatalf("the hub is %s/%s with another phone paying", s.State, s.Reason)
		}
	})
}

// payingIn counts the phones of an account state that pay.
func payingIn(st *relayv1.AccountState) int {
	n := 0
	for _, p := range st.GetPhones() {
		if p.GetPaying() {
			n++
		}
	}
	return n
}

// No phone pays any more: through the read window a headless hub (the
// relay-only rules) is paused (needs_relay); when the slot goes, the hub is
// unvouched (vouch_revoked), as after a subscription end and a remove_slot.
func TestHubAfterPhoneAccountDeleted_LastPayerUnvouches(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := startOnRelay(t, true)
		l := r.link()
		r.admit(l)
		r.waitState(StateRunning, "")

		deletePhoneAccount(t, l)
		stateWithin(t, r, StatePaused, ReasonNeedsRelay)
		r.srv.EndReadWindow(l.phone.RelayDeviceID())
		stateWithin(t, r, "", ReasonVouchRevoked)
	})
}

// A mailbox the hub has not read yet is still read inside the window, and
// not after the slot went (the Worker's rule, EnforceMailboxRead).
func TestHubAfterPhoneAccountDeleted_ReadsMailboxUntilSlotRemoved(t *testing.T) {
	for _, windowEnded := range []bool{false, true} {
		name := "inside the window"
		if windowEnded {
			name = "after the slot went"
		}
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				r := startOnRelay(t, false)
				l := r.link()
				r.admit(l)
				r.srv.EnforceMailboxRead()
				if err := r.stop(); err != nil {
					t.Fatal(err)
				}
				writeRecord(t, l, r.clock.Now(), "Renamed", false)
				deletePhoneAccount(t, l)
				if windowEnded {
					r.srv.EndReadWindow(l.phone.RelayDeviceID())
				}
				r2 := restartAfter(t, r)
				if !windowEnded {
					awaitTrue(t, "the rename read", func() bool { return r2.device(t).Name == "Renamed" })
					return
				}
				stateWithin(t, r2, StateRunning, ReasonVouchRevoked)
				time.Sleep(time.Second)
				synctest.Wait()
				if got := r2.device(t).Name; got == "Renamed" {
					t.Fatalf("the mailbox was read after the slot went (%q)", got)
				}
			})
		})
	}
}

// The farewell the phone flushed before deleting is read after the
// deletion, while the slot is held: the Mac removes the phone. The hub
// cannot have read the farewell before the deletion: its socket is down
// while the phone writes and deletes (a farewell sent inline would be read at
// once), and every read it makes after is held at the relay until the
// deletion is done.
func TestHubAfterPhoneAccountDeleted_FarewellReadAfterDeletion(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := startOnRelay(t, false)
		l := r.link()
		r.admit(l)
		r.srv.EnforceMailboxRead()
		release := r.srv.Hold("changes")
		t.Cleanup(release)
		r.srv.SetWebSocketDown(true)
		writeRecord(t, l, r.clock.Now(), "Test Phone", true)
		deletePhoneAccount(t, l)
		r.srv.SetWebSocketDown(false)
		// No synctest.Wait here: a mailbox event may wait on the mailbox
		// mutex the parked pass holds (actions.Processor.zones), which is not a
		// durable block. The hub's read is parked at the relay: the row cannot
		// have gone.
		// Parked is closed by the relay, with no clock involved (a clock wait
		// would never end if the hub's goroutines stood on that mutex).
		parked := r.srv.Parked("changes")
		select {
		case <-parked:
		case <-time.After(waitSpan):
			t.Fatal("the hub never read after the deletion: no read parked at the relay")
		}
		if got := deviceCount(t, r); got != 1 {
			t.Fatalf("devices %d: the hub read the farewell before the deletion was done", got)
		}
		release()
		awaitTrue(t, "the phone removed after the deletion", func() bool { return deviceCount(t, r) == 0 })
	})
}

// A hub closed while the phone deleted its account: started again inside
// the window it reads the farewell; started after the window it lists no
// slot of that phone and does not fail, and the row stays for the owner.
// Another phone that pays and holds the hub keeps it vouched, so the read is
// stopped by the mailbox rule, not by the hub being unvouched.
func TestHubClosedDuringPhoneAccountDeletion(t *testing.T) {
	for _, arm := range []string{"started inside the window", "started after the window", "started after the window, another phone holds the hub"} {
		windowEnded := arm != "started inside the window"
		otherPayer := arm == "started after the window, another phone holds the hub"
		t.Run(arm, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				r := startOnRelay(t, false)
				l := r.link()
				r.admit(l)
				r.srv.EnforceMailboxRead()
				if err := r.stop(); err != nil {
					t.Fatal(err)
				}
				name, unlinked := "Test Phone", true
				if otherPayer {
					name, unlinked = "Renamed", false
					addPayingPhone(t, r, l)
				}
				writeRecord(t, l, r.clock.Now(), name, unlinked)
				deletePhoneAccount(t, l)
				if windowEnded {
					r.srv.EndReadWindow(l.phone.RelayDeviceID())
				}
				r2 := restartAfter(t, r)
				if !windowEnded {
					awaitTrue(t, "the farewell read", func() bool { return deviceCount(t, r2) == 0 })
					return
				}
				if otherPayer {
					stateWithin(t, r2, StateRunning, "")
				} else {
					stateWithin(t, r2, StateRunning, ReasonVouchRevoked)
				}
				time.Sleep(time.Second)
				synctest.Wait()
				if got := deviceCount(t, r2); got != 1 {
					t.Fatalf("devices %d: the row stays for the owner", got)
				}
				if got := r2.device(t).Name; got == "Renamed" {
					t.Fatalf("the deleted phone's pending record was applied (%q)", got)
				}
			})
		})
	}
}

// A desktop host on the relay whose phone has an iCloud route: when the
// phone's account is deleted nobody pays, and the host moves to CloudKit as
// after a subscription end, the phone's row staying linked. What moves it is
// the ENTITLEMENT_EXPIRED control the deletion sends (hubRuntime.onControl,
// then Switcher.OnControl queues the lapse that the next Step decides);
// SLOT_REMOVED alone is not a trigger there (OnControl ignores it), and the
// no-payer poll (checkNoPayer, two reads five minutes apart) is only the
// backstop for a lost control. So the move comes at the deletion; the second
// arm ends the read window before the host takes its step: the lapse is
// already queued and the host still moves, unvouched as it is. The
// switcher's loop is the test's.
func TestHubAfterPhoneAccountDeleted_ICloudPhoneMovesToCloudKit(t *testing.T) {
	for _, windowEnded := range []bool{false, true} {
		name := "the deletion"
		if windowEnded {
			name = "the deletion and the slot removed before the step"
		}
		t.Run(name, func(t *testing.T) { iCloudPhoneMoves(t, windowEnded) })
	}
}

func iCloudPhoneMoves(t *testing.T, windowEnded bool) {
	bubble(t, func(t *testing.T) {
		policytest.Set(t, nil)
		dr := newDeskRig(t, shortDir(t))
		setMeta(t, dr.dir, state.MetaEnabled, "1", switcher.MetaTransport, "relay")
		srv := relaytest.StartInMemory(t)
		dr.http = srv.HTTPClient()
		r := &vouchRig{rig: dr.rig, srv: srv, clock: &setClock{now: time.Unix(1_800_000_000, 0)}}
		var h *hubRuntime
		o := dr.options()
		o.newTransport, o.RelayOrigin, o.Clock, o.linkEvery = nil, srv.URL, r.clock.Now, time.Hour
		o.started = func(rt *hubRuntime) { h = rt }
		o.switcherRun = func(ctx context.Context, _ *switcher.Switcher) error {
			<-ctx.Done()
			return ctx.Err()
		}
		dr.start(o)
		dr.waitState(StateRunning, "")
		l := r.linkUp()
		r.admit(l)
		st, err := state.Open(dr.dir)
		if err != nil {
			t.Fatal(err)
		}
		err = st.WithTx(t.Context(), func(tx *sql.Tx) error { // an iCloud route for the phone
			_, err := tx.Exec(`UPDATE devices SET user_record_name = '_user'`)
			return err
		})
		_ = st.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !h.sw.IsActive(transport.KindRelay) || h.sw.Pending() {
			t.Fatal("the host does not run on the relay")
		}

		deletePhoneAccount(t, l)
		if windowEnded {
			r.srv.EndReadWindow(l.phone.RelayDeviceID())
		}
		synctest.Wait()              // the controls are handled: the lapse is queued
		r.clock.Advance(time.Minute) // past the account reader's window
		awaitTrue(t, "the host on CloudKit", func() bool {
			r.clock.Advance(unvouchedPoll)
			_ = h.sw.Step(context.Background())
			return h.sw.IsActive(transport.KindCloudKit)
		})
		if got := deviceCount(t, r); got != 1 {
			t.Fatalf("devices %d: the phone stays linked, on iCloud", got)
		}
	})
}
