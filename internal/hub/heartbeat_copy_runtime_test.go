package hub

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/switcher"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/hub/wire"

	"watchtower/internal/hub/transport/relay"
	relayv1 "watchtower/internal/hub/transport/relay/relayv1"
)

// copyWait bounds a wait for the heartbeat copy on the bubble's clock: a
// restamp is published within slices.MaxDebounceWait, the copy follows.
const copyWait = time.Minute

// heartbeatCopy is the heartbeat copy in ph's relay mailbox on fake: its
// stamp and record seq (ok false when there is none).
func heartbeatCopy(t *testing.T, fake *memfake.Fake, ph *hubtest.Phone) (at time.Time, seq uint64, ok bool) {
	t.Helper()
	hb, seq, ok := copiedStamp(t, fake, ph)
	return hb.UpdatedAt.Time, seq, ok
}

// copiedStamp is heartbeatCopy with the whole payload.
func copiedStamp(t *testing.T, fake *memfake.Fake, ph *hubtest.Phone) (hb wire.HeartbeatStamp, seq uint64, ok bool) {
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
		if err := json.Unmarshal(f.Payload, &hb); err != nil {
			t.Fatal(err)
		}
		return hb, rec.RecordSeq, true
	}
	return wire.HeartbeatStamp{}, 0, false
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
	notified, refreshed := 0, 0
	refresh := func() { refreshed++ }
	now := time.Now()
	stamp := func() time.Time { return now }
	saved := onSavedWith(func(k slices.Kind, _ string, _ time.Time, unchanged bool) {
		chat = append(chat, call{k, unchanged})
	}, stamp, func(time.Time) { notified++ }, refresh)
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
	onSavedWith(nil, stamp, func(time.Time) { notified++ }, refresh)(slices.KindHeartbeat, "heartbeat", now, false)
	if notified != 1 {
		t.Fatalf("%d notifies without a chat", notified)
	}
	if refreshed != 0 {
		t.Fatalf("%d refreshes with no device_grant saved", refreshed)
	}
	// A device_grant that changed asks for the hint again, an unchanged one not.
	grant := onSavedWith(nil, stamp, func(time.Time) { notified++ }, refresh)
	grant(slices.KindDeviceGrant, "A", now, true)
	grant(slices.KindDeviceGrant, "A", now, false)
	if refreshed != 1 || notified != 1 {
		t.Fatalf("%d refreshes and %d notifies, want one refresh for the changed device_grant", refreshed, notified-1)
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

// fillRig is a hub whose data zone has three targets, with every save kept in
// order. The heartbeat copy is an upsert, so the mailbox alone shows only the
// last hint.
type fillRig struct {
	*memfake.Fake
	noHeartbeat atomic.Bool // the relay fails the heartbeat's own save
	noTargets   atomic.Bool // the targets' read fails after the count pass's
	reads       atomic.Int32

	mu    sync.Mutex
	saves []secure.Record
}

func (f *fillRig) configure(o *Options) {
	dial := o.newTransport
	o.newTransport = func(ctx context.Context, id identity.Identity, st *state.Store, zones []string) (transport.Transport, error) {
		tr, err := dial(ctx, id, st, zones)
		if err != nil {
			return nil, err
		}
		f.Fake = tr.(*memfake.Fake)
		return f, nil
	}
	o.Sources = func(*state.Store) []slices.Source { return []slices.Source{fillSource{f}} }
}

func (f *fillRig) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	for _, it := range items {
		if f.noHeartbeat.Load() && it.Record.WireName() == "heartbeat" {
			return nil, relay.ErrRelayInternal
		}
	}
	out, err := f.Fake.Save(ctx, items)
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, o := range out {
		if o.Saved {
			f.saves = append(f.saves, items[i].Record)
		}
	}
	return out, err
}

// fillSource is the rig's target source. The first read of the first fill is
// the count pass's.
type fillSource struct{ f *fillRig }

func (fillSource) Kind() slices.Kind { return "target" }

func (s fillSource) Items(context.Context) ([]slices.Item, error) {
	if n := s.f.reads.Add(1); n > 1 && s.f.noTargets.Load() {
		return nil, errors.New("targets unreadable")
	}
	var out []slices.Item
	for _, id := range []string{"T1", "T2", "T3"} {
		out = append(out, slices.Item{ID: id, Payload: []byte(`{"id":"` + id + `"}`)})
	}
	return out, nil
}

