package inboxfeed

import (
	"encoding/json"
	"strings"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// builtinArgs is a chat's built-in call whose card offers Allow always
// "git log" (key "" = no rule).
func builtinArgs(t testing.TB, key string) string {
	t.Helper()
	b, err := json.Marshal(tools.StoredBuiltinCall{Tool: "Bash", Input: json.RawMessage(`{"command":"git log -5"}`),
		Cwd: "/work/acme", TurnID: "t1", AlwaysKey: key, AlwaysLabel: "Allow always “git log”", Reason: "runs a command"})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// builtinRig seeds pending builtin_tool_call #1 with args.
func builtinRig(t *testing.T, args string) (*db.DB, *tools.Registry) {
	t.Helper()
	d, _ := seededAt(t, nil)
	if _, err := d.Exec(`INSERT INTO agent_actions (id, tool, args_json, reason, status, created_at)
		VALUES (1, 'builtin_tool_call', ?, 'runs a command', 'pending', '2026-11-16T09:00:00Z')`, args); err != nil {
		t.Fatal(err)
	}
	reg := tools.New(d)
	if err := reg.Register(tools.NewBuiltinToolCall()); err != nil {
		t.Fatal(err)
	}
	return d, reg
}

func alwaysParams(t testing.TB, verb api.ApprovalVerb, sha string) json.RawMessage {
	return actParams(t, "a1", api.ActApproval, api.ActParams{ApprovalVerb: verb, ArgsSHA256: sha, Always: true})
}

// Allow always through inbox.act (#2595), from the Mac's Inbox and the
// phone's: the approval and its rule land together; the session call is
// left to its chat (applying), and the feed's card carries the outcome.
func TestInboxAct_AlwaysSavesTheRuleWithTheApproval(t *testing.T) {
	args := builtinArgs(t, "Bash\x00git log")
	for name, o := range map[string]tower.Origin{"socket": socket, "hub": hub} {
		t.Run(name, func(t *testing.T) {
			d, reg := builtinRig(t, args)
			deps := ActDeps{Registry: reg, Background: func(func()) {}}
			tw := actTower(d, actNow, deps)
			res := actResult(t, callAct(t, tw, alwaysParams(t, api.ApprovalApprove, tools.ArgsSHA256(args)), o))
			if res.Status != statusApplying {
				t.Fatalf("result %+v, want applying", res)
			}
			if s := actionStatusOf(t, d, 1); s != "approved" {
				t.Fatalf("row %s, want approved", s)
			}
			rules, err := d.ListChatToolRules()
			if err != nil || len(rules) != 1 || rules[0].Tool != "Bash" || rules[0].Pattern != "git log" {
				t.Fatalf("rules %+v (%v)", rules, err)
			}
			row, _ := d.GetAgentAction(1)
			if saved, ruleErr := tools.RuleOutcomeOf(row.ResultJSON); !saved || ruleErr != "" {
				t.Errorf("outcome %q", row.ResultJSON)
			}
		})
	}
}

// Allow always on a compound card saves every rule it offers (#2874 T4).
func TestInboxAct_AlwaysSavesEveryKey(t *testing.T) {
	b, err := json.Marshal(tools.StoredBuiltinCall{Tool: "Bash", Input: json.RawMessage(`{"command":"git log | head"}`),
		Cwd: "/work/acme", TurnID: "t1", AlwaysKey: "Bash\x00git log", AlwaysKeys: []string{"Bash\x00git log", "Bash\x00head"},
		AlwaysLabel: "Allow always “git log”, “head”", Reason: "runs a command"})
	if err != nil {
		t.Fatal(err)
	}
	args := string(b)
	d, reg := builtinRig(t, args)
	tw := actTower(d, actNow, ActDeps{Registry: reg, Background: func(func()) {}})
	res := actResult(t, callAct(t, tw, alwaysParams(t, api.ApprovalApprove, tools.ArgsSHA256(args)), socket))
	if res.Status != statusApplying {
		t.Fatalf("result %+v, want applying", res)
	}
	rules, err := d.ListChatToolRules()
	if err != nil || len(rules) != 2 || rules[0].Pattern != "git log" || rules[1].Pattern != "head" {
		t.Fatalf("rules %+v (%v)", rules, err)
	}
	row, _ := d.GetAgentAction(1)
	if saved, ruleErr := tools.RuleOutcomeOf(row.ResultJSON); !saved || ruleErr != "" {
		t.Errorf("outcome %q", row.ResultJSON)
	}
}

// always is refused, writing nothing, on a reject and on a card that offers
// no rule (a line the gate cannot read, a secret, a home root).
func TestInboxAct_AlwaysRefusedWithoutARule(t *testing.T) {
	args := builtinArgs(t, "")
	d, reg := builtinRig(t, args)
	tw := actTower(d, actNow, ActDeps{Registry: reg})
	for _, verb := range []api.ApprovalVerb{api.ApprovalApprove, api.ApprovalReject} {
		resp := callAct(t, tw, alwaysParams(t, verb, tools.ArgsSHA256(args)), socket)
		if resp.Status != api.StatusRefused || resp.Refusal.Code != api.CodeUnsupported {
			t.Fatalf("%s: got %s %+v, want refused unsupported", verb, resp.Status, resp.Refusal)
		}
	}
	if s := actionStatusOf(t, d, 1); s != "pending" {
		t.Errorf("row %s, want pending", s)
	}
	if rules, _ := d.ListChatToolRules(); len(rules) != 0 {
		t.Errorf("rules %+v", rules)
	}
}

// The approval card of a built-in call carries its Allow always outcome:
// saved, or the error of a rule that could not be saved.
func TestApprovals_BuiltinCardCarriesTheRuleOutcome(t *testing.T) {
	for name, tc := range map[string]struct {
		result    string
		saved     bool
		ruleError string
	}{
		"saved":   {`{"rule":"saved","result":"ok"}`, true, ""},
		"error":   {`{"rule_error":"adding chat tool rule: disk full"}`, false, "adding chat tool rule: disk full"},
		"no rule": {`{"result":"ok"}`, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := &snapshot{}
			ap := s.approvalOf(actionRow{ID: 1, Tool: tools.BuiltinToolCallTool,
				ArgsJSON: builtinArgs(t, "Bash\x00git log"), Status: "approved", ResultJSON: tc.result})
			if ap.RuleSaved != tc.saved || ap.RuleError != tc.ruleError {
				t.Errorf("saved %v error %q", ap.RuleSaved, ap.RuleError)
			}
		})
	}
}

// Allow always never goes without the digest of the args the owner saw
// (AGENT-07): refused, the row pending, no rule (#2595 fix round 1).
func TestInboxAct_AlwaysNeedsTheShownDigest(t *testing.T) {
	args := builtinArgs(t, "Bash\x00git log")
	for name, o := range map[string]tower.Origin{"socket": socket, "hub": hub} {
		t.Run(name, func(t *testing.T) {
			d, reg := builtinRig(t, args)
			tw := actTower(d, actNow, ActDeps{Registry: reg, Background: func(func()) {}})
			resp := callAct(t, tw, alwaysParams(t, api.ApprovalApprove, ""), o)
			if resp.Status != api.StatusRefused || resp.Refusal.Code != api.CodeChanged {
				t.Fatalf("got %s %+v, want refused changed", resp.Status, resp.Refusal)
			}
			if s := actionStatusOf(t, d, 1); s != "pending" {
				t.Errorf("row %s, want pending", s)
			}
			if rules, _ := d.ListChatToolRules(); len(rules) != 0 {
				t.Errorf("rules %+v", rules)
			}
		})
	}
}

// A rule that cannot be saved still allows the call once, and the answer
// says so (Note): the phone's card leaves the list on the approve, so the
// note is where the owner reads it (#2595 fix round 1).
func TestInboxAct_AlwaysRuleNotSavedAnswersANote(t *testing.T) {
	args := builtinArgs(t, "Nope\x00git log") // a tool the rules table refuses
	d, reg := builtinRig(t, args)
	tw := actTower(d, actNow, ActDeps{Registry: reg, Background: func(func()) {}})
	res := actResult(t, callAct(t, tw, alwaysParams(t, api.ApprovalApprove, tools.ArgsSHA256(args)), hub))
	if res.Status != statusApplying || !strings.HasPrefix(res.Note, "Allowed once — the rule was not saved: ") {
		t.Fatalf("result %+v", res)
	}
	if s := actionStatusOf(t, d, 1); s != "approved" {
		t.Errorf("row %s, want approved", s)
	}
}
