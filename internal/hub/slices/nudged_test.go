package slices

import (
	"context"
	"testing"
)

// nudgedSource counts the publisher's Nudged calls by hardness and records
// whether its kind was already marked when told (p set).
type nudgedSource struct {
	kind        Kind
	p           *Publisher
	hard, soft  int
	markedFirst bool
}

func (s *nudgedSource) Kind() Kind                            { return s.kind }
func (s *nudgedSource) Items(context.Context) ([]Item, error) { return nil, nil }
func (s *nudgedSource) Nudged(hard bool) {
	if hard {
		s.hard++
	} else {
		s.soft++
	}
	if s.p != nil && s.p.DirtyForTest(s.kind) {
		s.markedFirst = true
	}
}

// TestPublisher_NudgedSourceHearsItsKindsMarks: PublishSoon (the change
// watch's writes) tells a NudgedSource softly and PublishNow (an applied
// action's nudges) hard that its kind is marked; another kind's mark does
// not, and a plain source is left alone.
func TestPublisher_NudgedSourceHearsItsKindsMarks(t *testing.T) {
	card := &nudgedSource{kind: KindInboxCard}
	day := &nudgedSource{kind: KindInboxBriefDay}
	p := NewPublisher(Config{Sources: []Source{card, day, &clockSource{kind: "terminal_session"}}})
	p.PublishSoon(KindInboxBriefDay, "terminal_session")
	p.PublishNow(KindInboxCard, KindInboxBriefDay)
	p.PublishSoon(KindHeartbeat)
	if card.hard != 1 || card.soft != 0 || day.hard != 1 || day.soft != 1 {
		t.Fatalf("card %d hard %d soft, brief day %d hard %d soft; want 1/0, 1/1", card.hard, card.soft, day.hard, day.soft)
	}
}

// TestPublisher_NudgedBeforeTheMark: the source hears of a mark before the
// kind is dirty, so a cycle that takes the mark (its own lock, any moment
// after) always finds the source already told — never a mark taken, the
// old memo served, and the bump coming after with nothing left to retry.
func TestPublisher_NudgedBeforeTheMark(t *testing.T) {
	day := &nudgedSource{kind: KindInboxBriefDay}
	p := NewPublisher(Config{Sources: []Source{day}})
	day.p = p
	p.PublishNow(KindInboxBriefDay)
	if day.markedFirst {
		t.Fatal("PublishNow marked the kind before telling its source")
	}
	p.takeDirty() // the cycle took the mark
	p.PublishSoon(KindInboxBriefDay)
	if day.markedFirst || day.hard != 1 || day.soft != 1 {
		t.Fatalf("PublishSoon: marked first %v, %d hard, %d soft", day.markedFirst, day.hard, day.soft)
	}
}
