package slices

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/hub/transport/relay"
)

// The kinds these tests batch, in publish order.
var batched = []Kind{"target", "digest", "workbench"}

// batchTransport is spyTransport that runs before inside each Save that
// carries records of several kinds and refuses it with fail when set; the
// record of a kind in refuseKind refuses the whole request.
type batchTransport struct {
	*spyTransport
	r          *rig
	before     func(n int)
	failBatch  error
	after      func()
	refuseKind map[Kind]error
}

func (t *batchTransport) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	if t.before != nil {
		t.before(len(items))
	}
	var err error
	if len(items) > 1 {
		err = t.failBatch
	}
	for _, it := range items {
		for k, e := range t.refuseKind {
			if name, _ := recordName(k, recID(k)); it.Record.WireName() == t.r.wireName(name) {
				err = e
			}
		}
	}
	if err != nil {
		names := make([]string, len(items))
		for i, it := range items {
			names[i] = it.Record.WireName()
		}
		t.mu.Lock()
		t.saves = append(t.saves, names)
		t.mu.Unlock()
		return nil, err
	}
	outs, err := t.spyTransport.Save(ctx, items)
	if t.after != nil {
		t.after()
	}
	return outs, err
}

// batchRig is a rig with one source per kind, each with one record "1".
type batchRig struct {
	*rig
	src map[Kind]*fakeSource
	all []Source
	tr  *batchTransport
	v   int
}

func newBatchRig(t *testing.T, kind transport.Kind, kinds ...Kind) *batchRig {
	t.Helper()
	r := newRig(t, kind)
	b := &batchRig{rig: r, src: map[Kind]*fakeSource{}, tr: &batchTransport{spyTransport: r.spy(), r: r}}
	for _, k := range kinds {
		b.src[k] = &fakeSource{kind: k}
		b.all = append(b.all, b.src[k])
	}
	b.change(kinds...)
	return b
}

// change gives every kind a new payload.
func (b *batchRig) change(kinds ...Kind) {
	b.v++
	for _, k := range kinds {
		b.src[k].set(item(recID(k), fmt.Sprintf(`{"v":%d}`, b.v)))
	}
}

func recID(k Kind) string {
	if k == KindHeartbeat {
		return ""
	}
	return "1"
}

// saved is each Save so far as "kind+kind".
func (b *batchRig) saved() []string {
	b.t.Helper()
	names := map[string]string{}
	for k := range b.src {
		name, _ := recordName(k, recID(k))
		names[b.wireName(name)] = string(k)
	}
	var out []string
	for _, call := range b.tr.calls() {
		var ks []string
		for _, w := range call {
			ks = append(ks, names[w])
		}
		out = append(out, strings.Join(ks, "+"))
	}
	return out
}

func (b *batchRig) wantSaved(want ...string) {
	b.t.Helper()
	if got := b.saved(); !slices.Equal(got, want) {
		b.t.Fatalf("saves = %q, want %q", got, want)
	}
}

// start runs Run on a fake clock past its first full diff and the spacing,
// with the saves so far forgotten.
func (b *batchRig) start(lat SaveLatency) *runner {
	b.t.Helper()
	ft := newFakeTime()
	p := b.publisherWith(Config{Clock: ft.Now, Transport: b.tr, Latency: lat}, b.all...)
	ft.drive(p)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	b.t.Cleanup(func() { cancel(); <-done })
	ru := &runner{t: b.t, ft: ft, p: p}
	ru.settle(0)
	ru.step(5 * time.Second)
	b.tr.reset()
	return ru
}

// filled is a publisher past its first full diff and the spacing, every kind
// changed since.
func (b *batchRig) filled() *Publisher {
	b.t.Helper()
	p := b.publisherWith(Config{Transport: b.tr}, b.all...)
	b.cycle(p)
	b.advance(time.Second)
	b.tr.reset()
	for k := range b.src {
		b.change(k)
	}
	return p
}

func (b *batchRig) hashOf(k Kind) string {
	b.t.Helper()
	h, err := b.st.SliceHashes(string(k))
	if err != nil {
		b.t.Fatal(err)
	}
	name, _ := recordName(k, recID(k))
	return h[name].Hash
}

func (b *batchRig) wantNothingRecorded(kinds ...Kind) {
	b.t.Helper()
	for _, k := range kinds {
		if b.hashOf(k) != "" {
			b.t.Fatalf("%s recorded", k)
		}
	}
}

func TestBatchKindsWithinTheWindowGoInOneSave(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	saves := &kindSaves{}
	ru := b.start(saves)
	saves.kinds = nil
	b.change(batched...)
	ru.publishSoon("workbench")
	ru.step(400 * time.Millisecond)
	ru.publishSoon("target")
	ru.step(400 * time.Millisecond)
	ru.publishSoon("digest")
	ru.step(199 * time.Millisecond)
	b.wantSaved() // the window is fixed at the first mark, never earlier
	ru.step(time.Millisecond)
	b.wantSaved("target+digest+workbench")
	if got := saves.list(); !slices.Equal(got, batched) {
		t.Fatalf("latency stamps = %v, want one per kind", got)
	}
	ru.step(5 * time.Second)
	b.wantSaved("target+digest+workbench")
}

