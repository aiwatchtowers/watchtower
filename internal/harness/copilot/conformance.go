package copilot

import (
	"encoding/json"
	"fmt"

	"watchtower/internal/harness/acpkit"
)

// The module's side of the harness conformance suite
// (internal/harness/conformance).

// ReplayFailure is the error a turn returns for a recorded JSON-RPC error
// answer.
func (Module) ReplayFailure(recorded []byte) error {
	var answer struct {
		Error *struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorded, &answer); err != nil {
		return fmt.Errorf("recorded answer: %w", err)
	}
	if answer.Error == nil {
		return fmt.Errorf("recorded answer has no error")
	}
	e := answer.Error
	return typeFailure(&acpkit.RPCError{Code: e.Code, Message: e.Message, Data: e.Data}, "")
}
