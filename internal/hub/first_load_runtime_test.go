package hub

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/identity"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
)

// kindsRig is a fillRig with several kinds in the data zone. The kinds of
// held are counted by the first fill, then their reads wait for release.
// Its transport refuses a record over recordCap, that record only.
type kindsRig struct {
	fillRig
	items   map[hubslices.Kind][]hubslices.Item
	counted map[hubslices.Kind]bool // kinds read once; under mu
	held    []hubslices.Kind
	release chan struct{} // closed: the held kinds are read
	waiting atomic.Int32  // reads of a held kind that waited
	refused atomic.Int32  // records over recordCap
}

// recordCap is the rig relay's cap on one record's envelope, below the
// sealer's own so that the relay is who refuses.
const recordCap = 64 << 10

// bigPayload does not fit recordCap once sealed.
var bigPayload = []byte(`{"text":"` + strings.Repeat("a", recordCap) + `"}`)

func (k *kindsRig) configure(o *Options) {
	k.fillRig.configure(o)
	dial := o.newTransport
	o.newTransport = func(ctx context.Context, id identity.Identity, st *state.Store, zones []string) (transport.Transport, error) {
		if _, err := dial(ctx, id, st, zones); err != nil {
			return nil, err
		}
		return k, nil
	}
	o.Sources = func(*state.Store) []hubslices.Source {
		var out []hubslices.Source
		for _, kind := range hubslices.AllKinds {
			if _, ok := k.items[kind]; ok {
				out = append(out, heldSource{k, kind})
			}
		}
		return out
	}
}

func (k *kindsRig) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	out := make([]transport.Outcome, len(items))
	var sent []transport.SaveItem
	var at []int
	for i, it := range items {
		if n := len(it.Record.Envelope()); n > recordCap {
			k.refused.Add(1)
			out[i].Refused = fmt.Errorf("a record of %d bytes: %w", n, transport.ErrRecordTooLarge)
			continue
		}
		sent, at = append(sent, it), append(at, i)
	}
	if len(sent) == 0 {
		return out, nil
	}
	saved, err := k.fillRig.Save(ctx, sent)
	if err != nil {
		return nil, err
	}
	for i, o := range saved {
		out[at[i]] = o
	}
	return out, nil
}

// heldSource is one kind's source.
type heldSource struct {
	k    *kindsRig
	kind hubslices.Kind
}

func (s heldSource) Kind() hubslices.Kind { return s.kind }

