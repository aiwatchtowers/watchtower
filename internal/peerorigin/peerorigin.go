// Package peerorigin reads the origin Claude Code writes on a transcript
// record for a message that came from another session (a native delivery,
// docs/superpowers/specs/2026-12-21-native-session-delivery-design.md §8).
// Such a record is never the owner's words.
package peerorigin

import (
	"encoding/json"
	"strings"
)

// kindPeer is the origin kind of a message from another session.
const kindPeer = "peer"

// IsPeer reports whether origin marks a message from another session. A
// human, a task notification, a missing or broken origin is not one.
func IsPeer(origin json.RawMessage) bool {
	var o struct {
		Kind string `json:"kind"`
	}
	return len(origin) > 0 && json.Unmarshal(origin, &o) == nil && o.Kind == kindPeer
}

// Unwrap returns the line inside a Claude record written for a message from
// another session. ok is false without a peer origin, or when the text is
// empty.
func Unwrap(origin json.RawMessage, text string) (line string, ok bool) {
	if !IsPeer(origin) {
		return "", false
	}
	line = strings.TrimSpace(text)
	return line, line != ""
}
