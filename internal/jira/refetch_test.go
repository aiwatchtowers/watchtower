package jira

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/logcanary"
)

// refetchJQLRe matches the field refetch's search and captures its cursor.
var refetchJQLRe = regexp.MustCompile(`^project = ([A-Z][A-Z0-9_]*) AND id > (\d+) ORDER BY id ASC$`)

// refetchIssue is one issue the fake Jira serves to the refetch.
type refetchIssue struct {
	id     int64
	key    string
	custom map[string]any // customfield_* members
}

// refetchServer is a fake Jira search endpoint: the refetch's JQL is served
// pageSize issues of issues with an id above its cursor; the normal pass's
// incremental search gets an empty last page; every other endpoint answers
// {}. intercept, when it returns true, has answered a refetch request itself.
type refetchServer struct {
	srv *httptest.Server

	mu     sync.Mutex
	afters []int64 // the cursor of each refetch request, in order
	jqls   []string
}

func newRefetchServer(t *testing.T, issues []refetchIssue, names map[string]string, pageSize int,
	intercept func(w http.ResponseWriter, r *http.Request, after int64) bool,
) *refetchServer {
	t.Helper()
	fs := &refetchServer{}
	updated := "2026-11-30T10:00:00.000+0000"
	mux := http.NewServeMux()
	mux.HandleFunc("/rest/api/3/search/jql", func(w http.ResponseWriter, r *http.Request) {
		jql := r.URL.Query().Get("jql")
		m := refetchJQLRe.FindStringSubmatch(jql)
		w.Header().Set("Content-Type", "application/json")
		if m == nil { // the normal pass: nothing changed
			_ = json.NewEncoder(w).Encode(map[string]any{"issues": []any{}, "isLast": true})
			return
		}
		after, _ := strconv.ParseInt(m[2], 10, 64)
		fs.mu.Lock()
		fs.afters = append(fs.afters, after)
		fs.jqls = append(fs.jqls, jql)
		fs.mu.Unlock()
		if intercept != nil && intercept(w, r, after) {
			return
		}
		page := []map[string]any{}
		for _, is := range issues {
			if is.id <= after || !strings.HasPrefix(is.key, m[1]+"-") {
				continue
			}
			if len(page) == pageSize {
				break
			}
			fields := map[string]any{
				"summary":   "fresh summary",
				"issuetype": map[string]any{"name": "Story"},
				"status":    map[string]any{"name": "Done", "statusCategory": map[string]any{"key": "done"}},
				"priority":  map[string]any{"name": "Lowest"},
				"created":   updated,
				"updated":   updated,
			}
			for k, v := range is.custom {
				fields[k] = v
			}
			page = append(page, map[string]any{"id": strconv.FormatInt(is.id, 10), "key": is.key, "fields": fields})
		}
		body := map[string]any{"issues": page, "isLast": true}
		if names != nil {
			body["names"] = names
		}
		_ = json.NewEncoder(w).Encode(body)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	fs.srv = httptest.NewServer(mux)
	t.Cleanup(fs.srv.Close)
	return fs
}

// refetchAfters returns the cursors the refetch asked from, in order.
func (fs *refetchServer) refetchAfters() []int64 {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return append([]int64(nil), fs.afters...)
}

const refetchStoredUpdated = "2026-01-01T00:00:00Z"

// seedRefetchAccount stores issues of project ACME on selected board 42 of
// account 1 with role-keyed custom fields, as rows synced before every field
// was stored, and marks ACME's field refetch pending.
func seedRefetchAccount(t *testing.T, database *db.DB, keys map[string]int64) {
	t.Helper()
	require.NoError(t, database.UpsertJiraBoard(db.JiraBoard{
		AccountID: 1, ID: 42, Name: "Acme", ProjectKey: "ACME", BoardType: "scrum", IsSelected: true,
	}))
	for key, id := range keys {
		require.NoError(t, database.UpsertJiraIssue(db.JiraIssue{
			AccountID: 1, Key: key, ID: strconv.FormatInt(id, 10), ProjectKey: "ACME", BoardID: 42,
			Summary: "stored summary", Status: "Open", StatusCategory: "todo", Priority: "High",
			AssigneeAccountID: "acme-assignee",
			CreatedAt:         refetchStoredUpdated, UpdatedAt: refetchStoredUpdated, SyncedAt: refetchStoredUpdated,
			RawJSON: fmt.Sprintf(`{"id":"%d","key":"%s"}`, id, key), CustomFieldsJSON: `{"team":"Core"}`,
		}))
	}
	markRefetchPending(t, database, "ACME")
}

// markRefetchPending gives projectKey a synced state row with its field
// refetch pending, as 00213 leaves a row that existed before it.
func markRefetchPending(t *testing.T, database *db.DB, projectKey string) {
	t.Helper()
	require.NoError(t, database.UpdateJiraSyncState(1, projectKey, time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), 1))
	_, err := database.Exec(`UPDATE jira_sync_state SET fields_refetch_pending = 1 WHERE account_id = 1 AND project_key = ?`, projectKey)
	require.NoError(t, err)
}

func refetchState(t *testing.T, database *db.DB, projectKey string) *db.JiraSyncState {
	t.Helper()
	st, err := database.GetJiraSyncState(1, projectKey)
	require.NoError(t, err)
	require.NotNil(t, st)
	return st
}

func storedIssue(t *testing.T, database *db.DB, key string) *db.JiraIssue {
	t.Helper()
	is, err := database.GetJiraIssue(1, key)
	require.NoError(t, err)
	require.NotNil(t, is, key)
	return is
}

// threeAcmeIssues are ACME-1..3 (ids 10001..10003) with two custom fields.
var threeAcmeIssues = []refetchIssue{
	{id: 10001, key: "ACME-1", custom: map[string]any{"customfield_300": map[string]any{"value": "Core"}, "customfield_301": "note 1"}},
	{id: 10002, key: "ACME-2", custom: map[string]any{"customfield_300": map[string]any{"value": "Core"}, "customfield_301": "note 2"}},
	{id: 10003, key: "ACME-3", custom: map[string]any{"customfield_300": map[string]any{"value": "Core"}, "customfield_301": "note 3"}},
}

var acmeFieldNames = map[string]string{"customfield_300": "Team", "customfield_301": "Notes"}

var threeAcmeKeys = map[string]int64{"ACME-1": 10001, "ACME-2": 10002, "ACME-3": 10003}

// TestRefetch_RewritesStoredIssuesAndFinishes: one Sync walks ACME page by
// page from cursor 0, rewrites every stored issue's custom fields by name and
// its raw_json (standard fields only), and clears pending on the empty page.
func TestRefetch_RewritesStoredIssuesAndFinishes(t *testing.T) {
	database := openTestDB(t)
	seedRefetchAccount(t, database, threeAcmeKeys)
	fs := newRefetchServer(t, threeAcmeIssues, acmeFieldNames, 2, nil)

	_, err := quietSyncer(t, database, fs.srv.URL).Sync(context.Background())
	require.NoError(t, err)

	assert.Equal(t, []int64{0, 10002, 10003}, fs.refetchAfters())
	assert.Equal(t, "project = ACME AND id > 0 ORDER BY id ASC", fs.jqls[0])
	for i, key := range []string{"ACME-1", "ACME-2", "ACME-3"} {
		is := storedIssue(t, database, key)
		assert.JSONEq(t, fmt.Sprintf(`{"Team":"Core","Notes":"note %d"}`, i+1), is.CustomFieldsJSON)
		assert.NotContains(t, is.RawJSON, "customfield_", "raw_json holds the standard fields only")
	}
	st := refetchState(t, database, "ACME")
	assert.False(t, st.FieldsRefetchPending, "the empty page finishes the project")
	assert.Equal(t, int64(10003), st.FieldsRefetchAfterID)
}

// TestRefetch_ResumesFromCursorAfterStop: a pass stopped after page 1 (the
// host closes: the context is cancelled while page 2 is in flight) keeps
// page 1's last id; the next pass asks from it, never from 0, and finishes.
func TestRefetch_ResumesFromCursorAfterStop(t *testing.T) {
	database := openTestDB(t)
	seedRefetchAccount(t, database, threeAcmeKeys)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stopped atomic.Bool
	fs := newRefetchServer(t, threeAcmeIssues, acmeFieldNames, 2, func(_ http.ResponseWriter, r *http.Request, after int64) bool {
		if after == 10002 && stopped.CompareAndSwap(false, true) {
			cancel()
			<-r.Context().Done() // the client gives up on the request
			return true
		}
		return false
	})
	s := quietSyncer(t, database, fs.srv.URL)

	_, err := s.Sync(ctx)
	require.NoError(t, err, "a stopped refetch does not fail the sync")
	st := refetchState(t, database, "ACME")
	assert.True(t, st.FieldsRefetchPending)
	assert.Equal(t, int64(10002), st.FieldsRefetchAfterID)

	_, err = s.Sync(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []int64{0, 10002, 10002, 10003}, fs.refetchAfters(), "the second pass resumes at page 2")
	assert.False(t, refetchState(t, database, "ACME").FieldsRefetchPending)
	assert.JSONEq(t, `{"Team":"Core","Notes":"note 3"}`, storedIssue(t, database, "ACME-3").CustomFieldsJSON)
}

// failPage2 answers every refetch request for page 2 (after 10002) with
// status while failing is set.
func failPage2(status int, failing *atomic.Bool) func(http.ResponseWriter, *http.Request, int64) bool {
	return func(w http.ResponseWriter, _ *http.Request, after int64) bool {
		if after != 10002 || !failing.Load() {
			return false
		}
		if status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "0") // the client's retries do not wait
		}
		w.WriteHeader(status)
		return true
	}
}

