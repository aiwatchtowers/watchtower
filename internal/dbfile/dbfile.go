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
//
// Use it on the database files themselves (watchtower.db, agentlog.db, a
// --file database), which this process may hold SQLite handles on. On unix
// the header is read through a descriptor kept open for the life of the
// process, one per distinct file Classify has read (readHeader): closing any
// descriptor on a file drops every POSIX lock the process holds on it, the
// locks of its SQLite connections included. Every file classified here stays
// allocated on disk until the process exits, even once unlinked, so other
// files (temps, copies, -wal files) go through ClassifyTransient.
func Classify(path string) (State, error) {
	return classify(path, readHeader)
}

// ClassifyTransient is Classify for a file this process opens no SQLite
// handle on: an encryption temp outside the run that writes it, a plaintext
// copy, a -wal file (SQLite takes no POSIX lock on one). It keeps no
// descriptor, so a file it read and that is later removed frees its space.
// A file Classify has read before is read through Classify's descriptor, so
// a database that was swapped to a temp name loses no lock either.
func ClassifyTransient(path string) (State, error) {
	return classify(path, readHeaderTransient)
}

func classify(path string, read func(string, []byte) (int, error)) (State, error) {
	buf := make([]byte, len(sqliteHeader))
	n, err := read(path, buf)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Absent, nil
	case n == 0 && errors.Is(err, io.EOF):
		return Absent, nil
	case err != nil && !errors.Is(err, io.EOF):
		return Absent, fmt.Errorf("dbfile: classify %s: %w", path, err)
	case n == len(sqliteHeader) && bytes.Equal(buf, sqliteHeader):
		return Plaintext, nil
	}
	return Encrypted, nil
}
