package db

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"watchtower/internal/dbkey"
	"watchtower/internal/secretstore"
)

const (
	// secretSealInfo names the seal: it derives the sealing key from the
	// database key and starts every row's additional data.
	secretSealInfo = "watchtower/account-secrets/v1"
	// secretSealVersion is a sealed value's first byte.
	secretSealVersion = 1
	secretNonceLen    = 12
	// secretTimeLayout is account_secrets.updated_at: UTC, milliseconds.
	secretTimeLayout = "2006-01-02T15:04:05.000Z"
)

// secretBackend keeps sign-ins in the account_secrets table of a workspace's
// watchtower.db. Each value is sealed under a key derived from the database
// key, on a plaintext database too, so a row alone never gives a sign-in
// away. Each call opens the database and closes it: no handle is left on a
// file that `db encrypt` or a compaction swaps.
type secretBackend struct {
	keys KeySource // nil: the installed source
	busy time.Duration
}

// NewSecretBackend is the sign-in store on the workspace databases. keys
// gives the workspace's database key, both to open the database and to seal
// a value; nil means the source SetKeySource installed, looked up on every
// call.
func NewSecretBackend(keys KeySource) secretstore.Backend {
	return &secretBackend{keys: keys, busy: busyTimeoutMS * time.Millisecond}
}

func (b *secretBackend) Get(dir string, k secretstore.Kind, id int64) ([]byte, time.Time, error) {
	value, at, err := b.get(dir, k, id)
	if err != nil {
		return nil, at, secretError("reading", k, id, err)
	}
	return value, at, nil
}