// assertStopsAtPage2ThenResumes runs one Sync whose page 2 fails, checks the
// cursor stays at page 1's last id with the project pending and the sync
// succeeding, then a second Sync that resumes from page 2 and finishes.
func assertStopsAtPage2ThenResumes(t *testing.T, status int) {
	t.Helper()
	database := openTestDB(t)
	seedRefetchAccount(t, database, threeAcmeKeys)
	var failing atomic.Bool
	failing.Store(true)
	fs := newRefetchServer(t, threeAcmeIssues, acmeFieldNames, 2, failPage2(status, &failing))
	s := quietSyncer(t, database, fs.srv.URL)

	_, err := s.Sync(context.Background())
	require.NoError(t, err, "a failing refetch page does not fail the sync")
	st := refetchState(t, database, "ACME")
	assert.True(t, st.FieldsRefetchPending)
	assert.Equal(t, int64(10002), st.FieldsRefetchAfterID, "the cursor stays at page 1's last id")
	assert.JSONEq(t, `{"team":"Core"}`, storedIssue(t, database, "ACME-3").CustomFieldsJSON)

	failing.Store(false)
	before := len(fs.refetchAfters())
	_, err = s.Sync(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []int64{10002, 10003}, fs.refetchAfters()[before:], "the next pass resumes from the cursor")
	assert.False(t, refetchState(t, database, "ACME").FieldsRefetchPending)
}

