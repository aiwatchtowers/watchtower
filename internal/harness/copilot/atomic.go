package copilot

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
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
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("copilot: creating %s: %w", filepath.Dir(path), err)
	}
	return publish(path, data, func(tmp, path string) error { return renameFile(tmp, path) })
}

// publish writes data to a temp file beside path (tempPattern) and lets
// place put it at path; the temp file is gone after, whatever place did. It
// makes no folder: a missing one is fs.ErrNotExist.
func publish(path string, data []byte, place func(tmp, path string) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), tempPrefix+filepath.Base(path)+".*"+tempSuffix)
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

var errNotOurKind = errors.New("not a regular file of the expected size")

// readRegular reads the regular file at path, at most limit bytes. It
// follows no symlink and never blocks on a FIFO; the type and the size are
// those of the open file.
func readRegular(path string, limit int64) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller names the file
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller names the file
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errNotOurKind
	}
	// One byte past the limit: a file that grew after the Fstat is refused,
	// never judged by its first bytes.
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err == nil && int64(len(raw)) > limit {
		err = errNotOurKind
	}
	return raw, err //nolint:wrapcheck // the caller names the file
}

// removeFile removes path; a missing one is no error.
func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("copilot: removing %s: %w", path, err)
	}
	return nil
}
