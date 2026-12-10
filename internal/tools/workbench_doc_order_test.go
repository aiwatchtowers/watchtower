package tools

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// typedReview files the document at path as docType.
func typedReview(path, docType string) string {
	return fmt.Sprintf(`{"kind":"review","title":"Review","doc_path":%q,"doc_type":%q,"reason":"r"}`, path, docType)
}

// typedRound is typedReview as the next round of ask prev.
func typedRound(path, docType string, prev int64) string {
	return fmt.Sprintf(`{"kind":"review","title":"Review","doc_path":%q,"doc_type":%q,"previous_ask_id":%d,"changes":"next","reason":"r"}`,
		path, docType, prev)
}

// A design goes straight to the owner (or Watchman): no independent reviewer
// and no author loop, also in a session on a surface that has a reviewer.
func TestAskOwner_DesignHasNoReviewer(t *testing.T) {
	launched := 0
	fx := newLoopFixture(t, func(int64) error { launched++; return nil })
	writeWorkbenchFile(t, fx.d, fx.a, "docs/x-design.md", "# Mockup\n")

	// The same path without a type is a spec, as before.
	out := mustApply(t, fx.reg, fx.a, "ask_owner", fmt.Sprintf(specReviewAsk, "docs/x-design.md"))
	spec := askID(t, out)
	assert.Equal(t, "author_loop", out["spec_review"])
	assert.Equal(t, "spec", storedAsk(t, fx.d, fx.a, spec).DocType)
	assert.Equal(t, 1, launched)
	finishRound(t, fx.d, spec)

	// As a design it takes no review_replies, not even to an open loop.
	rc, err := proposeIn(t, fx.reg, fx.a, "ask_owner", fmt.Sprintf(`{"kind":"review","title":"Review","doc_path":"docs/x-design.md",`+
		`"doc_type":"design","previous_ask_id":%d,"changes":"v2","review_replies":[{"key":"ag:1","reply":"fixed"}],"reason":"r"}`, spec))
	require.NoError(t, err)
	assert.Equal(t, "failed", rc.Status)
	assert.Equal(t, errRepliesNoLoop, rc.Error)
	assert.Equal(t, "open", storedAsk(t, fx.d, fx.a, spec).Status)

	out = mustApply(t, fx.reg, fx.a, "ask_owner", typedRound("docs/x-design.md", "design", spec))
	design := askID(t, out)
	assert.NotContains(t, out, "spec_review")
	assert.Equal(t, "design", storedAsk(t, fx.d, fx.a, design).DocType)
	var rows int
	require.NoError(t, fx.d.QueryRow(`SELECT count(*) FROM spec_reviews WHERE ask_id = ?`, design).Scan(&rows))
	assert.Zero(t, rows)
	assert.Equal(t, 1, launched)
}
