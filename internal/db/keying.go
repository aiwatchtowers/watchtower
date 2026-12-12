package db

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"sync"

	"watchtower/internal/dbfile"
	"watchtower/internal/sqlcipher"
)

// KeySource gives the openers a workspace's database key. dir is the
// directory holding the database file. Existing returns the key of a
// workspace whose files are already encrypted and never creates one; ForNew
// returns the key a new file gets, creating the workspace's key when it has
// none, and nil means create the file plaintext. Every returned slice is the
// caller's: the engine zeroes it after use. internal/dbkey's Store
// satisfies it.
type KeySource interface {
	Existing(dir string) ([]byte, error)
	ForNew(dir string) ([]byte, error)
}

var (
	keySourceMu sync.RWMutex
	keySource   KeySource
)

// SetKeySource installs the process-wide key source (cmd does, once, at
// startup) and returns the one it replaces, so a test can put it back. nil
// is Stage 1 behaviour: every new file is plaintext and an encrypted file
// fails with ErrNoKeySource.
func SetKeySource(ks KeySource) (previous KeySource) {
	keySourceMu.Lock()
	defer keySourceMu.Unlock()
	previous, keySource = keySource, ks
	return previous
}

func currentKeySource() KeySource {
	keySourceMu.RLock()
	defer keySourceMu.RUnlock()
	return keySource
}

// ErrWrongKey: a key was found, and the engine says the file is not a
// database (SQLITE_NOTADB) on the first read: it is not this file's key, or
// the file is plaintext.
var ErrWrongKey = errors.New("the database key does not open this database")

// ErrNoKeySource: an encrypted file met a process that installed no key
// source (a cmd path that skipped the wiring, or a tool built on
// internal/db alone). It wraps no other error: it is not a missing key, so
// no caller offers Start fresh for it.
var ErrNoKeySource = errors.New("this build cannot open encrypted databases")

// mainDBFile is the workspace's main database, which decides whether a new
// keyed sidecar beside it is encrypted.
const mainDBFile = "watchtower.db"

// keyFor resolves how dbPath opens, by its header (dbfile.Classify): nil for
// :memory:, a plaintext file, or a new file (create) that ForNew gives no
// key; otherwise the connector's Key func, which asks the source's Existing
// on every new connection. Only an absent file with create asks ForNew; an
// absent file without create opens as before (and fails, for the openers
// that never create).
func keyFor(dbPath string, create bool) (func() ([]byte, error), error) {
	if dbPath == ":memory:" {
		return nil, nil
	}
	state, err := dbfile.Classify(dbPath)
	if err != nil {
		return nil, err
	}
	ks := currentKeySource()
	dir := filepath.Dir(dbPath)
	existing := func() ([]byte, error) { return ks.Existing(dir) }
	switch state {
	case dbfile.Encrypted:
		if ks == nil {
			return nil, ErrNoKeySource
		}
		return existing, nil
	case dbfile.Absent:
		if !create || ks == nil {
			return nil, nil
		}
		key, err := ks.ForNew(dir)
		if err != nil {
			return nil, fmt.Errorf("getting the key for a new database: %w", err)
		}
		if key == nil {
			return nil, nil
		}
		clear(key)
		return existing, nil
	}
	return nil, nil
}

// sidecarKeyFor is keyFor(path, true) for a keyed sidecar, except that a new
// sidecar beside a plaintext watchtower.db is created plaintext: both files
// are encrypted together later, with one key (Decision 1).
func sidecarKeyFor(path string) (func() ([]byte, error), error) {
	state, err := dbfile.Classify(path)
	if err != nil {
		return nil, err
	}
	if state == dbfile.Absent {
		main, err := dbfile.Classify(filepath.Join(filepath.Dir(path), mainDBFile))
		if err != nil {
			return nil, err
		}
		if main == dbfile.Plaintext {
			return nil, nil
		}
	}
	return keyFor(path, true)
}

// withKey keys c with key; nil key returns c unchanged (plaintext).
func withKey(c *sqlcipher.Connector, key func() ([]byte, error)) driver.Connector {
	if key == nil {
		return c
	}
	c.Key = key
	return keyedConnector{base: c}
}

// keyedConnector reads sqlite_master on every new keyed connection, so a key
// that does not open the file fails at the open as ErrWrongKey instead of
// as SQLITE_NOTADB on whatever statement comes first.
type keyedConnector struct{ base driver.Connector }

func (c keyedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.base.Connect(ctx)
	if err != nil {
		return nil, wrongKeyError(err)
	}
	if err := probeKey(ctx, conn); err != nil {
		_ = conn.Close()
		return nil, wrongKeyError(err)
	}
	return conn, nil
}

func (c keyedConnector) Driver() driver.Driver { return c.base.Driver() }

// probeKey reads sqlite_master on conn: the first page read, which a wrong
// key fails.
func probeKey(ctx context.Context, conn driver.Conn) error {
	q, ok := conn.(driver.QueryerContext)
	if !ok {
		return fmt.Errorf("sqlite connection %T cannot query", conn)
	}
	rows, err := q.QueryContext(ctx, `SELECT count(*) FROM sqlite_master`, nil)
	if err != nil {
		return err
	}
	defer rows.Close()
	return rows.Next(make([]driver.Value, 1))
}

// wrongKeyError marks SQLITE_NOTADB from a keyed connection as ErrWrongKey.
func wrongKeyError(err error) error {
	var se sqlcipher.Error
	if errors.As(err, &se) && se.Code == sqlcipher.ErrNotADB {
		return fmt.Errorf("%w (%w)", ErrWrongKey, err)
	}
	return err
}

// Keyed reports whether the handle opened its file with a key.
func (db *DB) Keyed() bool { return db.keyed }

// VerifyKey reports whether key opens the database at path: it opens the
// file read-only with key on a private connection, reads sqlite_master and
// closes, writing nothing. A key that does not open it (another key, or a
// plaintext file) is ErrWrongKey.
func VerifyKey(path string, key []byte) error {
	c := &sqlcipher.Connector{
		Path:                "file:" + (&url.URL{Path: path}).EscapedPath(),
		Params:              "mode=ro",
		NoCheckpointOnClose: true,
	}
	d := sql.OpenDB(withKey(c, func() ([]byte, error) { return bytes.Clone(key), nil }))
	defer d.Close()
	d.SetMaxOpenConns(1)
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&n); err != nil {
		return fmt.Errorf("verifying the key of %s: %w", path, wrongKeyError(err))
	}
	return nil
}

// pingKeyed marks a handle opened with key as keyed and opens its first
// connection, so a key failure (the source's error, ErrWrongKey) is the
// open's error rather than a schema-setup failure. A nil key does nothing.
func (db *DB) pingKeyed(key func() ([]byte, error)) error {
	if key == nil {
		return nil
	}
	db.keyed = true
	return db.Ping()
}
