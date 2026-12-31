package slices

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"watchtower/internal/hub/measure"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

// kindStamp is one SaveLatency.Handled call for a kind as a whole.
type kindStamp struct {
	transport, kind string
	readAt, doneAt  time.Time
	wrote           bool
}

// recordStamp is one SaveLatency.Handled call for a record.
type recordStamp struct {
	transport, kind, item string
	readAt, doneAt        time.Time
	wrote                 bool
}

type fakeSaveLatency struct {
	kinds   []kindStamp
	records []recordStamp
}

func (f *fakeSaveLatency) Handled(transport, kind, item string, readAt, doneAt time.Time, wrote bool) {
	if item == "" {
		f.kinds = append(f.kinds, kindStamp{transport, kind, readAt, doneAt, wrote})
		return
	}
	f.records = append(f.records, recordStamp{transport, kind, item, readAt, doneAt, wrote})
}

func (f *fakeSaveLatency) reset() { f.kinds, f.records = nil, nil }

// written is the kind stamps of the kinds that wrote.
func (f *fakeSaveLatency) written() []kindStamp {
	return slices.DeleteFunc(slices.Clone(f.kinds), func(s kindStamp) bool { return !s.wrote })
}

func wantStamps[T comparable](t *testing.T, what string, got, want []T) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s\n got  %+v\n want %+v", what, got, want)
	}
}

// advancingSource moves the rig's clock while its kind is read, so a stamp's
// start and end differ.
type advancingSource struct {
	*fakeSource
	r *rig
	d time.Duration
}

func (s advancingSource) Items(ctx context.Context) ([]Item, error) {
	s.r.advance(s.d)
	return s.fakeSource.Items(ctx)
}

func TestSliceSaveStampsEachWrittenKind(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	lat := &fakeSaveLatency{}
	asks := &fakeSource{kind: "owner_ask"}
	asks.set(item("1", `{"q":"ship?"}`))
	board := &fakeSource{kind: "workbench"}
	p := r.publisherWith(Config{Latency: lat}, advancingSource{asks, r, 20 * time.Millisecond}, board)
	start := r.clock()
	r.cycle(p)
	want := []kindStamp{{"relay", "owner_ask", start, start.Add(20 * time.Millisecond), true}}
	wantStamps(t, "written kinds (not the one with nothing written)", lat.written(), want)
	// Nothing changed: no write, no stamp of one.
	r.advance(time.Second)
	r.cycle(p)
	wantStamps(t, "written kinds after an unchanged cycle", lat.written(), want)
}

