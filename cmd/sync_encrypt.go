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
	daemonEncryptKeyWarning = " The key is in the file dbkey.dev: a backup needs dbkey.dev and dbkey.json together with watchtower.db, and without them the database cannot be opened. Watchtower versions without database encryption cannot open the database."
	daemonEncryptFailed     = "Watchtower's encryption did not finish: "

	daemonEncryptNextStart   = "The next start of the background sync tries again."
	daemonEncryptNextVersion = "The next Watchtower version tries again. To try now, stop the background sync (`watchtower sync stop`, or the service), then run `watchtower db encrypt --force`."
	daemonEncryptNextInUse   = "Close the other Watchtower processes (agent sessions, `watchtower` commands), then restart the background sync."
	// daemonEncryptNextOtherKey: the key that loads is watchtower.db's or its
	// sign-ins', and only agentlog.db does not open with it.
	daemonEncryptNextOtherKey = "Keep every file whose name starts with dbkey as it is. " +
		"To go on, stop the background sync, move agentlog.db, agentlog.db-wal, agentlog.db-shm and agentlog.db.encrypting (those that are there) out of the folder, and start it again. " +
		"agentlog.db holds only agent analytics, and a new one is made."
	// daemonEncryptNewKeyFirst comes before every way with an old key file.
	// A new key can appear after the line with nobody signing in: an old
	// sign-in file moves into the database (secretstore.MoveAll), or a start
	// finds no key file at all.
	daemonEncryptNewKeyFirst = "Stop the background sync first. " +
		"If " + dbkey.SidecarFile + " or " + dbkey.DevKeyFile + " was made after this line was logged, " +
		"or a dbkey file with .stale- in its name has appeared since, a new key is in use: change no dbkey file."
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
// stopped: the owner must learn at once that watchtower.db now needs its key
// files. The file counts from its swap on, which Result.Files does not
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
	if isLostKey(err) {
		reason, next = s.keyState().explain()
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

// isLostKey: err says that the workspace's key is gone or opens nothing. The
// line then comes from the files (keyState), because an error of this kind
// does not tell which file is bad.
func isLostKey(err error) bool {
	return errors.Is(err, dbkey.ErrKeyMissing) || errors.Is(err, dbkey.ErrOtherPlatform) ||
		errors.Is(err, dbkey.ErrSidecarCorrupt) || errors.Is(err, db.ErrWrongKey)
}

// lostKeyState is what a workspace with a lost key holds.
type lostKeyState struct {
	main, agentlog lostKeyDatabase
	// sidecar and dev are what is wrong with dbkey.json and dbkey.dev, "" for
	// nothing known. pending: there is a dbkey.json.pending, which on Linux
	// holds no key bytes.
	sidecar, dev string
	pending      bool
	// loads: a key loads now, so the files changed since the failure or only
	// agentlog.db has another key.
	loads bool
}

// lostKeyDatabase is one database file. A file that cannot be read counts as
// encrypted.
type lostKeyDatabase struct {
	state dbfile.State
	// opened is why the key that loads was not seen to open an encrypted file:
	// db.ErrWrongKey, or an error that proves nothing, such as a busy file.
	opened error
}

// The values of lostKeyState.sidecar and dev.
const (
	keyFileMissing = "missing"
	keyFileDamaged = "damaged"
	keyFileFromMac = "from a Mac"
)

// keyState reads the workspace's lostKeyState. It changes no database and no
// key file; db.VerifyKey can create an empty -wal or -shm.
func (s *daemonEncryption) keyState() lostKeyState {
	var k lostKeyState
	sc, err := dbkey.ReadSidecar(s.dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		k.sidecar = keyFileMissing
	case errors.Is(err, dbkey.ErrSidecarCorrupt):
		k.sidecar = keyFileDamaged
	case err == nil && sc.Kind == dbkey.KindMac:
		k.sidecar = keyFileFromMac
	}
	info, err := os.Lstat(filepath.Join(s.dir, dbkey.DevKeyFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		k.dev = keyFileMissing
	case err == nil && info.Mode().IsRegular() && info.Size() != dbkey.KeyLen:
		k.dev = keyFileDamaged
	}
	_, err = os.Lstat(filepath.Join(s.dir, dbkey.PendingFile))
	k.pending = err == nil

	key, err := s.store.LoadPending(s.dir)
	defer clear(key)
	k.loads = err == nil
	database := func(name string) lostKeyDatabase {
		path := filepath.Join(s.dir, name)
		state, err := dbfile.Classify(path)
		if err != nil {
			return lostKeyDatabase{state: dbfile.Encrypted, opened: err}
		}
		if state == dbfile.Encrypted && k.loads {
			err = db.VerifyKey(path, key)
		}
		return lostKeyDatabase{state: state, opened: err}
	}
	k.main, k.agentlog = database(dbencrypt.Files[0]), database(dbencrypt.Files[1])
	return k
}

// explain is the reason, a sentence, and what to do next, "" when the open
// that follows says it. No advice puts a file over a key that loads or over a
// good key file.
func (k lostKeyState) explain() (reason, next string) {
	if k.loads {
		return k.explainLoadedKey()
	}
	reason = k.keyFilesReason()
	if k.main.state == dbfile.Plaintext {
		reason += ", and sign-ins may need the old key"
	}
	reason += "."
	switch {
	case k.main.state == dbfile.Encrypted:
		return reason, ""
	case k.agentlog.state == dbfile.Encrypted:
		// No key is made while a file is encrypted.
		return reason, k.putBack("")
	case k.main.state == dbfile.Absent:
		// The open that follows makes a new watchtower.db and its key.
		return reason, daemonEncryptNextStart
	}
	// The two ways that make a new key rename dbkey.json and dbkey.dev aside.
	return reason, k.putBack(", or sign in to an account again, or run `watchtower db encrypt`")
}

// explainLoadedKey is explain for a key that loads. Only a proof calls it
// wrong, and agentlog.db is given up only for a key that opened watchtower.db,
// or when watchtower.db is missing or not encrypted.
func (k lostKeyState) explainLoadedKey() (reason, next string) {
	main, agentlog := dbencrypt.Files[0], dbencrypt.Files[1]
	unchecked := func(name string) (string, string) {
		return "Watchtower could not check whether the key opens " + name + ".", daemonEncryptNextStart
	}
	switch {
	case errors.Is(k.main.opened, db.ErrWrongKey):
		return "the key does not open " + main + ".", ""
	case k.main.opened != nil:
		return unchecked(main)
	case errors.Is(k.agentlog.opened, db.ErrWrongKey):
		return agentlog + " is encrypted with another key, or is damaged.", daemonEncryptNextOtherKey
	case k.agentlog.opened != nil:
		return unchecked(agentlog)
	}
	return "the key failed at first, but it works now.", daemonEncryptNextStart
}

// keyFilesReason says what is wrong with the key files, without a full stop.
func (k lostKeyState) keyFilesReason() string {
	switch {
	case k.pending && k.sidecar == keyFileMissing && k.dev != "":
		// A kill while a first key was made leaves this too.
		return dbkey.PendingFile + " is there without a usable " + dbkey.DevKeyFile + ": a key was not finished, or its file is lost"
	case k.sidecar == "" && k.dev == "":
		return "the key does not load"
	case k.sidecar == k.dev:
		return dbkey.SidecarFile + " and " + dbkey.DevKeyFile + " are " + k.dev
	case k.dev == "":
		return dbkey.SidecarFile + " is " + k.sidecar
	case k.sidecar == "":
		return dbkey.DevKeyFile + " is " + k.dev
	}
	return dbkey.SidecarFile + " is " + k.sidecar + " and " + dbkey.DevKeyFile + " is " + k.dev
}

// putBack asks for the old key files, or for the one that is bad, and names
// the other ways. It first says how to see that a new key was made since the
// line: that key must not be written over. A file that is there may be the
// only good half of the key, so it moves out of the folder before the old one
// comes back.
func (k lostKeyState) putBack(otherWays string) string {
	files := "key files"
	switch {
	case k.sidecar != "" && k.dev == "":
		files = dbkey.SidecarFile
	case k.sidecar == "" && k.dev != "":
		files = dbkey.DevKeyFile
	}

	var bad []string // there, and not good
	if k.sidecar != "" && k.sidecar != keyFileMissing {
		bad = append(bad, dbkey.SidecarFile)
	}
	if k.dev != "" && k.dev != keyFileMissing {
		bad = append(bad, dbkey.DevKeyFile)
	}
	move, leave := "", " Leave any other dbkey file as it is."
	switch {
	case k.sidecar == "" && k.dev == "":
		move, leave = "move the dbkey files that are there out of the folder and keep them, then ", ""
	case len(bad) == 2:
		move = "move the " + joinNames(bad) + " that are there out of the folder and keep them, then "
	case len(bad) == 1:
		move = "move the " + bad[0] + " that is there out of the folder and keep it, then "
	case k.sidecar == keyFileMissing && k.dev == keyFileMissing && !k.pending:
		leave = "" // there is no other one
	}
	return daemonEncryptNewKeyFirst + " Otherwise, " + move + "put the old " + files + " back in the workspace folder" + otherWays + "." + leave
}

// explain is err's reason, a sentence, and what happens next, for any error
// but a lost key (lostKeyState.explain).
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
