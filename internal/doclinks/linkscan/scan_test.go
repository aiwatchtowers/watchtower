package linkscan

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/doclinks"
	"watchtower/internal/kb"
)

const pageURL = "https://acme.atlassian.net/wiki/spaces/ENG/pages/"

// A clock well past every fixture's synced_at (2026-09-20T10:00:0xZ).
var afterFixtures = time.Date(2026, 9, 20, 11, 0, 0, 0, time.UTC)

func exec(t *testing.T, d *db.DB, q string, args ...any) {
	t.Helper()
	_, err := d.Exec(q, args...)
	require.NoError(t, err, q)
}

// seedSite connects one Jira site (acme → c1) and selects one enabled
// Confluence space on it, holding page 1001.
func seedSite(t *testing.T, d *db.DB) {
	t.Helper()
	exec(t, d, `INSERT INTO jira_accounts (id, cloud_id, site_url) VALUES (1, 'c1', 'https://acme.atlassian.net/')`)
	_, err := d.CreateExtSource("confluence", 1, "ENG", "100", "Engineering")
	require.NoError(t, err)
	exec(t, d, `INSERT INTO ext_documents (source_id, ext_id, kind, title, url) VALUES (1, '1001', 'page', 'Payments design', ?)`,
		pageURL+"1001")
}

// seedMentions writes one mention of page 1001 per scanned kind (plus rows
// that must not link: a foreign host, a tiny link, a deleted message).
func seedMentions(t *testing.T, d *db.DB) {
	t.Helper()
	// Slack: a thread reply (Slack's <url|label> markup) and a top-level message.
	exec(t, d, `INSERT INTO messages (channel_id, ts, user_id, text, thread_ts) VALUES
		('1:C1', '1758000000.000100', '1:U1', 'kickoff', '1758000000.000100'),
		('1:C1', '1758000100.000200', '1:U2', 'spec: <`+pageURL+`1001/Payments+design|Payments design>', '1758000000.000100'),
		('1:C2', '1758003600.000300', '1:U1', 'also `+pageURL+`1001', NULL),
		('1:C2', '1758003700.000400', '1:U1', 'foreign https://other.atlassian.net/wiki/spaces/X/pages/5', NULL),
		('1:C2', '1758003800.000500', '1:U1', 'tiny https://acme.atlassian.net/wiki/x/AbCd', NULL),
		('1:C2', '1758003900.000600', '1:U1', 'deleted `+pageURL+`1001', NULL)`)
	exec(t, d, `UPDATE messages SET is_deleted = 1 WHERE ts = '1758003900.000600'`)
	exec(t, d, `INSERT INTO google_accounts (id, email) VALUES (1, 'me@example.com')`)
	exec(t, d, `INSERT INTO gmail_messages (account_id, id, thread_id, subject, body_text, synced_at, updated_at) VALUES
		(1, 'm1', 't1', 'Design review', 'Please read `+pageURL+`1001/Payments', '2026-09-20T10:00:01Z', '2026-09-20T10:00:01Z'),
		(1, 'm2', '', 'Threadless', 'and `+pageURL+`1001', '2026-09-20T10:00:01Z', '2026-09-20T10:00:01Z')`)
	exec(t, d, `INSERT INTO email_accounts (id, provider, email_address) VALUES (1, 'imap', 'me@example.com')`)
	exec(t, d, `INSERT INTO imap_messages (account_id, uid, uidvalidity, subject, body_text, synced_at, updated_at) VALUES
		(1, 42, 7, 'Fwd', 'link `+pageURL+`1001', '2026-09-20T10:00:02Z', '2026-09-20T10:00:02Z')`)
	exec(t, d, `INSERT INTO jira_issues (account_id, key, project_key, summary, description_text, status, status_category, created_at, updated_at, synced_at) VALUES
		(1, 'PROJ-1', 'PROJ', 'Build it', 'Design: `+pageURL+`1001', 'Open', 'new', '2026-09-01', '2026-09-01', '2026-09-20T10:00:03Z'),
		(1, 'PROJ-2', 'PROJ', 'Other', 'nothing here', 'Open', 'new', '2026-09-01', '2026-09-01', '2026-09-20T10:00:03Z')`)
	exec(t, d, `INSERT INTO jira_comments (account_id, issue_key, id, body_text, synced_at) VALUES
		(1, 'PROJ-2', 'c9', 'see `+pageURL+`1001', '2026-09-20T10:00:04Z')`)
}

