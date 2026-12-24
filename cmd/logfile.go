package cmd

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/fsutil"
)

// rotatingFile is the daemon logger's sink: an appending file that rotates
// itself once it grows past maxSize, instead of only at the next daemon
// start. A tray-launched daemon can run for weeks, so an open-time check
// alone leaves growth bounded by uptime rather than by the cap.
//
// It rotates the file the process opens ITSELF (watchtower.log). daemon.log
// cannot be bounded this way at all: the detached child receives it as an
// inherited descriptor from a parent that has already exited, so renaming
// that path leaves the child appending to the renamed inode. Keeping the
// logger off daemon.log (see logWriterFor) is what makes this possible.
//
// The size is tracked with an in-process byte counter rather than a stat per
// write: the logger is written from several goroutines (the sync heartbeat
// plus every phase), so the writer needs the mutex regardless and the counter
// then costs nothing. It is seeded from the file already on disk so a daemon
// restarting onto a nearly-full log still rotates promptly.
type rotatingFile struct {
	mu      sync.Mutex
	path    string
	maxSize int64
	f       *os.File
	n       int64 // bytes in the current generation, including what was there at open
	// onOpen, when set, is called with the live file after the first open
	// and after each rotation (the detached daemon points its stderr at it).
	onOpen func(*os.File)
	// shared: other processes append to and rotate the same path, so each
	// write first reopens it when the path no longer names the open file.
	shared bool
	// retryAfter (shared mode): the size under which a failed rotation is
	// not tried again, so a failing one is noted once per cap, not per line.
	retryAfter int64
	inLock     func() // a test's: runs in a shared write, under the lock
	// flock takes the shared write's lock; nil is syscall.Flock. A test's
	// seam, so a write that would wait fails the test instead of hanging it.
	flock func(fd, how int) error
}

// newRotatingFile opens path for appending and returns a writer that keeps it
// under maxSize. The caller owns the returned writer and must Close it.
func newRotatingFile(path string, maxSize int64) (*rotatingFile, error) {
	return newRotatingFileWithHook(path, maxSize, nil)
}

// newRotatingFileWithHook is newRotatingFile with an onOpen hook, called with
// the live file right away and again after every rotation.
func newRotatingFileWithHook(path string, maxSize int64, onOpen func(*os.File)) (*rotatingFile, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening log file: %w", err)
	}
	// Seed the counter from what is already on disk, so a daemon restarting
	// onto a nearly-full log rotates on its next write rather than a whole
	// cap later. A Stat failure on a descriptor just opened is close to
	// unreachable, but swallowing it would silently start the counter at zero
	// — exactly the bug the seeding exists to prevent — so it is reported
	// through the caller's error path instead.
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("sizing log file %s: %w", path, err)
	}
	r := &rotatingFile{path: path, maxSize: maxSize, f: f, n: info.Size(), onOpen: onOpen}
	if onOpen != nil {
		onOpen(f)
	}
	return r, nil
}

// newSyncLogWriter opens the daemon's own log stream, watchtower.log, behind
// a rotatingFile. This is the only construction site outside tests, so the
// file it names is the one that gets bounded.
//
// In a detached child it also points the process's stderr at that file and
// keeps it there across rotations (followStderr), so runtime panics and
// stray stderr writes land in the rotated watchtower.log and daemon.log only
// keeps what was written before the logger started.
func newSyncLogWriter(cfg *config.Config) (*rotatingFile, error) {
	syncLog := syncLogFilePath(cfg)
	if err := fsutil.MakePrivateDir(filepath.Dir(syncLog)); err != nil {
		return nil, fmt.Errorf("creating log directory: %w", err)
	}
	var hook func(*os.File)
	if os.Getenv(daemon.DetachEnvKey) == "1" {
		hook = followStderr
	}
	return newRotatingFileWithHook(syncLog, maxLogSize, hook)
}

// followStderr is the detached child's onOpen hook. A failed redirect is
// noted in the log file; stderr then stays on daemon.log.
func followStderr(f *os.File) {
	if err := redirectStderr(f); err != nil {
		fmt.Fprintf(f, "%s stderr redirect: %v (stderr stays on daemon.log)\n",
			time.Now().Format("2006/01/02 15:04:05"), err)
	}
}

func (r *rotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.shared {
		unlock, err := r.lockShared()
		if errors.Is(err, errLogLockBusy) {
			return len(p), nil // best effort: never wait on another process; the line is dropped
		}
		if err != nil {
			return 0, err
		}
		defer unlock()
		if r.inLock != nil {
			r.inLock()
		}
		r.follow()
		return r.writeShared(p)
	}

	n, err := r.f.Write(p)
	r.n += int64(n)
	if err != nil {
		return n, err
	}
	if r.n <= r.maxSize {
		return n, nil
	}
	if rotErr := r.rotate(); rotErr != nil {
		// Rotation must never block a sync (rotateLogIfOversized's contract):
		// keep appending to the file we still hold, say so in that file, and
		// reset the counter so the next attempt comes a full cap later rather
		// than on every single line.
		fmt.Fprintf(r.f, "%s log rotation: %v (continuing without rotation)\n",
			time.Now().Format("2006/01/02 15:04:05"), rotErr)
		r.n = 0
	}
	return n, nil
}

// errLogLockBusy: another process holds the lock; a shared write never waits.
var errLogLockBusy = errors.New("the log is locked by another process")

