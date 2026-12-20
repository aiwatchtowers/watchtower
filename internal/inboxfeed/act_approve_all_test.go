package inboxfeed

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// approveAllArgs is a group proposal's args; text "boom" fails its
// Execute, "slow" runs 200 s.
func approveAllArgs(text string) string {
	return `{"text":"` + text + `","reason":"r","client":"Claude Code"}`
}

// approveAllRig seeds conn-a's proposals #1..#3 (created #3, #1, #2 — not in
// id order), conn-a's newer #4 the press does not name, conn-b's #5, a
// plain proposal #6, and two rows under conn-a's context that are no
// group's: #7 on the main surface, #8 of another tool (AGENT-08); texts are
// the rows' own names. The rig's tool is registered under
// update_personal_target's name (a group admits only the three
// personal-target tools); it records the order it ran in and fails on
// "boom".
type approveAllRig struct {
	d   *db.DB
	reg *tools.Registry
	mu  sync.Mutex
	ran []string
}

func newApproveAllRig(t *testing.T, texts map[int64]string) *approveAllRig {
	t.Helper()
	text := func(id int64, def string) string {
		if s, ok := texts[id]; ok {
			return s
		}
		return def
	}
	rowOf := func(id int64, tool, surface, ctxType, ctxID, created string) string {
		return `(` + itoa(id) + `, '` + tool + `', '` + approveAllArgs(text(id, "t"+itoa(id))) + `', 'r', 'pending', '` +
			surface + `', '` + ctxType + `', '` + ctxID + `', '` + created + `')`
	}
	row := func(id int64, ctxType, ctxID, created string) string {
		return rowOf(id, approveAllTool, "targets", ctxType, ctxID, created)
	}
	d := seeded(t, []string{`INSERT INTO agent_actions (id, tool, args_json, reason, status, surface, context_type, context_id, created_at) VALUES ` +
		strings.Join([]string{
			row(1, "mcp_targets", "conn-a", "2026-11-16T09:01:00Z"),
			row(2, "mcp_targets", "conn-a", "2026-11-16T09:02:00Z"),
			row(3, "mcp_targets", "conn-a", "2026-11-16T09:00:00Z"),
			row(4, "mcp_targets", "conn-a", "2026-11-16T09:03:00Z"),
			row(5, "mcp_targets", "conn-b", "2026-11-16T09:04:00Z"),
			row(6, "", "", "2026-11-16T09:05:00Z"),
			rowOf(7, approveAllTool, "main", "mcp_targets", "conn-a", "2026-11-16T09:06:00Z"),
			rowOf(8, "create_target", "targets", "mcp_targets", "conn-a", "2026-11-16T09:07:00Z"),
		}, ", ")})
	r := &approveAllRig{d: d, reg: tools.New(d)}
	schema, err := jsonschema.For[map[string]any](nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.reg.Register(&tools.Tool{
		Name: approveAllTool, Description: "test tool", InputSchema: schema, Access: tools.AccessWrite,
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute: func(_ context.Context, _ *db.DB, c tools.Call) (any, error) {
			var a fakeArgs
			_ = json.Unmarshal(c.Args, &a)
			r.mu.Lock()
			r.ran = append(r.ran, a.Text)
			r.mu.Unlock()
			if a.Text == "slow" {
				time.Sleep(200 * time.Second)
			}
			if a.Text == "boom" {
				return nil, errors.New("the target is gone")
			}
			return map[string]any{"ok": true}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

// approveAllTool is the rig's tool name: one of a group's three tools.
const approveAllTool = "update_personal_target"

func itoa(id int64) string { return strconv.FormatInt(id, 10) }

// items are the press's ids, each with the digest of its stored args.
func (r *approveAllRig) items(t *testing.T, ids ...int64) []api.ApproveAllItem {
	t.Helper()
	out := make([]api.ApproveAllItem, 0, len(ids))
	for _, id := range ids {
		row, err := r.d.GetAgentAction(id)
		if err != nil || row == nil {
			t.Fatalf("action %d: %v", id, err)
		}
		out = append(out, api.ApproveAllItem{ID: id, ArgsSHA256: tools.ArgsSHA256(row.ArgsJSON)})
	}
	return out
}

func approveAllParams(t testing.TB, target string, items []api.ApproveAllItem) json.RawMessage {
	return actParams(t, target, api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalApproveAll, Items: items})
}

func (r *approveAllRig) statuses(t *testing.T, ids ...int64) []string {
	t.Helper()
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, actionStatusOf(t, r.d, id))
	}
	return out
}

// TestInboxAct_ApproveAllAppliesTheGroupOldestFirst: approve_all approves
// and applies the listed proposals of one agent in the order they were
// proposed (created_at, not id), each through the single approve's path;
// a newer proposal of the same agent the press does not name stays pending.
func TestInboxAct_ApproveAllAppliesTheGroupOldestFirst(t *testing.T) {
	r := newApproveAllRig(t, nil)
	tw := actTower(r.d, actNow, ActDeps{Registry: r.reg})
	res := actResult(t, callAct(t, tw, approveAllParams(t, "a1", r.items(t, 1, 2, 3)), socket))
	if res.Applied != 3 || res.Failed != 0 {
		t.Fatalf("result %+v, want 3 applied", res)
	}
	if got := strings.Join(r.ran, ","); got != "t3,t1,t2" {
		t.Errorf("ran %s, want t3,t1,t2 (created order)", got)
	}
	want := []api.ApproveAllResult{{ID: 3, Status: "applied"}, {ID: 1, Status: "applied"}, {ID: 2, Status: "applied"}}
	if !equalResults(res.Results, want) {
		t.Errorf("results %+v, want %+v", res.Results, want)
	}
	if got := r.statuses(t, 1, 2, 3, 4, 5); strings.Join(got, ",") != "applied,applied,applied,pending,pending" {
		t.Errorf("rows %v, want #4 (not named) and #5 (another agent) pending", got)
	}
}

func equalResults(a, b []api.ApproveAllResult) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestInboxAct_ApproveAllGoesOnPastAFailure: a row whose tool fails (its
// target deleted) stops nothing: the others apply, and the answer counts
// it failed with its error.
func TestInboxAct_ApproveAllGoesOnPastAFailure(t *testing.T) {
	r := newApproveAllRig(t, map[int64]string{1: "boom"})
	tw := actTower(r.d, actNow, ActDeps{Registry: r.reg})
	res := actResult(t, callAct(t, tw, approveAllParams(t, "a3", r.items(t, 1, 2, 3, 4)), socket))
	if res.Applied != 3 || res.Failed != 1 {
		t.Fatalf("result %+v, want 3 applied, 1 failed", res)
	}
	if got := strings.Join(r.ran, ","); got != "t3,boom,t2,t4" {
		t.Errorf("ran %s, want every row in created order", got)
	}
	if res.Results[1].ID != 1 || res.Results[1].Status != "failed" || !strings.Contains(res.Results[1].Error, "the target is gone") {
		t.Errorf("results %+v, want #1 failed with its error", res.Results)
	}
	if got := r.statuses(t, 1, 2, 3, 4); strings.Join(got, ",") != "failed,applied,applied,applied" {
		t.Errorf("rows %v", got)
	}
}

// TestInboxAct_ApproveAllArgsChangedFailsThatRowOnly: a row whose args
// changed since the card drew them is not approved (it stays pending); the
// rest apply.
func TestInboxAct_ApproveAllArgsChangedFailsThatRowOnly(t *testing.T) {
	r := newApproveAllRig(t, nil)
	tw := actTower(r.d, actNow, ActDeps{Registry: r.reg})
	items := r.items(t, 1, 2)
	items[0].ArgsSHA256 = tools.ArgsSHA256(`{"text":"other"}`)
	res := actResult(t, callAct(t, tw, approveAllParams(t, "a1", items), socket))
	if res.Applied != 1 || res.Failed != 1 {
		t.Fatalf("result %+v, want 1 applied, 1 failed", res)
	}
	if got := r.statuses(t, 1, 2); strings.Join(got, ",") != "pending,applied" {
		t.Errorf("rows %v, want #1 pending (args changed), #2 applied", got)
	}
	// The row's own words, never the whole call's "Couldn't approve them all: ".
	if res.Results[0].ID != 1 || res.Results[0].Error != "This proposal changed on the Mac — look again before approving." {
		t.Errorf("row #1 error %q", res.Results[0].Error)
	}
}

// TestInboxAct_ApproveAllRowErrorIsTheRowsOwnWords: a row decided under the
// press (rejected meanwhile) reads its reason as a sentence of its own; a
// fault reads only FaultSentence's reason, its raw error in the log.
func TestInboxAct_ApproveAllRowErrorIsTheRowsOwnWords(t *testing.T) {
	a := actor{req: api.ActRequest{Verb: api.ActApproval, Params: api.ActParams{ApprovalVerb: api.ApprovalApproveAll}}}
	if got := a.rowError(1, a.refuse(api.CodeChanged, "")); got != "This card changed — look again." {
		t.Errorf("refusal %q", got)
	}
	if got := a.rowError(1, errors.New("disk I/O error: /secret/path")); got != "Something went wrong on the Mac — try again." {
		t.Errorf("fault %q, want the generic reason without the raw error", got)
	}
}

// TestInboxAct_ApproveAllRefusals: ids of two agents, a row of no group, a
// target the items do not name, a missing digest or no items at all are
// refused before anything is written.
func TestInboxAct_ApproveAllRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target string
		items  func(r *approveAllRig) []api.ApproveAllItem
		code   api.RefusalCode
	}{
		{"two_agents", "a1", func(r *approveAllRig) []api.ApproveAllItem { return r.items(t, 1, 5) }, api.CodeChanged},
		{"no_group", "a6", func(r *approveAllRig) []api.ApproveAllItem { return r.items(t, 6) }, api.CodeUnsupported},
		{"group_and_no_group", "a1", func(r *approveAllRig) []api.ApproveAllItem { return r.items(t, 1, 6) }, api.CodeUnsupported},
		{"target_not_listed", "a3", func(r *approveAllRig) []api.ApproveAllItem { return r.items(t, 1, 2) }, api.CodeUnsupported},
		{"no_items", "a1", func(*approveAllRig) []api.ApproveAllItem { return nil }, api.CodeUnsupported},
		{"no_digest", "a1", func(r *approveAllRig) []api.ApproveAllItem {
			items := r.items(t, 1, 2)
			items[1].ArgsSHA256 = ""
			return items
		}, api.CodeChanged},
		// AGENT-08: a row that only claims the group's context — another
		// surface, another tool — is no group's row.
		{"main_surface_under_the_key", "a1", func(r *approveAllRig) []api.ApproveAllItem { return r.items(t, 1, 7) }, api.CodeUnsupported},
		{"other_tool_under_the_key", "a1", func(r *approveAllRig) []api.ApproveAllItem { return r.items(t, 1, 8) }, api.CodeUnsupported},
		{"duplicate", "a1", func(r *approveAllRig) []api.ApproveAllItem { return r.items(t, 1, 1) }, api.CodeUnsupported},
		{"missing_row", "a1", func(r *approveAllRig) []api.ApproveAllItem {
			return append(r.items(t, 1), api.ApproveAllItem{ID: 99, ArgsSHA256: "x"})
		}, api.CodeNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newApproveAllRig(t, nil)
			tw := actTower(r.d, actNow, ActDeps{Registry: r.reg})
			resp := callAct(t, tw, approveAllParams(t, tc.target, tc.items(r)), socket)
			if resp.Status != api.StatusRefused || resp.Refusal.Code != tc.code {
				t.Fatalf("got %s %+v, want refused %s", resp.Status, resp.Refusal, tc.code)
			}
			if got := r.statuses(t, 1, 2, 3, 4, 5, 6, 7, 8); strings.Count(strings.Join(got, ","), "pending") != 8 {
				t.Errorf("rows %v after a refusal, want every one pending", got)
			}
			if len(r.ran) != 0 {
				t.Errorf("ran %v after a refusal", r.ran)
			}
		})
	}
}

