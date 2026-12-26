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

// towerAsks is how many times the tower asks the lease of a hub call of
// params before its handler runs: the pre-check, and for a non-idempotent
// verb again in the begin transaction (spec 2026-12-22 shared press key
// §3.2), so leaseUntil(towerAsks) loses the lease inside the handler.
func towerAsks(t *testing.T, params []byte) int64 {
	t.Helper()
	guarded, err := ActIdempotent(params)
	if err != nil {
		t.Fatal(err)
	}
	if guarded {
		return 1
	}
	return 2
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
			params := actParams(t, tc.target, tc.verb, tc.params)
			tw := fenceTower(d, ActDeps{Registry: reg, Wake: func() {},
				Background: func(fn func()) { background++; fn() }}, leaseUntil(towerAsks(t, params)))
			resp := callAct(t, tw, params, hubOrigin)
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
	params := approveParams(t, tools.ArgsSHA256(pendingArgs))
	// The tower's asks and the decision's.
	tw := fenceTower(d, ActDeps{Registry: reg, Background: func(fn func()) { later = append(later, fn) }}, leaseUntil(towerAsks(t, params)+1))
	res := actResult(t, callAct(t, tw, params, hubOrigin))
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

// TestInboxAct_KeptLocalActionsRunWithoutTheLease (owner ask #2728): a
// phone's approve, reject, retry and dismiss of the Mac's own chat or
// workbench proposal — a row the always-on hub never journals — runs on the
// Mac while the host holds the lease, as the Mac's own press would; the
// same verb on a journalled row is still refused not_holder, nothing
// written, no tool run.
func TestInboxAct_KeptLocalActionsRunWithoutTheLease(t *testing.T) {
	cases := []struct {
		name   string
		local  int64 // the kept-local row pressed
		shared int64 // its journalled twin of fenceRig
		params api.ActParams
		want   string // the kept-local row's status after the call
	}{
		{"approve a chat proposal", 11, 1, api.ActParams{ApprovalVerb: api.ApprovalApprove, ArgsSHA256: tools.ArgsSHA256(pendingArgs)}, "applied"},
		{"reject a chat proposal", 11, 1, api.ActParams{ApprovalVerb: api.ApprovalReject}, "rejected"},
		{"retry a workbench proposal", 12, 2, api.ActParams{ApprovalVerb: api.ApprovalRetry}, "applied"},
		{"dismiss a chat proposal", 13, 3, api.ActParams{ApprovalVerb: api.ApprovalDismiss}, "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, reg, ran := fenceRig(t)
			for _, q := range []string{
				`INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')`,
				`INSERT INTO agent_actions (id, tool, args_json, reason, status, surface, conversation_id, created_at)
				VALUES (11, 'fake', '` + pendingArgs + `', 'r', 'pending', 'chat', 5, '2026-11-16T09:00:00Z')`,
				`INSERT INTO agent_actions (id, tool, external, args_json, reason, status, error, surface, context_type, context_id, created_at)
				VALUES (12, 'fake', 1, '` + pendingArgs + `', 'r', 'failed', 'boom', 'project', 'project', '1', '2026-11-16T09:00:00Z')`,
				`INSERT INTO agent_actions (id, tool, args_json, reason, status, error, surface, conversation_id, created_at)
				VALUES (13, 'once', '` + pendingArgs + `', 'r', 'failed', 'boom', 'chat', 5, '2026-11-16T09:00:00Z')`,
			} {
				if _, err := d.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			tw := fenceTower(d, ActDeps{Registry: reg, Wake: func() {}, Background: func(fn func()) { fn() }},
				func() bool { return false })
			resp := callAct(t, tw, actParams(t, ActionCardID(tc.local), api.ActApproval, tc.params), hubOrigin)
			if resp.Status != api.StatusOK {
				t.Fatalf("got %s %+v, want ok", resp.Status, resp.Refusal)
			}
			if got := actionStatusOf(t, d, tc.local); got != tc.want {
				t.Errorf("row %s, want %s", got, tc.want)
			}
			if tc.params.ApprovalVerb == api.ApprovalDismiss {
				if row(t, d, "agent_actions", tc.local)["dismissed_at"] == "" {
					t.Error("not dismissed")
				}
			}
			wantRan := int64(0)
			if tc.want == "applied" {
				wantRan = 1
			}
			if n := ran.Load(); n != wantRan {
				t.Errorf("%d tool runs, want %d", n, wantRan)
			}

			// The journalled row next to it: still the holder's.
			before := row(t, d, "agent_actions", tc.shared)
			resp = callAct(t, tw, actParams(t, ActionCardID(tc.shared), api.ActApproval, tc.params), hubOrigin)
			if resp.Status != api.StatusRefused || resp.Refusal.Code != api.CodeNotHolder {
				t.Fatalf("journalled a%d: got %s %+v, want refused not_holder", tc.shared, resp.Status, resp.Refusal)
			}
			after := row(t, d, "agent_actions", tc.shared)
			for col, v := range before {
				if after[col] != v {
					t.Errorf("journalled a%d.%s = %q, want %q unchanged", tc.shared, col, after[col], v)
				}
			}
			if n := ran.Load(); n != wantRan {
				t.Errorf("%d tool runs after the journalled press, want %d", n, wantRan)
			}
		})
	}
}

// TestInboxAct_OrphanedRecipeActionStaysFenced: a personal recipe's
// proposal ships while its run or output exists; once the parent is gone
// (a later run replaced the output, the run or the recipe was deleted) the
// row is still the one a peer may hold, so the phone's verbs on it are
// refused not_holder while another host holds the lease — nothing written,
// no tool run.
func TestInboxAct_OrphanedRecipeActionStaysFenced(t *testing.T) {
	cases := []struct {
		name    string
		ctxType string
		ctxID   string
		status  string
		drop    []string
		params  api.ActParams
	}{
		{"approve, output replaced", "automation_output", "21:0:h", "pending",
			[]string{`DELETE FROM automation_outputs WHERE id = 21`},
			api.ActParams{ApprovalVerb: api.ApprovalApprove, ArgsSHA256: tools.ArgsSHA256(pendingArgs)}},
		{"reject, run deleted", "automation_run", "11", "pending",
			[]string{`DELETE FROM automation_outputs WHERE run_id = 11`, `DELETE FROM automation_runs WHERE id = 11`},
			api.ActParams{ApprovalVerb: api.ApprovalReject}},
		{"retry, recipe deleted", "automation_output", "21:0:h", "failed",
			[]string{`DELETE FROM automation_outputs WHERE automation_id = 1`, `DELETE FROM automation_runs WHERE automation_id = 1`, `DELETE FROM automations WHERE id = 1`},
			api.ActParams{ApprovalVerb: api.ApprovalRetry}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, reg, ran := fenceRig(t)
			for _, q := range append([]string{
				`INSERT INTO automations (id, slug, scope, path, origin, name) VALUES (1, 'p', 'personal', 'p.md', 'owner', 'P')`,
				`INSERT INTO automation_runs (id, automation_id, trigger) VALUES (11, 1, 'manual')`,
				`INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body) VALUES (21, 1, 11, 'inbox', 't', 'b')`,
				`INSERT INTO agent_actions (id, tool, args_json, reason, status, error, surface, context_type, context_id, created_at)
				VALUES (31, 'fake', '` + pendingArgs + `', 'r', '` + tc.status + `', '', 'inbox', '` + tc.ctxType + `', '` + tc.ctxID + `', '2026-11-16T09:00:00Z')`,
			}, tc.drop...) {
				if _, err := d.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			tw := fenceTower(d, ActDeps{Registry: reg, Wake: func() {}, Background: func(fn func()) { fn() }},
				func() bool { return false })
			before := row(t, d, "agent_actions", 31)
			resp := callAct(t, tw, actParams(t, ActionCardID(31), api.ActApproval, tc.params), hubOrigin)
			if resp.Status != api.StatusRefused || resp.Refusal.Code != api.CodeNotHolder {
				t.Fatalf("got %s %+v, want refused not_holder", resp.Status, resp.Refusal)
			}
			after := row(t, d, "agent_actions", 31)
			for col, v := range before {
				if after[col] != v {
					t.Errorf("a31.%s = %q, want %q unchanged", col, after[col], v)
				}
			}
			if n := ran.Load(); n != 0 {
				t.Errorf("%d tool runs, want none", n)
			}
		})
	}
}