// TestSliceSaveResolvesAppliedSaved: an ask_answer applied before a cycle
// that saves owner_ask gives applied_saved and read_saved through the real
// recorder, and nudge_saved at the same moment; the read_saved is read → done
// of the same action.
func TestSliceSaveResolvesAppliedSaved(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	rec := measure.New(r.st, r.clock)
	asks := &fakeSource{kind: "owner_ask"}
	asks.set(item("1", `{"q":"ship?","answered":true}`))
	p := r.publisherWith(Config{Latency: rec}, advancingSource{asks, r, 100 * time.Millisecond})
	read := r.clock()
	r.advance(30 * time.Millisecond)
	rec.Applied("relay", "", read, r.clock(), []string{"owner_ask"}, "", false)
	r.advance(10 * time.Millisecond)
	r.cycle(p)
	if err := rec.Flush(); err != nil {
		t.Fatal(err)
	}
	rows, err := r.st.LatencyStats(read.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	want := []state.LatencyRow{
		{Step: state.StepAppliedSaved, Transport: "relay", P50: ms(110), P90: ms(110), Samples: 1},
		{Step: state.StepNudgeSaved, Transport: "relay", P50: ms(110), P90: ms(110), Samples: 1}, // the same handling
		{Step: state.StepReadApplied, Transport: "relay", P50: ms(30), P90: ms(30), Samples: 1},
		{Step: state.StepReadSaved, Transport: "relay", P50: ms(140), P90: ms(140), Samples: 1},
	}
	if !slices.Equal(rows, want) {
		t.Fatalf("rows\n got  %+v\n want %+v", rows, want)
	}
}

func TestNoLatencyIsANoOp(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	asks := &fakeSource{kind: "owner_ask"}
	asks.set(item("1", `{}`))
	rep := r.cycle(r.publisher(asks)) // Latency nil: nothing to call
	if rep.Saved != 1 || len(r.live()) != 1 {
		t.Fatalf("the cycle did not write its slice: %+v, %d live", rep, len(r.live()))
	}
}

// TestApplyMidCycleBeforeTheKindsReadIsCreditedByThatCycle: the stamp is the
// time the kind's own source read began, not the cycle's start. An apply
// that lands while an earlier kind is read is published (and credited) by
// this cycle; one that lands during the kind's own read waits for the next.
func TestApplyMidCycleBeforeTheKindsReadIsCreditedByThatCycle(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	rec := measure.New(r.st, r.clock)
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	asks := &fakeSource{kind: "owner_ask"} // read first (urgent)
	asks.set(item("1", `{}`))
	board := &fakeSource{kind: "workbench"} // read later
	board.set(item("1", `{"v":1}`))
	cycleStart := r.clock()
	asks.during = func() { // mid-cycle, before workbench is read
		r.advance(ms(10))
		rec.Applied("relay", "", cycleStart, r.clock(), []string{"workbench"}, "", false)
		r.advance(ms(10))
	}
	board.during = func() { // during workbench's own read: not seen by it
		rec.Applied("relay", "", r.clock(), r.clock(), []string{"workbench"}, "", false)
		r.advance(ms(5))
	}
	p := r.publisherWith(Config{Latency: rec}, asks, board)
	r.cycle(p)
	if err := rec.Flush(); err != nil {
		t.Fatal(err)
	}
	stats := func() map[string]int {
		rows, err := r.st.LatencyStats(cycleStart.Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int{}
		for _, row := range rows {
			out[row.Step] = row.Samples
		}
		return out
	}
	if s := stats(); s[state.StepReadSaved] != 1 || s[state.StepAppliedSaved] != 1 {
		t.Fatalf("after the first cycle %+v, want the mid-cycle apply resolved alone", s)
	}
	asks.during, board.during = nil, nil
	board.set(item("1", `{"v":2}`))
	r.advance(time.Second)
	r.cycle(p)
	if err := rec.Flush(); err != nil {
		t.Fatal(err)
	}
	if s := stats(); s[state.StepReadSaved] != 2 || s[state.StepAppliedSaved] != 2 {
		t.Fatalf("after the second cycle %+v, want the late apply resolved by it", s)
	}
}

// switchingTransport turns into CloudKit once its first save returns: a
// switch in the middle of a cycle.
type switchingTransport struct {
	*memfake.Fake
	kind transport.Kind
}

func (s *switchingTransport) Kind() transport.Kind { return s.kind }
func (s *switchingTransport) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	outs, err := s.Fake.Save(ctx, items)
	s.kind = transport.KindCloudKit
	return outs, err
}

func TestSaveStampTaggedWithTheTransportOfTheWrite(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	lat := &fakeSaveLatency{}
	asks := &fakeSource{kind: "owner_ask"}
	asks.set(item("1", `{}`))
	p := r.publisherWith(Config{Latency: lat}, asks)
	p.c.Transport = &switchingTransport{Fake: r.tr, kind: transport.KindRelay}
	r.cycle(p)
	if len(lat.kinds) != 1 || lat.kinds[0].transport != "relay" || len(lat.records) != 1 || lat.records[0].transport != "relay" {
		t.Fatalf("stamps %+v, want one of the kind and one of its record, tagged relay (the transport the save went to)", lat)
	}
}

// TestCycleStampsEachKindAtItsOwnEnd: every kind a cycle handled, written or
// not, is stamped with its own read start and the clock when it settled, not
// the cycle's end; a kind kept back by the spacing is not.
func TestCycleStampsEachKindAtItsOwnEnd(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	lat := &fakeSaveLatency{}
	asks := &fakeSource{kind: "owner_ask"}
	asks.set(item("1", `{"q":"ship?"}`))
	board := &fakeSource{kind: "workbench"}
	p := r.publisherWith(Config{Latency: lat}, advancingSource{asks, r, 20 * time.Millisecond}, advancingSource{board, r, 5 * time.Millisecond})
	start := r.clock()
	r.cycle(p)
	asksEnd := start.Add(20 * time.Millisecond)
	wantStamps(t, "kind stamps", lat.kinds, []kindStamp{
		{"relay", "owner_ask", start, asksEnd, true},
		{"relay", "workbench", asksEnd, asksEnd.Add(5 * time.Millisecond), false},
	})
	// Within owner_ask's spacing (it just wrote): only workbench is handled.
	lat.reset()
	r.cycle(p)
	if len(lat.kinds) != 1 || lat.kinds[0].kind != "workbench" || len(lat.records) != 0 {
		t.Fatalf("within the spacing: %+v, want workbench alone", lat)
	}
	// Unchanged and past the spacing: both handled again, nothing written.
	r.advance(time.Second)
	lat.reset()
	r.cycle(p)
	if len(lat.kinds) != 2 || len(lat.written()) != 0 {
		t.Fatalf("an unchanged cycle: %+v, want both kinds, none written", lat.kinds)
	}
}

// TestCycleStampsEachRecord: each record a cycle found as published, or
// saved, is stamped at its own moment, before its kind. A record without an
// id is its kind: it has the kind stamp alone.
func TestCycleStampsEachRecord(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	src := &fakeSource{kind: "workbench"}
	src.set(item("1", `{"v":1}`), item("2", `{"v":1}`))
	r.cycle(r.publisher(src))
	src.set(item("1", `{"v":2}`), item("2", `{"v":1}`))
	r.advance(time.Second)
	lat := &fakeSaveLatency{}
	slow := &slowWrites{Fake: r.tr, r: r, d: 7 * time.Millisecond}
	p := r.publisherWith(Config{Latency: lat, Transport: slow}, advancingSource{src, r, 5 * time.Millisecond})
	start := r.clock()
	r.cycle(p)
	read, saved := start.Add(5*time.Millisecond), start.Add(12*time.Millisecond)
	wantStamps(t, "record stamps", lat.records, []recordStamp{
		{"relay", "workbench", "2", start, read, false},
		{"relay", "workbench", "1", start, saved, true},
	})
	wantStamps(t, "kind stamps", lat.kinds, []kindStamp{{"relay", "workbench", start, saved, true}})

	hb := &fakeSource{kind: KindHeartbeat}
	hb.set(item("", `{"v":1}`))
	lat.reset()
	p = r.publisherWith(Config{Latency: lat}, hb)
	r.cycle(p)
	r.advance(time.Second)
	r.cycle(p)
	if len(lat.records) != 0 || len(lat.kinds) != 2 || !lat.kinds[0].wrote || lat.kinds[1].wrote {
		t.Fatalf("a record without an id: %+v, want its two kind stamps only", lat)
	}
}

// failingSave fails every Save.
type failingSave struct {
	*memfake.Fake
	err error
}

func (f *failingSave) Save(context.Context, []transport.SaveItem) ([]transport.Outcome, error) {
	return nil, f.err
}

// TestCycleFailedKindStampsNothing: a kind whose source or save failed, that
// keeps what is published, or that the spacing deferred was not handled:
// neither it nor any record of it, an unchanged one included, is stamped.
func TestCycleFailedKindStampsNothing(t *testing.T) {
	cases := map[string]func(r *rig, src *fakeSource, c *Config){
		"save failed": func(r *rig, src *fakeSource, c *Config) {
			src.set(item("1", `{"v":2}`), item("2", `{"v":1}`))
			c.Transport = &failingSave{r.tr, errors.New("boom")}
		},
		"source failed": func(_ *rig, src *fakeSource, _ *Config) { src.fail(errors.New("boom")) },
		"kept":          func(_ *rig, src *fakeSource, _ *Config) { src.fail(ErrKeepPublished) },
	}
	for name, setUp := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, transport.KindRelay)
			src := &fakeSource{kind: "workbench"}
			src.set(item("1", `{"v":1}`), item("2", `{"v":1}`))
			r.cycle(r.publisher(src))
			r.advance(time.Second)
			lat := &fakeSaveLatency{}
			c := Config{Latency: lat}
			setUp(r, src, &c)
			_, _ = r.publisherWith(c, src).Cycle(context.Background(), nil) // the failure is the case
			if len(src.readTimes()) != 2 {
				t.Fatalf("the kind was read %d times, want 2", len(src.readTimes()))
			}
			if len(lat.kinds) != 0 || len(lat.records) != 0 {
				t.Fatalf("stamps %+v, want none", lat)
			}
		})
	}
	t.Run("deferred", func(t *testing.T) {
		r := newRig(t, transport.KindRelay)
		src := &fakeSource{kind: "workbench"}
		src.set(item("1", `{"v":1}`))
		lat := &fakeSaveLatency{}
		p := r.publisherWith(Config{Latency: lat}, src)
		r.cycle(p)
		lat.reset()
		src.set(item("1", `{"v":2}`))
		if rep := r.cycle(p); len(rep.Deferred) != 1 {
			t.Fatalf("cycle = %+v, want the kind deferred", rep)
		}
		if len(lat.kinds) != 0 || len(lat.records) != 0 {
			t.Fatalf("stamps %+v, want none", lat)
		}
	})
}

