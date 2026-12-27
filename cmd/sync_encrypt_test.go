package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/dbencrypt"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/secretstore"
)

// The daemon's encryption of an old plaintext database (spec 2026-12-25 §7).
// The platform is an argument, so the Linux step runs here on any machine.

// setDaemonGOOS makes the daemon's start act as on goos for the test.
func setDaemonGOOS(t *testing.T, goos string) {
	t.Helper()
	prev := daemonGOOS
	daemonGOOS = goos
	t.Cleanup(func() { daemonGOOS = prev })
}

// oldLinuxWorkspace is a Linux host updated from a version without database
// encryption: watchtower.db with one message and agentlog.db, both plaintext,
// no key file, and enough disk space.
func oldLinuxWorkspace(t *testing.T) keyWorkspace {
	t.Helper()
	w := newKeyWorkspace(t)
	withoutKeySourceDo(t, func() {
		w.writePlaintext(t)
		w.addMessage(t)
		al, err := agentlogdb.Open(w.path("agentlog.db"))
		require.NoError(t, err)
		require.NoError(t, al.Close())
	})
	t.Cleanup(db.SetFreeDiskBytesForTest(func(string) (int64, error) { return 1 << 50, nil }))
	setDaemonGOOS(t, "linux")
	restartKeys(t)
	return w
}

// restartKeys is a new process on a computer without a Keychain: a store with
// nothing cached.
func restartKeys(t *testing.T) {
	t.Helper()
	withTestKeyStore(t, dbkey.NewStore(nil))
}

func (w keyWorkspace) path(name string) string { return filepath.Join(w.dir, name) }

// addMessage writes one more message through the installed key source.
func (w keyWorkspace) addMessage(t *testing.T) {
	t.Helper()
	d, err := db.Open(w.dbPath)
	require.NoError(t, err)
	defer d.Close()
	_, err = d.Exec(`INSERT INTO messages (channel_id, ts, text)
		SELECT 'acme:C1', printf('%d.000100', 1700000000 + count(*)), 'hello' FROM messages`)
	require.NoError(t, err)
}

// openDaemon is one start of the daemon up to its open database, which must
// hold messages rows. It returns the log.
func (w keyWorkspace) openDaemon(t *testing.T, messages int, encrypted bool) string {
	t.Helper()
	restartKeys(t)
	var buf bytes.Buffer
	database, err := openDaemonDatabase(context.Background(), w.dbPath, log.New(&buf, "", 0))
	require.NoError(t, err, "log %q", buf.String())
	defer database.Close()
	assert.Equal(t, encrypted, database.Keyed())
	var n int
	require.NoError(t, database.QueryRow(`SELECT count(*) FROM messages`).Scan(&n))
	assert.Equal(t, messages, n)
	return buf.String()
}

func (w keyWorkspace) assertStates(t *testing.T, main, agentlog dbfile.State) {
	t.Helper()
	for name, want := range map[string]dbfile.State{"watchtower.db": main, "agentlog.db": agentlog} {
		got, err := dbfile.Classify(w.path(name))
		require.NoError(t, err)
		assert.Equal(t, want, got, name)
	}
}

// moveAway renames name out of the workspace and returns the way back.
func (w keyWorkspace) moveAway(t *testing.T, name string) (back func()) {
	t.Helper()
	aside := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.Rename(w.path(name), aside))
	return func() {
		t.Helper()
		require.NoError(t, os.Rename(aside, w.path(name)))
	}
}

// holdOpen is another process in the middle of a read of name.
func (w keyWorkspace) holdOpen(t *testing.T, name string) (release func()) {
	t.Helper()
	d, err := db.OpenExisting(w.path(name), time.Second)
	require.NoError(t, err)
	tx, err := d.Begin()
	require.NoError(t, err)
	var n int
	require.NoError(t, tx.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&n))
	released := false
	release = func() {
		if !released {
			released = true
			_ = tx.Rollback()
			_ = d.Close()
		}
	}
	t.Cleanup(release)
	return release
}

// fakeInUseWait replaces the wait for a file in use and counts it.
func fakeInUseWait(t *testing.T, wait func(n int)) *int {
	t.Helper()
	prev, n := encryptInUseWait, 0
	t.Cleanup(func() { encryptInUseWait = prev })
	encryptInUseWait = func(context.Context) {
		n++
		if wait != nil {
			wait(n)
		}
	}
	return &n
}

// fileContext ends once done says so; it is asked at each look at the
// context, so a stop falls at a known state of the files.
type fileContext struct {
	context.Context
	cancel context.CancelFunc
	done   func() bool
}

func newFileContext(t *testing.T, done func() bool) *fileContext {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &fileContext{Context: ctx, cancel: cancel, done: done}
}

func (c *fileContext) Done() <-chan struct{} {
	if c.done() {
		c.cancel()
	}
	return c.Context.Done()
}

func (c *fileContext) Err() error {
	if c.done() {
		c.cancel()
	}
	return c.Context.Err()
}

// swapped tells whether name is another file than now.
func (w keyWorkspace) swapped(t *testing.T, name string) func() bool {
	t.Helper()
	old, err := os.Stat(w.path(name))
	require.NoError(t, err)
	return func() bool {
		now, err := os.Stat(w.path(name))
		return err == nil && !os.SameFile(old, now)
	}
}

func (w keyWorkspace) encryptFailures(t *testing.T) int {
	t.Helper()
	d, err := db.OpenExisting(w.dbPath, time.Second)
	require.NoError(t, err)
	defer d.Close()
	n, err := db.EncryptFailures(d, Version)
	require.NoError(t, err)
	return n
}

const encryptedBothLine = "Encrypted watchtower.db and agentlog.db." + daemonEncryptKeyWarning

// F21.
func TestDaemonEncryptsAnOldLinuxDatabase(t *testing.T) {
	for _, signedIn := range []bool{true, false} {
		t.Run(fmt.Sprintf("signed in %v", signedIn), func(t *testing.T) {
			w := oldLinuxWorkspace(t)
			if signedIn {
				w.saveSecret(t, keySecretValue)
			}

			got := w.openDaemon(t, 1, true)

			assert.Equal(t, daemonEncryptStart+"\n"+encryptedBothLine+"\n", got)
			for _, part := range []string{"dbkey.dev", "a backup needs dbkey.dev and dbkey.json together with watchtower.db", "versions without database encryption cannot open"} {
				assert.Contains(t, encryptedBothLine, part)
			}
			w.assertStates(t, dbfile.Encrypted, dbfile.Encrypted)
			if signedIn {
				secret, err := w.secret()
				require.NoError(t, err)
				assert.Equal(t, keySecretValue, secret)
			}
			assert.Empty(t, w.openDaemon(t, 1, true), "the second start has nothing to do")
		})
	}
}

func TestDaemonEncryptsWithTheKeyThatIsThere(t *testing.T) {
	w := oldLinuxWorkspace(t)
	w.saveSecret(t, keySecretValue)
	id := sidecarOf(t, w).KeyID

	w.openDaemon(t, 1, true)

	assert.Equal(t, id, sidecarOf(t, w).KeyID)
}

