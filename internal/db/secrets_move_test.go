package db

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"watchtower/internal/dbkey"
	"watchtower/internal/fsutil"
	"watchtower/internal/secretstore"
	"watchtower/internal/sqlcipher"
)

// hookBackend is the real backend with single steps replaced (nil: the real
// one), so a test can fail the move at one point.
type hookBackend struct {
	secretstore.Backend
	get func(dir string, k secretstore.Kind, id int64) ([]byte, time.Time, error)
	put func(dir string, k secretstore.Kind, id int64, value []byte, unlessNewer time.Time) (bool, error)
}

func (h *hookBackend) Get(dir string, k secretstore.Kind, id int64) ([]byte, time.Time, error) {
	if h.get != nil {
		return h.get(dir, k, id)
	}
	return h.Backend.Get(dir, k, id)
}

func (h *hookBackend) Put(dir string, k secretstore.Kind, id int64, value []byte, unlessNewer time.Time) (bool, error) {
	if h.put != nil {
		return h.put(dir, k, id, value, unlessNewer)
	}
	return h.Backend.Put(dir, k, id, value, unlessNewer)
}

// moveFixture is a workspace with its installed backend and one item.
type moveFixture struct {
	item secretstore.Item
	db   *DB
	keys *fakeKeySource
	hook *hookBackend
	log  *bytes.Buffer
}

func newMoveFixture(t *testing.T) *moveFixture {
	t.Helper()
	dir, d := secretWorkspace(t)
	ks := newFakeKeySource(testDBKey)
	f := &moveFixture{
		item: secretstore.Item{Dir: dir, Kind: secretstore.SlackToken, AccountID: 1},
		db:   d, keys: ks,
		hook: &hookBackend{Backend: testSecretBackend(ks)},
		log:  &bytes.Buffer{},
	}
	installSecretBackend(t, f.hook)
	log.SetOutput(f.log)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return f
}

func installSecretBackend(t *testing.T, b secretstore.Backend) {
	t.Helper()
	previous := secretstore.SetBackend(b)
	t.Cleanup(func() { secretstore.SetBackend(previous) })
}

func oldFilePath(i secretstore.Item) string {
	return filepath.Join(i.Dir, i.Kind.FileName(i.AccountID))
}

// writeOldFile writes i's file as an older Watchtower left it at that time.
func writeOldFile(t *testing.T, i secretstore.Item, value string, at time.Time) {
	t.Helper()
	if err := os.WriteFile(oldFilePath(i), []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oldFilePath(i), at, at); err != nil {
		t.Fatal(err)
	}
}

func hourAgo() time.Time { return time.Now().Add(-time.Hour) }

func wantLoad(t *testing.T, i secretstore.Item, want string) {
	t.Helper()
	got, err := i.Load()
	if err != nil || string(got) != want {
		t.Fatalf("Load = %q, %v; want %q", got, err, want)
	}
}

// wantOldFile checks the old file's content; "" means it is gone.
func wantOldFile(t *testing.T, i secretstore.Item, want string) {
	t.Helper()
	got, err := os.ReadFile(oldFilePath(i))
	switch {
	case want == "" && !errors.Is(err, fs.ErrNotExist):
		t.Fatalf("the old file is still there: %v", err)
	case want != "" && (err != nil || string(got) != want):
		t.Fatalf("the old file holds %q, %v; want %q", got, err, want)
	}
}

// wantRow checks the row through the real backend; "" means there is none.
func (f *moveFixture) wantRow(t *testing.T, want string) {
	t.Helper()
	got, _, err := f.hook.Backend.Get(f.item.Dir, f.item.Kind, f.item.AccountID)
	switch {
	case want == "" && !errors.Is(err, fs.ErrNotExist):
		t.Fatalf("the row holds %q, %v; want none", got, err)
	case want != "" && (err != nil || string(got) != want):
		t.Fatalf("the row holds %q, %v; want %q", got, err, want)
	}
}

// F1.
func TestMoveCrashBeforeCommit(t *testing.T) {
	f := newMoveFixture(t)
	writeOldFile(t, f.item, secretSample, hourAgo())
	f.hook.put = func(_ string, k secretstore.Kind, id int64, _ []byte, _ time.Time) (bool, error) {
		return false, secretError("saving", k, id, errors.New("stopped"))
	}
	wantLoad(t, f.item, secretSample)
	wantOldFile(t, f.item, secretSample)
	f.wantRow(t, "")

	f.hook.put = nil
	wantLoad(t, f.item, secretSample)
	wantOldFile(t, f.item, "")
	f.wantRow(t, secretSample)
}

