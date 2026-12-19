package db

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"watchtower/internal/dbfile"
	"watchtower/internal/sqlcipher"
)

// The header decides per connection (spec R2): a pool opened on a plaintext
// file keeps working after the file is encrypted underneath it, because each
// new connection reads the header and opens keyed or plaintext.

// dropIdle makes every statement of d run on a fresh connection, so the next
// query opens one through the connector and reads the header again.
func dropIdle(d interface{ SetMaxIdleConns(int) }) { d.SetMaxIdleConns(0) }

// removeSidecars removes path's -wal and -shm, which only an open connection
// needs; callers hold none.
func removeSidecars(t *testing.T, path string) {
	t.Helper()
	for _, s := range []string{"-wal", "-shm"} {
		if err := os.Remove(path + s); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

// encryptUnderneath replaces the plaintext file at path with an encrypted
// export of it under key (ExportEncrypted + rename), as the swap does. No
// connection of the caller's handles may be open on path.
func encryptUnderneath(t *testing.T, path string, key []byte) {
	t.Helper()
	tmp := path + ".encrypting"
	d := rawOpen(t, path, nil)
	ctx := context.Background()
	conn, err := d.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := ExportEncrypted(ctx, conn, tmp, key); err != nil {
		t.Fatalf("ExportEncrypted: %v", err)
	}
	_ = conn.Close()
	_ = d.Close()
	removeSidecars(t, path)
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	if got := classify(t, path); got != dbfile.Encrypted {
		t.Fatalf("after the swap the file is %v", got)
	}
}

// copyFile copies src over dst (a restore or a re-swap between two prepared
// states of one database).
func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	removeSidecars(t, dst)
	if err := os.WriteFile(dst+".tmp", b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dst+".tmp", dst); err != nil {
		t.Fatal(err)
	}
}

// schemaTables is the number of tables, the rows every test compares before
// and after the swap.
func schemaTables(t *testing.T, q interface {
	QueryRow(string, ...any) *sql.Row
}) int {
	t.Helper()
	var n int
	if err := q.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table'`).Scan(&n); err != nil {
		t.Fatalf("reading sqlite_master: %v", err)
	}
	return n
}

// plaintextWorkspace is a plaintext watchtower.db in its own directory, with
// a counting key source installed that knows the directory's key.
func plaintextWorkspace(t *testing.T) (path string, src *fakeKeySource) {
	t.Helper()
	dir := t.TempDir()
	path = filepath.Join(dir, "watchtower.db")
	copyFile(t, plaintextFixture(t), path)
	src = newFakeKeySource(nil)
	src.setKey(dir, testDBKey)
	useKeySource(t, src)
	return path, src
}

// assertKeysAfterEncryption is the shared body of the per-opener tests.
func assertKeysAfterEncryption(t *testing.T, open func(path string) (*DB, error)) {
	t.Helper()
	path, _ := plaintextWorkspace(t)
	d, err := open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	dropIdle(d)
	before := schemaTables(t, d)
	if d.Keyed() {
		t.Fatal("Keyed() = true on a plaintext open")
	}
	encryptUnderneath(t, path, testDBKey)
	if got := schemaTables(t, d); got != before {
		t.Fatalf("after encryption: %d tables, want %d", got, before)
	}
	if !d.Keyed() {
		t.Error("Keyed() = false after a connection opened keyed")
	}
}

func TestOpen_KeysNewConnectionsAfterEncryption(t *testing.T) {
	assertKeysAfterEncryption(t, Open)
}

func TestOpenExisting_KeysNewConnectionsAfterEncryption(t *testing.T) {
	openers := existingOpeners()
	openers["OpenReadOnly"] = func(p string) (*DB, error) { return OpenReadOnly(p, time.Second) }
	for name, open := range openers {
		t.Run(name, func(t *testing.T) { assertKeysAfterEncryption(t, open) })
	}
}