// sentHint is one heartbeat copy a phone was sent and how many saves the hub
// had made before it.
type sentHint struct {
	wire.HeartbeatStamp
	before int
}

// sent is every heartbeat copy sent to ph so far, oldest first, opened with
// the keys ph holds after it reads its keybox.
func (f *fillRig) sent(t *testing.T, ph *hubtest.Phone, data string) []sentHint {
	t.Helper()
	if _, _, err := ph.ReadKeybox(data); err != nil {
		t.Fatal(err)
	}
	var out []sentHint
	for i, rec := range f.saved() {
		if rec.Zone() != ph.Zone() {
			continue
		}
		fr, err := ph.Open(rec.WireName(), rec.Envelope())
		if err != nil {
			t.Fatalf("a mailbox record the phone cannot open: %v", err)
		}
		if fr.Kind != "heartbeat" {
			continue
		}
		h := sentHint{before: i}
		if err := json.Unmarshal(fr.Payload, &h.HeartbeatStamp); err != nil {
			t.Fatal(err)
		}
		out = append(out, h)
	}
	return out
}

func (f *fillRig) saved() []secure.Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]secure.Record(nil), f.saves...)
}

// waitReady waits for a copy to ph that says the zone is full, and returns
// every copy sent to ph up to it.
func (f *fillRig) waitReady(t *testing.T, ph *hubtest.Phone, data string) []sentHint {
	t.Helper()
	for deadline := time.Now().Add(copyWait); ; time.Sleep(100 * time.Millisecond) {
		got := f.sent(t, ph, data)
		for i, h := range got {
			if h.FirstLoad != nil && h.FirstLoad.Ready {
				return got[:i+1]
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no ready hint for the phone among %d copies", len(got))
		}
	}
}

// pairSecond links another phone with the running hub, over a new slot's
// zone.
func pairSecond(t *testing.T, r *rig, c *ControlClient) (nonce string, phone *hubtest.Phone) {
	t.Helper()
	r.fake.DropZone(transport.PairZone("slot1"))
	lp, _, _, phone := pairOverMemfake(t, r, c, r.rec.last().RelayDeviceID)
	return lp.Nonce, phone
}

// An empty hub's first phone gets the count while the zone fills, then the
// word that it is full, both under its own link.
func TestRuntime_FirstFillCopiesTheCountThenReady(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := &fillRig{}
		f.noTargets.Store(true) // the zone does not fill up before the count is out
		e := runFirstLink(t, f.configure)
		data := transport.DataZone(e.rig.rec.last().RelayDeviceID)
		settle()
		filling := f.sent(t, e.phone, data)
		if len(filling) == 0 {
			t.Fatal("no copy while the zone fills")
		}
		for _, h := range filling {
			if h.FirstLoad == nil || h.FirstLoad.Ready || h.FirstLoad.Link != e.nonce || h.FirstLoad.Epoch == 0 {
				t.Fatalf("hint %+v while the zone fills, want ready false for link %s", h.FirstLoad, e.nonce)
			}
		}
		if k := filling[len(filling)-1].FirstLoad.Kinds; k["target"] != 3 || k["heartbeat"] != 1 {
			t.Fatalf("kinds %v, want 3 targets and the heartbeat", k)
		}
		f.noTargets.Store(false)
		got := f.waitReady(t, e.phone, data)
		last := got[len(got)-1].FirstLoad
		if last.Link != e.nonce || last.Kinds["target"] != 3 || len(last.Missing) != 0 {
			t.Fatalf("ready hint %+v, want 3 targets, nothing missing, link %s", last, e.nonce)
		}
	})
}

// The count is taken while the heartbeat's own save is refused: with no
// heartbeat saved nothing is copied; its first save carries the count.
func TestRuntime_HeartbeatSaveFailedSendsNoHint(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := &fillRig{}
		f.noHeartbeat.Store(true)
		e := runFirstLink(t, f.configure)
		data := transport.DataZone(e.rig.rec.last().RelayDeviceID)
		settle()
		if f.reads.Load() == 0 {
			t.Fatal("the count was not taken: the test proves nothing")
		}
		if got := f.sent(t, e.phone, data); len(got) != 0 {
			t.Fatalf("%d copies with no heartbeat saved, first %+v", len(got), got[0])
		}
		f.noHeartbeat.Store(false)
		got := f.waitReady(t, e.phone, data)
		if k := got[0].FirstLoad; k == nil || k.Kinds["target"] != 3 {
			t.Fatalf("the first copy's hint %+v, want the count", k)
		}
	})
}

