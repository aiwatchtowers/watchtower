package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/dbencrypt"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
)

var dbStartFreshFlagJSON bool

var dbStartFreshCmd = &cobra.Command{
	Use:   "start-fresh [--json]",
	Short: "Set aside a database this Mac can't unlock, so Watchtower starts empty",
	Long: `Sets aside the workspace's database when this Mac cannot unlock it (its
key is missing, or the key does not open it): watchtower.db, agentlog.db,
their -wal/-shm files and the key files (dbkey.json, dbkey.json.pending,
dbkey.recovery, dbkey.dev) are renamed to <name>.unreadable-<UTC time> in the same folder
(a -wal/-shm file to <main>.unreadable-<UTC time>-wal/-shm, so it stays with its database).
Nothing is deleted: the set-aside database still opens later with its key or
its recovery phrase. Watchtower then starts empty. A run stopped part-way
is finished by running it again, under the stopped run's time.

Refused under an AI agent, while the background sync runs, and for a
database that opens, is locked until the first login, or belongs to the
signed app. Exit 1 on a refusal. With --json the last stdout line is
{"ok":true,"set_aside":[…names…]} or {"ok":false,"error":"<code>","message":"…"}.`,
	Args: cobra.NoArgs,
	// Not the root's ensureSchemaFormat: its schema upgrade opens the
	// database this command exists for.
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	RunE:              runDBStartFresh,
}

func init() {
	dbStartFreshCmd.Flags().BoolVar(&dbStartFreshFlagJSON, "json", false, "print the result as one JSON line")
	dbCmd.AddCommand(dbStartFreshCmd)
}

// daemonRunningForStartFresh reports whether the daemon runs (the pid file
// check db compact uses: an unconfirmed live pid reads as running). A seam
// for tests.
var daemonRunningForStartFresh = daemonPIDAlive

// startFreshNow stamps the set-aside names; a seam for tests.
var startFreshNow = time.Now

const (
	startFreshNotNeeded     = "This database opens on this Mac. Start fresh is only for a database this Mac can't unlock."
	startFreshDaemonRunning = "Watchtower's background sync is running. Stop it (watchtower sync stop) and try again."
	// startFreshEncryptionUnfinished is spec §6.5's: the swapped state of an
	// unfinished encryption is never key loss.
	startFreshEncryptionUnfinished = "Encryption of this database did not finish and its unencrypted copy is still beside it. " +
		"Run `watchtower db encrypt --restore-plaintext` to go back to it, or open the Watchtower app."
)

// startFreshError is a refusal or failure: its JSON code and sentence.
type startFreshError struct {
	code, msg string
	err       error
}

func (e *startFreshError) Error() string { return e.msg }
func (e *startFreshError) Unwrap() error { return e.err }

// startFreshLine is the --json result line.
type startFreshLine struct {
	OK       bool     `json:"ok"`
	SetAside []string `json:"set_aside,omitempty"`
	Error    string   `json:"error,omitempty"`
	Message  string   `json:"message,omitempty"`
}

func runDBStartFresh(cmd *cobra.Command, _ []string) error {
	out := cmd.OutOrStdout()
	names, err := startFresh()
	if err != nil {
		var sfe *startFreshError
		if !errors.As(err, &sfe) {
			sfe = &startFreshError{code: "failed", msg: err.Error(), err: err}
		}
		if dbStartFreshFlagJSON {
			if encErr := json.NewEncoder(out).Encode(startFreshLine{Error: sfe.code, Message: sfe.msg}); encErr != nil {
				return errors.Join(sfe, fmt.Errorf("printing the result: %w", encErr))
			}
		}
		return sfe
	}
	if dbStartFreshFlagJSON {
		return json.NewEncoder(out).Encode(startFreshLine{OK: true, SetAside: names})
	}
	return printStartFresh(out, names)
}

func printStartFresh(out io.Writer, names []string) error {
	_, err := fmt.Fprintf(out, "Set aside: %s\nWatchtower starts empty on its next launch.\n", strings.Join(names, ", "))
	return err
}

