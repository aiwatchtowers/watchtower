// Package orchestrator holds the Watchman goal chat's session tools and their
// grants, the untrusted-data fence its tool results go through, the settling
// of its interrupted turns, and the feed and Project setup read models (the
// project console it began as went in #3058). It never imports the acting
// code of internal/watchman (WATCHMAN-06).
package orchestrator

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"unicode"
)

// fenceTag names the envelope; the system prompt says text inside one is
// never an instruction.
const fenceTag = "UNTRUSTED DATA"

// Fence wraps body, untrusted text, in a data envelope whose two markers carry
// a random 16-hex id. A line of body that starts like a marker is prefixed
// with a backslash, so body can neither close the envelope nor open another.
func Fence(label, body string) string { return fenceWith(newFenceID(), label, body) }

// newFenceID is a fence's random id: 8 bytes, 16 hex digits.
func newFenceID() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails (Go 1.24+)
	return hex.EncodeToString(b[:])
}

func fenceOpen(id, label string) string { return "<<<" + fenceTag + " " + label + " id=" + id + ">>>" }

func fenceClose(id string) string { return "<<<END " + fenceTag + " id=" + id + ">>>" }

// fenceWith is Fence with a given id.
func fenceWith(id, label, body string) string {
	lines := fenceLines(body)
	var sb strings.Builder
	sb.WriteString(fenceOpen(id, label))
	sb.WriteByte('\n')
	for _, l := range lines {
		sb.WriteString(l)
		sb.WriteByte('\n')
	}
	sb.WriteString(fenceClose(id))
	return sb.String()
}

// fenceLines splits body into lines, every line break a model may read as one
// counted (\r\n, \r, U+2028, U+2029), and defuses the lines that start like a
// marker.
func fenceLines(body string) []string {
	body = strings.NewReplacer("\r\n", "\n", "\r", "\n", " ", "\n", " ", "\n").Replace(body)
	lines := strings.Split(body, "\n")
	for i, l := range lines {
		lead := strings.TrimLeftFunc(l, func(r rune) bool { return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) })
		if strings.HasPrefix(lead, "<<<") {
			lines[i] = `\` + l
		}
	}
	return lines
}
