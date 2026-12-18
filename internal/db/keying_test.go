package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/sqlcipher"
)

// testDBKey is a fixed test literal (x'00…01'), never a real key.
var testDBKey = append(make([]byte, sqlcipher.KeyLen-1), 0x01)

// otherDBKey is a second fixed test literal (x'00…02').
var otherDBKey = append(make([]byte, sqlcipher.KeyLen-1), 0x02)

// fakeKeySource is a KeySource that counts its calls. ForNew gives a
// directory without a key newKey (nil: plaintext); Existing returns the
// directory's key, or existingErr when set.
type fakeKeySource struct {
	mu            sync.Mutex
	newKey        []byte
	keys          map[string][]byte
	existingErr   error
	forNewErr     error
	existingCalls int
	forNewCalls   int
}

func newFakeKeySource(newKey []byte) *fakeKeySource {
	return &fakeKeySource{newKey: newKey, keys: map[string][]byte{}}
}

func (f *fakeKeySource) Existing(dir string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.existingCalls++
	if f.existingErr != nil {
		return nil, f.existingErr
	}
	k, ok := f.keys[dir]
	if !ok {
		return nil, dbkey.ErrKeyMissing
	}
	return bytes.Clone(k), nil
}

func (f *fakeKeySource) ForNew(dir string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forNewCalls++
	if f.forNewErr != nil {
		return nil, f.forNewErr
	}
	if k, ok := f.keys[dir]; ok {
		return bytes.Clone(k), nil
	}
	if f.newKey == nil {
		return nil, nil
	}
	f.keys[dir] = bytes.Clone(f.newKey)
	return bytes.Clone(f.newKey), nil
}

// setKey makes key dir's existing key.
func (f *fakeKeySource) setKey(dir string, key []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys[dir] = bytes.Clone(key)
}

func (f *fakeKeySource) calls() (forNew, existing int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.forNewCalls, f.existingCalls
}

// useKeySource installs ks for the test and restores the previous source.
func useKeySource(t *testing.T, ks KeySource) {
	t.Helper()
	prev := SetKeySource(ks)
	t.Cleanup(func() { SetKeySource(prev) })
}

// plaintextFixture writes the migrated template to a new plaintext file.
func plaintextFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plain.db")
	if written, err := writeTemplateFile(path); err != nil || !written {
		t.Fatalf("writing the template: (%v, %v)", written, err)
	}
	return path
}

// encryptedFixture writes a migrated database encrypted with key to dst.
func encryptedFixture(t *testing.T, dst string, key []byte) {
	t.Helper()
	exportFile(t, plaintextFixture(t), nil, dst, key)
}

