package mcp

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	"watchtower/internal/foldertools"
	"watchtower/internal/fsutil"
)

// readyLockWait bounds the wait for the ready file's lock: a caller's probe
// takes it for a moment, and nothing else should. A var for tests.
var readyLockWait = 2 * time.Second

// WithFolder mounts the folder tools of f beside the server's own. They are
// the SDK server's, not the registry's, on purpose: the registry's read budget
// (READ-01) counts company data, and its filter, gate and result check judge
// registry tools. The caller keeps f open while the server runs.
func WithFolder(f *foldertools.Folder) ServerOption {
	return func(srv *Server) { srv.folder = f }
}

// WithReadyLock makes the server hold a shared flock on its ready file
// (WithReadyFile) from the handshake until it stops serving. The kernel drops
// it with the process, so a held lock says that a server is alive, which the
// file alone does not.
func WithReadyLock() ServerOption {
	return func(srv *Server) { srv.readyLock.wanted = true }
}

// NewFolderServer serves the tools of f and nothing else: no database, no
// registry. Of the options only WithReadyFile and WithReadyLock mean anything
// here.
func NewFolderServer(f *foldertools.Folder, opts ...ServerOption) *Server {
	srv := newBareServer(opts)
	srv.folder = f
	f.Register(srv.s)
	return srv
}

func (srv *Server) isFolderTool(name string) bool {
	if srv.folder == nil {
		return false
	}
	switch name {
	case foldertools.ToolList, foldertools.ToolSearch, foldertools.ToolRead:
		return true
	}
	return false
}

// readyLock is the server's lock on its ready file.
type readyLock struct {
	wanted bool // WithReadyLock

	mu     sync.Mutex
	closed bool // the server stopped serving: a late handshake takes no lock
	unlock func()
}

// take locks path, waiting readyLockWait at most and no longer than ctx.
func (l *readyLock) take(ctx context.Context, path string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.wanted || l.closed || l.unlock != nil {
		return nil
	}
	// Opening the lock follows a link and creates what it names.
	if fi, err := os.Lstat(path); err != nil {
		return err
	} else if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	ctx, cancel := context.WithTimeout(ctx, readyLockWait)
	defer cancel()
	unlock, err := fsutil.LockFileShared(ctx, path)
	if err != nil {
		return err
	}
	l.unlock = unlock
	return nil
}

func (l *readyLock) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.unlock != nil {
		l.unlock()
		l.unlock = nil
	}
}

// markReady creates the ready file, changing none that is there (an agent CLI
// can start the server twice), and takes its lock when WithReadyLock asked
// for it. A failure is only logged: the server works, and the caller that
// misses the file or the lock fails its own call.
func (srv *Server) markReady(ctx context.Context) {
	if srv.readyFile == "" {
		return
	}
	f, err := os.OpenFile(srv.readyFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		err = f.Close()
	}
	if err != nil && !errors.Is(err, os.ErrExist) {
		log.Printf("mcp: writing the ready file: %v", err)
		return
	}
	if err := srv.readyLock.take(ctx, srv.readyFile); err != nil {
		log.Printf("mcp: locking the ready file: %v", err)
	}
}