// F22: a Mac leaves the step to the app, whichever kind of key it has, and
// with or without a key file.
func TestDaemonDoesNotEncryptOnAMac(t *testing.T) {
	for name, store := range map[string]*dbkey.Store{
		"mac": dbkey.NewStore(newFakeKeychain()),
		"dev": devKeyStore(),
	} {
		for _, keyFile := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/key file %v", name, keyFile), func(t *testing.T) {
				w := oldLinuxWorkspace(t)
				setDaemonGOOS(t, "darwin")
				withTestKeyStore(t, store)
				if keyFile {
					key, err := store.ForNew(w.dir)
					require.NoError(t, err)
					clear(key)
					assert.Equal(t, name, string(sidecarOf(t, w).Kind))
				}
				before := keyFilesIn(t, w)
				var buf bytes.Buffer
				logger := log.New(&buf, "", 0)

				database, err := openDaemonDatabase(context.Background(), w.dbPath, logger)
				require.NoError(t, err)
				defer database.Close()

				assert.False(t, database.Keyed())
				assert.Empty(t, buf.String())
				w.assertStates(t, dbfile.Plaintext, dbfile.Plaintext)
				assert.Equal(t, before, keyFilesIn(t, w))
				assert.Equal(t, keyFile, len(before) > 0)
				logEncryptionDue(logger, w.dir, store)
				assert.Equal(t, encryptionDueLogLine+"\n", buf.String())
			})
		}
	}
}

// F23: a skipped or failed step logs why and what comes next, and the daemon
// runs on the plaintext database; the start after the cause is gone encrypts.
func TestDaemonRunsOnWhenEncryptionIsSkipped(t *testing.T) {
	const still = " The database is still unencrypted (watchtower.db and agentlog.db). "
	failing := func(res dbencrypt.Result, err error) func(t *testing.T, w keyWorkspace) func() {
		return func(t *testing.T, _ keyWorkspace) func() {
			stubEncryptRun(t, func(context.Context, string, dbencrypt.Options) (dbencrypt.Result, error) { return res, err })
			return func() { encryptRun = dbencrypt.Run }
		}
	}
	for _, tc := range []struct {
		name string
		// cause makes the step fail and returns what ends the cause.
		cause func(t *testing.T, w keyWorkspace) func()
		want  string
	}{
		{"in use", func(t *testing.T, w keyWorkspace) func() {
			fakeInUseWait(t, nil)
			release := w.holdOpen(t, "watchtower.db")
			// The first refusal is real; the others only cost its lock wait.
			var first dbencrypt.Result
			var firstErr error
			stubEncryptRun(t, func(ctx context.Context, dir string, opts dbencrypt.Options) (dbencrypt.Result, error) {
				if firstErr == nil {
					first, firstErr = dbencrypt.Run(ctx, dir, opts)
					require.ErrorIs(t, firstErr, dbencrypt.ErrInUse)
				}
				return first, firstErr
			})
			return func() { release(); encryptRun = dbencrypt.Run }
		}, daemonEncryptStart + "\n" + daemonEncryptInUse + "\n" +
			daemonEncryptFailed + "another process still has the file open." + still + daemonEncryptNextInUse},
		{"disk", func(t *testing.T, _ keyWorkspace) func() {
			t.Cleanup(db.SetFreeDiskBytesForTest(func(string) (int64, error) { return 1, nil }))
			return func() { db.SetFreeDiskBytesForTest(func(string) (int64, error) { return 1 << 50, nil }) }
		}, ""},
		{"no atomic swap", failing(dbencrypt.Result{}, fmt.Errorf("%w: sample", dbencrypt.ErrUnsupportedFS)),
			daemonEncryptStart + "\n" + daemonEncryptFailed + "the disk it is on can't swap files safely." + still + daemonEncryptNextStart},
		{"another run", failing(dbencrypt.Result{}, dbencrypt.ErrBusy),
			daemonEncryptStart + "\n" + daemonEncryptFailed + "another database encryption is running." + still + daemonEncryptNextStart},
		{"an ordinary failure", failing(dbencrypt.Result{Failures: 1}, errors.New("dbencrypt: export watchtower.db: input/output error")),
			daemonEncryptStart + "\n" + daemonEncryptFailed + "dbencrypt: export watchtower.db: input/output error." + still + daemonEncryptNextStart},
		{"the third failure", failing(dbencrypt.Result{Failures: 3, GaveUp: true}, errors.New("dbencrypt: export watchtower.db: input/output error")),
			daemonEncryptStart + "\n" + daemonEncryptFailed + "dbencrypt: export watchtower.db: input/output error." + still + daemonEncryptNextVersion},
		{"the limit", func(t *testing.T, w keyWorkspace) func() {
			d, err := db.OpenExistingRW(w.dbPath, time.Second)
			require.NoError(t, err)
			for range db.EncryptMaxFailures {
				_, err := db.CountEncryptFailure(d, Version)
				require.NoError(t, err)
			}
			require.NoError(t, d.Close())
			prev := Version
			t.Cleanup(func() { Version = prev })
			return func() { Version = "99.0.0" }
		}, daemonEncryptFailed + "it failed 3 times under this version." + still + daemonEncryptNextVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := oldLinuxWorkspace(t)
			end := tc.cause(t, w)

			got := w.openDaemon(t, 1, false)

			if tc.name == "disk" {
				assert.Regexp(t, `^`+daemonEncryptStart+"\n"+daemonEncryptFailed+`it needs .+ free, .+ available\. `, got)
				assert.Contains(t, got, still+daemonEncryptNextStart+"\n")
			} else {
				assert.Equal(t, tc.want+"\n", got)
			}
			assert.NotContains(t, got, w.dir, "no local path in the log")
			w.assertStates(t, dbfile.Plaintext, dbfile.Plaintext)
			if tc.name == "the limit" {
				assert.Equal(t, got, w.openDaemon(t, 1, false), "the version's next start does not try either")
			}

			end()
			assert.Contains(t, w.openDaemon(t, 1, true), encryptedBothLine)
			w.assertStates(t, dbfile.Encrypted, dbfile.Encrypted)
		})
	}
}

// After a restore of the unencrypted copy this version does not encrypt.
func TestDaemonLeavesARestoredDatabase(t *testing.T) {
	w := oldLinuxWorkspace(t)
	stubEncryptCheck(t, func(string, dbencrypt.Options) (dbencrypt.Check, error) {
		return dbencrypt.Check{Skipped: "restored"}, nil
	})
	assert.Equal(t, encryptSentenceRestored+"\n", w.openDaemon(t, 1, false))
	w.assertStates(t, dbfile.Plaintext, dbfile.Plaintext)
}