func TestRefetch_429KeepsCursor(t *testing.T) {
	assertStopsAtPage2ThenResumes(t, http.StatusTooManyRequests)
}

func TestRefetch_5xxKeepsCursor(t *testing.T) {
	assertStopsAtPage2ThenResumes(t, http.StatusInternalServerError)
}

// TestRefetch_DBWriteErrorKeepsCursor: a page whose rewrite fails (a trigger
// aborts the update of ACME-3) stops the pass like a 5xx: the cursor stays at
// the last written page, the project stays pending, the error is logged and
// the sync does not fail.
func TestRefetch_DBWriteErrorKeepsCursor(t *testing.T) {
	database := openTestDB(t)
	seedRefetchAccount(t, database, threeAcmeKeys)
	_, err := database.Exec(`CREATE TEMP TRIGGER refetch_write_fails BEFORE UPDATE OF custom_fields_json ON jira_issues
		WHEN NEW.key = 'ACME-3' BEGIN SELECT RAISE(ABORT, 'disk on fire'); END`)
	require.NoError(t, err)
	fs := newRefetchServer(t, threeAcmeIssues, acmeFieldNames, 2, nil)
	s := quietSyncer(t, database, fs.srv.URL)
	var logs bytes.Buffer
	s.SetLogger(log.New(&logs, "", 0))

	_, err = s.Sync(context.Background())
	require.NoError(t, err)
	st := refetchState(t, database, "ACME")
	assert.True(t, st.FieldsRefetchPending)
	assert.Equal(t, int64(10002), st.FieldsRefetchAfterID, "the failed page is not passed")
	assert.Equal(t, []int64{0, 10002}, fs.refetchAfters(), "the pass stops at the failed page")
	assert.Regexp(t, `field refetch stopped for this pass \(resumes from its cursor\): database write failed \[`, logs.String(),
		"the refetch's own line logs the write error by class")
}