// rawOpen opens path on one private connection with key (nil: none).
func rawOpen(t *testing.T, path string, key []byte) *sql.DB {
	t.Helper()
	c := &sqlcipher.Connector{Path: path}
	if key != nil {
		c.Key = func() ([]byte, error) { return bytes.Clone(key), nil }
	}
	d := sql.OpenDB(c)
	d.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// exportFile exports src (keyed with srcKey, nil: plaintext) to dst under
// key through ExportEncrypted.
func exportFile(t *testing.T, src string, srcKey []byte, dst string, key []byte) {
	t.Helper()
	d := rawOpen(t, src, srcKey)
	ctx := context.Background()
	conn, err := d.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := ExportEncrypted(ctx, conn, dst, key); err != nil {
		t.Fatalf("ExportEncrypted: %v", err)
	}
}

func classify(t *testing.T, path string) dbfile.State {
	t.Helper()
	s, err := dbfile.Classify(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func fileDigest(t *testing.T, path string) [32]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(data)
}

// sidecarMigrations is a one-table sidecar schema.
var sidecarMigrations = fstest.MapFS{
	"00001_init.sql": {Data: []byte("-- +goose Up\nCREATE TABLE s (v INTEGER);\n-- +goose Down\nDROP TABLE s;\n")},
}

func TestClassify_EncryptedSQLCipherFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	encryptedFixture(t, path, testDBKey)
	if got := classify(t, path); got != dbfile.Encrypted {
		t.Fatalf("Classify = %v, want encrypted", got)
	}
}

func TestOpen_NewFileKeyedWhenSourceSet(t *testing.T) {
	src := newFakeKeySource(testDBKey)
	useKeySource(t, src)
	path := filepath.Join(t.TempDir(), "ws", "watchtower.db")
	LeaveTestFileUnseeded(path)

	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !d.Keyed() {
		t.Error("Keyed() = false on a new keyed file")
	}
	if _, err := d.Exec(`INSERT INTO workspace (id, name) VALUES ('T1', 'acme')`); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if got := classify(t, path); got != dbfile.Encrypted {
		t.Fatalf("new file is %v, want encrypted", got)
	}
	if forNew, _ := src.calls(); forNew != 1 {
		t.Fatalf("ForNew calls = %d, want 1", forNew)
	}

	_, existingBefore := src.calls()
	d, err = Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer d.Close()
	var name string
	if err := d.QueryRow(`SELECT name FROM workspace WHERE id = 'T1'`).Scan(&name); err != nil || name != "acme" {
		t.Fatalf("read back: (%q, %v)", name, err)
	}
	forNew, existing := src.calls()
	if forNew != 1 {
		t.Errorf("reopen called ForNew: %d calls", forNew)
	}
	if existing <= existingBefore {
		t.Errorf("reopen did not call Existing (%d → %d)", existingBefore, existing)
	}
}

func TestOpen_NoSourceStaysPlaintext(t *testing.T) {
	useKeySource(t, nil)
	path := filepath.Join(t.TempDir(), "watchtower.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()
	if d.Keyed() {
		t.Error("Keyed() = true with no key source")
	}
	if got := classify(t, path); got != dbfile.Plaintext {
		t.Fatalf("file is %v, want plaintext", got)
	}
}

func TestOpen_PlaintextFileIgnoresSource(t *testing.T) {
	src := newFakeKeySource(testDBKey)
	useKeySource(t, src)
	path := filepath.Join(t.TempDir(), "watchtower.db")
	// The test seed runs before classification: the new file is plaintext.
	for range 2 {
		d, err := Open(path)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if d.Keyed() {
			t.Error("Keyed() = true on a plaintext file")
		}
		_ = d.Close()
	}
	ro, err := OpenExisting(path, time.Second)
	if err != nil {
		t.Fatalf("OpenExisting: %v", err)
	}
	_ = ro.Close()
	if forNew, existing := src.calls(); forNew != 0 || existing != 0 {
		t.Fatalf("source asked on a plaintext file: ForNew %d, Existing %d", forNew, existing)
	}
	if got := classify(t, path); got != dbfile.Plaintext {
		t.Fatalf("file is %v, want plaintext", got)
	}
}

// existingOpeners are the openers that never create a file.
func existingOpeners() map[string]func(path string) (*DB, error) {
	return map[string]func(string) (*DB, error){
		"OpenExisting":   func(p string) (*DB, error) { return OpenExisting(p, time.Second) },
		"OpenExistingRW": func(p string) (*DB, error) { return OpenExistingRW(p, time.Second) },
		"OpenExistingContext": func(p string) (*DB, error) {
			return OpenExistingContext(context.Background(), p, time.Second)
		},
	}
}

// allOpeners are Open plus existingOpeners.
func allOpeners() map[string]func(path string) (*DB, error) {
	m := existingOpeners()
	m["Open"] = Open
	return m
}

func TestOpenExisting_EncryptedUsesExisting_NeverForNew(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "watchtower.db")
	encryptedFixture(t, path, testDBKey)
	src := newFakeKeySource(otherDBKey)
	src.setKey(dir, testDBKey)
	useKeySource(t, src)

	for name, open := range existingOpeners() {
		t.Run(name, func(t *testing.T) {
			d, err := open(path)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			defer d.Close()
			if !d.Keyed() {
				t.Error("Keyed() = false")
			}
			var n int
			if err := d.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&n); err != nil || n == 0 {
				t.Fatalf("read: (%d, %v)", n, err)
			}
		})
	}
	forNew, existing := src.calls()
	if forNew != 0 {
		t.Errorf("ForNew called %d times by openers that never create", forNew)
	}
	if existing == 0 {
		t.Error("Existing never called")
	}
}

