package kb

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
)

var everyLocalSource = []string{config.LocalOnlySlack, config.LocalOnlyEmail, config.LocalOnlyMeetings}

// seedHidden writes one document per source that all match "кэш", and the ideas:
// quoted from Slack (1), Gmail (2), a chat (3), IMAP mail (5), a meeting (6) and
// Jira (7), and one whose mail mention has no quote (4). The ideas are indexed as
// the daemon does it.
func seedHidden(t *testing.T, d *db.DB) {
	t.Helper()
	now := testNow()
	for _, s := range []string{"slack", "gmail", "imap", "transcript", "recap", "digest", "stream_digest", "jira"} {
		writeScopedDoc(t, d, s+":doc", s, map[string]string{"channel_id": "1:C1", "key": "PROJ-1"}, "кэш "+s, now)
	}
	for id, m := range map[string][2]string{"1": {"slack", "кэш"}, "2": {"gmail", "кэш"}, "3": {"chat", "кэш"}, "4": {"imap", " "},
		"5": {"imap", "кэш"}, "6": {"meeting", "кэш"}, "7": {"jira", "кэш"}} {
		exec(t, d, `INSERT INTO ideas (id, kind, title, essence, status) VALUES (?, 'idea', 'Кэш', 'кэш', 'active')`, id)
		exec(t, d, `INSERT INTO idea_mentions (idea_id, source, quote, author) VALUES (?, ?, ?, 'Anna')`, id, m[0], m[1])
	}
	_, err := Reindex(context.Background(), d, []string{"idea"}, now)
	require.NoError(t, err)
}

func TestHidden_SearchLeavesOutRawDocuments(t *testing.T) {
	d := db.OpenTestDB(t)
	seedHidden(t, d)
	processed := []string{"recap:doc", "digest:doc", "stream_digest:doc", "jira:doc", "idea:4", "idea:7"}
	for _, tc := range []struct {
		name   string
		hidden []string
		want   []string
	}{
		{"nothing", nil, []string{"slack:doc", "gmail:doc", "imap:doc", "transcript:doc", "idea:1", "idea:2", "idea:3", "idea:5", "idea:6"}},
		{"slack", []string{config.LocalOnlySlack}, []string{"gmail:doc", "imap:doc", "transcript:doc", "idea:2", "idea:5", "idea:6"}},
		{"email", []string{config.LocalOnlyEmail}, []string{"slack:doc", "transcript:doc", "idea:1", "idea:6"}},
		{"meetings", []string{config.LocalOnlyMeetings}, []string{"slack:doc", "gmail:doc", "imap:doc", "idea:1", "idea:2", "idea:5"}},
		{"all", everyLocalSource, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Search(context.Background(), d, Request{Queries: []string{"кэш"}, Limit: MaxLimit, Now: testNow(), Hidden: tc.hidden})
			require.NoError(t, err)
			assert.ElementsMatch(t, append(append([]string{}, processed...), tc.want...), hitRefs(res))
		})
	}
}

// The scoped second list is filtered too, or a scope would bring a hidden
// document back in.
func TestHidden_SearchScopedList(t *testing.T) {
	d := db.OpenTestDB(t)
	seedHidden(t, d)
	for _, only := range []bool{false, true} {
		res, err := Search(context.Background(), d, Request{
			Queries: []string{"кэш"}, Limit: MaxLimit, Now: testNow(), Hidden: []string{config.LocalOnlySlack},
			Scope: Scope{SlackChannels: []string{"1:C1"}, JiraProjects: []string{"PROJ"}}, ScopeOnly: only,
		})
		require.NoError(t, err)
		assert.NotContains(t, hitRefs(res), "slack:doc")
		assert.Contains(t, hitRefs(res), "jira:doc")
	}
}

func TestHidden_GetDocument(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	seedHidden(t, d)
	for ref, sources := range map[string][]string{
		"slack:doc": {"slack"}, "gmail:doc": {"email"}, "imap:doc": {"email"}, "transcript:doc": {"meetings"},
		"idea:1": everyLocalSource, "idea:3": everyLocalSource,
	} {
		v, err := GetDocument(ctx, d, ref, DocOptions{Hidden: everyLocalSource})
		var hidden *HiddenError
		require.True(t, errors.As(err, &hidden), "%s: %v", ref, err)
		assert.Equal(t, sources, hidden.Sources, ref)
		assert.Equal(t, DocView{}, v, ref)
		open, openErr := GetDocument(ctx, d, ref, DocOptions{})
		require.NoError(t, openErr, ref)
		require.NotEmpty(t, open.Title)
		assert.NotContains(t, err.Error(), open.Title, "the title stays out of the error")
	}
	for _, ref := range []string{"recap:doc", "digest:doc", "jira:doc", "idea:4", "idea:7"} {
		_, err := GetDocument(ctx, d, ref, DocOptions{Hidden: everyLocalSource})
		require.NoError(t, err, ref)
	}
	_, err := GetDocument(ctx, d, "slack:none", DocOptions{Hidden: everyLocalSource})
	assert.ErrorIs(t, err, ErrNotFound)
}

