package agentbrowser

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"watchtower/internal/fsutil"
)

// exportFilePrefix names the file ExportState asks the child to write the
// storage state to, inside OutputDir.
const exportFilePrefix = "wt-state-export-"

// stateFile is the storage state one child start reads: a 0600 temp file
// held from the stale-temp sweep for the child's whole life — @playwright/
// mcp reads it lazily on the first call and again whenever it relaunches
// Chrome. path is "" for an empty state.
type stateFile struct {
	path    string
	release func() // drops the hold and removes the file
}

// newStateFile writes state for one start. A hold that cannot be taken is
// logged; the file still works, unshielded from the sweep.
func (s *Session) newStateFile(state []byte) (stateFile, error) {
	if len(state) == 0 {
		return stateFile{release: func() {}}, nil
	}
	path, err := fsutil.WritePrivateTemp(fsutil.BrowserStateTempPrefix+"*.json", string(state))
	if err != nil {
		return stateFile{}, fmt.Errorf("storage state file: %w", err)
	}
	release, err := fsutil.HoldTempFile(path)
	if err != nil {
		s.logf("storage state file not shielded from the sweep: %v", err)
		release = func() { _ = os.Remove(path) }
	}
	return stateFile{path: path, release: release}, nil
}

// newConfigFile writes launchConfig(s.opts) to a 0600 temp file held from
// the sweep while the child runs (@playwright/mcp reads it at start and
// again when it relaunches Chrome); release removes it. It carries no
// secret: the granted domains only.
func (s *Session) newConfigFile() (stateFile, error) {
	path, err := fsutil.WritePrivateTemp(fsutil.BrowserConfigTempPrefix+"*.json", string(launchConfig(s.opts)))
	if err != nil {
		return stateFile{}, fmt.Errorf("browser config file: %w", withoutPath(err))
	}
	release, err := fsutil.HoldTempFile(path)
	if err != nil {
		s.logf("browser config file not shielded from the sweep: %v", withoutPath(err))
		release = func() { _ = os.Remove(path) }
	}
	return stateFile{path: path, release: release}, nil
}

// newChildFile names a fresh file in dir, prefix plus a random part plus
// ext, for the child to write: one export, one HTML or snapshot read.
func newChildFile(dir, prefix, ext string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("naming the child's file: %w", err)
	}
	return filepath.Join(dir, prefix+hex.EncodeToString(b[:])+ext), nil
}

// removeLeftovers removes every file in dir named with prefix but keep:
// for exports, the plaintext state of a call that gave up before the
// child wrote it; for the tool layer's scratch files, a read the same. dir is
// the caller's output dir (not under the temp sweep), so this is the only
// collector; keep is the export a call is still reading, which removes it
// itself. dir is listed, never globbed, so its name may hold any
// character. A dir of "" or one that does not exist holds none. The error
// names no path: it may reach a log.
func removeLeftovers(dir, prefix, keep string) error {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("listing the output dir: %w", withoutPath(err))
	}
	failed := 0
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		name := filepath.Join(dir, e.Name())
		if name == keep {
			continue
		}
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d leftover(s) not removed", failed)
	}
	return nil
}

// withoutPath is err's cause without the path a *fs.PathError carries.
func withoutPath(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// readExport reads the exported state at path (a regular file only) and
// removes it; the state must be JSON.
func readExport(path string) ([]byte, error) {
	defer func() { _ = os.Remove(path) }()
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("reading the storage-state file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("the storage-state file is not a regular file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the storage-state file: %w", err)
	}
	if !json.Valid(raw) {
		return nil, fmt.Errorf("the storage-state file is not JSON (%d bytes)", len(raw))
	}
	return raw, nil
}
