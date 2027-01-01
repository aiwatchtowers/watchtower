package handlers

import (
	"encoding/json"
	"slices"
	"testing"

	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/wire"
)

// ruleAction is an action of kind on entity ("" = no entity); params are JSON
// texts, taken as sent.
func ruleAction(kind, entity string, params map[string]string) wire.ActionRequest {
	a := wire.ActionRequest{Kind: kind, Params: map[string]json.RawMessage{}}
	if entity != "" {
		a.EntityID = &entity
	}
	for k, v := range params {
		a.Params[k] = json.RawMessage(v)
	}
	return a
}

func TestSessionInputItemIsTheSessionRecord(t *testing.T) {
	rule := measureRules["session_input"]
	if rule == nil || !rule.NeedsWrite || !slices.Equal(rule.Kinds, []string{"session_chat"}) {
		t.Fatalf("rule %+v", rule)
	}
	text := map[string]string{"text": `"go on"`}
	if got := rule.Item(ruleAction("session_input", "7", text)); got != "7" {
		t.Errorf("item %q, want 7", got)
	}
	for _, entity := range []string{"", "seven", "0", "-7"} {
		if got := rule.Item(ruleAction("session_input", entity, text)); got != "" {
			t.Errorf("entity %q: item %q, want none", entity, got)
		}
	}
}

func TestChatRequestItem(t *testing.T) {
	rule := measureRules["session_chat_request"]
	if rule == nil || rule.NeedsWrite || !slices.Equal(rule.Kinds, []string{"session_chat"}) {
		t.Fatalf("rule %+v", rule)
	}
	for _, tc := range []struct {
		name, entity string
		params       map[string]string
		want         string
	}{
		{"main feed", "7", map[string]string{"session_id": "7"}, "7"},
		{"null agent", "7", map[string]string{"subagent_id": "null"}, "7"},
		{"subagent", "7", map[string]string{"subagent_id": `"a1"`, "tool_use_id": `"t1"`}, "7-a1"},
		{"malformed agent", "7", map[string]string{"subagent_id": "{"}, ""},
		{"agent not a text", "7", map[string]string{"subagent_id": "5"}, ""},
		{"malformed entity", "seven", nil, ""},
		{"no entity", "", nil, ""},
		{"session 0", "0", nil, ""},
	} {
		if got := rule.Item(ruleAction("session_chat_request", tc.entity, tc.params)); got != tc.want {
			t.Errorf("%s: item %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestMeasureRulesLeaveNudgeTableAlone(t *testing.T) {
	want := []hubslices.Kind{"terminal_session", "session_timeline"}
	if got := NudgeTable["session_input"]; !slices.Equal(got, want) {
		t.Errorf("session_input nudges %v, want %v", got, want)
	}
	for kind := range measureRules {
		if _, ok := NudgeTable[kind]; !ok {
			t.Errorf("%s has a measure rule and no NudgeTable entry", kind)
		}
	}
}
