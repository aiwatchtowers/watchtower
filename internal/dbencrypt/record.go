package dbencrypt

import (
	"context"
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
// under version, writing nothing. It reads only when the main file alone
// holds the database: no -wal with frames and no -journal. Then it opens the
// file read-only and immutable on a private connection, so SQLite takes no
// lock and creates or touches no -wal/-shm, keyed for an encrypted file with
// Store.LoadPending's key, which promotes nothing. A -wal with frames cannot
// be read without writing the -shm (a reader takes a read mark there, or
// creates it), and beside a -journal an immutable read could see a torn
// write: in those states the counter is unreadable, which is logged and read
// as 0, not gave_up. It is checked again by the next launch, after the run's
// checkpoint has emptied the -wal; Run itself reads it again once it holds
// the source (read is false then). Beside a 0-byte -wal a live writer may
// still append and checkpoint while the immutable read runs, so that read
// can be torn: the worst case is one misread cap (a run too many or one too
// few), never a risk to data, since the read writes nothing. No
// watchtower.db reads 0, read.
func readFailures(dir string, store *dbkey.Store, version string) (failures int, gaveUp, read bool, err error) {
	path := filepath.Join(dir, Files[0])
	state, err := dbfile.Classify(path)
	if err != nil || state == dbfile.Absent {
		return 0, false, err == nil, err
	}
	walBytes, err := fileSize(path + "-wal")
	if err != nil {
		return 0, false, false, err
	}
	journal, err := exists(path + "-journal")
	if err != nil {
		return 0, false, false, err
	}
	if walBytes > 0 || journal {
		slog.Info("dbencrypt: the failure counter is unreadable without writing; read as 0",
			"wal_bytes", walBytes, "journal", journal)
		return 0, false, false, nil
	}
	var key []byte
	if state == dbfile.Encrypted {
		if store == nil {
			return 0, false, false, errors.New("dbencrypt: no key store")
		}
		if key, err = store.LoadPending(dir); err != nil {
			return 0, false, false, err
		}
		defer clear(key)
	}
	d := openPrivate(path, "mode=ro&_query_only=1&immutable=1", key)
	defer func() { _ = d.Close() }()
	if failures, err = db.EncryptFailures(d, version); err != nil {
		return 0, false, false, fmt.Errorf("dbencrypt: reading the failure counter: %w", err)
	}
	if gaveUp, err = db.EncryptGaveUp(d, version); err != nil {
		return 0, false, false, fmt.Errorf("dbencrypt: reading the failure counter: %w", err)
	}
	return failures, gaveUp, true, nil
}

// rowerConn gives a *sql.Conn the QueryRow internal/db's counter readers
// take.
type rowerConn struct {
	ctx context.Context
	c   *sql.Conn
}

func (r rowerConn) QueryRow(q string, args ...any) *sql.Row {
	return r.c.QueryRowContext(r.ctx, q, args...)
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
