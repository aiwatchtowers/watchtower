package db

import (
	"fmt"
	"log/slog"
	"os"
)

// CacheBudget is how much page cache an encrypted handle's connections keep
// (spec §5.5). SQLCipher decrypts a page again on every read the OS cache
// serves, so a full scan of an encrypted file pays that cost unless the page
// sits in SQLite's own cache. The cache is allocated lazily: a large limit
// costs only the pages actually touched. Plaintext handles ignore every
// budget and keep the engine's default.
type CacheBudget int

const (
	// CacheDefault runs no PRAGMA: the engine's default cache (hooks and
	// other point reads through OpenExisting*).
	CacheDefault CacheBudget = iota
	// CacheCommand is 64 MiB: watchtower mcp and one-off CLI commands
	// (Open sets it on a keyed handle).
	CacheCommand
	// CacheDaemon is the database file's size, clamped to 64–512 MiB and
	// read when each connection opens: the daemon's one warm connection.
	CacheDaemon
)

const (
	cacheCommandBytes   = 64 << 20
	cacheDaemonMinBytes = 64 << 20
	cacheDaemonMaxBytes = 512 << 20
	// engineDefaultCacheSize is SQLite's SQLITE_DEFAULT_CACHE_SIZE (2000 KiB),
	// which our build does not override: what CacheDefault puts back on a
	// connection that already had a budget.
	engineDefaultCacheSize = -2000
)

func (b CacheBudget) String() string {
	switch b {
	case CacheDefault:
		return "default"
	case CacheCommand:
		return "command"
	case CacheDaemon:
		return "daemon"
	}
	return fmt.Sprintf("CacheBudget(%d)", int(b))
}

// statSize is the database file's size in bytes; a var so a test can
// stand in a large file without writing one.
var statSize = func(path string) (int64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

// cachePragma builds a connection's cache PRAGMA; a var so a test can
// count them.
var cachePragma = cacheSizePragma

// cacheSizePragma is the PRAGMA that gives a connection to the database at
// path budget b. CacheDaemon reads the file's size now; when it cannot, it
// takes the 64 MiB floor.
func cacheSizePragma(b CacheBudget, path string) string {
	kib := int64(engineDefaultCacheSize)
	switch b {
	case CacheDefault:
	case CacheCommand:
		kib = -cacheCommandBytes / 1024
	case CacheDaemon:
		size, err := statSize(path)
		if err != nil {
			slog.Warn("could not read the database size for its cache; using the floor", "path", path, "error", err)
		}
		size = min(max(size, cacheDaemonMinBytes), cacheDaemonMaxBytes)
		kib = -size / 1024
	}
	return fmt.Sprintf("PRAGMA cache_size=%d", kib)
}

// SetCacheBudget gives the handle's connections that open keyed budget b:
// the current one now, when the handle is Keyed, and every keyed one the
// pool opens later (pragmaConnector), like SetBusyTimeout. It is recorded on
// every file handle, plaintext ones included, so a connection that opens
// keyed after the file was encrypted underneath gets it; a plaintext
// connection never runs the pragma (spec Decision 10: plaintext databases
// keep today's sizes). A pragma that fails on the current connection is
// logged; the budget stays recorded, so the next connection gets it. Known
// limit: Keyed is a latch, so on a handle latched keyed whose file was
// restored to plaintext the immediate Exec still runs on its current
// connection, which may be a plaintext one; new connections follow their
// own header.
func (db *DB) SetCacheBudget(b CacheBudget) {
	c := db.connector
	if c == nil {
		return
	}
	c.mu.Lock()
	c.state.requestedCache = b
	c.mu.Unlock()
	if !db.Keyed() {
		return
	}
	if _, err := db.Exec(cachePragma(b, c.path)); err != nil {
		slog.Warn("could not set the database cache size", "path", c.path, "budget", b.String(), "error", err)
	}
}

// CacheBudget is the budget the handle's keyed connections get: the one
// SetCacheBudget (or Open) recorded once the handle is Keyed, CacheDefault
// before that.
func (db *DB) CacheBudget() CacheBudget {
	c := db.connector
	if c == nil || !db.Keyed() {
		return CacheDefault
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state.requestedCache
}