// The index keeps an idea's old quotes until its next run, or for good while
// knowledge search is off. A change of the live rows must not open that text.
func TestHidden_StaleIdeaDocumentStaysHidden(t *testing.T) {
	ctx := context.Background()
	inTx := func(fn func(tx *sql.Tx) error) func(*testing.T, *db.DB) {
		return func(t *testing.T, d *db.DB) { require.NoError(t, withTx(ctx, d, fn)) }
	}
	run := func(query string) func(*testing.T, *db.DB) {
		return func(t *testing.T, d *db.DB) { exec(t, d, query) }
	}
	for name, change := range map[string]func(*testing.T, *db.DB){
		"merged": inTx(func(tx *sql.Tx) error { _, err := db.MergeIdeaTx(tx, 1, 7); return err }),
		"merged twice": inTx(func(tx *sql.Tx) error {
			if _, err := db.MergeIdeaTx(tx, 1, 7); err != nil {
				return err
			}
			_, err := db.MergeIdeaTx(tx, 7, 4)
			return err
		}),
		"deleted":           inTx(func(tx *sql.Tx) error { _, _, err := db.DeleteIdeaTx(tx, 1); return err }),
		"mention dropped":   run(`DELETE FROM idea_mentions WHERE idea_id = 1`),
		"mention moved":     run(`UPDATE idea_mentions SET idea_id = 7 WHERE idea_id = 1`),
		"quote blanked":     run(`UPDATE idea_mentions SET quote = '' WHERE idea_id = 1`),
		"quote re-sourced":  run(`UPDATE idea_mentions SET source = 'owner', quote = 'other' WHERE idea_id = 1`),
		"mention forgotten": run(`UPDATE idea_mentions SET source = 'chat', author = 'assistant' WHERE idea_id = 1`),
	} {
		t.Run(name, func(t *testing.T) {
			d := db.OpenTestDB(t)
			seedHidden(t, d)
			exec(t, d, `UPDATE idea_mentions SET quote = 'zebrafinch' WHERE idea_id = 1`)
			_, err := Reindex(ctx, d, []string{"idea"}, testNow())
			require.NoError(t, err)
			change(t, d)

			find := func(hidden []string) []string {
				res, err := Search(ctx, d, Request{Queries: []string{"zebrafinch"}, Now: testNow(), Hidden: hidden})
				require.NoError(t, err)
				return hitRefs(res)
			}
			require.Equal(t, []string{"idea:1"}, find(nil), "the index still holds the quote")
			for _, hidden := range [][]string{{config.LocalOnlySlack}, everyLocalSource} {
				assert.Empty(t, find(hidden))
				v, err := GetDocument(ctx, d, "idea:1", DocOptions{Hidden: hidden})
				var kept *HiddenError
				require.ErrorAs(t, err, &kept)
				assert.Equal(t, hidden, kept.Sources)
				assert.Equal(t, DocView{}, v)
			}
		})
	}
}

// A merged idea stays hidden after the next index run too: its quotes live on
// in the idea it was merged into.
func TestHidden_MergedIdeaStaysHiddenWhenReindexed(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	seedHidden(t, d)
	require.NoError(t, withTx(ctx, d, func(tx *sql.Tx) error { _, err := db.MergeIdeaTx(tx, 1, 7); return err }))
	_, err := Reindex(ctx, d, []string{"idea"}, testNow())
	require.NoError(t, err)
	_, err = GetDocument(ctx, d, "idea:1", DocOptions{})
	require.NoError(t, err)
	for _, ref := range []string{"idea:1", "idea:7"} {
		_, err = GetDocument(ctx, d, ref, DocOptions{Hidden: []string{config.LocalOnlySlack}})
		var kept *HiddenError
		require.ErrorAs(t, err, &kept, ref)
	}
}

