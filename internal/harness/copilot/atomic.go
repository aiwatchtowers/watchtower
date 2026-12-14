package copilot

import (
	"fmt"
	"os"
	"path/filepath"
)

// renameFile is os.Rename; a test seam for the failure part-way.
var renameFile = os.Rename

// writeAtomic writes data to path through a temp file in the same folder and
// one rename (mode 0600, the folder made 0700 when missing): a reader sees
// the old file or the whole new one, never a part. A failed write or rename
// removes the temp file and leaves the old one as it was.
func writeAtomic(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("copilot: creating %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("copilot: writing %s: %w", path, err)
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("copilot: writing %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("copilot: writing %s: %w", path, err)
	}
	if err := renameFile(tmp, path); err != nil {
		return fmt.Errorf("copilot: writing %s: %w", path, err)
	}
	return nil
}

// removeFile removes path; a missing one is no error.
func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("copilot: removing %s: %w", path, err)
	}
	return nil
}