func (s heldSource) Items(ctx context.Context) ([]hubslices.Item, error) {
	k := s.k
	k.mu.Lock()
	first := !k.counted[s.kind] // the first read of the first fill is the count pass's
	k.counted[s.kind] = true
	k.mu.Unlock()
	if !first && slices.Contains(k.held, s.kind) {
		k.waiting.Add(1)
		select {
		case <-k.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return k.items[s.kind], nil
}

// zoneIDs is the plain name of every record the phone opens in the data zone,
// the hub's own heartbeat and grants left out.
func zoneIDs(t *testing.T, ph *hubtest.Phone, data string) []string {
	t.Helper()
	recs, err := ph.OpenData(data)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range recs {
		if r.Frame.ID == string(hubslices.KindHeartbeat) || strings.HasPrefix(r.Frame.ID, string(hubslices.KindDeviceGrant)) {
			continue
		}
		out = append(out, r.Frame.ID)
	}
	slices.Sort(out)
	return out
}

// newKindsRig has two records of each kind.
func newKindsRig(kinds ...hubslices.Kind) *kindsRig {
	k := &kindsRig{items: map[hubslices.Kind][]hubslices.Item{}, counted: map[hubslices.Kind]bool{}, release: make(chan struct{})}
	for _, kind := range kinds {
		for _, id := range []string{"1", "2"} {
			k.items[kind] = append(k.items[kind], hubslices.Item{ID: id, Payload: []byte(`{"id":"` + id + `"}`)})
		}
	}
	return k
}

// sentAfter is the copies among sent made after the hub's first n saves.
func sentAfter(sent []sentHint, n int) []sentHint {
	return slices.DeleteFunc(sent, func(h sentHint) bool { return h.before < n })
}

// wantHint checks a copy's hint; kinds are the rig's own (nil = no count).
func wantHint(t *testing.T, h sentHint, link string, ready bool, kinds map[string]int) {
	t.Helper()
	f := h.FirstLoad
	if f == nil || f.Link != link || f.Ready != ready || f.Epoch == 0 || len(f.Missing) != 0 {
		t.Fatalf("hint %+v, want ready %v for link %s and nothing missing", f, ready, link)
	}
	if kinds == nil {
		if f.Kinds != nil {
			t.Fatalf("kinds %v, want no count", f.Kinds)
		}
		return
	}
	got := maps.Clone(f.Kinds)
	delete(got, string(hubslices.KindHeartbeat))
	if !maps.Equal(got, kinds) {
		t.Fatalf("kinds %v, want %v", got, kinds)
	}
}

// The hub closes with half the kinds in the zone. The next one has nothing to
// count from (its zone is not empty any more), so it says only that the zone
// is not full, then that it is, once the other half is there.
func TestRuntime_FirstLoad_RestartMidFill(t *testing.T) {
	bubble(t, func(t *testing.T) {
		k := newKindsRig("target", "track", "workbench", "terminal_session")
		k.held = []hubslices.Kind{"workbench", "terminal_session"}
		e := runEndToEnd(t, "", k.configure)
		data := transport.DataZone(e.rig.rec.last().RelayDeviceID)
		want := map[string]int{"target": 2, "track": 2, "workbench": 2, "terminal_session": 2}

		settle()
		if k.waiting.Load() == 0 {
			t.Fatal("the fill never reached the held kinds: the test proves nothing")
		}
		got := k.sent(t, e.phone, data)
		if len(got) == 0 {
			t.Fatal("no copy before the restart")
		}
		wantHint(t, got[len(got)-1], e.nonce, false, want)
		half := []string{"target-1", "target-2", "track-1", "track-2"}
		if ids := zoneIDs(t, e.phone, data); !slices.Equal(ids, half) {
			t.Fatalf("the zone holds %v at the restart, want %v", ids, half)
		}

		if err := e.rig.stop(); err != nil {
			t.Fatal(err)
		}
		before := len(k.saved())
		o := e.rig.options()
		k.configure(&o)
		e.rig.start(o)
		settle()
		filling := sentAfter(k.sent(t, e.phone, data), before)
		if len(filling) == 0 {
			t.Fatal("no copy from the restarted hub while the zone fills")
		}
		for _, h := range filling {
			wantHint(t, h, e.nonce, false, nil)
		}

		close(k.release)
		k.waitReady(t, e.phone, data)
		all := sentAfter(k.sent(t, e.phone, data), before)
		wantHint(t, all[len(all)-1], e.nonce, true, want)
		full := []string{"target-1", "target-2", "terminal_session-1", "terminal_session-2", "track-1", "track-2", "workbench-1", "workbench-2"}
		if ids := zoneIDs(t, e.phone, data); !slices.Equal(ids, full) {
			t.Fatalf("the zone holds %v, want %v", ids, full)
		}
	})
}

// A record the relay refuses for its size stays out of the zone; the fill
// still ends, at once and with nothing missing, and its count is what is there.
func TestRuntime_FirstLoad_RefusedRecordStillEnds(t *testing.T) {
	bubble(t, func(t *testing.T) {
		k := newKindsRig("target", "track")
		k.items["target"] = append(k.items["target"], hubslices.Item{ID: "big", Payload: bigPayload})
		e := runEndToEnd(t, "", k.configure)
		data := transport.DataZone(e.rig.rec.last().RelayDeviceID)
		got := k.waitReady(t, e.phone, data)
		if k.refused.Load() == 0 {
			t.Fatal("no record was refused: the test proves nothing")
		}
		wantHint(t, got[len(got)-1], e.nonce, true, map[string]int{"target": 2, "track": 2})
		want := []string{"target-1", "target-2", "track-1", "track-2"}
		if ids := zoneIDs(t, e.phone, data); !slices.Equal(ids, want) {
			t.Fatalf("the zone holds %v, want %v", ids, want)
		}
	})
}

// Two phones are linked: the hint counts nothing a phone does not store, so
// each of them reaches the total (a phone skips the other one's keybox).
func TestRuntime_FirstLoad_TotalIsReachableWithTwoPhones(t *testing.T) {
	bubble(t, func(t *testing.T) {
		f := &fillRig{}
		e := runEndToEnd(t, "", f.configure)
		data := transport.DataZone(e.rig.rec.last().RelayDeviceID)
		f.waitReady(t, e.phone, data)
		c := e.rig.dial()
		defer func() { _ = c.Close() }()
		_, second := pairSecond(t, e.rig, c)
		f.waitReady(t, second, data)
		settle()
		for name, ph := range map[string]*hubtest.Phone{"first": e.phone, "second": second} {
			sent := f.sent(t, ph, data)
			hint := sent[len(sent)-1].FirstLoad
			recs, err := ph.OpenData(data)
			if err != nil {
				t.Fatal(err)
			}
			stored := map[string]int{}
			for _, r := range recs {
				kind, _, _ := strings.Cut(r.Frame.ID, "-")
				stored[kind]++
			}
			if hint == nil || !hint.Ready || len(hint.Kinds) == 0 || !maps.Equal(hint.Kinds, stored) {
				t.Errorf("%s phone: hint %+v, but it stores %v", name, hint, stored)
			}
		}
	})
}
