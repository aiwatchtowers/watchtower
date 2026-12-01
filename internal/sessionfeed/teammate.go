package sessionfeed

import (
	"encoding/json"
	"strings"
)

// Claude Code delivers a message from another session (an agent-team
// teammate) as one or more <teammate-message> blocks between a lead line and a
// caution paragraph. Both are harness text, not the teammate's.
const (
	mateEnvelopeLead    = "Another Claude session sent a message:"
	mateEnvelopeCaution = "This came from another Claude session"
)

// unwrapMateEnvelope returns the content with the envelope's lead line and
// caution paragraph dropped, so the teammate messages read as notices. System
// reminders are dropped first (an envelope inside a reminder goes with it).
// Only a real envelope is unwrapped: the first non-empty text starts with the
// lead and a teammate message follows it; the caution is dropped only where it
// follows a close tag, and only its own paragraph — text after it stays. Any
// other content, or a reminder crossing a block boundary, is returned as is.
func unwrapMateEnvelope(c userContent) userContent {
	joined := strings.Join(c.texts, "\n")
	if !strings.Contains(joined, mateEnvelopeLead) {
		return c
	}
	texts := make([]string, len(c.texts))
	for i, t := range c.texts {
		texts[i] = reminderRe.ReplaceAllString(t, "")
	}
	if strings.Join(texts, "\n") != reminderRe.ReplaceAllString(joined, "") {
		return c
	}
	first := -1
	for i, t := range texts {
		if strings.TrimSpace(t) != "" {
			first = i
			break
		}
	}
	if first < 0 {
		return c
	}
	rest, ok := strings.CutPrefix(strings.TrimSpace(texts[first]), mateEnvelopeLead)
	if !ok {
		return c
	}
	texts[first] = strings.TrimSpace(rest)
	if !strings.HasPrefix(strings.TrimSpace(strings.Join(texts[first:], "\n")), mateOpen) {
		return c
	}
	for i := len(texts) - 1; i >= first; i-- {
		if cut, ok := dropCaution(texts[i], i > first && endsWithClose(texts[first:i])); ok {
			texts[i] = cut
			break
		}
	}
	out := c
	out.texts = texts
	return out
}

// endsWithClose reports whether the last non-empty text ends with a close tag.
func endsWithClose(texts []string) bool {
	for i := len(texts) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(texts[i]); t != "" {
			return strings.HasSuffix(t, mateClose)
		}
	}
	return false
}

// dropCaution removes the caution paragraph (up to the next blank line or the
// end) from text when it follows a close tag in text, or starts text and
// afterClose says the previous block ended with one. The text before and after
// the paragraph is kept.
func dropCaution(text string, afterClose bool) (string, bool) {
	for from := 0; ; {
		i := strings.Index(text[from:], mateEnvelopeCaution)
		if i < 0 {
			return text, false
		}
		i += from
		before := strings.TrimSpace(text[:i])
		if (before == "" && afterClose) || strings.HasSuffix(before, mateClose) {
			after := ""
			if j := strings.Index(text[i:], "\n\n"); j >= 0 {
				after = text[i+j:]
			}
			return strings.TrimSpace(before + after), true
		}
		from = i + len(mateEnvelopeCaution)
	}
}

// splitMates splits a trimmed text made of several sibling teammate messages
// (only whitespace between them) into one text per message. A close tag ends
// a message only where the rest is empty or opens the next message, so a lone
// close tag quoted inside a body stays text (one quoted right before a quoted
// open tag splits it). Anything else is the text alone.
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
	Reason        string `json:"reason"`
}

// readMateJSON turns the body of a known team event into a title and readable
// text. ok is false for any other body — prose, other JSON, an unknown type —
// which then shows as written.
func readMateJSON(body, teammateID string) (title, text string, ok bool) {
	if !strings.HasPrefix(body, "{") {
		return "", "", false
	}
	var m mateJSON
	if json.Unmarshal([]byte(body), &m) != nil {
		return "", "", false
	}
	who := m.From
	if who == "" {
		who = teammateID
	}
	if who == "" {
		who = "Teammate"
	}
	switch m.Type {
	case "idle_notification":
		if m.IdleReason == "failed" {
			if m.FailureReason != "" {
				return who + " stopped", m.FailureReason, true
			}
			return who + " stopped", m.Result, true
		}
		if m.Result == "sent" { // the turn ended with a message already delivered
			return who + " is idle", "", true
		}
		return who + " is idle", m.Result, true
	case "teammate_terminated":
		if m.Message == "" {
			return who + " has shut down", "", true
		}
		return m.Message, "", true
	case "shutdown_request":
		return "Shutdown requested by " + who, m.Reason, true
	case "shutdown_approved":
		return who + " is shutting down", m.Reason, true
	case "shutdown_rejected":
		return who + " declined to shut down", m.Reason, true
	}
	return "", "", false
}