// wantRefs is every document seedMentions makes mention page c1:1001.
var wantRefs = []string{
	"gmail:1:m:m2",
	"gmail:1:t1",
	"imap:1:7:42",
	"jira:1:PROJ-1",
	"jira:1:PROJ-2",
	"slack:day:1:C2:2025-09-16",
	"slack:thread:1:C1:1758000000.000100",
}

func inboundRefs(t *testing.T, d *db.DB) []string {
	t.Helper()
	links, err := d.DocLinksTo(doclinks.ToConfluencePage, "c1:1001", 100)
	require.NoError(t, err)
	var out []string
	for _, l := range links {
		out = append(out, l.FromRef)
	}
	sort.Strings(out)
	return out
}

func linkCount(t *testing.T, d *db.DB) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM doc_links`).Scan(&n))
	return n
}

func cursors(t *testing.T, d *db.DB) map[string]string {
	t.Helper()
	rows, err := d.Query(`SELECT from_kind, cursor FROM ext_link_state`)
	require.NoError(t, err)
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, c string
		require.NoError(t, rows.Scan(&k, &c))
		out[k] = c
	}
	require.NoError(t, rows.Err())
	return out
}

func TestScanSources_LinksEveryKindToItsKnowledgeRef(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	seedSite(t, d)
	seedMentions(t, d)

	st, err := scan(ctx, d, scanOptions{batch: 1000, now: afterFixtures})
	require.NoError(t, err)
	assert.Equal(t, len(wantRefs), st.Linked)
	assert.False(t, st.Incomplete)
	assert.Equal(t, wantRefs, inboundRefs(t, d))
	assert.Equal(t, len(wantRefs), linkCount(t, d), "foreign host, tiny link and deleted message make no link")

	// Every from_ref is the id of the knowledge document search returns.
	_, err = kb.Run(ctx, d, kb.Options{Sources: []string{"slack", "gmail", "imap", "jira"}, Now: afterFixtures})
	require.NoError(t, err)
	for _, ref := range wantRefs {
		var n int
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM kb_documents WHERE id = ?`, ref).Scan(&n))
		assert.Equal(t, 1, n, "from_ref %s must be a kb_documents id", ref)
	}
}

// A new inbound link stamps the linked page, so the knowledge index
// re-renders its "Discussed in" meta; re-seeing the same link does not.
func TestScanSources_StampsTheLinkedPage(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	seedSite(t, d)
	seedMentions(t, d)
	_, err := scan(ctx, d, scanOptions{batch: 1000, now: afterFixtures})
	require.NoError(t, err)
	var stamp string
	require.NoError(t, d.QueryRow(`SELECT children_changed_at FROM ext_documents WHERE ext_id = '1001'`).Scan(&stamp))
	assert.NotEmpty(t, stamp)

	// A rescan from empty cursors re-sees only known links: no stamp.
	exec(t, d, `UPDATE ext_documents SET children_changed_at = ''`)
	exec(t, d, `DELETE FROM ext_link_state`)
	st, err := scan(ctx, d, scanOptions{batch: 1000, now: afterFixtures})
	require.NoError(t, err)
	assert.Zero(t, st.Linked)
	require.NoError(t, d.QueryRow(`SELECT children_changed_at FROM ext_documents WHERE ext_id = '1001'`).Scan(&stamp))
	assert.Empty(t, stamp)
}

// Tiny budget: every call runs exactly one batch, the cursor resumes where
// the previous call stopped, and the scan converges on the same links.
func TestScanSources_ResumesAcrossCallsWithATinyBudget(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	seedSite(t, d)
	seedMentions(t, d)

	opt := scanOptions{batch: 2, budget: time.Nanosecond, now: afterFixtures}
	first, err := scan(ctx, d, opt)
	require.NoError(t, err)
	assert.True(t, first.Incomplete)
	assert.Equal(t, 2, first.Scanned, "one batch per call")
	assert.Less(t, linkCount(t, d), len(wantRefs))

	calls := 1
	for ; calls < 50; calls++ {
		st, err := scan(ctx, d, opt)
		require.NoError(t, err)
		if !st.Incomplete {
			break
		}
	}
	require.Less(t, calls, 50, "the scan must converge")
	assert.Equal(t, wantRefs, inboundRefs(t, d))
}