// The batched path stamps as the cycle path does: each saved and each
// unchanged record at its own moment, each kind when its own work ended (one
// with a record to delete after that delete), not when the batch settled, and
// a failed kind not at all.
func TestBatchStampsKindAndRecords(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, append([]Kind{"track"}, batched...)...)
	b.src["digest"].set(item("1", `{"v":1}`), item("gone", `{"v":1}`))
	b.cycle(b.publisher(b.all...))
	b.advance(time.Second)
	b.src["target"].set(item("1", `{"v":2}`), item("same", `{"v":2}`))
	b.cycle(b.publisher(b.src["target"]))
	b.advance(time.Second)

	b.src["target"].set(item("1", `{"v":3}`), item("same", `{"v":2}`))
	b.src["digest"].set(item("1", `{"v":3}`))
	b.src["workbench"].set(item("1", `{"v":3}`))
	b.src["track"].fail(errors.New("boom"))
	lat := &fakeSaveLatency{}
	tr := &slowWrites{Fake: b.rig.tr, r: b.rig, d: 10 * time.Millisecond}
	start := b.clock()
	// Recording a kind's save takes time too.
	onSaved := func(_ Kind, _ string, _ time.Time, unchanged bool) {
		if !unchanged {
			b.advance(time.Millisecond)
		}
	}
	b.cycle(b.publisherWith(Config{Transport: tr, Latency: lat, OnSaved: onSaved}, b.all...))

	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	if tr.saves != 1 {
		t.Fatalf("%d saves, want one batch", tr.saves)
	}
	byKind := func(a, b kindStamp) int { return strings.Compare(a.kind, b.kind) }
	slices.SortFunc(lat.kinds, byKind)
	wantStamps(t, "kind stamps", lat.kinds, []kindStamp{
		{"relay", "digest", start, at(23), true},
		{"relay", "target", start, at(11), true},
		{"relay", "workbench", start, at(13), true},
	})
	wantStamps(t, "record stamps", sortedRecords(lat), []recordStamp{
		{"relay", "digest", "1", start, at(12), true},
		{"relay", "target", "1", start, at(11), true},
		{"relay", "target", "same", start, start, false},
		{"relay", "workbench", "1", start, at(13), true},
	})

	// A batch that fails as a whole handled none of its kinds.
	b.advance(time.Second)
	b.src["track"].set()
	b.src["target"].set(item("1", `{"v":4}`), item("same", `{"v":2}`))
	b.src["workbench"].set(item("1", `{"v":4}`))
	lat.reset()
	_, err := b.publisherWith(Config{Transport: &failingSave{b.rig.tr, transport.ErrUnavailable}, Latency: lat}, b.src["target"], b.src["workbench"]).Cycle(context.Background(), nil)
	if err == nil || len(lat.kinds) != 0 || len(lat.records) != 0 {
		t.Fatalf("a failed batch (%v) stamped %+v, want nothing", err, lat)
	}
}

// A record refused in a batch leaves its kind unstamped, as in the cycle path:
// its other records and the other kinds of the batch are stamped.
func TestBatchSkippedRecordGivesNoKindStamp(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	b.src["digest"].set(item("1", `{"v":1}`), item("2", `{"v":1}`))
	b.src["target"].set(item("1", `{"v":1}`))
	b.src["workbench"].set(item("1", `{"v":1}`))
	lat := &fakeSaveLatency{}
	at := b.clock()
	rep := b.cycle(b.publisherWith(Config{Transport: refusing(b.rig.tr, b.wireName("digest-2")), Latency: lat}, b.all...))
	if rep.Saved != 3 || len(rep.Skipped) != 1 {
		t.Fatalf("cycle = %+v, want three records saved and one refused", rep)
	}
	wantStamps(t, "kind stamps", lat.kinds, []kindStamp{
		{"relay", "target", at, at, true},
		{"relay", "workbench", at, at, true},
	})
	wantStamps(t, "record stamps", sortedRecords(lat), []recordStamp{
		{"relay", "digest", "1", at, at, true},
		{"relay", "target", "1", at, at, true},
		{"relay", "workbench", "1", at, at, true},
	})
}

// sortedRecords is the record stamps by kind and item.
func sortedRecords(lat *fakeSaveLatency) []recordStamp {
	out := slices.Clone(lat.records)
	slices.SortFunc(out, func(a, b recordStamp) int { return strings.Compare(a.kind+a.item, b.kind+b.item) })
	return out
}

// slowWrites moves the rig's clock while a Save or a Delete runs, and counts
// the saves.
type slowWrites struct {
	*memfake.Fake
	r     *rig
	d     time.Duration
	saves int
}

func (s *slowWrites) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	s.saves++
	s.r.advance(s.d)
	return s.Fake.Save(ctx, items)
}

func (s *slowWrites) Delete(ctx context.Context, zone string, items []transport.DeleteItem) ([]transport.Outcome, error) {
	s.r.advance(s.d)
	return s.Fake.Delete(ctx, zone, items)
}