// F2.
func TestMoveCrashBeforeDelete(t *testing.T) {
	f := newMoveFixture(t)
	writeOldFile(t, f.item, secretSample, hourAgo())
	mustPut(t, f.hook, f.item.Dir, f.item.Kind, f.item.AccountID, secretSample2)
	wantLoad(t, f.item, secretSample2)
	wantOldFile(t, f.item, "")
	f.wantRow(t, secretSample2)
}

// F3.
func TestMoveReadBackMismatch(t *testing.T) {
	t.Run("other bytes", func(t *testing.T) {
		f := newMoveFixture(t)
		writeOldFile(t, f.item, secretSample, hourAgo())
		f.hook.get = func(dir string, k secretstore.Kind, id int64) ([]byte, time.Time, error) {
			_, at, err := f.hook.Backend.Get(dir, k, id)
			return []byte("something-else"), at, err
		}
		wantLoad(t, f.item, secretSample)
		wantOldFile(t, f.item, secretSample)
		got := f.log.String()
		if strings.Count(got, "\n") != 1 || !strings.Contains(got, "slack_token") {
			t.Fatalf("log = %q, want one line naming the sign-in", got)
		}
		if strings.Contains(got, "acme") || strings.Contains(got, "something-else") {
			t.Fatalf("the log holds a value: %q", got)
		}
	})
	t.Run("a sign-in made meanwhile wins", func(t *testing.T) {
		f := newMoveFixture(t)
		writeOldFile(t, f.item, secretSample, hourAgo())
		f.hook.get = func(string, secretstore.Kind, int64) ([]byte, time.Time, error) {
			return []byte(secretSample2), time.Now().Add(time.Hour), nil
		}
		wantLoad(t, f.item, secretSample2)
		wantOldFile(t, f.item, "")
		if f.log.Len() != 0 {
			t.Fatalf("log = %q, want nothing", f.log)
		}
	})
}

// F4.
func TestMoveUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(t *testing.T, f *moveFixture) (end func())
	}{
		{"busy", func(t *testing.T, f *moveFixture) func() {
			tx, err := f.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			return func() { _ = tx.Rollback() }
		}},
		{"disk full", func(_ *testing.T, f *moveFixture) func() {
			f.hook.put = func(_ string, k secretstore.Kind, id int64, _ []byte, _ time.Time) (bool, error) {
				return false, secretError("saving", k, id, sqlcipher.Error{Code: sqlcipher.ErrFull})
			}
			return func() { f.hook.put = nil }
		}},
		{"key unavailable", func(_ *testing.T, f *moveFixture) func() {
			f.keys.existingErr, f.keys.forNewErr = dbkey.ErrLocked, dbkey.ErrLocked
			return func() { f.keys.existingErr, f.keys.forNewErr = nil, nil }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMoveFixture(t)
			writeOldFile(t, f.item, secretSample, hourAgo())
			end := tc.start(t, f)
			defer end()
			wantLoad(t, f.item, secretSample)
			wantOldFile(t, f.item, secretSample)
			end()
			f.wantRow(t, "")
			wantLoad(t, f.item, secretSample)
			wantOldFile(t, f.item, "")
		})
	}
	// A newer row that cannot be read now keeps the file too.
	t.Run("key unavailable beside a newer row", func(t *testing.T) {
		f := newMoveFixture(t)
		writeOldFile(t, f.item, secretSample, hourAgo())
		mustPut(t, f.hook, f.item.Dir, f.item.Kind, f.item.AccountID, secretSample2)
		f.keys.existingErr = dbkey.ErrLocked
		wantUnavailable(t, f.item)
		if err := f.item.CheckWritable(); !errors.Is(err, secretstore.ErrUnavailable) {
			t.Fatalf("CheckWritable = %v, want ErrUnavailable", err)
		}
		wantOldFile(t, f.item, secretSample)
		f.keys.existingErr = nil
		wantLoad(t, f.item, secretSample2)
		wantOldFile(t, f.item, "")
	})
}