// TestCycleKeptRecordStampsItsSiblings: a record its source could not rebuild
// (Item.Keep) leaves its kind unfinished, so the kind is not stamped; the
// other records were published and are.
func TestCycleKeptRecordStampsItsSiblings(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	lat := &fakeSaveLatency{}
	src := &fakeSource{kind: "workbench"}
	src.set(item("1", `{"v":1}`), Item{ID: "2", Keep: true})
	p := r.publisherWith(Config{Latency: lat}, src)
	start := r.clock()
	r.cycle(p)
	if len(lat.kinds) != 0 {
		t.Fatalf("kind stamps %+v, want none", lat.kinds)
	}
	wantStamps(t, "record stamps", lat.records, []recordStamp{{"relay", "workbench", "1", start, start, true}})
}

// refusing is a transport whose Saves refuse the record name (its wire name)
// and take the others.
func refusing(f *memfake.Fake, name string) *stuckWrite {
	tr := newStuckWrite(f, "save")
	tr.refuseRecord = name
	close(tr.answer)
	return tr
}

// TestCycleSkippedRecordGivesNoKindStamp: a changed record the transport
// refused did not reach the phone, so its kind is not stamped, also when
// another record of it was saved; the records that were handled are.
func TestCycleSkippedRecordGivesNoKindStamp(t *testing.T) {
	for name, saved := range map[string]bool{"alone": false, "beside a saved one": true} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, transport.KindRelay)
			src := &fakeSource{kind: "workbench"}
			src.set(item("1", `{"v":1}`), item("2", `{"v":1}`))
			r.cycle(r.publisher(src))
			r.advance(time.Second)
			at := r.clock()
			items := []Item{item("1", `{"v":2}`), item("2", `{"v":1}`)}
			want := []recordStamp{{"relay", "workbench", "2", at, at, false}}
			if saved {
				items = append(items, item("3", `{"v":1}`))
				want = append(want, recordStamp{"relay", "workbench", "3", at, at, true})
			}
			src.set(items...)
			lat := &fakeSaveLatency{}
			tr := refusing(r.tr, r.wireName("workbench-1"))
			p := r.publisherWith(Config{Latency: lat, Transport: tr}, src)
			if rep := r.cycle(p); len(rep.Skipped) != 1 {
				t.Fatalf("cycle = %+v, want one record refused", rep)
			}
			if len(lat.kinds) != 0 {
				t.Errorf("kind stamps %+v, want none", lat.kinds)
			}
			wantStamps(t, "record stamps", lat.records, want)
			// The retry gets it through: the kind is handled.
			tr.refuseRecord = ""
			r.advance(time.Second)
			lat.reset()
			r.cycle(p)
			if len(lat.written()) != 1 {
				t.Errorf("kind stamps after the retry %+v, want one, written", lat.kinds)
			}
		})
	}
}

