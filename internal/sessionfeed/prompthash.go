package sessionfeed

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// PromptHash is the SHA-256 of a session's first prompt as its transcript shows
// it: the text of the owner entry a record with that text becomes (a harness
// block and a paste's envelope taken off), white space counted as one space, so
// a prompt that was trimmed or wrapped on its way has the same one. "" when the
// record would be no owner entry.
func PromptHash(text string) string {
	e, ok := ClassifyUserText("", text)
	if !ok || e.Kind != KindOwner {
		return ""
	}
	return e.promptHash()
}

// HasPromptHash reports whether e is an owner entry with the text whose
// PromptHash is hash. Never for "".
func (e Entry) HasPromptHash(hash string) bool {
	return hash != "" && e.Kind == KindOwner && e.promptHash() == hash
}

func (e Entry) promptHash() string {
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(e.Text), " ")))
	return hex.EncodeToString(sum[:])
}
