package dbkey

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Sidecar is dbkey.json: which key opens the workspace's databases. It holds
// no secret.
type Sidecar struct {
	Format int    `json:"format"`
	KeyID  string `json:"key_id"`
	Kind   Kind   `json:"kind"`
	// CreatedAt is RFC 3339 UTC.
	CreatedAt string `json:"created_at"`
	// RestoredAt is RFC 3339 UTC, set only when a recovery phrase unlocked
	// the database on this Mac.
	RestoredAt string `json:"restored_at,omitempty"`
}

// ReadSidecar reads dir/dbkey.json. A missing file wraps fs.ErrNotExist; a
// file that cannot be trusted is ErrSidecarCorrupt.
func ReadSidecar(dir string) (Sidecar, error) {
	return readSidecarFile(filepath.Join(dir, SidecarFile))
}

func readSidecarFile(path string) (Sidecar, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Sidecar{}, fmt.Errorf("dbkey: read %s: %w", filepath.Base(path), err)
	}
	return parseSidecar(data)
}

func parseSidecar(data []byte) (Sidecar, error) {
	var sc Sidecar
	if err := json.Unmarshal(data, &sc); err != nil {
		return Sidecar{}, fmt.Errorf("%w: %w", ErrSidecarCorrupt, err)
	}
	switch {
	case sc.Format != SidecarFormat:
		return Sidecar{}, fmt.Errorf("%w: format %d", ErrSidecarCorrupt, sc.Format)
	case !validKeyID(sc.KeyID):
		return Sidecar{}, fmt.Errorf("%w: key id %q", ErrSidecarCorrupt, sc.KeyID)
	case sc.Kind != KindMac && sc.Kind != KindDev:
		return Sidecar{}, fmt.Errorf("%w: kind %q", ErrSidecarCorrupt, sc.Kind)
	}
	if sc.RestoredAt != "" {
		if _, err := time.Parse(time.RFC3339, sc.RestoredAt); err != nil {
			return Sidecar{}, fmt.Errorf("%w: restored_at %q", ErrSidecarCorrupt, sc.RestoredAt)
		}
	}
	return sc, nil
}

// validKeyID: 32 lowercase hex characters (16 random bytes).
func validKeyID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// writeNewFile creates path (it must not exist) at 0600, writes data and
// fsyncs the file and its directory. A write that fails, as on a full disk,
// removes the file it created; one that was there before stays.
func writeNewFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("dbkey: create %s: %w", filepath.Base(path), err)
	}
	if err := fillNewFile(f, path, data); err != nil {
		return errors.Join(err, removeMade(path))
	}
	return nil
}

// removeMade removes a file this process made in a call that then failed.
func removeMade(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("dbkey: remove %s: %w", filepath.Base(path), err)
	}
	return nil
}

// fillNewFile is writeNewFile once f is created; it closes f.
func fillNewFile(f *os.File, path string, data []byte) error {
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("dbkey: write %s: %w", filepath.Base(path), err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("dbkey: sync %s: %w", filepath.Base(path), err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("dbkey: close %s: %w", filepath.Base(path), err)
	}
	return syncDir(filepath.Dir(path))
}

// syncDir makes a create or rename in dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("dbkey: open dir: %w", err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("dbkey: sync dir: %w", err)
	}
	return nil
}