func TestOpenSidecar_KeysNewConnectionsAfterEncryption(t *testing.T) {
	path, _ := plaintextWorkspace(t)
	side := filepath.Join(filepath.Dir(path), "agentlog.db")
	d, err := OpenSidecar(side, sidecarMigrations, Keyed())
	if err != nil {
		t.Fatalf("OpenSidecar: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if got := classify(t, side); got != dbfile.Plaintext {
		t.Fatalf("a keyed sidecar beside a plaintext main is %v", got)
	}
	dropIdle(d)
	before := schemaTables(t, d)
	encryptUnderneath(t, side, testDBKey)
	if got := schemaTables(t, d); got != before {
		t.Fatalf("after encryption: %d tables, want %d", got, before)
	}
}

// useClassify replaces the header seam for the test.
func useClassify(t *testing.T, f func(string) (dbfile.State, error)) {
	t.Helper()
	prev := classifyFile
	classifyFile = f
	t.Cleanup(func() { classifyFile = prev })
}

// countingConnector counts the engine connects under a headerConnector.
type countingConnector struct {
	mu sync.Mutex
	n  int
}

func (c *countingConnector) inc() {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
}

func TestHeaderConnector_NotADBRetriesOnce(t *testing.T) {
	t.Run("encrypted under a stale plaintext answer", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "watchtower.db")
		encryptedFixture(t, path, testDBKey)
		src := newFakeKeySource(nil)
		src.setKey(dir, testDBKey)
		useKeySource(t, src)
		var calls int
		useClassify(t, func(p string) (dbfile.State, error) {
			calls++
			if calls == 1 {
				return dbfile.Plaintext, nil // the file was swapped after this read
			}
			return dbfile.Classify(p)
		})
		d := sql.OpenDB(headerConnector(&sqlcipher.Connector{Path: path}, path, false))
		defer d.Close()
		if got := schemaTables(t, d); got == 0 {
			t.Fatal("no tables read")
		}
		if calls != 2 {
			t.Errorf("classified %d times, want 2 (one retry)", calls)
		}
		if _, existing := src.calls(); existing != 1 {
			t.Errorf("Existing called %d times, want 1", existing)
		}
	})
	t.Run("neither plaintext nor encrypted", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "watchtower.db")
		encryptedFixture(t, path, testDBKey)
		src := newFakeKeySource(nil)
		src.setKey(dir, testDBKey)
		useKeySource(t, src)
		var calls int
		useClassify(t, func(string) (dbfile.State, error) { calls++; return dbfile.Plaintext, nil })
		conn, err := headerConnector(&sqlcipher.Connector{Path: path}, path, false).Connect(context.Background())
		if err == nil {
			_ = conn.Close()
			t.Fatal("Connect succeeded")
		}
		var se sqlcipher.Error
		if !errors.As(err, &se) || se.Code != sqlcipher.ErrNotADB {
			t.Fatalf("want the original SQLITE_NOTADB, got %v", err)
		}
		if errors.Is(err, ErrWrongKey) {
			t.Errorf("an unkeyed failure reads as ErrWrongKey: %v", err)
		}
		if calls != 2 {
			t.Errorf("classified %d times, want 2 (no loop)", calls)
		}
		if _, existing := src.calls(); existing != 0 {
			t.Errorf("Existing called %d times, want 0", existing)
		}
	})
}

func TestHeaderConnector_NoKeySourceStillRefuses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	encryptedFixture(t, path, testDBKey)
	useKeySource(t, nil)
	conn, err := headerConnector(&sqlcipher.Connector{Path: path}, path, false).Connect(context.Background())
	if err == nil {
		_ = conn.Close()
		t.Fatal("Connect succeeded without a key source")
	}
	if !errors.Is(err, ErrNoKeySource) {
		t.Fatalf("want ErrNoKeySource, got %v", err)
	}

	// A plaintext handle whose file is encrypted underneath, no source.
	plain, _ := plaintextWorkspace(t)
	useKeySource(t, nil)
	d, err := Open(plain)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()
	dropIdle(d)
	schemaTables(t, d)
	encryptUnderneath(t, plain, testDBKey)
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&n); !errors.Is(err, ErrNoKeySource) {
		t.Fatalf("query after encryption: want ErrNoKeySource, got %v", err)
	}
}

func TestHeaderConnector_PlaintextStaysUnkeyed(t *testing.T) {
	path, src := plaintextWorkspace(t)
	for name, open := range allOpeners() {
		t.Run(name, func(t *testing.T) {
			d, err := open(path)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			defer d.Close()
			dropIdle(d)
			for range 3 {
				schemaTables(t, d)
			}
			if d.Keyed() {
				t.Error("Keyed() = true on a plaintext file")
			}
		})
	}
	if forNew, existing := src.calls(); forNew != 0 || existing != 0 {
		t.Fatalf("source asked for a plaintext file: ForNew %d, Existing %d", forNew, existing)
	}
}

