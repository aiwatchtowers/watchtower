package jira

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateIssue_PostsFieldsWithADF(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/rest/api/3/issue", r.URL.Path)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		body, _ := io.ReadAll(r.Body)
		require.NoError(t, json.Unmarshal(body, &got))
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"10001","key":"ABC-7","self":"https://x/rest/api/3/issue/10001"}`))
	}))
	defer srv.Close()

	c := makeTestClient(t, srv.URL)
	created, err := c.CreateIssue(context.Background(), CreateIssueRequest{
		ProjectKey: "ABC", IssueType: "Task", Summary: "Fix login",
		Description: "First paragraph.\n\nSecond one.", Labels: []string{"backend"}, Priority: "High",
	})
	require.NoError(t, err)
	assert.Equal(t, "ABC-7", created.Key)

	fields := got["fields"].(map[string]any)
	assert.Equal(t, "ABC", fields["project"].(map[string]any)["key"])
	assert.Equal(t, "Task", fields["issuetype"].(map[string]any)["name"])
	assert.Equal(t, "Fix login", fields["summary"])
	assert.Equal(t, "High", fields["priority"].(map[string]any)["name"])
	assert.Equal(t, []any{"backend"}, fields["labels"])
	desc := fields["description"].(map[string]any)
	assert.Equal(t, "doc", desc["type"])
	assert.Len(t, desc["content"].([]any), 2)
}

func TestCreateIssue_OmitsEmptyOptionalFields(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"1","key":"ABC-8"}`))
	}))
	defer srv.Close()
	_, err := makeTestClient(t, srv.URL).CreateIssue(context.Background(),
		CreateIssueRequest{ProjectKey: "ABC", IssueType: "Bug", Summary: "s"})
	require.NoError(t, err)
	fields := got["fields"].(map[string]any)
	_, hasDesc := fields["description"]
	_, hasPrio := fields["priority"]
	_, hasLabels := fields["labels"]
	assert.False(t, hasDesc)
	assert.False(t, hasPrio)
	assert.False(t, hasLabels)
}

func TestCreateIssue_MapsJiraErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"errorMessages":[],"errors":{"issuetype":"The issue type selected is invalid."}}`))
	}))
	defer srv.Close()
	_, err := makeTestClient(t, srv.URL).CreateIssue(context.Background(),
		CreateIssueRequest{ProjectKey: "ABC", IssueType: "Nope", Summary: "s"})
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, 400, apiErr.Status)
	assert.Contains(t, apiErr.Message, "issuetype: The issue type selected is invalid.")
}

func TestCreateIssue_ForbiddenIsAPIError403(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"errorMessages":["You do not have permission to create issues in this project."],"errors":{}}`))
	}))
	defer srv.Close()
	_, err := makeTestClient(t, srv.URL).CreateIssue(context.Background(),
		CreateIssueRequest{ProjectKey: "ABC", IssueType: "Task", Summary: "s"})
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, 403, apiErr.Status)
	assert.Contains(t, apiErr.Message, "permission")
}

// TestCreateIssue_401AfterRefreshIsAuthRevoked mirrors
// TestClient_PersistentUnauthorizedIsAuthRevoked (client_test.go) —
// JiraOAuthConfig has no TokenURL override, so the refresh endpoint is
// redirected via the package-level jiraTokenEndpoint var, the stubTokenEndpoint
// helper already used for this exact pattern.
func TestCreateIssue_401AfterRefreshIsAuthRevoked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	stubTokenEndpoint(t)

	c := makeTestClient(t, srv.URL)
	_, err := c.CreateIssue(context.Background(), CreateIssueRequest{ProjectKey: "ABC", IssueType: "Task", Summary: "s"})
	assert.True(t, errors.Is(err, ErrAuthRevoked), "got %v", err)
}