// TestCycleDeleteCountsAsWrite: a cycle that only deletes a record of the
// kind wrote it.
func TestCycleDeleteCountsAsWrite(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	lat := &fakeSaveLatency{}
	src := &fakeSource{kind: "workbench"}
	src.set(item("1", `{"v":1}`))
	p := r.publisherWith(Config{Latency: lat}, src)
	r.cycle(p)
	lat.reset()
	src.set()
	r.advance(time.Second)
	at := r.clock()
	if rep := r.cycle(p); rep.Deleted != 1 || rep.Saved != 0 {
		t.Fatalf("cycle = %+v, want one delete alone", rep)
	}
	wantStamps(t, "kind stamps", lat.kinds, []kindStamp{{"relay", "workbench", at, at, true}})
	if len(lat.records) != 0 {
		t.Fatalf("record stamps %+v, want none", lat.records)
	}
}

// TestUnchangedCycleResolvesNudgeSaved: through the real recorder, an apply
// whose kind's next cycle writes nothing still gets its nudge_saved.
func TestUnchangedCycleResolvesNudgeSaved(t *testing.T) {
	r := newRig(t, transport.KindRelay)
	rec := measure.New(r.st, r.clock)
	board := &fakeSource{kind: "workbench"}
	board.set(item("1", `{"v":1}`))
	p := r.publisherWith(Config{Latency: rec}, advancingSource{board, r, 10 * time.Millisecond})
	r.cycle(p)
	r.advance(time.Second)
	applied := r.clock()
	rec.Applied("relay", "board_target_create", applied, applied, []string{"workbench"}, "", false)
	r.advance(30 * time.Millisecond)
	r.cycle(p) // same payload: no write
	if err := rec.Flush(); err != nil {
		t.Fatal(err)
	}
	rows, err := r.st.LatencyStatsByKind(applied.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var got []state.LatencyRow
	for _, row := range rows {
		if row.Step == state.StepNudgeSaved {
			got = append(got, row)
		}
	}
	d := 40 * time.Millisecond
	want := []state.LatencyRow{{Step: state.StepNudgeSaved, Transport: "relay", Kind: "board_target_create", P50: d, P90: d, Samples: 1}}
	if !slices.Equal(got, want) {
		t.Fatalf("nudge_saved rows %+v, want %+v", got, want)
	}
}

// kindRows is the recorder's flushed samples of kind (the action), by step.
func kindRows(t *testing.T, r *rig, rec *measure.Recorder, kind string) []state.LatencyRow {
	t.Helper()
	if err := rec.Flush(); err != nil {
		t.Fatal(err)
	}
	rows, err := r.st.LatencyStatsByKind(r.clock().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(rows, func(row state.LatencyRow) bool {
		return row.Kind != kind || row.Step == state.StepReadApplied
	})
}

// TestCycleStaleRecordDoesNotCloseApply: a cycle that starts after an apply
// but publishes a payload its source read before the action itself was read
// does not show the apply's result, so it closes no wait on that record, saved
// or not. A record read after the action does, also while it was still being
// applied, and one without a read time of its own counts from the cycle's read
// of the kind.
func TestCycleStaleRecordDoesNotCloseApply(t *testing.T) {
	const action = "session_chat_request"
	for _, tc := range []struct {
		name    string
		readAt  time.Duration // of the item's own read, from the action's
		unset   bool
		changed bool // the cycle saves the record
		want    []string
	}{
		{name: "read before, saved", readAt: -time.Millisecond, changed: true},
		{name: "read before, unchanged", readAt: -time.Millisecond},
		{name: "read with the action, saved", changed: true},
		{name: "read after, saved", readAt: time.Millisecond, changed: true,
			want: []string{state.StepAppliedSaved, state.StepNudgeSaved, state.StepReadSaved}},
		{name: "read after, unchanged", readAt: time.Millisecond, want: []string{state.StepNudgeSaved}},
		{name: "read after the apply, saved", readAt: time.Second + time.Millisecond, changed: true,
			want: []string{state.StepAppliedSaved, state.StepNudgeSaved, state.StepReadSaved}},
		{name: "no read time, saved", unset: true, changed: true,
			want: []string{state.StepAppliedSaved, state.StepNudgeSaved, state.StepReadSaved}},
		{name: "no read time, unchanged", unset: true, want: []string{state.StepNudgeSaved}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, transport.KindRelay)
			rec := measure.New(r.st, r.clock)
			feed := &fakeSource{kind: KindSessionChat}
			feed.set(item("7", `{"v":1}`))
			p := r.publisherWith(Config{Latency: rec}, feed)
			r.cycle(p)
			r.advance(time.Minute)
			applied := r.clock()
			read := applied.Add(-time.Second)
			rec.Applied("relay", action, read, applied, []string{string(KindSessionChat)}, "7", false)

			it := item("7", `{"v":1}`)
			if tc.changed {
				it = item("7", `{"v":2}`)
			}
			if !tc.unset {
				it.ReadAt = read.Add(tc.readAt)
			}
			feed.set(it)
			r.advance(30 * time.Millisecond)
			if rep := r.cycle(p); (rep.Saved == 1) != tc.changed {
				t.Fatalf("the cycle saved %d records, changed %v", rep.Saved, tc.changed)
			}
			var got []string
			for _, row := range kindRows(t, r, rec, action) {
				got = append(got, row.Step)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("samples %v, want %v", got, tc.want)
			}
		})
	}
}