// startFresh runs the refusals in order (agent, daemon, a database this
// Mac can open or that failed for any reason but a missing or wrong key or
// a damaged file (O15)) and then sets the files aside. It returns the new names.
func startFresh() ([]string, error) {
	if err := refuseUnderAgent("start fresh"); err != nil {
		return nil, &startFreshError{code: "refused_under_agent", msg: err.Error()}
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return nil, err
	}
	if daemonRunningForStartFresh(cfg) {
		return nil, &startFreshError{code: "daemon_running", msg: startFreshDaemonRunning}
	}
	if err := needsStartFresh(cfg.DBPath()); err != nil {
		return nil, err
	}
	// Under the key-creation lock, so a creating open in another process
	// (a hook's db.Open) waits instead of minting a key between the
	// renames; the check runs again under it.
	dir := filepath.Dir(cfg.DBPath())
	store := keyStore()
	if store == nil {
		store = dbkey.NewStore(nil)
	}
	unlock, err := startFreshLock(store, dir)
	if err != nil {
		ke, _ := classifyKeyError(err)
		if ke.code == "" {
			return nil, err
		}
		return nil, &startFreshError{code: ke.code, msg: ke.msg, err: err}
	}
	defer unlock()
	if err := needsStartFresh(cfg.DBPath()); err != nil {
		return nil, err
	}
	startFreshLockedHook()
	stamp, err := startFreshSetAsideStamp(dir)
	if err != nil {
		return nil, setAsideFailed(nil, err)
	}
	return setAsideWorkspace(dir, stamp)
}

// startFreshSetAsideStamp is the stamp this run sets files aside under. A
// run stopped part-way left some startFreshFiles under its stamp S and
// watchtower.db (renamed last) in place, so there is no
// watchtower.db.unreadable-S; the re-run reuses that S, so watchtower.db
// lands beside its -wal/-shm and the key files that open it (SQLite pairs a
// WAL with its main file by name). The newest such S wins; one under which
// a file still to rename would meet an existing name (another set-aside
// that happens to share the stamp) is skipped. With none, the stamp is now.
func startFreshSetAsideStamp(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	for _, e := range entries {
		for _, name := range startFreshFiles {
			if s, ok := setAsideStampOf(name, e.Name()); ok {
				seen[s] = true
			}
		}
	}
	stamps := make([]string, 0, len(seen))
	for s := range seen {
		stamps = append(stamps, s)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(stamps)))
	for _, s := range stamps {
		ok, err := unfinishedStamp(dir, s)
		if err != nil {
			return "", err
		}
		if ok {
			return s, nil
		}
	}
	return startFreshNow().UTC().Format(dbkey.SetAsideStampLayout), nil
}

// setAsideStampOf is the stamp of entry when entry is name's set-aside name.
func setAsideStampOf(name, entry string) (string, bool) {
	prefix, suffix, _ := strings.Cut(dbkey.SetAsideName(name, "\x00"), "\x00")
	rest, ok := strings.CutPrefix(entry, prefix)
	if !ok {
		return "", false
	}
	stamp, ok := strings.CutSuffix(rest, suffix)
	if !ok {
		return "", false
	}
	if _, err := time.Parse(dbkey.SetAsideStampLayout, stamp); err != nil {
		return "", false
	}
	return stamp, true
}

// unfinishedStamp reports whether a run under stamp stopped part-way
// (watchtower.db not set aside under it) and every file still in place can
// take its set-aside name under it.
func unfinishedStamp(dir, stamp string) (bool, error) {
	for _, name := range startFreshFiles {
		taken, err := lstatExists(filepath.Join(dir, dbkey.SetAsideName(name, stamp)))
		if err != nil || (taken && name == "watchtower.db") {
			return false, err
		}
		if !taken {
			continue
		}
		live, err := lstatExists(filepath.Join(dir, name))
		if err != nil || live {
			return false, err
		}
	}
	return true, nil
}

// lstatExists reports whether path exists; an error other than not-exist is
// returned.
func lstatExists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// startFreshLockedHook runs with the lock held, before the renames; a seam
// for the race test.
var startFreshLockedHook = func() {}

// startFreshLock takes the key-creation lock; a seam for the create_busy
// answer (the store waits 10 s before it gives up).
var startFreshLock = func(s *dbkey.Store, dir string) (func(), error) { return s.Lock(dir) }