// F33.
func TestDaemonWaitsForAFileInUse(t *testing.T) {
	t.Run("closed after the second try", func(t *testing.T) {
		w := oldLinuxWorkspace(t)
		release := w.holdOpen(t, "watchtower.db")
		waits := fakeInUseWait(t, func(n int) {
			if n == 2 {
				release()
			}
		})

		got := w.openDaemon(t, 1, true)

		assert.Equal(t, daemonEncryptStart+"\n"+daemonEncryptInUse+"\n"+encryptedBothLine+"\n", got)
		assert.Equal(t, 2, *waits)
		assert.Zero(t, w.encryptFailures(t))
	})
	t.Run("never closed", func(t *testing.T) {
		w := oldLinuxWorkspace(t)
		runs := 0
		stubEncryptRun(t, func(context.Context, string, dbencrypt.Options) (dbencrypt.Result, error) {
			runs++
			return dbencrypt.Result{Skipped: "in_use"}, dbencrypt.ErrInUse
		})
		waits := fakeInUseWait(t, nil)

		w.openDaemon(t, 1, false)

		assert.Equal(t, 12, *waits)
		assert.Equal(t, 13, runs)
		assert.Equal(t, 5*time.Second, encryptInUsePause)
	})
	t.Run("stopped during a wait", func(t *testing.T) {
		w := oldLinuxWorkspace(t)
		stubEncryptRun(t, func(context.Context, string, dbencrypt.Options) (dbencrypt.Result, error) {
			return dbencrypt.Result{Skipped: "in_use"}, dbencrypt.ErrInUse
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// The real wait: the line before it ends the context.
		var lines []string
		logger := log.New(writerFunc(func(p []byte) (int, error) {
			lines = append(lines, string(p))
			if string(p) == daemonEncryptInUse+"\n" {
				cancel()
			}
			return len(p), nil
		}), "", 0)

		database, err := openDaemonDatabase(ctx, w.dbPath, logger)

		require.ErrorIs(t, err, errStoppedWaitingForKey)
		assert.Nil(t, database)
		assert.Equal(t, []string{daemonEncryptStart + "\n", daemonEncryptInUse + "\n"}, lines)
	})
}

// F34: watchtower.db is encrypted and agentlog.db is not. The owner learns
// about the key file in that same start, and no line calls the database
// unencrypted.
func TestDaemonEncryptsTheDatabaseButNotTheAgentLog(t *testing.T) {
	const mainLine = "Encrypted watchtower.db." + daemonEncryptKeyWarning + "\n"
	const still = " Still unencrypted: agentlog.db. "
	const inUse = daemonEncryptFailed + "another process still has the file open." + still + daemonEncryptNextInUse + "\n"
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, w keyWorkspace) (context.Context, func())
		want  string
		stop  bool
		done  bool // agentlog.db is encrypted in this start after all
	}{
		{name: "in use for all tries", want: daemonEncryptStart + "\n" + mainLine + daemonEncryptInUse + "\n" + inUse,
			setup: func(t *testing.T, w keyWorkspace) (context.Context, func()) {
				release := w.holdOpen(t, "agentlog.db")
				runs := 0
				stubEncryptRun(t, func(ctx context.Context, dir string, opts dbencrypt.Options) (dbencrypt.Result, error) {
					if runs++; runs <= 2 {
						return dbencrypt.Run(ctx, dir, opts)
					}
					return dbencrypt.Result{Skipped: "in_use"}, dbencrypt.ErrInUse
				})
				fakeInUseWait(t, nil)
				return context.Background(), func() { release(); encryptRun = dbencrypt.Run }
			}},
		{name: "in use for two tries", done: true,
			want: daemonEncryptStart + "\n" + mainLine + daemonEncryptInUse + "\nEncrypted agentlog.db.\n",
			setup: func(t *testing.T, w keyWorkspace) (context.Context, func()) {
				release := w.holdOpen(t, "agentlog.db")
				fakeInUseWait(t, func(n int) {
					if n == 2 {
						release()
					}
				})
				return context.Background(), func() {}
			}},
		{name: "an ordinary failure", want: daemonEncryptStart + "\n" + mainLine + daemonEncryptFailed +
			"dbencrypt: export agentlog.db: agentlog.db.encrypting: input/output error." + still + daemonEncryptNextStart + "\n",
			setup: func(t *testing.T, w keyWorkspace) (context.Context, func()) {
				release := w.holdOpen(t, "agentlog.db")
				stubEncryptRun(t, func(ctx context.Context, dir string, opts dbencrypt.Options) (dbencrypt.Result, error) {
					res, err := dbencrypt.Run(ctx, dir, opts)
					require.ErrorIs(t, err, dbencrypt.ErrInUse)
					res.Skipped = ""
					return res, fmt.Errorf("dbencrypt: export agentlog.db: %s: input/output error", w.path("agentlog.db.encrypting"))
				})
				return context.Background(), func() { release(); encryptRun = dbencrypt.Run }
			}},
		{name: "stopped after the first file", stop: true, want: daemonEncryptStart + "\n" + mainLine,
			setup: func(t *testing.T, w keyWorkspace) (context.Context, func()) {
				return newFileContext(t, w.swapped(t, "watchtower.db")), func() {}
			}},
		{name: "encrypted before this start", want: daemonEncryptStart + "\n" + daemonEncryptInUse + "\n" + inUse,
			setup: func(t *testing.T, w keyWorkspace) (context.Context, func()) {
				back := w.moveAway(t, "agentlog.db")
				w.openDaemon(t, 1, true)
				back()
				release := w.holdOpen(t, "agentlog.db")
				runs := 0
				stubEncryptRun(t, func(ctx context.Context, dir string, opts dbencrypt.Options) (dbencrypt.Result, error) {
					if runs++; runs == 1 {
						return dbencrypt.Run(ctx, dir, opts)
					}
					return dbencrypt.Result{Skipped: "in_use"}, dbencrypt.ErrInUse
				})
				fakeInUseWait(t, nil)
				return context.Background(), func() { release(); encryptRun = dbencrypt.Run }
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := oldLinuxWorkspace(t)
			ctx, end := tc.setup(t, w)
			restartKeys(t)
			var buf bytes.Buffer
			database, err := openDaemonDatabase(ctx, w.dbPath, log.New(&buf, "", 0))
			if tc.stop {
				require.ErrorIs(t, err, errStoppedWaitingForKey)
			} else {
				require.NoError(t, err)
				require.NoError(t, database.Close())
			}

			assert.Equal(t, tc.want, buf.String())
			assert.NotContains(t, buf.String(), "database is still unencrypted")
			agentlog := dbfile.Plaintext
			if tc.done {
				agentlog = dbfile.Encrypted
			}
			w.assertStates(t, dbfile.Encrypted, agentlog)
			id := sidecarOf(t, w).KeyID

			end()
			got := w.openDaemon(t, 1, true)
			if tc.done {
				assert.Empty(t, got)
			} else {
				assert.Equal(t, daemonEncryptStart+"\nEncrypted agentlog.db.\n", got)
			}
			w.assertStates(t, dbfile.Encrypted, dbfile.Encrypted)
			assert.Equal(t, id, sidecarOf(t, w).KeyID)
			al, err := agentlogdb.Open(w.path("agentlog.db"))
			require.NoError(t, err, "agentlog.db opens under the same key")
			require.NoError(t, al.Close())
		})
	}
}

// F24: a stop ends the start cleanly wherever it falls, and the next start
// has every row.
func TestDaemonStopDuringEncryption(t *testing.T) {
	exists := func(path string) func() bool {
		return func() bool { _, err := os.Lstat(path); return err == nil }
	}
	for _, tc := range []struct {
		name string
		stop func(t *testing.T, w keyWorkspace) func() bool
		main dbfile.State
	}{
		{"before the step", func(*testing.T, keyWorkspace) func() bool { return func() bool { return true } }, dbfile.Plaintext},
		{"during the export", func(_ *testing.T, w keyWorkspace) func() bool {
			return exists(w.path("watchtower.db.encrypting"))
		}, dbfile.Plaintext},
		{"during the swap", func(t *testing.T, w keyWorkspace) func() bool { return w.swapped(t, "watchtower.db") }, dbfile.Encrypted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := oldLinuxWorkspace(t)
			var buf bytes.Buffer
			database, err := openDaemonDatabase(newFileContext(t, tc.stop(t, w)), w.dbPath, log.New(&buf, "", 0))
			require.ErrorIs(t, err, errStoppedWaitingForKey)
			assert.Nil(t, database)

			assert.NotContains(t, buf.String(), daemonEncryptFailed)
			assert.Equal(t, tc.main == dbfile.Encrypted, strings.Contains(buf.String(), daemonEncryptKeyWarning))
			w.assertStates(t, tc.main, dbfile.Plaintext)
			assert.NoFileExists(t, w.path("watchtower.db.encrypting"), "a swap under way is finished, a copy removed")
			w.openDaemon(t, 1, true)
			w.assertStates(t, dbfile.Encrypted, dbfile.Encrypted)
		})
	}
}

// F24, the whole daemon: SIGTERM during the step is a clean exit that takes
// its pid file with it.
func TestDaemonStopDuringEncryptionRemovesThePidFile(t *testing.T) {
	w := oldLinuxWorkspace(t)
	cfg, err := config.Load(w.cfgPath)
	require.NoError(t, err)
	stubEncryptRun(t, func(ctx context.Context, _ string, _ dbencrypt.Options) (dbencrypt.Result, error) {
		assert.FileExists(t, pidFilePath(cfg), "the daemon is visible during the step")
		require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGTERM))
		<-ctx.Done()
		return dbencrypt.Result{Skipped: "interrupted"}, dbencrypt.ErrInterrupted
	})

	code, stdout, stderr := runDaemonCLI(t)

	assert.Equal(t, 0, code, "stdout %q, stderr %q", stdout, stderr)
	assert.NoFileExists(t, pidFilePath(cfg))
	encryptRun = dbencrypt.Run
	w.openDaemon(t, 1, true)
}