// feedRig is a publisher of one session_chat feed whose record 7 is published.
type feedRig struct {
	*rig
	feed *fakeSource
	rec  *measure.Recorder
	p    *Publisher
}

func newFeedRig(t *testing.T, tr transport.Transport) *feedRig {
	t.Helper()
	f := &feedRig{rig: newRig(t, transport.KindRelay), feed: &fakeSource{kind: KindSessionChat}}
	f.rec = measure.New(f.st, f.clock)
	f.feed.set(item("7", `{"v":1}`))
	f.p = f.publisherWith(Config{Latency: f.rec, Transport: tr}, f.feed)
	f.cycle(f.p)
	f.advance(time.Minute)
	return f
}

const chatRequest = "session_chat_request"

// apply is one chat request for record 7, read and applied now.
func (f *feedRig) apply() {
	now := f.clock()
	f.rec.Applied("relay", chatRequest, now, now, []string{string(KindSessionChat)}, "7", false)
	f.advance(10 * time.Millisecond)
}

// read is the source's read of record 7 that began now and found payload; a
// changed one is stored and nudged, an unchanged one noted, as the hub wires.
func (f *feedRig) read(payload string, changed bool) {
	at := f.clock()
	it := item("7", payload)
	it.ReadAt = at
	f.feed.set(it)
	f.advance(10 * time.Millisecond)
	if changed {
		f.p.PublishSoon(KindSessionChat)
		return
	}
	f.p.NoteRead(KindSessionChat, "7", at)
}

