package slices

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/relay"
)

// The relay batch (batch.go) under a pause, a refusal of the whole transport
// and the heartbeat's two places.

// stuckBatch is a publisher of the batched kinds whose first batch hangs in
// its Save.
func stuckBatch(t *testing.T, lat SaveLatency) (b *batchRig, p *Publisher, tr *stuckWrite) {
	t.Helper()
	b = newBatchRig(t, transport.KindRelay, batched...)
	tr = newStuckWrite(b.rig.tr, "save")
	return b, b.publisherWith(Config{Transport: tr, Latency: lat}, b.all...), tr
}

// A batch that answers within the pause's grace is recorded for each of its
// kinds, with its latency stamps and its refused record (whose kind has no
// stamp); the delete one of them
// still had to send does not go out.
func TestPauseLetsABatchThatAnswersFinish(t *testing.T) {
	lat := &fakeSaveLatency{}
	b, p, tr := stuckBatch(t, lat)
	b.src["digest"].set(item("gone", `{"v":1}`))
	b.cycle(b.publisher(b.src["digest"]))
	b.src["digest"].set(item("1", `{"v":2}`), item("2", `{"v":2}`))
	tr.refuseRecord = b.wireName("digest-2")
	b.advance(time.Second)

	rep, err := pauseDuringWrite(t, p, tr, true)
	if err != nil {
		t.Fatalf("a cycle ended by a pause = %v, want no error", err)
	}
	if !rep.Aborted || !slices.Equal(rep.Unfinished, []Kind{"digest"}) || rep.Saved != 3 || rep.Deleted != 0 || rep.Stop != nil {
		t.Errorf("cycle = %+v; want the batch saved and digest unfinished for its delete", rep)
	}
	for _, k := range batched {
		if b.hashOf(k) == "" {
			t.Errorf("%s is in the zone and not recorded", k)
		}
	}
	if _, ok := b.live()[b.wireName("digest-gone")]; !ok {
		t.Error("a delete went out after the pause")
	}
	at := b.clock()
	// Two kind stamps for three saved kinds: a kind with a skipped record
	// (the refused digest) gets no kind stamp.
	wantStamps(t, "kind stamps", lat.kinds, []kindStamp{
		{"relay", "target", at, at, true},
		{"relay", "workbench", at, at, true},
	})
	wantStamps(t, "record stamps", sortedRecords(lat), []recordStamp{
		{"relay", "digest", "1", at, at, true},
		{"relay", "target", "1", at, at, true},
		{"relay", "workbench", "1", at, at, true},
	})
	if _, ok := p.StuckSince(); !ok {
		t.Error("the kind with a refused record is not stuck")
	}
}

// A batch that never answers is cancelled once the grace is over: nothing of
// it is recorded, whether it reached the zone or not, and no kind of it counts
// as failed. The resume's full diff, or a restarted daemon's, saves them all.
func TestPauseCancelsABatchThatNeverAnswers(t *testing.T) {
	for name, landed := range map[string]bool{"never sent": false, "answer lost": true} {
		for _, restart := range []bool{false, true} {
			if restart {
				name += ", restarted"
			}
			t.Run(name, func(t *testing.T) {
				b, p, tr := stuckBatch(t, nil)
				tr.landed = landed
				rep, err := pauseDuringWrite(t, p, tr, false)
				if err != nil {
					t.Fatalf("a cycle ended by a pause = %v, want no error", err)
				}
				if !rep.Aborted || !slices.Equal(rep.Unfinished, batched) || rep.Stop != nil || len(rep.Errors) != 0 || len(rep.Failed) != 0 || rep.Saved != 0 || len(rep.retried()) != 0 {
					t.Errorf("cycle = %+v; want aborted, the whole batch unfinished, no failure", rep)
				}
				b.wantNothingRecorded(batched...)
				if at, ok := p.StuckSince(); ok {
					t.Errorf("a kind of the batch counts as stuck since %v", at)
				}
				if len(p.alone) != 0 {
					t.Errorf("alone = %v, want the kinds to share a batch again", p.alone)
				}
				if at, ok := p.LastPublishAt(); ok {
					t.Errorf("last publish = %v in a cycle that published nothing", at)
				}
				p.ResumeFor("switch")
				if restart {
					p = b.publisherWith(Config{Transport: tr}, b.all...)
				}
				if rep := b.cycle(p); rep.Saved != 3 || len(b.live()) != 3 {
					t.Errorf("the next full diff = %+v, %d live records; want all three", rep, len(b.live()))
				}
			})
		}
	}
}

