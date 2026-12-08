package handlers

import (
	"testing"
	"time"
)

// A repeat inside a live watch keeps the request that opened it; a request
// after the watch ended opens a new one.
func TestChatWatchRegistryKeepsTheOpeningRequest(t *testing.T) {
	r := NewChatWatchRegistry()
	t0 := time.Unix(1_800_000_000, 0)
	open := func(at time.Time, age time.Duration) {
		r.Watch(ChatWatch{SessionID: 7, Expires: at.Add(ChatWatchLength), RequestedAt: at.Add(-age), ReceivedAt: at})
	}
	open(t0, time.Second)
	open(t0.Add(time.Minute), 5*time.Second)
	got := r.Active(t0.Add(2 * time.Minute))
	if len(got) != 1 || !got[0].ReceivedAt.Equal(t0) || !got[0].RequestedAt.Equal(t0.Add(-time.Second)) {
		t.Fatalf("repeat replaced the opening request: %+v", got)
	}
	if !got[0].Expires.Equal(t0.Add(time.Minute + ChatWatchLength)) {
		t.Fatalf("repeat did not extend the watch: %v", got[0].Expires)
	}
	later := t0.Add(ChatWatchLength + time.Minute + time.Second)
	open(later, 2*time.Second)
	got = r.Active(later)
	if len(got) != 1 || !got[0].ReceivedAt.Equal(later) {
		t.Fatalf("a request after expiry did not open a new watch: %+v", got)
	}
}
