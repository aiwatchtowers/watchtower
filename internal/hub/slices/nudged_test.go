package slices

import (
	"context"
	"testing"
)

// nudgedSource counts the publisher's Nudged calls.
type nudgedSource struct {
	kind   Kind
	nudges int
}

func (s *nudgedSource) Kind() Kind                            { return s.kind }
func (s *nudgedSource) Items(context.Context) ([]Item, error) { return nil, nil }
func (s *nudgedSource) Nudged()                               { s.nudges++ }

// TestPublisher_NudgedSourceHearsItsKindsMarks: PublishSoon (the change
// watch's writes) and PublishNow (an applied action's nudges) tell a
// NudgedSource its kind was marked; another kind's mark does not, and a
// plain source is left alone.
func TestPublisher_NudgedSourceHearsItsKindsMarks(t *testing.T) {
	card := &nudgedSource{kind: KindInboxCard}
	day := &nudgedSource{kind: KindInboxBriefDay}
	p := NewPublisher(Config{Sources: []Source{card, day, &clockSource{kind: "terminal_session"}}})
	p.PublishSoon(KindInboxBriefDay, "terminal_session")
	p.PublishNow(KindInboxCard, KindInboxBriefDay)
	p.PublishSoon(KindHeartbeat)
	if card.nudges != 1 || day.nudges != 2 {
		t.Fatalf("nudges: card %d, brief day %d; want 1, 2", card.nudges, day.nudges)
	}
}