// F25: from every state a kill leaves on the disk, the next start encrypts
// with every row. The states are those of dbencrypt's crash tests.
func TestDaemonStartAfterAKilledEncryption(t *testing.T) {
	pending := func(t *testing.T, w keyWorkspace) {
		require.NoError(t, os.Rename(w.path(dbkey.SidecarFile), w.path(dbkey.PendingFile)))
	}
	for _, tc := range []struct {
		name string
		// kill turns the state right after watchtower.db's swap (its original
		// still there, the key current, agentlog.db plaintext) into the case's.
		kill func(t *testing.T, w keyWorkspace, plain, encrypted []byte)
	}{
		{"during the export", func(t *testing.T, w keyWorkspace, plain, encrypted []byte) {
			pending(t, w)
			require.NoError(t, os.WriteFile(w.dbPath, plain, 0o600))
			require.NoError(t, os.WriteFile(w.path("watchtower.db.encrypting"), encrypted[:len(encrypted)/2], 0o600))
		}},
		{"after the swap", func(t *testing.T, w keyWorkspace, _, _ []byte) { pending(t, w) }},
		{"after the key became current", func(*testing.T, keyWorkspace, []byte, []byte) {}},
		{"after the original was zeroed", func(t *testing.T, w keyWorkspace, _, _ []byte) {
			require.NoError(t, os.WriteFile(w.path("watchtower.db.encrypting"), make([]byte, 4096), 0o600))
		}},
		{"between the files", func(t *testing.T, w keyWorkspace, _, _ []byte) {
			require.NoError(t, os.Remove(w.path("watchtower.db.encrypting")))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := oldLinuxWorkspace(t)
			w.saveSecret(t, keySecretValue)
			plain := w.swapMainOnly(t)
			encrypted, err := os.ReadFile(w.dbPath)
			require.NoError(t, err)
			tc.kill(t, w, plain, encrypted)

			w.openDaemon(t, 1, true)

			w.assertStates(t, dbfile.Encrypted, dbfile.Encrypted)
			assert.NoFileExists(t, w.path("watchtower.db.encrypting"))
			assert.NoFileExists(t, w.path(dbkey.PendingFile))
			secret, err := w.secret()
			require.NoError(t, err)
			assert.Equal(t, keySecretValue, secret)
		})
	}
}

// F25: a kill right before the last clean-up leaves only a copy nobody needs.
// The start line gets its end, and no line claims an encryption.
func TestDaemonCleansUpAfterAKilledEncryption(t *testing.T) {
	w := oldLinuxWorkspace(t)
	w.openDaemon(t, 1, true)
	encrypted, err := os.ReadFile(w.dbPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(w.path("watchtower.db.encrypting"), encrypted, 0o600))

	got := w.openDaemon(t, 1, true)

	assert.Equal(t, daemonEncryptStart+"\n"+encryptSentenceRepaired+"\n", got)
	assert.NoFileExists(t, w.path("watchtower.db.encrypting"))
}

// swapMainOnly leaves watchtower.db encrypted with its plaintext original
// still at watchtower.db.encrypting, and agentlog.db plaintext. It returns the
// original.
func (w keyWorkspace) swapMainOnly(t *testing.T) []byte {
	t.Helper()
	plain, err := os.ReadFile(w.dbPath)
	require.NoError(t, err)
	assert.NoFileExists(t, w.dbPath+"-wal", "the file alone holds every row")
	back := w.moveAway(t, "agentlog.db")
	_, err = dbencrypt.Run(context.Background(), w.dir, dbencrypt.Options{Store: keyStore(), Version: Version})
	require.NoError(t, err)
	back()
	require.NoError(t, os.WriteFile(w.path("watchtower.db.encrypting"), plain, 0o600))
	w.assertStates(t, dbfile.Encrypted, dbfile.Plaintext)
	return plain
}

// F26: one key file is lost or damaged and the other is good. The owner has
// the old files of this key, and of an older one. The test does what the line
// says: a file it does not name is the owner's guess, the older key's.
func TestDaemonAdviceKeepsTheKeyFileThatIsThere(t *testing.T) {
	const garbage = `{"format":`
	for _, tc := range []struct {
		name, file     string
		damaged        bool
		agentEncrypted bool
		// leftover: agentlog.db's plaintext original is still beside it.
		leftover bool
		line     string
	}{
		{name: "a, dbkey.json gone", file: dbkey.SidecarFile, agentEncrypted: true,
			line: "dbkey.json is missing" + mayNeedOldKey + stillMainPlain + checkFirst + "move any dbkey.json that is there out of the folder and keep it, then " +
				"put the old dbkey.json back in the workspace folder." + leaveOthers},
		{name: "a, dbkey.json gone, agentlog.db beside its original", file: dbkey.SidecarFile, agentEncrypted: true, leftover: true,
			line: "dbkey.json is missing" + mayNeedOldKey + stillMainPlain + checkFirst + "move any dbkey.json that is there out of the folder and keep it, then " +
				"put the old dbkey.json back in the workspace folder." + leaveOthers},
		{name: "a, dbkey.json gone, both plaintext", file: dbkey.SidecarFile,
			line: "dbkey.json is missing" + mayNeedOldKey + stillBothPlain + checkFirst + "move any dbkey.json that is there out of the folder and keep it, then " +
				"put the old dbkey.json back in the workspace folder" + orNewKey + "." + leaveOthers},
		{name: "b, dbkey.json damaged", file: dbkey.SidecarFile, damaged: true, agentEncrypted: true,
			line: "dbkey.json is damaged" + mayNeedOldKey + stillMainPlain + checkFirst + "move any dbkey.json that is there out of the folder and keep it, then " +
				"put the old dbkey.json back in the workspace folder." + leaveOthers},
		{name: "c, dbkey.dev gone", file: dbkey.DevKeyFile, agentEncrypted: true,
			line: "dbkey.dev is missing" + mayNeedOldKey + stillMainPlain + checkFirst + "move any dbkey.dev that is there out of the folder and keep it, then " +
				"put the old dbkey.dev back in the workspace folder." + leaveOthers},
	} {
		t.Run(tc.name, func(t *testing.T) {
			older := keyWorkspace{dir: t.TempDir()}
			key, err := dbkey.NewStore(nil).ForNew(older.dir)
			require.NoError(t, err)
			clear(key)

			w := oldLinuxWorkspace(t)
			w.saveSecret(t, keySecretValue)
			agentState := dbfile.Plaintext
			if tc.agentEncrypted {
				agentState = dbfile.Encrypted
				plain, err := os.ReadFile(w.dbPath)
				require.NoError(t, err)
				require.NoFileExists(t, w.dbPath+"-wal", "the file alone holds every row")
				plainAgentLog, err := os.ReadFile(w.path("agentlog.db"))
				require.NoError(t, err)
				_, err = dbencrypt.Run(context.Background(), w.dir, dbencrypt.Options{Store: keyStore(), Version: Version})
				require.NoError(t, err)
				if tc.leftover {
					require.NoError(t, os.WriteFile(w.path("agentlog.db.encrypting"), plainAgentLog, 0o600))
				}
				for _, companion := range []string{"-wal", "-shm"} { // the encrypted copy's
					require.NoError(t, os.RemoveAll(w.dbPath+companion))
				}
				require.NoError(t, os.WriteFile(w.dbPath, plain, 0o600))
			}
			w.assertStates(t, dbfile.Plaintext, agentState)
			good := keyFilesIn(t, w)
			restore := w.moveAway(t, tc.file)
			if tc.damaged {
				require.NoError(t, os.WriteFile(w.path(tc.file), []byte(garbage), 0o600))
			}

			before := keyFilesIn(t, w)
			var line string
			for range 2 {
				_, line, _ = strings.Cut(w.openDaemon(t, 1, false), daemonEncryptFailed)
				assert.Equal(t, tc.line+"\n", line)
				assert.Equal(t, before, keyFilesIn(t, w))
				w.assertStates(t, dbfile.Plaintext, agentState)
			}

			if strings.Contains(line, "put the old "+tc.file+" back") {
				if strings.Contains(line, "move the "+tc.file+" that is there out") {
					w.moveAway(t, tc.file)
				}
				restore()
			} else {
				w.takeKeyFiles(t, older)
			}

			w.openDaemon(t, 1, true)
			assert.Equal(t, good, keyFilesIn(t, w), "the original key")
			got, err := w.secret()
			require.NoError(t, err)
			assert.Equal(t, keySecretValue, got)
			w.assertStates(t, dbfile.Encrypted, dbfile.Encrypted)
			original, err := keyStore().Existing(w.dir)
			require.NoError(t, err)
			defer clear(original)
			require.NoError(t, db.VerifyKey(w.path("agentlog.db"), original))
		})
	}
}