func (b *secretBackend) get(dir string, k secretstore.Kind, id int64) ([]byte, time.Time, error) {
	d, err := b.open(dir)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer d.Close()
	var sealed []byte
	var at string
	err = d.QueryRow(`SELECT sealed, updated_at FROM account_secrets WHERE kind = ? AND account_id = ?`, string(k), id).
		Scan(&sealed, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, time.Time{}, errNoSecret
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	key, err := b.key(dir, KeySource.Existing)
	if errors.Is(err, dbkey.ErrOtherPlatform) {
		// The database opened without a Mac's key, so here that key only
		// seals the rows, and they never open. The next save replaces it,
		// unless an encrypted database beside this one still needs it.
		err = fmt.Errorf("%w: %w", errUnsealed, err)
	}
	if err != nil {
		return nil, secretTime(at), err
	}
	defer clear(key)
	value, err := openSecret(key, k, id, sealed)
	return value, secretTime(at), err
}

func (b *secretBackend) Has(dir string, k secretstore.Kind, id int64) (bool, error) {
	has, err := b.has(dir, k, id)
	if err != nil && !errors.Is(err, errNoSecret) {
		return false, secretError("looking up", k, id, err)
	}
	return has, nil
}

func (b *secretBackend) has(dir string, k secretstore.Kind, id int64) (has bool, err error) {
	d, err := b.open(dir)
	if err != nil {
		return false, err
	}
	defer d.Close()
	err = d.QueryRow(`SELECT EXISTS (SELECT 1 FROM account_secrets WHERE kind = ? AND account_id = ?)`, string(k), id).
		Scan(&has)
	return has, err
}

func (b *secretBackend) Put(dir string, k secretstore.Kind, id int64, value []byte, at time.Time) (bool, error) {
	stored, err := b.put(dir, k, id, value, at)
	if errors.Is(err, errNoSecret) {
		// Not "there is no sign-in": the caller has one and it is not saved.
		err = errNoDatabase
	}
	if err != nil {
		return false, secretError("saving", k, id, err)
	}
	return stored, nil
}

func (b *secretBackend) put(dir string, k secretstore.Kind, id int64, value []byte, at time.Time) (stored bool, err error) {
	// The database first: a folder without one gets no new key.
	d, err := b.open(dir)
	if err != nil {
		return false, err
	}
	defer d.Close()
	// ForNew may create the workspace's key: ask only when the write can go
	// ahead. The transaction checks the row again.
	if kept, err := secretRowKept(context.Background(), d, k, id, at); err != nil || kept {
		return false, err
	}
	key, err := b.key(dir, KeySource.ForNew)
	if err != nil {
		return false, err
	}
	defer clear(key)
	nonce := make([]byte, secretNonceLen)
	if _, err := rand.Read(nonce); err != nil {
		return false, err
	}
	sealed, err := sealSecret(key, nonce, k, id, value)
	if err != nil {
		return false, err
	}
	err = writeSecret(d, func(ctx context.Context, tx *sql.Tx) error {
		if kept, err := secretRowKept(ctx, tx, k, id, at); err != nil || kept {
			return err
		}
		stored = true
		if at.IsZero() {
			at = time.Now()
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO account_secrets (kind, account_id, sealed, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (kind, account_id) DO UPDATE SET sealed = excluded.sealed, updated_at = excluded.updated_at`,
			string(k), id, sealed, at.UTC().Format(secretTimeLayout))
		return err
	})
	return stored && err == nil, err
}

// secretRowKept reports whether the row is as new as unlessNewer, so put
// leaves it; a zero unlessNewer keeps no row. A missing table is an error
// either way.
func secretRowKept(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, k secretstore.Kind, id int64, unlessNewer time.Time) (bool, error) {
	var at string
	err := q.QueryRowContext(ctx, `SELECT updated_at FROM account_secrets WHERE kind = ? AND account_id = ?`,
		string(k), id).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Compared in the precision the row keeps.
	return !unlessNewer.IsZero() && !secretTime(at).Before(unlessNewer.Truncate(time.Millisecond)), nil
}

func (b *secretBackend) Delete(dir string, k secretstore.Kind, id int64) error {
	d, err := b.open(dir)
	if errors.Is(err, errNoSecret) {
		return nil
	}
	if err != nil {
		return secretError("deleting", k, id, err)
	}
	defer d.Close()
	err = writeSecret(d, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM account_secrets WHERE kind = ? AND account_id = ?`, string(k), id)
		return err
	})
	if err != nil {
		return secretError("deleting", k, id, err)
	}
	return nil
}

// open opens dir's database; errNoSecret when the file does not exist.
func (b *secretBackend) open(dir string) (*DB, error) {
	path := filepath.Join(dir, mainDBFile)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, errNoSecret
	} else if err != nil {
		return nil, err
	}
	return openExistingRW(b.source, path, b.busy)
}

// source is the backend's own key source, else the installed one.
func (b *secretBackend) source() KeySource {
	if b.keys != nil {
		return b.keys
	}
	return currentKeySource()
}

// key asks the source (its Existing or its ForNew) for dir's database key.
// The caller clears it.
func (b *secretBackend) key(dir string, ask func(KeySource, string) ([]byte, error)) ([]byte, error) {
	ks := b.source()
	if ks == nil {
		return nil, ErrNoKeySource
	}
	key, err := ask(ks, dir)
	if err != nil {
		return nil, err
	}
	if len(key) == 0 {
		return nil, errors.New("this platform has no database key")
	}
	return key, nil
}

// writeSecret runs fn in one write transaction whose commit is on disk when
// it returns: a refresh token already spent at the provider must not be lost
// with the last WAL frames. On macOS FULL alone is a plain fsync, which the
// drive may still hold in its cache; fullfsync makes it F_FULLFSYNC. Both
// settings stay on the connection, so d serves this one write: the callers
// close it right after.
func writeSecret(d *DB, fn func(ctx context.Context, tx *sql.Tx) error) error {
	ctx := context.Background()
	conn, err := d.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	for _, pragma := range []string{`PRAGMA synchronous = FULL`, `PRAGMA fullfsync = ON`} {
		if _, err := conn.ExecContext(ctx, pragma); err != nil {
			return err
		}
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// secretTime reads updated_at; a value that does not parse is the oldest
// time, so any write replaces it.
func secretTime(s string) time.Time {
	at, err := time.Parse(secretTimeLayout, s)
	if err != nil {
		return time.Time{}
	}
	return at.UTC()
}

var (
	// errNoSecret: no row, or no database file.
	errNoSecret = fmt.Errorf("no saved sign-in: %w", fs.ErrNotExist)
	// errNoDatabase is errNoSecret for a write.
	errNoDatabase = errors.New("the workspace has no database")
	// errUnsealed is a row that does not open: another key's, another
	// account's or kind's, or damaged. It says nothing about the bytes.
	errUnsealed = errors.New("the saved value does not open")
)

// secretError puts err in exactly one of secretstore's two classes; "there
// is no sign-in" keeps its fs.ErrNotExist and gets none. The key is gone only
// on dbkey's two key-loss errors, and on a Mac's key where there is no
// Keychain once the database opened without it (get marks that errUnsealed).
func secretError(doing string, k secretstore.Kind, id int64, err error) error {
	class := secretstore.ErrUnavailable
	switch {
	case errors.Is(err, errNoSecret):
		return fmt.Errorf("%s the %s sign-in of account %d: %w", doing, k, id, err)
	case errors.Is(err, errUnsealed), errors.Is(err, dbkey.ErrKeyMissing), errors.Is(err, dbkey.ErrSidecarCorrupt):
		class = secretstore.ErrSignInAgain
	}
	if errors.Is(err, fs.ErrNotExist) {
		// Another file is gone (dbkey.json): only the text goes on, or a
		// caller would read the failure as "there is no sign-in".
		err = errors.New(err.Error())
	}
	return fmt.Errorf("%s the %s sign-in of account %d: %w: %w", doing, k, id, class, err)
}

// sealSecret seals value for one kind and account:
// version byte | nonce | AES-256-GCM ciphertext and tag.
func sealSecret(dbKey, nonce []byte, k secretstore.Kind, id int64, value []byte) ([]byte, error) {
	gcm, err := secretCipher(dbKey)
	if err != nil {
		return nil, err
	}
	sealed := append([]byte{secretSealVersion}, nonce...)
	return gcm.Seal(sealed, nonce, value, secretAAD(k, id)), nil
}

// openSecret is sealSecret's reverse; errUnsealed when sealed is not this
// kind's and account's value under dbKey.
func openSecret(dbKey []byte, k secretstore.Kind, id int64, sealed []byte) ([]byte, error) {
	if len(sealed) < 1+secretNonceLen || sealed[0] != secretSealVersion {
		return nil, errUnsealed
	}
	gcm, err := secretCipher(dbKey)
	if err != nil {
		return nil, err
	}
	value, err := gcm.Open(nil, sealed[1:1+secretNonceLen], sealed[1+secretNonceLen:], secretAAD(k, id))
	if err != nil {
		return nil, errUnsealed
	}
	return value, nil
}

func secretCipher(dbKey []byte) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, dbKey, nil, secretSealInfo, 32)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// secretAAD binds a sealed value to its row.
func secretAAD(k secretstore.Kind, id int64) []byte {
	return fmt.Appendf(nil, "%s\x00%s\x00%d", secretSealInfo, k, id)
}