func TestBatchSteadyWritesGiveOneSaveASecond(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	ru := b.start(nil)
	for range 50 {
		b.change(batched...)
		for _, k := range batched {
			ru.publishSoon(k)
		}
		ru.step(100 * time.Millisecond)
	}
	want := make([]string, 5)
	for i := range want {
		want[i] = "target+digest+workbench"
	}
	b.wantSaved(want...)
}

// An urgent kind marked inside the window goes at its own debounce, alone,
// and the window keeps its time.
func TestBatchWindowDoesNotMoveAnUrgentKind(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, append([]Kind{"owner_ask"}, batched...)...)
	ru := b.start(nil)
	b.change("owner_ask", "target", "digest")
	ru.publishSoon("target")
	ru.publishSoon("digest")
	ru.step(300 * time.Millisecond)
	ru.publishSoon("owner_ask")
	ru.step(Debounce - time.Millisecond)
	b.wantSaved()
	ru.step(time.Millisecond)
	b.wantSaved("owner_ask")
	ru.step(549 * time.Millisecond)
	b.wantSaved("owner_ask")
	ru.step(time.Millisecond)
	b.wantSaved("owner_ask", "target+digest")
}

func TestBatchWindowDoesNotHoldPublishNow(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	ru := b.start(nil)
	b.change(batched...)
	for _, k := range batched {
		ru.publishSoon(k)
	}
	ru.step(300 * time.Millisecond)
	ru.publishNow("workbench") // it leaves the window's set
	b.wantSaved("workbench")
	ru.step(700 * time.Millisecond)
	b.wantSaved("workbench", "target+digest")
}

// A nudged kind that waited out its spacing until the batch fell due too is
// still saved on its own, ahead of the batch.
func TestBatchPublishNowHeldBySpacingGoesAhead(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	ru := b.start(nil)
	b.change(batched...)
	ru.publishSoon("target")
	ru.publishSoon("digest")
	ru.step(MaxDebounceWait - RelaySpacing)
	ru.publishNow("workbench")
	b.change("workbench")
	ru.publishNow("workbench") // held: due with the batch
	b.wantSaved("workbench")
	ru.step(RelaySpacing)
	b.wantSaved("workbench", "workbench", "target+digest")
}

// The heartbeat and the urgent kinds go before the batch, one Save each; a
// PublishNow during the reads or the last of them gets in before the Save.
func TestBatchCycleOrderAndJoin(t *testing.T) {
	kinds := append([]Kind{"owner_ask", KindSessionChat, KindHeartbeat, "track"}, batched...)
	b := newBatchRig(t, transport.KindRelay, kinds...)
	p := b.filled()
	nudged := false
	b.src["workbench"].during = func() { // the last kind read
		if !nudged {
			nudged = true
			p.PublishNow("track")
		}
	}
	rep := b.cycle(p, "owner_ask", KindSessionChat, KindHeartbeat, "target", "digest", "workbench")
	b.wantSaved("heartbeat", "owner_ask", "session_chat", "track", "target+digest+workbench")
	if rep.Saved != 7 || !slices.Equal(rep.Joined, []Kind{"track"}) || len(rep.Unfinished) != 0 {
		t.Fatalf("cycle = %+v", rep)
	}
}

// One record the relay refuses the whole request for: every other kind is
// saved in the same cycle, and only that one is unfinished.
func TestBatchRefusalFallsBackToASaveEach(t *testing.T) {
	for name, refusal := range map[string]error{"too large": transport.ErrRecordTooLarge, "relay internal": relay.ErrRelayInternal} {
		t.Run(name, func(t *testing.T) {
			b := newBatchRig(t, transport.KindRelay, batched...)
			b.tr.refuseKind = map[Kind]error{"digest": refusal}
			p := b.publisherWith(Config{Transport: b.tr}, b.all...)
			rep, err := p.Cycle(context.Background(), nil)
			if !errors.Is(err, refusal) {
				t.Fatalf("Cycle = %v", err)
			}
			b.wantSaved("target+digest+workbench", "target", "digest", "workbench")
			if rep.Saved != 2 || !slices.Equal(rep.Unfinished, []Kind{"digest"}) || !errors.Is(rep.Errors["digest"], refusal) || len(rep.Errors) != 1 || rep.Stop != nil {
				t.Fatalf("cycle = %+v", rep)
			}
			b.wantNothingRecorded("digest")
			if b.hashOf("target") == "" || b.hashOf("workbench") == "" {
				t.Fatal("a healthy kind is not recorded")
			}
			if n := len(b.src["target"].readTimes()); n != 1 {
				t.Fatalf("target read %d times, want its sealed records reused", n)
			}
		})
	}
}

// A PublishNow during the fallback still goes next.
func TestBatchFallbackLetsPublishNowIn(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, append([]Kind{"track"}, batched...)...)
	b.tr.failBatch = transport.ErrRecordTooLarge
	p := b.publisherWith(Config{Transport: b.tr}, b.all...)
	b.tr.before = func(n int) {
		if n > 1 {
			p.PublishNow("track")
		}
	}
	rep := b.cycle(p, batched...)
	b.wantSaved("target+digest+workbench", "track", "target", "digest", "workbench")
	if rep.Saved != 4 || len(rep.Unfinished) != 0 {
		t.Fatalf("cycle = %+v", rep)
	}
}