// F26: the daemon replaces no key. The database stays plaintext and usable,
// and each of the three ways out ends with an encrypted database.
func TestDaemonKeepsALostKey(t *testing.T) {
	lose := func(names ...string) func(t *testing.T, w keyWorkspace) func() {
		return func(t *testing.T, w keyWorkspace) func() {
			backs := make([]func(), len(names))
			for i, name := range names {
				backs[i] = w.moveAway(t, name)
			}
			return func() {
				for _, back := range backs {
					back()
				}
			}
		}
	}
	for _, tc := range []struct {
		name, reason, next string
		// lose breaks the key files; put back does what the line says.
		lose func(t *testing.T, w keyWorkspace) func()
		// neverSignedIn: a kill in the middle of the first key; a sign-in would
		// have made that key current.
		neverSignedIn bool
	}{
		{name: "dbkey.json without dbkey.dev", reason: "dbkey.dev is missing" + mayNeedOldKey,
			next: checkFirst + "move any dbkey.dev that is there out of the folder and keep it, then " +
				"put the old dbkey.dev back in the workspace folder" + orNewKey + "." + leaveOthers, lose: lose(dbkey.DevKeyFile)},
		{name: "dbkey.dev alone", reason: "dbkey.json is missing" + mayNeedOldKey,
			next: checkFirst + "move any dbkey.json that is there out of the folder and keep it, then " +
				"put the old dbkey.json back in the workspace folder" + orNewKey + "." + leaveOthers, lose: lose(dbkey.SidecarFile)},
		{name: "a pending file whose key is gone", reason: pendingAlone + mayNeedOldKey,
			next: checkFirst + "move any dbkey.json and dbkey.dev that are there out of the folder and keep them, then " +
				"put the old key files back in the workspace folder" + orNewKey + "." + leaveOthers, neverSignedIn: true,
			lose: func(t *testing.T, w keyWorkspace) func() {
				require.NoError(t, os.Rename(w.path(dbkey.SidecarFile), w.path(dbkey.PendingFile)))
				return w.moveAway(t, dbkey.DevKeyFile)
			}},
		{name: "a pending file beside a damaged dbkey.dev", reason: pendingAlone + mayNeedOldKey,
			next: checkFirst + "move any dbkey.json and dbkey.dev that are there out of the folder and keep them, then " +
				"put the old key files back in the workspace folder" + orNewKey + "." + leaveOthers, neverSignedIn: true,
			lose: func(t *testing.T, w keyWorkspace) func() {
				require.NoError(t, os.Rename(w.path(dbkey.SidecarFile), w.path(dbkey.PendingFile)))
				back := w.moveAway(t, dbkey.DevKeyFile)
				require.NoError(t, os.WriteFile(w.path(dbkey.DevKeyFile), []byte("short"), 0o600))
				return func() {
					w.moveAway(t, dbkey.DevKeyFile)
					back()
				}
			}},
		{name: "a torn pending file", reason: pendingAlone + mayNeedOldKey,
			next: checkFirst + "move any dbkey.json and dbkey.dev that are there out of the folder and keep them, then " +
				"put the old key files back in the workspace folder" + orNewKey + "." + leaveOthers,
			lose: func(t *testing.T, w keyWorkspace) func() {
				back := lose(dbkey.SidecarFile, dbkey.DevKeyFile)(t, w)
				require.NoError(t, os.WriteFile(w.path(dbkey.PendingFile), []byte(`{"format":`), 0o600))
				return back
			}},
		{name: "a damaged dbkey.json", reason: "dbkey.json is damaged" + mayNeedOldKey,
			next: checkFirst + "move any dbkey.json that is there out of the folder and keep it, then " +
				"put the old dbkey.json back in the workspace folder" + orNewKey + "." + leaveOthers,
			lose: func(t *testing.T, w keyWorkspace) func() {
				back := w.moveAway(t, dbkey.SidecarFile)
				require.NoError(t, os.WriteFile(w.path(dbkey.SidecarFile), []byte(`{"format":`), 0o600))
				return func() {
					w.moveAway(t, dbkey.SidecarFile)
					back()
				}
			}},
		{name: "no key file but a sign-in", reason: "dbkey.json and dbkey.dev are missing" + mayNeedOldKey,
			next: checkFirst + "move any dbkey.json and dbkey.dev that are there out of the folder and keep them, then " +
				"put the old key files back in the workspace folder" + orNewKey + "." + leaveOthers, lose: lose(dbkey.SidecarFile, dbkey.DevKeyFile)},
	} {
		// lost is the workspace after two starts without the key.
		lost := func(t *testing.T) (w keyWorkspace, id string, back func()) {
			w = oldLinuxWorkspace(t)
			if tc.neverSignedIn {
				key, err := keyStore().ForNew(w.dir)
				require.NoError(t, err)
				clear(key)
			} else {
				w.saveSecret(t, keySecretValue)
			}
			id = sidecarOf(t, w).KeyID
			back = tc.lose(t, w)
			before := keyFilesIn(t, w)
			for range 2 {
				got := w.openDaemon(t, 1, false)
				assert.Equal(t, daemonEncryptStart+"\n"+daemonEncryptFailed+tc.reason+
					" The database is still unencrypted (watchtower.db and agentlog.db). "+tc.next+"\n", got)
				assert.NotContains(t, got, "tries again")
			}
			assert.Equal(t, before, keyFilesIn(t, w))
			w.assertStates(t, dbfile.Plaintext, dbfile.Plaintext)
			return w, id, back
		}
		t.Run(tc.name+", put back", func(t *testing.T) {
			w, id, back := lost(t)
			back()
			signInOpens := func() {
				if !tc.neverSignedIn {
					got, err := w.secret()
					require.NoError(t, err)
					assert.Equal(t, keySecretValue, got)
				}
			}
			restartKeys(t)
			signInOpens()
			w.openDaemon(t, 1, true)
			assert.Equal(t, id, sidecarOf(t, w).KeyID)
			signInOpens()
		})
		// newKey is the end of a way that makes a new key: both files are
		// encrypted with it, and a dbkey.dev of before is there under another
		// name.
		newKey := func(t *testing.T, id string, w keyWorkspace, old []byte) {
			t.Helper()
			w.openDaemon(t, 1, true)
			w.assertStates(t, dbfile.Encrypted, dbfile.Encrypted)
			assert.NotEqual(t, id, sidecarOf(t, w).KeyID)
			if old == nil {
				return
			}
			stale, err := filepath.Glob(w.path(dbkey.DevKeyFile + ".stale-*"))
			require.NoError(t, err)
			require.Len(t, stale, 1)
			kept, err := os.ReadFile(stale[0])
			require.NoError(t, err)
			assert.True(t, bytes.Equal(old, kept), "the old key is kept")
		}
		// devFile is dbkey.dev, nil for none.
		devFile := func(t *testing.T, w keyWorkspace) []byte {
			t.Helper()
			data, err := os.ReadFile(w.path(dbkey.DevKeyFile))
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			require.NoError(t, err)
			return data
		}
		t.Run(tc.name+", a new sign-in", func(t *testing.T) {
			w, id, _ := lost(t)
			old := devFile(t, w)
			restartKeys(t)
			w.saveSecret(t, keySecretValue2)

			newKey(t, id, w, old)

			got, err := w.secret()
			require.NoError(t, err)
			assert.Equal(t, keySecretValue2, got)
		})
		t.Run(tc.name+", db encrypt", func(t *testing.T) {
			w, id, _ := lost(t)
			old := devFile(t, w)
			restartKeys(t)

			code, _, stderr := runDBEncryptCLI(t)

			require.Equal(t, 0, code, stderr)
			w.assertStates(t, dbfile.Encrypted, dbfile.Encrypted)
			newKey(t, id, w, old)
		})
	}
}