// F5.
func TestMoveNewerFileWins(t *testing.T) {
	f := newMoveFixture(t)
	mustPut(t, f.hook, f.item.Dir, f.item.Kind, f.item.AccountID, secretSample)
	writeOldFile(t, f.item, secretSample2, time.Now().Add(time.Hour))
	wantLoad(t, f.item, secretSample2)
	wantOldFile(t, f.item, "")
	f.wantRow(t, secretSample2)

	_, at, err := f.hook.Get(f.item.Dir, f.item.Kind, f.item.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	writeOldFile(t, f.item, secretSample, at)
	wantLoad(t, f.item, secretSample2)
	wantOldFile(t, f.item, "")
	f.wantRow(t, secretSample2)
}

// A row whose key was lost never lets the move delete the readable file.
func TestMoveReplacesARowThatNoLongerOpens(t *testing.T) {
	f := newMoveFixture(t)
	writeOldFile(t, f.item, secretSample, hourAgo())
	mustPut(t, f.hook, f.item.Dir, f.item.Kind, f.item.AccountID, secretSample2)
	if _, err := f.db.Exec(`UPDATE account_secrets SET sealed = x'01'`); err != nil {
		t.Fatal(err)
	}
	wantLoad(t, f.item, secretSample)
	wantOldFile(t, f.item, "")
	f.wantRow(t, secretSample)
}

// F6: another process holds the account's lock.
func TestMoveTwoProcesses(t *testing.T) {
	f := newMoveFixture(t)
	writeOldFile(t, f.item, secretSample, hourAgo())
	release := holdLockInChild(t, oldFilePath(f.item)+".lock")
	wantLoad(t, f.item, secretSample)
	wantOldFile(t, f.item, secretSample)
	f.wantRow(t, "")

	release()
	wantLoad(t, f.item, secretSample)
	wantOldFile(t, f.item, "")
	if n := count(t, f.db, `SELECT COUNT(*) FROM account_secrets`); n != 1 {
		t.Fatalf("%d rows, want 1", n)
	}
}

// lockHolderEnv makes the test binary hold the named lock file (TestMain).
const lockHolderEnv = "DB_TEST_LOCK_HOLDER"

// runLockHolder is the child side of holdLockInChild: it says when it has
// the lock and keeps it until its stdin ends.
func runLockHolder(path string) int {
	unlock, err := fsutil.LockFile(context.Background(), path)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer unlock()
	fmt.Println("held")
	_, _ = io.Copy(io.Discard, os.Stdin)
	return 0
}

// holdLockInChild holds path's lock in another process until release.
func holdLockInChild(t *testing.T, path string) (release func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), lockHolderEnv+"="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := false
	release = func() {
		if !done {
			done = true
			_ = stdin.Close()
			_ = cmd.Wait()
		}
	}
	t.Cleanup(func() {
		if !done {
			_ = cmd.Process.Kill()
		}
		release()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || line != "held\n" {
		t.Fatalf("the lock holder said %q, %v", line, err)
	}
	return release
}

// F7.
func TestLoadUnderOwnLock(t *testing.T) {
	f := newMoveFixture(t)
	writeOldFile(t, f.item, secretSample, hourAgo())
	unlock, err := f.item.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	wantLoad(t, f.item, secretSample)
	wantOldFile(t, f.item, secretSample)
	if err := f.item.Save([]byte(secretSample2)); err != nil {
		t.Fatal(err)
	}
	wantOldFile(t, f.item, "")
	wantLoad(t, f.item, secretSample2)

	// The newer of the two, with the lock still held.
	writeOldFile(t, f.item, secretSample, hourAgo())
	wantLoad(t, f.item, secretSample2)
	writeOldFile(t, f.item, secretSample, time.Now().Add(time.Hour))
	wantLoad(t, f.item, secretSample)

	if err := f.item.CheckWritable(); err != nil {
		t.Fatal(err)
	}
	wantOldFile(t, f.item, "")
	f.wantRow(t, secretSample)
}

// What an older Watchtower saves during the move is the newer sign-in: this
// Load returns it already, and the next one moves it.
func TestMoveKeepsAFileChangedMeanwhile(t *testing.T) {
	f := newMoveFixture(t)
	writeOldFile(t, f.item, secretSample, hourAgo())
	f.hook.get = func(dir string, k secretstore.Kind, id int64) ([]byte, time.Time, error) {
		writeOldFile(t, f.item, secretSample2, time.Now().Add(time.Hour))
		return f.hook.Backend.Get(dir, k, id)
	}
	wantLoad(t, f.item, secretSample2)
	wantOldFile(t, f.item, secretSample2)

	f.hook.get = nil
	wantLoad(t, f.item, secretSample2)
	wantOldFile(t, f.item, "")
}

func TestExistsAndDeleteSeeTheOldFile(t *testing.T) {
	f := newMoveFixture(t)
	writeOldFile(t, f.item, secretSample, hourAgo())
	if has, err := f.item.Exists(); err != nil || !has {
		t.Fatalf("Exists with the file alone = %v, %v", has, err)
	}
	mustPut(t, f.hook, f.item.Dir, f.item.Kind, f.item.AccountID, secretSample2)
	if err := f.item.Delete(); err != nil {
		t.Fatal(err)
	}
	wantOldFile(t, f.item, "")
	f.wantRow(t, "")
	if has, err := f.item.Exists(); err != nil || has {
		t.Fatalf("Exists after Delete = %v, %v", has, err)
	}
}

// F16.
func TestMoveAllEveryKind(t *testing.T) {
	f := newMoveFixture(t)
	bad := secretstore.Item{Dir: f.item.Dir, Kind: secretstore.JiraToken, AccountID: 3}
	for _, k := range secretstore.Kinds() {
		i := secretstore.Item{Dir: f.item.Dir, Kind: k, AccountID: 3}
		if i == bad {
			// Unreadable whoever runs the test, root too.
			if err := os.Mkdir(oldFilePath(i), 0o700); err != nil {
				t.Fatal(err)
			}
			continue
		}
		writeOldFile(t, i, `{"kind":"`+string(k)+`"}`, hourAgo())
	}
	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	if n := secretstore.MoveAll(f.item.Dir, logf); n != len(secretstore.Kinds())-1 {
		t.Fatalf("MoveAll = %d, want %d; %v", n, len(secretstore.Kinds())-1, lines)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "jira_token") {
		t.Fatalf("log = %q, want one line on the unreadable file", lines)
	}
	for _, k := range secretstore.Kinds() {
		i := secretstore.Item{Dir: f.item.Dir, Kind: k, AccountID: 3}
		if i == bad {
			if _, err := os.Stat(oldFilePath(i)); err != nil {
				t.Fatalf("the unreadable file: %v", err)
			}
			continue
		}
		wantOldFile(t, i, "")
		got, _, err := f.hook.Get(i.Dir, i.Kind, i.AccountID)
		if err != nil || string(got) != `{"kind":"`+string(k)+`"}` {
			t.Fatalf("%s = %q, %v", k, got, err)
		}
	}
	const rows = `SELECT COALESCE(group_concat(kind || account_id || hex(sealed) || updated_at), '')
		FROM (SELECT * FROM account_secrets ORDER BY kind)`
	var before, after string
	if err := f.db.QueryRow(rows).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if n := secretstore.MoveAll(f.item.Dir, logf); n != 0 {
		t.Fatalf("the second MoveAll = %d, want 0", n)
	}
	if err := f.db.QueryRow(rows).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before == "" || before != after {
		t.Fatal("the second MoveAll changed a row")
	}
}

// A file whose account is gone moves too: nothing readable stays behind.
func TestMoveAllTakesAnOrphanFile(t *testing.T) {
	f := newMoveFixture(t)
	orphan := secretstore.Item{Dir: f.item.Dir, Kind: secretstore.LinearToken, AccountID: 404}
	writeOldFile(t, orphan, secretSample, hourAgo())
	if n := secretstore.MoveAll(f.item.Dir, t.Logf); n != 1 {
		t.Fatalf("MoveAll = %d, want 1", n)
	}
	wantOldFile(t, orphan, "")
	wantLoad(t, orphan, secretSample)
}

// P2: no saved value is readable anywhere in the workspace folder.
func TestMarkerIsNowhereOnDisk(t *testing.T) {
	const marker = "acme-marker-7f3a"
	for _, encrypted := range []bool{false, true} {
		t.Run(fmt.Sprintf("encrypted=%v", encrypted), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, mainDBFile)
			ks := newFakeKeySource(testDBKey)
			if encrypted {
				encryptedFixture(t, path, testDBKey)
			} else {
				makePlaintext(t, path)
			}
			ks.setKey(dir, testDBKey)
			useKeySource(t, ks)
			// Kept open, so the last writes are still in the -wal.
			d, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = d.Close() })
			if err := d.Ping(); err != nil {
				t.Fatal(err)
			}
			installSecretBackend(t, NewSecretBackend(nil))
			for _, k := range secretstore.Kinds() {
				i := secretstore.Item{Dir: dir, Kind: k, AccountID: 1}
				writeOldFile(t, i, `{"value":"`+marker+`-old"}`, hourAgo())
				wantLoad(t, i, `{"value":"`+marker+`-old"}`)
				if err := i.Save([]byte(`{"value":"` + marker + `"}`)); err != nil {
					t.Fatal(err)
				}
			}
			searched := map[string]bool{}
			err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
				if err != nil || e.IsDir() {
					return err
				}
				b, err := os.ReadFile(p) //nolint:gosec // the test reads its own temp folder
				if bytes.Contains(b, []byte(marker)) {
					t.Errorf("%s holds the marker", e.Name())
				}
				searched[e.Name()] = len(b) > 0
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if !searched[mainDBFile] || !searched[mainDBFile+"-wal"] {
				t.Fatalf("searched %v, want the database and its -wal", searched)
			}
		})
	}
}

// makePlaintext makes path a migrated plaintext database.
func makePlaintext(t *testing.T, path string) {
	t.Helper()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}
