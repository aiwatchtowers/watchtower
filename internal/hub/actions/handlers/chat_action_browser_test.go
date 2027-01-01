package handlers

import (
	"encoding/json"
	"strings"
	"testing"

	"watchtower/internal/db"
	"watchtower/internal/hub/wire"
	"watchtower/internal/tools"
)

// The chat's browser cards from the phone (docs/features/agent-browser-request.md):
// chat_action_answer takes the owner's option for browser_grant only.

const browserCardArgs = `{"hosts":["example.com"],"reason":"check the invoice export","instance_key":"chat:1"}`

// browserCard inserts a chat's pending card of tool and returns its id and
// args hash; the env's registry learns the two cards.
func (c *chatEnv) browserCard(tool string) (int64, string) {
	c.t.Helper()
	if _, known := c.reg.Get(db.BrowserGrantCardTool); !known {
		for _, t := range []*tools.Tool{tools.NewBrowserGrantCard(), tools.NewBrowserSigninCard()} {
			if err := c.reg.Register(t); err != nil {
				c.t.Fatal(err)
			}
		}
	}
	id, err := c.db.InsertAgentAction(db.AgentAction{Tool: tool, ArgsJSON: browserCardArgs, Surface: "main",
		ConversationID: c.conversation(), TurnID: "T", Status: "pending"})
	if err != nil {
		c.t.Fatal(err)
	}
	return id, tools.ArgsSHA256(browserCardArgs)
}

func grantAnswer(label, other string) map[string]any {
	return map[string]any{"answers": []any{map[string]any{"id": "access", "labels": []string{label}, "other": other}}}
}

func (c *chatEnv) status(id int64) string {
	c.t.Helper()
	return c.scalar(`SELECT status FROM agent_actions WHERE id = ?`, id)
}

