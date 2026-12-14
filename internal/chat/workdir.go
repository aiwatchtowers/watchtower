package chat

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"watchtower/internal/db"
)

// Where a chat works (spec 2026-12-03-chat-workbench-parity §3, D6). A chat
// bound to a workbench runs its Claude child in the workbench's home
// folder; any other chat in its own folder,
// <db dir>/chat-work/<db file name>/<conversation id> — one folder per
// database file, as the chat leases are, so a sweep on one database never
// touches another's — created at the turn's start and removed with its
// conversation (RemoveChatWorkDir, RemoveFreeChatWorkDirs) or, when that
// never happened, at the next daemon start (SweepChatWorkDirs).
//
// Writers of a chat's own folder: its chat child (the files the model
// writes), the process running the child (creates it, HoldChatWorkDir), the
// clean-ups after a conversation's delete and the start-up sweep. Every
// deleter of chat_conversations runs one after its commit:
//   - the chat engine's delete and its discard of an untouched draft
//     (chatengine: RemoveChatWorkDir);
//   - the tower's chat.delete, the draft rekey that replaces an empty chat
//     (chat.context) and the empty code questions' clean-up
//     (chatstore: RemoveChatWorkDir);
//   - Store.Delete / DeleteIfUntouched (chatstore, called by the engine
//     above);
//   - a meeting's delete (chatstore meetings.delete, DeleteMeetingTranscriptTx),
//     an idea's delete and a chat idea's undo (inboxfeed: DeleteIdeaTx,
//     UndoChatIdeaTx): each returns the chats it deleted, and only their
//     folders go (RemoveChatWorkDir);
//   - a workbench's delete with its code questions, spec review threads and
//     "Not clear?" chats (db.DeleteWorkbenchChats, from cmd's workbench
//     delete): a CLI run, so it removes theirs without waiting
//     (RemoveFreeChatWorkDirs) and a folder still in use waits for the next
//     daemon start.
// No delete scans the whole folder: only the start-up sweep does.
// The start-up sweep catches what any of them missed (a crash between the
// commit and the clean-up). A run holds a shared flock on the folder itself
// for as long as its child may write there; the clean-ups remove the folder
// only under an exclusive one taken without waiting, and only while the
// path still names the folder they locked, so none ever removes a folder
// under a live turn: the run wins every race. The lock is on the folder
// rather than the conversation's chat_turn_leases row: that row goes with
// the conversation by cascade, before the clean-up gets to the folder. The
// kernel frees the lock when the process dies (a crash, a kill, the Mac
// shutting down), so a dead run never keeps its folder.

// ChatWorkDirName is the folder beside the database file that holds the
// chats' own folders, one subfolder per database file.
const ChatWorkDirName = "chat-work"

// Test seams for the delete's wait (RemoveChatWorkDir): its bound, its poll
// and its clock.
var (
	chatWorkDirWait  = time.Duration(db.ChatLeaseStaleMS) * time.Millisecond
	chatWorkDirPoll  = 200 * time.Millisecond
	chatWorkDirNow   = time.Now
	chatWorkDirAfter = time.After
	// chatWorkDirOpenedHook runs between a hold's or a removal's open and
	// its lock, with the folder's path.
	chatWorkDirOpenedHook func(dir string)
	// chatWorkDirStepHook runs at a removal's steps: "open" before it opens
	// the chat-work levels, "level <name>" between its look at a level and
	// its open, "opened" after, "lstat" between its look at the
	// conversation's entry and its open.
	chatWorkDirStepHook func(step string)
	// chatWorkDirFDDir is where an open descriptor is reopened as a folder
	// (rootOfDescriptor).
	chatWorkDirFDDir = "/dev/fd/"
)

func chatWorkDirStep(step string) {
	if chatWorkDirStepHook != nil {
		chatWorkDirStepHook(step)
	}
}

// chatWorkDirHoldWait bounds a run's wait to take its folder's shared lock
// while a delete or a sweep holds it exclusively (they hold it only to
// remove the folder); chatWorkDirHoldPause spaces the tries.
const (
	chatWorkDirHoldWait  = 5 * time.Second
	chatWorkDirHoldPause = 20 * time.Millisecond
)