// needsStartFresh is nil only when the workspace database fails to open
// with a missing or wrong key, or as a damaged file (O15). An unfinished
// encryption (a database encrypted beside its plaintext original) is
// encryption_unfinished, whatever the key does: the data is one restore
// away. A database that opens (or is plaintext or absent) is not_needed; any
// other failure keeps its own code, so a good, locked or wrong-build
// database is never set aside. It opens read-only and never creates.
func needsStartFresh(path string) error {
	if err := refuseUnfinishedEncryption(filepath.Dir(path)); err != nil {
		return err
	}
	state, err := dbfile.Classify(path)
	if err != nil {
		return err
	}
	if state != dbfile.Encrypted {
		return &startFreshError{code: "not_needed", msg: startFreshNotNeeded}
	}
	d, err := db.OpenExisting(path, 2*time.Second)
	if err == nil {
		_ = d.Close()
		return &startFreshError{code: "not_needed", msg: startFreshNotNeeded}
	}
	ke, ok := classifyKeyError(err)
	switch {
	case !ok:
		return fmt.Errorf("opening database: %w", err)
	case ke.code == "key_missing", ke.code == "wrong_key", ke.code == "damaged":
		return nil
	}
	return &startFreshError{code: ke.code, msg: ke.msg, err: err}
}

// refuseUnfinishedEncryption is encryption_unfinished when some database in
// dir is encrypted beside its plaintext original at the .encrypting temp
// (spec §6.5). A state Inspect cannot read is an error: a guess could set
// aside the only good copy.
func refuseUnfinishedEncryption(dir string) error {
	states, err := dbencrypt.Inspect(dir)
	if err != nil {
		return fmt.Errorf("reading the database files: %w", err)
	}
	for _, s := range states {
		if s.Main == dbfile.Encrypted && s.Temp == dbfile.Plaintext {
			return &startFreshError{code: "encryption_unfinished", msg: startFreshEncryptionUnfinished}
		}
	}
	return nil
}

// startFreshFiles are the names Start fresh sets aside, when present, in
// order: agentlog.db with its WAL and shared-memory files, the key files
// (the recovery file, a dev key file and a pending sidecar go with the
// database they open; a pending one left behind would hand the next
// creating open the old key),
// then watchtower.db's WAL and shared-memory files and watchtower.db itself
// last. Until that last rename the workspace still reads as needing Start
// fresh (needsStartFresh answers not_needed once watchtower.db is gone), so
// a run that stops part-way is finished by a re-run.
var startFreshFiles = []string{
	"agentlog.db", "agentlog.db-wal", "agentlog.db-shm",
	dbkey.SidecarFile, dbkey.PendingFile, dbkey.RecoveryFile, dbkey.DevKeyFile,
	"watchtower.db-wal", "watchtower.db-shm", "watchtower.db",
}

// startFreshRename renames one file; a seam for the part-way failure test.
var startFreshRename = os.Rename

// setAsideWorkspace renames each present startFreshFiles entry in dir to
// its dbkey.SetAsideName, never over an existing file, and never deletes.
// A failure part-way returns what was set aside so far in its message and
// leaves watchtower.db in place; a re-run sets aside the rest (the open
// still fails without the key).
func setAsideWorkspace(dir, stamp string) ([]string, error) {
	var done []string
	for _, name := range startFreshFiles {
		from := filepath.Join(dir, name)
		if _, err := os.Lstat(from); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return done, setAsideFailed(done, err)
		}
		to := dbkey.SetAsideName(name, stamp)
		if _, err := os.Lstat(filepath.Join(dir, to)); err == nil {
			return done, setAsideFailed(done, fmt.Errorf("%s already exists", to))
		} else if !errors.Is(err, fs.ErrNotExist) {
			return done, setAsideFailed(done, err)
		}
		if err := startFreshRename(from, filepath.Join(dir, to)); err != nil {
			return done, setAsideFailed(done, err)
		}
		done = append(done, to)
	}
	if err := syncDirectory(dir); err != nil {
		return done, setAsideFailed(done, err)
	}
	return done, nil
}

func setAsideFailed(done []string, err error) error {
	msg := "Watchtower couldn't set the database aside: " + err.Error()
	if len(done) > 0 {
		msg += " (already set aside: " + strings.Join(done, ", ") + ")"
	}
	return &startFreshError{code: "failed", msg: msg, err: err}
}

// syncDirectory fsyncs dir so the renames survive a crash.
func syncDirectory(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// daemonPIDAlive reports whether the daemon runs, through the pid file check
// `sync stop` uses (a stale file naming a gone or reused pid reads as not
// running). A live pid whose identity cannot be confirmed reads as running:
// fail safe. A pid file that cannot be read or parsed names no process, so
// it reads as not running.
func daemonPIDAlive(cfg *config.Config) bool {
	pid, err := daemon.FindConfirmedProcess(pidFilePath(cfg))
	if err != nil {
		return errors.Is(err, daemon.ErrIdentityUnconfirmed)
	}
	return pid != 0
}