// keyFilesIn is the content sum of each key file in w.
func keyFilesIn(t *testing.T, w keyWorkspace) map[string]string {
	t.Helper()
	out := map[string]string{}
	for name, sum := range dirContents(t, w.dir) {
		if strings.HasPrefix(name, "dbkey.") && name != dbkey.LockFile {
			out[name] = sum
		}
	}
	return out
}

// F26: an exposed key file stops the daemon as before the step, which says
// and changes nothing.
func TestDaemonDoesNotEncryptWithAnExposedKeyFile(t *testing.T) {
	w := oldLinuxWorkspace(t)
	w.saveSecret(t, keySecretValue)
	w.chmodKeyFile(t, 0o644)
	restartKeys(t)
	before := keyFilesIn(t, w)
	var buf bytes.Buffer

	database, err := openDaemonDatabase(context.Background(), w.dbPath, log.New(&buf, "", 0))

	require.ErrorIs(t, err, dbkey.ErrKeyFileExposed)
	assert.Nil(t, database)
	assert.Empty(t, buf.String())
	assert.Equal(t, before, keyFilesIn(t, w))
	w.assertStates(t, dbfile.Plaintext, dbfile.Plaintext)
	_, err = w.secret()
	require.ErrorIs(t, err, secretstore.ErrUnavailable)

	w.chmodKeyFile(t, 0o600)
	w.openDaemon(t, 1, true)
}

// F37: a plaintext original beside no watchtower.db is the only copy of the
// data. Every start refuses until a person puts the file back.
func TestDaemonStopsBesideAnOrphanOriginal(t *testing.T) {
	const name = "watchtower.db"
	for _, goos := range []string{"linux", "darwin"} {
		for _, empty := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/empty %v", goos, empty), func(t *testing.T) {
				w := oldLinuxWorkspace(t)
				setDaemonGOOS(t, goos)
				w.orphan(t, name, empty)
				before := dirContents(t, w.dir)
				for range 2 {
					restartKeys(t)
					var buf bytes.Buffer
					logger := log.New(&buf, "", 0)
					database, err := openDaemonDatabase(context.Background(), w.dbPath, logger)
					require.ErrorIs(t, err, db.ErrOrphanTemp)
					assert.Nil(t, database)
					require.Error(t, daemonOpenFailed(logger, err), "exit 1: the service starts it again")
					assert.Equal(t, 1, strings.Count(buf.String(), "\n"), "one line: %q", buf.String())
					assert.Contains(t, buf.String(), name+" is missing or empty")
					assert.Contains(t, buf.String(), "rename "+name+".encrypting to "+name)
					assert.NotContains(t, buf.String(), w.dir)
					assert.Equal(t, before, dirContents(t, w.dir))
				}

				require.NoError(t, os.Rename(w.path(name+".encrypting"), w.path(name)))
				w.openDaemon(t, 1, goos == "linux")
			})
		}
	}
}

// F37: agentlog.db holds only agent analytics. Its plaintext original costs
// the daemon those, not the sync: each start logs once what to do and leaves
// the original for a person. The calls are runSyncDaemon's, in its order.
func TestDaemonRunsOnBesideAnOrphanAgentLog(t *testing.T) {
	const name = "agentlog.db"
	for _, goos := range []string{"linux", "darwin"} {
		for _, empty := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/empty %v", goos, empty), func(t *testing.T) {
				w := oldLinuxWorkspace(t)
				setDaemonGOOS(t, goos)
				w.orphan(t, name, empty)
				before := dirContents(t, w.dir)
				cfg, err := config.Load(w.cfgPath)
				require.NoError(t, err)
				for range 2 {
					restartKeys(t)
					var buf bytes.Buffer
					logger := log.New(&buf, "", 0)
					database, err := openDaemonDatabase(context.Background(), w.dbPath, logger)
					require.NoError(t, err)
					assert.False(t, database.Keyed(), "watchtower.db stays as it is")
					logEncryptionDue(logger, w.dir, keyStore())
					assert.Nil(t, openAgentLog(context.Background(), cfg, database, logger))
					var n int
					require.NoError(t, database.QueryRow(`SELECT count(*) FROM messages`).Scan(&n))
					assert.Equal(t, 1, n)
					require.NoError(t, database.Close())

					assert.Equal(t, 1, strings.Count(buf.String(), "\n"), "one line: %q", buf.String())
					assert.Contains(t, buf.String(), name+" is missing or empty")
					assert.Contains(t, buf.String(), "rename "+name+".encrypting to "+name)
					assert.True(t, strings.HasSuffix(buf.String(), " Until agentlog.db is back and the background sync is restarted, "+
						"agent analytics are skipped and watchtower.db stays unencrypted.\n"), "%q", buf.String())
					assert.NotContains(t, buf.String(), w.dir)
					assert.Zero(t, w.encryptFailures(t))
					after := dirContents(t, w.dir)
					for _, file := range []string{name, name + ".encrypting"} {
						was, had := before[file]
						is, has := after[file]
						assert.Equal(t, had, has, file)
						assert.Equal(t, was, is, file)
					}
				}

				require.NoError(t, os.Rename(w.path(name+".encrypting"), w.path(name)))
				w.openDaemon(t, 1, goos == "linux")
			})
		}
	}
}

// With watchtower.db encrypted, the line says nothing about its encryption.
func TestDaemonRunsOnBesideAnOrphanAgentLog_EncryptedDatabase(t *testing.T) {
	const name = "agentlog.db"
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			w := oldLinuxWorkspace(t)
			w.swapMainOnly(t)
			require.NoError(t, os.Remove(w.path("watchtower.db.encrypting")))
			setDaemonGOOS(t, goos)
			w.orphan(t, name, false)
			cfg, err := config.Load(w.cfgPath)
			require.NoError(t, err)
			for range 2 {
				restartKeys(t)
				var buf bytes.Buffer
				logger := log.New(&buf, "", 0)
				database, err := openDaemonDatabase(context.Background(), w.dbPath, logger)
				require.NoError(t, err)
				assert.True(t, database.Keyed())
				logEncryptionDue(logger, w.dir, keyStore())
				assert.Nil(t, openAgentLog(context.Background(), cfg, database, logger))
				require.NoError(t, database.Close())

				assert.Equal(t, 1, strings.Count(buf.String(), "\n"), "one line: %q", buf.String())
				assert.True(t, strings.HasSuffix(buf.String(), " agent analytics are skipped.\n"), "%q", buf.String())
				assert.NotContains(t, buf.String(), "stays unencrypted")
			}
		})
	}
}

