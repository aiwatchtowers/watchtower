package jira

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// effectProperty reads the one watchtower.effect entry of a recorded
// request body's "properties" array.
func effectProperty(t *testing.T, body map[string]any) string {
	t.Helper()
	props, ok := body["properties"].([]any)
	require.True(t, ok, "the body carries properties: %v", body)
	require.Len(t, props, 1)
	p := props[0].(map[string]any)
	assert.Equal(t, EffectPropertyKey, p["key"])
	return p["value"].(map[string]any)["key"].(string)
}

func TestCreateIssue_SendsTheEffectKeyAsAnIssueProperty(t *testing.T) {
	var rec recorded
	srv := recordingServer(t, http.StatusCreated, `{"id":"1","key":"ABC-8"}`, &rec)
	_, err := makeTestClient(t, srv.URL).CreateIssue(context.Background(),
		CreateIssueRequest{ProjectKey: "ABC", IssueType: "Bug", Summary: "s", EffectKey: "k-1"})
	require.NoError(t, err)
	assert.Equal(t, "k-1", effectProperty(t, rec.body))
	assert.Contains(t, rec.body, "fields")

	_, err = makeTestClient(t, srv.URL).CreateIssue(context.Background(),
		CreateIssueRequest{ProjectKey: "ABC", IssueType: "Bug", Summary: "s"})
	require.NoError(t, err)
	assert.NotContains(t, rec.body, "properties", "no key, no property")
}

func TestAddCommentWithEffectKey_SendsTheKeyAsACommentProperty(t *testing.T) {
	var rec recorded
	srv := recordingServer(t, http.StatusCreated, `{"id":"10042"}`, &rec)
	id, err := makeTestClient(t, srv.URL).AddCommentWithEffectKey(context.Background(), "ABC-7", "Hi.", "k-2")
	require.NoError(t, err)
	assert.Equal(t, "10042", id)
	assert.Equal(t, http.MethodPost, rec.method)
	assert.Equal(t, "/rest/api/3/issue/ABC-7/comment", rec.path)
	assert.Equal(t, "k-2", effectProperty(t, rec.body))
	assert.Contains(t, rec.body, "body")

	_, err = makeTestClient(t, srv.URL).AddCommentWithEffectKey(context.Background(), "ABC-7", "Hi.", "")
	require.NoError(t, err)
	assert.NotContains(t, rec.body, "properties", "no key, no property")

	rec = recorded{}
	_, err = makeTestClient(t, srv.URL).AddCommentWithEffectKey(context.Background(), "ABC-7", " \n ", "k-3")
	require.Error(t, err)
	assert.Empty(t, rec.method, "no request for an empty comment")
}

func TestGetCommentProperty_FoundMissingAndFailed(t *testing.T) {
	var rec recorded
	srv := recordingServer(t, http.StatusOK, `{"key":"watchtower.effect","value":{"key":"k-2"}}`, &rec)
	value, found, err := makeTestClient(t, srv.URL).GetCommentProperty(context.Background(), "10042", EffectPropertyKey)
	require.NoError(t, err)
	assert.True(t, found)
	assert.JSONEq(t, `{"key":"k-2"}`, string(value))
	assert.Equal(t, "/rest/api/3/comment/10042/properties/watchtower.effect", rec.path)

	srv = recordingServer(t, http.StatusNotFound, `{}`, &rec)
	_, found, err = makeTestClient(t, srv.URL).GetCommentProperty(context.Background(), "10042", EffectPropertyKey)
	require.NoError(t, err)
	assert.False(t, found)

	srv = recordingServer(t, http.StatusForbidden, `{"errorMessages":["no"]}`, &rec)
	_, _, err = makeTestClient(t, srv.URL).GetCommentProperty(context.Background(), "10042", EffectPropertyKey)
	require.Error(t, err)
}

