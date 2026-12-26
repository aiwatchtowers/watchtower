package db

import (
	"slices"
	"strings"
	"sync/atomic"
)

// builtinToolCallTool is a chat's built-in call (tools.BuiltinToolCallTool,
// #2595): session-applied, never a connector call.
const builtinToolCallTool = "builtin_tool_call"

// storedConnectorCallTool is the stored name every existing connector-call
// row carries (data, never renamed): db's floor, so a process that reaches
// db without internal/harness/all still treats those rows as connector
// calls (AGENT-05, AGENT-07).
const storedConnectorCallTool = "claude_ai_connector_call"

// connectorCallTools is the registered source of the stored tool names of
// class connector_call; nil until RegisterConnectorCallTools.
var connectorCallTools atomic.Pointer[func() []string]

// RegisterConnectorCallTools installs the source of the stored tool names
// whose class is connector_call (harness.ToolNames): the "waits on the
// owner" SQL (AwaitingOwnerClause, the needs-approval run's clause) and the
// stale sweep's session-applied list read them on every use, so a module
// registered later (a test's fake) counts too. internal/harness/all
// registers it at init, next to the kind validator, since db cannot import
// the harness registry; a test main of this package registers its own. The
// registered names add to the stored floor (storedConnectorCallTool), which
// counts with none registered. The last registration wins; nil unregisters.
func RegisterConnectorCallTools(names func() []string) {
	if names == nil {
		connectorCallTools.Store(nil)
		return
	}
	connectorCallTools.Store(&names)
}

// ConnectorCallTools is the stored floor and the registered connector-call
// tool names, sorted, each once.
func ConnectorCallTools() []string {
	names := []string{storedConnectorCallTool}
	if f := connectorCallTools.Load(); f != nil {
		names = append(names, (*f)()...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// SessionAppliedTools are the tools whose rows only their chat session
// runs (tools.Tool.AppliedBySession): a chat's built-in call and every
// connector call. The session's own expiry settles them
// (ExpireSessionCalls), and a call whose outcome is unknown waits for the
// owner's Dismiss (AGENT-07, ask #342), so CloseStaleAgentActions never
// touches them. Pinned to the registry by internal/tools/testdata/
// session_applied_tools.json.
func SessionAppliedTools() []string {
	out := append([]string{builtinToolCallTool}, ConnectorCallTools()...)
	slices.Sort(out)
	return out
}

// sqlStrings is names as SQL string literals for an IN list, a single
// quote doubled ("" for none).
func sqlStrings(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = "'" + strings.ReplaceAll(n, "'", "''") + "'"
	}
	return strings.Join(quoted, ",")
}

// connectorCallIn is `tool IN (<connector-call names>)`.
func connectorCallIn() string { return `tool IN (` + sqlStrings(ConnectorCallTools()) + `)` }
