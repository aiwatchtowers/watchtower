package copilot

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"watchtower/internal/fsutil"
	"watchtower/internal/harness"
)

// Every call has a Copilot home of its own, a fresh 0700 folder
// <workspace>/harness/copilot-home/<random>, removed whole when the call
// ends. So none of the owner's settings, hooks, MCP servers or saved
// approvals reach a call, and the prompt and the answer, which Copilot
// writes there (session-state, session-store.db and its -wal, logs), do not
// outlive it. The sign-in is in the keychain and works from any home (C0
// capture 0.6).
//
// Writers of a home: the one Copilot started with it, and Watchtower, which
// only creates and removes it. The call holds a flock on the folder itself;
// the kernel drops it with the process, so a folder that can be locked is a
// dead call's and the next call removes it. A Copilot that outlives a killed
// Watchtower ends with its stdin; it loses its folder, which is meant.

// callHome is the home of a live call.
type callHome struct {
	path   string
	name   string
	parent *os.Root
	held   *os.File
}

// maxHomeTries bounds the names tried when another call's sweep takes a new
// folder before its lock is on.
const maxHomeTries = 10

// newCallHome sweeps the homes of dead calls and makes one. env is the
// environment the call starts from. A call without a home must not run.
func newCallHome(e harness.Env, env []string) (*callHome, error) {
	if e.Config == nil || e.Config.ActiveWorkspace == "" {
		return nil, errors.New("no active workspace")
	}
	base := filepath.Join(e.Config.WorkspaceDir(), "harness", "copilot-home")
	if !filepath.IsAbs(base) {
		return nil, errors.New("the workspace folder is not an absolute path")
	}
	// Before anything is created, chmod-ed or swept.
	if err := apartFromOwner(base, ownerHomes(e, env)); err != nil {
		return nil, err
	}
	if err := realDir(os.Lstat(base)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err := fsutil.MakePrivateDir(base); err != nil {
		return nil, err
	}
	parent, err := openRealDir(base)
	if err != nil {
		return nil, err
	}
	sweepHomes(parent)
	for range maxHomeTries {
		name := randomHex(8)
		if err := parent.Mkdir(name, 0o700); err != nil {
			_ = parent.Close()
			return nil, err
		}
		if held := holdHome(parent, name); held != nil {
			return &callHome{path: filepath.Join(base, name), name: name, parent: parent, held: held}, nil
		}
	}
	_ = parent.Close()
	return nil, errors.New("the call's folder could not be locked")
}

// remove removes the home. Call it once the call's process group is gone.
func (h *callHome) remove() {
	noteLeft(h.parent.RemoveAll(h.name))
	_ = h.held.Close() // drops the lock
	_ = h.parent.Close()
}

// holdHome locks the folder name of parent; nil when it is no folder, a live
// call holds it, or it is gone. The caller closes the result.
func holdHome(parent *os.Root, name string) *os.File {
	info, err := parent.Lstat(name)
	if realDir(info, err) != nil {
		return nil
	}
	f, err := parent.Open(name)
	if err != nil {
		return nil
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		// Still the folder at that name, not one a sweep has just removed.
		opened, err := f.Stat()
		if now, nowErr := parent.Lstat(name); err == nil && nowErr == nil && os.SameFile(opened, now) {
			return f
		}
	}
	_ = f.Close()
	return nil
}

// sweepHomes removes everything in parent but the homes of live calls. A
// link is removed itself, never followed.
func sweepHomes(parent *os.Root) {
	entries, err := fs.ReadDir(parent.FS(), ".")
	noteLeft(err)
	for _, e := range entries {
		if !e.IsDir() {
			noteLeft(parent.RemoveAll(e.Name()))
			continue
		}
		if held := holdHome(parent, e.Name()); held != nil {
			noteLeft(parent.RemoveAll(e.Name()))
			_ = held.Close()
		}
	}
}

// ownerHomes are the folders that may be the owner's own Copilot home.
func ownerHomes(e harness.Env, env []string) []string {
	homes := []string{homeDir(e), envValue(env, homeVar)}
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		homes = append(homes, filepath.Join(h, ".copilot"))
	}
	return homes
}

// apartFromOwner refuses a base that is, holds or lies in one of owners,
// links resolved: a sweep there would delete the owner's sessions.
func apartFromOwner(base string, owners []string) error {
	ours, err := resolved(base)
	if err != nil {
		return err
	}
	for _, owner := range owners {
		if !filepath.IsAbs(owner) {
			continue
		}
		theirs, err := resolved(owner)
		if err != nil {
			return err
		}
		if within(ours, theirs) || within(theirs, ours) {
			return errors.New("the private folder and the owner's own Copilot folder are not apart")
		}
	}
	return nil
}

// resolved is path without links; what does not exist yet stays as written.
func resolved(path string) (string, error) {
	rest := ""
	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		target, err := filepath.EvalSymlinks(p)
		if err == nil {
			return filepath.Join(target, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(p) == p {
			return "", fmt.Errorf("resolving a folder: %w", err)
		}
		rest = filepath.Join(filepath.Base(p), rest)
	}
}

// within tells whether child is parent or lies in it. Names that differ only
// in case count as one: most Macs' disks do not tell them apart.
func within(child, parent string) bool {
	info, err := os.Stat(parent)
	for p := child; ; p = filepath.Dir(p) {
		if strings.EqualFold(p, parent) {
			return true
		}
		if err == nil {
			if at, atErr := os.Stat(p); atErr == nil && os.SameFile(at, info) {
				return true
			}
		}
		if filepath.Dir(p) == p {
			return false
		}
	}
}

// openRealDir opens the folder at path. os.OpenRoot follows a link there, and
// the folder can be swapped after an earlier check, so what opened is checked.
func openRealDir(path string) (*os.Root, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	if err := sameDir(root, path); err != nil {
		_ = root.Close()
		return nil, err
	}
	return root, nil
}

// sameDir is why root is not the folder at path; nil when it is.
func sameDir(root *os.Root, path string) error {
	at, err := os.Lstat(path)
	if err := realDir(at, err); err != nil {
		return err
	}
	opened, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(at, opened) {
		return errors.New("the private folder was replaced")
	}
	return nil
}

// realDir is why info is no folder itself; nil when it is one.
func realDir(info fs.FileInfo, err error) error {
	if err == nil && !info.IsDir() {
		err = errors.New("a link or a file is in the folder's place")
	}
	return err
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

// noteLeft logs why a call's files stayed; the next call tries again.
func noteLeft(err error) {
	if err != nil {
		log.Printf("copilot: a call's private files were not removed, the next call tries again: %v", err)
	}
}