// pickerIssue is ACME-1 whose Reviewers picker names acme-p1 (Pat).
var pickerIssue = []refetchIssue{{id: 10001, key: "ACME-1", custom: map[string]any{
	"customfield_500": []map[string]any{{"accountId": "acme-p1", "displayName": "Pat"}},
}}}

func eraseAtlassian(t *testing.T, database *db.DB, plan db.AtlassianErasePlan) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, database.WithTx(func(tx *sql.Tx) error {
		return database.EraseAtlassianPeople(ctx, tx, 1, []string{"acme-p1"}, plan)
	}))
}

// TestRefetch_ThenPDREraseRemovesPickerPeople: picker people the refetch
// stores under the field's name are found and erased by the PDR erase.
func TestRefetch_ThenPDREraseRemovesPickerPeople(t *testing.T) {
	database := openTestDB(t)
	seedRefetchAccount(t, database, map[string]int64{"ACME-1": 10001})
	fs := newRefetchServer(t, pickerIssue, map[string]string{"customfield_500": "Reviewers"}, 100, nil)

	_, err := quietSyncer(t, database, fs.srv.URL).Sync(context.Background())
	require.NoError(t, err)
	assert.JSONEq(t, `{"Reviewers":"Pat","_people":{"Reviewers":[{"id":"acme-p1","name":"Pat"}]}}`,
		storedIssue(t, database, "ACME-1").CustomFieldsJSON)

	plan, err := database.PlanAtlassianErase(context.Background(), 1, []string{"acme-p1"})
	require.NoError(t, err)
	eraseAtlassian(t, database, plan)
	assert.NotContains(t, storedIssue(t, database, "ACME-1").CustomFieldsJSON, "Pat")
}

// TestRefetch_PDREraseCASMissRetries: an erase planned on the old value
// misses its compare-and-swap once the refetch rewrote the row; the next
// erase run sees the new value and removes the person.
func TestRefetch_PDREraseCASMissRetries(t *testing.T) {
	database := openTestDB(t)
	seedRefetchAccount(t, database, map[string]int64{"ACME-1": 10001})
	_, err := database.Exec(`UPDATE jira_issues SET custom_fields_json = ? WHERE account_id = 1 AND key = 'ACME-1'`,
		`{"reviewers":"Pat","_people":{"reviewers":[{"id":"acme-p1","name":"Pat"}]}}`)
	require.NoError(t, err)
	stale, err := database.PlanAtlassianErase(context.Background(), 1, []string{"acme-p1"})
	require.NoError(t, err)
	require.Len(t, stale.CustomFields, 1)

	fs := newRefetchServer(t, pickerIssue, map[string]string{"customfield_500": "Reviewers"}, 100, nil)
	_, err = quietSyncer(t, database, fs.srv.URL).Sync(context.Background())
	require.NoError(t, err)

	eraseAtlassian(t, database, stale)
	assert.Contains(t, storedIssue(t, database, "ACME-1").CustomFieldsJSON, "Pat", "the stale plan's CAS misses")

	plan, err := database.PlanAtlassianErase(context.Background(), 1, []string{"acme-p1"})
	require.NoError(t, err)
	eraseAtlassian(t, database, plan)
	assert.NotContains(t, storedIssue(t, database, "ACME-1").CustomFieldsJSON, "Pat", "the next run erases")
}

