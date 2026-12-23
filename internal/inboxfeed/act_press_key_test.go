package inboxfeed

import (
	"encoding/json"
	"testing"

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