// TestInboxAct_ApproveAllNeedsTheSignedDesktop (AGENT-07): approve_all is
// the owner's gesture exactly as a single approve: a socket peer that is
// not the signed Desktop (an agent under its markers) is refused
// not_permitted and nothing is decided.
func TestInboxAct_ApproveAllNeedsTheSignedDesktop(t *testing.T) {
	for _, origin := range []tower.Origin{unsigned, {Transport: "socket"}} {
		r := newApproveAllRig(t, nil)
		tw := actTower(r.d, actNow, ActDeps{Registry: r.reg})
		resp := callAct(t, tw, approveAllParams(t, "a1", r.items(t, 1, 2, 3)), origin)
		if resp.Status != api.StatusRefused || resp.Refusal.Code != api.CodeNotPermitted ||
			!strings.HasSuffix(resp.Refusal.Sentence, "the owner decides in Watchtower Desktop.") {
			t.Fatalf("got %s %+v, want not_permitted", resp.Status, resp.Refusal)
		}
		if got := r.statuses(t, 1, 2, 3); strings.Join(got, ",") != "pending,pending,pending" {
			t.Errorf("rows %v, want pending", got)
		}
	}
}

// TestInboxAct_ApproveAllOverHubRunsInOneBackgroundPass: over the hub the
// call answers after the decisions, every row applying, and one background
// run applies them in created order.
func TestInboxAct_ApproveAllOverHubRunsInOneBackgroundPass(t *testing.T) {
	r := newApproveAllRig(t, nil)
	var later []func()
	tw := actTower(r.d, actNow, ActDeps{Registry: r.reg, Background: func(fn func()) { later = append(later, fn) }})
	res := actResult(t, callAct(t, tw, approveAllParams(t, "a1", r.items(t, 1, 2, 3)), hubOrigin))
	if res.Applied != 0 || res.Failed != 0 || len(res.Results) != 3 || res.Results[0].Status != "applying" {
		t.Fatalf("result %+v, want three applying", res)
	}
	if got := r.statuses(t, 1, 2, 3); strings.Join(got, ",") != "approved,approved,approved" {
		t.Fatalf("rows %v after the answer, want approved (decided, not run)", got)
	}
	if len(later) != 1 {
		t.Fatalf("%d background runs, want 1", len(later))
	}
	later[0]()
	if got := strings.Join(r.ran, ","); got != "t3,t1,t2" {
		t.Errorf("ran %s, want t3,t1,t2", got)
	}
}

