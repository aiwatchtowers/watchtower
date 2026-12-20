package chatengine

import (
	"encoding/json"

	"watchtower/internal/chat/connectorpolicy"
)

// isBrowserStep reports a step that is one plain `watchtower browser` call,
// read as the gate reads it. Only this answer goes on the wire: the command
// may hold a secret, so it is neither sent nor logged.
func isBrowserStep(name, argsJSON string) bool {
	return name == "Bash" && connectorpolicy.IsBrowserCall(json.RawMessage(argsJSON))
}