// useCachePragma counts the cache pragmas connections run.
func useCachePragma(t *testing.T) *countingConnector {
	t.Helper()
	n := &countingConnector{}
	prev := cachePragma
	cachePragma = func(b CacheBudget, path string) string { n.inc(); return prev(b, path) }
	t.Cleanup(func() { cachePragma = prev })
	return n
}

func TestCacheBudget_AppliedToKeyedConnectionsOfAPlaintextHandle(t *testing.T) {
	t.Run("command", func(t *testing.T) {
		path, _ := plaintextWorkspace(t)
		d, err := Open(path)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer d.Close()
		dropIdle(d)
		if got := cacheSize(t, d); got != engineDefaultCacheSize {
			t.Fatalf("plaintext cache_size = %d, want %d", got, engineDefaultCacheSize)
		}
		encryptUnderneath(t, path, testDBKey)
		if got := cacheSize(t, d); got != -65536 {
			t.Errorf("keyed connection: cache_size = %d, want -65536", got)
		}
		if got := d.CacheBudget(); got != CacheCommand {
			t.Errorf("CacheBudget() = %v, want CacheCommand", got)
		}

		other, _ := plaintextWorkspace(t)
		d2, err := Open(other)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer d2.Close()
		if got := cacheSize(t, d2); got != engineDefaultCacheSize {
			t.Errorf("another plaintext handle: cache_size = %d, want %d", got, engineDefaultCacheSize)
		}
	})
	t.Run("daemon", func(t *testing.T) {
		path, _ := plaintextWorkspace(t)
		d, err := Open(path)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer d.Close()
		dropIdle(d)
		useStatSize(t, 100<<20)
		d.SetCacheBudget(CacheDaemon)
		if got := cacheSize(t, d); got != engineDefaultCacheSize {
			t.Fatalf("plaintext cache_size = %d, want %d", got, engineDefaultCacheSize)
		}
		encryptUnderneath(t, path, testDBKey)
		if got := cacheSize(t, d); got != -102400 {
			t.Errorf("keyed connection: cache_size = %d, want -102400", got)
		}
	})
}

func TestCacheBudget_PlaintextConnectionsUnchanged(t *testing.T) {
	n := useCachePragma(t)
	path, _ := plaintextWorkspace(t)
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()
	dropIdle(d)
	for _, b := range []CacheBudget{CacheCommand, CacheDaemon} {
		d.SetCacheBudget(b)
		for range 2 {
			if got := cacheSize(t, d); got != engineDefaultCacheSize {
				t.Errorf("budget %v: cache_size = %d, want %d", b, got, engineDefaultCacheSize)
			}
		}
	}
	if d.CacheBudget() != CacheDefault {
		t.Errorf("CacheBudget() = %v on a plaintext handle, want CacheDefault", d.CacheBudget())
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.n != 0 {
		t.Errorf("%d cache pragmas ran on plaintext connections, want 0", n.n)
	}
}

// snapshots prepares a plaintext and an encrypted copy of path's database
// (the handle's connections closed), to alternate the file between.
func snapshots(t *testing.T, path string) (plain, enc string) {
	t.Helper()
	dir := t.TempDir()
	plain, enc = filepath.Join(dir, "plain"), filepath.Join(dir, "enc")
	copyFile(t, path, plain)
	d := rawOpen(t, plain, nil)
	ctx := context.Background()
	conn, err := d.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := ExportEncrypted(ctx, conn, enc, testDBKey); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	_ = d.Close()
	removeSidecars(t, plain)
	return plain, enc
}

func TestKeyed_LatchIsMonotonic(t *testing.T) {
	path, src := plaintextWorkspace(t)
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()
	dropIdle(d)
	schemaTables(t, d)
	if d.Keyed() {
		t.Fatal("Keyed() = true on a plaintext open")
	}
	plain, enc := snapshots(t, path)
	copyFile(t, enc, path)
	schemaTables(t, d)
	if !d.Keyed() {
		t.Fatal("Keyed() = false after a keyed connection")
	}
	copyFile(t, plain, path) // a restore
	schemaTables(t, d)
	if !d.Keyed() {
		t.Fatal("Keyed() went back to false after a plaintext connection")
	}

	// Concurrent readers of the latch while connections open (run with -race).
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 50 {
				_ = d.Keyed()
				_ = d.CacheBudget()
			}
		})
	}
	schemaTables(t, d)
	wg.Wait()

	// A handle opened keyed reads true from the start.
	keyedPath := filepath.Join(t.TempDir(), "watchtower.db")
	encryptedFixture(t, keyedPath, testDBKey)
	src.setKey(filepath.Dir(keyedPath), testDBKey)
	k, err := OpenExisting(keyedPath, time.Second)
	if err != nil {
		t.Fatalf("OpenExisting: %v", err)
	}
	defer k.Close()
	if !k.Keyed() {
		t.Error("Keyed() = false on a handle opened keyed")
	}
}