// A merge moves quotes to an idea whose own row does not change. The next
// index run must render that idea all the same: until then it is hidden, and
// left out of the run it would stay hidden for good.
func TestHidden_IdeaThatReceivedQuotesIsFoundAfterTheNextRun(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	seedHidden(t, d) // its rows move the cursor to now
	const old = "2026-01-01T00:00:00Z"
	for id, quote := range map[int]string{8: "zebrafinch", 9: "oriole"} {
		exec(t, d, `INSERT INTO ideas (id, kind, title, status, created_at, updated_at) VALUES (?, 'idea', 'Acme', 'active', ?, ?)`, id, old, old)
		exec(t, d, `INSERT INTO idea_mentions (idea_id, source, quote, author, created_at) VALUES (?, 'jira', ?, 'Anna', ?)`, id, quote, old)
	}
	_, err := Reindex(ctx, d, []string{"idea"}, testNow())
	require.NoError(t, err)
	require.NoError(t, withTx(ctx, d, func(tx *sql.Tx) error { _, err := db.MergeIdeaTx(tx, 8, 9); return err }))
	var updated string
	require.NoError(t, d.QueryRow(`SELECT updated_at FROM ideas WHERE id = 9`).Scan(&updated))
	assert.Equal(t, old, updated, "the owner's screen orders by it")

	_, err = Run(ctx, d, Options{Sources: []string{"idea"}, Now: testNow()})
	require.NoError(t, err)
	for _, hidden := range [][]string{nil, {config.LocalOnlySlack}} {
		res, err := Search(ctx, d, Request{Queries: []string{"zebrafinch"}, Now: testNow(), Hidden: hidden})
		require.NoError(t, err)
		assert.Equal(t, []string{"idea:9"}, hitRefs(res), "%v", hidden)
		_, err = GetDocument(ctx, d, "idea:9", DocOptions{Hidden: hidden})
		assert.NoError(t, err, "%v", hidden)
	}
}

// An answer of the local model may quote raw text, so an artifact the owner kept
// from one is hidden while anything is; an artifact of a cloud answer is not.
func TestHidden_ArtifactsOfTheLocalModel(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	exec(t, d, `INSERT INTO chat_conversations (id, title, created_at, updated_at) VALUES (5, 'Planning', 1, 1)`)
	exec(t, d, `INSERT INTO chat_messages (id, conversation_id, role, text, provider, created_at) VALUES
		(1, 5, 'assistant', 'x', 'claude', 1), (2, 5, 'assistant', 'x', 'ollama', 2), (3, 5, 'assistant', 'x', NULL, 3)`)
	version := func(message int, key string, version, edited int, text string) {
		exec(t, d, `INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content, edited, created_at)
			VALUES (5, ?, ?, ?, 'document', ?, ?, ?, 1)`, message, key, version, key, text, edited)
	}
	keep := func(key string, version int, at string) {
		exec(t, d, `INSERT INTO chat_knowledge_artifacts (conversation_id, artifact_key, version, kept_at) VALUES (5, ?, ?, ?)
			ON CONFLICT (conversation_id, artifact_key) DO UPDATE SET version = excluded.version, kept_at = excluded.kept_at`, key, version, at)
	}
	reindex := func() {
		_, err := Reindex(ctx, d, []string{"chat_artifact"}, testNow())
		require.NoError(t, err)
	}
	version(1, "cloud", 1, 0, "кэш")
	version(3, "old", 1, 0, "кэш") // before answers recorded their provider
	version(2, "local", 1, 0, "кэш")
	version(2, "local", 2, 1, "кэш, the owner's words") // an owner's version names the answer it was made from
	version(2, "both", 1, 0, "кэш zebrafinch")
	version(1, "both", 2, 0, "кэш")
	for key, v := range map[string]int{"cloud": 1, "old": 1, "local": 2, "both": 1} {
		keep(key, v, "2026-09-11T10:00:00Z")
	}
	reindex()
	find := func(word string, hidden ...string) []string {
		res, err := Search(ctx, d, Request{Queries: []string{word}, Limit: MaxLimit, Now: testNow(), Hidden: hidden})
		require.NoError(t, err)
		return hitRefs(res)
	}
	kept := func(ref string) {
		t.Helper()
		v, err := GetDocument(ctx, d, ref, DocOptions{Hidden: []string{config.LocalOnlyEmail}})
		var hidden *HiddenError
		require.ErrorAs(t, err, &hidden, ref)
		assert.Equal(t, DocView{}, v)
		_, err = GetDocument(ctx, d, ref, DocOptions{})
		require.NoError(t, err, "nothing is hidden from the local model")
	}
	const cloud, old, local, both = "chat_artifact:5:cloud", "chat_artifact:5:old", "chat_artifact:5:local", "chat_artifact:5:both"

	assert.ElementsMatch(t, []string{cloud, old, local, both}, find("кэш"))
	for _, s := range everyLocalSource {
		assert.ElementsMatch(t, []string{cloud, old}, find("кэш", s), s)
	}
	kept(local)
	kept(both)

	// The owner keeps the cloud answer's version instead: the index still holds
	// the local one until its next run.
	keep("both", 2, "2026-09-12T10:00:00Z")
	assert.Equal(t, []string{both}, find("zebrafinch"))
	assert.Empty(t, find("zebrafinch", config.LocalOnlySlack))
	kept(both)
	reindex()
	assert.ElementsMatch(t, []string{cloud, old, both}, find("кэш", config.LocalOnlySlack))

	// A new title changes nothing about where the text came from.
	exec(t, d, `UPDATE chat_conversations SET title = 'Renamed' WHERE id = 5`)
	assert.ElementsMatch(t, []string{cloud, old, both}, find("кэш", config.LocalOnlySlack))

	// No longer kept, but still in the index: nothing says whose text it is.
	exec(t, d, `DELETE FROM chat_knowledge_artifacts WHERE artifact_key = 'cloud'`)
	kept(cloud)
}

