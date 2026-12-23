package inboxfeed

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

func pressKeyOf(t *testing.T, req api.ActRequest) (string, string) {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	target, verb, err := ActPressKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	return target, verb
}

func TestActPressKey(t *testing.T) {
	if target, verb := pressKeyOf(t, api.ActRequest{Target: "a12", Verb: api.ActDone}); target != "a12" || verb != "done" {
		t.Fatalf("done: (%q, %q)", target, verb)
	}
	i := 1
	press := api.ActRequest{Target: "a12", Verb: api.ActPress, Params: api.ActParams{Index: &i}}
	if target, verb := pressKeyOf(t, press); target != "a12" || verb != "press" {
		t.Fatalf("press: (%q, %q)", target, verb)
	}
	if _, _, err := ActPressKey(json.RawMessage(`{"target":`)); err == nil {
		t.Fatal("malformed params read without an error")
	}
}

func TestActPressKey_ApprovalVerbIsPartOfTheVerb(t *testing.T) {
	for _, v := range []api.ApprovalVerb{api.ApprovalApprove, api.ApprovalReject} {
		req := api.ActRequest{Target: "a12", Verb: api.ActApproval, Params: api.ActParams{ApprovalVerb: v}}
		if _, verb := pressKeyOf(t, req); verb != "approval:"+string(v) {
			t.Fatalf("%s: verb %q", v, verb)
		}
	}
}

func TestRegisterActSetsPressKey(t *testing.T) {
	r := &tower.Registry{}
	RegisterAct(r, ActDeps{})
	for _, c := range r.Commands() {
		if c.Name == "inbox.act" {
			if c.Spec.PressKeyFor == nil || !c.Spec.Replicated {
				t.Fatalf("inbox.act spec: PressKeyFor set %v, Replicated %v", c.Spec.PressKeyFor != nil, c.Spec.Replicated)
			}
			return
		}
	}
	t.Fatal("inbox.act is not registered")
}

// pressedAct is inbox.act's params for the phone's press pressID, sent
// under a fresh request id.
func pressedAct(t *testing.T, pressID, target string, verb api.ActVerb, p api.ActParams) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(api.ActRequest{WriteParams: api.WriteParams{RequestID: newRequestID(), PressID: pressID},
		Target: target, Verb: verb, Params: p})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The reminder verbs write through the reminder's own methods, never
// Ctx.Write: their press is still recorded done, so a second delivery of
// it (a new request id) answers the first result instead of running again.
func TestInboxAct_ReminderPressRecorded(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    api.ActParams
	}{
		{"done", api.ActParams{RefKind: api.RefReminder, RefID: 1, RefVerb: api.RefDone}},
		{"snooze", api.ActParams{RefKind: api.RefReminder, RefID: 1, RefVerb: api.RefSnooze, Until: "2026-11-17T09:00:00Z"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := seeded(t, reminderSeed())
			tw := fenceTower(d, ActDeps{Wake: func() {}}, func() bool { return true })
			first := callAct(t, tw, pressedAct(t, "p1", "r1", api.ActRef, tc.p), hubOrigin)
			second := callAct(t, tw, pressedAct(t, "p1", "r1", api.ActRef, tc.p), hubOrigin)
			if first.Status != api.StatusOK || second.Status != api.StatusOK || string(second.Result) != string(first.Result) {
				t.Fatalf("first %s %s, second %s %s; want the second to answer the first", first.Status, first.Result, second.Status, second.Result)
			}
			if n := count(t, d, `SELECT COUNT(*) FROM owner_presses WHERE host = '' AND press_id = 'p1' AND state = 'done'`); n != 1 {
				t.Fatalf("%d done press rows, want 1", n)
			}
		})
	}
}

// A row's Reply proposes through the tools registry, never Ctx.Write: its
// press is recorded done, so a second delivery answers the first result
// (not reply_waiting) and proposes nothing more.
func TestInboxAct_ReplyProposePressRecorded(t *testing.T) {
	d := seeded(t, []string{`INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, permalink, created_at)
		VALUES (1, '3:C1', '1.0', 'U1', 'mention', 'https://acme.slack.com/archives/C1/p1', '2026-11-16T07:00:00Z')`})
	reg := tools.New(d)
	schema, err := jsonschema.For[struct {
		Channel   string `json:"channel"`
		Text      string `json:"text"`
		Reason    string `json:"reason"`
		AccountID int64  `json:"account_id"`
	}](nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(&tools.Tool{Name: "send_slack_message", Description: "t", InputSchema: schema,
		Access: tools.AccessWrite, Surfaces: []string{tools.InboxSurface},
		Validate: func(context.Context, *db.DB, json.RawMessage) error { return nil },
		Execute:  func(context.Context, *db.DB, tools.Call) (any, error) { return nil, nil }}); err != nil {
		t.Fatal(err)
	}
	tw := fenceTower(d, ActDeps{Registry: reg}, func() bool { return true })
	p := api.ActParams{RefKind: api.RefInboxItem, RefID: 1, Text: "On it"}
	first := callAct(t, tw, pressedAct(t, "p1", "messages", api.ActReplyPropose, p), hubOrigin)
	second := callAct(t, tw, pressedAct(t, "p1", "messages", api.ActReplyPropose, p), hubOrigin)
	if first.Status != api.StatusOK || second.Status != api.StatusOK || string(second.Result) != string(first.Result) {
		t.Fatalf("first %s %s, second %s %+v; want the second to answer the first", first.Status, first.Result, second.Status, second.Refusal)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM agent_actions`); n != 1 {
		t.Fatalf("%d proposals, want 1", n)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM owner_presses WHERE host = '' AND press_id = 'p1' AND state = 'done'`); n != 1 {
		t.Fatalf("%d done press rows, want 1", n)
	}
}
