package db

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"os"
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

// ErrWrongKey is a key that was found, and the engine says the file is not a
// database (SQLITE_NOTADB) on the first read: it is not this file's key, or
// the file is plaintext.
var ErrWrongKey = errors.New("the database key does not open this database")

// ErrDatabaseDamaged is a file the workspace's key does not open
// (SQLITE_NOTADB) and that cannot be the key's database either: its size is
// not a whole number of pages (under one page included), or the same key
// opens its sibling file (agentlog.db for watchtower.db, and back). It is
// never ErrWrongKey: a damaged file does not read as key loss (spec §8.1,
// O15).
var ErrDatabaseDamaged = errors.New("the database file is damaged")

// cipherPageSize is SQLCipher's page size: an encrypted database's size is a
// whole number of these pages.
const cipherPageSize = 4096

// ErrNoKeySource is an encrypted file met by a process that installed no key
// source (a cmd path that skipped the wiring, or a tool built on
// internal/db alone). It wraps no other error: it is not a missing key, so
// no caller offers Start fresh for it.
var ErrNoKeySource = errors.New("this build cannot open encrypted databases")

// mainDBFile is the workspace's main database, which decides whether a new
// keyed sidecar beside it is encrypted.
const mainDBFile = "watchtower.db"

// agentlogDBFile is the workspace's other main database, mainDBFile's
// sibling for the damaged rule.
const agentlogDBFile = "agentlog.db"

// suffixEncrypting names the file an encryption works with beside each main
// database: the encrypted copy before its swap, the plaintext original after
// it.
const suffixEncrypting = ".encrypting"

// ErrOrphanTemp means a plaintext <file>.encrypting beside a missing or
// zero-byte watchtower.db or agentlog.db: the original an encryption left, and
// the only copy of the data. No opener makes a new database there: the next
// encryption run would take the original for a leftover and delete it. A
// person puts the missing file back or renames the original. Openers return
// it as an *OrphanTempError.
var ErrOrphanTemp = errors.New("plaintext temp beside no database")

// OrphanTempError is ErrOrphanTemp for the database at Path.
type OrphanTempError struct{ Path string }

func (e *OrphanTempError) Error() string {
	return fmt.Sprintf("%v: %s is plaintext and %s is missing or empty", ErrOrphanTemp, e.Path+suffixEncrypting, e.Path)
}

// Unwrap makes errors.Is(err, ErrOrphanTemp) hold.
func (e *OrphanTempError) Unwrap() error { return ErrOrphanTemp }

// CheckOrphanTemp is the refusal every open of path makes: an
// *OrphanTempError when path is missing or empty beside its plaintext
// original, else nil.
func CheckOrphanTemp(path string) error {
	state, err := dbfile.Classify(path)
	if err != nil || state != dbfile.Absent {
		return err
	}
	return refuseOrphanTemp(path)
}

// refuseOrphanTemp is CheckOrphanTemp for a path the caller has classified as
// Absent. Any file but the two main databases is nil. The temp is read
// transiently: no process opens it in SQLite while its database is missing.
func refuseOrphanTemp(path string) error {
	if base := filepath.Base(path); base != mainDBFile && base != agentlogDBFile {
		return nil
	}
	state, err := dbfile.ClassifyTransient(path + suffixEncrypting)
	if err != nil {
		return err
	}
	if state == dbfile.Plaintext {
		return &OrphanTempError{Path: path}
	}
	return nil
}

// keyFor resolves how dbPath opens, by its header (dbfile.Classify): nil for
// :memory:, a plaintext file, or a new file (create) that ForNew gives no
// key; otherwise the connector's Key func, which asks the source's Existing
// on every new connection. Only an absent file with create asks ForNew; an
// absent file without create opens unkeyed, as before (the OpenExisting*
// openers then fail on it). An absent file beside its plaintext original is
// refused before any of that (ErrOrphanTemp).
func keyFor(dbPath string, create bool) (func() ([]byte, error), error) {
	return keyForFrom(currentKeySource, dbPath, create)
}