// One record of the batch refused is that kind's skip alone.
func TestBatchOutcomesStayPerRecord(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	b.tr.refuse[b.wireName("digest-1")] = true
	rep := b.cycle(b.publisherWith(Config{Transport: b.tr}, b.all...))
	if rep.Saved != 2 || !slices.Equal(rep.Skipped, []string{"digest-1"}) {
		t.Fatalf("cycle = %+v", rep)
	}
	b.wantNothingRecorded("digest")
	if b.hashOf("target") == "" || b.hashOf("workbench") == "" {
		t.Fatal("an accepted record is not recorded")
	}
}

// A kept record and a failed source stay their own kind's failure.
func TestBatchKeepsSourceFailuresPerKind(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, append([]Kind{"track"}, batched...)...)
	b.src["digest"].set(item("1", `{"v":1}`), Item{ID: "2", Keep: true})
	b.src["track"].fail(errors.New("boom"))
	rep := b.cycle(b.publisherWith(Config{Transport: b.tr}, b.all...))
	b.wantSaved("target+digest+workbench")
	slices.Sort(rep.Failed)
	slices.Sort(rep.Unfinished)
	if want := []Kind{"digest", "track"}; rep.Saved != 3 || !slices.Equal(rep.Failed, want) || !slices.Equal(rep.Unfinished, want) {
		t.Fatalf("cycle = %+v", rep)
	}
}

// Gone records of a batched kind are deleted after the Save, per kind.
func TestBatchDeletesAfterTheSave(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	b.src["digest"].set(item("1", `{"v":1}`), item("2", `{"v":1}`))
	p := b.publisherWith(Config{Transport: b.tr}, b.all...)
	b.cycle(p)
	b.tr.reset()
	b.change(batched...) // digest-2 is gone
	b.advance(time.Second)
	rep := b.cycle(p)
	b.wantSaved("target+digest+workbench")
	if rep.Saved != 3 || rep.Deleted != 1 || len(b.live()) != 3 || len(rep.Unfinished) != 0 {
		t.Fatalf("cycle = %+v, %d live records", rep, len(b.live()))
	}
	// A failed delete leaves its kind alone unfinished, the saves recorded.
	b.src["digest"].set(item("2", `{"v":9}`))
	b.change("target")
	b.advance(time.Second)
	b.rig.tr.FailNext("delete", relay.ErrRelayInternal)
	rep, err := p.Cycle(context.Background(), nil)
	if !errors.Is(err, relay.ErrRelayInternal) || rep.Saved != 2 || !slices.Equal(rep.Unfinished, []Kind{"digest"}) {
		t.Fatalf("cycle = %+v %v", rep, err)
	}
}

func TestBatchCycleWideFailureStopsTheCycle(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, append([]Kind{"owner_ask", KindHeartbeat}, batched...)...)
	p := b.filled()
	b.tr.failBatch = transport.ErrUnavailable
	rep, err := p.Cycle(context.Background(), nil)
	if !errors.Is(err, transport.ErrUnavailable) || !errors.Is(rep.Stop, transport.ErrUnavailable) {
		t.Fatalf("Cycle = %+v %v", rep, err)
	}
	b.wantSaved("heartbeat", "owner_ask", "target+digest+workbench")
	if !slices.Equal(rep.Unfinished, batched) {
		t.Fatalf("Unfinished = %v, want %v", rep.Unfinished, batched)
	}
	for _, k := range batched {
		if b.hashOf(k) == itemHash(b.src[k].items[0]) {
			t.Fatalf("%s recorded", k)
		}
	}
}

// A nudged kind's cycle-wide failure leaves the kinds already read for the
// batch unfinished too.
func TestBatchLeftUnsavedByAnEarlierStopIsUnfinished(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, append([]Kind{"track"}, batched...)...)
	b.tr.refuseKind = map[Kind]error{"track": transport.ErrUnavailable}
	p := b.publisherWith(Config{Transport: b.tr}, b.all...)
	b.src["digest"].during = func() { p.PublishNow("track") }
	rep, _ := p.Cycle(context.Background(), batched)
	b.wantSaved("track")
	got := slices.Clone(rep.Unfinished)
	slices.Sort(got)
	if want := []Kind{"digest", "target", "track", "workbench"}; !slices.Equal(got, want) {
		t.Fatalf("Unfinished = %v, want %v", got, want)
	}
}

// The relay's retry_after_s holds the whole batch, which then goes as one.
func TestBatchRateLimitedIsRetriedAsOne(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	ru := b.start(nil)
	b.change(batched...)
	b.rig.tr.FailNext("save", rateLimited(7))
	for _, k := range batched {
		ru.publishSoon(k)
	}
	ru.step(MaxDebounceWait)
	b.wantSaved("target+digest+workbench")
	ru.step(6 * time.Second)
	b.wantSaved("target+digest+workbench")
	ru.step(time.Second)
	b.wantSaved("target+digest+workbench", "target+digest+workbench")
}

