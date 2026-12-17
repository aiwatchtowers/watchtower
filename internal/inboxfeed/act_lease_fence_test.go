package inboxfeed

import (
	"sync/atomic"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// The always-on hub's writer lease inside the writes inbox.act makes
// outside Ctx.Write (AOH spec P1): the tower's pre-check passes, the lease
// moves, and the write itself — an approval's decision, Apply's claim, a
// reminder's Done or Snooze — refuses not_holder with nothing written and
// no tool run.

// leaseUntil is a tower Holder that holds the lease for its first n asks
// and has lost it from then on: n = 1 passes only the tower's pre-check.
func leaseUntil(n int64) func() bool {
	var asks atomic.Int64
	return func() bool { return asks.Add(1) <= n }
}

// fenceTower is actTower with a writer lease (Options.Holder).
func fenceTower(d *db.DB, deps ActDeps, holds func() bool) *tower.Tower {
	var r tower.Registry
	Register(&r, nil)
	RegisterAct(&r, deps)
	return tower.New(d, tower.Options{Registry: &r, Now: func() time.Time { return actNow },
		Sentence: FaultSentence, Holder: holds})
}

var hubOrigin = tower.Origin{Transport: "hub"}

// fenceRig seeds the fake tool's pending #1, failed #2 and a failed #3 of a
// NoRetry tool, and one due reminder; ran counts the tools' runs.
func fenceRig(t *testing.T) (*db.DB, *tools.Registry, *atomic.Int64) {
	t.Helper()
	d := seeded(t, append(reminderSeed(),
		`INSERT INTO agent_actions (id, tool, args_json, reason, status, created_at)
		VALUES (1, 'fake', '`+pendingArgs+`', 'r', 'pending', '2026-11-16T09:00:00Z')`,
		`INSERT INTO agent_actions (id, tool, args_json, reason, status, error, created_at)
		VALUES (2, 'fake', '`+pendingArgs+`', 'r', 'failed', 'boom', '2026-11-16T09:00:00Z')`,
		`INSERT INTO agent_actions (id, tool, args_json, reason, status, error, created_at)
		VALUES (3, 'once', '`+pendingArgs+`', 'r', 'failed', 'boom', '2026-11-16T09:00:00Z')`))
	ran := &atomic.Int64{}
	reg := tools.New(d)
	if err := reg.Register(fakeTool(t, "fake", nil, func() { ran.Add(1) })); err != nil {
		t.Fatal(err)
	}
	once := fakeTool(t, "once", nil, func() { ran.Add(1) })
	once.NoRetry = true
	if err := reg.Register(once); err != nil {
		t.Fatal(err)
	}
	return d, reg, ran
}

func TestInboxAct_LeaseLostBeforeTheWriteWritesNothing(t *testing.T) {
	cases := []struct {
		name   string
		target string
		verb   api.ActVerb
		params api.ActParams
		// applying: a retry has no decision to write; over the hub its
		// claim runs in Background after the answer, and is refused there.
		applying bool
	}{
		{"approve", "a1", api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalApprove, ArgsSHA256: tools.ArgsSHA256(pendingArgs)}, false},
		{"reject", "a1", api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalReject}, false},
		{"retry", "a2", api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalRetry}, true},
		{"reject a failed row", "a2", api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalReject}, false},
		{"dismiss", "a3", api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalDismiss}, false},
		{"reminder done", "r1", api.ActRef, api.ActParams{RefKind: api.RefReminder, RefID: 1, RefVerb: api.RefDone}, false},
		{"reminder snooze", "r1", api.ActRef, api.ActParams{RefKind: api.RefReminder, RefID: 1, RefVerb: api.RefSnooze, Until: "2026-11-17T09:00:00Z"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, reg, ran := fenceRig(t)
			before := map[string]map[string]string{
				"a1": row(t, d, "agent_actions", 1), "a2": row(t, d, "agent_actions", 2),
				"a3": row(t, d, "agent_actions", 3), "r1": row(t, d, "reminders", 1),
			}
			background := 0
			tw := fenceTower(d, ActDeps{Registry: reg, Wake: func() {},
				Background: func(fn func()) { background++; fn() }}, leaseUntil(1))
			resp := callAct(t, tw, actParams(t, tc.target, tc.verb, tc.params), hubOrigin)
			switch {
			case tc.applying:
				if res := actResult(t, resp); res.Status != statusApplying || background != 1 {
					t.Fatalf("result %+v with %d background runs, want applying and one run", res, background)
				}
				background = 0
			case resp.Status != api.StatusRefused || resp.Refusal.Code != api.CodeNotHolder:
				t.Fatalf("got %s %+v, want refused not_holder", resp.Status, resp.Refusal)
			}
			after := map[string]map[string]string{
				"a1": row(t, d, "agent_actions", 1), "a2": row(t, d, "agent_actions", 2),
				"a3": row(t, d, "agent_actions", 3), "r1": row(t, d, "reminders", 1),
			}
			for k := range before {
				for col, v := range before[k] {
					if after[k][col] != v {
						t.Errorf("%s.%s = %q, want %q unchanged", k, col, after[k][col], v)
					}
				}
			}
			if n := ran.Load(); n != 0 || background != 0 {
				t.Errorf("%d tool runs, %d background runs; want none", n, background)
			}
			// The begun row is dropped: a resend once this host holds the
			// lease runs afresh.
			if n := count(t, d, `SELECT COUNT(*) FROM tower_requests`); n != 0 && !tc.applying {
				t.Errorf("%d tower_requests rows, want none", n)
			}
		})
	}
}

// TestInboxAct_LeaseLostBeforeTheClaimRunsNoTool: over the hub the approve
// lands while the lease is held (pre-check and decision); it moves before
// the background Apply claims the row, so the row stays approved for the
// holder and the tool never runs.
func TestInboxAct_LeaseLostBeforeTheClaimRunsNoTool(t *testing.T) {
	d, reg, ran := fenceRig(t)
	var later []func()
	tw := fenceTower(d, ActDeps{Registry: reg, Background: func(fn func()) { later = append(later, fn) }}, leaseUntil(2))
	res := actResult(t, callAct(t, tw, approveParams(t, tools.ArgsSHA256(pendingArgs)), hubOrigin))
	if res.Status != statusApplying || len(later) != 1 {
		t.Fatalf("result %+v with %d background runs, want applying and one run", res, len(later))
	}
	later[0]()
	if s := actionStatusOf(t, d, 1); s != "approved" {
		t.Errorf("row %s, want approved (never claimed)", s)
	}
	if n := ran.Load(); n != 0 {
		t.Errorf("%d tool runs, want none", n)
	}
}

// TestInboxAct_LeaseFenceOnlyOverTheHub: over the socket the same writes
// ask no lease (Ctx.Write's re-check is the hub's only).
func TestInboxAct_LeaseFenceOnlyOverTheHub(t *testing.T) {
	d, reg, ran := fenceRig(t)
	tw := fenceTower(d, ActDeps{Registry: reg, Wake: func() {}}, func() bool { return false })
	if res := actResult(t, callAct(t, tw, approveParams(t, tools.ArgsSHA256(pendingArgs)), socket)); res.Status != statusApplied {
		t.Fatalf("result %+v, want applied", res)
	}
	if n := ran.Load(); n != 1 {
		t.Errorf("%d tool runs, want 1", n)
	}
}
