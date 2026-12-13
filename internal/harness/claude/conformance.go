package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// The module's side of the harness conformance suite
// (internal/harness/conformance): the recorded-output replay its failure
// cells run, and the cells it declares it cannot pass.

// ReplayFailure is the error a failed batch call returns for the CLI's
// recorded output (a JSON array ending in a failed result), built the way
// the batch reader builds it (digest's parseCLIOutput): the last result
// event, with the rate-limit event correlated to it; like the batch
// reader, only a result marked is_error is a failure.
func (module) ReplayFailure(recorded []byte) error {
	var events []struct {
		Type    string          `json:"type"`
		Subtype string          `json:"subtype"`
		IsError bool            `json:"is_error"`
		Error   json.RawMessage `json:"error"`
		Result  string          `json:"result"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(recorded), &events); err != nil {
		return err
	}
	for i := len(events) - 1; i >= 0; i-- {
		if e := events[i]; e.Type == "result" {
			if !e.IsError {
				return errors.New("claude: the recorded result is not a failure")
			}
			return ResultFailure(e.Type, e.Subtype, e.IsError, e.Error, e.Result, ResultLimit(recorded),
				fmt.Errorf("claude returned error (subtype=%s)", e.Subtype))
		}
	}
	return errors.New("claude: no result event in the recorded output")
}

// unsupported are the conformance cells Claude Code cannot pass, with why.
var unsupported = map[string]string{
	"session/session-compressed-transcript": "Claude Code never compresses its transcript (no compressed_transcript capability)",
	"session/session-not-watched":           "Claude Code's session row is driven by its hooks alone: there is no transcript watch to give up (no transcript_watch capability)",
	"session/session-unreadable-rollout":    "Claude Code's session row is driven by its hooks alone: there is no transcript watch to give up (no transcript_watch capability)",
	"setup/auth/signed_in":                  "Claude Code keeps its sign-in in the macOS keychain, which the module does not read: the state is always unknown",
	"setup/auth/signed_out":                 "Claude Code keeps its sign-in in the macOS keychain, which the module does not read: the state is always unknown",
	"feed/format-version":                   "the session feed checks no transcript format version; adding one changes the feed (out of D7)",
}
