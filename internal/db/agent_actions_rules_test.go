package db

import (
	"errors"
	"testing"
)

// ruleOutcome is the outcome func the tests pass: the rule's error text or
// "saved", stored as-is in result_json.
func ruleOutcome(err error) string {
	if err != nil {
		return `{"rule_error":"` + err.Error() + `"}`
	}
	return `{"rule":"saved"}`
}

func insertPendingCall(t *testing.T, d *DB, args string) int64 {
	t.Helper()
	id, err := d.InsertAgentAction(AgentAction{Tool: "builtin_tool_call", External: true, ArgsJSON: args,
		Reason: "runs a command", Surface: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func rulePatterns(t *testing.T, d *DB) map[string]bool {
	t.Helper()
	rules, err := d.ListChatToolRules()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, r := range rules {
		got[r.Tool+" "+r.Pattern] = true
	}
	return got
}

func TestApproveWithRules_SavesAll(t *testing.T) {
	d := openTestDB(t)
	id := insertPendingCall(t, d, `{"a":1}`)
	ok, ruleErr, err := d.ApproveAgentActionWithRule(id, `{"a":1}`, `{"a":1}`,
		[]ChatToolRule{{Tool: "Bash", Pattern: "git log"}, {Tool: "Bash", Pattern: "head"}}, ruleOutcome)
	if err != nil || !ok || ruleErr != nil {
		t.Fatalf("ok=%v ruleErr=%v err=%v", ok, ruleErr, err)
	}
	got := rulePatterns(t, d)
	if len(got) != 2 || !got["Bash git log"] || !got["Bash head"] {
		t.Fatalf("rules = %v", got)
	}
	row, err := d.GetAgentAction(id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "approved" || row.ResultJSON != `{"rule":"saved"}` {
		t.Fatalf("row = %s %s", row.Status, row.ResultJSON)
	}
}

// One refused rule (an unknown tool fails the CHECK) undoes every rule of
// the press; the call is still approved once and the error kept on the row.
func TestApproveWithRules_OneFailsNoneKept(t *testing.T) {
	d := openTestDB(t)
	id := insertPendingCall(t, d, `{"a":1}`)
	ok, ruleErr, err := d.ApproveAgentActionWithRule(id, `{"a":1}`, `{"a":1}`,
		[]ChatToolRule{{Tool: "Bash", Pattern: "head"}, {Tool: "Nope", Pattern: "x"}}, ruleOutcome)
	if err != nil || !ok || ruleErr == nil {
		t.Fatalf("ok=%v ruleErr=%v err=%v", ok, ruleErr, err)
	}
	if got := rulePatterns(t, d); len(got) != 0 {
		t.Fatalf("rules = %v, want none", got)
	}
	row, err := d.GetAgentAction(id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "approved" || row.ResultJSON == `{"rule":"saved"}` || row.ResultJSON == "" {
		t.Fatalf("row = %s %s", row.Status, row.ResultJSON)
	}
}

// A malformed rule anywhere in the list inserts nothing, before any write.
func TestApproveWithRules_MalformedNoneKept(t *testing.T) {
	d := openTestDB(t)
	id := insertPendingCall(t, d, `{"a":1}`)
	ok, ruleErr, err := d.ApproveAgentActionWithRule(id, `{"a":1}`, `{"a":1}`,
		[]ChatToolRule{{Tool: "Bash", Pattern: "head"}, {}}, ruleOutcome)
	if err != nil || !ok || !errors.Is(ruleErr, ErrMalformedRule) {
		t.Fatalf("ok=%v ruleErr=%v err=%v", ok, ruleErr, err)
	}
	if got := rulePatterns(t, d); len(got) != 0 {
		t.Fatalf("rules = %v, want none", got)
	}
}

// Two cards offering overlapping keys, approved in turn, leave one row per
// distinct rule: the shared key is not duplicated and neither press fails.
func TestApproveWithRules_OverlappingPressesOneRowEach(t *testing.T) {
	d := openTestDB(t)
	a := insertPendingCall(t, d, `{"a":1}`)
	b := insertPendingCall(t, d, `{"b":1}`)
	for _, p := range []struct {
		id    int64
		args  string
		rules []ChatToolRule
	}{
		{a, `{"a":1}`, []ChatToolRule{{Tool: "Bash", Pattern: "git log"}, {Tool: "Bash", Pattern: "head"}}},
		{b, `{"b":1}`, []ChatToolRule{{Tool: "Bash", Pattern: "head"}, {Tool: "Bash", Pattern: "wc"}}},
	} {
		ok, ruleErr, err := d.ApproveAgentActionWithRule(p.id, p.args, p.args, p.rules, ruleOutcome)
		if err != nil || !ok || ruleErr != nil {
			t.Fatalf("row %d: ok=%v ruleErr=%v err=%v", p.id, ok, ruleErr, err)
		}
	}
	rules, err := d.ListChatToolRules()
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 3 {
		t.Fatalf("rules = %+v, want 3", rules)
	}
}

// A second press on a row already approved writes nothing: no rule, no
// outcome.
func TestApproveWithRules_SecondPressWritesNothing(t *testing.T) {
	d := openTestDB(t)
	id := insertPendingCall(t, d, `{"a":1}`)
	if ok, _, err := d.ApproveAgentActionWithRule(id, `{"a":1}`, `{"a":1}`,
		[]ChatToolRule{{Tool: "Bash", Pattern: "head"}}, ruleOutcome); err != nil || !ok {
		t.Fatalf("first press ok=%v err=%v", ok, err)
	}
	ok, ruleErr, err := d.ApproveAgentActionWithRule(id, `{"a":1}`, `{"a":1}`,
		[]ChatToolRule{{Tool: "Bash", Pattern: "wc"}}, ruleOutcome)
	if err != nil || ok || ruleErr != nil {
		t.Fatalf("second press ok=%v ruleErr=%v err=%v", ok, ruleErr, err)
	}
	if got := rulePatterns(t, d); len(got) != 1 || !got["Bash head"] {
		t.Fatalf("rules = %v", got)
	}
}