func TestOpenExisting_KeyErrorsSurface(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "watchtower.db")
	encryptedFixture(t, path, testDBKey)

	osErr := &dbkey.OSStatusError{Op: "SecItemCopyMatching", Status: -25308}
	for _, tc := range []struct {
		name   string
		err    error
		target error
	}{
		{"locked", dbkey.ErrLocked, dbkey.ErrLocked},
		{"missing", dbkey.ErrKeyMissing, dbkey.ErrKeyMissing},
		{"os status", osErr, dbkey.ErrKeychain},
	} {
		src := newFakeKeySource(testDBKey)
		src.existingErr = fmt.Errorf("wrapped by the store: %w", tc.err)
		useKeySource(t, src)
		for name, open := range allOpeners() {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				d, err := open(path)
				if err == nil {
					d.Close()
					t.Fatal("open succeeded without a key")
				}
				if !errors.Is(err, tc.target) {
					t.Fatalf("errors.Is(%v, %v) = false", err, tc.target)
				}
				if errors.Is(tc.err, osErr) {
					var got *dbkey.OSStatusError
					if !errors.As(err, &got) || got.Status != osErr.Status {
						t.Fatalf("errors.As OSStatusError: %v", err)
					}
				}
				if errors.Is(err, ErrWrongKey) {
					t.Fatalf("a key error read as a wrong key: %v", err)
				}
			})
		}
		if forNew, _ := src.calls(); forNew != 0 {
			t.Errorf("%s: ForNew called on an existing file", tc.name)
		}
	}
}

func TestOpen_WrongKeyIsErrWrongKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "watchtower.db")
	encryptedFixture(t, path, testDBKey)
	before := fileDigest(t, path)
	src := newFakeKeySource(nil)
	src.setKey(dir, otherDBKey)
	useKeySource(t, src)

	for name, open := range allOpeners() {
		t.Run(name, func(t *testing.T) {
			d, err := open(path)
			if err == nil {
				d.Close()
				t.Fatal("open with the wrong key succeeded")
			}
			if !errors.Is(err, ErrWrongKey) {
				t.Fatalf("want ErrWrongKey, got %v", err)
			}
			if errors.Is(err, dbkey.ErrKeyMissing) {
				t.Fatalf("a wrong key read as a missing one: %v", err)
			}
		})
	}
	if fileDigest(t, path) != before {
		t.Fatal("a wrong-key open changed the file")
	}
}

// knownSentinels are the named failures an ErrNoKeySource must never read as.
var knownSentinels = []error{
	dbkey.ErrKeyMissing, dbkey.ErrLocked, dbkey.ErrNoEntitlement, dbkey.ErrSidecarCorrupt,
	dbkey.ErrKeychain, dbkey.ErrUnsupported, dbkey.ErrCreateBusy, ErrWrongKey, ErrSchemaSetup,
	ErrMigrationInProgress, fs.ErrNotExist,
}

func TestOpenExisting_EncryptedWithoutSourceIsErrNoKeySource(t *testing.T) {
	useKeySource(t, nil)
	dir := t.TempDir()
	path := filepath.Join(dir, "watchtower.db")
	encryptedFixture(t, path, testDBKey)
	side := filepath.Join(dir, "agentlog.db")
	encryptedFixture(t, side, testDBKey)
	before, sideBefore := fileDigest(t, path), fileDigest(t, side)

	check := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("an encrypted file opened with no key source")
		}
		if !errors.Is(err, ErrNoKeySource) {
			t.Fatalf("want ErrNoKeySource, got %v", err)
		}
		for _, s := range knownSentinels {
			if errors.Is(err, s) {
				t.Fatalf("ErrNoKeySource chain reaches %v: %v", s, err)
			}
		}
	}
	if errors.Unwrap(ErrNoKeySource) != nil {
		t.Fatal("ErrNoKeySource wraps another error")
	}
	for name, open := range allOpeners() {
		t.Run(name, func(t *testing.T) {
			d, err := open(path)
			if err == nil {
				d.Close()
			}
			check(t, err)
		})
	}
	t.Run("OpenSidecar Keyed", func(t *testing.T) {
		d, err := OpenSidecar(side, sidecarMigrations, Keyed())
		if err == nil {
			d.Close()
		}
		check(t, err)
	})
	t.Run("RunSchemaUpgrade", func(t *testing.T) {
		check(t, RunSchemaUpgrade(path))
	})
	if fileDigest(t, path) != before || fileDigest(t, side) != sideBefore {
		t.Fatal("a refused open changed the file")
	}
}

func TestOpenSidecar_KeyedBesidePlaintextMainStaysPlaintext(t *testing.T) {
	src := newFakeKeySource(testDBKey)
	useKeySource(t, src)
	dir := t.TempDir()
	main, err := Open(filepath.Join(dir, "watchtower.db")) // seeded: plaintext
	if err != nil {
		t.Fatal(err)
	}
	_ = main.Close()

	side := filepath.Join(dir, "agentlog.db")
	d, err := OpenSidecar(side, sidecarMigrations, Keyed())
	if err != nil {
		t.Fatalf("OpenSidecar: %v", err)
	}
	_ = d.Close()
	if got := classify(t, side); got != dbfile.Plaintext {
		t.Fatalf("sidecar is %v, want plaintext", got)
	}
	if forNew, existing := src.calls(); forNew != 0 || existing != 0 {
		t.Fatalf("source asked: ForNew %d, Existing %d", forNew, existing)
	}
}

