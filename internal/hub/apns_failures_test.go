package hub

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/relay/relayv1"
)

// failAt is 14:05:37 on some day, in Unix ms.
var failAt = time.Date(2026, 12, 1, 14, 5, 37, 0, time.UTC)

func TestStatusApnsFailures(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newHealthRig(t)
		acct := &relayv1.AccountState{Phones: []*relayv1.SlotHolder{
			{PhoneDeviceId: g.phones[0].RelayDeviceID, Paying: true, PushFailure: "BadEnvironmentKeyInToken", PushFailureAt: failAt.UnixMilli()},
			{PhoneDeviceId: g.phones[1].RelayDeviceID, Paying: true},
		}}
		want := map[string]ApnsFailure{g.phones[0].ID: {Reason: "BadEnvironmentKeyInToken", At: "2026-12-01T14:05:00Z"}}
		if got := apnsFailures(transport.KindRelay, acct, true, g.phones); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		b, err := json.Marshal(Status{ApnsFailures: want})
		if err != nil || !strings.Contains(string(b), `"apns_failures":{"`+g.phones[0].ID+`":{"reason":"BadEnvironmentKeyInToken","at":"2026-12-01T14:05:00Z"}}`) {
			t.Fatalf("status json = %s, %v", b, err)
		}
	})
}

func TestApnsFailuresNullBeforeAccountRead(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newHealthRig(t)
		if got := apnsFailures(transport.KindRelay, &relayv1.AccountState{}, false, g.phones); got != nil {
			t.Fatalf("unknown: %#v, want nil", got)
		}
		if got := apnsFailures(transport.KindCloudKit, nil, false, g.phones); got == nil || len(got) != 0 {
			t.Fatalf("off the relay: %#v, want empty", got)
		}
		b, err := json.Marshal(Status{}.withLists())
		if err != nil || !strings.Contains(string(b), `"apns_failures":null`) {
			t.Fatalf("an unknown map = %s, %v; want null", b, err)
		}
	})
}

// An account state without the field (an old relay) or with no refusal reads
// as known and empty.
func TestPushFailureAbsentInAccountState(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newHealthRig(t)
		acct := &relayv1.AccountState{Phones: []*relayv1.SlotHolder{{PhoneDeviceId: g.phones[0].RelayDeviceID, Paying: true}}}
		got := apnsFailures(transport.KindRelay, acct, true, g.phones)
		if got == nil || len(got) != 0 {
			t.Fatalf("got %#v, want {}", got)
		}
		b, _ := json.Marshal(Status{ApnsFailures: got})
		if !strings.Contains(string(b), `"apns_failures":{}`) {
			t.Fatalf("json = %s", b)
		}
	})
}

func TestApnsFailuresOnlyLinkedPhones(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newHealthRig(t)
		acct := &relayv1.AccountState{Phones: []*relayv1.SlotHolder{
			{PhoneDeviceId: "not-linked", PushFailure: "BadTopic", PushFailureAt: failAt.UnixMilli()},
			{PhoneDeviceId: "", PushFailure: "BadTopic"},
		}}
		if got := apnsFailures(transport.KindRelay, acct, true, g.phones); len(got) != 0 {
			t.Fatalf("got %v, want none", got)
		}
	})
}

// A phone whose failure reads "" on the next read leaves the map.
func TestPushFailureClearedOnRecheck(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newHealthRig(t)
		ph := &relayv1.SlotHolder{PhoneDeviceId: g.phones[0].RelayDeviceID, PushFailure: "BadTopic", PushFailureAt: failAt.UnixMilli()}
		if got := apnsFailures(transport.KindRelay, &relayv1.AccountState{Phones: []*relayv1.SlotHolder{ph}}, true, g.phones); len(got) != 1 {
			t.Fatalf("with a failure: %v", got)
		}
		ph.PushFailure, ph.PushFailureAt = "", 0
		if got := apnsFailures(transport.KindRelay, &relayv1.AccountState{Phones: []*relayv1.SlotHolder{ph}}, true, g.phones); got == nil || len(got) != 0 {
			t.Fatalf("cleared: %#v, want {}", got)
		}
	})
}

