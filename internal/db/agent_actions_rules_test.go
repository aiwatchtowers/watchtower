package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// ruleOutcome is the outcome func the tests pass, shaped as the
// production one (tools.RuleOutcomeJSON): {"rule":"saved"} or
// {"rule_error":"<err>"}.
func ruleOutcome(err error) string {
	m := map[string]string{"rule": "saved"}
	if err != nil {
		m = map[string]string{"rule_error": err.Error()}
	}
	b, _ := json.Marshal(m)
	return string(b)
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
	var out map[string]string
	if err := json.Unmarshal([]byte(row.ResultJSON), &out); err != nil {
		t.Fatalf("result_json %q: %v", row.ResultJSON, err)
	}
	if row.Status != "approved" || out["rule_error"] == "" || out["rule"] != "" {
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

// A savepoint that cannot be rolled back to is no rule error: the rules may
// be half written, so the whole approve is rolled back and returned as err —
// the row stays pending, no rule is kept. A trigger raising ROLLBACK ends
// the transaction under the insert, so the ROLLBACK TO that follows fails.
func TestApproveWithRules_SavepointLostRollsBackTheApprove(t *testing.T) {
	d := openTestDB(t)
	if _, err := d.Exec(`CREATE TRIGGER chat_tool_rules_boom BEFORE INSERT ON chat_tool_rules
		WHEN NEW.pattern = 'boom' BEGIN SELECT RAISE(ROLLBACK, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	id := insertPendingCall(t, d, `{"a":1}`)
	ok, ruleErr, err := d.ApproveAgentActionWithRule(id, `{"a":1}`, `{"a":1}`,
		[]ChatToolRule{{Tool: "Bash", Pattern: "head"}, {Tool: "Bash", Pattern: "boom"}}, ruleOutcome)
	if err == nil || ok || ruleErr != nil {
		t.Fatalf("ok=%v ruleErr=%v err=%v; want a hard error", ok, ruleErr, err)
	}
	row, err := d.GetAgentAction(id)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "pending" || row.ResultJSON != "" {
		t.Fatalf("row = %s %q; want pending, no outcome", row.Status, row.ResultJSON)
	}
	if got := rulePatterns(t, d); len(got) != 0 {
		t.Fatalf("rules = %v, want none", got)
	}
}

// failingExecer fails the statement starting with fail.
type failingExecer struct {
	fail string
	seen []string
}

func (f *failingExecer) Exec(query string, _ ...any) (sql.Result, error) {
	f.seen = append(f.seen, query)
	if strings.HasPrefix(strings.TrimSpace(query), f.fail) {
		return nil, errors.New("disk I/O error")
	}
	return nil, nil
}

// Only a refused INSERT, undone cleanly, is a rule error; a savepoint that
// cannot be opened, rolled back to or released is a hard error.
func TestAddChatToolRulesTx_SavepointFailuresAreHard(t *testing.T) {
	rules := []ChatToolRule{{Tool: "Bash", Pattern: "head"}}
	for _, fail := range []string{"SAVEPOINT", "RELEASE"} {
		ruleErr, err := addChatToolRulesTx(&failingExecer{fail: fail}, rules)
		if err == nil || ruleErr != nil {
			t.Errorf("%s fails: ruleErr=%v err=%v; want a hard error", fail, ruleErr, err)
		}
	}
	ins := &failingExecer{fail: "INSERT"}
	ruleErr, err := addChatToolRulesTx(ins, rules)
	if err != nil || ruleErr == nil {
		t.Errorf("INSERT fails: ruleErr=%v err=%v; want a rule error", ruleErr, err)
	}
	if n := len(ins.seen); n != 4 || !strings.HasPrefix(ins.seen[2], "ROLLBACK TO") || !strings.HasPrefix(ins.seen[3], "RELEASE") {
		t.Errorf("statements = %q", ins.seen)
	}
}
