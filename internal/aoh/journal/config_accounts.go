package journal

import (
	"slices"
	"strings"
)

// ErrAccountRefGone is what a MapConfigAccounts fn answers for an account
// gone here: the reference is removed from the JSON array holding it, and
// a column holding it ends the row (the caller drops it).
var ErrAccountRefGone = errAccountGone

// KeyNamesAccount says whether table's natural key carries an account
// reference: a key column that is the account id, a namespaced Slack id (as
// a column or embedded), one an account rule reads, or one remapped through
// an account-bearing rule (a CalDAV/ICS id). Such a key differs between the
// hosts, so a row's key here is known only once its account is mapped; a
// key that names none is the same text on both. A table Tables does not
// know has no key and reports false.
func KeyNamesAccount(table string) bool {
	spec, ok := Tables[table]
	if !ok {
		return false
	}
	a := spec.Account
	if a == nil {
		a = &AccountRef{}
	}
	for _, c := range spec.NaturalKey {
		if strings.HasPrefix(c, "@") {
			continue // a computed key (@automation_key) names no account
		}
		if a.IDColumn == c || slices.Contains(a.NamespacedColumns, c) || a.Rules[c] != "" {
			return true
		}
		for _, kc := range a.ByKind {
			if kc == c {
				return true
			}
		}
		for _, e := range a.NamespacedEmbedded {
			if col, _, _ := strings.Cut(e, ":"); col == c {
				return true
			}
		}
		if p := spec.Remap[c]; p == "@calendar_id" || p == "@media_parent" || p == "@agent_action_context" {
			return true
		}
	}
	return false
}

// MapConfigAccounts passes the account references of one row of a
// Config-class table (cols: column → value, as the config record carries
// it) through fn, the way Apply maps a journal row's (spec §5.1):
// namespaced Slack id columns and the ids inside JSON columns. fn
// answering ErrAccountRefGone removes an id from its array; in a column it
// returns the error. With fn returning the id it was given, it lists the
// row's references (the config record's account directory, Task 22).
func MapConfigAccounts(table string, cols map[string]any, fn func(source string, id int64) (int64, error)) (map[string]any, error) {
	r, err := mapRowAccounts(Row{Table: table, Cols: cols}, fn, func(string) (bool, error) { return false, nil })
	if err != nil {
		return nil, err
	}
	return r.Cols, nil
}
