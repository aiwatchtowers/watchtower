// Package dbfile holds the one rule that tells a plaintext SQLite file from an
// encrypted one: the file's header decides. It is a leaf package (standard
// library only, no cgo) so the key store, the opener and the tools that sit
// below internal/db all share it.
package dbfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

// State is what a database file's first bytes say about it.
type State int

const (
	// Absent is a missing or zero-byte file: a new database.
	Absent State = iota
	// Plaintext is a file that starts with the SQLite header.
	Plaintext
	// Encrypted is any other non-empty file, a short one included.
	Encrypted
)

// String names the state for messages.
func (s State) String() string {
	switch s {
	case Absent:
		return "absent"
	case Plaintext:
		return "plaintext"
	case Encrypted:
		return "encrypted"
	}
	return fmt.Sprintf("State(%d)", int(s))
}

// sqliteHeader is the first 16 bytes of every plaintext SQLite file.
var sqliteHeader = []byte("SQLite format 3\x00")

// Classify reads at most the first 16 bytes of path. An unreadable file is an
// error, never a guess.
func Classify(path string) (State, error) {
	f, err := os.Open(path) //nolint:gosec // path is a database path the caller owns
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Absent, nil
		}
		return Absent, fmt.Errorf("dbfile: classify %s: %w", path, err)
	}
	defer f.Close()

	buf := make([]byte, len(sqliteHeader))
	n, err := io.ReadFull(f, buf)
	switch {
	case n == 0 && errors.Is(err, io.EOF):
		return Absent, nil
	case err != nil && !errors.Is(err, io.ErrUnexpectedEOF):
		return Absent, fmt.Errorf("dbfile: classify %s: %w", path, err)
	case n == len(sqliteHeader) && bytes.Equal(buf, sqliteHeader):
		return Plaintext, nil
	}
	return Encrypted, nil
}
