package chat

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"
)

// EmbeddedReplayRow is one stored row of an embedded chat as the replay
// reads it: chat_messages.role, status and text. Files is the names of an
// owner row's files joined by ", " ("" for none): an owner row of files
// only is replayed by them (#3014 B5).
type EmbeddedReplayRow struct {
	Role, Status, Text string
	Files              string
	Provider           string // who answered an assistant row (WithoutLocalRows); "" when unknown
}

// filesOnlyText is how the replay shows an owner message of files only. A
// name is the owner's file's, not ours: every control character and line or
// paragraph separator in it becomes a space, so a name cannot open a replay
// line in another speaker's name.
func filesOnlyText(names string) string {
	return "[files: " + strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, names) + "]"
}

// embeddedOmittedHint names the chat-history reads in the omitted line,
// only on a chat that mounts them (docs/inventory/chat.md:468).
const embeddedOmittedHint = " — get_chat_history reads them, list_chat_artifacts lists the artifacts"

// BuildEmbeddedReplay is the Go port of the Desktop's
// EmbeddedChatReplay.block, the earlier turns of an embedded chat written
// into a turn's prompt; "" when nothing came before it. It is not BuildReplay
// (the main chat's): system rows, failed and empty replies are skipped, a
// reply stopped early says so, and a trailing owner message whose text is
// currentText (the message a Retry sends again) is left out, while an
// unanswered one the owner moved on from stays. An owner row of files only
// (no text, Files set) is shown as "[files: <names>]"; having no text to
// match, it is left out as the trailing message only when retry says the
// turn is a Retry, so a new send keeps an unanswered one. rows are the conversation's
// in order without the current turn's own rows. readsHistory names the
// history reads in the omitted line. The newest messages are kept first
// under ReplayCapChars, counted and cut in grapheme clusters as Swift
// counts characters. Pinned to the Swift
// block by testdata/embedded_replay_cases.json, read on both sides.
func BuildEmbeddedReplay(rows []EmbeddedReplayRow, currentText string, retry, readsHistory bool) string {
	return buildEmbeddedReplay(rows, currentText, retry, readsHistory, ReplayCapChars, graphemeCounting)
}

// BuildEmbeddedReplayRunes is BuildEmbeddedReplay with ReplayCapChars
// counted and cut in runes, for a chat composed in Go only (the project
// console), which has no Swift twin to match.
func BuildEmbeddedReplayRunes(rows []EmbeddedReplayRow, currentText string, retry, readsHistory bool) string {
	return buildEmbeddedReplay(rows, currentText, retry, readsHistory, ReplayCapChars, runeCounting)
}

// replayCounting is how the replay's cap counts and cuts text.
type replayCounting struct {
	count  func(string) int
	prefix func(string, int) string
}

var (
	graphemeCounting = replayCounting{uniseg.GraphemeClusterCount, PrefixGraphemes}
	runeCounting     = replayCounting{utf8.RuneCountInString, prefixRunes}
)

// prefixRunes is the first n runes of s.
func prefixRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

func buildEmbeddedReplay(rows []EmbeddedReplayRow, currentText string, retry, readsHistory bool, capChars int, c replayCounting) string {
	// sent is what the owner sent as text, matched against a Retry's
	// currentText; a message of files only sent none, and is left out only
	// on a real Retry.
	type entry struct{ role, text, sent string }
	var entries []entry
	for _, r := range rows {
		text := strings.TrimSpace(r.Text)
		if text == "" && r.Role == "user" && r.Files != "" {
			entries = append(entries, entry{"Owner", filesOnlyText(r.Files), ""})
			continue
		}
		if text == "" {
			continue
		}
		switch {
		case r.Role == "user":
			entries = append(entries, entry{"Owner", text, text})
		case r.Role == "assistant" && r.Status == "complete":
			entries = append(entries, entry{"Assistant", text, text})
		case r.Role == "assistant" && r.Status == "partial":
			entries = append(entries, entry{"Assistant (stopped early)", text, text})
		}
	}
	if n := len(entries); n > 0 && entries[n-1].role == "Owner" && retriedEntry(entries[n-1].sent, currentText, retry) {
		entries = entries[:n-1]
	}
	if len(entries) == 0 {
		return ""
	}
	rendered := make([]string, len(entries))
	for i, e := range entries {
		rendered[i] = e.role + ": " + e.text + "\n"
	}
	start, used := len(rendered), 0
	for i := len(rendered) - 1; i >= 0; i-- {
		size := c.count(rendered[i])
		if used+size > capChars {
			if start == len(rendered) {
				// The newest alone is over the cap: cut, not dropped.
				rendered[i] = c.prefix(rendered[i], capChars-1) + "\n"
				start = i
			}
			break
		}
		used += size
		start = i
	}
	var b strings.Builder
	b.WriteString(replayHeader + "\n")
	if start > 0 {
		b.WriteString("[" + strconv.Itoa(start) + " earlier messages omitted")
		if readsHistory {
			b.WriteString(embeddedOmittedHint)
		}
		b.WriteString("]\n")
	}
	for _, line := range rendered[start:] {
		b.WriteString(line)
	}
	b.WriteString(replayFooter + "\n\n")
	return b.String()
}

// retriedEntry reports whether the trailing owner message, whose text is sent,
// is the one this turn sends again: one with text when currentText is that text
// (the Swift block's rule), one of files only on a Retry.
func retriedEntry(sent, currentText string, retry bool) bool {
	if sent == "" {
		return retry
	}
	return sent == strings.TrimSpace(currentText)
}

// PrefixGraphemes is Swift's String.prefix(n): the first n grapheme
// clusters.
func PrefixGraphemes(s string, n int) string {
	g := uniseg.NewGraphemes(s)
	end := 0
	for i := 0; i < n && g.Next(); i++ {
		_, end = g.Positions()
	}
	return s[:end]
}