// An idle install re-scans nothing: the second run reads zero rows and
// leaves every cursor where it was.
func TestScanSources_IdleInstallScansNothing(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	seedSite(t, d)
	seedMentions(t, d)
	_, err := scan(ctx, d, scanOptions{batch: 1000, now: afterFixtures})
	require.NoError(t, err)
	before := cursors(t, d)
	require.Len(t, before, 5, "slack, gmail, imap, jira_issue, jira_comment")

	st, err := scan(ctx, d, scanOptions{batch: 1000, budget: time.Second, now: afterFixtures.Add(time.Hour)})
	require.NoError(t, err)
	assert.Zero(t, st.Scanned)
	assert.Equal(t, before, cursors(t, d))
}

// More rows share one synced_at second than a batch holds: the compound
// (synced_at, rowid) cursor walks through them all and then goes idle —
// a ">= synced_at" cursor would re-list the second forever.
func TestScanSources_SharedSecondLargerThanABatch(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	seedSite(t, d)
	exec(t, d, `INSERT INTO google_accounts (id, email) VALUES (1, 'me@example.com')`)
	for i := range 7 {
		exec(t, d, `INSERT INTO gmail_messages (account_id, id, thread_id, body_text, synced_at) VALUES (1, ?, ?, ?, '2026-09-20T10:00:00Z')`,
			fmt.Sprintf("m%d", i), fmt.Sprintf("t%d", i), pageURL+"1001")
	}
	st, err := scan(ctx, d, scanOptions{batch: 2, budget: time.Second, now: afterFixtures})
	require.NoError(t, err)
	assert.Equal(t, 7, st.Scanned)
	assert.Equal(t, 7, st.Linked)

	again, err := scan(ctx, d, scanOptions{batch: 2, budget: time.Second, now: afterFixtures})
	require.NoError(t, err)
	assert.Zero(t, again.Scanned)
}

// A row stamped in the current (still open) second waits for the next
// cycle: another write could still land in that second behind the cursor.
func TestScanSources_OnlyClosedSeconds(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	seedSite(t, d)
	exec(t, d, `INSERT INTO google_accounts (id, email) VALUES (1, 'me@example.com')`)
	now := time.Date(2026, 9, 20, 10, 0, 0, 500_000_000, time.UTC)
	exec(t, d, `INSERT INTO gmail_messages (account_id, id, thread_id, body_text, synced_at) VALUES (1, 'm1', 't1', ?, '2026-09-20T10:00:00Z')`,
		pageURL+"1001")

	st, err := scan(ctx, d, scanOptions{batch: 10, now: now})
	require.NoError(t, err)
	assert.Zero(t, st.Scanned, "10:00:00 is not over at 10:00:00.5")

	st, err = scan(ctx, d, scanOptions{batch: 10, now: now.Add(time.Second)})
	require.NoError(t, err)
	assert.Equal(t, 1, st.Linked)
}

// Messages added after the first scan are picked up by the next; a Slack
// cursor past the end of the table (messages wiped or restored) restarts.
func TestScanSources_SlackCursor(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	seedSite(t, d)
	exec(t, d, `INSERT INTO messages (channel_id, ts, text) VALUES ('1:C1', '1758000000.000100', ?)`, pageURL+"1001")
	_, err := scan(ctx, d, scanOptions{batch: 10, now: afterFixtures})
	require.NoError(t, err)
	exec(t, d, `INSERT INTO messages (channel_id, ts, text) VALUES ('1:C1', '1758090000.000100', ?)`, pageURL+"1002")
	st, err := scan(ctx, d, scanOptions{batch: 10, now: afterFixtures})
	require.NoError(t, err)
	assert.Equal(t, 1, st.Scanned, "only the new message")
	assert.Equal(t, 1, st.Linked)

	exec(t, d, `UPDATE ext_link_state SET cursor = '999999' WHERE from_kind = 'slack'`)
	st, err = scan(ctx, d, scanOptions{batch: 10, now: afterFixtures})
	require.NoError(t, err)
	assert.Equal(t, 2, st.Scanned, "a cursor past MAX(rowid) restarts from the top")
}