// lockShared takes the flock of the sibling "<path>.lock": whoever holds it
// owns the inode check, the append and the rotation, so two processes never
// rotate one generation twice.
func (r *rotatingFile) lockShared() (unlock func(), err error) {
	lf, err := os.OpenFile(r.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening log lock: %w", err)
	}
	flock := r.flock
	if flock == nil {
		flock = syscall.Flock
	}
	if err := flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lf.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errLogLockBusy
		}
		return nil, fmt.Errorf("locking the log: %w", err)
	}
	return func() { _ = lf.Close() }, nil // closing releases the lock
}

// writeShared appends p and rotates when the file is past the cap, under the
// lock. A rotation that fails is noted and not retried until the file has
// grown by another cap.
func (r *rotatingFile) writeShared(p []byte) (int, error) {
	n, err := r.f.Write(p)
	r.n += int64(n)
	if err != nil {
		return n, err
	}
	if r.n <= r.maxSize || r.n <= r.retryAfter {
		return n, nil
	}
	if rotErr := r.rotate(); rotErr != nil {
		fmt.Fprintf(r.f, "%s log rotation: %v (continuing without rotation)\n",
			time.Now().Format("2006/01/02 15:04:05"), rotErr)
		if info, err := r.f.Stat(); err == nil {
			r.retryAfter = info.Size() + r.maxSize
		}
	} else {
		r.retryAfter = 0
	}
	return n, nil
}

// follow reopens the path when it no longer names the open file (another
// process rotated it), so a line never lands in a renamed generation. The
// size is then the new file's. A reopen that fails keeps the old handle.
func (r *rotatingFile) follow() {
	cur, err := r.f.Stat()
	if err != nil {
		return
	}
	if onDisk, err := os.Stat(r.path); err == nil && os.SameFile(cur, onDisk) {
		r.n = onDisk.Size() // others append too: the size is the file's
		return
	}
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	if r.onOpen != nil {
		r.onOpen(f)
	}
	_ = r.f.Close()
	r.f = f
	r.retryAfter = 0 // a new generation: the old file's failure size means nothing
	if info, err := f.Stat(); err == nil {
		r.n = info.Size()
	}
}

// rotate renames the current generation aside and starts a fresh file.
//
// The new file is opened BEFORE the old handle is closed, deliberately: a
// close-then-reopen order that fails at the reopen would leave the logger
// holding a closed descriptor and silently drop every later line. Renaming an
// open file is fine on POSIX — the old handle keeps pointing at the renamed
// inode until it is swapped out here.
func (r *rotatingFile) rotate() error {
	if err := rotateLogIfLargerThan(r.path, r.maxSize); err != nil {
		return err
	}
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("reopening %s: %w", r.path, err)
	}
	// Point the hook at the new file before closing the old one, so stderr
	// never refers to a closed descriptor's file.
	if r.onOpen != nil {
		r.onOpen(f)
	}
	_ = r.f.Close()
	r.f = f
	r.n = 0
	return nil
}

func (r *rotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.f.Close()
}

// logWriterFor decides where the daemon's logger writes. The log file always
// gets every line; os.Stderr is added only under --verbose.
//
// The detached flag is accepted and deliberately ignored: it used to add
// stderr too, but a detached child's stderr is a log file itself — daemon.log
// as runSyncDetach hands it over, then watchtower.log once newSyncLogWriter
// redirects it (followStderr) — so every line would land twice. watchtower.log
// is the one log stream; daemon.log keeps only what came before the logger:
// the parent's rotation note and the child's earliest stderr. The stdlib
// default logger is pointed at this stream for the daemon's lifetime
// (routeStdLog) and the Jira sub-components get sub-loggers on it
// (wireJiraSyncers), so what reaches stderr is only code that writes to
// os.Stderr directly, and the runtime's panics. Passing the flag keeps that
// decision visible at the call site and gives the guard test the case to pin.
//
// `--verbose --detach` still duplicates: that is the operator asking for it.
func logWriterFor(logFile io.Writer, verbose, detached bool) io.Writer {
	_ = detached
	if verbose {
		return io.MultiWriter(logFile, os.Stderr)
	}
	return logFile
}

// subLogger returns a logger writing to parent's destination under its own
// prefix, so a component wired onto the daemon's stream keeps the tag
// ("[jira-analyzer] ", …) its stderr default carried and stays greppable.
func subLogger(parent *log.Logger, prefix string) *log.Logger {
	return log.New(parent.Writer(), prefix, parent.Flags())
}

// routeStdLog points the standard library's default logger at logger's
// destination and returns a func restoring the previous one. The daemon calls
// it once at start: packages reached from daemon phases (internal/db,
// internal/ai, internal/jira's dashboards, …) log through the package-level
// log.Printf, whose default os.Stderr is daemon.log for a detached child — the
// one file that cannot be rotated while the daemon runs. Writing to
// logger.Writer() (not through logger itself) keeps each line single: under
// --verbose that writer already tees to stderr exactly once. Only `sync
// --daemon` calls it: other commands, the one-shot sync included, keep their
// package-level log.Printf output on the terminal. The restore is deferred
// after logFile.Close in runSync, so it runs first and nothing writes to the
// closed file through the default logger.
func routeStdLog(logger *log.Logger) (restore func()) {
	prev := log.Writer()
	log.SetOutput(logger.Writer())
	return func() { log.SetOutput(prev) }
}
