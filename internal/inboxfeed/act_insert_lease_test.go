package inboxfeed

import (
	"strings"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// Owner ask #2739: an approve or retry whose tool inserts a row the
// always-on hub journals under a bare id (create_track, remind_me,
// create_idea) waits for the writer lease even when its own row is never
// journalled (a chat proposal, #2728): refused not_holder, nothing written,
// the row as it was. Reject and dismiss of such a row, and every verb on
// another tool's kept-local row, still run without the lease.

const (
	trackArgs  = `{"text":"Watch the acme launch","reason":"r"}`
	remindArgs = `{"remind_at":"2026-11-20T09:00:00Z","note":"follow up","reason":"r"}`
)

// insertRig is fenceRig plus the real create_track and remind_me tools and
// four kept-local chat rows: create_track pending #21, remind_me failed
// #22, create_track pending #23 (for reject) and create_track failed #24
// (for rejecting a failed row).
func insertRig(t *testing.T) (*db.DB, *tools.Registry) {
	t.Helper()
	d, reg, _ := fenceRig(t)
	for _, tool := range []*tools.Tool{tools.NewCreateTrack(), tools.NewRemindMe()} {
		if err := reg.Register(tool); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO agent_actions (id, tool, args_json, reason, status, surface, conversation_id, created_at)
		VALUES (21, 'create_track', '` + trackArgs + `', 'r', 'pending', 'chat', 5, '2026-11-16T09:00:00Z')`,
		`INSERT INTO agent_actions (id, tool, args_json, reason, status, error, surface, conversation_id, created_at)
		VALUES (22, 'remind_me', '` + remindArgs + `', 'r', 'failed', 'boom', 'chat', 5, '2026-11-16T09:00:00Z')`,
		`INSERT INTO agent_actions (id, tool, args_json, reason, status, surface, conversation_id, created_at)
		VALUES (23, 'create_track', '` + trackArgs + `', 'r', 'pending', 'chat', 5, '2026-11-16T09:00:00Z')`,
		`INSERT INTO agent_actions (id, tool, args_json, reason, status, error, surface, conversation_id, created_at)
		VALUES (24, 'create_track', '` + trackArgs + `', 'r', 'failed', 'boom', 'chat', 5, '2026-11-16T09:00:00Z')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return d, reg
}

var insertOrigins = []struct {
	name string
	o    tower.Origin
}{{"phone", hubOrigin}, {"mac", socket}}

func TestInboxAct_KeptLocalInsertWaitsForTheLease(t *testing.T) {
	cases := []struct {
		name   string
		id     int64
		params api.ActParams
		table  string
	}{
		{"approve create_track", 21, api.ActParams{ApprovalVerb: api.ApprovalApprove, ArgsSHA256: tools.ArgsSHA256(trackArgs)}, "tracks"},
		{"retry remind_me", 22, api.ActParams{ApprovalVerb: api.ApprovalRetry}, "reminders"},
	}
	for _, o := range insertOrigins {
		for _, tc := range cases {
			// holds: never, or only for the handler's own pre-check (the
			// lease lost before the decision's or the claim's write).
			for _, lease := range []struct {
				name  string
				holds func() bool
			}{{"no lease", func() bool { return false }}, {"lease lost mid-call", leaseUntil(1)}} {
				t.Run(o.name+"/"+tc.name+"/"+lease.name, func(t *testing.T) {
					d, reg := insertRig(t)
					before := row(t, d, "agent_actions", tc.id)
					rows := count(t, d, `SELECT COUNT(*) FROM `+tc.table)
					background := 0
					tw := fenceTower(d, ActDeps{Registry: reg, Wake: func() {},
						Background: func(fn func()) { background++; fn() }}, lease.holds)
					resp := callAct(t, tw, actParams(t, ActionCardID(tc.id), api.ActApproval, tc.params), o.o)
					// A retry has no decision to write: a lease lost after the
					// pre-check refuses Apply's claim, which runs after the
					// answer (in Background over the hub; over the socket the
					// answer is the row's unchanged state).
					claimOnly := lease.name != "no lease" && tc.params.ApprovalVerb == api.ApprovalRetry
					if !claimOnly && (resp.Status != api.StatusRefused || resp.Refusal.Code != api.CodeNotHolder) {
						t.Fatalf("got %s %+v, want refused not_holder", resp.Status, resp.Refusal)
					}
					if lease.name == "no lease" && !strings.Contains(resp.Refusal.Sentence, "waits until your Mac has taken work back from the always-on host") {
						t.Errorf("sentence %q does not say it waits for the Mac", resp.Refusal.Sentence)
					}
					after := row(t, d, "agent_actions", tc.id)
					for col, v := range before {
						if after[col] != v {
							t.Errorf("a%d.%s = %q, want %q unchanged", tc.id, col, after[col], v)
						}
					}
					if n := count(t, d, `SELECT COUNT(*) FROM `+tc.table); n != rows {
						t.Errorf("%d %s rows, want %d", n, tc.table, rows)
					}
					if background != 0 && !claimOnly {
						t.Errorf("%d background runs, want none", background)
					}
					if n := count(t, d, `SELECT COUNT(*) FROM tower_requests`); n != 0 && !claimOnly {
						t.Errorf("%d tower_requests rows, want none: a later press must run afresh", n)
					}
				})
			}
		}
	}
}

func TestInboxAct_KeptLocalInsertRunsWithTheLease(t *testing.T) {
	for _, o := range insertOrigins {
		t.Run(o.name, func(t *testing.T) {
			d, reg := insertRig(t)
			tw := fenceTower(d, ActDeps{Registry: reg, Wake: func() {}, Background: func(fn func()) { fn() }},
				func() bool { return true })
			resp := callAct(t, tw, actParams(t, ActionCardID(21), api.ActApproval,
				api.ActParams{ApprovalVerb: api.ApprovalApprove, ArgsSHA256: tools.ArgsSHA256(trackArgs)}), o.o)
			if resp.Status != api.StatusOK {
				t.Fatalf("approve: got %s %+v, want ok", resp.Status, resp.Refusal)
			}
			if s := actionStatusOf(t, d, 21); s != "applied" {
				t.Errorf("a21 %s, want applied", s)
			}
			if n := count(t, d, `SELECT COUNT(*) FROM tracks`); n != 1 {
				t.Errorf("%d tracks rows, want 1", n)
			}
			reminders := count(t, d, `SELECT COUNT(*) FROM reminders`)
			resp = callAct(t, tw, actParams(t, ActionCardID(22), api.ActApproval,
				api.ActParams{ApprovalVerb: api.ApprovalRetry}), o.o)
			if resp.Status != api.StatusOK {
				t.Fatalf("retry: got %s %+v, want ok", resp.Status, resp.Refusal)
			}
			if s := actionStatusOf(t, d, 22); s != "applied" {
				t.Errorf("a22 %s, want applied", s)
			}
			if n := count(t, d, `SELECT COUNT(*) FROM reminders`); n != reminders+1 {
				t.Errorf("%d reminders rows, want %d", n, reminders+1)
			}
		})
	}
}

// TestInboxAct_KeptLocalInsertRejectStaysLocal: rejecting such a row, a
// pending one or a failed one, inserts nothing, so it runs without the
// lease, as #2728 has it (Dismiss takes only a NoRetry or session-applied
// row, which none of these tools is); and a kept-local row of a tool that
// inserts nothing journalled still applies.
func TestInboxAct_KeptLocalInsertRejectStaysLocal(t *testing.T) {
	for _, o := range insertOrigins {
		t.Run(o.name, func(t *testing.T) {
			d, reg := insertRig(t)
			if _, err := d.Exec(`INSERT INTO agent_actions (id, tool, args_json, reason, status, surface, conversation_id, created_at)
				VALUES (11, 'fake', '` + pendingArgs + `', 'r', 'pending', 'chat', 5, '2026-11-16T09:00:00Z')`); err != nil {
				t.Fatal(err)
			}
			tw := fenceTower(d, ActDeps{Registry: reg, Wake: func() {}, Background: func(fn func()) { fn() }},
				func() bool { return false })
			for _, step := range []struct {
				id     int64
				params api.ActParams
				want   string
			}{
				{23, api.ActParams{ApprovalVerb: api.ApprovalReject}, "rejected"},
				{24, api.ActParams{ApprovalVerb: api.ApprovalReject}, "rejected"},
				{11, api.ActParams{ApprovalVerb: api.ApprovalApprove, ArgsSHA256: tools.ArgsSHA256(pendingArgs)}, "applied"},
			} {
				resp := callAct(t, tw, actParams(t, ActionCardID(step.id), api.ActApproval, step.params), o.o)
				if resp.Status != api.StatusOK {
					t.Fatalf("a%d %s: got %s %+v, want ok", step.id, step.params.ApprovalVerb, resp.Status, resp.Refusal)
				}
				if s := actionStatusOf(t, d, step.id); s != step.want {
					t.Errorf("a%d %s, want %s", step.id, s, step.want)
				}
			}
			if n := count(t, d, `SELECT COUNT(*) FROM tracks`); n != 0 {
				t.Errorf("%d tracks rows, want none", n)
			}
		})
	}
}
