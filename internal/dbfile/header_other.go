//go:build !unix

package dbfile

import (
	"io"
	"os"
)

// readHeader reads path's first len(buf) bytes. Outside unix there are no
// POSIX record locks to lose on a close, so the file is opened and closed
// each time.
func readHeader(path string, buf []byte) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n, err := io.ReadFull(f, buf)
	if err == io.ErrUnexpectedEOF {
		err = io.EOF
	}
	return n, err
}

// readHeaderTransient is readHeader: nothing is kept outside unix.
func readHeaderTransient(path string, buf []byte) (int, error) {
	return readHeader(path, buf)
}
