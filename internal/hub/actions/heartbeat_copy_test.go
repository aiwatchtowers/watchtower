package actions

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/hub/wire"
)

// saveLog is the memfake with every save recorded and the saves into one
// zone failing (failZone, "" = none) with failErr (nil = ErrUnavailable).
// after, when set, runs after each save.
type saveLog struct {
	*memfake.Fake
	saves    []transport.SaveItem
	failZone string
	failErr  error
	after    func()
	block    bool // each save waits for its context to end
}

func (s *saveLog) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	s.saves = append(s.saves, items...)
	if s.after != nil {
		defer s.after()
	}
	if s.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	for _, it := range items {
		if it.Record.Zone() == s.failZone {
			if s.failErr != nil {
				return nil, s.failErr
			}
			return nil, transport.ErrUnavailable
		}
	}
	return s.Fake.Save(ctx, items)
}

// copyAll is a copy without a hint to every phone, its counts and error.
func copyAll(ctx context.Context, w *world, at time.Time) (written, failed int, err error) {
	res, err := w.proc.CopyHeartbeat(ctx, at, nil, nil)
	return res.Written, len(res.Failed), err
}

// heartbeatCopies opens the heartbeat copies in ph's mailbox.
func heartbeatCopies(t *testing.T, w *world, ph *hubtest.Phone) []wire.HeartbeatStamp {
	t.Helper()
	b, err := w.fake.Changes(w.ctx, ph.Zone(), 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []wire.HeartbeatStamp
	for _, rec := range b.Changed {
		f, err := ph.Open(rec.Name, rec.Envelope)
		if err != nil || f.Kind != "heartbeat" {
			continue
		}
		var hb wire.HeartbeatStamp
		if err := json.Unmarshal(f.Payload, &hb); err != nil {
			t.Fatal(err)
		}
		out = append(out, hb)
	}
	return out
}

func TestCopyHeartbeat_SealsOneUpsertPerRelayMailbox(t *testing.T) {
	w := newWorld(t, transport.KindRelay)
	other := w.addPhone()
	log := &saveLog{Fake: w.fake}
	w.use(log)
	at := time.Date(2026, 12, 9, 8, 30, 0, 0, time.UTC)
	written, failed, err := copyAll(w.ctx, w, at)
	if err != nil || written != 2 || failed != 0 {
		t.Fatalf("copy: written %d failed %d err %v", written, failed, err)
	}
	if len(log.saves) != 2 {
		t.Fatalf("%d saves, want one per phone", len(log.saves))
	}
	name, err := w.sealer.WireName(secure.ZoneRelay, "heartbeat")
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range log.saves {
		if it.Expect.Mode != transport.ExpectNone || it.Record.WireName() != name {
			t.Fatalf("save %s under %+v, want %s as an upsert", it.Record.WireName(), it.Expect, name)
		}
	}
	for _, ph := range []*hubtest.Phone{w.phone, other} {
		got := heartbeatCopies(t, w, ph)
		if len(got) != 1 || !got[0].UpdatedAt.Equal(at) {
			t.Fatalf("phone %s holds %+v, want one copy of %v", ph.ID(), got, at)
		}
	}
	// The next restamp overwrites the copy: still one record per mailbox.
	later := at.Add(15 * time.Minute)
	if _, _, err := copyAll(w.ctx, w, later); err != nil {
		t.Fatal(err)
	}
	if got := heartbeatCopies(t, w, w.phone); len(got) != 1 || !got[0].UpdatedAt.Equal(later) {
		t.Fatalf("after a restamp: %+v, want one copy of %v", got, later)
	}
}

func TestCopyHeartbeat_SkipsCloudKitAndShared(t *testing.T) {
	for _, k := range []transport.Kind{transport.KindCloudKit, kindShared} {
		t.Run(string(k), func(t *testing.T) {
			w := newWorld(t, k)
			w.addPhone()
			log := &saveLog{Fake: w.fake}
			w.use(log)
			written, failed, err := copyAll(w.ctx, w, time.Now())
			if err != nil || written != 0 || failed != 0 || len(log.saves) != 0 {
				t.Fatalf("on %s: written %d failed %d err %v, %d saves", k, written, failed, err, len(log.saves))
			}
		})
	}
}

func TestHeartbeatCopy_OnePhoneFailsOthersWritten(t *testing.T) {
	w := newWorld(t, transport.KindRelay)
	other := w.addPhone()
	log := &saveLog{Fake: w.fake, failZone: other.Zone()}
	w.use(log)
	at := time.Date(2026, 12, 9, 8, 30, 0, 0, time.UTC)
	written, failed, err := copyAll(w.ctx, w, at)
	if written != 1 || failed != 1 {
		t.Fatalf("written %d failed %d, want 1 and 1", written, failed)
	}
	if !errors.Is(err, transport.ErrUnavailable) {
		t.Fatalf("err %v, want the failed save's", err)
	}
	if got := heartbeatCopies(t, w, w.phone); len(got) != 1 || !got[0].UpdatedAt.Equal(at) {
		t.Fatalf("phone A holds %+v, want its copy", got)
	}
	if got := heartbeatCopies(t, w, other); len(got) != 0 {
		t.Fatalf("phone B holds %+v after a failed save", got)
	}
}

// A paused processor (no paying phone, or the transport switch) writes no
// copy, as it writes nothing else.
func TestCopyHeartbeat_PausedWritesNothing(t *testing.T) {
	w := newWorld(t, transport.KindRelay)
	log := &saveLog{Fake: w.fake}
	w.use(log)
	w.proc.SetPaused(true)
	written, failed, err := copyAll(w.ctx, w, time.Now())
	if err != nil || written != 0 || failed != 0 || len(log.saves) != 0 {
		t.Fatalf("paused: written %d failed %d err %v, %d saves", written, failed, err, len(log.saves))
	}
}

// A relay processor that is not the active one (the hub moved to iCloud
// between the runtime's check and the copy) writes nothing: the copy
// checks under the pass lock, as a pass does.
func TestCopyHeartbeat_StandbyWritesNothing(t *testing.T) {
	w := switchedWorld(t, transport.KindRelay, transport.KindCloudKit, "")
	log := &saveLog{Fake: w.fake}
	w.use(log)
	written, failed, err := copyAll(w.ctx, w, time.Now())
	if err != nil || written != 0 || failed != 0 || len(log.saves) != 0 {
		t.Fatalf("on standby: written %d failed %d err %v, %d saves", written, failed, err, len(log.saves))
	}
}

// A copy refused with ENTITLEMENT_INACTIVE is reported to the switcher as a
// queued mailbox write's is (sim rule 16), on the refusal or the save error.
func TestCopyHeartbeat_EntitlementRefusalGoesToTheSwitcher(t *testing.T) {
	w := relayWorld(t)
	sw := w.proc.cfg.Switch.(*fakeSwitch)
	other := w.addPhone()
	log := &saveLog{Fake: w.fake, failZone: other.Zone(), failErr: transport.ErrEntitlementInactive}
	w.use(log)
	written, failed, err := copyAll(w.ctx, w, time.Now())
	if written != 1 || failed != 1 || !errors.Is(err, transport.ErrEntitlementInactive) {
		t.Fatalf("written %d failed %d err %v", written, failed, err)
	}
	if len(sw.inactive) != 1 || sw.inactive[0] != other.ID().String() {
		t.Fatalf("reported %v, want only %s", sw.inactive, other.ID())
	}
}

// A pause asked for during the batch (a switch's PauseFor, which waits on
// the pass lock) stops it before the next phone: the copy is a pass's write
// as PauseFor sees it.
func TestCopyHeartbeat_PauseMidBatchStopsTheBatch(t *testing.T) {
	w := newWorld(t, transport.KindRelay)
	w.addPhone()
	w.addPhone()
	log := &saveLog{Fake: w.fake}
	// PauseFor's first step; its wait on the pass lock would block here.
	log.after = func() { w.proc.paused.Store(true) }
	w.use(log)
	written, failed, err := copyAll(w.ctx, w, time.Now())
	if err != nil || written != 1 || failed != 0 || len(log.saves) != 1 {
		t.Fatalf("paused mid-batch: written %d failed %d err %v, %d saves", written, failed, err, len(log.saves))
	}
}

// A phone whose acked epoch left retention while the current epoch holds
// relay keys for it is not known to hold the epoch its copy would be sealed
// in: its copy is skipped (an old Kit would wait on it as epochKeysPending
// and hold its mailbox), not counted as failed. Once it acks the current
// epoch it gets copies again.
func TestCopyHeartbeat_SkipsAPhoneNotKnownToHoldTheEpoch(t *testing.T) {
	w := relayWorld(t)
	if _, err := w.phone.AckEpoch(1); err != nil {
		t.Fatal(err)
	}
	w.settle()
	if err := w.keys.Rotate(identity.ReasonManual); err != nil { // epoch 2, keys for the offer
		t.Fatal(err)
	}
	log := &saveLog{Fake: w.fake}
	w.use(log)
	if written, failed, err := copyAll(w.ctx, w, time.Now()); err != nil || written != 1 || failed != 0 {
		t.Fatalf("acked epoch retained: written %d failed %d err %v", written, failed, err)
	}
	w.advance(identity.PreviousEpochGrace)
	log.saves = nil
	written, failed, err := copyAll(w.ctx, w, time.Now())
	if err != nil || written != 0 || failed != 0 || len(log.saves) != 0 {
		t.Fatalf("acked epoch gone: written %d failed %d err %v, %d saves", written, failed, err, len(log.saves))
	}
	// The phone reads epoch 2's keybox, then acks it.
	kk, err := w.keys.KeyboxKeysFor(w.phone.ID())
	if err != nil {
		t.Fatal(err)
	}
	if err := w.phone.Keep(kk); err != nil {
		t.Fatal(err)
	}
	if _, err := w.phone.AckEpoch(2); err != nil {
		t.Fatal(err)
	}
	w.settle()
	if d := w.device(w.phone); d.AckedEpoch != 2 {
		t.Fatalf("acked %d, want 2", d.AckedEpoch)
	}
	if written, failed, err := copyAll(w.ctx, w, time.Now()); err != nil || written != 1 || failed != 0 {
		t.Fatalf("acked the current epoch: written %d failed %d err %v", written, failed, err)
	}
}

// sealedEpoch is the epoch in a relay record's envelope header.
func sealedEpoch(t *testing.T, it transport.SaveItem) uint32 {
	t.Helper()
	var epoch uint32
	stop := errors.New("header read")
	_, _, err := secure.OpenSymmetric(it.Record.Envelope(), []secure.EnvelopeClass{secure.ClassRelayToPhone},
		secure.Context{Zone: secure.ZoneRelay, WireName: it.Record.WireName()}, nil,
		func(h secure.Header) ([]byte, error) { epoch = h.Epoch; return nil, stop })
	if !errors.Is(err, stop) {
		t.Fatalf("reading the header: %v", err)
	}
	return epoch
}

// The copy is sealed in exactly the epoch HeldEpoch approved, never in one
// another lookup picks (EpochFor names the current one here); an approved
// epoch that can no longer seal (left retention in between) skips the
// phone rather than falling back to the current epoch.
func TestCopyHeartbeat_SealsInTheApprovedEpochOnly(t *testing.T) {
	w := relayWorld(t)
	if err := w.keys.Rotate(identity.ReasonManual); err != nil { // epoch 2
		t.Fatal(err)
	}
	w.proc.cfg.EpochFor = func(string) (uint32, error) { return 0, nil }
	w.proc.cfg.HeldEpoch = func(string) (uint32, bool, error) { return 1, true, nil }
	log := &saveLog{Fake: w.fake}
	w.use(log)
	if written, failed, err := copyAll(w.ctx, w, time.Now()); err != nil || written != 1 || failed != 0 {
		t.Fatalf("approved epoch retained: written %d failed %d err %v", written, failed, err)
	}
	if len(log.saves) != 1 || sealedEpoch(t, log.saves[0]) != 1 {
		t.Fatalf("saves %d, want one sealed in epoch 1", len(log.saves))
	}
	w.advance(identity.PreviousEpochGrace) // epoch 1 leaves retention after the approval
	log.saves = nil
	written, failed, err := copyAll(w.ctx, w, time.Now())
	if err != nil || written != 0 || failed != 0 || len(log.saves) != 0 {
		t.Fatalf("approved epoch gone: written %d failed %d err %v, %d saves", written, failed, err, len(log.saves))
	}
}

// A save that never answers is cut at HeartbeatCopyWriteTimeout (the copy
// holds the pass lock): the copy returns the deadline as a failure once it
// passes. Fake time: without the cap the bubble deadlocks and the test fails.
func TestCopyHeartbeat_SaveIsCutAtTheWriteTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := relayWorld(t)
		w.use(&saveLog{Fake: w.fake, block: true})
		start := time.Now()
		written, failed, err := copyAll(context.Background(), w, start)
		if !errors.Is(err, context.DeadlineExceeded) || written != 0 || failed != 1 {
			t.Fatalf("written %d failed %d err %v, want the deadline", written, failed, err)
		}
		if took := time.Since(start); took != HeartbeatCopyWriteTimeout {
			t.Fatalf("returned after %v, want %v", took, HeartbeatCopyWriteTimeout)
		}
	})
}

