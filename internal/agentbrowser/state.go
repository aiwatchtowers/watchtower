package agentbrowser

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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

// newExportFile names a fresh file in dir for one export.
func newExportFile(dir string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("naming the export file: %w", err)
	}
	return filepath.Join(dir, exportFilePrefix+hex.EncodeToString(b[:])+".json"), nil
}

// markdownLink finds a Markdown link's target: "[text](target)".
var markdownLink = regexp.MustCompile(`\]\(([^)\s]+)\)`)

// exportPath is the file the storage-state tool's answer links to,
// resolved against dir and refused unless it lies inside dir.
func exportPath(dir, answer string) (string, error) {
	m := markdownLink.FindStringSubmatch(answer)
	if m == nil {
		return "", fmt.Errorf("the storage-state answer has no file link (%d bytes)", len(answer))
	}
	p := m[1]
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	p = filepath.Clean(p)
	rel, err := filepath.Rel(filepath.Clean(dir), p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("the storage-state file is outside the output dir")
	}
	return p, nil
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
