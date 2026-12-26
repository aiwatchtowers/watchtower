package cmd

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/dbencrypt"
	"watchtower/internal/dbkey"
)

// The sentence each named key failure shows (spec §5.4, §8, §8.1), the same
// for every command that opens the database. cmd/testdata/dbkey/key_error_sentences.json
// holds them keyed by the sentinel's name (<n> standing for the status), and
// the Desktop's test reads that file.
const (
	keySentenceLocked         = "Watchtower's database key is not available until you log in once after a restart."
	keySentenceKeyMissing     = "Watchtower can't unlock its database on this Mac. Enter your recovery phrase or start fresh in Watchtower (watchtower db key recovery unlock / db start-fresh)."
	keySentenceKeyFileMissing = "Watchtower can't unlock its database: its key file (dbkey.dev) is missing. Put the file back in the workspace folder, or start fresh (watchtower db start-fresh)."
	keySentenceKeyFileExposed = "Watchtower won't use its key file (dbkey.dev), because other users of this computer can read or replace it. Run chmod 600 on the file in the workspace folder, then try again. If that does not help, the disk keeps no file permissions: move the workspace folder to one that does."
	keySentenceWrongKey       = "Watchtower's database key on this Mac doesn't open its database, and a recovery phrase can't help. Start fresh in Watchtower, or send a report with Report a Problem (watchtower db start-fresh)."
	keySentenceNoEntitlement  = "This database is locked to the signed Watchtower app on this Mac. Use the installed app, or point this build at its own workspace."
	keySentenceKeychain       = "Watchtower couldn't read its database key. (OSStatus <n>)"
	keySentenceSidecarCorrupt = "Watchtower couldn't read its database key. Its key file (dbkey.json) is damaged."
	keySentenceCreateBusy     = "Another Watchtower process is changing the database key. Try again in a moment."
	keySentenceNoKeySource    = "This Watchtower build can't open encrypted databases. Use the installed app's watchtower command."
	keySentenceDamaged        = "The database file is damaged and can't be opened."
)

// keyErrorSentences maps each sentinel's name to its sentence; a test pins it
// against cmd/testdata/dbkey/key_error_sentences.json.
var keyErrorSentences = map[string]string{
	"ErrLocked":          keySentenceLocked,
	"ErrKeyMissing":      keySentenceKeyMissing,
	"ErrKeyFileMissing":  keySentenceKeyFileMissing,
	"ErrKeyFileExposed":  keySentenceKeyFileExposed,
	"ErrWrongKey":        keySentenceWrongKey,
	"ErrNoEntitlement":   keySentenceNoEntitlement,
	"ErrKeychain":        keySentenceKeychain,
	"ErrSidecarCorrupt":  keySentenceSidecarCorrupt,
	"ErrCreateBusy":      keySentenceCreateBusy,
	"ErrNoKeySource":     keySentenceNoKeySource,
	"ErrDatabaseDamaged": keySentenceDamaged,
}

// keyError is a named key failure: its JSON code (db start-fresh's error
// codes) and the owner's sentence.
type keyError struct {
	code, msg string
}

// classifyKeyError names err's key failure. The order matters: ForNew (a
// creating open) reports a damaged sidecar beside a database as
// ErrKeyMissing wrapping ErrSidecarCorrupt, which reads as key missing (as
// dbkey's Status does); Existing (the open of an encrypted file) reports it
// as ErrSidecarCorrupt alone, which reads as sidecar_corrupt and offers no
// Start fresh: the owner moves dbkey.json aside, and the file then reads as
// key missing, open to the recovery phrase (the troubleshooting guide).
// ErrNoKeySource wraps nothing. Any other error is not a key failure (ok
// false), and never reads as key missing: only ErrKeyMissing, ErrWrongKey
// and ErrDatabaseDamaged (a file the key cannot open that cannot be its
// database, spec §8.1 O15) offer Start fresh.
func classifyKeyError(err error) (keyError, bool) {
	var status *dbkey.OSStatusError
	switch {
	case err == nil:
		return keyError{}, false
	case errors.Is(err, db.ErrNoKeySource):
		return keyError{"no_key_source", keySentenceNoKeySource}, true
	case errors.Is(err, dbkey.ErrLocked):
		return keyError{"locked", keySentenceLocked}, true
	case errors.Is(err, dbkey.ErrNoEntitlement):
		return keyError{"no_entitlement", keySentenceNoEntitlement}, true
	case errors.Is(err, dbkey.ErrKeyFileExposed):
		return keyError{"key_file_exposed", keySentenceKeyFileExposed}, true
	case errors.Is(err, dbkey.ErrKeyFileMissing):
		return keyError{"key_missing", keySentenceKeyFileMissing}, true
	case errors.Is(err, dbkey.ErrKeyMissing):
		return keyError{"key_missing", keySentenceKeyMissing}, true
	case errors.Is(err, db.ErrDatabaseDamaged):
		return keyError{"damaged", keySentenceDamaged}, true
	case errors.Is(err, db.ErrWrongKey):
		return keyError{"wrong_key", keySentenceWrongKey}, true
	case errors.Is(err, dbkey.ErrCreateBusy):
		return keyError{"create_busy", keySentenceCreateBusy}, true
	case errors.Is(err, dbkey.ErrSidecarCorrupt), isKeyFileReadError(err):
		return keyError{"sidecar_corrupt", keySentenceSidecarCorrupt}, true
	case errors.As(err, &status):
		return keyError{"keychain", strings.Replace(keySentenceKeychain, "<n>", fmt.Sprint(status.Status), 1)}, true
	case errors.Is(err, dbkey.ErrKeychain):
		// No status to show: the sentence's title alone.
		return keyError{"keychain", strings.TrimSuffix(keySentenceKeychain, " (OSStatus <n>)")}, true
	}
	return keyError{}, false
}

