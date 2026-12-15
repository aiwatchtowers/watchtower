//go:build unix

package dbfile

import (
	"fmt"
	"os"
	"sync"
	"syscall"
)

// inode names a file independently of its path.
type inode struct{ dev, ino uint64 }

// held keeps every descriptor Classify opened, one per file it has read,
// and never closes them: a close would drop the POSIX locks this process's
// SQLite connections hold on that file, letting another process take it
// exclusively under a live reader. A new file at a path (a swap, a
// recreate) gets a new descriptor; the old one stays open. A process
// classifies a handful of files over its life, so the set stays small.
// stray holds a descriptor that turned out to duplicate a kept one (the
// path changed between the stat and the open); it is kept for the same
// reason.
var held = struct {
	sync.Mutex
	byInode map[inode]*os.File
	stray   []*os.File
}{byInode: map[inode]*os.File{}}

// readHeader reads path's first len(buf) bytes through the kept descriptor
// of the file now at path, opening (never creating) it on first use. A
// missing file is fs.ErrNotExist; a short one is io.EOF with the bytes read.
func readHeader(path string, buf []byte) (int, error) {
	f, err := heldFile(path)
	if err != nil {
		return 0, err
	}
	return f.ReadAt(buf, 0)
}

func heldFile(path string) (*os.File, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	key, err := inodeOf(fi)
	if err != nil {
		return nil, err
	}
	held.Lock()
	defer held.Unlock()
	if f, ok := held.byInode[key]; ok {
		return f, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	// Key by what was opened: the path may name another file by now.
	ofi, err := f.Stat()
	if err == nil {
		key, err = inodeOf(ofi)
	}
	if err != nil {
		held.stray = append(held.stray, f)
		return nil, err
	}
	if kept, ok := held.byInode[key]; ok {
		held.stray = append(held.stray, f)
		return kept, nil
	}
	held.byInode[key] = f
	return f, nil
}

func inodeOf(fi os.FileInfo) (inode, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return inode{}, fmt.Errorf("no inode for %s", fi.Name())
	}
	return inode{dev: uint64(st.Dev), ino: uint64(st.Ino)}, nil //nolint:unconvert // Dev and Ino differ in type across unix systems
}