// The skip rule: without an enabled Confluence source, or without a
// connected site, the scan reads nothing and writes no cursor — so an
// install that never selects a space never walks its Slack history, and one
// that does later backfills from the start.
func TestScanSources_SkippedWithoutSourceOrSite(t *testing.T) {
	ctx := context.Background()
	cases := map[string]func(t *testing.T, d *db.DB){
		"no source": func(t *testing.T, d *db.DB) {
			exec(t, d, `INSERT INTO jira_accounts (id, cloud_id, site_url) VALUES (1, 'c1', 'https://acme.atlassian.net/')`)
		},
		"source disabled": func(t *testing.T, d *db.DB) {
			seedSite(t, d)
			exec(t, d, `UPDATE ext_sources SET enabled = 0`)
		},
		"site removed": func(t *testing.T, d *db.DB) {
			seedSite(t, d)
			exec(t, d, `UPDATE jira_accounts SET status = 'removed'`)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			d := db.OpenTestDB(t)
			setup(t, d)
			exec(t, d, `INSERT INTO messages (channel_id, ts, text) VALUES ('1:C1', '1758000000.000100', ?)`, pageURL+"1001")
			st, err := scan(ctx, d, scanOptions{batch: 10, now: afterFixtures})
			require.NoError(t, err)
			assert.Zero(t, st.Scanned)
			assert.Empty(t, cursors(t, d))
			assert.Zero(t, linkCount(t, d))
		})
	}
}

func TestScanSources_PublicWrapper(t *testing.T) {
	d := db.OpenTestDB(t)
	seedSite(t, d)
	seedMentions(t, d)
	n, err := ScanSources(context.Background(), d, time.Minute)
	require.NoError(t, err)
	assert.Equal(t, len(wantRefs), n)
}

// explainDetails returns the EXPLAIN QUERY PLAN detail lines of query.
func explainDetails(t *testing.T, d *db.DB, query string, args ...any) string {
	t.Helper()
	rows, err := d.Query("EXPLAIN QUERY PLAN "+query, args...)
	require.NoError(t, err)
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &notused, &detail))
		lines = append(lines, detail)
	}
	require.NoError(t, rows.Err())
	return fmt.Sprint(lines)
}

// Every per-kind scan query seeks an index and needs no sort: a batch costs
// its 1000 rows, never a walk over the table (~750k Slack messages).
func TestScanSources_QueryPlansSeekIndexes(t *testing.T) {
	d := db.OpenTestDB(t)
	slack := explainDetails(t, d, slackScanQuery, 0, 1000)
	assert.Contains(t, slack, "SEARCH messages USING INTEGER PRIMARY KEY (rowid>?)")
	assert.NotContains(t, slack, "TEMP B-TREE")

	synced := map[string]struct{ query, index string }{
		"gmail":        {gmailScanQuery, "idx_gmail_messages_synced"},
		"imap":         {imapScanQuery, "idx_imap_messages_synced"},
		"jira_issue":   {jiraIssueScanQuery, "idx_jira_issues_synced"},
		"jira_comment": {jiraCommentScanQuery, "idx_jira_comments_synced"},
	}
	for name, c := range synced {
		plan := explainDetails(t, d, c.query, "", "2026-09-20T10:00:00Z", "", 0, 1000)
		assert.Contains(t, plan, "USING INDEX "+c.index+" (synced_at>? AND synced_at<?)", name)
		assert.NotContains(t, plan, "TEMP B-TREE", name)
	}
	media := explainDetails(t, d, mediaScanQuery, "", "2026-09-20T10:00:00Z", "", 0, 1000)
	assert.Contains(t, media, "USING INDEX idx_media_items_described (described_at>? AND described_at<?)", "media")
	assert.NotContains(t, media, "TEMP B-TREE", "media")
}

func TestScanSources_CancelledContextStops(t *testing.T) {
	d := db.OpenTestDB(t)
	seedSite(t, d)
	seedMentions(t, d)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := scan(ctx, d, scanOptions{batch: 1000, now: afterFixtures})
	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, linkCount(t, d))
}

