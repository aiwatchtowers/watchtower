package simtest_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/aoh/simtest"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// The shared press key across a lease hand-back (spec 2026-12-22 shared
// press key §3, #3277): host-a (primary) and host-b (AOH) each run a tower
// over their own database; test.press stands for inbox.act's
// non-idempotent verbs, and its effect is one journalled custom emoji row
// named after the host and request id that applied it, so an apply on
// each host (or two on one) shows as two rows.

// pressParams are test.press's params: the ledger's request and press ids,
// the target and verb its PressKeyFor reads, and the fault switch.
type pressParams struct {
	api.WriteParams
	Target string `json:"target"`
	Verb   string `json:"verb"`
	// Fault makes the handler fail after its write committed: a fault
	// after the act.
	Fault bool `json:"fault,omitempty"`
}

// pressResult names the host and delivery that applied the press, so a
// stored answer tells itself apart from a fresh apply.
type pressResult struct {
	By      string `json:"by"`
	Request string `json:"request"`
}

// presser is one host's tower with test.press registered.
type presser struct {
	n  *simtest.Node
	id string
	tw *tower.Tower
	// afterWrite, when set, runs in the handler right after its write
	// committed (before the call finishes its ledger rows).
	afterWrite func()
}

// pressKey is test.press's Spec.PressKeyFor.
func pressKey(params json.RawMessage) (target, verb string, err error) {
	var p pressParams
	if err := json.Unmarshal(params, &p); err != nil {
		return "", "", err
	}
	return p.Target, p.Verb, nil
}

// pressTower registers test.press (Replicated, non-idempotent, deduped by
// its press id) on a tower over n's database, with the lease probe and the
// settle window of n's runner, as the daemon wires them.
func pressTower(t *testing.T, w *simtest.World, n *simtest.Node, id string) *presser {
	t.Helper()
	p := &presser{n: n, id: id}
	var reg tower.Registry
	tower.Register(&reg, "test.press", func(ctx context.Context, c *tower.Ctx, req pressParams) (pressResult, error) {
		name := p.id + "-" + req.RequestID
		if _, err := c.Write(ctx, func(tx *sql.Tx) (any, error) {
			_, err := tx.ExecContext(ctx, `INSERT INTO custom_emojis (name, url) VALUES (?, ?)`,
				name, "https://example.com/"+name+".png")
			return nil, err
		}); err != nil {
			return pressResult{}, err
		}
		if p.afterWrite != nil {
			p.afterWrite()
		}
		if req.Fault {
			return pressResult{}, assert.AnError
		}
		return pressResult{By: p.id, Request: req.RequestID}, nil
	}, tower.Spec{Replicated: true, PressKeyFor: pressKey, ChangeTables: []string{"custom_emojis"}})
	p.tw = tower.New(n.Store, tower.Options{
		Registry: &reg,
		Holder:   func() bool { _, ok := n.Host.HeldNow(); return ok },
		Call: func() func() {
			if !n.Host.CallStart() {
				return nil
			}
			return n.Host.CallEnd
		},
		Now: w.Now,
	})
	return p
}

// deliver calls test.press from the hub as press pressID under requestID.
func (p *presser) deliver(t *testing.T, requestID, pressID string, fault bool) api.Response {
	t.Helper()
	raw, err := json.Marshal(pressParams{
		WriteParams: api.WriteParams{RequestID: requestID, PressID: pressID},
		Target:      "card-1", Verb: "done", Fault: fault,
	})
	require.NoError(t, err)
	return p.tw.Call(t.Context(), api.Request{V: api.EnvelopeVersion, ID: "c-" + requestID, Command: "test.press", Params: raw},
		tower.Origin{Transport: "hub"})
}

// held says whether the node's runner holds the lease now.
func held(n *simtest.Node) bool {
	_, ok := n.Host.HeldNow()
	return ok
}

// pressRows counts a node's owner_presses rows of pressID, both hosts'.
func pressRows(t *testing.T, n *simtest.Node, pressID string) int {
	t.Helper()
	var c int
	require.NoError(t, n.DB.QueryRow(`SELECT COUNT(*) FROM owner_presses WHERE press_id = ?`, pressID).Scan(&c))
	return c
}

// requestRows counts a node's tower_requests rows of requestID.
func requestRows(t *testing.T, n *simtest.Node, requestID string) int {
	t.Helper()
	var c int
	require.NoError(t, n.DB.QueryRow(`SELECT COUNT(*) FROM tower_requests WHERE request_id = ?`, requestID).Scan(&c))
	return c
}

