package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"watchtower/internal/db"
)

// BuiltinToolCallTool is the agent_actions tool name of a Claude Code
// built-in call (Bash, Edit, WebFetch, a Read outside the chat's folder…)
// a chat's permission gate holds for the owner's Allow (spec
// 2026-12-03-chat-workbench-parity §2, #2595).
const BuiltinToolCallTool = "builtin_tool_call"

// builtinCallInterrupted is the error of a builtin_tool_call row a dead
// session left executing (ExpireSessionCalls): the command may have run in
// part, and the row is never run again (NoRetry).
const builtinCallInterrupted = "interrupted"

// builtinCallArgs is the schema shape only (jsonschema.For makes input an
// object); Validate decodes into storedBuiltinCall.
type builtinCallArgs struct {
	// Tool is the built-in the model called (Bash, Edit, WebFetch…), Input
	// its exact arguments, Cwd the chat's folder the call runs in, TurnID
	// the chat turn. AlwaysKey and AlwaysLabel are the Allow always rule
	// the card offers ("" = none: a compound command, a secret, a home
	// root); TouchesCredentials marks a command naming Watchtower's or the
	// assistant's credentials. Reason is the gate's line for the card ("runs
	// a command") — every proposal row carries one.
	Tool               string         `json:"tool"`
	Input              map[string]any `json:"input"`
	Cwd                string         `json:"cwd"`
	TurnID             string         `json:"turn_id"`
	AlwaysKey          string         `json:"always_key"`
	AlwaysLabel        string         `json:"always_label"`
	TouchesCredentials bool           `json:"touches_credentials"`
	Reason             string         `json:"reason"`
}

// StoredBuiltinCall is a builtin_tool_call row's args; Input stays raw so
// the approved call runs byte for byte as the owner saw it.
type StoredBuiltinCall struct {
	Tool               string          `json:"tool"`
	Input              json.RawMessage `json:"input"`
	Cwd                string          `json:"cwd"`
	TurnID             string          `json:"turn_id"`
	AlwaysKey          string          `json:"always_key"`
	AlwaysLabel        string          `json:"always_label"`
	TouchesCredentials bool            `json:"touches_credentials"`
	Reason             string          `json:"reason"`
}

// NewBuiltinToolCall is the session-applied record of one built-in call a
// chat's gate asks the owner about: External and AlwaysAsk, so no trust row
// or grant ever executes it (AGENT-03); AppliedBySession, so no MCP surface
// lists it and Apply refuses it — only the chat process whose CLI request is
// waiting claims the approved row and lets the CLI run it; NoRetry, so a
// row that failed (a call cut off mid-command included) is never run again.
// It takes no edits: Allow always names the call as shown.
func NewBuiltinToolCall() *Tool {
	return &Tool{
		Name: BuiltinToolCallTool,
		Description: "A Claude Code built-in call (a command, a file edit, a web fetch) held by the chat until the " +
			"owner allows it. Recorded by the chat's permission gate; never offered to a model.",
		InputSchema:      mustWriteSchema[builtinCallArgs](BuiltinToolCallTool),
		Access:           AccessWrite,
		External:         true,
		AlwaysAsk:        true,
		AppliedBySession: true,
		NoRetry:          true,
		Surfaces:         AllChatSurfaces(),
		Validate:         validateBuiltinCall,
		Execute: func(context.Context, *db.DB, Call) (any, error) {
			// Unreachable through the registry (Apply refuses the tool before
			// its claim); a direct caller gets the same refusal.
			return nil, fmt.Errorf("%s %w", BuiltinToolCallTool, ErrSessionApplied)
		},
	}
}

func validateBuiltinCall(_ context.Context, _ *db.DB, raw json.RawMessage) error {
	var a StoredBuiltinCall
	if err := decodeStrict(raw, &a); err != nil {
		return err
	}
	if strings.TrimSpace(a.Tool) == "" {
		return &ValidationError{Msg: "tool is required"}
	}
	if !isJSONObject(a.Input) {
		return &ValidationError{Msg: "input must be a JSON object"}
	}
	return nil
}

// Rule outcome keys of a builtin_tool_call row's result_json: `actions
// approve --always` stores {"rule": "saved"} or {"rule_error": "<err>"}
// while the row is pending, and FinishSessionCall keeps them beside the
// call's own result ({"rule_error": …, "result": <call result>}).
const (
	RuleOutcomeSaved = "saved"
	ruleKey          = "rule"
	ruleErrorKey     = "rule_error"
)

// RuleOutcomeJSON is the result_json `approve --always` stores: the rule
// saved, or why it was not.
func RuleOutcomeJSON(ruleErr error) string {
	m := map[string]string{ruleKey: RuleOutcomeSaved}
	if ruleErr != nil {
		m = map[string]string{ruleErrorKey: ruleErr.Error()}
	}
	b, _ := json.Marshal(m) // a map of strings always marshals
	return string(b)
}

// withRuleOutcome merges the rule outcome a row already carries (current,
// its result_json) with the call's own result: "" when current holds no
// outcome, so every other row keeps its result as is.
func withRuleOutcome(current, result string) string {
	var prior map[string]json.RawMessage
	if json.Unmarshal([]byte(current), &prior) != nil {
		return ""
	}
	merged := map[string]json.RawMessage{}
	for _, k := range []string{ruleKey, ruleErrorKey} {
		if v, ok := prior[k]; ok {
			merged[k] = v
		}
	}
	if len(merged) == 0 {
		return ""
	}
	if result != "" {
		merged["result"] = json.RawMessage(result)
	}
	b, err := json.Marshal(merged)
	if err != nil {
		return ""
	}
	return string(b)
}