// keyForFrom is keyFor with the key source given.
func keyForFrom(source func() KeySource, dbPath string, create bool) (func() ([]byte, error), error) {
	if dbPath == ":memory:" {
		return nil, nil
	}
	state, err := dbfile.Classify(dbPath)
	if err != nil {
		return nil, err
	}
	ks := source()
	dir := filepath.Dir(dbPath)
	existing := func() ([]byte, error) { return ks.Existing(dir) }
	switch state {
	case dbfile.Plaintext:
		return nil, nil
	case dbfile.Encrypted:
		if ks == nil {
			return nil, ErrNoKeySource
		}
		return existing, nil
	case dbfile.Absent:
		if err := refuseOrphanTemp(dbPath); err != nil {
			return nil, err
		}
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
	return nil, fmt.Errorf("unknown database file state %v", state)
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
		if err := refuseOrphanTemp(path); err != nil {
			return nil, err
		}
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

// classifyFile reads a database file's header; a var so a test can answer
// for a file swapped right after the read.
var classifyFile = dbfile.Classify

// connOpeningKey carries a *connOpening through a Connect's context, from
// pragmaConnector down to headerConnector, past the lock-metrics wrapper.
type connOpeningKey struct{}

// connOpening is what headerConnector reports about the connection it
// opened: keyed or plaintext.
type connOpening struct{ keyed bool }

// reportKeyed records on ctx's connOpening, if any, that the connection
// opened keyed.
func reportKeyed(ctx context.Context) {
	if o, ok := ctx.Value(connOpeningKey{}).(*connOpening); ok {
		o.keyed = true
	}
}

// headerConnector opens each connection of a file handle by the file's
// header at that moment (spec R2), so a pool opened before the file was
// encrypted keeps working after the swap: Plaintext, or Absent unless
// create, opens c unkeyed; Encrypted, or Absent with create (a new file the
// open decided to key), opens keyed with the current key source's Existing
// key (ErrNoKeySource without one), through keyedConnector. An unkeyed open
// that fails with SQLITE_NOTADB classifies once more and, when the file is
// Encrypted now (swapped between the read and the open), retries keyed once;
// otherwise the original error stands. A file that is Absent beside its
// plaintext original is refused (ErrOrphanTemp).
func headerConnector(c *sqlcipher.Connector, path string, create bool) driver.Connector {
	return headerConnectorFrom(currentKeySource, c, path, create)
}

// headerConnectorFrom is headerConnector with the key source given.
func headerConnectorFrom(source func() KeySource, c *sqlcipher.Connector, path string, create bool) driver.Connector {
	plain := *c
	plain.Key = nil
	dir := filepath.Dir(path)
	keyed := *c
	keyed.Key = func() ([]byte, error) {
		ks := source()
		if ks == nil {
			return nil, ErrNoKeySource
		}
		return ks.Existing(dir)
	}
	return &fileHeaderConnector{
		plain: &plain, keyed: keyedConnector{base: &keyed, path: path}, path: path, create: create, source: source,
	}
}

type fileHeaderConnector struct {
	plain  *sqlcipher.Connector
	keyed  keyedConnector
	path   string
	create bool
	source func() KeySource
}

func (h *fileHeaderConnector) Connect(ctx context.Context) (driver.Conn, error) {
	state, err := classifyFile(h.path)
	if err != nil {
		return nil, err
	}
	if state == dbfile.Absent {
		// The file went away under an open handle: SQLite would make an empty
		// database beside the original.
		if err := refuseOrphanTemp(h.path); err != nil {
			return nil, err
		}
	}
	if state == dbfile.Encrypted || (state == dbfile.Absent && h.create) {
		return h.connectKeyed(ctx)
	}
	conn, err := h.plain.Connect(ctx)
	if err == nil {
		return conn, nil
	}
	var se sqlcipher.Error
	if !errors.As(err, &se) || se.Code != sqlcipher.ErrNotADB {
		return nil, err
	}
	if now, cerr := classifyFile(h.path); cerr != nil || now != dbfile.Encrypted {
		return nil, err
	}
	return h.connectKeyed(ctx)
}

func (h *fileHeaderConnector) connectKeyed(ctx context.Context) (driver.Conn, error) {
	if h.source() == nil {
		return nil, ErrNoKeySource
	}
	conn, err := h.keyed.Connect(ctx)
	if err != nil {
		return nil, err
	}
	reportKeyed(ctx)
	return conn, nil
}

func (h *fileHeaderConnector) Driver() driver.Driver { return h.plain.Driver() }

// withKey keys c with key; nil key returns c unchanged (plaintext). path is
// the database file c opens, for the damaged rule (wrongKeyError).
func withKey(c *sqlcipher.Connector, path string, key func() ([]byte, error)) driver.Connector {
	if key == nil {
		return c
	}
	c.Key = key
	return keyedConnector{base: c, path: path}
}

// keyedConnector marks SQLITE_NOTADB at a keyed connection's open as
// ErrWrongKey, or ErrDatabaseDamaged when the file cannot be the key's
// database (wrongKeyError). The engine's open always runs PRAGMAs that read
// page 1 (locking_mode, synchronous), so a key that does not open the file
// fails there, never on a later statement
// (TestKeyedConnector_WrongKeyFailsAtConnect).
type keyedConnector struct {
	base *sqlcipher.Connector
	path string
}

func (c keyedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.base.Connect(ctx)
	if err != nil {
		return nil, wrongKeyError(c.path, err, c.base.Key)
	}
	return conn, nil
}

func (c keyedConnector) Driver() driver.Driver { return c.base.Driver() }

// wrongKeyError marks SQLITE_NOTADB from a keyed open of path as
// ErrDatabaseDamaged when the file cannot be the key's database
// (damagedFile), else as ErrWrongKey; any other error passes through. An
// empty path applies no damaged rule.
func wrongKeyError(path string, err error, key func() ([]byte, error)) error {
	var se sqlcipher.Error
	if !errors.As(err, &se) || se.Code != sqlcipher.ErrNotADB {
		return err
	}
	if path != "" && damagedFile(path, key) {
		return fmt.Errorf("%w (%w)", ErrDatabaseDamaged, err)
	}
	return fmt.Errorf("%w (%w)", ErrWrongKey, err)
}

// damagedFile reports whether path, which key did not open, cannot be the
// key's database: its size is not a whole number of cipher pages (under one
// page included), or key opens its encrypted sibling (siblingDB). The
// sibling is probed through verifyKeyRaw, which never applies this rule, so
// two damaged siblings cannot send the probe back and forth. Anything it
// cannot read (a stat, the sibling's header, the key) is no proof: false.
func damagedFile(path string, key func() ([]byte, error)) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return false
	}
	if size := fi.Size(); size < cipherPageSize || size%cipherPageSize != 0 {
		return true
	}
	sibling := siblingDB(path)
	if sibling == "" || key == nil {
		return false
	}
	if state, err := dbfile.Classify(sibling); err != nil || state != dbfile.Encrypted {
		return false
	}
	k, err := key()
	if err != nil {
		return false
	}
	defer clear(k)
	return verifyKeyRaw(sibling, k) == nil
}

