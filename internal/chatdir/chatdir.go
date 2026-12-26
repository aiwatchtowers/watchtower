// Package chatdir names the folder a chat works in and the database file it
// belongs to: the path rules only, nothing here creates or locks a folder
// (internal/chat does). It is a leaf package, so the agent browser's identity
// check (internal/agentbrowser) reads the same rule the chat runs by without
// importing the chat engine.
package chatdir

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"watchtower/internal/db"
)

// Name is the folder beside the database file that holds every chat's own
// work folder.
const Name = "chat-work"

// Root is the folder holding the own folders of the database at dbPath's
// conversations.
func Root(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), Name, filepath.Base(dbPath))
}

// Own is conversation conv's own folder for the database at dbPath.
func Own(dbPath string, conv int64) string {
	return filepath.Join(Root(dbPath), strconv.FormatInt(conv, 10))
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

// FolderError is a chat's workbench folder that is there but cannot be
// checked.
type FolderError struct {
	Dir string
	Err error
}

func (e *FolderError) Error() string {
	return fmt.Sprintf("The workbench folder %s is unavailable (%v): restore access to it, or reopen the chat.", e.Dir, e.Err)
}

func (e *FolderError) Unwrap() error { return e.Err }

// Place is where conv's agent runs: the home folder of workbench workbenchID
// when it is > 0 and the folder exists (own false), else the chat's own
// folder (own true), which may not exist yet. A workbench deleted, or a home
// folder gone from disk (or no longer a folder), falls back to the own
// folder. A home folder that is there but cannot be checked (no access, an
// I/O error) is a *FolderError.
func Place(ctx context.Context, d *db.DB, dbPath string, conv, workbenchID int64) (dir string, own bool, err error) {
	if workbenchID > 0 {
		f, err := d.HomeFolder(ctx, workbenchID)
		switch {
		case err == nil:
			info, serr := os.Stat(f.FolderPath)
			switch {
			case serr == nil && info.IsDir():
				return f.FolderPath, false, nil
			case serr != nil && !errors.Is(serr, fs.ErrNotExist) && !errors.Is(serr, syscall.ENOTDIR):
				return "", false, &FolderError{Dir: f.FolderPath, Err: serr}
			}
		case !errors.Is(err, db.ErrWorkbenchNotFound):
			return "", false, fmt.Errorf("reading the chat's workbench folder: %w", err)
		}
	}
	return Own(dbPath, conv), true, nil
}