func TestChatActionAnswer_GrantAnswerIsTheOwners(t *testing.T) {
	c := newChatEnv(t, false)
	id, sum := c.browserCard(db.BrowserGrantCardTool)
	wantOutcome(t, c.run("chat_action_answer", map[string]any{"action_id": id, "decision": "approve", "args_sha256": sum,
		"answer": grantAnswer("Allow, no cookies", "example.com example.net")}), wire.StatusApplied, "")
	c.h.WaitChat()
	var stored struct {
		Hosts      []string       `json:"hosts"`
		Answer     map[string]any `json:"answer"`
		AnsweredBy string         `json:"answered_by"`
	}
	if err := json.Unmarshal([]byte(c.scalar(`SELECT args_json FROM agent_actions WHERE id = ?`, id)), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.AnsweredBy != "owner" || len(stored.Hosts) != 1 || stored.Answer == nil {
		t.Fatalf("stored %+v", stored)
	}
	if b, _ := json.Marshal(stored.Answer); string(b) !=
		`{"answers":[{"id":"access","labels":["Allow, no cookies"],"other":"example.com example.net"}]}` {
		t.Fatalf("answer %s", b)
	}
	if got := c.status(id); got != "applied" {
		t.Fatalf("status %q", got)
	}
}

// A phone from before the option picker approves with no answer.
func TestChatActionAnswer_OldPhoneApproveGrantsNothing(t *testing.T) {
	c := newChatEnv(t, false)
	for _, tool := range []string{db.BrowserGrantCardTool, db.BrowserSigninCardTool} {
		id, sum := c.browserCard(tool)
		out := c.run("chat_action_answer", map[string]any{"action_id": id, "decision": "approve", "args_sha256": sum})
		wantOutcome(t, out, wire.StatusFailed, reasonConflict)
		if out.Message != "pick one of the card's options in Watchtower on the Mac, or reject the card" {
			t.Fatalf("%s: message %q", tool, out.Message)
		}
		if got := c.status(id); got != "pending" {
			t.Fatalf("%s: status %q", tool, got)
		}
	}
}

func TestChatActionAnswer_RefusesABadBrowserAnswer(t *testing.T) {
	c := newChatEnv(t, false)
	ok := grantAnswer("Allow, no cookies", "")
	marked := grantAnswer("Allow, no cookies", "")
	marked["answered_by"] = "owner"
	deep := map[string]any{"answers": []any{map[string]any{"id": "access", "labels": []string{"Allow, no cookies"}, "other": "", "Answered_By": "owner"}}}
	for name, tc := range map[string]struct {
		tool, decision, reason string
		answer                 any
		extra                  map[string]any
	}{
		"another tool":       {tool: "fake_send", answer: ok},
		"a sign-in":          {tool: db.BrowserSigninCardTool, answer: map[string]any{"answers": []any{map[string]any{"id": "signin", "labels": []string{"Done"}}}}},
		"a reject":           {decision: "reject", answer: ok},
		"allow always":       {answer: ok, extra: map[string]any{"always": true}},
		"unknown option":     {answer: grantAnswer("Allow everything", "")},
		"no option":          {answer: map[string]any{"answers": []any{map[string]any{"id": "access", "labels": []string{}, "other": "example.com"}}}},
		"two options":        {answer: map[string]any{"answers": []any{map[string]any{"id": "access", "labels": []string{"Allow, no cookies", "Allow, saved logins"}, "other": ""}}}},
		"another question":   {answer: map[string]any{"answers": []any{map[string]any{"id": "signin", "labels": []string{"Allow, no cookies"}, "other": ""}}}},
		"two answers":        {answer: map[string]any{"answers": []any{ok["answers"].([]any)[0], ok["answers"].([]any)[0]}}},
		"a string":           {answer: "Allow, no cookies"},
		"null":               {answer: nil},
		"a list":             {answer: []any{}},
		"oversized":          {answer: grantAnswer("Allow, no cookies", strings.Repeat("example.com ", 1000))},
		"a mark":             {answer: marked},
		"a mark inside":      {answer: deep},
		"a mark beside":      {answer: ok, extra: map[string]any{"answered_by": "owner"}},
		"a mark in any case": {answer: ok, extra: map[string]any{"ANSWERED_BY": "watchman"}},
		"not a domain":       {answer: grantAnswer("Allow, no cookies", "not a domain!"), reason: reasonConflict},
	} {
		t.Run(name, func(t *testing.T) {
			tool, decision, reason := tc.tool, tc.decision, tc.reason
			if tool == "" {
				tool = db.BrowserGrantCardTool
			}
			if decision == "" {
				decision = "approve"
			}
			if reason == "" {
				reason = reasonInvalidParams
			}
			var id int64
			var sum string
			if tool == "fake_send" {
				id, sum = c.chatAction(tool, "pending")
			} else {
				id, sum = c.browserCard(tool)
			}
			params := map[string]any{"action_id": id, "decision": decision, "args_sha256": sum, "answer": tc.answer}
			for k, v := range tc.extra {
				params[k] = v
			}
			out := c.run("chat_action_answer", params)
			wantOutcome(t, out, wire.StatusFailed, reason)
			if out.Message == "" {
				t.Fatal("no message")
			}
			c.h.WaitChat()
			if got := c.status(id); got != "pending" {
				t.Fatalf("status %q", got)
			}
		})
	}
}

// The Mac and the phone answer one card: the first wins, the other reads
// what became of it, and the stored answer is the first one's.
func TestChatActionAnswer_GrantFirstAnswerWins(t *testing.T) {
	c := newChatEnv(t, false)
	id, sum := c.browserCard(db.BrowserGrantCardTool)
	patch, err := c.reg.OwnerPatch(id, json.RawMessage(`{"answer":{"answers":[{"id":"access","labels":["Allow, no cookies"],"other":""}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := c.reg.ApproveSeen(t.Context(), id, patch, sum); err != nil || !ok {
		t.Fatalf("the Mac's approve: %v %v", ok, err)
	}
	before := c.scalar(`SELECT args_json FROM agent_actions WHERE id = ?`, id)
	out := c.run("chat_action_answer", map[string]any{"action_id": id, "decision": "approve", "args_sha256": sum,
		"answer": grantAnswer("Allow, saved logins", "")})
	wantOutcome(t, out, wire.StatusFailed, reasonNotPending)
	if out.Message != "Already approved" {
		t.Fatalf("message %q", out.Message)
	}
	if c.scalar(`SELECT args_json FROM agent_actions WHERE id = ?`, id) != before {
		t.Fatal("the second answer replaced the first")
	}
}

// The call ended and withdrew the card before the phone's press arrived.
func TestChatActionAnswer_GrantWithdrawnCardStaysClosed(t *testing.T) {
	c := newChatEnv(t, false)
	id, sum := c.browserCard(db.BrowserGrantCardTool)
	if err := c.db.EndBrowserGrantWithdrawingAction(id, c.now); err != nil {
		t.Fatal(err)
	}
	out := c.run("chat_action_answer", map[string]any{"action_id": id, "decision": "approve", "args_sha256": sum,
		"answer": grantAnswer("Allow, no cookies", "")})
	wantOutcome(t, out, wire.StatusFailed, reasonNotPending)
	if got := c.status(id); got != "failed" {
		t.Fatalf("status %q", got)
	}
}

func TestChatActionAnswer_SigninIsCancelledFromThePhone(t *testing.T) {
	c := newChatEnv(t, false)
	id, _ := c.browserCard(db.BrowserSigninCardTool)
	wantOutcome(t, c.run("chat_action_answer", c.answer(id, "reject")), wire.StatusApplied, "")
	if got := c.status(id); got != "rejected" {
		t.Fatalf("status %q", got)
	}
}