// explainKeyError is the owner's sentence for a key failure anywhere in
// err's chain, for an unencrypted original with no database beside it
// (db.ErrOrphanTemp) or for one beside an unencrypted database
// (dbencrypt.TwoPlaintextError); those two are no key failures and so have no
// code of their own. ok is false for any other error.
func explainKeyError(err error) (msg string, ok bool) {
	if errors.Is(err, db.ErrOrphanTemp) {
		return orphanTempSentence(err), true
	}
	var two *dbencrypt.TwoPlaintextError
	if errors.As(err, &two) {
		return twoPlaintextSentence(two), true
	}
	ke, ok := classifyKeyError(err)
	return ke.msg, ok
}

// orphanTempSentence is the refusal beside an unencrypted original whose
// database is missing or empty. It names both files when err does.
func orphanTempSentence(err error) string {
	var orphan *db.OrphanTempError
	if !errors.As(err, &orphan) {
		return encryptSentenceOrphanTemp
	}
	name := filepath.Base(orphan.Path)
	return fmt.Sprintf("Watchtower found %[1]s.encrypting, an unencrypted copy of its database, but %[1]s is missing or empty, so it changed nothing. "+
		"If you moved %[1]s, stop Watchtower, then put that same file back, with its -wal and -shm if you moved them, not an older copy: Watchtower could then delete %[1]s.encrypting. "+
		"If you do not have it, stop Watchtower, move %[1]s-wal and %[1]s-shm out of the folder if they are there, then rename %[1]s.encrypting to %[1]s.", name)
}

// twoPlaintextSentence is the refusal of an unencrypted .encrypting file
// beside an unencrypted database. The database's -wal goes with it: beside
// the other file SQLite would read it as that one's.
func twoPlaintextSentence(err *dbencrypt.TwoPlaintextError) string {
	return fmt.Sprintf("Watchtower found two unencrypted databases, %[1]s and %[1]s.encrypting, and cannot tell which one has your data, so it changed nothing. "+
		"Stop Watchtower, then keep the file with the right data as %[1]s and move the other one out of the folder. "+
		"If the right one is %[1]s.encrypting, first move %[1]s, %[1]s-wal and %[1]s-shm out of the folder, then rename %[1]s.encrypting to %[1]s.", err.Name)
}

// hookErrorText is err as a hook's stderr line shows it: a key failure's
// sentence (never the opener's text with the database path), else err.
func hookErrorText(err error) string {
	if msg, ok := explainKeyError(err); ok {
		return msg
	}
	return err.Error()
}

// printHookKeyError prints err's key sentence as one stderr line when err is
// a key failure, for a hook that is otherwise silent on a failed open; it
// prints nothing for any other error. The hook's stdout and exit code do not
// change.
func printHookKeyError(stderr io.Writer, err error) {
	if msg, ok := explainKeyError(err); ok {
		_, _ = fmt.Fprintf(stderr, "watchtower: %s\n", msg)
	}
}

// isKeyFileReadError: dbkey.json or dbkey.dev exists but could not be read
// (dbkey's Store returns the raw I/O error). A key file that cannot be read
// is a damaged one to retry, never a missing key.
func isKeyFileReadError(err error) bool {
	var pe *fs.PathError
	if !errors.As(err, &pe) || errors.Is(err, fs.ErrNotExist) {
		return false
	}
	switch filepath.Base(pe.Path) {
	case dbkey.SidecarFile, dbkey.DevKeyFile:
		return true
	}
	return false
}