// TestRefetch_PageCapPerPass: at most refetchPagesPerPass pages per account
// per pass, shared across projects; the rest waits for the next pass.
func TestRefetch_PageCapPerPass(t *testing.T) {
	database := openTestDB(t)
	keys := map[string]int64{}
	var issues []refetchIssue
	for i := range 25 {
		id := int64(10001 + i)
		key := fmt.Sprintf("ACME-%d", i+1)
		keys[key] = id
		issues = append(issues, refetchIssue{id: id, key: key, custom: map[string]any{"customfield_301": key}})
	}
	seedRefetchAccount(t, database, keys)
	// A second pending project sorts after ACME and gets no page this pass.
	require.NoError(t, database.UpsertJiraBoard(db.JiraBoard{AccountID: 1, ID: 43, Name: "Zed", ProjectKey: "ZED", BoardType: "scrum", IsSelected: true}))
	markRefetchPending(t, database, "ZED")
	fs := newRefetchServer(t, issues, acmeFieldNames, 1, nil)

	_, err := quietSyncer(t, database, fs.srv.URL).Sync(context.Background())
	require.NoError(t, err)

	afters := fs.refetchAfters()
	assert.Len(t, afters, refetchPagesPerPass)
	assert.Equal(t, 20, refetchPagesPerPass)
	for _, jql := range fs.jqls {
		assert.True(t, strings.HasPrefix(jql, "project = ACME "), jql)
	}
	st := refetchState(t, database, "ACME")
	assert.True(t, st.FieldsRefetchPending)
	assert.Equal(t, int64(10020), st.FieldsRefetchAfterID)
	assert.True(t, refetchState(t, database, "ZED").FieldsRefetchPending)
}

// TestRefetch_NoInsertsNoWatermarkNoUpdatedAt: the refetch inserts no issue
// Jira returns that is not stored, and changes neither the watermark nor any
// column the automation events read (JiraIssueMarks), nor synced_at.
func TestRefetch_NoInsertsNoWatermarkNoUpdatedAt(t *testing.T) {
	database := openTestDB(t)
	seedRefetchAccount(t, database, map[string]int64{"ACME-1": 10001})
	issues := []refetchIssue{
		{id: 10001, key: "ACME-1", custom: map[string]any{"customfield_301": "note"}},
		{id: 10009, key: "ACME-9", custom: map[string]any{"customfield_301": "not stored"}},
	}
	fs := newRefetchServer(t, issues, acmeFieldNames, 100, nil)
	s := quietSyncer(t, database, fs.srv.URL)
	stateBefore := refetchState(t, database, "ACME")
	marksBefore, err := database.JiraIssueMarks()
	require.NoError(t, err)

	require.NoError(t, s.refetchFields(context.Background()))

	is := storedIssue(t, database, "ACME-1")
	assert.JSONEq(t, `{"Notes":"note"}`, is.CustomFieldsJSON)
	assert.Equal(t, refetchStoredUpdated, is.UpdatedAt)
	assert.Equal(t, refetchStoredUpdated, is.SyncedAt)
	assert.Equal(t, "stored summary", is.Summary)
	missing, err := database.GetJiraIssue(1, "ACME-9")
	require.NoError(t, err)
	assert.Nil(t, missing, "an issue that is not stored is not inserted")
	marksAfter, err := database.JiraIssueMarks()
	require.NoError(t, err)
	assert.Equal(t, marksBefore, marksAfter, "no automation event: the marks are unchanged")
	stateAfter := refetchState(t, database, "ACME")
	assert.Equal(t, stateBefore.LastSyncedAt, stateAfter.LastSyncedAt)
	assert.Equal(t, stateBefore.IssuesSynced, stateAfter.IssuesSynced)
	assert.False(t, stateAfter.FieldsRefetchPending)
}

// TestRefetch_NewProjectNotWalked: a project whose state row was written
// after the migration (not pending) is never refetched.
func TestRefetch_NewProjectNotWalked(t *testing.T) {
	database := openTestDB(t)
	require.NoError(t, database.UpsertJiraBoard(db.JiraBoard{AccountID: 1, ID: 42, Name: "Acme", ProjectKey: "ACME", BoardType: "scrum", IsSelected: true}))
	require.NoError(t, database.UpdateJiraSyncState(1, "ACME", time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), 0))
	fs := newRefetchServer(t, threeAcmeIssues, acmeFieldNames, 2, nil)

	_, err := quietSyncer(t, database, fs.srv.URL).Sync(context.Background())
	require.NoError(t, err)
	assert.Empty(t, fs.refetchAfters())
}