// A rotation while the batch is read, or during its Save, records nothing;
// every kind of it is resealed by the next cycle.
func TestBatchEpochMoveRecordsNothing(t *testing.T) {
	for _, at := range []string{"read", "save"} {
		t.Run(at, func(t *testing.T) {
			b := newBatchRig(t, transport.KindRelay, batched...)
			rotated := false
			rotate := func() {
				if rotated {
					return
				}
				rotated = true
				if err := b.kr.Rotate(identity.ReasonManual); err != nil {
					t.Error(err)
				}
			}
			p := b.publisherWith(Config{Transport: b.tr}, b.all...)
			if at == "read" {
				b.src["digest"].during = rotate
			} else {
				b.tr.after = rotate
			}
			rep := b.cycle(p)
			if !rep.Aborted || rep.Saved != 0 || !slices.Equal(rep.Unfinished, batched) {
				t.Fatalf("cycle = %+v", rep)
			}
			b.wantNothingRecorded(batched...)
			b.advance(time.Second)
			if rep = b.cycle(p); rep.Aborted || rep.Saved != 3 {
				t.Fatalf("next cycle = %+v", rep)
			}
		})
	}
}

// A stop while the batch is read writes nothing and leaves it unfinished; a
// stop during its Save still records every kind the zone now holds.
func TestBatchStopMidWay(t *testing.T) {
	t.Run("read", func(t *testing.T) {
		b := newBatchRig(t, transport.KindRelay, batched...)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		b.src["workbench"].during = cancel
		rep, err := b.publisherWith(Config{Transport: b.tr}, b.all...).Cycle(ctx, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Cycle = %v", err)
		}
		got := slices.Clone(rep.Unfinished)
		slices.Sort(got)
		if want := []Kind{"digest", "target", "workbench"}; !slices.Equal(got, want) {
			t.Fatalf("Unfinished = %v, want %v", got, want)
		}
		b.wantSaved()
		// The next start's full diff covers it.
		if rep := b.cycle(b.publisherWith(Config{Transport: b.tr}, b.all...)); rep.Saved != 3 {
			t.Fatalf("next start = %+v", rep)
		}
	})
	t.Run("save", func(t *testing.T) {
		b := newBatchRig(t, transport.KindRelay, batched...)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		b.tr.after = cancel
		rep, _ := b.publisherWith(Config{Transport: b.tr}, b.all...).Cycle(ctx, nil)
		if rep.Saved != 3 {
			t.Fatalf("cycle = %+v", rep)
		}
		for _, k := range batched {
			if b.hashOf(k) == "" {
				t.Fatalf("%s is in the zone and not recorded", k)
			}
		}
	})
}

// A pause during the batch's Save waits for it to be recorded; one inside the
// window keeps the marks, and Resume's full diff takes them.
func TestBatchPause(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	ru := b.start(nil)
	b.change(batched...)
	ru.publishSoon("target")
	ru.step(300 * time.Millisecond)
	ru.p.Pause()
	ru.step(2 * time.Second)
	b.wantSaved()
	n := ru.ft.armedCount()
	ru.p.Resume()
	ru.settle(n)
	b.wantSaved("target+digest+workbench")
	b.tr.reset()

	b.change(batched...)
	paused := make(chan struct{})
	started := false
	b.tr.before = func(int) {
		if !started {
			started = true
			go func() { ru.p.Pause(); close(paused) }()
		}
	}
	ru.step(5 * time.Second)
	n = ru.ft.armedCount()
	for _, k := range batched {
		ru.p.PublishSoon(k)
	}
	ru.settle(n)
	if ru.ft.advance(MaxDebounceWait) {
		<-paused
	}
	b.wantSaved("target+digest+workbench")
	for _, k := range batched {
		if b.hashOf(k) != itemHash(b.src[k].items[0]) {
			t.Fatalf("%s saved by the paused cycle is not recorded", k)
		}
	}
}

// Without a phone, for a newly linked one, and on CloudKit nothing is batched.
func TestBatchOnlyOnALinkedRelay(t *testing.T) {
	t.Run("newly linked", func(t *testing.T) {
		b := newBatchRig(t, transport.KindRelay, batched...)
		p := b.publisherWith(Config{Transport: b.tr}, b.all...)
		b.setLinked(false)
		b.cycle(p)
		b.setLinked(true)
		b.cycle(p)
		b.wantSaved("target", "digest", "workbench")
	})
	t.Run("cloudkit", func(t *testing.T) {
		b := newBatchRig(t, transport.KindCloudKit, batched...)
		ru := b.start(nil)
		b.change(batched...)
		for _, k := range batched {
			ru.publishSoon(k)
		}
		ru.step(Debounce)
		b.wantSaved("target", "digest", "workbench")
		b.change(batched...)
		for _, k := range batched {
			ru.publishSoon(k)
		}
		ru.step(CloudKitSpacing - time.Millisecond)
		b.wantSaved("target", "digest", "workbench")
		ru.step(time.Millisecond)
		b.wantSaved("target", "digest", "workbench", "target", "digest", "workbench")
	})
}

// A batch never outgrows one relay request: the kind that does not fit starts
// the next one, and a kind too big for any batch goes alone.
func TestBatchStaysWithinOneRequest(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, append([]Kind{"track"}, batched...)...)
	body := func(n int) string { return `{"v":"` + strings.Repeat("a", n) + `"}` }
	b.src["target"].set(item("1", body(500<<10)))
	b.src["track"].set(item("1", body(100<<10)))
	b.src["digest"].set(item("1", body(500<<10)))
	b.src["workbench"].set(item("1", body(800<<10)))
	rep := b.cycle(b.publisherWith(Config{Transport: b.tr}, b.all...))
	b.wantSaved("target+track", "workbench", "digest")
	if rep.Saved != 4 {
		t.Fatalf("cycle = %+v", rep)
	}
}

