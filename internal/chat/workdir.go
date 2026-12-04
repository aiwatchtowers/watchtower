package chat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"watchtower/internal/db"
)

// Where a chat works (spec 2026-12-03-chat-workbench-parity §3, D6). A chat
// bound to a workbench runs its Claude child in the workbench's home
// folder; any other chat in its own folder,
// <workspace>/chat-work/<conversation id>, created at the turn's start and
// removed with its conversation (RemoveChatWorkDir) or, when that never
// happened, at the next daemon start (SweepChatWorkDirs).
//
// Writers of a chat's own folder: its chat child (the files the model
// writes), the process running the child (creates it, HoldChatWorkDir), the
// conversation's delete (RemoveChatWorkDir) and the start-up sweep. A run
// holds a shared flock on the folder itself for as long as its child may
// write there; the delete and the sweep remove the folder only under an
// exclusive one, so neither ever removes it under a live turn. The lock is
// on the folder rather than the conversation's chat_turn_leases row: that
// row goes with the conversation by cascade, before the delete gets to the
// folder. The kernel frees the lock when the process dies (a crash, a kill,
// the Mac shutting down), so a dead run never keeps its folder.

// ChatWorkDirName is the folder under the workspace data folder that holds
// the chats' own folders.
const ChatWorkDirName = "chat-work"

// Test seams for the delete's wait (RemoveChatWorkDir): its bound, its poll
// and its clock.
var (
	chatWorkDirWait  = time.Duration(db.ChatLeaseStaleMS) * time.Millisecond
	chatWorkDirPoll  = 200 * time.Millisecond
	chatWorkDirNow   = time.Now
	chatWorkDirAfter = time.After
	// chatWorkDirOpenedHook runs between a hold's open and its lock.
	chatWorkDirOpenedHook func()
)

// chatWorkDirHoldWait bounds a run's wait to take its folder's shared lock
// while a delete or a sweep holds it exclusively (they hold it only to
// remove the folder); chatWorkDirHoldPause spaces the tries.
const (
	chatWorkDirHoldWait  = 5 * time.Second
	chatWorkDirHoldPause = 20 * time.Millisecond
)

// ChatWorkDir is conversation conv's own folder under workspaceDir.
func ChatWorkDir(workspaceDir string, conv int64) string {
	return filepath.Join(workspaceDir, ChatWorkDirName, strconv.FormatInt(conv, 10))
}

// EnsureChatWorkDir creates conv's own folder (0700, its parent too) and
// returns it. A symlink or a file in its place is refused (*WorkDirError):
// the folder is the chat's cwd, where its child writes without a card.
func EnsureChatWorkDir(workspaceDir string, conv int64) (string, error) {
	if conv <= 0 {
		return "", errors.New("a chat's own folder needs its conversation")
	}
	if workspaceDir == "" {
		return "", errors.New("a chat's own folder needs the workspace folder")
	}
	dir := ChatWorkDir(workspaceDir, conv)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return "", fmt.Errorf("creating the chats' work folder: %w", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", fmt.Errorf("creating the chat's work folder: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf("inspecting the chat's work folder: %w", err)
	}
	if !info.IsDir() {
		return "", &WorkDirError{Dir: dir, Reason: "it is not a folder"}
	}
	return dir, nil
}

// ChatCwd is where conv's Claude child runs: the home folder of workbench
// workbenchID when it is > 0 and the folder exists (own false), else the
// chat's own folder, created (own true). A workbench deleted, or a home
// folder gone from disk, falls back to the own folder: the next turn of a
// chat whose workbench went away works there.
func ChatCwd(d *db.DB, workspaceDir string, conv, workbenchID int64) (cwd string, own bool, err error) {
	if workbenchID > 0 {
		f, err := d.HomeFolder(context.Background(), workbenchID)
		switch {
		case err == nil:
			if info, serr := os.Stat(f.FolderPath); serr == nil && info.IsDir() {
				return f.FolderPath, false, nil
			}
		case !errors.Is(err, db.ErrWorkbenchNotFound):
			return "", false, fmt.Errorf("reading the chat's workbench folder: %w", err)
		}
	}
	dir, err := EnsureChatWorkDir(workspaceDir, conv)
	return dir, err == nil, err
}