// TestRefetch_401IsAccountLost: a revoked grant during the refetch fails the
// sync with ErrAuthRevoked, like every other phase, and keeps the cursor.
func TestRefetch_401IsAccountLost(t *testing.T) {
	database := openTestDB(t)
	seedRefetchAccount(t, database, threeAcmeKeys)
	stubTokenEndpoint(t)
	fs := newRefetchServer(t, threeAcmeIssues, acmeFieldNames, 2, func(w http.ResponseWriter, _ *http.Request, _ int64) bool {
		w.WriteHeader(http.StatusUnauthorized)
		return true
	})
	s := NewSyncer(makeTestClient(t, fs.srv.URL), database, nil, nil, 1)
	s.SetLogger(log.New(io.Discard, "", 0))

	_, err := s.Sync(context.Background())
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrAuthRevoked), "got %v", err)
	st := refetchState(t, database, "ACME")
	assert.True(t, st.FieldsRefetchPending)
	assert.Zero(t, st.FieldsRefetchAfterID)
}

// seedZedProject adds pending project ZED (board 43) with stored ZED-1.
func seedZedProject(t *testing.T, database *db.DB) {
	t.Helper()
	require.NoError(t, database.UpsertJiraBoard(db.JiraBoard{AccountID: 1, ID: 43, Name: "Zed", ProjectKey: "ZED", BoardType: "scrum", IsSelected: true}))
	require.NoError(t, database.UpsertJiraIssue(db.JiraIssue{
		AccountID: 1, Key: "ZED-1", ID: "20001", ProjectKey: "ZED", BoardID: 43, Summary: "s",
		Status: "Open", StatusCategory: "todo", UpdatedAt: refetchStoredUpdated, CustomFieldsJSON: `{"team":"Core"}`,
	}))
	markRefetchPending(t, database, "ZED")
}

// acmeAnswers makes every ACME refetch search answer status with body; ZED
// is served normally.
func acmeAnswers(status int, body string) func(http.ResponseWriter, *http.Request, int64) bool {
	return func(w http.ResponseWriter, r *http.Request, _ int64) bool {
		if !strings.HasPrefix(r.URL.Query().Get("jql"), "project = ACME ") {
			return false
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
		return true
	}
}

// TestRefetch_PermanentErrorSkipsToNextProject: a project whose search Jira
// refuses for good (400, 403, a scope 401 that is not a lost account, or a
// 200 that does not decode) is given up — logged without the response body
// (FILES-01) and no longer pending — and the next pending project is still
// rewritten and finished in the same pass. A later pass never asks for the
// given-up project again.
func TestRefetch_PermanentErrorSkipsToNextProject(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"400", http.StatusBadRequest, `{"errorMessages":["Field ` + logcanary.Text("refetch.400") + ` does not exist"]}`},
		{"403", http.StatusForbidden, "no access " + logcanary.Text("refetch.403")},
		{"401 scope", http.StatusUnauthorized, "Unauthorized; scope does not match " + logcanary.Text("refetch.401")},
		{"200 undecodable", http.StatusOK, "<html>" + logcanary.Text("refetch.200") + "</html>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := openTestDB(t)
			seedRefetchAccount(t, database, threeAcmeKeys)
			seedZedProject(t, database)
			issues := append(append([]refetchIssue(nil), threeAcmeIssues...),
				refetchIssue{id: 20001, key: "ZED-1", custom: map[string]any{"customfield_301": "zed note"}})
			fs := newRefetchServer(t, issues, acmeFieldNames, 2, acmeAnswers(tc.status, tc.body))
			sink := logcanary.Capture(t)
			s := quietSyncer(t, database, fs.srv.URL)
			s.SetLogger(sink.Logger())

			_, err := s.Sync(context.Background())
			require.NoError(t, err)

			acme := refetchState(t, database, "ACME")
			assert.False(t, acme.FieldsRefetchPending, "the failing project is given up")
			assert.Zero(t, acme.FieldsRefetchAfterID)
			assert.JSONEq(t, `{"team":"Core"}`, storedIssue(t, database, "ACME-1").CustomFieldsJSON, "its issues keep their stored fields")
			assert.False(t, refetchState(t, database, "ZED").FieldsRefetchPending, "the next project is walked in the same pass")
			assert.JSONEq(t, `{"Notes":"zed note"}`, storedIssue(t, database, "ZED-1").CustomFieldsJSON)
			assert.Contains(t, sink.String(), "field refetch: giving up on project ACME")
			sink.AssertClean(t)

			before := len(fs.refetchAfters())
			_, err = s.Sync(context.Background())
			require.NoError(t, err)
			assert.Len(t, fs.refetchAfters(), before, "a later pass does not ask for the given-up project again")
		})
	}
}

