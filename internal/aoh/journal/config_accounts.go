package journal

// ErrAccountRefGone is what a MapConfigAccounts fn answers for an account
// gone here: the reference is removed from the JSON array holding it, and
// a column holding it ends the row (the caller drops it).
var ErrAccountRefGone = errAccountGone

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
