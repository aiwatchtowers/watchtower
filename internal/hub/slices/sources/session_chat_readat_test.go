package sources

import (
	"context"
	"testing"
	"time"

	"watchtower/internal/sessionfeed"
)

// TestItemsReadAtBelongsToItsPayload: a read stored after Items returned
// changes neither the time nor the payload the publisher already holds, so a
// cycle never stamps an old payload with a newer read.
func TestItemsReadAtBelongsToItsPayload(t *testing.T) {
	ctx := context.Background()
	r := newChatRig(t)
	text := "one"
	s := r.source(func(context.Context, int64, string) ([]sessionfeed.Entry, error) {
		return []sessionfeed.Entry{feedEntry(1, text)}, nil
	}, ChatTiming{})
	r.watch(7, "", "")
	r.live[7] = r.clock.Now()
	first := r.clock.Now()
	s.RunDue(ctx)
	held, err := s.Items(ctx)
	if err != nil || len(held) != 1 {
		t.Fatalf("%d items, %v", len(held), err)
	}

	r.clock.advance(StandardChatTiming.Every)
	second := r.clock.Now()
	text = "two"
	s.RunDue(ctx)
	fresh, err := s.Items(ctx)
	if err != nil || len(fresh) != 1 {
		t.Fatalf("%d items, %v", len(fresh), err)
	}
	for _, c := range []struct {
		name    string
		payload []byte
		got, at time.Time
		text    string
	}{
		{"held", held[0].Payload, held[0].ReadAt, first, "one"},
		{"fresh", fresh[0].Payload, fresh[0].ReadAt, second, "two"},
	} {
		if got := chatEntries(t, decode(t, c.payload))[0]["text"]; !c.got.Equal(c.at) || got != c.text {
			t.Errorf("%s item: read at %v text %v, want %v %q", c.name, c.got, got, c.at, c.text)
		}
	}
}
