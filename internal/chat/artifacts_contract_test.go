package chat

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestChat05_ContractSaysArtifactsNeverSend teaches the fence syntax, every
// kind's attributes, and the "artifacts never send" rule (CHAT-05). Renamed
// from TestArtifactsContract_TeachesFenceKindsAndRules per preflight A55.
// BEHAVIOR CHAT-05 — see docs/inventory/chat.md
func TestChat05_ContractSaysArtifactsNeverSend(t *testing.T) {
	c := ArtifactsContract(false)
	for _, want := range []string{
		`:::artifact key="`, "\n:::\n",
		"document", "table", "email", "slack", "event", "code", "html —",
		`to="`, `subject="`, `channel="`, `thread_ts="`, `permalink="`, `start="`, `attendees="`, `language="`,
		`\"`, "SAME key", "Never say or imply", "outside any ``` code block", "never send",
	} {
		assert.Contains(t, c, want)
	}
}

func TestArtifactsContract_EmbedsTheSharedExamples(t *testing.T) {
	c := ArtifactsContract(false)
	assert.Contains(t, c, strings.TrimSpace(artifactExamples))
	openers, closers := 0, 0
	for line := range strings.SplitSeq(artifactExamples, "\n") {
		if strings.HasPrefix(line, ":::artifact ") {
			openers++
		}
		if strings.TrimSpace(line) == ":::" {
			closers++
		}
	}
	assert.Equal(t, 4, openers)
	assert.Equal(t, 4, closers, "every example must be closed")
}

func TestArtifactsContract_StaysSmall(t *testing.T) {
	assert.Less(t, len(ArtifactsContract(false)), 4500, "the contract is one block of a 40k-char prompt budget")
}

// TestArtifactsContract_CommentsAreAnsweredWithANewVersion: the owner's
// "Send N comments" message is ordinary chat text; the contract tells the
// model to answer it with a new version of the same key, on which the
// Desktop finds the comments again (their rows are not changed).
func TestArtifactsContract_CommentsAreAnsweredWithANewVersion(t *testing.T) {
	c := ArtifactsContract(false)
	assert.Contains(t, c, "sends comments on an artifact")
	assert.Contains(t, c, "new version of that artifact under the SAME key")
}

// artifactsContractBeforeEditSHA is the sha256 of ArtifactsContract as it was
// before artifact_edit: a chat without that tool gets exactly this text.
const artifactsContractBeforeEditSHA = "b41ffb766e1fec147a273c4815de724359871019a861c8cd8852d1aa4ea7b769"

func TestArtifactsContract_CannotEditIsTodaysText(t *testing.T) {
	sum := sha256.Sum256([]byte(ArtifactsContract(false)))
	assert.Equal(t, artifactsContractBeforeEditSHA, hex.EncodeToString(sum[:]))
	assert.NotContains(t, ArtifactsContract(false), "artifact_edit")
}

func TestArtifactsContract_CanEdit(t *testing.T) {
	c := ArtifactsContract(true)
	for _, want := range []string{
		"artifact_edit", "get_chat_artifact", "base_version", "near-total rewrite", "both its current text and its version", "to change only a part of it", "When artifact_edit says the artifact changed",
		"Never both for one key in one answer", "read it again and repeat",
		"same choice", // the owner-comments rule
	} {
		assert.Contains(t, c, want)
	}
	assert.NotContains(t, c, reviseRule, "the full-rewrite-only rule is replaced")
	assert.Less(t, len(c), 4500)
	// Everything but the two revise rules is shared with the other text.
	assert.Contains(t, c, "Artifacts never send anything")
	assert.Contains(t, c, "no artifact for fewer than about 15 lines")
}

// CHAT-05 holds on the edit text too.
func TestArtifactsContract_CanEditKeepsNeverSend(t *testing.T) {
	c := ArtifactsContract(true)
	assert.Contains(t, c, "Never say or imply")
	assert.Contains(t, c, "never send")
}