// F37: watchtower.db was already encrypted when its writer was killed and the
// file went away, so the -wal beside the plaintext original belongs to the
// encrypted one. Following the logged line brings every original row back.
func TestDaemonOrphanAdviceWithAKilledWritersWAL(t *testing.T) {
	const name = "watchtower.db"
	w := oldLinuxWorkspace(t)
	w.swapMainOnly(t)
	writer, err := db.Open(w.dbPath)
	require.NoError(t, err)
	_, err = writer.Exec(`INSERT INTO messages (channel_id, ts, text) VALUES ('acme:C1', '1700000009.000100', 'later')`)
	require.NoError(t, err)
	wal, err := os.ReadFile(w.path(name + "-wal"))
	require.NoError(t, err)
	require.NotEmpty(t, wal)
	require.NoError(t, writer.Close())
	require.NoError(t, os.WriteFile(w.path(name+"-wal"), wal, 0o600))
	require.NoError(t, os.Remove(w.path(name)))

	restartKeys(t)
	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)
	_, err = openDaemonDatabase(context.Background(), w.dbPath, logger)
	require.ErrorIs(t, err, db.ErrOrphanTemp)
	require.Error(t, daemonOpenFailed(logger, err))

	// Only what the line says.
	aside := t.TempDir()
	for _, companion := range []string{name + "-wal", name + "-shm"} {
		if _, err := os.Stat(w.path(companion)); err == nil && strings.Contains(buf.String(), companion) {
			require.NoError(t, os.Rename(w.path(companion), filepath.Join(aside, companion)))
		}
	}
	require.Contains(t, buf.String(), "rename "+name+".encrypting to "+name)
	require.NoError(t, os.Rename(w.path(name+".encrypting"), w.path(name)))
	w.openDaemon(t, 1, true)
	w.assertStates(t, dbfile.Encrypted, dbfile.Encrypted)
}

// F40: beside a plaintext database a plaintext .encrypting file is no copy of
// ours, and either may hold the data. Every start keeps both, says so once and
// opens the database. The calls are runSyncDaemon's, in its order.
func TestDaemonKeepsTwoUnencryptedDatabases(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		for _, name := range dbencrypt.Files {
			t.Run(goos+"/"+name, func(t *testing.T) {
				w := oldLinuxWorkspace(t)
				setDaemonGOOS(t, goos)
				w.secondPlaintext(t, name)
				w.addMessage(t) // the two files differ
				cfg, err := config.Load(w.cfgPath)
				require.NoError(t, err)
				for range 2 {
					restartKeys(t)
					before := dirContents(t, w.dir)
					require.NoError(t, encryptAtDaemonStart(context.Background(), goos, w.dir, keyStore(), log.New(io.Discard, "", 0)))
					after := dirContents(t, w.dir)
					for _, file := range []string{name, name + ".encrypting"} {
						assert.Equal(t, before[file], after[file], file)
					}
					assert.Empty(t, keyFilesIn(t, w), "no key is made")

					var buf bytes.Buffer
					logger := log.New(&buf, "", 0)
					database, err := openDaemonDatabase(context.Background(), w.dbPath, logger)
					require.NoError(t, err)
					logEncryptionDue(logger, w.dir, keyStore())
					al := openAgentLog(context.Background(), cfg, database, logger)
					require.NotNil(t, al)
					require.NoError(t, al.Close())
					var n int
					require.NoError(t, database.QueryRow(`SELECT count(*) FROM messages`).Scan(&n))
					assert.Equal(t, 2, n)
					require.NoError(t, database.Close())

					assert.Equal(t, twoPlaintextText(name)+" Until then, watchtower.db and agentlog.db stay unencrypted.\n", buf.String())
					assert.Zero(t, w.encryptFailures(t))
					assert.Equal(t, before[name+".encrypting"], dirContents(t, w.dir)[name+".encrypting"])
				}

				w.moveAway(t, name+".encrypting")
				w.openDaemon(t, 2, goos == "linux")
			})
		}
	}
}

// secondPlaintext puts a copy of name's plaintext file at name.encrypting.
func (w keyWorkspace) secondPlaintext(t *testing.T, name string) {
	t.Helper()
	data, err := os.ReadFile(w.path(name))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(w.path(name+".encrypting"), data, 0o600))
}

// twoPlaintextText is the owner's sentence about name and name.encrypting.
func twoPlaintextText(name string) string {
	return strings.ReplaceAll("Watchtower found two unencrypted databases, X and X.encrypting, and cannot tell which one has your data, so it changed nothing. "+
		"Stop Watchtower, then keep the file with the right data as X and move the other one out of the folder. "+
		"If the right one is X.encrypting, first move X, X-wal and X-shm out of the folder, then rename X.encrypting to X.", "X", name)
}

// A first key that cannot be written, as on a full disk, is no lost key: once
// it can be, the next start encrypts.
func TestDaemonEncryptsAfterAFailedKeyWrite(t *testing.T) {
	w := oldLinuxWorkspace(t)
	obstacle := w.path(dbkey.DevKeyFile + ".tmp")
	require.NoError(t, os.MkdirAll(filepath.Join(obstacle, "x"), 0o700))

	got := w.openDaemon(t, 1, false)

	assert.Contains(t, got, "The database is still unencrypted (watchtower.db and agentlog.db). "+daemonEncryptNextStart)
	assert.NoFileExists(t, w.path(dbkey.PendingFile))
	require.NoError(t, os.RemoveAll(obstacle))
	w.openDaemon(t, 1, true)
	w.assertStates(t, dbfile.Encrypted, dbfile.Encrypted)
}

// swapAgentLog encrypts agentlog.db under another workspace's key, with its
// plaintext original beside it when leftover. It returns that workspace.
func (w keyWorkspace) swapAgentLog(t *testing.T, leftover bool) (other keyWorkspace) {
	t.Helper()
	plain, err := os.ReadFile(w.path("agentlog.db"))
	require.NoError(t, err)
	other = oldLinuxWorkspace(t)
	other.openDaemon(t, 1, true)
	data, err := os.ReadFile(other.path("agentlog.db"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(w.path("agentlog.db"), data, 0o600))
	if leftover {
		require.NoError(t, os.WriteFile(w.path("agentlog.db.encrypting"), plain, 0o600))
	}
	t.Setenv("HOME", w.home)
	flagConfig = w.cfgPath
	restartKeys(t)
	return other
}

// F26: with agentlog.db encrypted and no key file, no sign-in makes a key, so
// the only advice is the old key file. It overwrites nothing.
func TestDaemonAsksForTheOldKeyFile(t *testing.T) {
	w := oldLinuxWorkspace(t)
	other := w.swapAgentLog(t, false)
	for range 2 {
		got := w.openDaemon(t, 1, false)
		assert.Equal(t, daemonEncryptStart+"\n"+daemonEncryptFailed+"dbkey.json and dbkey.dev are missing"+mayNeedOldKey+stillMainPlain+
			checkFirst+"move any dbkey.json and dbkey.dev that are there out of the folder and keep them, then "+
			"put the old key files back in the workspace folder."+leaveOthers+"\n", got)
		w.assertStates(t, dbfile.Plaintext, dbfile.Encrypted)
	}
	assert.Empty(t, keyFilesIn(t, w))

	w.takeKeyFiles(t, other)
	w.openDaemon(t, 1, true)
}

// takeKeyFiles copies other's key files over w's.
func (w keyWorkspace) takeKeyFiles(t *testing.T, other keyWorkspace) {
	t.Helper()
	for _, name := range []string{dbkey.SidecarFile, dbkey.DevKeyFile} {
		data, err := os.ReadFile(other.path(name))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(w.path(name), data, 0o600))
	}
}