// siblingDB is the workspace's other main database beside path: agentlog.db
// for watchtower.db and back; "" for any other file.
func siblingDB(path string) string {
	dir := filepath.Dir(path)
	switch filepath.Base(path) {
	case mainDBFile:
		return filepath.Join(dir, agentlogDBFile)
	case agentlogDBFile:
		return filepath.Join(dir, mainDBFile)
	}
	return ""
}

// Path is the database file the handle opened, "" for one in memory.
func (db *DB) Path() string {
	if db.connector == nil {
		return ""
	}
	return db.connector.path
}

// Keyed reports whether the handle opened its file keyed, or one of its
// connections has opened keyed since (the file was encrypted underneath it);
// once true it stays true. After a restore turns the file plaintext again it
// still reads true while new connections open plaintext: nothing decides
// anything from it after the open, and the cache pragma follows each
// connection, not this latch.
func (db *DB) Keyed() bool { return db.connector != nil && db.connector.keyed.Load() }

// VerifyKey reports whether key opens the database at path: it opens the
// file read-only with key on a private connection, reads sqlite_master and
// closes. It changes nothing in the database; beside a WAL database SQLite
// may still create an empty -wal and -shm. A key that does not open it
// (another key, a plaintext file, or a damaged file: VerifyKey applies no
// damaged rule, so a damaged-looking file is never proof of a key) is
// ErrWrongKey.
func VerifyKey(path string, key []byte) error {
	if err := verifyKeyRaw(path, key); err != nil {
		return fmt.Errorf("verifying the key of %s: %w", path, wrongKeyError("", err, nil))
	}
	return nil
}

// verifyKeyRaw is VerifyKey's open and read with the engine's own error: it
// keys the engine's connector directly, outside keyedConnector, so the
// damaged rule's sibling probe never re-enters the rule.
func verifyKeyRaw(path string, key []byte) error {
	c := &sqlcipher.Connector{
		Path:                "file:" + (&url.URL{Path: path}).EscapedPath(),
		Params:              "mode=ro",
		NoCheckpointOnClose: true,
		Key:                 func() ([]byte, error) { return bytes.Clone(key), nil },
	}
	d := sql.OpenDB(c)
	defer d.Close()
	d.SetMaxOpenConns(1)
	var n int
	return d.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&n)
}

// pingKeyed marks a handle opened with key as keyed and opens its first
// connection, so a key failure (the source's error, ErrWrongKey) is the
// open's error rather than a schema-setup failure. A nil key does nothing.
func (db *DB) pingKeyed(key func() ([]byte, error)) error {
	if key == nil {
		return nil
	}
	db.connector.keyed.Store(true)
	return db.Ping()
}
