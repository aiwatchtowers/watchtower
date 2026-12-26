// Package dbencrypt encrypts a workspace's plaintext databases in place
// (spec §6, Stage 3 of database encryption). This file reads the state the
// run starts from: which files are plaintext, which crash leftovers sit
// beside them and whether a restore of the unencrypted copy is unfinished.
// It reads file headers only and never opens SQLite.
package dbencrypt

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"watchtower/internal/db"
	"watchtower/internal/dbfile"
)

const (
	// SuffixEncrypting names the temp beside each database: the encrypted
	// copy before the swap, the plaintext original after it.
	SuffixEncrypting = ".encrypting"
	// LockFile is the flock that lets one run at a time touch the files.
	LockFile = "dbencrypt.lock"
	// RestoreMarker records an unfinished or finished restore of the
	// unencrypted copy (spec §6.3.1).
	RestoreMarker = "dbencrypt.restore"

	// RestoreRestoring and RestoreRestored are the marker's states.
	RestoreRestoring = "restoring"
	RestoreRestored  = "restored"
)

// ErrOrphanTemp is returned by Inspect when a plaintext temp sits beside a
// missing or zero-byte database: the temp is the only copy of the data. It is
// never read as "nothing to do": beside a fresh database the next Inspect
// would read the pair as the swapped state, or as a crash before the swap,
// and the run would delete the data. internal/db's openers refuse to make
// that fresh database with the same error.
var ErrOrphanTemp = db.ErrOrphanTemp

// ErrTwoPlaintext is a plaintext temp beside a plaintext database. A run's
// own copy is encrypted, and no stage of a run, a rollback or a restore ends
// with this pair: a person put one of the files there, and nothing says which
// one holds the data. Run and CheckDir return it as a *TwoPlaintextError and
// change nothing; internal/db opens the database as usual.
var ErrTwoPlaintext = errors.New("two unencrypted databases")

// TwoPlaintextError is ErrTwoPlaintext for the database Name.
type TwoPlaintextError struct{ Name string }

func (e *TwoPlaintextError) Error() string {
	return fmt.Sprintf("dbencrypt: %v: %s and %s", ErrTwoPlaintext, e.Name, e.Name+SuffixEncrypting)
}

func (e *TwoPlaintextError) Unwrap() error { return ErrTwoPlaintext }

// Files are the databases the step encrypts, in the order it handles them.
var Files = []string{"watchtower.db", "agentlog.db"}

// FileState is what the files on disk say about one database.
type FileState struct {
	Name string
	// Main is the header state of the database itself.
	Main dbfile.State
	// TempExists says whether Name+SuffixEncrypting exists at all; Temp is
	// its header state, Absent for a zero-byte file as for none.
	TempExists bool
	Temp       dbfile.State
	// Restoring is set when the workspace carries a "restoring" marker.
	Restoring bool
}

// Action is what a run must do for one file, read from its FileState
// (spec §6.3's table).
type Action int

const (
	// ActionNone: nothing to do (already encrypted, or no database yet).
	ActionNone Action = iota
	// ActionEncrypt: a plaintext database and no temp.
	ActionEncrypt
	// ActionCleanThenEncrypt: a plaintext database and a temp that is not
	// plaintext: crashed before the swap; delete the temp, then encrypt.
	ActionCleanThenEncrypt
	// ActionRetire: an encrypted database beside the plaintext original:
	// crashed after the swap, before the retire.
	ActionRetire
	// ActionCleanTemp: an encrypted database beside a temp that is not
	// plaintext (the retired, zeroed file, a zero-byte file or a copy):
	// crashed during the retire.
	ActionCleanTemp
	// ActionFinishRestore: any present database under a "restoring" marker:
	// the restore's resume finishes it from the files (spec §6.3.1) and sets
	// the encrypted file aside, never deletes it.
	ActionFinishRestore
	// ActionRefuse: a plaintext database and a plaintext temp
	// (ErrTwoPlaintext): a person decides which one to keep.
	ActionRefuse
)

// String names the action for messages and test output.
func (a Action) String() string {
	switch a {
	case ActionNone:
		return "none"
	case ActionEncrypt:
		return "encrypt"
	case ActionCleanThenEncrypt:
		return "clean_then_encrypt"
	case ActionRetire:
		return "retire"
	case ActionCleanTemp:
		return "clean_temp"
	case ActionFinishRestore:
		return "finish_restore"
	case ActionRefuse:
		return "refuse"
	}
	return fmt.Sprintf("Action(%d)", int(a))
}

