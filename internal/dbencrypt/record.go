package dbencrypt

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/sqlcipher"
)

// counterBusy bounds the failure counter's wait for another process's lock.
const counterBusy = 5 * time.Second

// readFailures reads the encryption failure counter in dir's watchtower.db
// under version, writing nothing: it opens the file read-only on a private
// connection (immutable when it has no -wal, so not even a -wal/-shm is
// created) keyed, for an encrypted file, with Store.LoadPending's key, which
// promotes nothing. No watchtower.db reads 0.
func readFailures(dir string, store *dbkey.Store, version string) (failures int, gaveUp bool, err error) {
	path := filepath.Join(dir, Files[0])
	state, err := dbfile.Classify(path)
	if err != nil || state == dbfile.Absent {
		return 0, false, err
	}
	var key []byte
	if state == dbfile.Encrypted {
		if store == nil {
			return 0, false, errors.New("dbencrypt: no key store")
		}
		if key, err = store.LoadPending(dir); err != nil {
			return 0, false, err
		}
		defer clear(key)
	}
	params := "mode=ro&_query_only=1"
	if wal, err := exists(path + "-wal"); err != nil {
		return 0, false, err
	} else if !wal {
		params += "&immutable=1"
	}
	d := openPrivate(path, params, key)
	defer func() { _ = d.Close() }()
	if failures, err = db.EncryptFailures(d, version); err != nil {
		return 0, false, fmt.Errorf("dbencrypt: reading the failure counter: %w", err)
	}
	if gaveUp, err = db.EncryptGaveUp(d, version); err != nil {
		return 0, false, fmt.Errorf("dbencrypt: reading the failure counter: %w", err)
	}
	return failures, gaveUp, nil
}

// countFailure counts one failure in dir's watchtower.db under version
// (through internal/db's opener, so an encrypted file uses the installed
// key source). With no watchtower.db there is nowhere to count: 0, nil.
func countFailure(dir, version string) (int, error) {
	path := filepath.Join(dir, Files[0])
	if ok, err := exists(path); err != nil || !ok {
		if err == nil {
			slog.Warn("dbencrypt: no watchtower.db to count the failure in")
		}
		return 0, err
	}
	d, err := db.OpenExistingRW(path, counterBusy)
	if err != nil {
		return 0, err
	}
	defer d.Close()
	return db.CountEncryptFailure(d, version)
}

// openPrivate opens path on a private one-connection handle with params
// (SQLite URI parameters), keyed with key when it is not nil. It never goes
// through the installed key source or the lock metrics.
func openPrivate(path, params string, key []byte) *sql.DB {
	c := &sqlcipher.Connector{
		Path:   "file:" + (&url.URL{Path: path}).EscapedPath(),
		Params: fmt.Sprintf("%s&_busy_timeout=%d", params, inUseBusy.Milliseconds()),
	}
	if key != nil {
		key := append([]byte(nil), key...)
		c.Key = func() ([]byte, error) { return append([]byte(nil), key...), nil }
	}
	d := sql.OpenDB(c)
	d.SetMaxOpenConns(1)
	return d
}