// seedDescribedMedia records one item of kind on the Slack thread reply
// 1758000100.000200 and stores an ok result with its knowledge key.
func seedDescribedMedia(t *testing.T, d *db.DB, kind, locator, title, body, imageText string, keys ...string) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, d.SetMediaStartAt(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)))
	exec(t, d, `INSERT OR IGNORE INTO messages (channel_id, ts, user_id, text, thread_ts) VALUES
		('1:C1', '1758000000.000100', '1:U1', 'kickoff', '1758000000.000100'),
		('1:C1', '1758000100.000200', '1:U2', 'see the screenshot', '1758000000.000100')`)
	p := db.MediaParent{Kind: "slack", SlackChannelID: "1:C1", SlackTS: "1758000100.000200",
		ContentAt: time.Date(2025, 9, 16, 0, 0, 0, 0, time.UTC)}
	_, err := db.RecordMedia(ctx, d, p, []db.MediaFound{{Kind: kind, Locator: locator}})
	require.NoError(t, err)
	var it db.MediaItem
	require.NoError(t, d.QueryRow(`SELECT id, parent_kind, slack_channel_id, slack_ts FROM media_items WHERE locator = ?`, locator).
		Scan(&it.ID, &it.ParentKind, &it.SlackChannelID, &it.SlackTS))
	src, ref, err := kb.MediaParentRef(ctx, d, it)
	require.NoError(t, err)
	require.NoError(t, d.FinishMedia(ctx, it.ID, db.MediaResult{Status: "ok", Title: title, Body: body, ImageText: imageText, Keys: keys,
		KBSource: src, KBRef: ref}))
}

// A Confluence page URL read off an image links the Slack thread the image
// renders into to the page.
func TestScanSources_MediaLinksConfluenceURLOnImage(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	seedSite(t, d)
	seedDescribedMedia(t, d, "image", "F1", "Browser tab", "A browser showing a wiki page.", "Payments design\n"+pageURL+"1001/Payments")

	st, err := scan(ctx, d, scanOptions{batch: 1000, now: time.Now().Add(2 * time.Second)})
	require.NoError(t, err)
	assert.Equal(t, 1, st.Linked)
	links, err := d.DocLinksTo(doclinks.ToConfluencePage, "c1:1001", 10)
	require.NoError(t, err)
	require.Len(t, links, 1)
	assert.Equal(t, "slack", links[0].FromKind)
	assert.Equal(t, "slack:thread:1:C1:1758000000.000100", links[0].FromRef)
	assert.NotEmpty(t, cursors(t, d)["media"])
}

// Ruling 12: the model's own words (title, description) never link; only
// the text read off the image and its kept keys do.
func TestScanSources_MediaIgnoresModelWrittenText(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	seedSite(t, d)
	seedDescribedMedia(t, d, "image", "F1", "Wiki "+pageURL+"1001",
		"A browser showing "+pageURL+"1001/Payments", "no address visible")

	st, err := scan(ctx, d, scanOptions{batch: 1000, now: time.Now().Add(2 * time.Second)})
	require.NoError(t, err)
	assert.Zero(t, st.Linked)
	assert.Zero(t, linkCount(t, d))
	assert.NotEmpty(t, cursors(t, d)["media"], "the cursor moved past the row")
}

// A page URL among the image's kept keys links like one in its text.
func TestScanSources_MediaLinksConfluenceURLInKeys(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	seedSite(t, d)
	seedDescribedMedia(t, d, "image", "F1", "Browser tab", "A wiki page.", "", pageURL+"1001/Payments?a=1&b=2")

	st, err := scan(ctx, d, scanOptions{batch: 1000, now: time.Now().Add(2 * time.Second)})
	require.NoError(t, err)
	assert.Equal(t, 1, st.Linked)
	links, err := d.DocLinksTo(doclinks.ToConfluencePage, "c1:1001", 10)
	require.NoError(t, err)
	require.Len(t, links, 1)
}