// TestRefetch_MalformedPageGivesUp: a page the refetch cannot trust — a 200
// without an issues list, an issue with a non-numeric id, a page that does
// not move past the cursor — gives the project up (no longer pending, cursor
// at the last good page) and the next project is still walked; an empty
// issues list is the end and finishes the project.
func TestRefetch_MalformedPageGivesUp(t *testing.T) {
	acmePage := func(issues string) func(http.ResponseWriter, *http.Request, int64) bool {
		return func(w http.ResponseWriter, r *http.Request, _ int64) bool {
			if !strings.HasPrefix(r.URL.Query().Get("jql"), "project = ACME ") {
				return false
			}
			_, _ = w.Write([]byte(`{"isLast":true` + issues + `}`))
			return true
		}
	}
	stuck := `,"issues":[{"id":"10001","key":"ACME-1","fields":{"summary":"s","customfield_301":"note 1"}}]`
	for _, tc := range []struct {
		name      string
		intercept func(http.ResponseWriter, *http.Request, int64) bool
		after     int64
		finished  bool // the project ends cleanly instead of being given up
		log       string
	}{
		{name: "200 without issues", intercept: acmePage(""), log: "has no issues list"},
		{name: "empty issues list", intercept: acmePage(`,"issues":[]`), finished: true},
		{name: "non-numeric id", intercept: acmePage(`,"issues":[{"id":"x1","key":"ACME-1","fields":{"summary":"s"}}]`), log: "non-numeric id"},
		{name: "page does not advance", intercept: acmePage(stuck), after: 10001, log: "did not move past it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := openTestDB(t)
			seedRefetchAccount(t, database, threeAcmeKeys)
			seedZedProject(t, database)
			issues := []refetchIssue{{id: 20001, key: "ZED-1", custom: map[string]any{"customfield_301": "zed note"}}}
			fs := newRefetchServer(t, issues, acmeFieldNames, 2, tc.intercept)
			sink := logcanary.Capture(t)
			s := quietSyncer(t, database, fs.srv.URL)
			s.SetLogger(sink.Logger())

			_, err := s.Sync(context.Background())
			require.NoError(t, err)

			acme := refetchState(t, database, "ACME")
			assert.False(t, acme.FieldsRefetchPending)
			assert.Equal(t, tc.after, acme.FieldsRefetchAfterID)
			assert.JSONEq(t, `{"team":"Core"}`, storedIssue(t, database, "ACME-2").CustomFieldsJSON, "issues past the cursor keep their stored fields")
			assert.False(t, refetchState(t, database, "ZED").FieldsRefetchPending, "the next project is walked in the same pass")
			assert.JSONEq(t, `{"Notes":"zed note"}`, storedIssue(t, database, "ZED-1").CustomFieldsJSON)
			if tc.finished {
				assert.NotContains(t, sink.String(), "giving up")
			} else {
				assert.Contains(t, sink.String(), "field refetch: giving up on project ACME")
				assert.Contains(t, sink.String(), tc.log)
			}
		})
	}
}

// TestRefetch_StopLineCarriesNoBody: a rate limit that outlasts the client's
// retries stops the pass, and the refetch's log line names it without the
// response body (FILES-01).
func TestRefetch_StopLineCarriesNoBody(t *testing.T) {
	database := openTestDB(t)
	seedRefetchAccount(t, database, threeAcmeKeys)
	fs := newRefetchServer(t, threeAcmeIssues, acmeFieldNames, 2, func(w http.ResponseWriter, _ *http.Request, _ int64) bool {
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte("slow down " + logcanary.Text("refetch.429")))
		return true
	})
	sink := logcanary.Capture(t)
	s := quietSyncer(t, database, fs.srv.URL)
	s.SetLogger(sink.Logger())

	_, err := s.Sync(context.Background())
	require.NoError(t, err)
	assert.Contains(t, sink.String(), "field refetch stopped for this pass (resumes from its cursor)")
	assert.Contains(t, sink.String(), "status 429")
	sink.AssertClean(t)
	assert.True(t, refetchState(t, database, "ACME").FieldsRefetchPending, "a rate limit is not a give-up")
}

