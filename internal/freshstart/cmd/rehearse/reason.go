package main

import (
	"errors"
	"fmt"
	"syscall"

	"watchtower/internal/db"
	"watchtower/internal/dbkey"
	"watchtower/internal/freshstart"
	"watchtower/internal/sqlcipher"
)

// said is an error in the tool's own words: it holds no data and is shown
// whole.
type said string

func (s said) Error() string { return string(s) }

// failure is an error with what was being done, in the tool's own words.
type failure struct {
	doing string
	err   error
}

func (f *failure) Error() string { return f.doing + ": " + f.err.Error() }
func (f *failure) Unwrap() error { return f.err }

func at(doing string, err error) error {
	if err == nil {
		return nil
	}
	return &failure{doing: doing, err: err}
}

// fixedTexts are the errors whose own text is fixed, told by name because the
// next move depends on them. An error that wraps one is told by it alone.
var fixedTexts = []error{
	dbkey.ErrNoEntitlement, dbkey.ErrLocked, dbkey.ErrKeyMissing, dbkey.ErrSidecarCorrupt, dbkey.ErrKeyFileExposed,
	db.ErrWrongKey, db.ErrDatabaseDamaged, db.ErrNoKeySource, db.ErrOrphanTemp, db.ErrMigrationInProgress,
}

// reason is what is shown of an error: what was being done and why it failed,
// without the text of an error that can quote a row or a path.
func reason(err error) string {
	why := cause(err)
	var f *failure
	if errors.As(err, &f) {
		return f.doing + ": " + why
	}
	return why
}

func cause(err error) string {
	var own said
	if errors.As(err, &own) {
		return string(own)
	}
	var status *dbkey.OSStatusError // the operation and Security's number
	hasStatus := errors.As(err, &status)
	for _, fixed := range fixedTexts {
		if errors.Is(err, fixed) {
			if hasStatus {
				return fixed.Error() + " (" + status.Error() + ")"
			}
			return fixed.Error()
		}
	}
	if hasStatus {
		return status.Error()
	}
	var sqliteErr sqlcipher.Error
	if errors.As(err, &sqliteErr) {
		return freshstart.Reason(err)
	}
	var errno syscall.Errno // "operation not permitted" is what the sandbox answers
	if errors.As(err, &errno) {
		return errno.Error()
	}
	return fmt.Sprintf("%s (%T)", freshstart.Reason(err), innermost(err))
}

func innermost(err error) error {
	for {
		next := errors.Unwrap(err)
		if next == nil {
			return err
		}
		err = next
	}
}