func TestOpenSidecar_KeyedBesideEncryptedMainIsKeyed(t *testing.T) {
	dir := t.TempDir()
	encryptedFixture(t, filepath.Join(dir, "watchtower.db"), testDBKey)
	src := newFakeKeySource(otherDBKey)
	src.setKey(dir, testDBKey)
	useKeySource(t, src)

	side := filepath.Join(dir, "agentlog.db")
	d, err := OpenSidecar(side, sidecarMigrations, Keyed())
	if err != nil {
		t.Fatalf("OpenSidecar: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO s (v) VALUES (7)`); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	if got := classify(t, side); got != dbfile.Encrypted {
		t.Fatalf("sidecar is %v, want encrypted", got)
	}
	if forNew, _ := src.calls(); forNew != 1 {
		t.Fatalf("ForNew calls = %d, want 1", forNew)
	}
	// The workspace's one key opens it.
	var v int
	if err := rawOpen(t, side, testDBKey).QueryRow(`SELECT v FROM s`).Scan(&v); err != nil || v != 7 {
		t.Fatalf("read with the workspace key: (%d, %v)", v, err)
	}
	// A reopen asks Existing only.
	d, err = OpenSidecar(side, sidecarMigrations, Keyed())
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	_ = d.Close()
	if forNew, _ := src.calls(); forNew != 1 {
		t.Fatalf("reopen called ForNew: %d calls", forNew)
	}
}

func TestOpenSidecar_UnkeyedNeverAsksSource(t *testing.T) {
	dir := t.TempDir()
	encryptedFixture(t, filepath.Join(dir, "watchtower.db"), testDBKey)
	src := newFakeKeySource(testDBKey)
	src.setKey(dir, testDBKey)
	useKeySource(t, src)

	side := filepath.Join(dir, "hubstate.db")
	for range 2 {
		d, err := OpenSidecar(side, sidecarMigrations)
		if err != nil {
			t.Fatalf("OpenSidecar: %v", err)
		}
		_ = d.Close()
	}
	if got := classify(t, side); got != dbfile.Plaintext {
		t.Fatalf("unkeyed sidecar is %v, want plaintext", got)
	}
	if forNew, existing := src.calls(); forNew != 0 || existing != 0 {
		t.Fatalf("source asked: ForNew %d, Existing %d", forNew, existing)
	}
}

func TestCompact_EncryptedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "watchtower.db")
	encryptedFixture(t, path, testDBKey)
	src := newFakeKeySource(nil)
	src.setKey(dir, testDBKey)
	useKeySource(t, src)
	stubFreeDisk(t, 1<<50)

	checkCompactPreservesRowids(t, path)
	if got := classify(t, path); got != dbfile.Encrypted {
		t.Fatalf("compacted file is %v, want encrypted", got)
	}
	if err := VerifyKey(path, testDBKey); err != nil {
		t.Fatalf("the workspace key no longer opens the compacted file: %v", err)
	}
}

func TestRunSchemaUpgrade_EncryptedFile(t *testing.T) {
	// A legacy file at the tip: one table, user_version 73, no goose table.
	legacy := filepath.Join(t.TempDir(), "legacy.db")
	raw := rawOpen(t, legacy, nil)
	for _, stmt := range []string{`CREATE TABLE workspace (id TEXT)`, fmt.Sprintf(`PRAGMA user_version = %d`, legacySchemaTip)} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	_ = raw.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "watchtower.db")
	exportFile(t, legacy, nil, path, testDBKey)

	src := newFakeKeySource(nil)
	src.setKey(dir, testDBKey)
	useKeySource(t, src)
	if err := RunSchemaUpgrade(path); err != nil {
		t.Fatalf("RunSchemaUpgrade: %v", err)
	}
	var applied int
	if err := rawOpen(t, path, testDBKey).QueryRow(`SELECT count(*) FROM goose_db_version`).Scan(&applied); err != nil || applied != 2 {
		t.Fatalf("goose baseline: (%d, %v)", applied, err)
	}
	if got := classify(t, path); got != dbfile.Encrypted {
		t.Fatalf("upgraded file is %v, want encrypted", got)
	}
	if forNew, _ := src.calls(); forNew != 0 {
		t.Fatalf("RunSchemaUpgrade called ForNew %d times", forNew)
	}

	src.setKey(dir, otherDBKey)
	if err := RunSchemaUpgrade(path); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("wrong key: want ErrWrongKey, got %v", err)
	}
}