// F26: the current key loads and only agentlog.db needs another one. That key
// file in place of the current one would lock watchtower.db and its sign-ins.
// The test does what the line says and nothing else.
func TestDaemonAdviceForAnAgentLogUnderAnotherKey(t *testing.T) {
	for _, encrypted := range []bool{true, false} {
		t.Run(fmt.Sprintf("watchtower.db encrypted %v", encrypted), func(t *testing.T) {
			w := oldLinuxWorkspace(t)
			w.saveSecret(t, keySecretValue)
			if encrypted {
				w.swapMainOnly(t)
			}
			other := w.swapAgentLog(t, true)
			cfg, err := config.Load(w.cfgPath)
			require.NoError(t, err)
			before := dirContents(t, w.dir)
			still := ""
			if !encrypted {
				still = strings.TrimPrefix(stillMainPlain, " ")
			}

			var line string
			for range 2 {
				got := w.openDaemon(t, 1, encrypted)
				_, line, _ = strings.Cut(got, daemonEncryptFailed)
				assert.Equal(t, agentLogOtherKey+still+agentLogWayOut+"\n", line)
				after := dirContents(t, w.dir)
				for _, file := range []string{"agentlog.db", "agentlog.db.encrypting", dbkey.SidecarFile, dbkey.DevKeyFile} {
					assert.Equal(t, before[file], after[file], file)
				}
			}

			if strings.Contains(line, "put the old ") {
				w.takeKeyFiles(t, other)
			}
			aside := t.TempDir()
			for _, name := range []string{"agentlog.db", "agentlog.db-wal", "agentlog.db-shm", "agentlog.db.encrypting"} {
				if _, err := os.Stat(w.path(name)); err == nil && strings.Contains(line, "move ") && strings.Contains(line, name) {
					require.NoError(t, os.Rename(w.path(name), filepath.Join(aside, name)))
				}
			}

			restartKeys(t)
			var buf bytes.Buffer
			logger := log.New(&buf, "", 0)
			database, err := openDaemonDatabase(context.Background(), w.dbPath, logger)
			require.NoError(t, err, buf.String())
			defer database.Close()
			assert.True(t, database.Keyed())
			assert.NotContains(t, buf.String(), daemonEncryptFailed)
			var n int
			require.NoError(t, database.QueryRow(`SELECT count(*) FROM messages`).Scan(&n))
			assert.Equal(t, 1, n)
			got, err := w.secret()
			require.NoError(t, err)
			assert.Equal(t, keySecretValue, got)
			al := openAgentLog(context.Background(), cfg, database, logger)
			require.NotNil(t, al, buf.String())
			require.NoError(t, al.QueryRow(`SELECT count(*) FROM agent_log_events`).Scan(&n))
			require.NoError(t, al.Close())
			w.assertStates(t, dbfile.Encrypted, dbfile.Encrypted)
			assert.Equal(t, before[dbkey.DevKeyFile], dirContents(t, w.dir)[dbkey.DevKeyFile])
		})
	}
}

// The current key does not open watchtower.db: the open after the step says
// what to do, and neither line asks for a file in place of a key that loads.
func TestDaemonNeverAdvisesOverAKeyThatLoads(t *testing.T) {
	for _, agentlogOpens := range []bool{false, true} {
		t.Run(fmt.Sprintf("agentlog.db opens %v", agentlogOpens), func(t *testing.T) {
			w := oldLinuxWorkspace(t)
			w.swapMainOnly(t)
			other := w.swapAgentLog(t, true)
			if agentlogOpens {
				w.takeKeyFiles(t, other)
			} else {
				third := oldLinuxWorkspace(t)
				third.saveSecret(t, keySecretValue)
				w.takeKeyFiles(t, third)
			}
			restartKeys(t)
			before := keyFilesIn(t, w)
			var buf bytes.Buffer
			logger := log.New(&buf, "", 0)
			_, err := openDaemonDatabase(context.Background(), w.dbPath, logger)
			require.Error(t, err)
			require.NoError(t, daemonOpenFailed(logger, err))

			t.Log(buf.String())
			sentence := keySentenceWrongKey
			if agentlogOpens {
				sentence = keySentenceDamaged
			}
			assert.Equal(t, daemonEncryptStart+"\n"+daemonEncryptFailed+"the key does not open watchtower.db.\n"+
				sentence+"\n"+daemonKeyStopHint(runtime.GOOS)+"\n", buf.String())
			assert.Equal(t, before, keyFilesIn(t, w))
		})
	}
}

// orphan leaves name's plaintext original beside no database, or beside an
// empty file.
func (w keyWorkspace) orphan(t *testing.T, name string, empty bool) {
	t.Helper()
	require.NoError(t, os.Rename(w.path(name), w.path(name+".encrypting")))
	if empty {
		require.NoError(t, os.WriteFile(w.path(name), nil, 0o600))
	}
}

// F37: an old config makes the pre-run upgrade the schema before the daemon
// has its log. The refusal still goes to the log.
func TestDaemonLogsAnOrphanOriginalMetByTheSchemaUpgrade(t *testing.T) {
	w := oldLinuxWorkspace(t)
	require.NoError(t, os.WriteFile(w.cfgPath, []byte("active_workspace: "+keyWorkspaceName+"\n"), 0o600))
	require.NoError(t, os.Rename(w.dbPath, w.dbPath+".encrypting"))
	require.NoError(t, os.WriteFile(w.dbPath, nil, 0o600))
	t.Cleanup(func() { schemaUpgradeDeferred.Store(false) })

	code, _, stderr := runDaemonCLI(t)

	assert.Equal(t, 1, code)
	logged, err := os.ReadFile(w.path("watchtower.log"))
	require.NoError(t, err, "stderr %q", stderr)
	assert.Contains(t, string(logged), "rename watchtower.db.encrypting to watchtower.db")
}

// F38: the automatic step never goes back from a swap: rows written since are
// in the encrypted file only, and its key file may come back.
func TestDaemonKeepsASwappedDatabaseWithoutItsKeyFile(t *testing.T) {
	w := oldLinuxWorkspace(t)
	w.saveSecret(t, keySecretValue)
	w.swapMainOnly(t)
	w.addMessage(t)
	back := w.moveAway(t, dbkey.SidecarFile)
	before := dirContents(t, w.dir)
	for range 2 {
		restartKeys(t)
		var buf bytes.Buffer
		logger := log.New(&buf, "", 0)
		database, err := openDaemonDatabase(context.Background(), w.dbPath, logger)
		require.ErrorIs(t, err, dbkey.ErrKeyMissing)
		assert.Nil(t, database)
		require.NoError(t, daemonOpenFailed(logger, err), "a clean exit, as for a missing key today")
		assert.NotContains(t, buf.String(), "tries again")
		after := dirContents(t, w.dir)
		for name, sum := range before {
			assert.Equal(t, sum, after[name], name)
		}
		for name := range after {
			if name != dbkey.LockFile && name != dbencrypt.LockFile {
				assert.Contains(t, before, name, "no new file")
			}
		}
	}

	back()
	w.openDaemon(t, 2, true)
	assert.NoFileExists(t, w.path("watchtower.db.encrypting"))
	w.assertStates(t, dbfile.Encrypted, dbfile.Encrypted)
}

// F31.
func TestDaemonNamesUnencryptedCopies(t *testing.T) {
	w := oldLinuxWorkspace(t)
	writeSQLiteCopy(t, w.dir, "watchtower.db.bak-1", 4096)

	got := w.openDaemon(t, 1, true)

	assert.Contains(t, got, "\nOlder unencrypted copies of your database are still in its folder: watchtower.db.bak-1. "+
		"Delete them with watchtower db plaintext-copies --delete")
	assert.FileExists(t, w.path("watchtower.db.bak-1"))
}