// A phone that links while the hub seals the zone anew must not be told it is
// full: the records there are still the old epoch's.
func TestRuntime_LinkRightAfterARotationIsNotReady(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := &fillRig{}
		e := runFirstLink(t, f.configure)
		data := transport.DataZone(e.rig.rec.last().RelayDeviceID)
		got := f.waitReady(t, e.phone, data)
		old := got[len(got)-1].FirstLoad.Epoch
		c := e.rig.dial()
		defer func() { _ = c.Close() }()
		_, b := pairSecond(t, e.rig, c)
		f.waitReady(t, b, data)
		settle()

		f.noTargets.Store(true) // the targets stay under the old epoch for now
		if a, err := c.Do(ControlRequest{Op: OpUnlink, Device: e.phone.ID().String()}); err != nil || !a.OK {
			t.Fatalf("unlink: %+v, %v", a, err)
		}
		nonce, third := pairSecond(t, e.rig, c)
		settle()
		hints := f.sent(t, third, data)
		if len(hints) == 0 {
			t.Fatal("no copy to the new phone")
		}
		for _, h := range hints {
			if h.FirstLoad == nil || h.FirstLoad.Ready || h.FirstLoad.Epoch != old+1 || h.FirstLoad.Link != nonce {
				t.Fatalf("hint %+v right after the rotation, want ready false in epoch %d for link %s", h.FirstLoad, old+1, nonce)
			}
		}

		f.noTargets.Store(false)
		hints = f.waitReady(t, third, data)
		ready := hints[len(hints)-1]
		if ready.FirstLoad.Epoch != old+1 || ready.FirstLoad.Kinds["target"] != 3 {
			t.Fatalf("ready hint %+v, want epoch %d and 3 targets", ready.FirstLoad, old+1)
		}
		resealed := map[string]bool{}
		for _, rec := range f.saved()[:ready.before] {
			if rec.Zone() != data || strings.HasPrefix(rec.WireName(), "keybox-") {
				continue
			}
			h, err := secure.ParseHeader(rec.Envelope())
			if err != nil {
				t.Fatal(err)
			}
			if h.Epoch == old+1 {
				resealed[rec.WireName()] = true
			}
		}
		live := 0
		for _, name := range liveRecords(t, e.rig.fake, data) {
			if strings.HasPrefix(name, "keybox-") {
				continue
			}
			live++
			if !resealed[name] {
				t.Errorf("record %s was not under the new epoch when the hint said ready", name)
			}
		}
		if live < 4 { // the heartbeat and three targets
			t.Fatalf("%d live records, want at least 4", live)
		}
	})
}

// A second phone links to a hub whose zone is full: its saved device_grant
// asks for the hint, with no heartbeat restamp to wait for.
func TestRuntime_SecondPhoneGetsTheHintAtOnce(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := &fillRig{}
		e := runFirstLink(t, f.configure)
		data := transport.DataZone(e.rig.rec.last().RelayDeviceID)
		f.waitReady(t, e.phone, data)
		settle()
		before := f.sent(t, e.phone, data)
		stamp := before[len(before)-1].UpdatedAt
		c := e.rig.dial()
		defer func() { _ = c.Close() }()
		nonce, second := pairSecond(t, e.rig, c)
		got := f.waitReady(t, second, data)
		first := got[0]
		if !first.FirstLoad.Ready || first.FirstLoad.Link != nonce || !first.UpdatedAt.Equal(stamp.Time) {
			t.Fatalf("first copy %+v (hint %+v), want ready under link %s with the last saved stamp %v",
				first.UpdatedAt, first.FirstLoad, nonce, stamp)
		}
	})
}