// current: k's latest payload is recorded as saved.
func (b *batchRig) current(k Kind) bool { return b.hashOf(k) == itemHash(b.src[k].items[0]) }

// A kind the hub's quota refuses, alone or in a batch, holds back neither the
// heartbeat nor a healthy kind before or behind it.
func TestBatchQuotaRefusalHoldsNobodyBack(t *testing.T) {
	for _, full := range batched {
		t.Run(string(full), func(t *testing.T) {
			b := newBatchRig(t, transport.KindRelay, append([]Kind{KindHeartbeat}, batched...)...)
			ru := b.start(nil)
			b.tr.refuseKind = map[Kind]error{full: transport.ErrHubQuota}
			for k := range b.src {
				b.change(k)
				ru.publishSoon(k)
			}
			ru.step(MaxDebounceWait)
			for k := range b.src {
				if got := b.current(k); got != (k != full) {
					t.Errorf("%s saved = %v", k, got)
				}
			}
			b.tr.refuseKind = nil
			ru.step(RetryMax)
			if !b.current(full) {
				t.Errorf("%s not retried once the quota has room", full)
			}
		})
	}
}

// With the zone full, a kind whose own Save fits still deletes what is gone,
// which is what frees the quota for the others.
func TestBatchQuotaStillLetsAKindDelete(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	b.src["workbench"].set(item("1", `{"v":1}`), item("2", `{"v":1}`))
	p := b.filled() // workbench-2 is gone since
	b.tr.refuseKind = map[Kind]error{"digest": transport.ErrHubQuota}
	rep, err := p.Cycle(context.Background(), nil)
	if !errors.Is(err, transport.ErrHubQuota) || rep.Saved != 2 || rep.Deleted != 1 {
		t.Fatalf("cycle = %+v %v", rep, err)
	}
}

// A kind left unsaved by a stop backs off by what stopped it, also when a
// kept record had it down as failed already.
func TestBatchStopSetsTheRetryOfAKindWithAKeptRecord(t *testing.T) {
	keep := func(b *batchRig) {
		b.src["digest"].set(item("1", `{"v":99}`), Item{ID: "2", Keep: true})
	}
	for _, stop := range []error{rateLimited(30), transport.ErrUnsupportedVersion} {
		for _, by := range []string{"batch", "solo"} {
			t.Run(errClass(stop)+"/"+by, func(t *testing.T) {
				b := newBatchRig(t, transport.KindRelay, append([]Kind{"track"}, batched...)...)
				p := b.filled()
				keep(b)
				if by == "batch" {
					b.tr.failBatch = stop
				} else {
					b.tr.refuseKind = map[Kind]error{"track": stop}
					b.src["workbench"].during = func() { p.PublishNow("track") }
				}
				rep, err := p.Cycle(context.Background(), batched)
				if got := rep.retryErr("digest", err); !errors.Is(got, stop) {
					t.Fatalf("digest backs off by %v, want %v", got, stop)
				}
				if len(rep.Errors) != 1 {
					t.Fatalf("Errors = %v, want the stop once", rep.Errors)
				}
			})
		}
	}
	t.Run("run", func(t *testing.T) {
		b := newBatchRig(t, transport.KindRelay, batched...)
		ru := b.start(nil)
		b.change(batched...)
		keep(b)
		b.rig.tr.FailNext("save", rateLimited(30))
		for _, k := range batched {
			ru.publishSoon(k)
		}
		ru.step(MaxDebounceWait)
		ru.step(29 * time.Second)
		b.wantSaved("target+digest+workbench")
		ru.step(time.Second)
		b.wantSaved("target+digest+workbench", "target+digest+workbench")
	})
}

// A rotation starts the fill again: the heartbeat still goes ahead of it.
func TestBatchHeartbeatIsEarlyAfterARotation(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, append([]Kind{KindHeartbeat, "owner_ask"}, batched...)...)
	p := b.filled()
	if err := b.kr.Rotate(identity.ReasonManual); err != nil {
		t.Fatal(err)
	}
	b.cycle(p)
	b.wantSaved("heartbeat", "owner_ask", "target+digest+workbench")
}

func (b *batchRig) rotateOnce() func() {
	done := false
	return func() {
		if done {
			return
		}
		done = true
		if err := b.kr.Rotate(identity.ReasonManual); err != nil {
			b.t.Error(err)
		}
	}
}

