package jira

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// rawValues encodes each value as the API's raw JSON.
func rawValues(t *testing.T, in map[string]any) map[string]json.RawMessage {
	t.Helper()
	out := make(map[string]json.RawMessage, len(in))
	for k, v := range in {
		if s, ok := v.(json.RawMessage); ok {
			out[k] = s
			continue
		}
		b, err := json.Marshal(v)
		require.NoError(t, err)
		out[k] = b
	}
	return out
}

func TestBuildCustomFields_StoresEveryNonEmptyFieldByName(t *testing.T) {
	values := rawValues(t, map[string]any{
		"customfield_1": map[string]any{"value": "Core"},
		"customfield_2": 3.5,
		"customfield_3": "free text",
		"customfield_4": []any{map[string]any{"value": "iOS"}, map[string]any{"value": "Mac"}},
		"customfield_5": "2026-12-24",
	})
	names := map[string]string{
		"customfield_1": "Team", "customfield_2": "Estimate", "customfield_3": "Notes",
		"customfield_4": "Platforms", "customfield_5": "Launch date",
	}
	fields, people := buildCustomFields(values, names, nil)
	assert.Equal(t, map[string]any{
		"Team": "Core", "Estimate": "3.5", "Notes": "free text",
		"Platforms": "iOS, Mac", "Launch date": "2026-12-24",
	}, fields)
	assert.Empty(t, people)
}

func TestBuildCustomFields_SkipsEmpty(t *testing.T) {
	values := map[string]json.RawMessage{
		"customfield_1": json.RawMessage(`null`),
		"customfield_2": json.RawMessage(`""`),
		"customfield_3": json.RawMessage(`[]`),
		"customfield_4": json.RawMessage(`{}`),
		"customfield_5": json.RawMessage(`{"type":"doc","version":1,"content":[]}`),
		"customfield_6": json.RawMessage(`{"type":"doc","content":[{"type":"paragraph","content":[]}]}`),
		"customfield_7": json.RawMessage(`"   "`),
	}
	fields, people := buildCustomFields(values, map[string]string{"customfield_1": "A", "customfield_5": "B"}, nil)
	assert.Empty(t, fields)
	assert.Empty(t, people)
}

func TestBuildCustomFields_NameFallbacks(t *testing.T) {
	values := rawValues(t, map[string]any{
		"customfield_1": "from page",
		"customfield_2": "from table",
		"customfield_3": "bare id",
		"customfield_4": "empty page name",
	})
	fields, _ := buildCustomFields(values,
		map[string]string{"customfield_1": "Page name", "customfield_4": ""},
		map[string]string{"customfield_1": "Stale name", "customfield_2": "Table name"})
	assert.Equal(t, map[string]any{
		"Page name":     "from page",
		"Table name":    "from table",
		"customfield_3": "bare id",
		"customfield_4": "empty page name",
	}, fields)

	// A response without names at all: the table, then the id.
	fields, _ = buildCustomFields(values, nil, map[string]string{"customfield_1": "Stored"})
	assert.Equal(t, "from page", fields["Stored"])
	assert.Equal(t, "from table", fields["customfield_2"])
	for k := range fields {
		assert.NotEmpty(t, k)
	}
}

func TestBuildCustomFields_SameNameCollision(t *testing.T) {
	values := rawValues(t, map[string]any{
		"customfield_10010": "Platform",
		"customfield_9":     "Core",
		"customfield_100":   "Infra",
	})
	names := map[string]string{"customfield_10010": "Team", "customfield_9": "Team", "customfield_100": "Team"}
	fields, _ := buildCustomFields(values, names, nil)
	assert.Equal(t, map[string]any{
		"Team":                     "Core",
		"Team (customfield_100)":   "Infra",
		"Team (customfield_10010)": "Platform",
	}, fields)

	// A field named like the reserved people key never overwrites it.
	values = rawValues(t, map[string]any{"customfield_1": "x"})
	fields, _ = buildCustomFields(values, map[string]string{"customfield_1": db.CustomFieldPeopleKey}, nil)
	assert.Equal(t, map[string]any{db.CustomFieldPeopleKey + " (customfield_1)": "x"}, fields)
}

func TestBuildCustomFields_CapsLongValues(t *testing.T) {
	long := strings.Repeat("ж", 2500)
	fields, _ := buildCustomFields(rawValues(t, map[string]any{"customfield_1": long}),
		map[string]string{"customfield_1": "Notes"}, nil)
	got, ok := fields["Notes"].(string)
	require.True(t, ok)
	assert.True(t, utf8.ValidString(got))
	assert.Equal(t, maxCustomFieldValueLen+1, utf8.RuneCountInString(got))
	assert.Equal(t, strings.Repeat("ж", maxCustomFieldValueLen)+"…", got)

	exact := strings.Repeat("a", maxCustomFieldValueLen)
	fields, _ = buildCustomFields(rawValues(t, map[string]any{"customfield_1": exact}),
		map[string]string{"customfield_1": "Notes"}, nil)
	assert.Equal(t, exact, fields["Notes"], "a value at the cap is kept whole")
}

