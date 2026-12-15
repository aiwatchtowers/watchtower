package hub

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/policy/policytest"
)

// orchHub is a running hub over a database with one workbench, under
// MobileSync = allowed, with a linked phone; the orchestrator slices publish
// for the workbench (#2731).
type orchHub struct {
	t     *testing.T
	r     *rig
	o     Options
	dir   string
	data  string
	phone string
	// cycle is the daemon cycle's tick: a send runs the housekeeping.
	cycle chan struct{}
}

func newOrchHub(t *testing.T) *orchHub {
	t.Helper()
	policytest.Set(t, map[string]any{"MobileSync": "allowed"})
	dir := shortDir(t)
	setMeta(t, dir, state.MetaEnabled, "1")
	p := linkPhoneDirectly(t, dir)
	d, _ := fileDB(t)
	r := newBubbleRig(t, dir)
	o := r.options()
	cycle := make(chan struct{})
	o.DB, o.CycleTick = d, cycle
	h := &orchHub{t: t, r: r, o: o, dir: dir, phone: p.ID().String(), cycle: cycle}
	h.start()
	s, err := ReadStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.data = transport.DataZone(s.RelayDeviceID)
	for _, k := range []hubslices.Kind{hubslices.KindOrchestratorFeed, hubslices.KindOrchestratorSetup} {
		eventually(t, string(k)+" published", func() bool { return h.live(k) })
	}
	return h
}

func (h *orchHub) start() {
	h.t.Helper()
	h.r.start(h.o)
	h.r.waitState(StateRunning, "")
}

func (h *orchHub) stop() {
	h.t.Helper()
	if err := h.r.stop(); err != nil {
		h.t.Fatal(err)
	}
}

// names are kind's published wire names, from the hub's slice state.
func (h *orchHub) names(k hubslices.Kind) []string {
	h.t.Helper()
	st, err := state.Open(h.dir)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	hashes, err := st.SliceHashes(string(k))
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, r := range hashes {
		out = append(out, r.WireName)
	}
	return out
}

// live: kind has a record in the slice state and on the relay.
func (h *orchHub) live(k hubslices.Kind) bool {
	h.t.Helper()
	names := h.names(k)
	if len(names) == 0 {
		return false
	}
	onRelay := liveRecords(h.t, h.r.fake, h.data)
	for _, n := range names {
		if !slices.Contains(onRelay, n) {
			return false
		}
	}
	return true
}

// gone: kind has no record in the slice state and the wire names it had
// are off the relay.
func (h *orchHub) gone(k hubslices.Kind, had []string) bool {
	h.t.Helper()
	if len(h.names(k)) != 0 {
		return false
	}
	onRelay := liveRecords(h.t, h.r.fake, h.data)
	for _, n := range had {
		if slices.Contains(onRelay, n) {
			return false
		}
	}
	return true
}

// TestOrchestratorPolicy_WorkbenchOnlyKeepsTheRecords: allowed →
// workbench_only keeps the Watchman's log and the setup (the console's chat
// record that this switch deleted is gone, #3058); off then leaves no
// orchestrator record.
func TestOrchestratorPolicy_WorkbenchOnlyKeepsTheRecords(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newOrchHub(t)
		had := map[hubslices.Kind][]string{}
		for _, k := range []hubslices.Kind{hubslices.KindOrchestratorFeed, hubslices.KindOrchestratorSetup} {
			had[k] = h.names(k)
		}
		policytest.Set(t, map[string]any{"MobileSync": "workbench_only"})
		h.r.waitState(StateRunning, "")
		h.cycle <- struct{}{}
		synctest.Wait()
		if !h.live(hubslices.KindOrchestratorFeed) || !h.live(hubslices.KindOrchestratorSetup) {
			t.Fatal("workbench_only took the feed or the setup")
		}

		policytest.Set(t, map[string]any{"MobileSync": "off"})
		h.r.waitState(StateOff, ReasonPolicyOff)
		onRelay := liveRecords(t, h.r.fake, h.data)
		for k, names := range had {
			for _, n := range names {
				if slices.Contains(onRelay, n) {
					t.Fatalf("%s stays on the relay under off", k)
				}
			}
		}
	})
}