func (f *feedRig) wantSteps(when string, want ...string) {
	f.t.Helper()
	var got []string
	for _, row := range kindRows(f.t, f.rig, f.rec, chatRequest) {
		if row.Samples != 1 {
			f.t.Fatalf("%s: row %+v, want one sample", when, row)
		}
		got = append(got, row.Step)
	}
	if !slices.Equal(got, want) {
		f.t.Fatalf("%s: samples %v, want %v", when, got, want)
	}
}

// TestNoteReadClosesUnchangedReRead: a source's re-read that found its
// published record unchanged closes the apply whose action was read before it,
// with no cycle; a read that began with the action, or of another record,
// closes nothing.
func TestNoteReadClosesUnchangedReRead(t *testing.T) {
	f := newFeedRig(t, nil)
	read := f.clock()
	f.apply()
	f.p.NoteRead(KindSessionChat, "7", read)
	f.p.NoteRead(KindSessionChat, "8", f.clock())
	f.wantSteps("a stale read or another record's")
	f.read(`{"v":1}`, false) // 20 ms after the apply
	want := []state.LatencyRow{{Step: state.StepNudgeSaved, Transport: "relay", Kind: chatRequest,
		P50: 20 * time.Millisecond, P90: 20 * time.Millisecond, Samples: 1}}
	if got := kindRows(t, f.rig, f.rec, chatRequest); !slices.Equal(got, want) {
		t.Fatalf("after an unchanged re-read\n got  %+v\n want %+v", got, want)
	}
	f.advance(time.Second)
	f.read(`{"v":1}`, false)
	if got := kindRows(t, f.rig, f.rec, chatRequest); !slices.Equal(got, want) {
		t.Fatalf("a second NoteRead added\n got  %+v\n want %+v", got, want)
	}

	f.publisherWith(Config{}).NoteRead(KindSessionChat, "7", read) // no recorder: a no-op
}