// Records sealed under a retired epoch are never sent: neither a batch, when
// a kind read after it that adds nothing saw the rotation, nor a kind waiting
// for its own Save after a refused batch.
func TestBatchSealedUnderARetiredEpochIsNotSent(t *testing.T) {
	t.Run("batch", func(t *testing.T) {
		b := newBatchRig(t, transport.KindRelay, batched...)
		p := b.filled()
		b.src["workbench"].set(item("1", `{"v":3}`))
		b.cycle(p, "workbench")
		b.advance(time.Second)
		b.tr.reset()
		b.src["workbench"].during = b.rotateOnce()
		rep := b.cycle(p)
		b.wantSaved()
		if !rep.Aborted || !slices.Contains(rep.Unfinished, "target") || !slices.Contains(rep.Unfinished, "digest") {
			t.Fatalf("cycle = %+v", rep)
		}
		if rep = b.cycle(p); rep.Saved != 3 {
			t.Fatalf("next cycle = %+v", rep)
		}
	})
	t.Run("fallback", func(t *testing.T) {
		b := newBatchRig(t, transport.KindRelay, batched...)
		p := b.filled()
		rotate := b.rotateOnce()
		b.tr.failBatch = transport.ErrRecordTooLarge
		b.tr.before = func(int) { rotate() }
		rep := b.cycle(p)
		b.wantSaved("target+digest+workbench")
		if !rep.Aborted || !slices.Equal(rep.Unfinished, batched) {
			t.Fatalf("cycle = %+v", rep)
		}
	})
}

// The spacing of a batched kind counts from the Save, not from its read.
func TestBatchSpacingCountsFromTheSend(t *testing.T) {
	for name, set := range map[string]func(b *batchRig){
		"saved":       func(*batchRig) {},
		"epoch moved": func(b *batchRig) { b.tr.after = b.rotateOnce() },
		"fallback":    func(b *batchRig) { b.tr.refuseKind = map[Kind]error{"digest": transport.ErrRecordTooLarge} },
	} {
		t.Run(name, func(t *testing.T) {
			b := newBatchRig(t, transport.KindRelay, batched...)
			p := b.filled()
			set(b)
			b.src["workbench"].during = func() { b.advance(2 * RelaySpacing) } // a slow read
			_, _ = p.Cycle(context.Background(), nil)
			rep, _ := p.Cycle(context.Background(), []Kind{"target"})
			if _, held := rep.Deferred["target"]; !held {
				t.Fatalf("target went again at once: %+v", rep)
			}
		})
	}
}

// A rotation between two kinds' records wipes what the first one recorded:
// the whole batch is resealed. Another kind's own failure is still reported.
func TestBatchEpochMovedWhileRecording(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, append([]Kind{"track"}, batched...)...)
	if err := b.st.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER t BEFORE INSERT ON slice_state WHEN NEW.record_name = 'target-1' BEGIN SELECT RAISE(ABORT, 'no room'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rotate := b.rotateOnce()
	var first Kind
	p := b.publisherWith(Config{Transport: b.tr, OnSaved: func(k Kind, _ string, _ time.Time, _ bool) {
		if first == "" {
			first = k
		}
		rotate()
	}}, b.all...)
	rep, err := p.Cycle(context.Background(), nil)
	b.wantSaved("target+track+digest+workbench")
	if first != "track" || !rep.Aborted || len(rep.Unfinished) != 4 {
		t.Fatalf("first recorded %s, cycle = %+v", first, rep)
	}
	b.wantNothingRecorded("track", "digest", "workbench")
	if rep.Errors["target"] == nil || err == nil || !strings.Contains(err.Error(), "no room") {
		t.Fatalf("target's failed state write is not reported: %v %v", rep.Errors, err)
	}
	b.advance(time.Second)
	if rep, _ = p.Cycle(context.Background(), rep.Unfinished); rep.Saved != 3 {
		t.Fatalf("next cycle = %+v", rep)
	}
}

// resumeAll changes every kind while paused and resumes: one full diff.
func (b *batchRig) resumeAll(ru *runner, change func()) {
	b.t.Helper()
	ru.p.Pause()
	for k := range b.src {
		b.change(k)
	}
	change()
	n := ru.ft.armedCount()
	ru.p.Resume()
	ru.settle(n)
}

// One kind whose content alone brings ErrUnavailable (a big upload on a poor
// link, or a small record in the batch), nudged or not, first or last in the
// order, holds the others back for a few retries, not for ever; once it is
// saved it shares the batch again.
func TestBatchUnavailableKindDoesNotStarveTheOthers(t *testing.T) {
	for _, bad := range []Kind{"target", "workbench"} {
		for _, big := range []bool{false, true} {
			for _, nudged := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/big=%v/nudged=%v", bad, big, nudged), func(t *testing.T) {
					b := newBatchRig(t, transport.KindRelay, append([]Kind{"owner_ask", KindHeartbeat}, batched...)...)
					ru := b.start(nil)
					b.resumeAll(ru, func() {
						if big {
							b.src[bad].set(item("1", `{"v":"`+strings.Repeat("a", batchBytes)+`"}`))
						}
						b.tr.refuseKind = map[Kind]error{bad: transport.ErrUnavailable}
						if nudged {
							ru.publishNow(bad) // settled: the paused wake arms a timer too
						}
					})
					for range 10 {
						ru.step(time.Second)
					}
					for k := range b.src {
						if got := b.current(k); got != (k != bad) {
							t.Errorf("%s saved = %v", k, got)
						}
					}
					b.tr.refuseKind = nil
					ru.step(RetryMax)
					if !b.current(bad) {
						t.Fatalf("%s not retried", bad)
					}
					ru.step(time.Second)
					b.tr.reset()
					b.change(batched...)
					for _, k := range batched {
						ru.publishSoon(k)
					}
					ru.step(MaxDebounceWait)
					b.wantSaved("target+digest+workbench")
				})
			}
		}
	}
}