// TestCreateIssue_RetriesWithFullBodyAfterRefresh pins a fix: Client.do used
// to reuse the same io.Reader across retry attempts, so a 401 followed by a
// successful token refresh replayed an already-drained reader on the retry —
// Jira received an empty POST body (Content-Length: 0) and answered with a
// confusing 400 instead of accepting the transparent retry. do() now takes
// the body as []byte and builds a fresh reader per attempt.
func TestCreateIssue_RetriesWithFullBodyAfterRefresh(t *testing.T) {
	var bodies [][]byte
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, body)
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"1","key":"ABC-9"}`))
	}))
	defer srv.Close()
	stubTokenEndpoint(t)

	c := makeTestClient(t, srv.URL)
	created, err := c.CreateIssue(context.Background(), CreateIssueRequest{ProjectKey: "ABC", IssueType: "Task", Summary: "Retry me"})
	require.NoError(t, err)
	assert.Equal(t, "ABC-9", created.Key)

	require.Len(t, bodies, 2)
	assert.NotEmpty(t, bodies[1], "retry after refresh must resend the full request body")
	assert.Equal(t, bodies[0], bodies[1])
}

func TestGetIssue_FetchesByKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/rest/api/3/issue/ABC-7", r.URL.Path)
		assert.Equal(t, syncSearchFields, r.URL.Query().Get("fields"))
		_, _ = w.Write([]byte(`{"id":"10001","key":"ABC-7","fields":{"summary":"Fix login","issuetype":{"name":"Task"},"status":{"name":"To Do","statusCategory":{"key":"new","name":"To Do"}},"created":"2026-09-04T10:00:00.000+0000","updated":"2026-09-04T10:00:00.000+0000"}}`))
	}))
	defer srv.Close()
	issue, err := makeTestClient(t, srv.URL).GetIssue(context.Background(), "ABC-7")
	require.NoError(t, err)
	assert.Equal(t, "Fix login", issue.Fields.Summary)
	assert.Equal(t, "Task", issue.Fields.IssueType.Name)
}

// GetIssue asks for the issue sync's field set with the field names, so the
// write tools' mirror reads the same custom fields a synced row does; the
// encoded issue (raw_json) holds the standard fields only.
func TestGetIssue_RequestsTheSyncFieldSetAndNames(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "*navigable,-comment,-worklog,-attachment", r.URL.Query().Get("fields"))
		assert.Equal(t, "names", r.URL.Query().Get("expand"))
		_, _ = w.Write([]byte(`{"id":"10001","key":"ABC-7","names":{"customfield_400":"QA"},"fields":{"summary":"Fix login","customfield_400":{"accountId":"acme-qa","displayName":"Quinn"}}}`))
	}))
	defer srv.Close()
	issue, err := makeTestClient(t, srv.URL).GetIssue(context.Background(), "ABC-7")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"customfield_400": "QA"}, issue.Names)
	assert.Contains(t, string(issue.CustomFields["customfield_400"]), "acme-qa")
	raw, err := json.Marshal(issue)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "customfield_")
	assert.Contains(t, string(raw), `"summary":"Fix login"`)
}

func TestADFDocument_ParagraphsAndText(t *testing.T) {
	doc := ADFDocument("line one\nline two\n\nsecond para")
	assert.Equal(t, "doc", doc["type"])
	assert.Equal(t, 1, doc["version"])
	content := doc["content"].([]map[string]any)
	require.Len(t, content, 2)
	assert.Equal(t, "paragraph", content[0]["type"])
	assert.Equal(t, "line one\nline two", content[0]["content"].([]map[string]any)[0]["text"])
	assert.Equal(t, "second para", DescriptionText(map[string]any{
		"type": "doc", "content": []any{map[string]any{"type": "paragraph",
			"content": []any{map[string]any{"type": "text", "text": "second para"}}}},
	}))
}

// A 201 whose body is cut short, unreadable or keyless means the issue exists
// but its key was lost: the error says so instead of passing for a plain
// failure or an empty key.
func TestCreateIssue_CreatedButKeyLost(t *testing.T) {
	for name, write := range map[string]func(w http.ResponseWriter){
		"truncated body": func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "200")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"10001","key":`))
		},
		"not json": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`<html>`))
		},
		"no key": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"10001"}`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { write(w) }))
			defer srv.Close()

			_, err := makeTestClient(t, srv.URL).CreateIssue(context.Background(), CreateIssueRequest{
				ProjectKey: "ABC", IssueType: "Task", Summary: "Fix login",
			})
			require.ErrorIs(t, err, errCreatedKeyUnknown)
			var apiErr *APIError
			assert.False(t, errors.As(err, &apiErr), "not a Jira refusal")
		})
	}
}