// TestInboxAct_ApproveAllWaitIsCappedOnce: over the socket the call waits
// for the whole pass up to ApproveWaitCap once (not per row); past it the
// rows not done yet answer applying, and the pass goes on in order.
func TestInboxAct_ApproveAllWaitIsCappedOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newApproveAllRig(t, map[int64]string{1: "slow"})
		tw := actTower(r.d, actNow, ActDeps{Registry: r.reg})
		start := time.Now()
		res := actResult(t, callAct(t, tw, approveAllParams(t, "a1", r.items(t, 1, 2, 3)), socket))
		if waited := time.Since(start); waited != ApproveWaitCap {
			t.Errorf("answered after %v, want at the cap (%v)", waited, ApproveWaitCap)
		}
		want := []api.ApproveAllResult{{ID: 3, Status: "applied"}, {ID: 1, Status: "applying"}, {ID: 2, Status: "applying"}}
		if res.Applied != 1 || res.Failed != 0 || !equalResults(res.Results, want) {
			t.Errorf("result %+v, want #3 applied, #1 and #2 applying", res)
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if got := strings.Join(r.ran, ","); got != "t3,slow,t2" {
			t.Errorf("ran %s, want t3,slow,t2", got)
		}
		if got := r.statuses(t, 1, 2, 3); strings.Join(got, ",") != "applied,applied,applied" {
			t.Errorf("rows %v, want every one applied after the pass", got)
		}
	})
}

