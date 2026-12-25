package copilot

import (
	"fmt"
	"os"
	"path/filepath"
)

// renameFile is os.Rename; a test seam for the failure part-way.
var renameFile = os.Rename

// tempPrefix and tempSuffix frame a temp file's name:
// .<name>.<random>.tmp.
const (
	tempPrefix = "."
	tempSuffix = ".tmp"
)

// writeAtomic writes data to path through a temp file in the same folder and
// one rename (mode 0600, the folder made 0700 when missing): a reader sees
// the old file or the whole new one, never a part. A failed write or rename
// removes the temp file and leaves the old one as it was.
func writeAtomic(path string, data []byte) error {
	return publish(path, data, func(tmp, path string) error { return renameFile(tmp, path) })
}

// publish writes data to a temp file beside path (tempPattern) and lets
// place put it at path; the temp file is gone after, whatever place did.
func publish(path string, data []byte, place func(tmp, path string) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("copilot: creating %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, tempPrefix+filepath.Base(path)+".*"+tempSuffix)
	if err != nil {
		return fmt.Errorf("copilot: writing %s: %w", path, err)
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }() // renamed away already on success
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("copilot: writing %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("copilot: writing %s: %w", path, err)
	}
	if err := place(tmp, path); err != nil {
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
