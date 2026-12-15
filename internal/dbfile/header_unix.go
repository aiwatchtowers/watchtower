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

// held keeps every descriptor Classify opened, one per distinct file it has
// read, for the life of the process, and never closes them: a close would
// drop the POSIX locks this process's SQLite connections hold on that file,
// letting another process take it exclusively under a live reader. A new
// file at a path (a swap, a recreate) gets a new descriptor; the old one
// stays open, and so does the old file's space on disk once it is unlinked.
// The set stays small only because Classify is used on database files
// alone (a handful per process); every other file goes through
// ClassifyTransient. Do not close a kept descriptor even for an unlinked
// file: a pool connection may still hold locks on it. stray holds a descriptor that turned out to duplicate a kept one (the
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

// readHeaderTransient reads path's first len(buf) bytes without keeping a
// descriptor, except for a file Classify already keeps one for, which is
// read through it: closing a second descriptor on that file would drop the
// locks Classify's descriptor exists to keep. It holds the cache's lock
// from the lookup to the close, so Classify cannot start keeping the file
// in between.
func readHeaderTransient(path string, buf []byte) (int, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	key, err := inodeOf(fi)
	if err != nil {
		return 0, err
	}
	held.Lock()
	defer held.Unlock()
	if kept, ok := held.byInode[key]; ok {
		return kept.ReadAt(buf, 0)
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	// The path may name another file by now: a kept one must not lose
	// its locks to this descriptor's close.
	if ofi, serr := f.Stat(); serr != nil {
		err = serr
	} else if key, err = inodeOf(ofi); err == nil {
		if kept, ok := held.byInode[key]; ok {
			held.stray = append(held.stray, f)
			return kept.ReadAt(buf, 0)
		}
	}
	if err != nil {
		held.stray = append(held.stray, f) // an unknown file: never closed
		return 0, err
	}
	defer f.Close()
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
