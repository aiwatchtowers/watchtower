package hub

import (
	"context"
	"database/sql"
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

		deletePhoneAccount(t, l)
		r.srv.EndReadWindow(l.phone.RelayDeviceID())
		// Both controls reached the hub; its next states are checked once
		// they have been handled.
		eventually(t, "the hub re-read its readers", func() bool { return len(r.srv.Requests("get_account_state")) > 1 })
		time.Sleep(time.Second)
		if s := r.rec.last(); s.State != StateRunning || s.Reason != "" {
			t.Fatalf("the hub is %s/%s with another phone paying", s.State, s.Reason)
		}
	})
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
		r.waitState(StatePaused, ReasonNeedsRelay)
		r.srv.EndReadWindow(l.phone.RelayDeviceID())
		eventually(t, "vouch_revoked", func() bool { return r.rec.last().Reason == ReasonVouchRevoked })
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
					eventually(t, "the rename read", func() bool { return r2.device(t).Name == "Renamed" })
					return
				}
				r2.waitState(StateRunning, ReasonVouchRevoked)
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
// deletion, while the slot is held: the Mac removes the phone.
func TestHubAfterPhoneAccountDeleted_FarewellReadAfterDeletion(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := startOnRelay(t, false)
		l := r.link()
		r.admit(l)
		r.srv.EnforceMailboxRead()
		writeRecord(t, l, r.clock.Now(), "Test Phone", true)
		deletePhoneAccount(t, l)
		eventually(t, "the phone removed", func() bool { return deviceCount(t, r) == 0 })
	})
}

// A hub closed while the phone deleted its account: started again inside
// the window it reads the farewell; started after the window it lists no
// slot and does not fail, and the row stays for the owner.
func TestHubClosedDuringPhoneAccountDeletion(t *testing.T) {
	for _, windowEnded := range []bool{false, true} {
		name := "started inside the window"
		if windowEnded {
			name = "started after the window"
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
				writeRecord(t, l, r.clock.Now(), "Test Phone", true)
				deletePhoneAccount(t, l)
				if windowEnded {
					r.srv.EndReadWindow(l.phone.RelayDeviceID())
				}
				r2 := restartAfter(t, r)
				if !windowEnded {
					eventually(t, "the farewell read", func() bool { return deviceCount(t, r2) == 0 })
					return
				}
				r2.waitState(StateRunning, ReasonVouchRevoked)
				time.Sleep(time.Second)
				synctest.Wait()
				if got := deviceCount(t, r2); got != 1 {
					t.Fatalf("devices %d: the row stays for the owner", got)
				}
			})
		})
	}
}

// A desktop host on the relay whose phone has an iCloud route: when the
// phone's account is deleted nobody pays, and the host moves to CloudKit as
// after a subscription end (the lapse the ENTITLEMENT_EXPIRED control opens),
// the phone's row staying linked. The switcher's loop is the test's.
func TestHubAfterPhoneAccountDeleted_ICloudPhoneMovesToCloudKit(t *testing.T) {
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
		r.clock.Advance(time.Minute) // past the account reader's window
		eventually(t, "the host on CloudKit", func() bool {
			r.clock.Advance(unvouchedPoll)
			_ = h.sw.Step(context.Background())
			return h.sw.IsActive(transport.KindCloudKit)
		})
		if got := deviceCount(t, r); got != 1 {
			t.Fatalf("devices %d: the phone stays linked, on iCloud", got)
		}
	})
}
