package slices

import (
	"bytes"
	"sync/atomic"
	"testing"
	"time"

	"watchtower/internal/hub/wire"
)

// TestHeartbeat_CarriesInboxTuneCapability: inbox_tune is "on" only from a
// hub that serves the Tune kinds while chat is on; chat off, or no Tune
// fact (an older hub), leaves the key out, and a change restamps at once.
func TestHeartbeat_CarriesInboxTuneCapability(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var chatOn, served atomic.Bool
	chatOn.Store(true)
	served.Store(true)
	f := heartbeatFacts(func() time.Time { return now }, nil)
	f.Chat = func() (bool, string) {
		if chatOn.Load() {
			return true, ""
		}
		return false, wire.ChatOffNotRelay
	}
	f.InboxTune = served.Load
	src := HeartbeatSource(f)
	if c := capabilitiesOf(t, onlyItem(t, src).Payload); c == nil || c.InboxTune != wire.InboxTuneOn {
		t.Fatalf("chat on, Tune served: %+v", c)
	}
	chatOn.Store(false)
	now = now.Add(time.Second)
	if p := onlyItem(t, src).Payload; bytes.Contains(p, []byte(`inbox_tune`)) {
		t.Fatalf("chat off: %s", p)
	}
	chatOn.Store(true)
	served.Store(false)
	now = now.Add(time.Second)
	if p := onlyItem(t, src).Payload; bytes.Contains(p, []byte(`inbox_tune`)) {
		t.Fatalf("Tune not served: %s", p)
	}
	f.InboxTune = nil
	if p := onlyItem(t, HeartbeatSource(f)).Payload; bytes.Contains(p, []byte(`inbox_tune`)) {
		t.Fatalf("no Tune fact: %s", p)
	}
}