// A pause while the batch is still collected sends nothing: the kinds already
// read are unfinished like the one being read.
func TestPauseWhileABatchIsCollectedSendsNothing(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	p := b.publisherWith(Config{Transport: b.tr}, b.all...)
	during, paused := pauseOnce(&p)
	b.src["workbench"].during = during // the last kind read
	rep, err := p.Cycle(context.Background(), nil)
	<-paused
	got := slices.Clone(rep.Unfinished)
	slices.Sort(got)
	if want := []Kind{"digest", "target", "workbench"}; err != nil || !rep.Aborted || !slices.Equal(got, want) {
		t.Errorf("cycle = %+v, %v; want %v unfinished and no error", rep, err, want)
	}
	b.wantSaved()
	b.wantNothingRecorded(batched...)
	if len(rep.retried()) != 0 || len(p.alone) != 0 {
		t.Errorf("retried = %v, alone = %v; want no kind counted as failed", rep.retried(), p.alone)
	}
	if at, ok := p.StuckSince(); ok {
		t.Errorf("a kind counts as stuck since %v", at)
	}
}

// #3866 for a batch: every record refused unavailable, whichever its kind, is
// the transport not answering. The cycle stops, names the batch's first record
// and leaves the later kinds unread. The kinds of it go on their own next.
func TestBatchRefusedWholeStopsTheCycle(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, append([]Kind{"owner_ask"}, batched...)...)
	tr := &outcomeTransport{Fake: b.rig.tr, refuse: map[string]error{}}
	for _, k := range batched {
		tr.refuse[b.wireName(string(k)+"-1")] = transport.ErrUnavailable
	}
	p := b.publisherWith(Config{Transport: tr}, b.all...)
	rep, err := p.Cycle(context.Background(), nil)
	if !errors.Is(err, transport.ErrUnavailable) || !errors.Is(rep.Stop, transport.ErrUnavailable) || rep.FirstRefused != "target-1" {
		t.Fatalf("cycle = %+v, %v; want a stop that names target-1", rep, err)
	}
	if rep.Saved != 1 || len(rep.Skipped) != 0 || !slices.Equal(rep.Unfinished, batched) {
		t.Errorf("cycle = %+v; want the ask saved, the batch unfinished and nothing skipped", rep)
	}
	b.wantNothingRecorded(batched...)
	alone := slices.Clone(p.alone)
	slices.Sort(alone)
	if want := []Kind{"digest", "target", "workbench"}; !slices.Equal(alone, want) {
		t.Errorf("alone = %v, want %v in any order", alone, want)
	}
	clear(tr.refuse)
	b.advance(time.Second)
	if rep := b.cycle(p); rep.Saved != 3 || len(p.alone) != 0 {
		t.Errorf("once the transport answers = %+v, alone %v", rep, p.alone)
	}
}

// The relay's own failure of an op among a batch's refusals is no refusal of
// the transport (#1872): the records are skipped, the cycle goes on.
func TestBatchRelayInternalOutcomeDoesNotStopTheCycle(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	tr := &outcomeTransport{Fake: b.rig.tr, refuse: map[string]error{
		b.wireName("target-1"): transport.ErrUnavailable, b.wireName("digest-1"): relay.ErrRelayInternal, b.wireName("workbench-1"): transport.ErrUnavailable}}
	if rep := b.cycle(b.publisherWith(Config{Transport: tr}, b.all...)); len(rep.Skipped) != 3 || rep.Stop != nil || rep.FirstRefused != "" {
		t.Errorf("cycle = %+v, want three skips", rep)
	}
}

// One kind whose records are always refused unavailable in their outcomes
// starves no other: in a batch they are its skips, and its own save, which
// stops the cycle, goes last.
func TestBatchKindRefusedInItsOutcomesStarvesNoOther(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	tr := &outcomeTransport{Fake: b.rig.tr, refuse: map[string]error{b.wireName("target-1"): transport.ErrUnavailable}}
	p := b.publisherWith(Config{Transport: tr}, b.all...)
	if rep := b.cycle(p); rep.Saved != 2 || !slices.Equal(rep.Skipped, []string{"target-1"}) {
		t.Fatalf("in a batch = %+v, want target-1 skipped", rep)
	}
	for range 3 {
		b.advance(time.Second)
		_, _ = p.Cycle(context.Background(), []Kind{"target"}) // on its own: refused whole
		b.change(batched...)
		b.advance(time.Second)
		rep, err := p.Cycle(context.Background(), nil)
		if !errors.Is(err, transport.ErrUnavailable) || rep.Saved != 2 || !slices.Equal(rep.Unfinished, []Kind{"target"}) || rep.FirstRefused != "target-1" {
			t.Fatalf("cycle = %+v, %v; want the others saved and target alone unfinished", rep, err)
		}
	}
}