// Each phone's copy names that phone's own link, whatever link the hint
// carries: a phone that linked again must not take the hint of its old link.
func TestCopyHeartbeat_HintCarriesEachPhonesLink(t *testing.T) {
	w := newWorld(t, transport.KindRelay)
	other := w.addPhone()
	hint := &wire.FirstLoad{Link: "ignored", Epoch: 1, Kinds: map[string]int{"workbench": 3}, Missing: []string{"calendar_event"}}
	res, err := w.proc.CopyHeartbeat(w.ctx, time.Unix(1_800_000_000, 0), func() (*wire.FirstLoad, error) { return hint, nil }, nil)
	if err != nil || res.Written != 2 || res.NoHint {
		t.Fatalf("copy: %+v, %v", res, err)
	}
	for _, ph := range []*hubtest.Phone{w.phone, other} {
		got := heartbeatCopies(t, w, ph)
		if len(got) != 1 || got[0].FirstLoad == nil {
			t.Fatalf("phone %s holds %+v, want one copy with a hint", ph.ID(), got)
		}
		want := *hint
		want.Link = w.device(ph).LinkNonce
		if want.Link == "" || !reflect.DeepEqual(*got[0].FirstLoad, want) {
			t.Fatalf("phone %s: hint %+v, want %+v", ph.ID(), *got[0].FirstLoad, want)
		}
	}
	if hint.Link != "ignored" {
		t.Fatalf("the caller's hint was changed: %+v", hint)
	}
	// A mailbox with no link nonce gets the stamp alone. (Checked on the stamp:
	// the keyring seals no record for a phone without a link nonce.)
	if st := copyStamp(mailbox{}, time.Unix(1_800_000_000, 0), hint); st.FirstLoad != nil {
		t.Fatalf("stamp without a link nonce carries %+v", *st.FirstLoad)
	}
}