// A kind whose last own Save failed goes after the batch, on its own.
func TestBatchFailedKindGoesLast(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, append([]Kind{KindHeartbeat}, batched...)...)
	p := b.filled()
	b.tr.refuseKind = map[Kind]error{"target": transport.ErrUnavailable}
	_, _ = p.Cycle(context.Background(), []Kind{"target"})
	b.tr.refuseKind = nil
	b.tr.reset()
	b.cycle(p)
	b.wantSaved("heartbeat", "digest+workbench", "target")
}

// The kinds a full zone refuses back off to RetryQuotaMax on the relay, each
// tried on its own; a change made meanwhile goes no later than that.
func TestBatchQuotaBacksOffFurther(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	ru := b.start(nil)
	b.tr.refuseKind = map[Kind]error{}
	for _, k := range batched {
		b.tr.refuseKind[k] = transport.ErrHubQuota
	}
	b.resumeAll(ru, func() {})
	for range 120 {
		ru.step(time.Second)
	}
	b.tr.reset()
	for range 120 {
		ru.step(time.Second)
	}
	if n := len(b.saved()); n < 3 || n > 2*len(batched) {
		t.Fatalf("%d requests in 2 min, want one per kind and minute", n)
	}
	b.tr.refuseKind = nil
	b.change(batched...)
	for _, k := range batched {
		ru.publishSoon(k)
	}
	for range int(time.Minute / time.Second) {
		ru.step(time.Second)
	}
	for _, k := range batched {
		if !b.current(k) {
			t.Errorf("%s not saved within a minute of its change", k)
		}
	}
}

// A kind waiting only for its deletes when the epoch rotates is not through
// in the new epoch's fill: its records are resealed next cycle.
func TestBatchDeletesAfterARotationAreNotThrough(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, "track", "target", "digest")
	b.src["target"].set(item("1", `{"v":1}`), item("2", `{"v":1}`))
	p := b.filled() // target-2 is gone since
	rotate := b.rotateOnce()
	p.c.OnSaved = func(k Kind, _ string, _ time.Time, _ bool) {
		if k == "digest" {
			rotate()
			p.PublishNow("track") // read under the new epoch, ahead of target's deletes
		}
	}
	rep := b.cycle(p, "target", "digest")
	if !rep.Aborted || !slices.Contains(rep.Unfinished, "target") || p.fill.through["target"] {
		t.Fatalf("cycle = %+v, through %v", rep, p.fill.through)
	}
}

// Nudging a kind that keeps failing again within each of its backoffs does
// not put it back ahead of the heartbeat and the healthy kinds.
func TestBatchFailingKindNudgedAgainHoldsNobodyBack(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, append([]Kind{"owner_ask", KindHeartbeat}, batched...)...)
	ru := b.start(nil)
	b.resumeAll(ru, func() {
		b.tr.refuseKind = map[Kind]error{"workbench": transport.ErrUnavailable}
		ru.publishNow("workbench")
	})
	for range 20 {
		ru.publishNow("workbench")
		ru.step(500 * time.Millisecond)
	}
	for k := range b.src {
		if got := b.current(k); got != (k != "workbench") {
			t.Errorf("%s saved = %v", k, got)
		}
	}
}

// Nor does a nudge that comes in while a batch is collected: the kind keeps
// its mark for the next cycle.
func TestBatchFailingKindDoesNotJoinAheadOfTheBatch(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	p := b.filled()
	b.tr.refuseKind = map[Kind]error{"target": transport.ErrUnavailable}
	_, _ = p.Cycle(context.Background(), []Kind{"target"})
	b.tr.reset()
	b.src["digest"].during = func() { p.PublishNow("target") }
	rep := b.cycle(p, "digest", "workbench")
	b.wantSaved("digest+workbench")
	if len(rep.Joined) != 0 || !p.nowDirty["target"] {
		t.Fatalf("cycle = %+v, marked %v", rep, p.nowDirty)
	}
}

// Only the ordinary kinds wait up to RetryQuotaMax for a full zone: an ask
// and the heartbeat go within RetryMax once there is room.
func TestBatchQuotaKeepsUrgentKindsAndTheHeartbeatQuick(t *testing.T) {
	kinds := []Kind{"owner_ask", KindHeartbeat, "target"}
	b := newBatchRig(t, transport.KindRelay, kinds...)
	ru := b.start(nil)
	b.resumeAll(ru, func() {
		b.tr.refuseKind = map[Kind]error{}
		for _, k := range kinds {
			b.tr.refuseKind[k] = transport.ErrHubQuota
		}
	})
	for range 130 {
		ru.step(time.Second)
	}
	b.tr.refuseKind = nil
	for range int(RetryMax / time.Second) {
		ru.step(time.Second)
	}
	for _, k := range kinds[:2] {
		if !b.current(k) {
			t.Errorf("%s not saved within %v of the room", k, RetryMax)
		}
	}
}
