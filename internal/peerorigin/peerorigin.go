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
	return o.Kind == kindPeer && (present(o.SenderTaskID) || o.handback())
}

// IsCrossSession reports whether a peer origin is Claude's own SendMessage
// from another session: it carries a message id, as every such record does.
func IsCrossSession(origin json.RawMessage) bool {
	o := decode(origin)
	return o.Kind == kindPeer && present(o.MsgID)
}

// originFields reads the kind on its own; every other field is kept raw, so
// one of an unexpected type never hides the kind.
type originFields struct {
	Kind         string          `json:"-"`
	SenderTaskID json.RawMessage `json:"senderTaskId"`
	Handback     json.RawMessage `json:"handback"`
	MsgID        json.RawMessage `json:"msg_id"`
}

func (o originFields) handback() bool { return string(o.Handback) == "true" }

// present is a field that is there, not null and not an empty string.
func present(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != `""`
}

func decode(origin json.RawMessage) originFields {
	var o originFields
	var k struct {
		Kind json.RawMessage `json:"kind"`
	}
	if len(origin) == 0 || json.Unmarshal(origin, &k) != nil {
		return o
	}
	_ = json.Unmarshal(origin, &o) // fields are raw: this does not fail on a type
	_ = json.Unmarshal(k.Kind, &o.Kind)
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
