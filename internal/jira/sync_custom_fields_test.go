package jira

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// TestSync_EveryCustomFieldReachesTheIssueRow: every non-empty custom field
// lands in custom_fields_json under its name (the page's expand=names map),
// mapped or not; roles still apply on top — story points fill their column,
// a planned-end date stands in for an empty due date. The same pass resolves
// the assignee's Slack id from the user map and records a shell user-map row
// for a reporter it has not seen.
func TestSync_EveryCustomFieldReachesTheIssueRow(t *testing.T) {
	database := openTestDB(t)
	require.NoError(t, database.UpsertJiraBoard(db.JiraBoard{
		AccountID: 1, ID: 42, Name: "Test Board", ProjectKey: "TEST", BoardType: "scrum", IsSelected: true,
	}))
	require.NoError(t, database.UpsertJiraBoardFieldMap(1, 42, []db.JiraBoardFieldMap{
		{FieldID: "customfield_10016", Role: "story_points"},
		{FieldID: "customfield_200", Role: "planned_end"},
		{FieldID: "customfield_300", Role: "team"},
	}))
	require.NoError(t, database.UpsertJiraUserMap(db.JiraUserMap{
		JiraAccountID: "acc-assignee", SlackUserID: "UASSIGNEE", DisplayName: "Assignee", MatchMethod: "manual",
	}))

	plannedEnd := time.Now().UTC().AddDate(0, 0, 10).Format("2006-01-02")
	updated := time.Now().UTC().Add(-time.Hour).Format("2006-01-02T15:04:05.000-0700")
	mux := http.NewServeMux()
	mux.HandleFunc("/rest/api/3/search/jql", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issues": []map[string]any{{"id": "1001", "key": "TEST-1", "fields": map[string]any{
				"summary":           "Estimated work",
				"issuetype":         map[string]any{"name": "Story"},
				"status":            map[string]any{"name": "In Progress", "statusCategory": map[string]any{"key": "indeterminate"}},
				"created":           updated,
				"updated":           updated,
				"assignee":          map[string]any{"accountId": "acc-assignee", "displayName": "Assignee"},
				"reporter":          map[string]any{"accountId": "acc-reporter", "displayName": "Reporter"},
				"customfield_10016": 5,
				"customfield_200":   plannedEnd,
				"customfield_300":   map[string]any{"value": "Core"},
				"customfield_301":   "unmapped text",
				"customfield_302":   nil,
			}}},
			"names": map[string]string{
				"customfield_10016": "Story Points", "customfield_200": "Target end",
				"customfield_300": "Team", "customfield_301": "Notes", "customfield_302": "Empty",
			},
			"isLast": true,
		})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	syncer := NewSyncer(makeTestClient(t, srv.URL), database, NewUserMapper(nil, database), []int{42}, 1)
	_, err := syncer.Sync(context.Background())
	require.NoError(t, err)

	issue, err := database.GetJiraIssue(1, "TEST-1")
	require.NoError(t, err)
	require.NotNil(t, issue)
	require.NotNil(t, issue.StoryPoints, "story points from the mapped field")
	assert.InDelta(t, 5.0, *issue.StoryPoints, 1e-9)
	assert.Equal(t, plannedEnd, issue.DueDate, "planned_end stands in for an empty due date")
	assert.JSONEq(t, `{"Story Points":"5","Target end":"`+plannedEnd+`","Team":"Core","Notes":"unmapped text"}`, issue.CustomFieldsJSON)
	assert.Equal(t, "UASSIGNEE", issue.AssigneeSlackID)

	reporter, err := database.GetJiraUserMapByAccountID("acc-reporter")
	require.NoError(t, err)
	require.NotNil(t, reporter, "an unseen reporter gets a shell user-map row")
	assert.Equal(t, "Reporter", reporter.DisplayName)
}

// customFieldSearchServer serves one issue on the search endpoint with the
// given extra fields and records each request's fields parameter.
func customFieldSearchServer(t *testing.T, extra map[string]any) (*httptest.Server, func() []string) {
	t.Helper()
	srv, queries := customFieldSearchServerNamed(t, extra, nil)
	return srv, func() []string {
		var out []string
		for _, q := range queries() {
			out = append(out, q.Get("fields"))
		}
		return out
	}
}

