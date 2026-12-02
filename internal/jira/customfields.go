package jira

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"watchtower/internal/db"
)

// maxCustomFieldValueLen caps one stored custom field value, in characters
// (runes), so a long text field cannot flood get_jira_issue or the chat
// context. A longer value is cut at a rune boundary and ends with "…".
const maxCustomFieldValueLen = 2000

// buildCustomFields turns an issue's customfield_* values into the
// custom_fields_json shape: every non-empty value as readable text under the
// field's name. The name comes from names (the search page's expand=names
// map), then fallback (jira_custom_fields.name), then the field id. Keys are
// decided over every field in values, empty ones included, in id order (the
// numeric part compared as a number): a field whose name is already taken is
// keyed "Name (customfield_N)", suffixed again with its id until the key is
// free, so no field overwrites another and keys stay stable across syncs
// whether or not a same-name partner has a value. Only non-empty values are
// stored. A user picker's people with an account id
// go to people under the same key (the db.CustomFieldPeopleKey entry), and its
// value is then their names, which is what the Personal Data Reporting erase
// rebuilds. ADF values are flattened to plain text; values are capped at
// maxCustomFieldValueLen.
func buildCustomFields(values map[string]json.RawMessage, names map[string]string, fallback map[string]string) (fields map[string]any, people map[string][]db.CustomFieldPerson) {
	fields = make(map[string]any)
	people = make(map[string][]db.CustomFieldPerson)
	used := map[string]bool{db.CustomFieldPeopleKey: true}

	ids := make([]string, 0, len(values))
	for id := range values {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, compareFieldIDs)

	for _, id := range ids {
		// Every field in the payload claims its key, empty ones included, so
		// a field's key does not change when a same-name partner is empty.
		key := customFieldName(id, names, fallback)
		for used[key] {
			key += " (" + id + ")"
		}
		used[key] = true

		var val any
		if err := json.Unmarshal(values[id], &val); err != nil || val == nil {
			continue
		}
		display, picked := customFieldValue(val)
		if display != "" {
			fields[key] = capCustomFieldValue(display)
		}
		if len(picked) > 0 {
			people[key] = picked
		}
	}
	return fields, people
}

// customFieldValue returns a decoded value's readable text and, for a user
// picker, the people it names with an account id. A picker whose people all
// lack an id (deactivated accounts) keeps its display names and no people; in
// a picker where some have an id, the value is only those people's names
// (what the Personal Data Reporting erase rebuilds), so a user without an id
// is dropped from it.
func customFieldValue(val any) (string, []db.CustomFieldPerson) {
	if obj, ok := val.(map[string]any); ok && obj["type"] == "doc" {
		return strings.TrimSpace(extractADFText(obj)), nil
	}
	if picked := customFieldUsers(val); len(picked) > 0 {
		return customFieldPeopleNames(picked), picked
	}
	return strings.TrimSpace(extractDisplayValue(val)), nil
}

// customFieldName is the field's name from names, then fallback, then its id.
func customFieldName(id string, names, fallback map[string]string) string {
	if n := strings.TrimSpace(names[id]); n != "" {
		return n
	}
	if n := strings.TrimSpace(fallback[id]); n != "" {
		return n
	}
	return id
}

// compareFieldIDs orders customfield_N ids by N as a number; ids without a
// numeric suffix sort after them, by text.
func compareFieldIDs(a, b string) int {
	na, aok := fieldIDNumber(a)
	nb, bok := fieldIDNumber(b)
	switch {
	case aok && bok && na != nb:
		if na < nb {
			return -1
		}
		return 1
	case aok && !bok:
		return -1
	case !aok && bok:
		return 1
	}
	return strings.Compare(a, b)
}

func fieldIDNumber(id string) (uint64, bool) {
	n, err := strconv.ParseUint(strings.TrimPrefix(id, "customfield_"), 10, 64)
	return n, err == nil
}

// capCustomFieldValue cuts s to maxCustomFieldValueLen runes plus "…".
func capCustomFieldValue(s string) string {
	if utf8.RuneCountInString(s) <= maxCustomFieldValueLen {
		return s
	}
	n := 0
	for i := range s {
		if n == maxCustomFieldValueLen {
			return s[:i] + "…"
		}
		n++
	}
	return s
}
