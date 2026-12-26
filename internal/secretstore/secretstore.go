// Package secretstore keeps the sign-ins of the connected accounts (tokens,
// passwords, client secrets) in one place: the backend the process installs,
// which is internal/db's sealed account_secrets table. With no backend every
// call is an error; nothing falls back to a file. It imports no database
// code, so every connector package can use it. move.go takes over the files
// the sign-ins were in before.
package secretstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"watchtower/internal/fsutil"
)

// Kind names what a sign-in is. It is part of the seal: renaming one makes
// its saved rows unreadable.
type Kind string

// The kinds of sign-in, each named like the file it once was.
const (
	SlackToken        Kind = "slack_token"
	GoogleToken       Kind = "google_token"
	GoogleCredentials Kind = "google_credentials"
	JiraToken         Kind = "jira_token"
	LinearToken       Kind = "linear_token"
	IMAPCredentials   Kind = "imap_credentials"
	CalDAVCredentials Kind = "caldav_credentials"
	MCPSecret         Kind = "mcp_secret"
	JiraClient        Kind = "jira_client"
	LinearClient      Kind = "linear_client"
	OutlookClient     Kind = "outlook_client"
)

// Kinds returns every kind.
func Kinds() []Kind {
	return []Kind{
		SlackToken, GoogleToken, GoogleCredentials, JiraToken, LinearToken, IMAPCredentials,
		CalDAVCredentials, MCPSecret, JiraClient, LinearClient, OutlookClient,
	}
}

// FileName is the name of the file that once held the sign-in; the account
// lock is still that name plus ".lock".
func (k Kind) FileName(id int64) string { return fmt.Sprintf("%s_%d.json", k, id) }

// Every failed call but "there is no sign-in" (fs.ErrNotExist) is of exactly
// one of two classes.
var (
	// ErrSignInAgain: the saved sign-in cannot be read any more; a new
	// sign-in replaces it.
	ErrSignInAgain = errors.New("the saved sign-in cannot be read, sign in again")
	// ErrUnavailable: the store cannot be used now (locked Keychain, busy or
	// not yet migrated database). The sign-in may be fine: never ask for a
	// new one because of it.
	ErrUnavailable = errors.New("the sign-in store is not available now")
)

// Backend stores the values. dir is the workspace folder.
type Backend interface {
	// Get returns fs.ErrNotExist when there is no row, or no database file.
	// With another error updatedAt is still the row's, which needs no key;
	// zero when that is not known either.
	Get(dir string, k Kind, id int64) (value []byte, updatedAt time.Time, err error)
	// Has does not need the key.
	Has(dir string, k Kind, id int64) (bool, error)
	// Put saves value as of the time at: a row that is newer or as new stays
	// and stored is false. The zero time always writes, as of now.
	Put(dir string, k Kind, id int64, value []byte, at time.Time) (stored bool, err error)
	// Delete returns nil when there is no row.
	Delete(dir string, k Kind, id int64) error
}

var (
	backendMu sync.RWMutex
	backend   Backend
)

// SetBackend installs the process-wide backend and returns the one it
// replaces, so a test can put it back. nil means every call fails.
func SetBackend(b Backend) (previous Backend) {
	backendMu.Lock()
	defer backendMu.Unlock()
	previous, backend = backend, b
	return previous
}

func current() (Backend, error) {
	backendMu.RLock()
	defer backendMu.RUnlock()
	if backend == nil {
		return nil, fmt.Errorf("%w: this process installed none", ErrUnavailable)
	}
	return backend, nil
}

// Item is one account's sign-in of one kind in one workspace folder.
type Item struct {
	Dir       string
	Kind      Kind
	AccountID int64
}

// Load returns the saved value, fs.ErrNotExist when there is none. A sign-in
// still in its old file is moved into the store on the way. So,
// as Save, never inside a database write transaction.
func (i Item) Load() ([]byte, error) {
	b, err := current()
	if err != nil {
		return nil, err
	}
	return i.load(b)
}

// Save replaces the saved value and drops the old file. Never call it inside
// a database write transaction: it writes through its own connection, which
// would wait for that transaction's lock until it fails.
func (i Item) Save(value []byte) error {
	b, err := current()
	if err != nil {
		return err
	}
	if _, err := b.Put(i.Dir, i.Kind, i.AccountID, value, time.Time{}); err != nil {
		return err
	}
	i.dropOldFile()
	return nil
}

// Delete removes the old file, a half-written one, and then the saved value;
// nil when there is none. An error leaves the rest in place, for another try.
// The row goes last: a file that outlived it would become the sign-in again.
// As Save, never inside a database write transaction. The caller holds the
// lock.
func (i Item) Delete() error {
	b, err := current()
	if err != nil {
		return err
	}
	if err := errors.Join(i.removeStaging(), removeSynced(i.oldPath())); err != nil {
		return fmt.Errorf("deleting the old file of the %s sign-in of account %d: %w", i.Kind, i.AccountID, err)
	}
	return b.Delete(i.Dir, i.Kind, i.AccountID)
}

// Exists says whether a value is saved, in the store or in the old file. It
// does not need the key, so a value that no longer opens still exists.
func (i Item) Exists() (bool, error) {
	b, err := current()
	if err != nil {
		return false, err
	}
	if has, err := i.oldFileExists(); err != nil || has {
		return has, err
	}
	return b.Has(i.Dir, i.Kind, i.AccountID)
}

// Lock takes the account's lock across processes, waiting until it is free
// or ctx is done: hold it over a read, a token refresh and the Save.
func (i Item) Lock(ctx context.Context) (unlock func(), err error) {
	if _, err := current(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(i.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("%w: creating the workspace folder: %w", ErrUnavailable, err)
	}
	unlock, err = fsutil.LockFile(ctx, i.lockPath())
	if err != nil {
		return nil, fmt.Errorf("%w: locking the %s sign-in of account %d: %w", ErrUnavailable, i.Kind, i.AccountID, err)
	}
	return unlock, nil
}

// CheckWritable proves that a value can be saved, by saving the current one
// again: call it before a refresh spends a one-time refresh token. The
// caller holds the lock.
func (i Item) CheckWritable() error {
	b, err := current()
	if err != nil {
		return err
	}
	return i.checkWritable(b)
}
