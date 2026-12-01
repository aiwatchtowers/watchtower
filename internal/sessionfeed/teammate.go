package sessionfeed

import (
	"encoding/json"
	"strings"
)

// Claude Code delivers a message from another session (an agent-team
// teammate) as one or more <teammate-message> blocks between a lead line and a
// trailing caution paragraph. Both are harness text, not the teammate's.
const (
	peerEnvelopeLead   = "Another Claude session sent a message:"
	peerEnvelopeFooter = "This came from another Claude session"
)

// unwrapPeerEnvelope drops the lead line and the trailing caution of a
// teammate delivery from one text block, so the block starts (or ends) with
// the teammate message itself. The lead is dropped only when a teammate
// message follows it, the caution only when it follows a close tag; any
// other text is returned unchanged.
func unwrapPeerEnvelope(text string) string {
	trimmed := strings.TrimSpace(text)
	if rest, ok := strings.CutPrefix(trimmed, peerEnvelopeLead); ok {
		if rest = strings.TrimSpace(rest); strings.HasPrefix(rest, mateOpen) {
			text, trimmed = rest, rest
		}
	}
	if i := strings.LastIndex(trimmed, mateClose); i >= 0 {
		tail := strings.TrimSpace(trimmed[i+len(mateClose):])
		if strings.HasPrefix(tail, peerEnvelopeFooter) {
			text = trimmed[:i+len(mateClose)]
		}
	}
	return text
}

// splitMates splits a trimmed text made of several sibling teammate messages
// (only whitespace between them) into one text per message. A close tag ends
// a message only where the rest is empty or opens the next message, so a close
// tag quoted inside a body stays text. Anything else is the text alone.
func splitMates(text string) []string {
	var out []string
	rest := text
	for strings.HasPrefix(rest, mateOpen) {
		end := -1
		for from := 0; ; {
			i := strings.Index(rest[from:], mateClose)
			if i < 0 {
				break
			}
			cut := from + i + len(mateClose)
			after := strings.TrimSpace(rest[cut:])
			if after == "" || strings.HasPrefix(after, mateOpen) {
				end = cut
				break
			}
			from = cut
		}
		if end < 0 {
			return []string{text}
		}
		out = append(out, rest[:end])
		rest = strings.TrimSpace(rest[end:])
	}
	if rest != "" || len(out) == 0 {
		return []string{text}
	}
	return out
}

// mateJSON is the structured body Claude Code writes for team events (an idle
// notification, a shutdown) instead of prose.
type mateJSON struct {
	Type          string `json:"type"`
	From          string `json:"from"`
	IdleReason    string `json:"idleReason"`
	FailureReason string `json:"failureReason"`
	Result        string `json:"result"`
	Message       string `json:"message"`
	Content       string `json:"content"`
	Reason        string `json:"reason"`
}

// readMateJSON turns a structured teammate body into a title and readable
// text. ok is false when the body is not such an object, which leaves it as
// prose.
func readMateJSON(body, teammateID string) (title, text string, ok bool) {
	if !strings.HasPrefix(body, "{") {
		return "", "", false
	}
	var m mateJSON
	if json.Unmarshal([]byte(body), &m) != nil || m.Type == "" {
		return "", "", false
	}
	who := m.From
	if who == "" {
		who = teammateID
	}
	if who == "" {
		who = "Teammate"
	}
	if m.Type == "idle_notification" {
		if m.IdleReason == "failed" {
			return who + " stopped", m.FailureReason, true
		}
		if m.Result == "sent" { // the turn ended with a message already delivered
			return who + " is idle", "", true
		}
		return who + " is idle", m.Result, true
	}
	for _, s := range []string{m.Message, m.Result, m.Content, m.Reason} {
		if s != "" {
			return "", s, true // titled by its first line
		}
	}
	return who + ": " + strings.ReplaceAll(m.Type, "_", " "), "", true
}