// An unreadable hint does not hold the stamp back: every phone gets it bare,
// and the copy is an error the copier tries again.
func TestRuntime_CopyWithAnUnreadableHintSendsTheStamp(t *testing.T) {
	w := newRotWorld(t)
	ph := w.link(false)
	broken, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := broken.Close(); err != nil {
		t.Fatal(err)
	}
	h := &hubRuntime{st: w.st, kr: w.kr, tr: w.tr, proc: w.proc,
		pub: slices.NewPublisher(slices.Config{Store: broken, Transport: w.tr, Clock: w.clock})}
	at := time.Unix(1_800_000_000, 0)
	res, err := h.copyHeartbeat(context.Background(), at, nil)
	if err == nil || !res.NoHint || res.Written != 1 || len(res.Failed) != 0 {
		t.Fatalf("copy: %+v, %v; want one bare stamp, NoHint and the error", res, err)
	}
	if got, _, ok := heartbeatCopy(t, w.tr, ph); !ok || !got.Equal(at) {
		t.Fatalf("the phone's copy: %v (found: %v), want %v", got, ok, at)
	}
}

// A rotation and a new link that land once the copy has begun: the hint of the
// zone as it was must not tell the new phone that its zone is full.
func TestRuntime_CopyReadsTheHintAfterThePhones(t *testing.T) {
	w := newRotWorld(t)
	w.link(false)
	w.cycle()
	tr := &hookedRelay{Fake: w.tr}
	h := &hubRuntime{st: w.st, kr: w.kr, tr: w.tr, pub: w.pub, proc: w.processorOn(tr, nil)}
	fill, err := w.pub.FirstLoad()
	if err != nil || !fill.Ready {
		t.Fatalf("the zone is not full: %+v, %v", fill, err)
	}
	var late *hubtest.Phone
	tr.onKind = func() { // the copy's transport check, before it lists the phones
		if err := w.kr.Rotate(identity.ReasonManual); err != nil {
			t.Error(err)
		}
		late = w.link(false)
	}
	if res, err := h.copyHeartbeat(context.Background(), time.Unix(1_800_000_000, 0), nil); err != nil || res.Written == 0 || late == nil {
		t.Fatalf("copy: %+v, %v (linked: %v)", res, err, late != nil)
	}
	hb, _, ok := copiedStamp(t, w.tr, late)
	if !ok || hb.FirstLoad == nil || hb.FirstLoad.Ready || hb.FirstLoad.Epoch != fill.Epoch+1 {
		t.Fatalf("the new phone's hint %+v (copied: %v), want ready false in epoch %d", hb.FirstLoad, ok, fill.Epoch+1)
	}
}

// processorOn is newProcessor's on tr, with held as its Config.HeldEpoch.
func (w *rotWorld) processorOn(tr transport.Transport, held func(string) (uint32, bool, error)) *actions.Processor {
	h := &hubRuntime{st: w.st, kr: w.kr}
	return actions.NewProcessor(actions.Config{
		Store: w.st, Transport: tr, Sealer: secure.NewSealer(w.kr), Opener: secure.NewOpener(w.kr, w.kr),
		Keys: w.kr, Dispatcher: w.disp, HubRelayID: rotHubRelay, Clock: w.clock, EpochFor: h.phoneEpoch, HeldEpoch: held,
	})
}

// hookedRelay is the memfake with a hook run once, inside the next Kind or
// before the next Save, and a zone whose saves fail.
type hookedRelay struct {
	*memfake.Fake
	onKind, onSave func()
	failZone       string
	saves          int
}

func (r *hookedRelay) Kind() transport.Kind {
	if f := r.onKind; f != nil {
		r.onKind = nil
		f()
	}
	return r.Fake.Kind()
}

func (r *hookedRelay) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	r.saves++
	if f := r.onSave; f != nil {
		r.onSave = nil
		f()
	}
	if items[0].Record.Zone() == r.failZone {
		return nil, transport.ErrUnavailable
	}
	return r.Fake.Save(ctx, items)
}

// gateRig is a relay hub with two phones, its copier running on the test's
// retry timer, and the admission gate the test holds and releases.
type gateRig struct {
	*rotWorld
	h     *hubRuntime
	tr    *hookedRelay
	a, b  *hubtest.Phone
	unack atomic.Bool // b's epoch is not confirmed
	timer *copyRig
}

func newGateRig(t *testing.T) *gateRig {
	g := &gateRig{rotWorld: newRotWorld(t), timer: newCopyRig()}
	g.tr = &hookedRelay{Fake: g.rotWorld.tr}
	g.a, g.b = g.link(false), g.link(false)
	g.h = &hubRuntime{sup: &supervisor{}, st: g.st, kr: g.kr, tr: g.tr, pub: g.pub}
	g.h.proc = g.processorOn(g.tr, func(id string) (uint32, bool, error) {
		return g.epoch(), !g.unack.Load() || !strings.EqualFold(id, g.b.ID().String()), nil
	})
	g.h.copier = NewHeartbeatCopier(g.h.copyHeartbeat)
	g.h.copier.after = g.timer.after
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.h.copier.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return g
}