// wantOK asserts an ok answer carrying want.
func wantOK(t *testing.T, r api.Response, want pressResult) {
	t.Helper()
	require.Equal(t, api.StatusOK, r.Status, "refusal %+v", r.Refusal)
	var got pressResult
	require.NoError(t, json.Unmarshal(r.Result, &got))
	assert.Equal(t, want, got)
}

// wantNotHolder asserts a not_holder refusal.
func wantNotHolder(t *testing.T, r api.Response) {
	t.Helper()
	require.Equal(t, api.StatusRefused, r.Status, "result %s", r.Result)
	require.NotNil(t, r.Refusal)
	assert.Equal(t, api.CodeNotHolder, r.Refusal.Code)
}

// pair is host-a (primary) and host-b (AOH) with host-b holding the lease
// and a press tower on each.
func pair(t *testing.T) (*simtest.World, *presser, *presser) {
	t.Helper()
	w := simtest.New(t, "host-a", "host-b")
	a := w.Node(simtest.NodeConfig{ID: "host-a", Peer: "host-b", Primary: "host-a", Role: journal.RolePrimary})
	b := w.Node(simtest.NodeConfig{ID: "host-b", Peer: "host-a", Primary: "host-a", Role: journal.RoleAOH})
	b.Tick()
	require.True(t, held(b), "host-b holds")
	require.False(t, held(a), "host-a does not hold")
	return w, pressTower(t, w, a, "host-a"), pressTower(t, w, b, "host-b")
}

// handBack moves the lease from host-b to host-a, as simtest_test's run.
func handBack(t *testing.T, a, b *presser) {
	t.Helper()
	b.n.Tick()
	a.n.Tick()
	b.n.Tick()
	a.n.Tick()
	require.True(t, held(a.n), "host-a holds after the hand-back")
	require.False(t, held(b.n), "host-b no longer holds")
}

// TestAOHPressAppliedThenHandbackAnswersStored: a press host-b applied is
// answered from host-b's record on host-a after a hand-back, under a new
// request id (the hub's resend), and applies nothing on host-a.
func TestAOHPressAppliedThenHandbackAnswersStored(t *testing.T) {
	_, a, b := pair(t)
	stored := pressResult{By: "host-b", Request: "r1"}
	wantOK(t, b.deliver(t, "r1", "p1", false), stored)

	handBack(t, a, b)
	wantOK(t, a.deliver(t, "r1:resend", "p1", false), stored)

	a.n.Tick()
	b.n.Tick()
	assert.Equal(t, []string{"host-b-r1"}, simtest.Emojis(t, a.n.DB))
	assert.Equal(t, []string{"host-b-r1"}, simtest.Emojis(t, b.n.DB))
}

// TestAOHPressBegunOnOldHolderAnswersUnknownOnNew: a press host-b began and
// faulted after its act stays begun; after the hand-back host-a answers it
// unknown and never applies it a second time.
func TestAOHPressBegunOnOldHolderAnswersUnknownOnNew(t *testing.T) {
	_, a, b := pair(t)
	assert.Equal(t, api.StatusUnknown, b.deliver(t, "r1", "p1", true).Status)

	handBack(t, a, b)
	// The hand-back shipped everything host-b wrote: its effect is here.
	require.Equal(t, []string{"host-b-r1"}, simtest.Emojis(t, a.n.DB))
	assert.Equal(t, api.StatusUnknown, a.deliver(t, "r2", "p1", false).Status)

	a.n.Tick()
	b.n.Tick()
	assert.Equal(t, []string{"host-b-r1"}, simtest.Emojis(t, a.n.DB), "never two rows")
	assert.Equal(t, []string{"host-b-r1"}, simtest.Emojis(t, b.n.DB), "never two rows")
}