func TestBuildCustomFields_FlattensADF(t *testing.T) {
	adf := json.RawMessage(`{"type":"doc","version":1,"content":[
		{"type":"paragraph","content":[{"type":"text","text":"Steps"},{"type":"text","text":"to reproduce"}]}]}`)
	fields, _ := buildCustomFields(map[string]json.RawMessage{"customfield_1": adf},
		map[string]string{"customfield_1": "Acceptance"}, nil)
	assert.Equal(t, map[string]any{"Acceptance": "Steps to reproduce"}, fields)
}

func TestBuildCustomFields_PickerKeepsPeopleUnderFieldKey(t *testing.T) {
	values := rawValues(t, map[string]any{
		"customfield_400": map[string]any{"accountId": "acme-qa", "displayName": "Quinn"},
		"customfield_401": []any{
			map[string]any{"accountId": "acme-r1", "displayName": "Ann"},
			map[string]any{"accountId": "acme-r2"},
		},
	})
	fields, people := buildCustomFields(values, map[string]string{"customfield_400": "QA", "customfield_401": "Reviewers"}, nil)
	assert.Equal(t, map[string]any{"QA": "Quinn", "Reviewers": "Ann"}, fields)
	assert.Equal(t, map[string][]db.CustomFieldPerson{
		"QA":        {{ID: "acme-qa", Name: "Quinn"}},
		"Reviewers": {{ID: "acme-r1", Name: "Ann"}, {ID: "acme-r2", Name: ""}},
	}, people)
}

func TestBuildCustomFields_PickerWithoutAccountIDs(t *testing.T) {
	values := rawValues(t, map[string]any{
		"customfield_401": []any{
			map[string]any{"displayName": "Former A", "active": false},
			map[string]any{"displayName": "Former B", "active": false},
		},
	})
	fields, people := buildCustomFields(values, map[string]string{"customfield_401": "Reviewers"}, nil)
	assert.Equal(t, map[string]any{"Reviewers": "Former A, Former B"}, fields)
	assert.Empty(t, people)
}

// Keys are decided over every field in the payload: an empty same-name
// partner with a lower id still holds the bare name, so the other field's
// key does not change when the partner fills in.
func TestBuildCustomFields_CollisionCountsEmptyFields(t *testing.T) {
	names := map[string]string{"customfield_9": "Team", "customfield_10010": "Team"}
	empty := map[string]json.RawMessage{
		"customfield_9":     json.RawMessage(`null`),
		"customfield_10010": json.RawMessage(`"Platform"`),
	}
	fields, _ := buildCustomFields(empty, names, nil)
	assert.Equal(t, map[string]any{"Team (customfield_10010)": "Platform"}, fields)

	filled := map[string]json.RawMessage{
		"customfield_9":     json.RawMessage(`"Core"`),
		"customfield_10010": json.RawMessage(`"Platform"`),
	}
	fields, _ = buildCustomFields(filled, names, nil)
	assert.Equal(t, map[string]any{"Team": "Core", "Team (customfield_10010)": "Platform"}, fields)
}

// A suffixed key a real field already holds is suffixed again, so no field
// overwrites another and each picker keeps its own people.
func TestBuildCustomFields_SuffixedKeyTakenIsSuffixedAgain(t *testing.T) {
	values := rawValues(t, map[string]any{
		"customfield_1": "Core",
		"customfield_2": "literal",
		"customfield_3": map[string]any{"accountId": "acme-o1", "displayName": "Ann"},
	})
	names := map[string]string{
		"customfield_1": "Team", "customfield_2": "Team (customfield_3)", "customfield_3": "Team",
	}
	fields, people := buildCustomFields(values, names, nil)
	assert.Equal(t, map[string]any{
		"Team":                                 "Core",
		"Team (customfield_3)":                 "literal",
		"Team (customfield_3) (customfield_3)": "Ann",
	}, fields)
	assert.Equal(t, map[string][]db.CustomFieldPerson{
		"Team (customfield_3) (customfield_3)": {{ID: "acme-o1", Name: "Ann"}},
	}, people)
}

// In a picker where some users carry an account id, the value names only
// them (what the erase rebuilds); a user without an id is dropped.
func TestBuildCustomFields_MixedPickerKeepsOnlyUsersWithIDs(t *testing.T) {
	values := rawValues(t, map[string]any{
		"customfield_401": []any{
			map[string]any{"accountId": "acme-r1", "displayName": "Ann"},
			map[string]any{"displayName": "Former user", "active": false},
		},
	})
	fields, people := buildCustomFields(values, map[string]string{"customfield_401": "Reviewers"}, nil)
	assert.Equal(t, map[string]any{"Reviewers": "Ann"}, fields)
	assert.Equal(t, map[string][]db.CustomFieldPerson{"Reviewers": {{ID: "acme-r1", Name: "Ann"}}}, people)
}

// A blank per-issue name never replaces the page's name for the field, so
// the stored key does not flip between syncs; a non-blank one wins.
func TestCustomFieldsJSON_BlankPerIssueNameKeepsPageName(t *testing.T) {
	issue := Issue{
		CustomFields: map[string]json.RawMessage{
			"customfield_300": json.RawMessage(`"core"`),
			"customfield_301": json.RawMessage(`"note"`),
		},
		Names: map[string]string{"customfield_300": "  ", "customfield_301": "Notes (issue)"},
	}
	page := map[string]string{"customfield_300": "Team", "customfield_301": "Notes"}
	assert.JSONEq(t, `{"Team":"core","Notes (issue)":"note"}`, CustomFieldsJSON(issue, page, nil))
}