// TestRefetch_TransientFailuresKeepPending: a failure that may pass later
// stops the pass with the project pending and its cursor kept — a 408, a 200
// cut off mid-transfer (not "undecodable"), a 401 for an API token replaced
// while the request was out, a token refresh the endpoint fails — and the
// refetch's stop line carries no body text, the token endpoint's included
// (FILES-01).
func TestRefetch_TransientFailuresKeepPending(t *testing.T) {
	oauth := func(t *testing.T, url string) *Client { return makeTestClient(t, url) }
	for _, tc := range []struct {
		name      string
		client    func(t *testing.T, url string) *Client
		intercept func(t *testing.T, w http.ResponseWriter, store **TokenStore)
		tokenBody string // a failing token endpoint's body, when set
		class     string
	}{
		{name: "408", client: oauth, class: "status 408", intercept: func(_ *testing.T, w http.ResponseWriter, _ **TokenStore) {
			w.WriteHeader(http.StatusRequestTimeout)
			_, _ = w.Write([]byte("timeout " + logcanary.Text("refetch.408")))
		}},
		{name: "200 cut off", client: oauth, class: "request failed", intercept: func(_ *testing.T, w http.ResponseWriter, _ **TokenStore) {
			w.Header().Set("Content-Length", "100000")
			_, _ = w.Write([]byte(`{"issues":[{"id":"10001","key":"ACME-1"`))
		}},
		{name: "token refresh fails", client: oauth, class: "request failed",
			tokenBody: `{"error":"server_error","detail":"` + logcanary.Text("refetch.token") + `"}`,
			intercept: func(_ *testing.T, w http.ResponseWriter, _ **TokenStore) {
				w.WriteHeader(http.StatusUnauthorized)
			}},
		{name: "API token changed", class: "API token changed mid-request",
			intercept: func(t *testing.T, w http.ResponseWriter, store **TokenStore) {
				next := testCreds(false)
				next.Token = "ATATT-replaced-token" // leak-check:allow
				require.NoError(t, (*store).SaveAPIToken(next))
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte("bad token " + logcanary.Text("refetch.apitoken")))
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := openTestDB(t)
			seedRefetchAccount(t, database, threeAcmeKeys)
			var store *TokenStore
			var hits atomic.Int32
			fs := newRefetchServer(t, threeAcmeIssues, acmeFieldNames, 2, func(w http.ResponseWriter, _ *http.Request, _ int64) bool {
				if hits.Add(1) == 1 {
					tc.intercept(t, w, &store)
					return true
				}
				return false
			})
			if tc.tokenBody != "" {
				tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(tc.tokenBody))
				}))
				t.Cleanup(tokenSrv.Close)
				prev := jiraTokenEndpoint
				jiraTokenEndpoint = tokenSrv.URL
				t.Cleanup(func() { jiraTokenEndpoint = prev })
			}
			var client *Client
			if tc.client != nil {
				client = tc.client(t, fs.srv.URL)
			} else {
				client, store = newTestAPITokenClient(t, "http://gateway.invalid", fs.srv.URL, testCreds(false))
			}
			sink := logcanary.Capture(t)
			s := NewSyncer(client, database, nil, nil, 1)
			s.SetLogger(sink.Logger())

			_, err := s.Sync(context.Background())
			require.NoError(t, err)
			st := refetchState(t, database, "ACME")
			assert.True(t, st.FieldsRefetchPending, "a transient failure is not a give-up")
			assert.Zero(t, st.FieldsRefetchAfterID)
			assert.Contains(t, sink.String(), "field refetch stopped for this pass (resumes from its cursor): "+tc.class+" [")
			sink.AssertClean(t)
		})
	}
}