// customFieldSearchServerNamed is customFieldSearchServer whose page also
// carries names (the expand=names map; none when nil), recording each
// request's whole query.
func customFieldSearchServerNamed(t *testing.T, extra map[string]any, names map[string]string) (*httptest.Server, func() []url.Values) {
	t.Helper()
	updated := time.Now().UTC().Add(-time.Hour).Format("2006-01-02T15:04:05.000-0700")
	var mu sync.Mutex
	var requested []url.Values
	mux := http.NewServeMux()
	mux.HandleFunc("/rest/api/3/search/jql", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested = append(requested, r.URL.Query())
		mu.Unlock()
		fields := map[string]any{
			"summary":   "Estimated work",
			"issuetype": map[string]any{"name": "Story"},
			"status":    map[string]any{"name": "In Progress", "statusCategory": map[string]any{"key": "indeterminate"}},
			"created":   updated,
			"updated":   updated,
		}
		maps.Copy(fields, extra)
		page := map[string]any{
			"issues": []map[string]any{{"id": "1001", "key": "TEST-1", "fields": fields}},
			"isLast": true,
		}
		if names != nil {
			page["names"] = names
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, func() []url.Values {
		mu.Lock()
		defer mu.Unlock()
		return append([]url.Values(nil), requested...)
	}
}

func seedTestBoard(t *testing.T, database *db.DB) {
	t.Helper()
	require.NoError(t, database.UpsertJiraBoard(db.JiraBoard{
		AccountID: 1, ID: 42, Name: "Test Board", ProjectKey: "TEST", BoardType: "scrum", IsSelected: true,
	}))
}

// syncOneIssue syncs board 42 against a server serving one issue with extra
// fields and names, and returns the stored row.
func syncOneIssue(t *testing.T, database *db.DB, extra map[string]any, names map[string]string) *db.JiraIssue {
	t.Helper()
	srv, _ := customFieldSearchServerNamed(t, extra, names)
	_, err := NewSyncer(makeTestClient(t, srv.URL), database, NewUserMapper(nil, database), []int{42}, 1).
		Sync(context.Background())
	require.NoError(t, err)
	issue, err := database.GetJiraIssue(1, "TEST-1")
	require.NoError(t, err)
	require.NotNil(t, issue)
	return issue
}

// A field no board maps is stored too, under its name; a page without names
// falls back to jira_custom_fields.name, then to the field id.
func TestSync_UnmappedFieldIsStored(t *testing.T) {
	database := openTestDB(t)
	seedTestBoard(t, database)
	require.NoError(t, database.UpsertJiraCustomField(db.JiraCustomField{
		AccountID: 1, ID: "customfield_501", Name: "Severity", FieldType: "option",
	}))

	issue := syncOneIssue(t, database, map[string]any{"customfield_500": "unmapped"},
		map[string]string{"customfield_500": "Notes"})
	assert.JSONEq(t, `{"Notes":"unmapped"}`, issue.CustomFieldsJSON)

	_, err := database.Exec(`UPDATE jira_sync_state SET last_synced_at = ''`) // force the issue back into the next pass
	require.NoError(t, err)
	issue = syncOneIssue(t, database, map[string]any{
		"customfield_501": map[string]any{"value": "High"},
		"customfield_502": "bare",
	}, nil)
	assert.JSONEq(t, `{"Severity":"High","customfield_502":"bare"}`, issue.CustomFieldsJSON)
}

// planned_end fills only an empty due date, keeps just the date part of a
// datetime value, and ignores a value that is not a date.
func TestSync_PlannedEndDueDateRules(t *testing.T) {
	due := time.Now().UTC().AddDate(0, 0, 3).Format("2006-01-02")
	planned := time.Now().UTC().AddDate(0, 0, 10)
	for _, tc := range []struct {
		name  string
		extra map[string]any
		want  string
	}{
		{"standard due date wins", map[string]any{"duedate": due, "customfield_200": planned.Format("2006-01-02")}, due},
		{"datetime keeps its date", map[string]any{"customfield_200": planned.Format("2006-01-02T15:04:05.000-0700")}, planned.Format("2006-01-02")},
		{"not a date is ignored", map[string]any{"customfield_200": "next sprint"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := openTestDB(t)
			seedTestBoard(t, database)
			require.NoError(t, database.UpsertJiraBoardFieldMap(1, 42, []db.JiraBoardFieldMap{
				{FieldID: "customfield_200", Role: "planned_end"},
			}))
			srv, _ := customFieldSearchServer(t, tc.extra)
			_, err := NewSyncer(makeTestClient(t, srv.URL), database, NewUserMapper(nil, database), []int{42}, 1).
				Sync(context.Background())
			require.NoError(t, err)
			issue, err := database.GetJiraIssue(1, "TEST-1")
			require.NoError(t, err)
			require.NotNil(t, issue)
			assert.Equal(t, tc.want, issue.DueDate)
		})
	}
}

// A field map that cannot be read fails the board instead of syncing it
// without its custom fields (which would wipe stored story points).
func TestSync_FieldMapReadErrorFailsTheBoard(t *testing.T) {
	database := openTestDB(t)
	seedTestBoard(t, database)
	_, err := database.Exec(`DROP TABLE jira_board_field_map`)
	require.NoError(t, err)
	srv, requested := customFieldSearchServer(t, nil)

	_, _ = NewSyncer(makeTestClient(t, srv.URL), database, NewUserMapper(nil, database), []int{42}, 1).
		Sync(context.Background())
	assert.Empty(t, requested(), "no issue search without the field map")
	issue, err := database.GetJiraIssue(1, "TEST-1")
	require.NoError(t, err)
	assert.Nil(t, issue)
}

// A user-picker field keeps its people's account ids beside the display
// value (db.CustomFieldPeopleKey), keyed by the field's name, single and
// multi-user alike, so Personal Data Reporting can report and erase them; a
// non-user field adds none, and a field named like the reserved key is not
// written over it. Roles no longer name the keys.
func TestSync_UserPickerCustomFieldsKeepAccountIDs(t *testing.T) {
	database := openTestDB(t)
	seedTestBoard(t, database)
	require.NoError(t, database.UpsertJiraBoardFieldMap(1, 42, []db.JiraBoardFieldMap{
		{FieldID: "customfield_400", Role: "qa_assignee"},
	}))
	issue := syncOneIssue(t, database, map[string]any{
		"customfield_400": map[string]any{"accountId": "acme-qa", "displayName": "Quinn"},
		"customfield_401": []any{
			map[string]any{"accountId": "acme-r1", "displayName": "Ann"},
			map[string]any{"accountId": "acme-r2"},
			map[string]any{"accountId": "acme-r3", "displayName": "Cy"},
		},
		"customfield_402": map[string]any{"value": "Core"},
		"customfield_403": "not a picker",
	}, map[string]string{
		"customfield_400": "QA", "customfield_401": "Reviewers",
		"customfield_402": "Team", "customfield_403": db.CustomFieldPeopleKey,
	})
	assert.JSONEq(t, `{"QA":"Quinn","Reviewers":"Ann, Cy","Team":"Core","_people (customfield_403)":"not a picker",
		"_people":{"QA":[{"id":"acme-qa","name":"Quinn"}],
		"Reviewers":[{"id":"acme-r1","name":"Ann"},{"id":"acme-r2","name":""},{"id":"acme-r3","name":"Cy"}]}}`, issue.CustomFieldsJSON)
}

// Two fields sharing a name on one issue get distinct keys — the lower id
// keeps the bare name — and each picker keeps its own people under its key,
// so the erase never rewrites the other field's text.
func TestSync_SameNameFieldsGetDistinctKeys(t *testing.T) {
	database := openTestDB(t)
	seedTestBoard(t, database)
	issue := syncOneIssue(t, database, map[string]any{
		"customfield_10010": map[string]any{"accountId": "acme-o1", "displayName": "Ann"},
		"customfield_9":     "Platform team",
	}, map[string]string{"customfield_10010": "Owner", "customfield_9": "Owner"})
	assert.JSONEq(t, `{"Owner":"Platform team","Owner (customfield_10010)":"Ann",
		"_people":{"Owner (customfield_10010)":[{"id":"acme-o1","name":"Ann"}]}}`, issue.CustomFieldsJSON)
}

// The sync asks for every navigable field except the heavy ones it fetches
// elsewhere or never uses, and for the page's names map.
func TestSync_SearchRequestsAllNavigableFieldsWithNames(t *testing.T) {
	database := openTestDB(t)
	seedTestBoard(t, database)
	srv, queries := customFieldSearchServerNamed(t, nil, nil)
	_, err := NewSyncer(makeTestClient(t, srv.URL), database, NewUserMapper(nil, database), []int{42}, 1).
		Sync(context.Background())
	require.NoError(t, err)
	qs := queries()
	require.NotEmpty(t, qs)
	for _, q := range qs {
		assert.Equal(t, "*navigable,-comment,-worklog,-attachment", q.Get("fields"))
		assert.Equal(t, "names", q.Get("expand"))
	}
}

// raw_json holds the standard fields only (no customfield_* members, so
// get_jira_issue cannot hand the chat an uncapped custom value); a person
// named only in a picker field lives in custom_fields_json's _people, where
// the Personal Data Reporting lookup finds them.
func TestSync_RawJSONHoldsStandardFieldsOnly(t *testing.T) {
	database := openTestDB(t)
	seedTestBoard(t, database)
	issue := syncOneIssue(t, database, map[string]any{
		"customfield_400": map[string]any{"accountId": "acme-qa", "displayName": "Quinn"},
	}, map[string]string{"customfield_400": "QA"})

	var raw struct {
		Key    string                     `json:"key"`
		Fields map[string]json.RawMessage `json:"fields"`
	}
	require.NoError(t, json.Unmarshal([]byte(issue.RawJSON), &raw))
	assert.Equal(t, "TEST-1", raw.Key)
	assert.JSONEq(t, `"Estimated work"`, string(raw.Fields["summary"]), "standard fields stay")
	assert.NotContains(t, issue.RawJSON, "customfield_")
	assert.NotContains(t, issue.RawJSON, `"acme-qa"`)
	assert.JSONEq(t, `{"QA":"Quinn","_people":{"QA":[{"id":"acme-qa","name":"Quinn"}]}}`, issue.CustomFieldsJSON)
}

// Stored custom field names that cannot be read fail the board too: syncing
// without them could rename stored keys to bare field ids.
func TestSync_FieldNamesReadErrorFailsTheBoard(t *testing.T) {
	database := openTestDB(t)
	seedTestBoard(t, database)
	_, err := database.Exec(`DROP TABLE jira_custom_fields`)
	require.NoError(t, err)
	srv, requested := customFieldSearchServer(t, nil)

	_, _ = NewSyncer(makeTestClient(t, srv.URL), database, NewUserMapper(nil, database), []int{42}, 1).
		Sync(context.Background())
	assert.Empty(t, requested(), "no issue search without the stored field names")
	issue, err := database.GetJiraIssue(1, "TEST-1")
	require.NoError(t, err)
	assert.Nil(t, issue)
}

// Jira may return expand=names per issue (issues[].names) instead of per
// page; either shape names the stored keys, the issue's own winning.
func TestSync_PerIssueNamesAreUsed(t *testing.T) {
	updated := time.Now().UTC().Add(-time.Hour).Format("2006-01-02T15:04:05.000-0700")
	mux := http.NewServeMux()
	mux.HandleFunc("/rest/api/3/search/jql", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issues": []map[string]any{{"id": "1001", "key": "TEST-1",
				"names": map[string]string{"customfield_1": "Severity", "customfield_2": "Issue name"},
				"fields": map[string]any{
					"summary":       "Estimated work",
					"issuetype":     map[string]any{"name": "Story"},
					"status":        map[string]any{"name": "In Progress", "statusCategory": map[string]any{"key": "indeterminate"}},
					"created":       updated,
					"updated":       updated,
					"customfield_1": "High",
					"customfield_2": "per issue",
					"customfield_3": "per page",
				}}},
			"names":  map[string]string{"customfield_2": "Page name", "customfield_3": "Page only"},
			"isLast": true,
		})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	database := openTestDB(t)
	seedTestBoard(t, database)
	_, err := NewSyncer(makeTestClient(t, srv.URL), database, NewUserMapper(nil, database), []int{42}, 1).
		Sync(context.Background())
	require.NoError(t, err)
	issue, err := database.GetJiraIssue(1, "TEST-1")
	require.NoError(t, err)
	require.NotNil(t, issue)
	assert.JSONEq(t, `{"Severity":"High","Issue name":"per issue","Page only":"per page"}`, issue.CustomFieldsJSON)
	assert.NotContains(t, issue.RawJSON, `"names"`, "the names map stays out of raw_json")
}

// A field the board maps to a role is requested by id on top of
// *navigable (a non-navigable field would otherwise not arrive), once.
func TestSync_SearchRequestsMappedFieldsByID(t *testing.T) {
	database := openTestDB(t)
	seedTestBoard(t, database)
	require.NoError(t, database.UpsertJiraBoardFieldMap(1, 42, []db.JiraBoardFieldMap{
		{FieldID: "customfield_10016", Role: "story_points"},
		{FieldID: "customfield_200", Role: "planned_end"},
	}))
	srv, queries := customFieldSearchServerNamed(t, map[string]any{"customfield_10016": 3}, nil)
	_, err := NewSyncer(makeTestClient(t, srv.URL), database, NewUserMapper(nil, database), []int{42}, 1).
		Sync(context.Background())
	require.NoError(t, err)
	qs := queries()
	require.NotEmpty(t, qs)
	got := strings.Split(qs[0].Get("fields"), ",")
	assert.Equal(t, "*navigable", got[0])
	assert.Subset(t, got, []string{"customfield_10016", "customfield_200", "-comment", "-worklog", "-attachment"})
	assert.Len(t, got, 6, "each mapped id once")
	assert.Equal(t, "names", qs[0].Get("expand"))
}
