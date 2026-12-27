package dbencrypt

import (
	"errors"
	"fmt"
	"path/filepath"

	"watchtower/internal/db"
	"watchtower/internal/dbfile"
)

// Check is the outcome of CheckDir, printed by `db encrypt --check --json`.
type Check struct {
	Due bool `json:"due"`
	// Reason: "plaintext" (a plaintext file to encrypt), "leftover" (a
	// crashed run's state to repair, a pending sidecar to commit or a restore
	// to finish) or "".
	Reason string `json:"reason"`
	// Files are the databases with something to do.
	Files []string `json:"files"`
	// DBBytes and WALBytes sum the plaintext files to export.
	DBBytes        int64 `json:"db_bytes"`
	WALBytes       int64 `json:"wal_bytes"`
	FreeDiskBytes  int64 `json:"free_disk_bytes"`
	NeedsDiskBytes int64 `json:"needs_disk_bytes"`
	DiskOK         bool  `json:"disk_ok"`
	// Skipped: "gave_up" or "restored" (then Due is false); older versions
	// also answered "no_keychain".
	Skipped  string `json:"skipped"`
	Failures int    `json:"failures"`
	// Swapped: some file is encrypted beside its plaintext original (a
	// crashed run's swap not yet retired); the Desktop offers the restore
	// from here.
	Swapped bool `json:"swapped"`
	// RestoreOffered: swapped, and the key fails permanently for every
	// swapped file (RestoreOffered, spec §6.3.1 step 2 without the lock);
	// the Desktop offers Restore Unencrypted Copy… only then.
	RestoreOffered bool `json:"restore_offered"`
}

// CheckDir reports whether Run has work in dir, or the error Run refuses the
// files with (ErrOrphanTemp, ErrTwoPlaintext), by reads only: file headers
// and sizes, the volume's free space, the Keychain's capability, and the
// failure counter (readFailures: an immutable read-only connection keyed
// with Store.LoadPending, which promotes nothing; unread, as 0, beside a
// -wal with frames or a -journal), and in the swapped state the restore's
// key proof (RestoreOffered: LoadPending and an immutable read-only verify). It
// takes no lock and creates no file.
func CheckDir(dir string, opts Options) (Check, error) {
	c := Check{Files: []string{}}
	states, err := Inspect(dir)
	if err != nil {
		return c, err
	}
	marker, err := ReadRestore(dir)
	if err != nil {
		return c, err
	}
	if marker != nil && marker.State == RestoreRestored && marker.Version == opts.Version {
		c.Skipped = "restored"
		return c, nil
	}
	if err := refuseTwoPlaintext(states); err != nil {
		return c, err
	}
	sidecar, pending, err := keyFiles(dir)
	if err != nil {
		return c, err
	}
	pendingSidecar := pending && !sidecar
	if !Due(states, pendingSidecar) {
		c.DiskOK = true
		return c, nil
	}

	plaintext, repair := false, false
	for _, s := range states {
		a := s.Action()
		if s.Main == dbfile.Encrypted && s.Temp == dbfile.Plaintext {
			c.Swapped = true
		}
		switch {
		case a != ActionNone:
			c.Files = append(c.Files, s.Name)
		case pendingSidecar && s.Name == Files[0] && s.Main == dbfile.Encrypted:
			c.Files = append(c.Files, s.Name)
			repair = true
		}
		switch a {
		case ActionEncrypt:
			plaintext = true
		case ActionCleanThenEncrypt:
			plaintext = true
			c.Reason = "leftover"
		case ActionRetire, ActionCleanTemp, ActionFinishRestore:
			repair = true
		case ActionNone, ActionRefuse: // refused above
		}
		if s.Main == dbfile.Plaintext && !s.Restoring {
			path := filepath.Join(dir, s.Name)
			size, err := fileSize(path)
			if err != nil {
				return c, err
			}
			wal, err := fileSize(path + "-wal")
			if err != nil {
				return c, err
			}
			c.DBBytes += size
			c.WALBytes += wal
		}
	}
	if c.Swapped {
		if c.RestoreOffered, err = RestoreOffered(dir, opts.Store); err != nil {
			return c, err
		}
	}
	if repair {
		c.Reason = "leftover"
	} else if c.Reason == "" {
		c.Reason = "plaintext"
	}
	c.NeedsDiskBytes = 2 * (c.DBBytes + c.WALBytes)
	if c.FreeDiskBytes, err = db.FreeDiskBytes(dir); err != nil {
		return c, fmt.Errorf("dbencrypt: free disk space: %w", err)
	}
	c.DiskOK = c.FreeDiskBytes >= c.NeedsDiskBytes

	// A repair runs whatever the Keychain or the counter say: Run handles
	// leftovers before either is consulted.
	if !repair && plaintext {
		if !sidecar && !pending {
			if opts.Store == nil {
				return c, errors.New("dbencrypt: no key store")
			}
			if _, err := opts.Store.Capability(); err != nil {
				return c, err
			}
		}
		failures, gaveUp, _, err := readFailures(dir, opts.Store, opts.Version)
		if err != nil {
			return c, err
		}
		c.Failures = failures
		if gaveUp {
			c.Skipped = "gave_up"
			return c, nil
		}
	}
	c.Due = true
	return c, nil
}