// A link row an older binary left described (RecordMedia and FinishMedia
// refuse links now, so it is inserted by direct SQL) never creates a link,
// and the scan still moves past it.
func TestScanSources_MediaIgnoresLinkSummaries(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	seedSite(t, d)
	exec(t, d, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1758000100.000200', '1:U2', 'see the page')`)
	p := db.MediaParent{Kind: "slack", SlackChannelID: "1:C1", SlackTS: "1758000100.000200"}
	_, err := d.Exec(`INSERT INTO media_items (slack_channel_id, slack_ts, parent_kind, parent_key, scope, content_at,
			kind, locator, status, title, body, image_text, keys_json, kb_source, kb_ref, described_at)
		VALUES (?, ?, 'slack', ?, ?, '2025-09-16T00:00:00Z', 'link', 'url:https://example.com/a', 'ok', ?, ?, ?, ?, 'slack', ?, ?)`,
		p.SlackChannelID, p.SlackTS, p.Key(), p.Scope(), "ABC-1 "+pageURL+"1001",
		"The page says ABC-1 is tracked at "+pageURL+"1001", "ABC-1 "+pageURL+"1001", `["ABC-1"]`,
		"slack:1:C1:1758000100.000200", time.Now().UTC().Format("2006-01-02T15:04:05Z"))
	require.NoError(t, err)

	st, err := scan(ctx, d, scanOptions{batch: 1000, now: time.Now().Add(2 * time.Second)})
	require.NoError(t, err)
	assert.Zero(t, st.Linked)
	assert.Zero(t, linkCount(t, d))
	assert.NotEmpty(t, cursors(t, d)["media"], "the cursor moved past the link row")
}

// slackMsg is one Slack message of the incremental-scan fixtures. Each one
// opens its own thread, so it renders into its own knowledge ref and a
// missed or extra link shows up in the doc_links set.
type slackMsg struct{ channel, ts, text string }

// slackTS returns a Slack ts i seconds after base.
func slackTS(base int64, i int) string {
	return fmt.Sprintf("%d.000100", base+int64(i))
}

func insertSlack(t *testing.T, d *db.DB, msgs ...slackMsg) {
	t.Helper()
	for _, m := range msgs {
		require.NoError(t, d.UpsertMessage(db.Message{ChannelID: m.channel, TS: m.ts, UserID: "1:U1", Text: m.text,
			ThreadTS: sql.NullString{String: m.ts, Valid: true}}))
	}
}

func tombstoneSlack(t *testing.T, d *db.DB, msgs ...slackMsg) {
	t.Helper()
	keys := make([]db.SlackMessageKey, 0, len(msgs))
	for _, m := range msgs {
		keys = append(keys, db.SlackMessageKey{ChannelID: m.channel, TS: m.ts})
	}
	n, err := d.TombstoneSlackMessages(keys)
	require.NoError(t, err)
	require.Equal(t, len(msgs), n)
}

// linkSet is every doc_links row as "from_kind|from_ref|to_kind|to_ref", sorted.
func linkSet(t *testing.T, d *db.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT from_kind || '|' || from_ref || '|' || to_kind || '|' || to_ref FROM doc_links ORDER BY 1`)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

// slackLink is the linkSet entry of m linking page (a page id on site c1).
func slackLink(m slackMsg, page string) string {
	return "slack|" + kb.SlackDocRef(m.channel, m.ts, 0) + "|" + doclinks.ToConfluencePage + "|c1:" + page
}

// tinyBudget runs one batch of three rows per call, like a daemon pass whose
// budget is spent by its first batch.
var tinyBudget = scanOptions{batch: 3, budget: time.Nanosecond}

// scanOnce runs one budget-limited call.
func scanOnce(t *testing.T, d *db.DB) scanStats {
	t.Helper()
	opt := tinyBudget
	opt.now = time.Now()
	st, err := scan(context.Background(), d, opt)
	require.NoError(t, err)
	return st
}

// scanToEnd repeats budget-limited calls until the scan has caught up.
func scanToEnd(t *testing.T, d *db.DB) {
	t.Helper()
	for range 100 {
		if !scanOnce(t, d).Incomplete {
			return
		}
	}
	t.Fatal("the scan must converge")
}

// backfillLinks is the link set one unlimited scan from empty cursors makes
// over the database's current rows. It clears doc_links and the cursors
// first, so it is the reference a scan with no history would produce.
func backfillLinks(t *testing.T, d *db.DB) []string {
	t.Helper()
	exec(t, d, `DELETE FROM doc_links`)
	exec(t, d, `DELETE FROM ext_link_state`)
	st, err := scan(context.Background(), d, scanOptions{batch: 1000, now: time.Now()})
	require.NoError(t, err)
	require.False(t, st.Incomplete)
	return linkSet(t, d)
}

// Rows written between budget-limited calls (three per call) end in the same
// doc_links set as one unlimited scan from empty cursors over the final rows.
// A message tombstoned before the cursor reaches it links nothing either way;
// one tombstoned and restored before the cursor reaches it is a live row
// again and links either way.
func TestScanSources_IncrementalEqualsBackfill(t *testing.T) {
	d := db.OpenTestDB(t)
	seedSite(t, d)
	base := time.Now().Add(-2 * time.Hour).Unix()
	msg := func(i int, text string) slackMsg { return slackMsg{"1:C1", slackTS(base, i), text} }

	linked1 := msg(1, "spec "+pageURL+"1001")
	linked2 := msg(2, "<"+pageURL+"1002/Plan|Plan>")
	foreign := msg(3, "https://other.atlassian.net/wiki/spaces/X/pages/5")
	plain := msg(4, "no link here")
	insertSlack(t, d, linked1, linked2, foreign, plain)
	scanOnce(t, d)

	tombstoned := msg(5, "gone "+pageURL+"1003")
	healed := msg(6, "back "+pageURL+"1004")
	linked3 := msg(7, "again "+pageURL+"1001")
	insertSlack(t, d, tombstoned, healed, linked3)
	tombstoneSlack(t, d, tombstoned, healed)
	insertSlack(t, d, healed) // a later fetch returns it: live again, same rowid
	scanOnce(t, d)

	var batch3 []slackMsg
	for i := 8; i < 15; i++ {
		batch3 = append(batch3, msg(i, fmt.Sprintf("n%d %s%d", i, pageURL, 2000+i)))
	}
	insertSlack(t, d, batch3...)
	scanOnce(t, d)
	scanToEnd(t, d)

	incremental := linkSet(t, d)
	want := []string{slackLink(linked1, "1001"), slackLink(linked2, "1002"), slackLink(healed, "1004"),
		slackLink(linked3, "1001")}
	for i, m := range batch3 {
		want = append(want, slackLink(m, strconv.Itoa(2008+i)))
	}
	sort.Strings(want)
	assert.Equal(t, want, incremental, "foreign host, plain text and the tombstone link nothing")
	assert.Equal(t, backfillLinks(t, d), incremental)
}

// An edit that adds a link to a message the cursor has already passed is not
// linked: an upsert keeps the row's rowid (SEARCHIDX-01), so the rowid cursor
// never returns to it. The same holds for a message tombstoned before the
// cursor reached it and restored after. Only a scan from empty cursors (a
// restored older file) picks either up.
func TestScanSources_EditAfterCursorIsNotRelinked(t *testing.T) {
	d := db.OpenTestDB(t)
	seedSite(t, d)
	base := time.Now().Add(-2 * time.Hour).Unix()
	edited := slackMsg{"1:C1", slackTS(base, 1), "draft, link to follow"}
	healed := slackMsg{"1:C1", slackTS(base, 2), "see " + pageURL + "1002"}
	insertSlack(t, d, edited, healed)
	tombstoneSlack(t, d, healed)
	var rowidBefore int64
	require.NoError(t, d.QueryRow(`SELECT rowid FROM messages WHERE ts = ?`, edited.ts).Scan(&rowidBefore))
	scanToEnd(t, d)
	require.Empty(t, linkSet(t, d))

	edited.text = "final: " + pageURL + "1001"
	insertSlack(t, d, edited, healed)
	var rowidAfter int64
	require.NoError(t, d.QueryRow(`SELECT rowid FROM messages WHERE ts = ?`, edited.ts).Scan(&rowidAfter))
	require.Equal(t, rowidBefore, rowidAfter, "an upsert keeps the rowid")

	scanToEnd(t, d)
	assert.Empty(t, linkSet(t, d), "the cursor is past both rows")

	assert.Equal(t, []string{slackLink(edited, "1001"), slackLink(healed, "1002")}, backfillLinks(t, d),
		"a scan from empty cursors links both")
}

// A Slack cursor above MAX(rowid) (an older file restored under a newer
// cursor) restarts at rowid 0 and, call by call, ends with the same set as a
// backfill.
func TestScanSources_CursorPastMaxRowidRestarts(t *testing.T) {
	d := db.OpenTestDB(t)
	seedSite(t, d)
	base := time.Now().Add(-2 * time.Hour).Unix()
	var msgs []slackMsg
	for i := range 8 {
		msgs = append(msgs, slackMsg{"1:C1", slackTS(base, i), fmt.Sprintf("n%d %s%d", i, pageURL, 3000+i)})
	}
	insertSlack(t, d, msgs...)
	var maxRowid int64
	require.NoError(t, d.QueryRow(`SELECT MAX(rowid) FROM messages`).Scan(&maxRowid))
	exec(t, d, `INSERT INTO ext_link_state (from_kind, cursor) VALUES ('slack', ?)`, strconv.FormatInt(maxRowid+100, 10))

	scanToEnd(t, d)
	restarted := linkSet(t, d)
	assert.Len(t, restarted, len(msgs))
	assert.Equal(t, strconv.FormatInt(maxRowid, 10), cursors(t, d)["slack"])
	assert.Equal(t, backfillLinks(t, d), restarted)
}