func TestListRecentComments_NewestFirstAndReportsMore(t *testing.T) {
	var rec recorded
	srv := recordingServer(t, http.StatusOK,
		`{"startAt":0,"maxResults":2,"total":5,"comments":[{"id":"3","created":"2026-12-15T10:00:00.000+0000"},{"id":"2","created":"2026-12-15T09:00:00.000+0000"}]}`, &rec)
	page, err := makeTestClient(t, srv.URL).ListRecentComments(context.Background(), "ABC-7", 4, 2)
	require.NoError(t, err)
	require.Len(t, page.Comments, 2)
	assert.Equal(t, "3", page.Comments[0].ID)
	assert.True(t, page.More)
	assert.True(t, page.Counted)
	assert.Equal(t, "/rest/api/3/issue/ABC-7/comment", rec.path)
	assert.Contains(t, rec.query, "orderBy=-created")
	assert.Contains(t, rec.query, "startAt=4")
	assert.Contains(t, rec.query, "maxResults=2")

	list := func(body string) CommentPage {
		t.Helper()
		srv := recordingServer(t, http.StatusOK, body, &rec)
		page, err := makeTestClient(t, srv.URL).ListRecentComments(context.Background(), "ABC-7", 0, 2)
		require.NoError(t, err)
		return page
	}
	page = list(`{"startAt":0,"maxResults":2,"total":1,"comments":[{"id":"1"}]}`)
	assert.False(t, page.More)
	assert.True(t, page.Counted)

	page = list(`{"comments":[{"id":"1"},{"id":"0"}]}`)
	assert.True(t, page.More, "no total and a full page: there may be more")
	assert.False(t, page.Counted)

	page = list(`{"comments":[{"id":"1"}]}`)
	assert.True(t, page.More, "no total and a short page: a short page is not the end")
	assert.False(t, page.Counted)

	page = list(`{"comments":[]}`)
	assert.False(t, page.More, "no total and an empty page: the list ended")

	srv = recordingServer(t, http.StatusBadGateway, `bad`, &rec)
	_, err = makeTestClient(t, srv.URL).ListRecentComments(context.Background(), "ABC-7", 0, 2)
	require.Error(t, err)
}

func TestSearchIssueEffectKeys_RequestsThePropertyAndPages(t *testing.T) {
	var rec recorded
	srv := recordingServer(t, http.StatusOK,
		`{"isLast":false,"nextPageToken":"t-2","issues":[`+
			`{"key":"ABC-9","properties":{"watchtower.effect":{"key":"k-9"}}},`+
			`{"key":"ABC-8","properties":{}},{"key":"ABC-7"}]}`, &rec)
	page, err := makeTestClient(t, srv.URL).SearchIssueEffectKeys(context.Background(), `project = "ABC"`, 100, "t-1")
	require.NoError(t, err)
	assert.Equal(t, "/rest/api/3/search/jql", rec.path)
	q, err := url.ParseQuery(rec.query)
	require.NoError(t, err)
	assert.Equal(t, EffectPropertyKey, q.Get("properties"))
	assert.Equal(t, "key", q.Get("fields"), "minimal fields")
	assert.Equal(t, "100", q.Get("maxResults"))
	assert.Equal(t, "t-1", q.Get("nextPageToken"))
	assert.Equal(t, `project = "ABC"`, q.Get("jql"))
	assert.False(t, page.IsLast)
	assert.Equal(t, "t-2", page.NextPageToken)
	assert.Equal(t, []EffectIssue{{Key: "ABC-9", EffectKey: "k-9"}, {Key: "ABC-8"}, {Key: "ABC-7"}}, page.Issues)

	_, err = makeTestClient(t, srv.URL).SearchIssueEffectKeys(context.Background(), `project = "ABC"`, 100, "")
	require.NoError(t, err)
	assert.NotContains(t, rec.query, "nextPageToken")

	srv = recordingServer(t, http.StatusBadGateway, `bad`, &rec)
	_, err = makeTestClient(t, srv.URL).SearchIssueEffectKeys(context.Background(), `project = "ABC"`, 100, "")
	require.Error(t, err)
}
