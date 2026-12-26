package inboxfeed

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/db"
	"watchtower/internal/tools"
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

// A failed row of a retired tool (tools.RetiredTools, the project console's,
// #3058) is refused like a NoRetry one, before anything claims it, and the
// reason says the tool was removed and the card is dismissed (no chat
// proposes it again): the row stays failed with its own error.
func TestRetryAction_RetiredToolFailedIsUnsupported(t *testing.T) {
	d, _, reg := approvalRig(t, nil)
	if _, err := d.Exec(`UPDATE agent_actions SET tool = 'set_project_goal', surface = 'orchestrator', status = 'failed', error = 'the host closed' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	_, _, run, err := RetryAction(d, reg, 1, actNow)
	var r *ActionRefusal
	if !errors.As(err, &r) || r.Code != api.CodeUnsupported || r.Reason != "this tool was removed; dismiss the card." || run {
		t.Fatalf("a failed retired row was retried: run %v err %v", run, err)
	}
	row, err := d.GetAgentAction(1)
	if err != nil || row.Status != "failed" || row.Error != "the host closed" {
		t.Fatalf("the refusal changed the row: %+v %v", row, err)
	}
}

// The refusal names the chat by the row's surface, not the tool's: the same
// tool fails in the goal chat and on an old project console row (#3058
// removed the console; its rows stay).
func TestRetryAction_NoRetryNamesTheToolsChat(t *testing.T) {
	for _, c := range []struct{ surface, want string }{
		{tools.SurfaceWatchman, "ask Watchman to do it again."},
		{"orchestrator", reasonNoRetry},
	} {
		t.Run(c.surface, func(t *testing.T) {
			d, _, reg := approvalRig(t, nil)
			tl := &tools.Tool{Name: "both_chats", Access: tools.AccessWrite, NoRetry: true,
				Surfaces:    []string{tools.SurfaceWatchman, tools.SurfaceInboxTuning},
				InputSchema: &jsonschema.Schema{Type: "object"},
				Validate:    func(context.Context, *db.DB, json.RawMessage) error { return nil },
				Execute:     func(context.Context, *db.DB, tools.Call) (any, error) { return nil, nil }}
			if err := reg.Register(tl); err != nil {
				t.Fatal(err)
			}
			if _, err := d.Exec(`UPDATE agent_actions SET tool = 'both_chats', surface = ?, status = 'failed', error = 'stale' WHERE id = 1`,
				c.surface); err != nil {
				t.Fatal(err)
			}
			_, _, _, err := RetryAction(d, reg, 1, actNow)
			var r *ActionRefusal
			if !errors.As(err, &r) || r.Reason != c.want {
				t.Fatalf("refusal = %v, want %q", err, c.want)
			}
		})
	}
}

// TestRetryNote_BySurface: the note a failed no-retry row carries follows
// the row's surface; today's note stays for every other one.
func TestRetryNote_BySurface(t *testing.T) {
	for surface, want := range map[string]string{
		tools.SurfaceWatchman: "ask Watchman to do it again.",
		"orchestrator":        "ask Tune to propose it again.",
		"inbox_tuning":        "ask Tune to propose it again.",
		"":                    "ask Tune to propose it again.",
	} {
		if got := noRetryReason(surface); got != want {
			t.Errorf("surface %q: %q, want %q", surface, got, want)
		}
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

// A failed artifact edit is asked of its own chat again, not of Tune.
func TestRetryAction_ArtifactEditNamesTheChat(t *testing.T) {
	d, _, reg := approvalRig(t, nil)
	if err := reg.Register(tools.NewArtifactEdit()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE agent_actions SET tool = 'artifact_edit', surface = 'main', status = 'failed', error = 'disk full' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	_, _, run, err := RetryAction(d, reg, 1, actNow)
	var r *ActionRefusal
	if !errors.As(err, &r) || r.Code != api.CodeUnsupported || r.Reason != "ask the chat to edit the artifact again." || run {
		t.Fatalf("run %v err %v", run, err)
	}
}