// wantCopies checks that both phones hold a copy with stamp at and the hint
// as it is now.
func (g *gateRig) wantCopies(t *testing.T, at time.Time) {
	t.Helper()
	fill, err := g.pub.FirstLoad()
	if err != nil {
		t.Fatal(err)
	}
	for _, ph := range []*hubtest.Phone{g.a, g.b} {
		hb, _, ok := copiedStamp(t, g.rotWorld.tr, ph)
		if !ok || !hb.UpdatedAt.Equal(at) || hb.FirstLoad == nil || hb.FirstLoad.Ready != fill.Ready ||
			!maps.Equal(hb.FirstLoad.Kinds, firstLoadHint(fill).Kinds) {
			t.Fatalf("phone %s: copy %+v (found: %v, hint %+v), want stamp %v and the hint %+v", ph.ID(), hb, ok, hb.FirstLoad, at, fill)
		}
	}
}

// A phone's retry falls into a hold of the gate and writes nothing; the
// release asks for one copy to every phone.
func TestRuntime_GateReleaseCopiesWhatTheHoldSwallowed(t *testing.T) {
	for _, missed := range []string{"skipped", "failed"} {
		t.Run(missed, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				g := newGateRig(t)
				if missed == "skipped" {
					g.unack.Store(true)
				} else {
					g.tr.failZone = g.b.Zone()
				}
				at := time.Unix(1_800_000_000, 0)
				g.h.copier.Notify(at)
				synctest.Wait()
				if !g.timer.waiting() {
					t.Fatal("no retry is waiting for the phone that missed its copy")
				}
				g.cycle() // the zone is full now: the hint moved
				g.h.setPaying(false)
				g.unack.Store(false)
				g.tr.failZone = ""
				before := g.tr.saves
				g.timer.fire(t)
				if g.tr.saves != before {
					t.Fatal("a copy was written while the gate held")
				}
				g.h.setPaying(true)
				synctest.Wait()
				if n := g.tr.saves - before; n != 2 {
					t.Fatalf("%d copies after the release, want one to each phone", n)
				}
				g.wantCopies(t, at)
			})
		})
	}
}

// pauseWaits reports whether a goroutine of stacks is in Processor.PauseFor and
// waits there for the running passes, so its hold is set.
func pauseWaits(stacks string) bool {
	for g := range strings.SplitSeq(stacks, "\n\n") {
		if strings.Contains(g, "(*Processor).PauseFor(") && strings.Contains(g, "[sync.RWMutex.Lock") {
			return true
		}
	}
	return false
}

// The gate holds while a copy to two phones is at the first: the second gets
// its copy after the release.
func TestRuntime_GateHeldMidCopyThenReleased(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateRig(t)
		held := make(chan struct{})
		g.tr.onSave = func() {
			go func() {
				defer close(held)
				g.h.setPaying(false)
			}()
			// The hold is set and waits for this copy (a mutex wait, which
			// synctest.Wait does not see). PauseFor alone on a stack is too
			// early: it may not have set the hold yet.
			for buf := make([]byte, 1<<20); !pauseWaits(string(buf[:runtime.Stack(buf, true)])); {
				runtime.Gosched()
			}
		}
		at := time.Unix(1_800_000_000, 0)
		g.h.copier.Notify(at)
		<-held
		synctest.Wait()
		if g.tr.saves != 1 {
			t.Fatalf("%d copies before the hold, want 1: the test proves nothing", g.tr.saves)
		}
		g.h.setPaying(true)
		synctest.Wait()
		g.wantCopies(t, at)
	})
}

// A release with no heartbeat saved yet has nothing to copy.
func TestRuntime_GateReleaseWithNothingSavedCopiesNothing(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newGateRig(t)
		g.h.setPaying(false)
		g.h.setPaying(true)
		synctest.Wait()
		if g.tr.saves != 0 {
			t.Fatalf("%d copies with no heartbeat saved", g.tr.saves)
		}
	})
}