// Action maps the file's state to what a run does with it.
//
// A missing or zero-byte database is a new one (a fresh install, or no agent
// log yet), so nothing is due beside an encrypted or zero-byte temp. A
// plaintext temp beside it never gets here: Inspect fails with ErrOrphanTemp.
//
// Under a "restoring" marker every present database returns
// ActionFinishRestore, whatever its temp: the restore's resume (spec §6.3.1)
// reads the files and decides the step itself (the proof and swap-back while
// the swap is not done, the set-aside after it, only the marker when nothing
// is left beside the database). Action never hands a restore in progress a
// retire, a clean-up or an encrypt, any of which could delete the encrypted
// file the restore keeps.
func (f FileState) Action() Action {
	if f.Main == dbfile.Absent {
		return ActionNone
	}
	if f.Restoring {
		return ActionFinishRestore
	}
	switch f.Main {
	case dbfile.Plaintext:
		switch {
		case !f.TempExists:
			return ActionEncrypt
		case f.Temp == dbfile.Plaintext:
			return ActionRefuse
		default:
			return ActionCleanThenEncrypt
		}
	case dbfile.Encrypted:
		switch {
		case !f.TempExists:
			return ActionNone
		case f.Temp == dbfile.Plaintext:
			return ActionRetire
		default:
			return ActionCleanTemp
		}
	case dbfile.Absent:
	}
	return ActionNone
}

// refuseTwoPlaintext is a *TwoPlaintextError for the first file whose action
// is ActionRefuse. Run and CheckDir ask it about every file before either
// does anything, so one such pair also holds back the other database.
func refuseTwoPlaintext(states []FileState) error {
	for _, s := range states {
		if s.Action() == ActionRefuse {
			return &TwoPlaintextError{Name: s.Name}
		}
	}
	return nil
}

// Inspect reads the state of every file in Files under dir, in Files' order,
// and the restore marker. Any file it cannot read, a torn marker included,
// is an error, and so is a plaintext temp beside a missing or zero-byte
// database (ErrOrphanTemp): a guess here could delete the only good copy.
func Inspect(dir string) ([]FileState, error) {
	restore, err := ReadRestore(dir)
	if err != nil {
		return nil, err
	}
	restoring := restore != nil && restore.State == RestoreRestoring

	states := make([]FileState, 0, len(Files))
	for _, name := range Files {
		s := FileState{Name: name, Restoring: restoring}
		if s.Main, err = dbfile.Classify(filepath.Join(dir, name)); err != nil {
			return nil, fmt.Errorf("dbencrypt: inspect: %w", err)
		}
		temp := filepath.Join(dir, name+SuffixEncrypting)
		switch _, err := os.Lstat(temp); {
		case err == nil:
			s.TempExists = true
		case !errors.Is(err, fs.ErrNotExist):
			return nil, fmt.Errorf("dbencrypt: inspect %s: %w", temp, err)
		}
		if s.TempExists {
			// Transient: Inspect never runs while this process has the temp
			// open in SQLite (encryptFile, retireLeftover and quickCheck
			// do, and retireLeftover keeps its descriptor through
			// dbfile.Classify), and a kept descriptor would hold a removed
			// temp's full size on disk.
			if s.Temp, err = dbfile.ClassifyTransient(temp); err != nil {
				return nil, fmt.Errorf("dbencrypt: inspect: %w", err)
			}
		}
		if s.Main == dbfile.Absent && s.Temp == dbfile.Plaintext {
			return nil, fmt.Errorf("dbencrypt: inspect: %w", &db.OrphanTempError{Path: filepath.Join(dir, name)})
		}
		states = append(states, s)
	}
	return states, nil
}

// Due reports whether a run has work: any file with an action, or a pending
// key sidecar beside an encrypted watchtower.db (crashed before the sidecar
// was committed; the run commits it, spec §6.3's last row).
func Due(states []FileState, pendingSidecar bool) bool {
	for _, s := range states {
		if s.Action() != ActionNone {
			return true
		}
		if pendingSidecar && s.Name == Files[0] && s.Main == dbfile.Encrypted {
			return true
		}
	}
	return false
}

// Restore is the restore marker's content (spec §6.3.1 steps 4 and 8).
type Restore struct {
	// State is RestoreRestoring or RestoreRestored.
	State string `json:"state"`
	// Version is the CLI version that wrote the marker.
	Version string `json:"version"`
	// Stamp is the set-aside stamp the restore names its files with.
	Stamp string `json:"stamp"`
}

// ReadRestore reads dir's restore marker. No marker is (nil, nil). A marker
// that cannot be read or parsed, or lacks a field, is an error naming the
// file, never read as "no marker": a torn "restoring" marker read as absent
// would let a run delete the encrypted file the restore set out to keep.
func ReadRestore(dir string) (*Restore, error) {
	path := filepath.Join(dir, RestoreMarker)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("dbencrypt: read %s: %w", path, err)
	}
	var r Restore
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("dbencrypt: torn %s: %w", path, err)
	}
	if r.State != RestoreRestoring && r.State != RestoreRestored {
		return nil, fmt.Errorf("dbencrypt: torn %s: state %q", path, r.State)
	}
	if r.Version == "" || r.Stamp == "" {
		return nil, fmt.Errorf("dbencrypt: torn %s: version or stamp missing", path)
	}
	return &r, nil
}
