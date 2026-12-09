package hub

import (
	"context"
	"encoding/json"
	"maps"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/switcher"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/hub/wire"

	relayv1 "watchtower/internal/hub/transport/relay/relayv1"
)

// copyWait bounds a wait for the heartbeat copy on the bubble's clock: a
// restamp is published within slices.MaxDebounceWait, the copy follows.
const copyWait = time.Minute

// heartbeatCopy is the heartbeat copy in ph's relay mailbox on fake: its
// stamp and record seq (ok false when there is none).
func heartbeatCopy(t *testing.T, fake *memfake.Fake, ph *hubtest.Phone) (at time.Time, seq uint64, ok bool) {
	t.Helper()
	b, err := fake.Changes(context.Background(), ph.Zone(), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range b.Changed {
		f, err := ph.Open(rec.Name, rec.Envelope)
		if err != nil || f.Kind != "heartbeat" {
			continue
		}
		var hb wire.HeartbeatStamp
		if err := json.Unmarshal(f.Payload, &hb); err != nil {
			t.Fatal(err)
		}
		return hb.UpdatedAt.Time, rec.RecordSeq, true
	}
	return time.Time{}, 0, false
}

// waitCopy waits (on the bubble's clock, at most copyWait) for a heartbeat
// copy in ph's mailbox stamped at or after since, running refresh (the
// phone taking new keys) before each look.
func waitCopy(t *testing.T, fake *memfake.Fake, ph *hubtest.Phone, since time.Time, refresh ...func()) (time.Time, uint64) {
	t.Helper()
	deadline := time.Now().Add(copyWait)
	for {
		for _, f := range refresh {
			f()
		}
		if at, seq, ok := heartbeatCopy(t, fake, ph); ok && !at.Before(since) {
			return at, seq
		}
		if time.Now().After(deadline) {
			t.Fatalf("no heartbeat copy stamped from %v in the phone's mailbox", since)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// restamp changes the heartbeat's capabilities over the control socket of a
// running hub (the Desktop's heartbeat turns the recording switch's
// transcriber on, then the switch flips), which republishes the heartbeat
// with a new stamp; it returns the time before the change.
func restamp(t *testing.T, c *ControlClient, on bool) time.Time {
	t.Helper()
	time.Sleep(time.Second) // a stamp later than any before
	before := time.Now()
	if a, err := c.Do(ControlRequest{Op: OpDesktopHeartbeat}); err != nil || !a.OK {
		t.Fatalf("desktop heartbeat: %+v, %v", a, err)
	}
	if a, err := c.Do(ControlRequest{Op: OpRecordings, On: on}); err != nil || !a.OK {
		t.Fatalf("recordings %v: %+v, %v", on, a, err)
	}
	return before
}

// settle lets a republish run its course on the bubble's clock.
func settle() {
	time.Sleep(5 * slices.MaxDebounceWait)
	synctest.Wait()
}

func TestRuntime_HeartbeatRestampCopiesToRelayMailbox(t *testing.T) {
	bubble(t, func(t *testing.T) {
		e := runEndToEnd(t, "", nil)
		c := e.rig.dial()
		defer func() { _ = c.Close() }()
		before := restamp(t, c, true)
		at, _ := waitCopy(t, e.rig.fake, e.phone, before)
		// The phone still syncs its mailbox with the copy in it.
		if _, err := e.phone.Sync(); err != nil {
			t.Fatalf("a sync over the copy: %v", err)
		}
		// The copy carries the data zone's stamp: the next restamp moves it.
		next := restamp(t, c, false)
		if later, _ := waitCopy(t, e.rig.fake, e.phone, next); !later.After(at) {
			t.Fatalf("copy stamped %v after a restamp, was %v", later, at)
		}
	})
}

// The chat's open-timing hook keeps every call the publisher makes, the
// heartbeat's included; only a heartbeat that changed notifies the copier.
func TestRuntime_OnSavedKeepsTheChatsCall(t *testing.T) {
	type call struct {
		kind      slices.Kind
		unchanged bool
	}
	var chat []call
	notified := 0
	now := time.Now()
	stamp := func() time.Time { return now }
	saved := onSavedWith(func(k slices.Kind, _ string, _ time.Time, unchanged bool) {
		chat = append(chat, call{k, unchanged})
	}, stamp, func(time.Time) { notified++ })
	saved(slices.KindHeartbeat, "heartbeat", now, false)
	saved(slices.KindHeartbeat, "heartbeat", now, true)
	saved(slices.Kind("session_chat"), "s1", now, false)
	want := []call{{slices.KindHeartbeat, false}, {slices.KindHeartbeat, true}, {"session_chat", false}}
	if len(chat) != len(want) {
		t.Fatalf("chat calls %v, want %v", chat, want)
	}
	for i := range want {
		if chat[i] != want[i] {
			t.Fatalf("chat calls %v, want %v", chat, want)
		}
	}
	if notified != 1 {
		t.Fatalf("%d notifies, want 1 (the changed heartbeat)", notified)
	}
	// No chat: the copier still hears the restamp.
	notified = 0
	onSavedWith(nil, stamp, func(time.Time) { notified++ })(slices.KindHeartbeat, "heartbeat", now, false)
	if notified != 1 {
		t.Fatalf("%d notifies without a chat", notified)
	}
}

func TestRuntime_UnchangedHeartbeatDoesNotCopy(t *testing.T) {
	bubble(t, func(t *testing.T) {
		e := runEndToEnd(t, "", nil)
		c := e.rig.dial()
		defer func() { _ = c.Close() }()
		before := restamp(t, c, true)
		at, seq := waitCopy(t, e.rig.fake, e.phone, before)
		settle()
		// The switch set to what it is: the heartbeat is republished as it
		// is (unchanged), and the full diffs of the next minutes read it too.
		if a, err := c.Do(ControlRequest{Op: OpRecordings, On: true}); err != nil || !a.OK {
			t.Fatalf("recordings: %+v, %v", a, err)
		}
		time.Sleep(3 * time.Minute)
		synctest.Wait()
		got, gotSeq, ok := heartbeatCopy(t, e.rig.fake, e.phone)
		if !ok || !got.Equal(at) || gotSeq != seq {
			t.Fatalf("copy %v (seq %d) after an unchanged heartbeat, want %v (seq %d)", got, gotSeq, at, seq)
		}
	})
}

func TestRuntime_CopyFollowsTheSwitchToRelay(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r, _, c := startPairDesk(t, transport.KindCloudKit, holdUpkeep)
		_, phone := slotCode(t, r, c)
		r.fake.SetAccountState(account(phone, true))
		st := onRelayBy(t, r, phone, pairOverSlot(t, r, c, phone), switcher.OtherPoll)
		// The switch began a new epoch: the phone takes its keys from its
		// keybox in the relay data zone, as the app does.
		data := transport.DataZone(st.RelayDeviceID)
		before := restamp(t, c, true)
		waitCopy(t, r.fake, phone, before, func() {
			if _, _, err := phone.ReadKeybox(data); err != nil {
				t.Fatal(err)
			}
		})
	})
}

// The relay processor stays while relay is configured, but the copy does
// not ride the inactive side: a restamp on CloudKit writes nothing into the
// phone's relay mailbox. The phone holds no relay keys of the hub's yet (its
// keybox is on CloudKit), so the check is on the mailbox's writes, not on
// what opens.
func TestRuntime_NoCopyWhileCloudKitIsActive(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r, _, c := startPairDesk(t, transport.KindCloudKit, holdUpkeep)
		_, phone := slotCode(t, r, c)
		r.fake.SetAccountState(&relayv1.AccountState{})
		pairOverSlot(t, r, c, phone)
		settle()
		before := mailboxWrites(t, r.fake, phone)
		restamp(t, c, true)
		settle()
		restamp(t, c, false)
		settle()
		if s := r.rec.last(); s.Transport != string(transport.KindCloudKit) {
			t.Fatalf("the hub moved to %s: the test proves nothing", s.Transport)
		}
		if after := mailboxWrites(t, r.fake, phone); !maps.Equal(after, before) {
			t.Fatalf("the relay mailbox was written while CloudKit is active: %v, was %v", after, before)
		}
	})
}

// mailboxWrites is every record in ph's relay mailbox on fake by name, with
// its record seq.
func mailboxWrites(t *testing.T, fake *memfake.Fake, ph *hubtest.Phone) map[string]uint64 {
	t.Helper()
	b, err := fake.Changes(context.Background(), ph.Zone(), 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]uint64{}
	for _, rec := range b.Changed {
		out[rec.Name] = rec.RecordSeq
	}
	return out
}