// TestAOHPressRecordAndEffectInAdjacentBatches: host-b ships its begun
// record with the effect in one batch (the handler ticks right after its
// write) and the done row in the next.
func TestAOHPressRecordAndEffectInAdjacentBatches(t *testing.T) {
	stored := pressResult{By: "host-b", Request: "r1"}

	// (a) host-a has only the first batch: the press is begun there, so a
	// delivery to host-a (not the holder) answers unknown; once the next
	// batch lands it answers the stored result.
	t.Run("first batch applied", func(t *testing.T) {
		_, a, b := pair(t)
		b.afterWrite = func() {
			b.afterWrite = nil
			b.n.Tick() // ships the begun record and the effect
			a.n.Tick() // applies them
		}
		wantOK(t, b.deliver(t, "r1", "p1", false), stored)
		require.Equal(t, []string{"host-b-r1"}, simtest.Emojis(t, a.n.DB), "the first batch reached host-a")
		require.False(t, held(a.n))
		assert.Equal(t, api.StatusUnknown, a.deliver(t, "r2", "p1", false).Status)

		// host-a's tick in the hook asked for the lease, so this tick also
		// hands it back and host-a may hold by the next delivery: the done
		// row answers before the lease check either way.
		b.n.Tick() // ships the done row
		a.n.Tick()
		wantOK(t, a.deliver(t, "r3", "p1", false), stored)

		b.n.Tick()
		a.n.Tick()
		assert.Equal(t, []string{"host-b-r1"}, simtest.Emojis(t, a.n.DB))
		assert.Equal(t, []string{"host-b-r1"}, simtest.Emojis(t, b.n.DB))
	})

	// (b) host-a's view hides host-b's first batch: host-a has no record,
	// so it refuses not_holder and writes nothing; host-b answers its
	// stored result.
	t.Run("first batch hidden", func(t *testing.T) {
		w, a, b := pair(t)
		before := w.Records(t, "host-a")
		b.afterWrite = func() {
			b.afterWrite = nil
			b.n.Tick() // ships the begun record and the effect
			batch := map[string]bool{}
			for name := range w.Records(t, "host-a") {
				if _, h, _, _, err := peer.ParseJournalName(name); err == nil && h == "host-b" {
					if _, old := before[name]; !old {
						batch[name] = true
					}
				}
			}
			require.NotEmpty(t, batch, "host-b shipped its first batch")
			a.n.View.SetHide(func(name string) bool { return batch[name] })
		}
		wantOK(t, b.deliver(t, "r1", "p1", false), stored)
		a.n.Tick()
		require.Empty(t, simtest.Emojis(t, a.n.DB), "the first batch is hidden from host-a")

		wantNotHolder(t, a.deliver(t, "r2", "p1", false))
		assert.Zero(t, pressRows(t, a.n, "p1"), "no press record on host-a")
		assert.Zero(t, requestRows(t, a.n, "r2"), "no request record on host-a")
		assert.Empty(t, simtest.Emojis(t, a.n.DB), "no effect on host-a")

		wantOK(t, b.deliver(t, "r3", "p1", false), stored)

		a.n.View.SetHide(nil)
		b.n.Tick()
		a.n.Tick()
		assert.Equal(t, []string{"host-b-r1"}, simtest.Emojis(t, a.n.DB))
		assert.Equal(t, []string{"host-b-r1"}, simtest.Emojis(t, b.n.DB))
	})
}

// TestAOHPressRefusedNotHolderThenAppliedOnHolderOnce (#3277 case 1): the
// phone's first send reaches the host without the lease (not_holder,
// nothing recorded), its resend applies on the holder, and the owner's
// Retry — a new request id of the same press — that reaches host-a after
// the record did answers the stored result: one effect on both hosts.
func TestAOHPressRefusedNotHolderThenAppliedOnHolderOnce(t *testing.T) {
	_, a, b := pair(t)
	wantNotHolder(t, a.deliver(t, "r1", "p1", false))
	assert.Zero(t, pressRows(t, a.n, "p1"), "no press record on host-a")
	assert.Zero(t, requestRows(t, a.n, "r1"), "no request record on host-a")
	assert.Empty(t, simtest.Emojis(t, a.n.DB))

	stored := pressResult{By: "host-b", Request: "r1:resend"}
	wantOK(t, b.deliver(t, "r1:resend", "p1", false), stored)

	b.n.Tick()
	a.n.Tick()
	require.Equal(t, 1, pressRows(t, a.n, "p1"), "host-b's record reached host-a")
	wantOK(t, a.deliver(t, "r2", "p1", false), stored)

	b.n.Tick()
	a.n.Tick()
	assert.Equal(t, []string{"host-b-r1:resend"}, simtest.Emojis(t, a.n.DB))
	assert.Equal(t, []string{"host-b-r1:resend"}, simtest.Emojis(t, b.n.DB))
}