// TestNoteReadAndCycleCloseOnce: a cycle's stamp and a NoteRead of one record,
// in either order: the first closes the wait, the other finds none.
func TestNoteReadAndCycleCloseOnce(t *testing.T) {
	t.Run("the re-read first", func(t *testing.T) {
		f := newFeedRig(t, nil)
		f.apply()
		f.read(`{"v":1}`, false)
		f.wantSteps("after the re-read", state.StepNudgeSaved)
		f.cycle(f.p)
		f.wantSteps("after the cycle", state.StepNudgeSaved)
	})
	t.Run("the cycle first", func(t *testing.T) {
		all := []string{state.StepAppliedSaved, state.StepNudgeSaved, state.StepReadSaved}
		f := newFeedRig(t, nil)
		f.apply()
		f.read(`{"v":2}`, true)
		f.cycle(f.p)
		f.wantSteps("after the cycle", all...)
		f.read(`{"v":2}`, false)
		f.wantSteps("after the re-read", all...)
	})
}

// failOnce refuses whole every Save while fail is set.
type failOnce struct {
	*memfake.Fake
	fail bool
}

func (f *failOnce) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	if f.fail {
		return nil, errors.New("boom")
	}
	return f.Fake.Save(ctx, items)
}

// TestNoteReadWaitsForTheHeldSave: while a changed record is stored but not
// saved (the publisher is held, or its save failed), an unchanged re-read of
// it closes nothing: the phone does not have it. The save closes the wait with
// all its steps.
func TestNoteReadWaitsForTheHeldSave(t *testing.T) {
	all := []string{state.StepAppliedSaved, state.StepNudgeSaved, state.StepReadSaved}
	t.Run("paused", func(t *testing.T) {
		f := newFeedRig(t, nil)
		f.p.PauseFor("test")
		f.apply()
		f.read(`{"v":2}`, true)
		f.read(`{"v":2}`, false)
		f.wantSteps("while paused")
		f.p.ResumeFor("test")
		f.cycle(f.p)
		f.wantSteps("after the save", all...)
	})
	t.Run("failed", func(t *testing.T) {
		tr := &failOnce{Fake: memfake.New(transport.KindRelay, time.Now)}
		f := newFeedRig(t, tr)
		f.apply()
		f.read(`{"v":2}`, true)
		tr.fail = true
		_, _ = f.p.Cycle(context.Background(), nil) // the failure is the case
		f.read(`{"v":2}`, false)
		f.wantSteps("after the failed save")
		tr.fail = false
		f.cycle(f.p)
		f.wantSteps("after the save", all...)
	})
}

