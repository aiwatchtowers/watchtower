package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

func targetsRegistry(t *testing.T, d *db.DB) *Registry {
	t.Helper()
	reg := New(d)
	require.NoError(t, reg.Register(NewListTargets()))
	require.NoError(t, reg.Register(NewGetTarget()))
	return reg
}

func seedTarget(t *testing.T, d *db.DB, text, status string) int {
	t.Helper()
	id, err := d.CreateTarget(db.Target{Text: text, Intent: "x", Level: "week", Status: status, Priority: "high", Ownership: "mine", SourceType: "manual"})
	require.NoError(t, err)
	return int(id)
}

// list_targets filters by status: a matching target is returned, a non-matching
// one excluded.
func TestListTargets_FiltersByStatus(t *testing.T) {
	d := openDB(t)
	seedTarget(t, d, "Ship MCP server", "todo")
	seedTarget(t, d, "Unrelated in-progress item", "in_progress")

	got := callReadString(t, targetsRegistry(t, d), "list_targets", `{"status":"todo"}`)
	assert.Contains(t, got, "Ship MCP server")
	assert.NotContains(t, got, "Unrelated in-progress item", "status filter must exclude the in_progress target")
}

// Filtering by status=done returns done targets — GetTargets hides done rows
// unless IncludeDone is set, so a naive filter would return nothing.
func TestListTargets_ByDoneStatus(t *testing.T) {
	d := openDB(t)
	seedTarget(t, d, "Finished work", "done")

	got := callReadString(t, targetsRegistry(t, d), "list_targets", `{"status":"done"}`)
	assert.Contains(t, got, "Finished work")
}

// An empty result is a JSON array, not an error.
func TestListTargets_EmptyIsNotError(t *testing.T) {
	got := callReadString(t, targetsRegistry(t, openDB(t)), "list_targets", `{"status":"done"}`)
	assert.Equal(t, "[]", got)
}

