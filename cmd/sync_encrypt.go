package cmd

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/dbencrypt"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
)

// daemonGOOS is the platform the daemon's start acts for: Linux encrypts an
// old database by itself, a Mac leaves it to the app. A var for tests.
var daemonGOOS = runtime.GOOS

// The wait for another process that has a database file open: 12 waits of 5
// seconds. An agent session often holds the file only for a moment.
const (
	encryptInUseWaits = 12
	encryptInUsePause = 5 * time.Second
)

// encryptInUseWait is one of those waits; it ends early with ctx. A var for
// tests.
var encryptInUseWait = func(ctx context.Context) {
	timer := time.NewTimer(encryptInUsePause)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// The log lines of the daemon's encryption step.
const (
	daemonEncryptStart = "Watchtower is encrypting its database. The background sync starts when this is done."
	daemonEncryptInUse = "Another process has a database file open. Watchtower tries again every 5 seconds, for up to a minute."
	// daemonEncryptKeyWarning follows the name of a newly encrypted
	// watchtower.db.
	daemonEncryptKeyWarning = " The key is in the file dbkey.dev: a backup needs that file together with watchtower.db, and without it the database cannot be opened. Watchtower versions without database encryption cannot open the database."
	daemonEncryptFailed     = "Watchtower's encryption did not finish: "

	daemonEncryptNextStart   = "The next start of the background sync tries again."
	daemonEncryptNextVersion = "The next Watchtower version tries again. To try now, stop the background sync (`watchtower sync stop`, or the service), then run `watchtower db encrypt --force`."
	daemonEncryptNextInUse   = "Close the other Watchtower processes (agent sessions, `watchtower` commands), then restart the background sync."
	daemonEncryptNextLostKey = "Put the old key file back in the workspace folder, or sign in to an account again, or stop the background sync and run `watchtower db encrypt`."
	// daemonEncryptNextOldKey: no key is made while a file is encrypted. Only
	// with no key file at all: one put over another could lose it (lostKeyAdvice).
	daemonEncryptNextOldKey = "Put the old key file back in the workspace folder."
	// daemonEncryptOtherKey: the key that loads is watchtower.db's or its
	// sign-ins', and only agentlog.db does not open with it.
	daemonEncryptOtherKey = "agentlog.db is encrypted with another key, or is damaged. Keep every file whose name starts with dbkey as it is. " +
		"To go on, stop the background sync, move agentlog.db, agentlog.db-wal, agentlog.db-shm and agentlog.db.encrypting (those that are there) out of the folder, and start it again. " +
		"agentlog.db holds only agent analytics, and a new one is made."
)

// encryptAtDaemonStart encrypts an old plaintext database when the daemon
// starts on Linux, before the daemon opens it (spec 2026-12-25 §7). It never
// replaces a key and never goes back from a swap (Options.KeepLostKey). A step
// that fails leaves the files as they are and logs one line; the daemon goes
// on. Its only error is errStoppedWaitingForKey, a stop during the step. Two
// refusals log nothing, because an open that follows reports them: a key file
// others can read, which ends the daemon, and a plaintext original beside no
// agentlog.db, which costs it agent analytics (openAgentLog).
func encryptAtDaemonStart(ctx context.Context, goos, dir string, store *dbkey.Store, logger *log.Logger) error {
	if goos != "linux" || store == nil {
		return nil
	}
	if ctx.Err() != nil {
		return errStoppedWaitingForKey
	}
	s := daemonEncryption{dir: dir, store: store, logger: logger}
	opts := dbencrypt.Options{Store: store, Version: Version, KeepLostKey: true}
	c, err := encryptCheckDir(dir, opts)
	switch {
	case err == nil && !c.Due && c.Skipped == "",
		errors.Is(err, dbencrypt.ErrOrphanTemp),
		keyFileExposed(store, dir):
		return nil
	case err != nil:
		s.logFailure(dbencrypt.Result{}, err)
		return nil
	case c.Skipped == "gave_up":
		s.logFailure(dbencrypt.Result{}, dbencrypt.ErrGaveUp)
		return nil
	case !c.Due:
		s.logRestored()
		return nil
	}

	s.wasPlaintext = s.mainState() == dbfile.Plaintext
	logger.Println(daemonEncryptStart)
	for waits := 0; ; waits++ {
		res, err := encryptRun(ctx, dir, opts)
		s.logEncrypted(res)
		switch {
		case ctx.Err() != nil || errors.Is(err, dbencrypt.ErrInterrupted):
			return errStoppedWaitingForKey
		case err == nil:
			switch {
			case res.Skipped == "restored":
				s.logRestored()
			case !s.encrypted:
				// Only an earlier run's leftovers: the start line gets its end.
				logger.Println(encryptSentenceRepaired)
			}
			return nil
		case !errors.Is(err, dbencrypt.ErrInUse) || waits == encryptInUseWaits:
			s.logFailure(res, err)
			return nil
		case waits == 0:
			logger.Println(daemonEncryptInUse)
		}
		encryptInUseWait(ctx)
		if ctx.Err() != nil {
			return errStoppedWaitingForKey
		}
	}
}

// keyFileExposed: the open that follows refuses dir's dbkey.dev
// (dbkey.ErrKeyFileExposed). Existing alone answers for the open, but it may
// make a pending key current, so it is asked only about an exposed file.
func keyFileExposed(store *dbkey.Store, dir string) bool {
	for _, load := range []func(string) ([]byte, error){store.LoadPending, store.Existing} {
		key, err := load(dir)
		clear(key)
		if !errors.Is(err, dbkey.ErrKeyFileExposed) {
			return false
		}
	}
	return true
}

// daemonEncryption is one start's step.
type daemonEncryption struct {
	dir    string
	store  *dbkey.Store
	logger *log.Logger
	// wasPlaintext: watchtower.db was plaintext before the first run.
	wasPlaintext bool
	// encrypted: a file of this start is logged as encrypted. warned: the key
	// file's warning is. copiesNamed: the older unencrypted copies are.
	encrypted, warned, copiesNamed bool
}

// mainState is watchtower.db's state; Absent for a file that cannot be read.
func (s *daemonEncryption) mainState() dbfile.State {
	state, err := dbfile.Classify(filepath.Join(s.dir, dbencrypt.Files[0]))
	if err != nil {
		return dbfile.Absent
	}
	return state
}

// logEncrypted logs what a run encrypted, also a run that then failed or was
// stopped: the owner must learn at once that watchtower.db now needs
// dbkey.dev. The file counts from its swap on, which Result.Files does not
// name yet when the clean-up after it failed.
func (s *daemonEncryption) logEncrypted(res dbencrypt.Result) {
	files, main := slices.Clone(res.Files), dbencrypt.Files[0]
	if s.warned {
		files = slices.DeleteFunc(files, func(name string) bool { return name == main })
	} else if s.wasPlaintext && !slices.Contains(files, main) && s.mainState() == dbfile.Encrypted {
		files = append([]string{main}, files...)
	}
	if len(files) > 0 {
		line := "Encrypted " + joinNames(files) + "."
		if slices.Contains(files, main) {
			line += daemonEncryptKeyWarning
			s.warned = true
		}
		s.logger.Println(line)
		s.encrypted = true
	}
	if len(res.PlaintextCopies) > 0 && !s.copiesNamed {
		s.logger.Println(plaintextCopiesSentence(res.PlaintextCopies))
		s.copiesNamed = true
	}
}

// logRestored: this version leaves the database plaintext after a restore of
// the unencrypted copy.
func (s *daemonEncryption) logRestored() {
	if len(s.unencrypted()) > 0 {
		s.logger.Println(encryptSentenceRestored)
	}
}

// logFailure logs the one line of a run that did not finish: why, which files
// are still unencrypted, and what happens next.
func (s *daemonEncryption) logFailure(res dbencrypt.Result, err error) {
	var two *dbencrypt.TwoPlaintextError
	if errors.As(err, &two) {
		line := twoPlaintextSentence(two)
		switch names := s.unencrypted(); len(names) {
		case 0:
		case 1:
			line += " Until then, " + names[0] + " stays unencrypted."
		default:
			line += " Until then, " + joinNames(names) + " stay unencrypted."
		}
		s.logger.Println(line)
		return
	}
	reason, next := s.explain(res, err)
	if lost := lostKeyReason(err); lost != "" {
		loads, unopened := s.tryKey()
		if loads && slices.Equal(unopened, dbencrypt.Files[1:]) {
			line := daemonEncryptFailed + daemonEncryptOtherKey
			if s.mainState() == dbfile.Plaintext {
				line += " Until then, " + dbencrypt.Files[0] + " stays unencrypted."
			}
			s.logger.Println(line)
			return
		}
		reason, next = s.explainLostKey(lost, loads)
	}
	line := daemonEncryptFailed + reason
	switch names := s.unencrypted(); {
	case slices.Contains(names, dbencrypt.Files[0]):
		line += " The database is still unencrypted (" + joinNames(names) + ")."
	case len(names) > 0:
		line += " Still unencrypted: " + joinNames(names) + "."
	}
	if next != "" {
		line += " " + next
	}
	s.logger.Println(line)
}

// unencrypted names the plaintext database files, read from the files and not
// from an error: a run can encrypt the first and fail on the second.
func (s *daemonEncryption) unencrypted() []string {
	states, err := dbencrypt.Inspect(s.dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, f := range states {
		if f.Main == dbfile.Plaintext {
			names = append(names, f.Name)
		}
	}
	return names
}

// tryKey reports whether the workspace's key loads, and which encrypted files
// it does not open. It changes no file.
func (s *daemonEncryption) tryKey() (loads bool, unopened []string) {
	key, err := s.store.LoadPending(s.dir)
	if err != nil {
		return false, nil
	}
	defer clear(key)
	for _, name := range dbencrypt.Files {
		path := filepath.Join(s.dir, name)
		state, err := dbfile.Classify(path)
		if err == nil && state == dbfile.Encrypted && errors.Is(db.VerifyKey(path, key), db.ErrWrongKey) {
			unopened = append(unopened, name)
		}
	}
	return true, unopened
}

// explainLostKey is explain for a lost key (lostKeyReason): loads says that a
// key loads now. No advice may put a file over such a key.
func (s *daemonEncryption) explainLostKey(lost string, loads bool) (reason, next string) {
	agentlog, err := dbfile.Classify(filepath.Join(s.dir, dbencrypt.Files[1]))
	switch {
	case s.mainState() == dbfile.Encrypted:
		// The open that follows says what to do.
		return "the key is missing or does not open " + dbencrypt.Files[0] + ".", ""
	case loads:
		return lost, daemonEncryptNextStart
	case err != nil || agentlog == dbfile.Encrypted:
		return lost, s.lostKeyAdvice(false)
	}
	return lost, s.lostKeyAdvice(true)
}

// lostKeyAdvice is what to do when no key loads. A key file that is there may
// be the only good half of the key, so the line names the bad one, or none when
// that is not known. newKey also offers the ways that make a new key: they
// rename dbkey.json and dbkey.dev aside, but delete a dbkey.json.pending, so
// not beside one.
func (s *daemonEncryption) lostKeyAdvice(newKey bool) string {
	missing := func(name string) bool {
		_, err := os.Lstat(filepath.Join(s.dir, name))
		return errors.Is(err, fs.ErrNotExist)
	}
	noDev, noPending := missing(dbkey.DevKeyFile), missing(dbkey.PendingFile)
	if noDev && noPending && missing(dbkey.SidecarFile) {
		if newKey {
			return daemonEncryptNextLostKey
		}
		return daemonEncryptNextOldKey
	}

	var bad []string
	_, sidecarErr := dbkey.ReadSidecar(s.dir)
	key, err := s.store.LoadPending(s.dir)
	clear(key)
	sidecarBad := errors.Is(sidecarErr, dbkey.ErrSidecarCorrupt)
	switch {
	case sidecarBad:
		bad = append(bad, dbkey.SidecarFile+" is damaged")
	case errors.Is(err, dbkey.ErrKeyFileMissing):
		// noDev adds it.
	case errors.Is(err, dbkey.ErrSidecarCorrupt) && !errors.Is(err, dbkey.ErrKeyMissing):
		bad = append(bad, dbkey.DevKeyFile+" is damaged")
	case errors.Is(sidecarErr, fs.ErrNotExist) && errors.Is(err, dbkey.ErrKeyMissing):
		sidecarBad = true
		bad = append(bad, dbkey.SidecarFile+" is missing")
	}
	if noDev && (sidecarBad || errors.Is(err, dbkey.ErrKeyFileMissing)) {
		bad = append(bad, dbkey.DevKeyFile+" is missing")
	}

	line := "Put the old key files back in the workspace folder"
	switch len(bad) {
	case 1:
		line = bad[0] + ": put the old file back in the workspace folder"
	case 2:
		line = joinNames(bad) + ": put the old files back in the workspace folder"
	}
	if newKey && noPending {
		line += ", or sign in to an account again, or stop the background sync and run `watchtower db encrypt`"
	}
	return line + ". Do not overwrite or delete a dbkey file that is there: move it out of the folder first and keep it."
}

// explain is err's reason, a sentence, and what happens next, for any error
// but a lost key (explainLostKey).
func (s *daemonEncryption) explain(res dbencrypt.Result, err error) (reason, next string) {
	next = daemonEncryptNextStart
	switch {
	case errors.Is(err, dbencrypt.ErrGaveUp):
		return "it failed 3 times under this version.", daemonEncryptNextVersion
	case errors.Is(err, dbencrypt.ErrInUse):
		return "another process still has the file open.", daemonEncryptNextInUse
	case errors.Is(err, dbencrypt.ErrDisk):
		return strings.TrimPrefix(encryptDiskSentence(err), encryptFailedPrefix), next
	case errors.Is(err, dbencrypt.ErrUnsupportedFS):
		return strings.TrimPrefix(encryptSentenceUnsupported, encryptFailedPrefix), next
	case errors.Is(err, dbencrypt.ErrBusy):
		return "another database encryption is running.", next
	}
	if res.GaveUp {
		next = daemonEncryptNextVersion
	}
	if msg, ok := explainKeyError(err); ok {
		return msg, next
	}
	// The files' names are enough: no local path in the line.
	return strings.TrimSuffix(strings.ReplaceAll(err.Error(), s.dir+string(filepath.Separator), ""), ".") + ".", next
}

// lostKeyReason names a key that is gone, "" for any other error. The key
// failures' own sentences do not fit here: they offer a fresh start, and this
// database is plaintext and opens.
func lostKeyReason(err error) string {
	switch {
	case errors.Is(err, dbkey.ErrKeyFileMissing):
		return "the key file dbkey.dev is missing, and sign-ins may need it."
	case errors.Is(err, dbkey.ErrOtherPlatform):
		return "the key file dbkey.json belongs to another computer."
	case errors.Is(err, dbkey.ErrKeyMissing):
		return "a key file (dbkey.json or dbkey.dev) is missing, and sign-ins may need it."
	case errors.Is(err, dbkey.ErrSidecarCorrupt):
		return "a key file (dbkey.json or dbkey.dev) is damaged."
	case errors.Is(err, db.ErrWrongKey):
		return "the key does not open its file."
	}
	return ""
}
