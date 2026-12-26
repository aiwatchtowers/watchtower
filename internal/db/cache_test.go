package db

import (
	"path/filepath"
	"testing"
)

// cacheSize reads the handle's PRAGMA cache_size.
func cacheSize(t *testing.T, d *DB) int64 {
	t.Helper()
	var n int64
	if err := d.QueryRow(`PRAGMA cache_size`).Scan(&n); err != nil {
		t.Fatalf("reading cache_size: %v", err)
	}
	return n
}

// openKeyed opens a new encrypted workspace database through Open.
func openKeyed(t *testing.T) *DB {
	t.Helper()
	useKeySource(t, newFakeKeySource(testDBKey))
	path := filepath.Join(t.TempDir(), "ws", "watchtower.db")
	LeaveTestFileUnseeded(path)
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if !d.Keyed() {
		t.Fatal("Keyed() = false on a new keyed file")
	}
	return d
}

// plaintextDefaultCacheSize is the cache_size a fresh plaintext connection
// reports, read rather than assumed.
func plaintextDefaultCacheSize(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := rawOpen(t, plaintextFixture(t), nil).QueryRow(`PRAGMA cache_size`).Scan(&n); err != nil {
		t.Fatalf("reading the engine default: %v", err)
	}
	return n
}

// useStatSize replaces the daemon budget's file-size seam for the test.
func useStatSize(t *testing.T, size int64) {
	t.Helper()
	prev := statSize
	statSize = func(string) (int64, error) { return size, nil }
	t.Cleanup(func() { statSize = prev })
}

func TestCacheBudget_KeyedCommandIs64MiB(t *testing.T) {
	d := openKeyed(t)
	if got := d.CacheBudget(); got != CacheCommand {
		t.Errorf("CacheBudget() = %v, want CacheCommand", got)
	}
	if got := cacheSize(t, d); got != -65536 {
		t.Errorf("cache_size = %d, want -65536", got)
	}
}

func TestCacheBudget_PlaintextUnchanged(t *testing.T) {
	want := plaintextDefaultCacheSize(t)
	useKeySource(t, nil)
	d, err := Open(filepath.Join(t.TempDir(), "watchtower.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer d.Close()
	if d.Keyed() {
		t.Fatal("Keyed() = true with no key source")
	}
	if got := cacheSize(t, d); got != want {
		t.Errorf("Open: cache_size = %d, want the engine default %d", got, want)
	}
	for _, b := range []CacheBudget{CacheCommand, CacheDaemon} {
		d.SetCacheBudget(b)
		if got := d.CacheBudget(); got != CacheDefault {
			t.Errorf("SetCacheBudget(%v) on plaintext: CacheBudget() = %v, want CacheDefault", b, got)
		}
		if got := cacheSize(t, d); got != want {
			t.Errorf("SetCacheBudget(%v) on plaintext: cache_size = %d, want %d", b, got, want)
		}
	}
}

func TestCacheBudget_DaemonClamps(t *testing.T) {
	t.Run("small file", func(t *testing.T) {
		d := openKeyed(t)
		d.SetCacheBudget(CacheDaemon)
		if got := d.CacheBudget(); got != CacheDaemon {
			t.Errorf("CacheBudget() = %v, want CacheDaemon", got)
		}
		if got := cacheSize(t, d); got != -65536 {
			t.Errorf("cache_size = %d, want -65536", got)
		}
	})
	for _, tc := range []struct {
		name string
		size int64
		want int64
	}{
		{"600 MiB", 600 << 20, -524288},
		{"exactly 512 MiB", 512 << 20, -524288},
		{"100 MiB", 100 << 20, -102400},
		{"64 MiB", 64 << 20, -65536},
		{"empty", 0, -65536},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := openKeyed(t)
			useStatSize(t, tc.size)
			d.SetCacheBudget(CacheDaemon)
			if got := cacheSize(t, d); got != tc.want {
				t.Errorf("cache_size = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestCacheBudget_SurvivesIdleClose(t *testing.T) {
	d := openKeyed(t)
	useStatSize(t, 100<<20)
	d.SetCacheBudget(CacheDaemon)
	// No idle connection: the connection each statement used closes after it,
	// so the next statement runs on a fresh one from the connector.
	d.SetMaxIdleConns(0)
	if got := cacheSize(t, d); got != -102400 {
		t.Fatalf("cache_size = %d, want -102400", got)
	}
	closedBefore := d.Stats().MaxIdleClosed
	if got := cacheSize(t, d); got != -102400 {
		t.Errorf("after the pool reopened its connection: cache_size = %d, want -102400", got)
	}
	if d.Stats().MaxIdleClosed <= closedBefore {
		t.Fatalf("the pool never dropped its connection (MaxIdleClosed = %d)", d.Stats().MaxIdleClosed)
	}
}

func TestCacheBudget_HooksDefault(t *testing.T) {
	want := plaintextDefaultCacheSize(t)
	src := newFakeKeySource(nil)
	useKeySource(t, src)
	dir := t.TempDir()
	path := filepath.Join(dir, "watchtower.db")
	encryptedFixture(t, path, testDBKey)
	src.setKey(dir, testDBKey)

	for name, open := range existingOpeners() {
		t.Run(name, func(t *testing.T) {
			d, err := open(path)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			defer d.Close()
			if !d.Keyed() {
				t.Fatal("Keyed() = false on an encrypted file")
			}
			if got := d.CacheBudget(); got != CacheDefault {
				t.Errorf("CacheBudget() = %v, want CacheDefault", got)
			}
			if got := cacheSize(t, d); got != want {
				t.Errorf("cache_size = %d, want the engine default %d", got, want)
			}
		})
	}
}
