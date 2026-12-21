package chatengine

import (
	"encoding/json"

	"watchtower/internal/chat/connectorpolicy"
)

// browserVerb is the verb of a running step that is one plain `watchtower
// browser` call, read as the gate reads it; "" for any other. Only a live step
// asks: the database does not know whether a call waits for the owner. Only the verb goes on
// the wire: the rest of the command may hold a secret, so it is neither sent
// nor logged.
func browserVerb(name, argsJSON string) string {
	if name != "Bash" {
		return ""
	}
	return connectorpolicy.BrowserVerb(json.RawMessage(argsJSON))
}
