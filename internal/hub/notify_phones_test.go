package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"sync"
	"testing"

	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/slices/sources"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/wire"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/notify"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// TestPhoneCounter_SetByHub: while the hub runs, the daemon's counter counts
// its linked phones; once it stops the count is 0 again.
func TestPhoneCounter_SetByHub(t *testing.T) {
	bubble(t, func(t *testing.T) {
		policytest.Set(t, nil)
		dir := shortDir(t)
		setMeta(t, dir, state.MetaEnabled, "1")
		linkPhoneDirectly(t, dir)
		linkPhoneDirectly(t, dir)
		counter, scope := &notify.PhoneCounter{}, &notify.PhoneScope{}
		r := newBubbleRig(t, dir)
		o := r.options()
		o.PhoneCounter, o.PhoneScope = counter, scope
		r.start(o)
		r.waitState(StateRunning, "")
		if n, ok := counter.Count(); n != 2 || !ok {
			t.Fatalf("Count() = %d, %v while the hub runs, want 2, true", n, ok)
		}
		if scope.LimitedToAgents() {
			t.Fatal("no policy: the phone is not limited to agent alerts")
		}
		if err := r.stop(); err != nil {
			t.Fatal(err)
		}
		if n, ok := counter.Count(); n != 0 || !ok {
			t.Fatalf("Count() = %d, %v after the stop, want 0, true", n, ok)
		}
	})
}

// TestPhoneScope_FollowsMobileSyncAndRepublishes: the scope follows the
// hub's MobileSync mode — notifications.get reports it — and the
// notification_settings record is republished with it on each mode change;
// a stopped hub leaves it false.
func TestPhoneScope_FollowsMobileSyncAndRepublishes(t *testing.T) {
	bubble(t, func(t *testing.T) {
		policytest.Set(t, map[string]any{"MobileSync": "workbench_only"})
		dir := shortDir(t)
		setMeta(t, dir, state.MetaEnabled, "1")
		linkPhoneDirectly(t, dir)
		d, _ := fileDB(t)
		counter, scope := &notify.PhoneCounter{}, &notify.PhoneScope{}
		var reg tower.Registry
		notify.RegisterCommands(&reg, counter.Count, scope.LimitedToAgents)
		inboxfeed.Register(&reg, nil)
		tw := tower.New(d, tower.Options{Registry: &reg})

		var (
			mu   sync.Mutex
			runs []*hubRuntime
		)
		latest := func() (*hubRuntime, int) {
			mu.Lock()
			defer mu.Unlock()
			return runs[len(runs)-1], len(runs)
		}
		r := newBubbleRig(t, dir)
		o := r.options()
		o.DB, o.RecordingsDir, o.Tower = d, filepath.Join(t.TempDir(), "recordings"), tw
		o.PhoneCounter, o.PhoneScope = counter, scope
		o.started = func(h *hubRuntime) {
			mu.Lock()
			defer mu.Unlock()
			runs = append(runs, h)
		}
		r.start(o)
		r.waitState(StateRunning, "")

		// published waits until the record the hub published is the one
		// notifications.get answers now, and returns that answer.
		published := func() api.NotificationsState {
			t.Helper()
			read := sources.NotificationSettingsFromTower(tw)
			var st api.NotificationsState
			eventually(t, "notification_settings-tower published", func() bool {
				var err error
				if st, err = read(context.Background()); err != nil {
					t.Fatal(err)
				}
				payload, err := wire.Marshal(st)
				if err != nil {
					t.Fatal(err)
				}
				sum := sha256.Sum256(payload)
				h, _ := latest()
				hashes, err := h.st.SliceHashes(string(hubslices.KindNotificationSettings))
				if err != nil {
					t.Fatal(err)
				}
				rec, ok := hashes["notification_settings-tower"]
				return ok && rec.WireName != "" && rec.Hash == hex.EncodeToString(sum[:])
			})
			return st
		}

		if !scope.LimitedToAgents() {
			t.Fatal("workbench_only: the scope is not set")
		}
		st := published()
		if !st.PhoneLimitedToAgents || st.LinkedPhones == nil || *st.LinkedPhones != 1 {
			t.Fatalf("workbench_only: notifications.get %+v", summary(st))
		}

		policytest.Set(t, map[string]any{"MobileSync": "allowed"})
		eventually(t, "the hub restarted under allowed", func() bool {
			_, n := latest()
			return n == 2 && !scope.LimitedToAgents()
		})
		r.waitState(StateRunning, "")
		st = published()
		if st.PhoneLimitedToAgents || st.LinkedPhones == nil || *st.LinkedPhones != 1 {
			t.Fatalf("allowed: notifications.get %+v", summary(st))
		}

		if err := r.stop(); err != nil {
			t.Fatal(err)
		}
		if n, ok := counter.Count(); scope.LimitedToAgents() || n != 0 || !ok {
			t.Fatalf("a stopped hub leaves scope %v, count %d, %v", scope.LimitedToAgents(), n, ok)
		}
	})
}

// summary is the phone facts of st, for a failure message.
func summary(st api.NotificationsState) string {
	b, _ := json.Marshal(map[string]any{"linked_phones": st.LinkedPhones, "phone_limited_to_agents": st.PhoneLimitedToAgents})
	return string(b)
}