// TestNoteReadAfterARestartOrAPause: what an earlier run of the hub, or the
// publisher before a pause (a transport switch may be in it), published is
// not taken as published until a cycle found it so.
func TestNoteReadAfterARestartOrAPause(t *testing.T) {
	for _, name := range []string{"restart", "pause"} {
		t.Run(name, func(t *testing.T) {
			f := newFeedRig(t, nil)
			if name == "restart" {
				f.p = f.publisherWith(Config{Latency: f.rec}, f.feed)
			} else {
				f.p.PauseFor("test")
				f.p.ResumeFor("test")
			}
			f.apply()
			f.read(`{"v":1}`, false)
			f.wantSteps("before the full diff")
			f.cycle(f.p)
			f.wantSteps("after it", state.StepNudgeSaved)
		})
	}
}

// TestNoteReadDuringACycle: a re-read that ends while a cycle has the kind
// closes the wait when it saw the published payload; one that saw a newer
// payload than the cycle's closes nothing, the next cycle's save does.
func TestNoteReadDuringACycle(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{false: "same payload", true: "changed meanwhile"}[changed], func(t *testing.T) {
			f := newFeedRig(t, nil)
			f.apply()
			f.feed.during = func() { // after Items took the old payload
				f.feed.during = nil
				if changed {
					f.read(`{"v":2}`, true)
					f.read(`{"v":2}`, false)
					return
				}
				f.read(`{"v":1}`, false)
			}
			old := item("7", `{"v":1}`)
			old.ReadAt = f.clock().Add(-time.Minute)
			f.feed.set(old)
			f.cycle(f.p)
			if !changed {
				f.wantSteps("after the cycle", state.StepNudgeSaved)
				return
			}
			f.wantSteps("after the cycle of the old payload")
			f.advance(time.Minute - time.Second)
			f.cycle(f.p)
			f.wantSteps("after the next", state.StepAppliedSaved, state.StepNudgeSaved, state.StepReadSaved)
		})
	}
}

// TestNoteReadDuringTheSaveOfItsPayload: a chat request that lands while a
// cycle saves the changed feed, whose payload was read before the request: the
// re-read that finds the same bytes during that cycle closes the wait when the
// cycle ends, with nudge_saved alone, as the save itself was not the
// request's. A finished session's feed gets no further read to close it.
func TestNoteReadDuringTheSaveOfItsPayload(t *testing.T) {
	f := newFeedRig(t, nil)
	f.read(`{"v":2}`, true)
	f.feed.during = func() {
		f.feed.during = nil
		f.apply()
		f.read(`{"v":2}`, false)
		f.wantSteps("before the save")
	}
	if rep := f.cycle(f.p); rep.Saved != 1 {
		t.Fatalf("the cycle saved %d records, want 1", rep.Saved)
	}
	f.wantSteps("after the save", state.StepNudgeSaved)
}

// TestNoteReadReadsTheClockUnderTheLock: a time read before Publisher.mu is
// taken could be older than a save that landed meanwhile.
func TestNoteReadReadsTheClockUnderTheLock(t *testing.T) {
	f := newFeedRig(t, nil)
	reads := 0
	f.p.clock = func() time.Time {
		reads++
		if f.p.mu.TryLock() {
			f.p.mu.Unlock()
			t.Error("NoteRead read the clock without holding Publisher.mu")
		}
		return f.clock()
	}
	f.p.NoteRead(KindSessionChat, "7", f.clock())
	if reads != 1 {
		t.Fatalf("NoteRead read the clock %d times, want 1", reads)
	}
}
