package inboxfeed

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// RetryAction and DismissAction are the one retry and dismiss rule of an
// approval row, shared by inbox.act and the hub's chat_action_answer (mobile
// Inbox spec §12.9).

func refusalCode(t *testing.T, err error) api.RefusalCode {
	t.Helper()
	var r *ActionRefusal
	if !errors.As(err, &r) {
		t.Fatalf("err %v, want an ActionRefusal", err)
	}
	return r.Code
}

func TestRetryAction_FailedRowIsReadyToRun(t *testing.T) {
	d, _, reg := approvalRig(t, nil)
	if _, err := d.Exec(`UPDATE agent_actions SET status = 'failed', error = 'boom' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	row, res, run, err := RetryAction(d, reg, 1, actNow)
	if err != nil || !run || row == nil || row.ID != 1 || res.Already {
		t.Fatalf("row %v res %+v run %v err %v", row, res, run, err)
	}
	if actionStatusOf(t, d, 1) != "failed" {
		t.Fatal("RetryAction ran the row itself")
	}
}

func TestRetryAction_AppliedIsAlreadyAndPendingIsChanged(t *testing.T) {
	d, _, reg := approvalRig(t, nil)
	if _, _, _, err := RetryAction(d, reg, 1, actNow); refusalCode(t, err) != api.CodeChanged {
		t.Fatal("a pending row was retried")
	}
	if _, err := d.Exec(`UPDATE agent_actions SET status = 'applied' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	_, res, run, err := RetryAction(d, reg, 1, actNow)
	if err != nil || run || !res.Already || res.Status != statusApplied {
		t.Fatalf("res %+v run %v err %v", res, run, err)
	}
	if _, _, _, err := RetryAction(d, reg, 42, actNow); refusalCode(t, err) != api.CodeNotFound {
		t.Fatal("a missing row was not not_found")
	}
}

func TestRetryAction_SessionCallIsUnsupported(t *testing.T) {
	d, _, reg := approvalRig(t, nil)
	if err := reg.Register(tools.NewConnectorCall("claude_ai_connector_call")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE agent_actions SET tool = 'claude_ai_connector_call', status = 'failed' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := RetryAction(d, reg, 1, actNow); refusalCode(t, err) != api.CodeUnsupported {
		t.Fatal("a session call was retried")
	}
}

// A failed row of a NoRetry tool (propose_inbox_route) is refused, its
// error kept; an approved one (an apply that never started) still runs.
func TestRetryAction_NoRetryToolFailedIsUnsupported(t *testing.T) {
	d, _, reg := approvalRig(t, nil)
	tl := &tools.Tool{Name: "no_retry_tool", Access: tools.AccessWrite, NoRetry: true,
		InputSchema: &jsonschema.Schema{Type: "object"},
		Validate:    func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute:     func(context.Context, *db.DB, tools.Call) (any, error) { return nil, nil }}
	if err := reg.Register(tl); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE agent_actions SET tool = 'no_retry_tool', status = 'failed', error = 'stale' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	_, _, run, err := RetryAction(d, reg, 1, actNow)
	var r *ActionRefusal
	if !errors.As(err, &r) || r.Code != api.CodeUnsupported || r.Reason != reasonNoRetry || run {
		t.Fatalf("a failed NoRetry row was retried: run %v err %v", run, err)
	}
	if actionStatusOf(t, d, 1) != "failed" {
		t.Fatal("the refusal changed the row")
	}
	if _, err := d.Exec(`UPDATE agent_actions SET status = 'approved' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, _, run, err := RetryAction(d, reg, 1, actNow); err != nil || !run {
		t.Fatalf("an approved NoRetry row did not run: run %v err %v", run, err)
	}
}

// The refusal names the chat that proposed the change: a Watchman tool's is
// not Tune.
func TestRetryAction_NoRetryNamesTheToolsChat(t *testing.T) {
	d, _, reg := approvalRig(t, nil)
	tl := &tools.Tool{Name: "watchman_like", Access: tools.AccessWrite, NoRetry: true, Surfaces: []string{tools.SurfaceWatchman},
		InputSchema: &jsonschema.Schema{Type: "object"},
		Validate:    func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute:     func(context.Context, *db.DB, tools.Call) (any, error) { return nil, nil }}
	if err := reg.Register(tl); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE agent_actions SET tool = 'watchman_like', status = 'failed', error = 'stale' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	_, _, _, err := RetryAction(d, reg, 1, actNow)
	var r *ActionRefusal
	if !errors.As(err, &r) || r.Reason != "ask Watchman to propose it again." {
		t.Fatalf("refusal = %v", err)
	}
}

func TestDismissAction_OnlyAnUnknownOutcomeAndTwiceIsAlready(t *testing.T) {
	d, _, reg := approvalRig(t, nil)
	if err := reg.Register(tools.NewConnectorCall("claude_ai_connector_call")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE agent_actions SET status = 'failed', error = 'boom' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := DismissAction(d, reg, 1); refusalCode(t, err) != api.CodeChanged {
		t.Fatal("an ordinary failed row was dismissed")
	}
	if _, err := d.Exec(`UPDATE agent_actions SET tool = 'claude_ai_connector_call',
		error = 'session ended while the call ran; outcome unknown' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	res, err := DismissAction(d, reg, 1)
	if err != nil || res.Already {
		t.Fatalf("first dismiss %+v %v", res, err)
	}
	var first string
	if err := d.QueryRow(`SELECT dismissed_at FROM agent_actions WHERE id = 1`).Scan(&first); err != nil || first == "" {
		t.Fatalf("not dismissed: %q %v", first, err)
	}
	res, err = DismissAction(d, reg, 1)
	if err != nil || !res.Already {
		t.Fatalf("second dismiss %+v %v", res, err)
	}
	if _, err := DismissAction(d, reg, 42); refusalCode(t, err) != api.CodeNotFound {
		t.Fatal("a missing row was not not_found")
	}
}

// A settled failed row (dismissed — a chat proposal a workbench merge closed,
// db.SettleAgentActionsTx) is refused changed in the preflight: no caller
// answers "approved" or "applying" for a row Apply would refuse.
func TestRetryAction_SettledRowIsChanged(t *testing.T) {
	d, _, reg := approvalRig(t, nil)
	if _, err := d.Exec(`UPDATE agent_actions SET status = 'failed', error = 'workbench 2 (tools) was merged into workbench 1 (acme); ask the chat again',
		dismissed_at = '2026-12-04T09:00:00Z' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	_, _, run, err := RetryAction(d, reg, 1, actNow)
	if refusalCode(t, err) != api.CodeChanged || run {
		t.Fatalf("a settled row was retried: run %v err %v", run, err)
	}
	if actionStatusOf(t, d, 1) != "failed" {
		t.Fatal("the refusal changed the row")
	}
}

// TestInboxAct_NoDeliveryLeavesTheRow: while the process cannot deliver, an
// approve and a retry of a DeliversHere row are refused over both transports
// and the row stays; a reject works.
func TestInboxAct_NoDeliveryLeavesTheRow(t *testing.T) {
	for name, origin := range map[string]tower.Origin{"socket": socket, "hub": hub} {
		t.Run(name, func(t *testing.T) {
			d, _, reg := approvalRig(t, nil)
			tool, _ := reg.Get("fake")
			tool.DeliversHere = func() bool { return false }
			tw := actTower(d, actNow, ActDeps{Registry: reg, Background: func(func()) { t.Error("a tool ran") }})
			refused := func(params json.RawMessage, status string) {
				t.Helper()
				resp := callAct(t, tw, params, origin)
				if resp.Refusal == nil || resp.Refusal.Code != api.CodeUnsupported || !strings.Contains(resp.Refusal.Sentence, "Nothing was typed") {
					t.Fatalf("status %s refusal %+v, want unsupported with the reason", resp.Status, resp.Refusal)
				}
				if s := actionStatusOf(t, d, 1); s != status {
					t.Fatalf("row %s, want %s", s, status)
				}
			}
			refused(approveParams(t, tools.ArgsSHA256(pendingArgs)), "pending")
			if _, err := d.Exec(`UPDATE agent_actions SET status = 'approved' WHERE id = 1`); err != nil {
				t.Fatal(err)
			}
			refused(actParams(t, "a1", api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalRetry}), "approved")
			if _, err := d.Exec(`UPDATE agent_actions SET status = 'pending' WHERE id = 1`); err != nil {
				t.Fatal(err)
			}
			actResult(t, callAct(t, tw, actParams(t, "a1", api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalReject}), origin))
			if s := actionStatusOf(t, d, 1); s != "rejected" {
				t.Fatalf("row %s, want rejected", s)
			}
		})
	}
}