// TestPushFailureReadAtStart: a refusal the relay already holds when the hub
// starts shows in its first status with a known account state, with no
// control queued: only the account read of the start carries it.
func TestPushFailureReadAtStart(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := startOnRelay(t, false)
		l := r.link()
		dev := r.device(t)
		r.admit(l)
		if err := r.stop(); err != nil {
			t.Fatal(err)
		}
		r.srv.SetPushFailure(dev.RelayDeviceID, "BadEnvironmentKeyInToken", failAt.UnixMilli())
		r2 := r.restart(t)
		want := ApnsFailure{Reason: "BadEnvironmentKeyInToken", At: rfc3339(failAt.Truncate(time.Minute))}
		eventually(t, "the failure in the first known status", func() bool {
			s := r2.rec.last()
			return s.ApnsFailures != nil && s.ApnsFailures[dev.ID] == want
		})
		if r2.statusSeen(func(s Status) bool { return s.ApnsFailures != nil && len(s.ApnsFailures) == 0 }) {
			t.Fatal("a known status without the refusal came first")
		}
	})
}

// TestPushFailureFollowsTheControl: a refusal that appears and is cleared at
// the relay follows through PUSH_HEALTH_CHANGED (the relay transport re-reads
// the account state on it). The periodic read is out of reach — the link
// upkeep's backstop is an hour (no relay-only rules, so no PayingWatch) — and
// each wait starts once the hub is idle and is bounded well inside it, so only
// the control's re-read can bring the change.
func TestPushFailureFollowsTheControl(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := startOnRelay(t, false, func(o *Options) { o.linkEvery = time.Hour })
		l := r.link()
		dev := r.device(t)
		r.admit(l)
		synctest.Wait() // the admission's own account reads are done
		r.srv.SetPushFailure(dev.RelayDeviceID, "BadTopic", failAt.UnixMilli())
		r.srv.NotifyPushHealth(dev.RelayDeviceID)
		withinControl(t, "the failure in the status", func() bool { return r.rec.last().ApnsFailures[dev.ID].Reason == "BadTopic" })
		synctest.Wait()
		r.srv.SetPushFailure(dev.RelayDeviceID, "", 0)
		r.srv.NotifyPushHealth(dev.RelayDeviceID)
		withinControl(t, "the failure cleared", func() bool {
			m := r.rec.last().ApnsFailures
			return m != nil && len(m) == 0
		})
	})
}

// withinControl is eventually bounded to a minute of the bubble's clock: far
// less than the hour of TestPushFailureFollowsTheControl's link backstop, so
// a cond that holds only after a periodic account read fails here.
func withinControl(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %s: not within a minute, so only a periodic read would bring it", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestPushFailureNullWhileARestartedRuntimeReads (F3): a restart of the
// runtime (a rename) publishes the starting status, with the relay facts
// null, before the new runtime starts and reads the account state; the
// stopped run's refusal is not shown as current meanwhile.
func TestPushFailureNullWhileARestartedRuntimeReads(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := startOnRelay(t, false)
		l := r.link()
		dev := r.device(t)
		r.srv.SetPushFailure(dev.RelayDeviceID, "BadTopic", failAt.UnixMilli())
		r.admit(l)
		eventually(t, "the failure in the status", func() bool { return r.rec.last().ApnsFailures[dev.ID].Reason == "BadTopic" })
		setMeta(t, r.dir, state.MetaDisplayName, "Renamed hub")
		// The restart writes the starting status (unknown relay facts) between
		// the stop and the new runtime's start, which waits on its account read.
		eventually(t, "a starting status after the refusal was shown", func() bool {
			r.rec.mu.Lock()
			defer r.rec.mu.Unlock()
			seen := false
			for _, s := range r.rec.all {
				switch {
				case s.ApnsFailures[dev.ID].Reason == "BadTopic":
					seen = true
				case seen && s.State == StateStarting:
					return s.ApnsFailures == nil && s.PayingPhones == nil
				}
			}
			return false
		})
	})
}

func TestReadStatusDeadProcessDropsApnsFailures(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir := t.TempDir()
		b, err := json.Marshal(statusFile{Status: Status{
			State: StateRunning, ApnsFailures: map[string]ApnsFailure{"A": {Reason: "BadTopic", At: "x"}},
		}, PID: 0, Run: "gone"})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, statusFileName), b, 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := ReadStatus(dir)
		if err != nil || s.State != StateOff || s.ApnsFailures != nil {
			t.Fatalf("dead run's status = %+v, %v", s, err)
		}
	})
}
