// Package peerorigin reads the origin Claude Code writes on a transcript
// record for a message that came from another session (a native delivery,
// docs/superpowers/specs/2026-12-21-native-session-delivery-design.md §8).
// Such a record is never the owner's words.
package peerorigin

import (
	"encoding/json"
	"strings"
)

// kindPeer is the origin kind of a message from another session (or from the
// session's own background subagent, IsOwnSubagent).
const kindPeer = "peer"

// The harness text Claude writes around the line of an idle session's record.
// The trailer is matched by its opening only, so a later change of its
// wording does not break the cut.
const (
	EnvelopeLead    = "Another Claude session sent a message:"
	EnvelopeCaution = "This came from another Claude session"
)

// IsPeer reports whether origin marks a message from another session. A
// human, a task notification, a missing or broken origin is not one.
func IsPeer(origin json.RawMessage) bool {
	return decode(origin).Kind == kindPeer
}

// IsOwnSubagent reports whether a peer origin is the hand-back of the
// session's own background subagent (it names its task or says handback), not
// a message from another session.
func IsOwnSubagent(origin json.RawMessage) bool {
	o := decode(origin)
	return o.Kind == kindPeer && (o.SenderTaskID != "" || o.Handback)
}

type originFields struct {
	Kind         string `json:"kind"`
	SenderTaskID string `json:"senderTaskId"`
	Handback     bool   `json:"handback"`
}

func decode(origin json.RawMessage) originFields {
	var o originFields
	if len(origin) == 0 || json.Unmarshal(origin, &o) != nil {
		return originFields{}
	}
	return o
}

// Unwrap returns the line inside the text of an idle session's `user` record
// written for a message from another session: the header and the trailer are
// cut, the trailer from its LAST occurrence. ok is false without a peer
// origin, or when the line is empty. Without the header the text is a bare
// line and is only trimmed. A queued attachment holds the line verbatim and
// is not unwrapped.
func Unwrap(origin json.RawMessage, text string) (line string, ok bool) {
	if !IsPeer(origin) {
		return "", false
	}
	if rest, found := strings.CutPrefix(text, EnvelopeLead+"\n"); found {
		if i := strings.LastIndex(rest, "\n\n"+EnvelopeCaution); i >= 0 {
			rest = rest[:i]
		}
		text = rest
	}
	line = strings.TrimSpace(text)
	return line, line != ""
}