// A heartbeat whose own save fails goes last until it is saved, like any other
// failing kind: the rest, the urgent kinds too, are saved in that cycle. One
// save puts it first again.
func TestBatchFailedHeartbeatGoesLastUntilSaved(t *testing.T) {
	kinds := append([]Kind{KindHeartbeat, "owner_ask"}, batched...)
	b := newBatchRig(t, transport.KindRelay, kinds...)
	p := b.filled()
	next := func() (CycleReport, error) {
		b.tr.reset()
		b.change(kinds...)
		b.advance(time.Second)
		return p.Cycle(context.Background(), nil)
	}
	b.tr.refuseKind = map[Kind]error{KindHeartbeat: transport.ErrUnavailable}
	if _, err := next(); !errors.Is(err, transport.ErrUnavailable) {
		t.Fatalf("the first failure = %v, want unavailable", err)
	}
	b.wantSaved("heartbeat") // healthy until now, so it went first

	for range 2 {
		rep, err := next()
		if !errors.Is(err, transport.ErrUnavailable) || rep.Saved != 4 || !slices.Equal(rep.Unfinished, []Kind{KindHeartbeat}) {
			t.Fatalf("cycle = %+v, %v; want the others saved and the heartbeat alone unfinished", rep, err)
		}
		b.wantSaved("owner_ask", "target+digest+workbench", "heartbeat")
	}

	b.tr.refuseKind = nil
	if _, err := next(); err != nil {
		t.Fatal(err)
	}
	b.wantSaved("owner_ask", "target+digest+workbench", "heartbeat")
	if _, err := next(); err != nil {
		t.Fatal(err)
	}
	b.wantSaved("heartbeat", "owner_ask", "target+digest+workbench")
}

// The same for a heartbeat refused in its record's outcome: its save is its one
// record, so that is a write refused whole (#3866).
func TestBatchHeartbeatRefusedInItsOutcomeGoesLast(t *testing.T) {
	kinds := append([]Kind{KindHeartbeat, "owner_ask"}, batched...)
	b := newBatchRig(t, transport.KindRelay, kinds...)
	tr := &outcomeTransport{Fake: b.rig.tr, refuse: map[string]error{b.wireName("heartbeat"): transport.ErrUnavailable}}
	p := b.publisherWith(Config{Transport: tr}, b.all...)
	if rep, err := p.Cycle(context.Background(), nil); !errors.Is(err, transport.ErrUnavailable) || rep.Saved != 0 {
		t.Fatalf("the first failure = %+v, %v; want a stop at the heartbeat", rep, err)
	}
	b.advance(time.Second)
	rep, err := p.Cycle(context.Background(), nil)
	if !errors.Is(err, transport.ErrUnavailable) || rep.Saved != 4 || rep.FirstRefused != "heartbeat" || !slices.Equal(rep.Unfinished, []Kind{KindHeartbeat}) {
		t.Fatalf("cycle = %+v, %v; want the others saved and the heartbeat alone unfinished", rep, err)
	}
}

// The heartbeat's second place is after every kind: a refusal of the whole
// transport there leaves the own failure of a kind tried before it, so the
// first load can still end without that kind.
func TestHeartbeatRefusedAtTheEndKeepsEarlierFailures(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	p := b.publisherWith(Config{Transport: b.tr}, append(b.all, HeartbeatSource(heartbeatFacts(b.clock, nil)))...)
	b.cycle(p)
	b.src["target"].fail(errors.New("boom"))
	b.advance(HeartbeatInterval - time.Second)
	b.src["workbench"].during = func() {
		b.advance(time.Minute)
		b.tr.refuseKind = map[Kind]error{KindHeartbeat: transport.ErrUnavailable}
	}
	rep, err := p.Cycle(context.Background(), nil)
	if !errors.Is(err, transport.ErrUnavailable) || !slices.Equal(rep.Unfinished, []Kind{"target", KindHeartbeat}) || !slices.Equal(rep.Failed, []Kind{"target"}) {
		t.Fatalf("cycle = %+v, %v; want target failed on its own and the second heartbeat refused", rep, err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.fill.failed["target"] {
		t.Errorf("own failures = %v, want target's kept", p.fill.failed)
	}
}

// A stamp that falls due while the batch is read goes out at the end of the
// cycle, after the batch.
func TestHeartbeatDueDuringABatchStampsAfterIt(t *testing.T) {
	b := newBatchRig(t, transport.KindRelay, batched...)
	p := b.publisherWith(Config{Transport: b.tr}, append(b.all, HeartbeatSource(heartbeatFacts(b.clock, nil)))...)
	b.cycle(p)
	b.advance(HeartbeatInterval - time.Second)
	b.change(batched...)
	b.src["workbench"].during = func() { b.advance(time.Minute) }
	b.tr.reset()
	b.cycle(p)
	var sizes []int
	for _, call := range b.tr.calls() {
		sizes = append(sizes, len(call))
	}
	if hb, ok := b.liveHeartbeat(); !slices.Equal(sizes, []int{3, 1}) || !ok || !hb.UpdatedAt.Equal(b.clock()) {
		t.Errorf("saves of %v records, heartbeat stamped %v (there: %v); want the batch, then the stamp at %v", sizes, hb.UpdatedAt, ok, b.clock())
	}
}