func TestSetCacheBudget_DoesNotReadKeyed(t *testing.T) {
	path, _ := plaintextWorkspace(t)
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()
	dropIdle(d)
	schemaTables(t, d)
	plain, enc := snapshots(t, path)

	// Set on a plaintext handle before any keyed connection.
	d.SetCacheBudget(CacheCommand)
	for i, step := range []struct {
		file string
		want int64
	}{
		{plain, engineDefaultCacheSize},
		{enc, -65536},
		{plain, engineDefaultCacheSize},
		{enc, -65536},
		{plain, engineDefaultCacheSize},
	} {
		copyFile(t, step.file, path)
		if got := cacheSize(t, d); got != step.want {
			t.Errorf("connection %d: cache_size = %d, want %d", i, got, step.want)
		}
	}

	// Changed after keyed and plaintext connections: the next keyed one
	// gets the new budget.
	useStatSize(t, 100<<20)
	d.SetCacheBudget(CacheDaemon)
	copyFile(t, plain, path)
	if got := cacheSize(t, d); got != engineDefaultCacheSize {
		t.Errorf("plaintext after the change: cache_size = %d", got)
	}
	copyFile(t, enc, path)
	if got := cacheSize(t, d); got != -102400 {
		t.Errorf("keyed after the change: cache_size = %d, want -102400", got)
	}
}

// captureSlog routes the default logger to a buffer for the test.
func captureSlog(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) lines(substr string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for line := range strings.SplitSeq(l.b.String(), "\n") {
		if strings.Contains(line, substr) {
			out = append(out, line)
		}
	}
	return out
}

const encryptedNowLine = "The database is encrypted now; new connections use its key and the encrypted cache size."

func TestHeaderConnector_LogsOncePerHandleWhenEncrypted(t *testing.T) {
	path, src := plaintextWorkspace(t)
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()
	dropIdle(d)
	schemaTables(t, d)
	buf := captureSlog(t)
	encryptUnderneath(t, path, testDBKey)
	schemaTables(t, d)
	schemaTables(t, d)
	lines := buf.lines(encryptedNowLine)
	if len(lines) != 1 {
		t.Fatalf("%d lines, want 1: %q", len(lines), lines)
	}
	if !strings.Contains(lines[0], path) {
		t.Errorf("the line does not name the path: %q", lines[0])
	}

	// A handle opened keyed logs nothing.
	keyedPath := filepath.Join(t.TempDir(), "watchtower.db")
	encryptedFixture(t, keyedPath, testDBKey)
	src.setKey(filepath.Dir(keyedPath), testDBKey)
	buf2 := captureSlog(t)
	k, err := Open(keyedPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer k.Close()
	dropIdle(k)
	schemaTables(t, k)
	schemaTables(t, k)
	if lines := buf2.lines(encryptedNowLine); len(lines) != 0 {
		t.Fatalf("a handle opened keyed logged %q", lines)
	}
}

// Several connections of one plaintext-opened handle open keyed at once:
// the latch flips once and logs once (run with -race).
func TestHeaderConnector_LogsOnceUnderConcurrentKeyedConnects(t *testing.T) {
	path, _ := plaintextWorkspace(t)
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()
	dropIdle(d)
	schemaTables(t, d)
	encryptUnderneath(t, path, testDBKey)
	buf := captureSlog(t)

	const n = 4
	d.SetMaxOpenConns(n)
	ctx := context.Background()
	conns := make([]*sql.Conn, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			c, err := d.Conn(ctx)
			if err == nil {
				err = c.PingContext(ctx)
			}
			conns[i], errs[i] = c, err
		})
	}
	wg.Wait()
	for i, c := range conns {
		if errs[i] != nil {
			t.Errorf("connection %d: %v", i, errs[i])
		}
		if c != nil {
			_ = c.Close()
		}
	}
	if !d.Keyed() {
		t.Error("Keyed() = false after keyed connections")
	}
	if lines := buf.lines(encryptedNowLine); len(lines) != 1 {
		t.Fatalf("%d lines, want 1: %q", len(lines), lines)
	}
}
