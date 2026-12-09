package actions

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/hub/wire"
)

// saveLog is the memfake with every save recorded and the saves into one
// zone failing (failZone, "" = none).
type saveLog struct {
	*memfake.Fake
	saves    []transport.SaveItem
	failZone string
}

func (s *saveLog) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	s.saves = append(s.saves, items...)
	for _, it := range items {
		if it.Record.Zone() == s.failZone {
			return nil, transport.ErrUnavailable
		}
	}
	return s.Fake.Save(ctx, items)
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
	written, failed, err := w.proc.CopyHeartbeat(w.ctx, at)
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
	if _, _, err := w.proc.CopyHeartbeat(w.ctx, later); err != nil {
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
			written, failed, err := w.proc.CopyHeartbeat(w.ctx, time.Now())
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
	written, failed, err := w.proc.CopyHeartbeat(w.ctx, at)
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
	written, failed, err := w.proc.CopyHeartbeat(w.ctx, time.Now())
	if err != nil || written != 0 || failed != 0 || len(log.saves) != 0 {
		t.Fatalf("paused: written %d failed %d err %v, %d saves", written, failed, err, len(log.saves))
	}
}