// TestInboxAct_ApproveAllOverDecidedRows (final review m8a): rows decided
// before the press — one applied (by a single approve elsewhere), one
// rejected — are never run again: the applied one answers applied as it
// is, the rejected one failed with its own sentence, and only the pending
// row runs.
func TestInboxAct_ApproveAllOverDecidedRows(t *testing.T) {
	r := newApproveAllRig(t, nil)
	if _, err := r.d.Exec(`UPDATE agent_actions SET status = 'applied' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.d.Exec(`UPDATE agent_actions SET status = 'rejected' WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	tw := actTower(r.d, actNow, ActDeps{Registry: r.reg})
	res := actResult(t, callAct(t, tw, approveAllParams(t, "a3", r.items(t, 1, 2, 3)), socket))
	if got := strings.Join(r.ran, ","); got != "t3" {
		t.Errorf("ran %s, want only the pending #3", got)
	}
	want := []api.ApproveAllResult{
		{ID: 3, Status: "applied"},
		{ID: 1, Status: "applied"},
		{ID: 2, Status: "failed", Error: "This card changed — look again."},
	}
	if res.Applied != 2 || res.Failed != 1 || !equalResults(res.Results, want) {
		t.Errorf("result %+v, want %+v (2 applied, 1 failed)", res, want)
	}
	if got := r.statuses(t, 1, 2, 3); strings.Join(got, ",") != "applied,rejected,applied" {
		t.Errorf("rows %v, want the decided rows as they were", got)
	}
}

// TestInboxAct_ApproveAllWithThePersonalTargetTools (final review m8e): one
// agent's three real proposals — a folder created with a move, a rename, a
// delete whose sub-targets changed since — go through approve_all in the
// order proposed: the first two apply, the delete fails with the tool's
// own apply-time sentence and deletes nothing.
func TestInboxAct_ApproveAllWithThePersonalTargetTools(t *testing.T) {
	d := seeded(t, nil)
	reg := tools.New(d)
	for _, tool := range []*tools.Tool{tools.NewCreatePersonalTargets(), tools.NewUpdatePersonalTarget(), tools.NewDeletePersonalTarget()} {
		if err := reg.Register(tool); err != nil {
			t.Fatal(err)
		}
	}
	target := func(text string, parent int64) int64 {
		t.Helper()
		id, err := d.CreateTarget(db.Target{Text: text, Status: "todo", Priority: "medium", Ownership: "mine",
			SourceType: "manual", ParentID: sql.NullInt64{Int64: parent, Valid: parent != 0}})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	offer, loop, old := target("Offer letter", 0), target("Interview loop", 0), target("Old idea", 0)
	target("Child", old)
	binding := tools.Binding{Surface: tools.TargetsSurface, ContextType: tools.TargetsContextType, ContextID: "conn-a", ClientName: "Claude Code"}
	propose := func(tool, args string) int64 {
		t.Helper()
		rc, err := reg.Propose(context.Background(), tool, json.RawMessage(args), binding)
		if err != nil || rc.Status != "pending" {
			t.Fatalf("propose %s: %+v %v", tool, rc, err)
		}
		return rc.ActionID
	}
	create := propose("create_personal_targets", `{"reason":"r","items":[{"key":"h","text":"Hiring","move_ids":[`+itoa(offer)+`]}]}`)
	rename := propose("update_personal_target", `{"reason":"r","target_id":`+itoa(loop)+`,"text":"Interview loop v2"}`)
	del := propose("delete_personal_target", `{"reason":"r","target_id":`+itoa(old)+`}`)
	target("Late child", old)

	items := make([]api.ApproveAllItem, 0, 3)
	for _, id := range []int64{create, rename, del} {
		row, err := d.GetAgentAction(id)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, api.ApproveAllItem{ID: id, ArgsSHA256: tools.ArgsSHA256(row.ArgsJSON)})
	}
	tw := actTower(d, actNow, ActDeps{Registry: reg})
	res := actResult(t, callAct(t, tw, approveAllParams(t, "a"+itoa(create), items), socket))
	if res.Applied != 2 || res.Failed != 1 || len(res.Results) != 3 {
		t.Fatalf("result %+v, want 2 applied, 1 failed", res)
	}
	if r := res.Results[2]; r.ID != del || r.Status != "failed" ||
		!strings.Contains(r.Error, "the target's sub-targets changed since the proposal") {
		t.Errorf("delete result %+v, want failed with the tool's sentence", r)
	}
	if got := strings.Join([]string{actionStatusOf(t, d, create), actionStatusOf(t, d, rename), actionStatusOf(t, d, del)}, ","); got != "applied,applied,failed" {
		t.Errorf("rows %s", got)
	}
	if got, err := d.GetTargetByID(int(loop)); err != nil || got.Text != "Interview loop v2" {
		t.Errorf("renamed target %+v %v", got, err)
	}
	if got, err := d.GetTargetByID(int(offer)); err != nil || !got.ParentID.Valid {
		t.Errorf("moved target %+v %v, want under the new folder", got, err)
	}
	if _, err := d.GetTargetByID(int(old)); err != nil {
		t.Errorf("the delete that failed removed its target: %v", err)
	}
}