func TestVerifyKey_RightWrongPlaintext(t *testing.T) {
	dir := t.TempDir()
	enc := filepath.Join(dir, "watchtower.db")
	encryptedFixture(t, enc, testDBKey)
	// Put the file in WAL mode, as every opened database is.
	src := newFakeKeySource(nil)
	src.setKey(dir, testDBKey)
	useKeySource(t, src)
	d, err := Open(enc)
	if err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	plain := plaintextFixture(t)

	type stamp struct {
		size  int64
		mtime time.Time
	}
	stat := func(p string) stamp {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return stamp{fi.Size(), fi.ModTime()}
	}
	encBefore, plainBefore := stat(enc), stat(plain)

	if err := VerifyKey(enc, testDBKey); err != nil {
		t.Errorf("right key: %v", err)
	}
	if err := VerifyKey(enc, otherDBKey); !errors.Is(err, ErrWrongKey) {
		t.Errorf("other key: want ErrWrongKey, got %v", err)
	}
	if err := VerifyKey(plain, testDBKey); !errors.Is(err, ErrWrongKey) {
		t.Errorf("plaintext file: want ErrWrongKey, got %v", err)
	}
	if stat(enc) != encBefore || stat(plain) != plainBefore {
		t.Fatal("VerifyKey wrote to a file")
	}
}

// exportSource builds a plaintext source with the tables VerifyCopy counts
// and returns its path.
func exportSource(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "src.db")
	d := rawOpen(t, path, nil)
	for _, stmt := range []string{
		`CREATE TABLE goose_db_version (id INTEGER PRIMARY KEY, version_id INTEGER, is_applied INTEGER)`,
		`INSERT INTO goose_db_version (version_id, is_applied) VALUES (0, 1), (1, 1), (42, 1)`,
		`CREATE TABLE messages (id INTEGER PRIMARY KEY, text TEXT)`,
		`CREATE TABLE chat_messages (id INTEGER PRIMARY KEY)`,
		`INSERT INTO messages (text) VALUES ('one'), ('two'), ('three')`,
		`INSERT INTO chat_messages DEFAULT VALUES`,
		`PRAGMA user_version = 73`,
	} {
		if _, err := d.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_ = d.Close()
	return path
}