// chatWorkRoot is the folder holding the own folders of the database at
// dbPath's conversations.
func chatWorkRoot(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), ChatWorkDirName, filepath.Base(dbPath))
}

// ChatWorkDir is conversation conv's own folder for the database at dbPath.
func ChatWorkDir(dbPath string, conv int64) string {
	return filepath.Join(chatWorkRoot(dbPath), strconv.FormatInt(conv, 10))
}

// DatabaseFile is d's main database file, absolute: the file the handle
// has open, whatever path (relative, through a link) it was opened by. ""
// only for a database with no file (in memory); a failed read is an error,
// never taken for one. The chat leases and folders live beside it, and the
// chat's MCP servers are given it, since they run in another cwd.
func DatabaseFile(d *db.DB) (string, error) {
	var file string
	if err := d.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file); err != nil {
		return "", fmt.Errorf("reading the database's file: %w", err)
	}
	if file != "" && !filepath.IsAbs(file) {
		abs, err := filepath.Abs(file)
		if err != nil {
			return "", fmt.Errorf("resolving the database's file: %w", err)
		}
		file = abs
	}
	return file, nil
}

// ownedDir checks dir is a real folder (never a link) of this user: the
// chat-work levels are walked and removed in, so one planted elsewhere or
// by someone else is refused (*WorkDirError), never followed.
func ownedDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return &WorkDirError{Dir: dir, Reason: "it is not a folder"}
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return &WorkDirError{Dir: dir, Reason: "another user owns it"}
	}
	return nil
}

// ensureOwnedDir creates dir (0700) when missing and checks it (ownedDir).
// One that was already there and that others may enter or write (an old
// umask, a manual chmod) is refused (*WorkDirError): it is never chmodded
// by path, which a swapped link could redirect.
func ensureOwnedDir(dir string) error {
	err := os.Mkdir(dir, 0o700)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("creating the chat's work folder: %w", err)
	}
	if err := ownedDir(dir); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return &WorkDirError{Dir: dir, Reason: fmt.Sprintf("others can open it (mode %04o)", info.Mode().Perm())}
	}
	return nil
}

// rootChecked reports whether dbPath's chat-work levels exist and are this
// user's own folders; missing is (false, nil), anything else an error.
func rootChecked(dbPath string) (bool, error) {
	for _, dir := range []string{filepath.Join(filepath.Dir(dbPath), ChatWorkDirName), chatWorkRoot(dbPath)} {
		if err := ownedDir(dir); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
			return false, err
		}
	}
	return true, nil
}