// HoldChatWorkDir creates conv's own folder and takes its shared lock for
// the run: release frees it. A delete or a sweep that holds the folder
// (only to remove it) is waited for, then the folder is created again; a
// folder removed between this open and its lock is noticed (the open
// descriptor no longer names the path) and taken again.
func HoldChatWorkDir(workspaceDir string, conv int64) (release func(), err error) {
	deadline := time.Now().Add(chatWorkDirHoldWait)
	for {
		dir, err := EnsureChatWorkDir(workspaceDir, conv)
		if err != nil {
			return nil, err
		}
		fd, err := openWorkDir(dir)
		if err != nil {
			return nil, err
		}
		if chatWorkDirOpenedHook != nil {
			chatWorkDirOpenedHook()
		}
		ok, err := flockWorkDir(fd, syscall.LOCK_SH)
		if err == nil && ok && sameDir(fd, dir) {
			return func() {
				_ = syscall.Flock(fd, syscall.LOCK_UN)
				_ = syscall.Close(fd)
			}, nil
		}
		_ = syscall.Close(fd)
		if err != nil {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the chat's work folder %s stayed locked by its removal", dir)
		}
		time.Sleep(chatWorkDirHoldPause)
	}
}

// RemoveChatWorkDir removes conv's own folder once no run holds it: it waits
// for the run's lock (polling every chatWorkDirPoll) up to chatWorkDirWait,
// a chat lease's staleness bound. A run still holding it then (a stuck
// child) keeps the folder: no error, the next daemon start's sweep removes
// it, since the conversation is gone by then. A missing folder is no error.
// Called after the conversation's delete committed.
func RemoveChatWorkDir(workspaceDir string, conv int64) error {
	if workspaceDir == "" || conv <= 0 {
		return nil
	}
	dir := ChatWorkDir(workspaceDir, conv)
	deadline := chatWorkDirNow().Add(chatWorkDirWait)
	for {
		removed, err := removeIfFree(dir)
		if removed || err != nil {
			return err
		}
		if !chatWorkDirNow().Before(deadline) {
			return nil
		}
		<-chatWorkDirAfter(chatWorkDirPoll)
	}
}

// SweepChatWorkDirs removes every own folder under workspaceDir whose
// conversation no longer exists and that no run holds, and reports how
// many it removed. Entries that are not a conversation's folder are left
// alone. The daemon runs it at start.
func SweepChatWorkDirs(d *db.DB, workspaceDir string) (int, error) {
	root := filepath.Join(workspaceDir, ChatWorkDirName)
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading the chats' work folder: %w", err)
	}
	removed := 0
	var errs []error
	for _, e := range entries {
		conv, err := strconv.ParseInt(e.Name(), 10, 64)
		if err != nil || conv <= 0 || strconv.FormatInt(conv, 10) != e.Name() {
			continue
		}
		c, err := d.GetChatConversation(conv)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if c != nil {
			continue
		}
		ok, err := removeIfFree(filepath.Join(root, e.Name()))
		if err != nil {
			errs = append(errs, err)
		}
		if ok {
			removed++
		}
	}
	return removed, errors.Join(errs...)
}

// removeIfFree removes dir when no run holds it, under its exclusive lock
// (so no run can take it meanwhile). removed is true when the folder is
// gone — removed now or already missing; false while a run holds it.
func removeIfFree(dir string) (removed bool, err error) {
	fd, err := openWorkDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	var wd *WorkDirError
	if errors.As(err, &wd) {
		// Not a folder (a link, a file): nothing can hold it.
		if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("removing the chat's work folder: %w", err)
		}
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = syscall.Close(fd) }()
	ok, err := flockWorkDir(fd, syscall.LOCK_EX)
	if err != nil || !ok {
		return false, err
	}
	defer func() { _ = syscall.Flock(fd, syscall.LOCK_UN) }()
	if err := os.RemoveAll(dir); err != nil {
		return false, fmt.Errorf("removing the chat's work folder: %w", err)
	}
	return true, nil
}

// openWorkDir opens dir itself (never through a link) for its lock.
func openWorkDir(dir string) (int, error) {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	switch {
	case err == nil:
		return fd, nil
	case errors.Is(err, syscall.ENOENT):
		return -1, os.ErrNotExist
	case errors.Is(err, syscall.ELOOP), errors.Is(err, syscall.ENOTDIR):
		return -1, &WorkDirError{Dir: dir, Reason: "it is not a folder"}
	}
	return -1, fmt.Errorf("opening the chat's work folder: %w", err)
}

// flockWorkDir takes how (LOCK_SH or LOCK_EX) on fd without waiting; ok is
// false when someone else holds a conflicting lock.
func flockWorkDir(fd, how int) (ok bool, err error) {
	for {
		err = syscall.Flock(fd, how|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("locking the chat's work folder: %w", err)
	}
	return true, nil
}

// sameDir reports whether path still names the folder open as fd.
func sameDir(fd int, path string) bool {
	var open, now syscall.Stat_t
	if syscall.Fstat(fd, &open) != nil || syscall.Lstat(path, &now) != nil {
		return false
	}
	return open.Dev == now.Dev && open.Ino == now.Ino
}
