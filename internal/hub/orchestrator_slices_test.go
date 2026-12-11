package hub

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"testing/synctest"

	"watchtower/internal/hub/link"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/policy/policytest"
)

// orchHub is a running hub over a database with one workbench, under
// MobileSync = allowed, with a linked phone holding the chat grant; the
// orchestrator slices publish for the workbench (#2731).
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
	setChatGrant(t, dir, true)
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
	for _, k := range []hubslices.Kind{hubslices.KindOrchestratorFeed, hubslices.KindOrchestratorSetup, hubslices.KindOrchestratorChat} {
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

func setChatGrant(t *testing.T, dir string, on bool) {
	t.Helper()
	st, err := state.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE devices SET chat_allowed = ?`, on)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestOrchestratorChatGrant_RevokeDeletesRecords: the owner revoking the
// phone's chat grant deletes the orchestrator_chat records; the feed and
// the setup stay. Granting it again publishes the chat anew.
func TestOrchestratorChatGrant_RevokeDeletesRecords(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newOrchHub(t)
		had := h.names(hubslices.KindOrchestratorChat)
		c := h.r.dial()
		defer func() { _ = c.Close() }()
		if a, err := c.Do(ControlRequest{Op: OpAllow, Device: h.phone, Grant: string(link.GrantChat), On: false}); err != nil || !a.OK {
			t.Fatalf("revoke: %+v, %v", a, err)
		}
		eventually(t, "the chat records deleted", func() bool { return h.gone(hubslices.KindOrchestratorChat, had) })
		if !h.live(hubslices.KindOrchestratorFeed) || !h.live(hubslices.KindOrchestratorSetup) {
			t.Fatal("the revoke took the feed or the setup")
		}
		if a, err := c.Do(ControlRequest{Op: OpAllow, Device: h.phone, Grant: string(link.GrantChat), On: true}); err != nil || !a.OK {
			t.Fatalf("grant: %+v, %v", a, err)
		}
		eventually(t, "the chat published again", func() bool { return h.live(hubslices.KindOrchestratorChat) })
	})
}

// TestOrchestratorChatGrant_RevokeWhileStoppedDeletesAtStart: a grant
// revoked while the hub is down (the Mac away) is deleted by the next
// start's first cycle.
func TestOrchestratorChatGrant_RevokeWhileStoppedDeletesAtStart(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newOrchHub(t)
		had := h.names(hubslices.KindOrchestratorChat)
		h.stop()
		setChatGrant(t, h.dir, false)
		h.start()
		eventually(t, "the chat records deleted at start", func() bool { return h.gone(hubslices.KindOrchestratorChat, had) })
		if !h.live(hubslices.KindOrchestratorFeed) || !h.live(hubslices.KindOrchestratorSetup) {
			t.Fatal("the start took the feed or the setup")
		}
	})
}

// TestOrchestratorPolicy_SwitchDeletesChatRecords: allowed → workbench_only
// deletes the orchestrator chat (company data) and keeps the Watchman's log
// and the setup; off then leaves no orchestrator record.
func TestOrchestratorPolicy_SwitchDeletesChatRecords(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newOrchHub(t)
		had := map[hubslices.Kind][]string{}
		for _, k := range []hubslices.Kind{hubslices.KindOrchestratorFeed, hubslices.KindOrchestratorSetup, hubslices.KindOrchestratorChat} {
			had[k] = h.names(k)
		}
		policytest.Set(t, map[string]any{"MobileSync": "workbench_only"})
		eventually(t, "the chat records deleted", func() bool { return h.gone(hubslices.KindOrchestratorChat, had[hubslices.KindOrchestratorChat]) })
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

// TestOrchestratorPolicy_FailedChatDeleteIsRetried: a failed delete of the
// chat records at the switch to workbench_only is retried by the running
// hub, and by a hub started under workbench_only over records an allowed
// hub left.
func TestOrchestratorPolicy_FailedChatDeleteIsRetried(t *testing.T) {
	t.Run("running", func(t *testing.T) {
		bubble(t, func(t *testing.T) {
			h := newOrchHub(t)
			had := h.names(hubslices.KindOrchestratorChat)
			h.r.fake.FailNext("delete", transport.ErrUnavailable)
			policytest.Set(t, map[string]any{"MobileSync": "workbench_only"})
			eventually(t, "the chat records deleted on a retry", func() bool { return h.gone(hubslices.KindOrchestratorChat, had) })
		})
	})
	t.Run("after a restart", func(t *testing.T) {
		bubble(t, func(t *testing.T) {
			h := newOrchHub(t)
			had := h.names(hubslices.KindOrchestratorChat)
			h.stop()
			policytest.Set(t, map[string]any{"MobileSync": "workbench_only"})
			h.r.fake.FailNext("delete", transport.ErrUnavailable)
			h.start()
			synctest.Wait() // the start's housekeeping tried the delete
			if len(h.names(hubslices.KindOrchestratorChat)) == 0 {
				t.Fatal("the failed delete forgot the chat records")
			}
			h.cycle <- struct{}{}
			eventually(t, "the chat records deleted on the next housekeeping", func() bool { return h.gone(hubslices.KindOrchestratorChat, had) })
			if !h.live(hubslices.KindOrchestratorFeed) || !h.live(hubslices.KindOrchestratorSetup) {
				t.Fatal("the restart took the feed or the setup")
			}
		})
	})
}