// A keep is stamped to the second, so the local model's version and a cloud one
// can have the same time. The index says which of them it holds.
func TestHidden_ArtifactVersionsKeptInOneSecond(t *testing.T) {
	ctx := context.Background()
	d := db.OpenTestDB(t)
	exec(t, d, `INSERT INTO chat_conversations (id, title, created_at, updated_at) VALUES (5, 'Planning', 1, 1)`)
	exec(t, d, `INSERT INTO chat_messages (id, conversation_id, role, text, provider, created_at) VALUES
		(1, 5, 'assistant', 'x', 'ollama', 1), (2, 5, 'assistant', 'x', 'claude', 2)`)
	exec(t, d, `INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content, created_at) VALUES
		(5, 1, 'plan', 1, 'document', 'Plan', 'zebrafinch', 1), (5, 2, 'plan', 2, 'document', 'Plan', 'budgerigar', 1)`)
	exec(t, d, `INSERT INTO chat_knowledge_artifacts (conversation_id, artifact_key, version, kept_at) VALUES (5, 'plan', 1, '2026-09-11T10:00:00Z')`)
	reindex := func() {
		_, err := Reindex(ctx, d, []string{"chat_artifact"}, testNow())
		require.NoError(t, err)
	}
	find := func(word string) []string {
		res, err := Search(ctx, d, Request{Queries: []string{word}, Limit: MaxLimit, Now: testNow(), Hidden: []string{config.LocalOnlySlack}})
		require.NoError(t, err)
		return hitRefs(res)
	}
	reindex()
	exec(t, d, `UPDATE chat_knowledge_artifacts SET version = 2`)
	assert.Empty(t, find("zebrafinch"), "the index still holds the local model's text")
	reindex()
	assert.Equal(t, []string{"chat_artifact:5:plan"}, find("budgerigar"))

	// Indexed before documents named their version: the time alone decides.
	exec(t, d, `UPDATE kb_documents SET anchor_json = json_remove(anchor_json, '$.version')`)
	assert.Equal(t, []string{"chat_artifact:5:plan"}, find("budgerigar"))
}

// Every index source and every source an idea can quote is classified, so a new
// one cannot be added without deciding whose raw text it holds. Until then it
// counts as raw text of any source.
func TestRawOrigin_EverySourceIsClassified(t *testing.T) {
	d := db.OpenTestDB(t)
	var ddl string
	require.NoError(t, d.QueryRow(`SELECT sql FROM sqlite_master WHERE name = 'idea_mentions'`).Scan(&ddl))
	check := regexp.MustCompile(`source IN \(([^)]*)\)`).FindStringSubmatch(ddl)
	require.Len(t, check, 2, ddl)
	var quoted []string
	for _, m := range regexp.MustCompile(`'(\w+)'`).FindAllStringSubmatch(check[1], -1) {
		quoted = append(quoted, m[1])
	}
	require.Contains(t, quoted, "slack")
	for _, s := range append(quoted, SourceNames()...) {
		assert.Contains(t, rawOrigins, s)
	}

	for name, want := range map[string]string{"slack": "slack", "gmail": "email", "imap": "email", "meeting": "meetings", "transcript": "meetings", "chat": "", "teams": ""} {
		local, raw := RawOrigin(name)
		assert.True(t, raw, name)
		assert.Equal(t, want, local, name)
	}
	_, raw := RawOrigin("jira")
	assert.False(t, raw)

	writeScopedDoc(t, d, "teams:1", "teams", nil, "кэш", testNow())
	res, err := Search(context.Background(), d, Request{Queries: []string{"кэш"}, Now: testNow(), Hidden: []string{config.LocalOnlyEmail}})
	require.NoError(t, err)
	assert.Empty(t, res.Hits, "an unknown index source is hidden while anything is")
}