// retiredChat is the console's chat kind (#3058): no source publishes it, so
// only a wipe walks it (slices.RetiredKinds).
const retiredChat hubslices.Kind = "orchestrator_chat"

// seedRetiredChat puts what an earlier build published for the console's
// chat: a slice_state row and its sealed record on the relay. It returns the
// record's wire name.
func (h *orchHub) seedRetiredChat() []string {
	h.t.Helper()
	const wire = "0123456789abcdef0123456789abcdef"
	if _, err := h.r.fake.Write(h.data, wire, []byte("sealed by an earlier build"), transport.Expect{}); err != nil {
		h.t.Fatal(err)
	}
	st, err := state.Open(h.dir)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.WithTx(context.Background(), func(tx *sql.Tx) error {
		return state.SetSliceState(tx, string(retiredChat)+"-7", wire, "h", time.Now())
	}); err != nil {
		h.t.Fatal(err)
	}
	if !h.live(retiredChat) {
		h.t.Fatal("the seeded chat record is not live")
	}
	return []string{wire}
}

// TestRetiredChat_DeletedUnderFull: on upgrade, under allowed, the cycle's
// housekeeping deletes the console's chat record an earlier build published
// and keeps the Watchman's records.
func TestRetiredChat_DeletedUnderFull(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newOrchHub(t)
		had := h.seedRetiredChat()
		h.cycle <- struct{}{}
		synctest.Wait()
		if !h.gone(retiredChat, had) {
			t.Fatal("the retired chat record stays under full")
		}
		if !h.live(hubslices.KindOrchestratorFeed) || !h.live(hubslices.KindOrchestratorSetup) {
			t.Fatal("the sweep took the feed or the setup")
		}
	})
}

// TestRetiredChat_DeletedOnWorkbenchOnly: the switch to workbench_only takes
// the retired chat record with the kinds it stops.
func TestRetiredChat_DeletedOnWorkbenchOnly(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newOrchHub(t)
		had := h.seedRetiredChat()
		policytest.Set(t, map[string]any{"MobileSync": "workbench_only"})
		h.r.waitState(StateRunning, "")
		h.cycle <- struct{}{}
		synctest.Wait()
		if !h.gone(retiredChat, had) {
			t.Fatal("the retired chat record stays under workbench_only")
		}
	})
}

// TestRetiredChat_DeletedOnOff: off deletes the retired chat record, and the
// off status counts it until it is gone.
func TestRetiredChat_DeletedOnOff(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newOrchHub(t)
		had := h.seedRetiredChat()
		policytest.Set(t, map[string]any{"MobileSync": "off"})
		h.r.waitState(StateOff, ReasonPolicyOff)
		if !h.gone(retiredChat, had) {
			t.Fatal("the retired chat record stays under off")
		}
	})
}

// TestRetiredChat_FailedDeleteRetriedAfterRestart: a relay delete that fails
// keeps the slice_state row, and the restarted hub's first cycle deletes it.
func TestRetiredChat_FailedDeleteRetriedAfterRestart(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newOrchHub(t)
		had := h.seedRetiredChat()
		h.r.fake.FailNext("delete", errors.New("relay hiccup"))
		h.cycle <- struct{}{}
		synctest.Wait()
		if !h.live(retiredChat) {
			t.Fatal("a failed delete dropped the record's state, so nothing retries it")
		}
		h.stop()
		h.start()
		h.cycle <- struct{}{}
		synctest.Wait()
		if !h.gone(retiredChat, had) {
			t.Fatal("the restarted hub did not retry the retired chat record")
		}
	})
}