// EnsureChatWorkDir creates conv's own folder (0700, its levels too) and
// returns it. A link, a file or another user's folder at any chat-work
// level is refused (*WorkDirError): the folder is the chat's cwd, where its
// child writes without a card.
func EnsureChatWorkDir(dbPath string, conv int64) (string, error) {
	if conv <= 0 {
		return "", errors.New("a chat's own folder needs its conversation")
	}
	if !filepath.IsAbs(dbPath) {
		return "", errors.New("a chat's own folder needs the database file")
	}
	dir := ChatWorkDir(dbPath, conv)
	for _, level := range []string{filepath.Join(filepath.Dir(dbPath), ChatWorkDirName), chatWorkRoot(dbPath), dir} {
		if err := ensureOwnedDir(level); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// ChatCwd is where conv's Claude child runs: the home folder of workbench
// workbenchID when it is > 0 and the folder exists (own false), else the
// chat's own folder, created (own true). A workbench deleted, or a home
// folder gone from disk (or no longer a folder), falls back to the own
// folder: the next turn of a chat whose workbench went away works there. A
// home folder that is there but cannot be checked (no access, an I/O
// error) fails the run (*WorkbenchFolderError): the chat never silently
// moves out of the owner's repository.
func ChatCwd(d *db.DB, dbPath string, conv, workbenchID int64) (cwd string, own bool, err error) {
	if workbenchID > 0 {
		f, err := d.HomeFolder(context.Background(), workbenchID)
		switch {
		case err == nil:
			info, serr := os.Stat(f.FolderPath)
			switch {
			case serr == nil && info.IsDir():
				return f.FolderPath, false, nil
			case serr != nil && !errors.Is(serr, fs.ErrNotExist) && !errors.Is(serr, syscall.ENOTDIR):
				return "", false, &WorkbenchFolderError{Dir: f.FolderPath, Err: serr}
			}
		case !errors.Is(err, db.ErrWorkbenchNotFound):
			return "", false, fmt.Errorf("reading the chat's workbench folder: %w", err)
		}
	}
	dir, err := EnsureChatWorkDir(dbPath, conv)
	return dir, err == nil, err
}

// HoldChatWorkDir creates conv's own folder and takes its shared lock for
// the run: release frees it. A delete or a sweep that holds the folder
// (only to remove it) is waited for, then the folder is created again; a
// folder removed between this open and its lock is noticed (the open
// descriptor no longer names the path) and taken again.
func HoldChatWorkDir(dbPath string, conv int64) (release func(), err error) {
	deadline := time.Now().Add(chatWorkDirHoldWait)
	for {
		dir, err := EnsureChatWorkDir(dbPath, conv)
		if err != nil {
			return nil, err
		}
		fd, err := openWorkDir(dir)
		if err != nil {
			return nil, err
		}
		if chatWorkDirOpenedHook != nil {
			chatWorkDirOpenedHook(dir)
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
// it, since the conversation is gone by then. A missing folder, or a
// database with no file, is no error; a chat-work level that is a link or
// another user's is (nothing is removed through it). Called after the
// conversation's delete committed.
func RemoveChatWorkDir(dbPath string, conv int64) error {
	if !filepath.IsAbs(dbPath) || conv <= 0 {
		return nil
	}
	deadline := chatWorkDirNow().Add(chatWorkDirWait)
	for {
		// Each try checks the chat-work levels again (removeIfFree): one
		// swapped for a link while it waited is refused, never followed.
		removed, err := removeIfFree(dbPath, conv)
		if removed || err != nil {
			return err
		}
		if !chatWorkDirNow().Before(deadline) {
			return nil
		}
		<-chatWorkDirAfter(chatWorkDirPoll)
	}
}

// orphanChatWorkDirs are the own folders under dbPath's chat-work whose
// conversation no longer exists (entries that are not a conversation's
// folder are left out).
func orphanChatWorkDirs(d *db.DB, dbPath string) ([]int64, error) {
	if !filepath.IsAbs(dbPath) {
		return nil, nil
	}
	if ok, err := rootChecked(dbPath); !ok {
		return nil, err
	}
	entries, err := os.ReadDir(chatWorkRoot(dbPath))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the chats' work folder: %w", err)
	}
	var out []int64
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
		if c == nil {
			out = append(out, conv)
		}
	}
	return out, errors.Join(errs...)
}

// SweepChatWorkDirs removes every own folder of dbPath's database whose
// conversation no longer exists and that no run holds, and reports how
// many it removed. The daemon runs it at start.
func SweepChatWorkDirs(d *db.DB, dbPath string) (int, error) {
	orphans, err := orphanChatWorkDirs(d, dbPath)
	removed := 0
	errs := []error{err}
	for _, conv := range orphans {
		ok, err := removeIfFree(dbPath, conv)
		if err != nil {
			errs = append(errs, err)
		}
		if ok {
			removed++
		}
	}
	return removed, errors.Join(errs...)
}

// RemoveFreeChatWorkDirs removes the own folders of convs, deleted by a
// CLI run (a workbench's delete), without waiting: a folder a run still
// holds is left to the next daemon start's sweep. Only the named chats:
// another chat's folder, even an orphan, is never touched here.
func RemoveFreeChatWorkDirs(d *db.DB, convs []int64) error {
	if len(convs) == 0 {
		return nil
	}
	dbPath, err := DatabaseFile(d)
	if err != nil || dbPath == "" {
		return err
	}
	var errs []error
	for _, conv := range convs {
		if conv <= 0 {
			continue
		}
		if _, err := removeIfFree(dbPath, conv); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// removeIfFree removes conv's own folder under dbPath's chat-work when no
// run holds it, under its exclusive lock (so no run can take it
// meanwhile). removed is true when the folder is gone — removed now or
// already missing; false while a run holds it. The chat-work levels are
// opened one by one, each relative to its parent's open folder and checked
// on the opened descriptor (openChatWorkRoot), and every later step works
// from that descriptor: a level swapped for a link at any moment cannot
// send the removal outside the tree. A conversation entry that changes
// between its look and its open is an error, never waited on.
func removeIfFree(dbPath string, conv int64) (removed bool, err error) {
	if ok, err := rootChecked(dbPath); !ok {
		return err == nil, err // missing: gone; a link: refused
	}
	chatWorkDirStep("open")
	root, err := openChatWorkRoot(dbPath)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	chatWorkDirStep("opened")
	name := strconv.FormatInt(conv, 10)
	dir := filepath.Join(chatWorkRoot(dbPath), name)
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the chat's work folder: %w", err)
	}
	if !info.IsDir() {
		// Not a folder (a link, a file, a FIFO): nothing can hold it, and it
		// is removed as an entry, never opened.
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("removing the chat's work folder: %w", err)
		}
		return true, nil
	}
	chatWorkDirStep("lstat")
	// A folder only, never through a link, never blocking (a FIFO swapped
	// in is refused at once).
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		now, lerr := root.Lstat(name)
		if lerr != nil {
			now = nil
		}
		if openSwapped(err, info, now) {
			return false, &WorkDirError{Dir: dir, Reason: "it changed while it was opened"}
		}
		return false, fmt.Errorf("opening the chat's work folder: %w", err)
	}
	defer func() { _ = f.Close() }()
	open, err := f.Stat()
	if err != nil {
		return false, fmt.Errorf("reading the chat's work folder: %w", err)
	}
	if !os.SameFile(open, info) {
		return false, &WorkDirError{Dir: dir, Reason: "it changed while it was opened"}
	}
	if chatWorkDirOpenedHook != nil {
		chatWorkDirOpenedHook(dir)
	}
	fd := int(f.Fd())
	ok, err := flockWorkDir(fd, syscall.LOCK_EX)
	if err != nil || !ok {
		return false, err
	}
	defer func() { _ = syscall.Flock(fd, syscall.LOCK_UN) }()
	if now, err := root.Lstat(name); err != nil || !os.SameFile(now, info) {
		// The folder locked is no longer the one at the path (another
		// clean-up removed it, a run made it again): not ours to remove.
		return false, nil
	}
	if err := root.RemoveAll(name); err != nil {
		return false, fmt.Errorf("removing the chat's work folder: %w", err)
	}
	return true, nil
}

// openSwapped reports whether the open of a folder looked at as looked
// failed because the entry was swapped: the open refused a non-folder or a
// link (ENOTDIR, ELOOP — the entry looked at was a folder), or the entry now
// at the name (now, nil when it could not be looked at) is not a folder or
// not that folder. The kind is checked as well as the inode: Linux can give
// a FIFO made right after the folder's removal the folder's inode number.
// Any other failure (a permission, an I/O error) is no swap and keeps its
// cause.
func openSwapped(openErr error, looked, now fs.FileInfo) bool {
	if errors.Is(openErr, syscall.ENOTDIR) || errors.Is(openErr, syscall.ELOOP) {
		return true
	}
	return now != nil && (!now.IsDir() || !os.SameFile(now, looked))
}

// openChatWorkRoot opens dbPath's chat-work/<db file> level by level: each
// level is looked at (never followed) and opened relative to its parent's
// open descriptor — a folder only, never through a link, never blocking
// (a FIFO swapped in is refused at once) — then checked on the opened
// descriptor: the folder looked at, this user's. The last level's
// descriptor becomes the returned root (rootOfDescriptor). The caller
// closes the root.
func openChatWorkRoot(dbPath string) (*os.Root, error) {
	path := filepath.Dir(dbPath)
	// The database's own folder, the user's: a link to it is followed, as
	// the database's open does.
	fd, err := openDescriptor(unix.AT_FDCWD, path, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	for _, name := range []string{ChatWorkDirName, filepath.Base(dbPath)} {
		path = filepath.Join(path, name)
		next, err := openLevel(fd, name, path)
		_ = unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
	}
	defer func() { _ = unix.Close(fd) }()
	return rootOfDescriptor(fd, path)
}

// openDescriptor opens name relative to parent as a folder, never
// blocking; flags adds unix.O_NOFOLLOW for a level that is never a link.
func openDescriptor(parent int, name string, flags int) (int, error) {
	for {
		fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK|unix.O_CLOEXEC|flags, 0)
		if !errors.Is(err, unix.EINTR) {
			return fd, err
		}
	}
}

// openLevel opens name under the open folder parent, refusing
// (*WorkDirError) a link, a non-folder, another user's folder, or a swap
// between the look and the open; any other failure keeps its cause.
func openLevel(parent int, name, path string) (int, error) {
	var looked unix.Stat_t
	if err := unix.Fstatat(parent, name, &looked, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return -1, &os.PathError{Op: "lstat", Path: path, Err: err}
	}
	if looked.Mode&unix.S_IFMT != unix.S_IFDIR {
		return -1, &WorkDirError{Dir: path, Reason: "it is not a folder"}
	}
	chatWorkDirStep("level " + name)
	fd, err := openDescriptor(parent, name, unix.O_NOFOLLOW)
	switch {
	case errors.Is(err, unix.ENOTDIR), errors.Is(err, unix.ELOOP):
		return -1, &WorkDirError{Dir: path, Reason: "it changed while it was opened"}
	case err != nil:
		return -1, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var open unix.Stat_t
	if err := unix.Fstat(fd, &open); err != nil {
		_ = unix.Close(fd)
		return -1, &os.PathError{Op: "fstat", Path: path, Err: err}
	}
	if open.Dev != looked.Dev || open.Ino != looked.Ino {
		_ = unix.Close(fd)
		return -1, &WorkDirError{Dir: path, Reason: "it changed while it was opened"}
	}
	if int(open.Uid) != os.Getuid() {
		_ = unix.Close(fd)
		return -1, &WorkDirError{Dir: path, Reason: "another user owns it"}
	}
	return fd, nil
}

// errDescriptorRoot is a failed handoff of an open folder to an os.Root
// (rootOfDescriptor): the folder is left in place.
var errDescriptorRoot = errors.New("opening the chats' work folder from its descriptor (/dev/fd)")

// rootOfDescriptor is an os.Root on the folder open as fd. os has no
// constructor from a descriptor, so the root is opened through /dev/fd/<fd>
// — the open descriptor itself (a dup on macOS, its own folder on Linux),
// never a path that could name another folder by now — and checked to be
// that folder.
func rootOfDescriptor(fd int, path string) (*os.Root, error) {
	root, err := os.OpenRoot(chatWorkDirFDDir + strconv.Itoa(fd))
	if err != nil {
		// Never the cause's ENOENT, which the removal reads as "already
		// gone": the folder is still there.
		return nil, fmt.Errorf("%w: %v", errDescriptorRoot, err)
	}
	var want unix.Stat_t
	got, err := root.Stat(".")
	if err == nil {
		err = unix.Fstat(fd, &want)
	}
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("reading the chats' work folder: %w", err)
	}
	if st, ok := got.Sys().(*syscall.Stat_t); !ok || st.Dev != want.Dev || st.Ino != want.Ino {
		_ = root.Close()
		return nil, &WorkDirError{Dir: path, Reason: "it changed while it was opened"}
	}
	return root, nil
}

// openWorkDir opens dir itself (never through a link) for its lock.
func openWorkDir(dir string) (int, error) {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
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