func TestHidden_Recent(t *testing.T) {
	d := db.OpenTestDB(t)
	seedHidden(t, d)
	scope := Scope{SlackChannels: []string{"1:C1"}, JiraProjects: []string{"PROJ"}}
	refs := func(hidden []string) []string {
		hits, err := Recent(context.Background(), d, scope, time.Time{}, 10, hidden)
		require.NoError(t, err)
		return hitRefs(Result{Hits: hits})
	}
	assert.ElementsMatch(t, []string{"slack:doc", "jira:doc"}, refs(nil))
	assert.ElementsMatch(t, []string{"slack:doc", "jira:doc"}, refs([]string{config.LocalOnlyEmail}))
	assert.Equal(t, []string{"jira:doc"}, refs([]string{config.LocalOnlySlack}))
}

// With nothing hidden the three reads send exactly the SQL and arguments they
// sent before the setting existed.
func TestHidden_EmptyListLeavesSQLUnchanged(t *testing.T) {
	for _, hidden := range [][]string{nil, {}} {
		sql, args := HiddenSources("d", hidden)
		assert.Empty(t, sql)
		assert.Empty(t, args)

		sql, args = retrieveQuery("m", Request{WorkbenchID: 3, Hidden: hidden}, false)
		assert.Equal(t, `SELECT c.id, c.idx, c.anchor, c.doc_id, snippet(kb_fts, 1, '', '', '…', 40), d.source, d.title, d.doc_time, d.doc_time_unix, d.link, d.anchor_json, 0
		FROM kb_fts JOIN kb_chunks c ON c.id = kb_fts.rowid JOIN kb_documents d ON d.id = c.doc_id
		WHERE kb_fts MATCH ? AND (d.source <> 'project_doc' OR json_extract(d.anchor_json, '$.project_id') = ?) ORDER BY bm25(kb_fts, 4.0, 1.0, 2.0), c.id LIMIT ?`, sql)
		assert.Equal(t, []any{"m", "3", candidates}, args)

		sql, args = recentQuery(Scope{SlackChannels: []string{"1:C1"}}, time.Unix(5, 0), 7, hidden)
		assert.Equal(t, `SELECT d.id, d.source, d.title, d.doc_time, d.link, d.anchor_json
		FROM kb_documents d WHERE ((d.source = 'slack' AND json_extract(d.anchor_json, '$.channel_id') IN (?))) AND (d.source <> 'project_doc' OR json_extract(d.anchor_json, '$.project_id') = ?) AND d.doc_time_unix >= ?
		ORDER BY d.doc_time_unix DESC, d.id LIMIT ?`, sql)
		assert.Equal(t, []any{"1:C1", "0", float64(5), 7}, args)

		sql, args = documentQuery("jira:1", DocOptions{WorkbenchID: 3, Hidden: hidden})
		assert.Equal(t, `SELECT d.source, d.title, d.doc_time, d.link, d.anchor_json, d.chunk_count
		FROM kb_documents d WHERE d.id = ? AND (d.source <> 'project_doc' OR json_extract(d.anchor_json, '$.project_id') = ?)`, sql)
		assert.Equal(t, []any{"jira:1", "3"}, args)
	}
}

func TestOnlyHiddenSources(t *testing.T) {
	email := []string{config.LocalOnlyEmail}
	assert.True(t, OnlyHiddenSources([]string{"gmail", "imap"}, email))
	assert.False(t, OnlyHiddenSources([]string{"gmail", "slack"}, email))
	assert.False(t, OnlyHiddenSources([]string{"idea"}, email), "an idea without a mail quote is still found")
	assert.False(t, OnlyHiddenSources(nil, email))
	assert.False(t, OnlyHiddenSources([]string{"gmail"}, nil))
}

func TestHiddenIn(t *testing.T) {
	two := []string{config.LocalOnlySlack, config.LocalOnlyEmail}
	assert.Equal(t, two, HiddenIn(nil, two), "no filter searches everything")
	assert.Equal(t, two, HiddenIn([]string{"idea", "jira"}, two), "an idea can quote any source")
	assert.Equal(t, two, HiddenIn([]string{"chat_artifact"}, two), "the local model may have written it from any source")
	assert.Equal(t, []string{"email"}, HiddenIn([]string{"jira", "gmail"}, two))
	assert.Empty(t, HiddenIn([]string{"jira", "transcript"}, two))
	assert.Empty(t, HiddenIn(nil, nil))
}
