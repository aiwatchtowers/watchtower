package tools

import (
	"context"
	"encoding/json"
	"errors"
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
	// the card offers ("" = none: an unreadable command, a secret, a home
	// root); AlwaysKeys is every rule it offers (several for a compound Bash
	// line, #2874; AlwaysKey is its first, kept for older readers; absent on
	// rows of older binaries); TouchesCredentials marks a command naming Watchtower's or the
	// assistant's credentials. Reason is the gate's line for the card ("runs
	// a command") — every proposal row carries one.
	Tool               string         `json:"tool"`
	Input              map[string]any `json:"input"`
	Cwd                string         `json:"cwd"`
	TurnID             string         `json:"turn_id"`
	AlwaysKey          string         `json:"always_key"`
	AlwaysKeys         []string       `json:"always_keys,omitempty"`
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
	AlwaysKeys         []string        `json:"always_keys,omitempty"`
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

// ApproveSeenAlways is ApproveSeen for the owner's Allow always on a
// builtin_tool_call card (`actions approve --always`, #2595): every check of
// ApproveSeen runs first; then, in one transaction, the row is approved and
// only then the card's rules saved — all of them or none (#2874) — and
// their outcome stored on the row ({"rule":"saved"} / {"rule_error":…}),
// which the chat's claim and finish keep. A refused approve saves no rule.
// Rules that cannot be saved still approve the call once; the error is
// ruleErr. A row that is not a
// builtin_tool_call offering a rule is ErrNoAlwaysRule, nothing written.
func (r *Registry) ApproveSeenAlways(ctx context.Context, id int64, patch json.RawMessage,
	seenArgsSHA256 string) (ok bool, ruleErr error, err error) {
	ok, err = r.approveSeen(ctx, id, patch, seenArgsSHA256, func(row *db.AgentAction, args json.RawMessage) (bool, error) {
		rules, err := alwaysRulesOf(row)
		if err != nil {
			return false, err
		}
		landed, rErr, err := r.wdb().ApproveAgentActionWithRule(row.ID, row.ArgsJSON, string(args), rules, RuleOutcomeJSON)
		ruleErr = rErr
		return landed, err
	})
	return ok, ruleErr, err
}

// ErrNoAlwaysRule refuses an Allow always on a row whose card offers none.
var ErrNoAlwaysRule = errors.New("offers no Allow always rule")

// AlwaysRuleOffered reports whether row is a builtin_tool_call whose card
// offers an Allow always rule.
func AlwaysRuleOffered(row *db.AgentAction) bool {
	_, err := alwaysRulesOf(row)
	return err == nil
}

// alwaysRulesOf is every rule the card offers: always_keys when the row
// carries them, else its one always_key (a row of an older binary). A key
// without its separator is a rule with empty fields — saved as malformed,
// the approve still lands.
func alwaysRulesOf(row *db.AgentAction) ([]db.ChatToolRule, error) {
	if row.Tool != BuiltinToolCallTool {
		return nil, ErrNoAlwaysRule
	}
	var call StoredBuiltinCall
	// A call touching Watchtower's or the assistant's credentials never gets
	// a rule, whatever the caller (defence in depth: its card offers none).
	if err := json.Unmarshal([]byte(row.ArgsJSON), &call); err != nil || call.TouchesCredentials {
		return nil, ErrNoAlwaysRule
	}
	keys := call.AlwaysKeys
	if len(keys) == 0 && call.AlwaysKey != "" {
		keys = []string{call.AlwaysKey}
	}
	if len(keys) == 0 {
		return nil, ErrNoAlwaysRule
	}
	rules := make([]db.ChatToolRule, 0, len(keys))
	for _, key := range keys {
		tool, pattern, _ := strings.Cut(key, "\x00")
		if pattern == "" {
			tool = ""
		}
		rules = append(rules, db.ChatToolRule{Tool: tool, Pattern: pattern})
	}
	return rules, nil
}

// Rule outcome keys of a builtin_tool_call row's result_json: `actions
// approve --always` stores {"rule": "saved"} or {"rule_error": "<err>"}
// with the approval (ApproveSeenAlways), and FinishSessionCall keeps them beside the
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

// RuleOutcomeOf reads an Allow always press's outcome off a row's
// result_json: saved when the rule was written, ruleErr when it was not
// (the call was allowed once); both zero when the row carries none.
func RuleOutcomeOf(resultJSON string) (saved bool, ruleErr string) {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(resultJSON), &m) != nil {
		return false, ""
	}
	var rule, errText string
	_ = json.Unmarshal(m[ruleKey], &rule)
	_ = json.Unmarshal(m[ruleErrorKey], &errText)
	return rule == RuleOutcomeSaved, errText
}

// withRuleOutcome is a builtin_tool_call row's finished result_json: the
// call's own output always nested under "result", beside the rule outcome
// the row already carries (current). The output never sits at the top
// level, so output that happens to hold "rule" or "rule_error" keys is
// never read as the approval's rule outcome (RuleOutcomeOf). "" when there
// is neither an output nor an outcome.
func withRuleOutcome(current, result string) string {
	var prior map[string]json.RawMessage
	_ = json.Unmarshal([]byte(current), &prior) // no prior object: no outcome
	merged := map[string]json.RawMessage{}
	for _, k := range []string{ruleKey, ruleErrorKey} {
		if v, ok := prior[k]; ok {
			merged[k] = v
		}
	}
	if len(merged) == 0 && result == "" {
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
