package kb

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
)

var everyLocalSource = []string{config.LocalOnlySlack, config.LocalOnlyEmail, config.LocalOnlyMeetings}

// seedHidden writes one document per source that all match "кэш", and four
// ideas: quoted from Slack (1), from mail (2), from a chat (3) and one whose
// mail mention has no quote (4).
func seedHidden(t *testing.T, d *db.DB) {
	t.Helper()
	now := testNow()
	for _, s := range []string{"slack", "gmail", "imap", "transcript", "recap", "digest", "stream_digest", "jira"} {
		writeScopedDoc(t, d, s+":doc", s, map[string]string{"channel_id": "1:C1", "key": "PROJ-1"}, "кэш "+s, now)
	}
	for id, m := range map[string][2]string{"1": {"slack", "кэш"}, "2": {"gmail", "кэш"}, "3": {"chat", "кэш"}, "4": {"imap", " "}} {
		exec(t, d, `INSERT INTO ideas (id, kind, title, essence, status) VALUES (?, 'idea', 'Кэш', 'кэш', 'active')`, id)
		exec(t, d, `INSERT INTO idea_mentions (idea_id, source, quote, author) VALUES (?, ?, ?, 'Anna')`, id, m[0], m[1])
		writeScopedDoc(t, d, "idea:"+id, "idea", map[string]string{"idea_id": id}, "кэш", now)
	}
}

func TestHidden_SearchLeavesOutRawDocuments(t *testing.T) {
	d := db.OpenTestDB(t)
	seedHidden(t, d)
	processed := []string{"recap:doc", "digest:doc", "stream_digest:doc", "jira:doc", "idea:4"}
	for _, tc := range []struct {
		name   string
		hidden []string
		want   []string
	}{
		{"nothing", nil, []string{"slack:doc", "gmail:doc", "imap:doc", "transcript:doc", "idea:1", "idea:2", "idea:3"}},
		{"slack", []string{config.LocalOnlySlack}, []string{"gmail:doc", "imap:doc", "transcript:doc", "idea:2"}},
		{"email", []string{config.LocalOnlyEmail}, []string{"slack:doc", "transcript:doc", "idea:1"}},
		{"meetings", []string{config.LocalOnlyMeetings}, []string{"slack:doc", "gmail:doc", "imap:doc", "idea:1", "idea:2"}},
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
		assert.NotContains(t, err.Error(), "doc "+ref, "the title stays out of the error")

		_, err = GetDocument(ctx, d, ref, DocOptions{})
		require.NoError(t, err, ref)
	}
	for _, ref := range []string{"recap:doc", "digest:doc", "jira:doc", "idea:4"} {
		_, err := GetDocument(ctx, d, ref, DocOptions{Hidden: everyLocalSource})
		require.NoError(t, err, ref)
	}
	_, err := GetDocument(ctx, d, "slack:none", DocOptions{Hidden: everyLocalSource})
	assert.ErrorIs(t, err, ErrNotFound)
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