// A phone whose epoch is not confirmed is named in Skipped, so the copier
// can try it again; it is no failure.
func TestCopyHeartbeat_CountsASkippedPhone(t *testing.T) {
	w := relayWorld(t)
	other := w.addPhone()
	w.proc.cfg.HeldEpoch = func(id string) (uint32, bool, error) { return 1, id != other.ID().String(), nil }
	res, err := w.proc.CopyHeartbeat(w.ctx, time.Now(), nil, nil)
	if err != nil || res.Written != 1 || len(res.Failed) != 0 || !slices.Equal(res.Skipped, []string{other.ID().String()}) {
		t.Fatalf("copy: %+v, %v, want one written and %s skipped", res, err, other.ID())
	}
}

// only names the phones to copy to; one that is no longer linked is neither
// written, skipped nor failed.
func TestCopyHeartbeat_OnlyTheNamedPhones(t *testing.T) {
	w := newWorld(t, transport.KindRelay)
	other := w.addPhone()
	log := &saveLog{Fake: w.fake, failZone: other.Zone()}
	w.use(log)
	res, err := w.proc.CopyHeartbeat(w.ctx, time.Now(), nil, []string{other.ID().String(), "unlinked"})
	if !errors.Is(err, transport.ErrUnavailable) || res.Written != 0 || len(res.Skipped) != 0 ||
		!slices.Equal(res.Failed, []string{other.ID().String()}) {
		t.Fatalf("copy: %+v, %v, want only %s failed", res, err, other.ID())
	}
	if len(log.saves) != 1 || log.saves[0].Record.Zone() != other.Zone() {
		t.Fatalf("%d saves, want one into the named phone's mailbox", len(log.saves))
	}
	log.failZone = ""
	if res, err := w.proc.CopyHeartbeat(w.ctx, time.Now(), nil, []string{"unlinked"}); err != nil ||
		res.Written != 0 || len(res.Skipped) != 0 || len(res.Failed) != 0 || len(log.saves) != 1 {
		t.Fatalf("only an unlinked phone: %+v, %v, %d saves", res, err, len(log.saves))
	}
}

// The hint is read once, for every phone, and not at all by a copy that does
// nothing.
func TestCopyHeartbeat_ReadsTheHintOnlyWhenItCopies(t *testing.T) {
	relay := func(t *testing.T) *world { return newWorld(t, transport.KindRelay) }
	for _, c := range []struct {
		name  string
		world func(t *testing.T) *world
		reads int
	}{
		{"two phones", func(t *testing.T) *world { w := relay(t); w.addPhone(); return w }, 1},
		{"paused", func(t *testing.T) *world { w := relay(t); w.proc.SetPaused(true); return w }, 0},
		{"standby", func(t *testing.T) *world {
			return switchedWorld(t, transport.KindRelay, transport.KindCloudKit, "")
		}, 0},
		{"cloudkit", func(t *testing.T) *world { return newWorld(t, transport.KindCloudKit) }, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, reads := c.world(t), 0
			_, err := w.proc.CopyHeartbeat(w.ctx, time.Now(), func() (*wire.FirstLoad, error) {
				reads++
				return nil, nil
			}, nil)
			if err != nil || reads != c.reads {
				t.Fatalf("%d reads of the hint, %v; want %d", reads, err, c.reads)
			}
		})
	}
}
