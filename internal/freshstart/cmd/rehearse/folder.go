package main

import (
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"

	"watchtower/internal/config"
)

const (
	databaseFile = "watchtower.db"
	// markerFile says that the database beside it is a copy to rehearse on. It
	// is made by hand, never by the tool.
	markerFile = "rehearsal.marker"
)

func databaseIn(folder string) string { return filepath.Join(folder, databaseFile) }

// liveRoot is the folder of the live data: the config package's name for it,
// under the account's home directory of the user database. $HOME says
// nothing here: a rehearsal points it into its own folder.
func liveRoot() (string, error) {
	accountHome, err := homeOfAccount()
	if err != nil {
		return "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", at("reading HOME", err)
	}
	root, err := config.DataRoot() // <$HOME>/<the name>
	if err != nil {
		return "", at("naming the live data folder", err)
	}
	name, err := filepath.Rel(home, root)
	if err != nil || !filepath.IsLocal(name) {
		return "", said("the live data folder has no name under the home directory")
	}
	return filepath.Join(accountHome, name), nil
}

func homeOfAccount() (string, error) {
	account, err := user.LookupId(strconv.Itoa(os.Getuid()))
	if err != nil {
		return "", at("looking up the account", err)
	}
	if !filepath.IsAbs(account.HomeDir) {
		return "", said("the account has no home directory")
	}
	return account.HomeDir, nil
}

// denied refuses unless the kernel denies operation on path to this process;
// without an operation, unless the process is sandboxed.
func denied(operation, path string) error {
	what := operation
	if operation == "" {
		what = "running outside a sandbox"
	}
	switch askSandbox(operation, path) {
	case 1:
		return nil
	case 0:
		return said("not denied to this process: " + what + "; start the tool with run.sh")
	}
	return said("the system does not say whether it denies " + what)
}

// rightSandbox refuses any sandbox but one as tight as rehearse.sb: another
// one may allow everything that matters. It only asks, and opens nothing.
func rightSandbox(folder, live string) error {
	home, err := homeOfAccount()
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(folder)
	if err != nil {
		return at("resolving the folder", err)
	}
	for _, ask := range [][2]string{
		{"file-read-data", live},
		{"file-read-data", filepath.Join(home, ".config", "watchtower")},
		{"file-write-create", filepath.Join(filepath.Dir(abs), "beside-the-copy")},
		{"network-outbound", ""},
	} {
		if err := denied(ask[0], ask[1]); err != nil {
			return err
		}
	}
	return nil
}

// checkFolder resolves arg and refuses it unless it is a folder apart from
// the live data at live, with a database of its own and the marker. It opens
// no database.
func checkFolder(arg, live string) (string, error) {
	abs, err := filepath.Abs(arg)
	if err != nil {
		return "", at("resolving the folder", err)
	}
	folder, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", at("resolving the folder", err)
	}
	info, err := os.Stat(folder)
	if err != nil {
		return "", at("reading the folder", err)
	}
	if !info.IsDir() {
		return "", said("the folder is not a folder")
	}
	if err := apart(live, folder); err != nil { // first: the live folder is not even listed
		return "", err
	}
	if err := ownFiles(folder); err != nil {
		return "", err
	}
	database, err := filepath.EvalSymlinks(databaseIn(folder))
	if err != nil {
		return "", at("resolving "+databaseFile, err)
	}
	if err := apart(live, database); err != nil {
		return "", err
	}
	for _, name := range []string{databaseFile, markerFile} {
		info, err := os.Lstat(filepath.Join(folder, name))
		if errors.Is(err, fs.ErrNotExist) {
			return "", said("there is no " + name + " in the folder")
		}
		if err != nil {
			return "", at("reading "+name, err)
		}
		if !info.Mode().IsRegular() {
			return "", said(name + " is not a regular file")
		}
	}
	return folder, nil
}

// ownFiles refuses a folder with a file that is, or can be, a file of another
// folder: a symlink or a second hard link. That is asked of every file, for
// SQLite opens -wal and -shm beside the database and the tool writes there.
func ownFiles(folder string) error {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return at("listing the folder", err)
	}
	for _, e := range entries {
		info, err := os.Lstat(filepath.Join(folder, e.Name()))
		if err != nil {
			return at("reading a file of the folder", err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return said("the folder has a symlink in it")
		}
		if !info.Mode().IsRegular() {
			continue
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return said("the links of a file cannot be counted here")
		}
		if stat.Nlink > 1 {
			return said("a file of the folder has more than one hard link")
		}
	}
	return nil
}

// apart refuses when path is the live data folder at live or lies inside it,
// and when the live data lies inside path. Folders are compared by identity,
// never by text: the volume ignores case and has two names for the same
// folder.
func apart(live, path string) error {
	liveInfo, err := os.Stat(live)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // no live data on this account
	}
	if err != nil {
		return at("looking at the live data folder", err)
	}
	liveResolved, err := filepath.EvalSymlinks(live)
	if err != nil {
		return at("resolving the live data folder", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return at("reading the folder", err)
	}
	inside, err := within(path, liveInfo)
	if err != nil {
		return err
	}
	around, err := within(liveResolved, info)
	if err != nil {
		return err
	}
	if inside || around {
		return said("this is the live data")
	}
	return nil
}

// within reports whether path is dir or lies inside it, up to the root.
func within(path string, dir fs.FileInfo) (bool, error) {
	for {
		info, err := os.Stat(path)
		if err != nil {
			return false, at("reading a parent folder", err)
		}
		if os.SameFile(info, dir) {
			return true, nil
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false, nil
		}
		path = parent
	}
}