// listRows is list_targets' answer under b as the agent reads it: JSON objects.
func listRows(t *testing.T, reg *Registry, b Binding, args string) []map[string]any {
	t.Helper()
	res, err := reg.CallRead(context.Background(), "list_targets", json.RawMessage(args), b)
	require.NoError(t, err)
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	var out []map[string]any
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

func TestListTargets_BriefRow(t *testing.T) {
	d := openDB(t)
	whole, long := strings.Repeat("я", 60), strings.Repeat("ж", 61)
	parent, err := d.CreateTarget(db.Target{Text: whole, Intent: "x", Status: "todo", Priority: "low", Ownership: "mine", SourceType: "manual"})
	require.NoError(t, err)
	child, err := d.CreateTarget(db.Target{Text: long, Intent: "x", Status: "in_progress", Priority: "high", Ownership: "mine",
		SourceType: "manual", DueDate: "2027-01-02T10:00", ParentID: sql.NullInt64{Int64: parent, Valid: true}})
	require.NoError(t, err)

	assert.ElementsMatch(t, []map[string]any{
		{"id": float64(parent), "text": whole, "status": "todo", "priority": "low"},
		{"id": float64(child), "text": strings.Repeat("ж", 59) + "…", "parent_id": float64(parent), "status": "in_progress",
			"priority": "high", "due_date": "2027-01-02T10:00"},
	}, listRows(t, targetsRegistry(t, d), Binding{}, `{"brief":true}`))
}

func TestListTargets_BriefKeepsFiltersAndScope(t *testing.T) {
	d := openDB(t)
	reg := targetsRegistry(t, d)
	wb := seedWorkbench(t, d, "acme")
	for _, bench := range []int64{0, wb} {
		for _, priority := range []string{"low", "high", "medium", "high"} {
			_, err := d.CreateTarget(db.Target{Text: "Offer letter", Status: "todo", Priority: priority, Ownership: "mine",
				SourceType: "manual", WorkbenchID: sql.NullInt64{Int64: bench, Valid: bench != 0}})
			require.NoError(t, err)
		}
	}
	ids := func(rows []map[string]any, key string) []any {
		out := []any{}
		for _, row := range rows {
			out = append(out, row[key])
		}
		return out
	}
	personal, bench := Binding{}, Binding{Surface: WorkbenchSurface, WorkbenchID: wb}
	for _, tc := range []struct {
		name, filter string
		b            Binding
		n            int
	}{
		{"personal", ``, personal, 4},
		{"workbench", ``, bench, 4},
		{"personal by priority", `"priority":"high",`, personal, 2},
		{"workbench by priority", `"priority":"high",`, bench, 2},
	} {
		full := ids(listRows(t, reg, tc.b, `{`+tc.filter+`"limit":200}`), "ID")
		require.Len(t, full, tc.n, tc.name)
		assert.Equal(t, full, ids(listRows(t, reg, tc.b, `{`+tc.filter+`"limit":200,"brief":true}`), "id"), tc.name)
	}
	assert.Equal(t, "[]", callReadString(t, reg, "list_targets", `{"brief":true,"status":"blocked"}`))
}

func TestGetTarget_ReturnsTarget(t *testing.T) {
	d := openDB(t)
	id := seedTarget(t, d, "Ship MCP server", "todo")

	got := callReadString(t, targetsRegistry(t, d), "get_target", `{"id":`+strconv.Itoa(id)+`}`)
	assert.Contains(t, got, "Ship MCP server")
}

// A missing target is a friendly not-found error, not a raw sql error.
func TestGetTarget_NotFound(t *testing.T) {
	_, err := targetsRegistry(t, openDB(t)).CallRead(context.Background(), "get_target", json.RawMessage(`{"id":999}`), Binding{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no target with id 999")
	assert.NotContains(t, err.Error(), "sql: no rows")
}

func TestListTargets_RejectsInvalidEnums(t *testing.T) {
	reg := targetsRegistry(t, openDB(t))
	cases := []struct{ field, value, wantAllowed string }{
		{"status", "in-progress", "todo|in_progress|in_review|blocked|done|dismissed|snoozed"},
		{"priority", "urgent", "high|medium|low"},
		{"level", "year", "quarter|month|week|day|custom"},
		{"ownership", "theirs", "mine|delegated|watching"},
	}
	for _, c := range cases {
		_, err := reg.CallRead(context.Background(), "list_targets", json.RawMessage(`{"`+c.field+`":"`+c.value+`"}`), Binding{})
		var verr *ValidationError
		require.ErrorAs(t, err, &verr, "%s=%s", c.field, c.value)
		assert.Contains(t, verr.Msg, c.value)
		assert.Contains(t, verr.Msg, c.wantAllowed)
	}
}

func TestGetTarget_ImageDescription(t *testing.T) {
	d := openDB(t)
	wb := seedWorkbench(t, d, "acme")
	res, err := d.Exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id)
		VALUES ('Fix login', 'custom', 'project', '2026-09-29', '2026-09-29', 'chat', ?)`, wb)
	require.NoError(t, err)
	tid, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO project_target_images (project_id, target_id, file_name, mime, size, sha256, path)
		VALUES (?, ?, 'shot.png', 'image/png', 3, 'aa', '/ws/project_files/1/aa.png')`, wb, tid)
	require.NoError(t, err)

	imageOf := func() map[string]any {
		res, err := targetsRegistry(t, d).CallRead(context.Background(), "get_target",
			json.RawMessage(`{"id":`+strconv.FormatInt(tid, 10)+`}`), Binding{Surface: "project", WorkbenchID: wb})
		require.NoError(t, err)
		raw, err := json.Marshal(res)
		require.NoError(t, err)
		var out struct {
			Images []map[string]any `json:"images"`
		}
		require.NoError(t, json.Unmarshal(raw, &out))
		require.Len(t, out.Images, 1)
		return out.Images[0]
	}
	assert.NotContains(t, imageOf(), "description", "absent while the image is pending")

	_, err = d.Exec(`UPDATE media_items SET status = 'ok', title = 'Login screen', body = 'two fields' WHERE target_image_id IS NOT NULL`)
	require.NoError(t, err)
	assert.Equal(t, "Login screen — two fields", imageOf()["description"])
}