func readCopy(t *testing.T, path string, key []byte) (texts string, userVersion int) {
	t.Helper()
	d := rawOpen(t, path, key)
	rows, err := d.Query(`SELECT text FROM messages ORDER BY id`)
	if err != nil {
		t.Fatalf("reading the copy: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		got = append(got, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`PRAGMA user_version`).Scan(&userVersion); err != nil {
		t.Fatal(err)
	}
	return strings.Join(got, ","), userVersion
}

// verifyCopy runs VerifyCopy between src (srcKey) and dst (key).
func verifyCopy(t *testing.T, src string, srcKey []byte, dst string, key []byte) error {
	t.Helper()
	ctx := context.Background()
	s, err := rawOpen(t, src, srcKey).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	d, err := rawOpen(t, dst, key).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	return VerifyCopy(ctx, s, d)
}

func TestExportEncrypted_RoundTrip(t *testing.T) {
	src := exportSource(t)
	dir := t.TempDir()

	t.Run("plaintext source", func(t *testing.T) {
		dst := filepath.Join(dir, "a.db")
		exportFile(t, src, nil, dst, testDBKey)
		if got := classify(t, dst); got != dbfile.Encrypted {
			t.Fatalf("copy is %v, want encrypted", got)
		}
		texts, uv := readCopy(t, dst, testDBKey)
		if texts != "one,two,three" || uv != 73 {
			t.Fatalf("copy = (%q, user_version %d)", texts, uv)
		}
		if err := verifyCopy(t, src, nil, dst, testDBKey); err != nil {
			t.Fatalf("VerifyCopy: %v", err)
		}
	})
	t.Run("keyed source", func(t *testing.T) {
		keyedSrc := filepath.Join(dir, "keyed-src.db")
		exportFile(t, src, nil, keyedSrc, otherDBKey)
		dst := filepath.Join(dir, "b.db")
		exportFile(t, keyedSrc, otherDBKey, dst, testDBKey)
		texts, uv := readCopy(t, dst, testDBKey)
		if texts != "one,two,three" || uv != 73 {
			t.Fatalf("copy = (%q, user_version %d)", texts, uv)
		}
		if err := verifyCopy(t, keyedSrc, otherDBKey, dst, testDBKey); err != nil {
			t.Fatalf("VerifyCopy: %v", err)
		}
	})
	t.Run("refuses an existing destination", func(t *testing.T) {
		dst := filepath.Join(dir, "a.db")
		before := fileDigest(t, dst)
		ctx := context.Background()
		conn, err := rawOpen(t, src, nil).Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		if err := ExportEncrypted(ctx, conn, dst, otherDBKey); err == nil {
			t.Fatal("ExportEncrypted over an existing file succeeded")
		}
		if fileDigest(t, dst) != before {
			t.Fatal("the existing destination changed")
		}
	})
}

func TestExportEncrypted_BoundParametersOnly(t *testing.T) {
	src := exportSource(t)
	key := bytes.Repeat([]byte{'\''}, sqlcipher.KeyLen)
	dst := filepath.Join(t.TempDir(), "it's'; DROP TABLE messages; --.db")
	exportFile(t, src, nil, dst, key)
	texts, uv := readCopy(t, dst, key)
	if texts != "one,two,three" || uv != 73 {
		t.Fatalf("copy = (%q, user_version %d)", texts, uv)
	}
	if t2, _ := readCopy(t, src, nil); t2 != "one,two,three" {
		t.Fatalf("the source changed: %q", t2)
	}
}

func TestVerifyCopy_DetectsMissingTable(t *testing.T) {
	src := exportSource(t)
	dst := filepath.Join(t.TempDir(), "copy.db")
	exportFile(t, src, nil, dst, testDBKey)
	if _, err := rawOpen(t, dst, testDBKey).Exec(`DROP TABLE chat_messages`); err != nil {
		t.Fatal(err)
	}
	if err := verifyCopy(t, src, nil, dst, testDBKey); err == nil {
		t.Fatal("VerifyCopy accepted a copy missing a table")
	}
}

func TestVerifyCopy_DetectsCountMismatch(t *testing.T) {
	src := exportSource(t)
	dst := filepath.Join(t.TempDir(), "copy.db")
	exportFile(t, src, nil, dst, testDBKey)
	if _, err := rawOpen(t, dst, testDBKey).Exec(`DELETE FROM messages WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	err := verifyCopy(t, src, nil, dst, testDBKey)
	if err == nil || !strings.Contains(err.Error(), "messages") {
		t.Fatalf("VerifyCopy: want a messages count mismatch, got %v", err)
	}
}

// The openers that never create never ask for a new key, even for a path
// with no file.
func TestOpenExisting_AbsentFileNeverAsksForNew(t *testing.T) {
	src := newFakeKeySource(testDBKey)
	useKeySource(t, src)
	dir := t.TempDir()
	path := filepath.Join(dir, "watchtower.db")
	for name, open := range existingOpeners() {
		t.Run(name, func(t *testing.T) {
			if d, err := open(path); err == nil {
				d.Close()
				t.Fatal("opened a missing file")
			}
		})
	}
	upgraded := filepath.Join(dir, "upgrade", "watchtower.db")
	if err := os.MkdirAll(filepath.Dir(upgraded), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RunSchemaUpgrade(upgraded); err != nil {
		t.Fatalf("RunSchemaUpgrade of a new path: %v", err)
	}
	if forNew, existing := src.calls(); forNew != 0 || existing != 0 {
		t.Fatalf("source asked: ForNew %d, Existing %d", forNew, existing)
	}
}

// A keyed connection fails at its open with ErrWrongKey, whatever its DSN
// runs first: here none, so only the connector's own read of sqlite_master
// meets the wrong key.
func TestKeyedConnector_WrongKeyFailsAtConnect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	encryptedFixture(t, path, testDBKey)
	c := withKey(&sqlcipher.Connector{Path: path}, path, func() ([]byte, error) { return bytes.Clone(otherDBKey), nil })
	conn, err := c.Connect(context.Background())
	if err == nil {
		_ = conn.Close()
		t.Fatal("Connect with the wrong key succeeded")
	}
	if !errors.Is(err, ErrWrongKey) {
		t.Fatalf("want ErrWrongKey, got %v", err)
	}
}
