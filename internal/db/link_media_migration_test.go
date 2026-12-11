package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestMigration00222_DropsLinkMedia seeds the pre-00222 shape — link rows in
// every status, external "url:" image rows, and the images that are files of
// a synced source — applies 00222 and checks that only the link and "url:"
// rows are gone and that the documents of the deleted 'ok' rows are marked
// in kb_dirty (re-rendered without their link sections).
func TestMigration00222_DropsLinkMedia(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, 221)
	for _, q := range []string{
		`INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1.0', '1:U1', 'hello')`,
		`INSERT INTO jira_accounts (id, cloud_id) VALUES (1, 'c1')`,
		`INSERT INTO ext_sources (id, provider, jira_account_id, container_key) VALUES (5, 'confluence', 1, 'ENG')`,
		`INSERT INTO ext_documents (source_id, ext_id, kind) VALUES (5, 'p1', 'page')`,
	} {
		tcExec(t, raw, q)
	}
	const slackCols = `slack_channel_id, slack_ts, kind, parent_kind, parent_key, scope, content_at`
	const slackVals = `'1:C1', '1.0', ?, 'slack', 'slack:1:C1:1.0', 'slack:1', '2099-01-01T00:00:00Z'`
	const extCols = `ext_source_id, ext_id, kind, parent_kind, parent_key, scope, content_at`
	const extVals = `5, 'p1', ?, 'confluence', 'ext:5:p1', 'ext:5', '2099-01-01T00:00:00Z'`
	for _, r := range []struct{ cols, vals, kind, locator, status, kbSource, kbRef string }{
		// gone: link rows in every status, external url: images
		{slackCols, slackVals, "link", "url:example.com/pending", "pending", "slack", "slack:thread:1:C1:1.0"},
		{slackCols, slackVals, "link", "url:example.com/ok", "ok", "slack", "slack:thread:1:C1:1.0"},
		{slackCols, slackVals, "link", "url:example.com/failed", "failed", "slack", "slack:thread:1:C1:1.0"},
		{extCols, extVals, "image", "url:example.com/pic.png", "ok", "confluence", "ext:5:p1"},
		{extCols, extVals, "link", "url:example.com/doc", "unreachable", "", ""},
		// each arm of the predicate alone: a link with no "url:" prefix, a
		// mixed-case "URL:" image (LIKE is ASCII case-insensitive)
		{slackCols, slackVals, "link", "https://example.com/x", "pending", "", ""},
		{extCols, extVals, "image", "URL:example.com/Pic.png", "pending", "", ""},
		// kept: files of a synced source
		{slackCols, slackVals, "image", "F1", "ok", "slack", "slack:day:1:C1:2099-01-01"},
		{extCols, extVals, "image", "att:diagram.png", "ok", "confluence", "ext:5:p2"},
	} {
		tcExec(t, raw, `INSERT INTO media_items (`+r.cols+`, locator, status, kb_source, kb_ref)
			VALUES (`+r.vals+`, ?, ?, ?, ?)`, r.kind, r.locator, r.status, r.kbSource, r.kbRef)
	}
	tcExec(t, raw, `DELETE FROM kb_dirty`)

	applyNextMigration(t, raw)

	assert.Equal(t, []string{"image F1", "image att:diagram.png"},
		mfDump(t, raw, `SELECT kind, locator FROM media_items ORDER BY id`))
	// the documents of the deleted ok rows only; the pending/failed rows
	// were never rendered and the kept rows' documents are untouched
	assert.Equal(t, []string{"confluence ext:5:p1", "slack slack:thread:1:C1:1.0"},
		mfDump(t, raw, `SELECT source, key FROM kb_dirty ORDER BY source, key`))
	assertNoFKViolations(t, raw)
}
