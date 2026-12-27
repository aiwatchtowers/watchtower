package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// A tool change the database refused (a held write lock past the hook's
// budget) is kept as one small file in the session's folder, or a reader
// would take the call for closed and a Return of ours could answer its
// permission prompt. Its name alone, `<event's unix ms>-<random>.json`, tells
// a reader that the row's calls are not known since then.
//
// Written by the agent's hook only (KeepToolChange). Taken back by whoever
// next writes the row's calls (writeToolChanges): the next tool or turn hook,
// the session host's held Return and the process's exit. A new run does not
// see a file from before its start, and the folder goes with its row
// (sessionstart.SweepSessionDirs). A file its writer died in the middle of
// says the same by its name and stays until a close of all calls.

const keptToolSuffix = ".json"

// unknownSince is ToolsUnrecordedAt's answer when the folder cannot be read:
// later than every run's start.
const unknownSince = "9999-12-31T23:59:59.999Z"

// SessionDir is Watchtower's own folder of session row, beside the database
// at dbPath, "" for a database with no file or for no row.
func SessionDir(dbPath string, row int64) string {
	if dbPath == "" || row <= 0 {
		return ""
	}
	return filepath.Join(filepath.Dir(dbPath), "sessions", strconv.FormatInt(row, 10))
}

// keptToolsDir is beside the file dbPath leads to: a configured path may be a
// symlink, while SQLite names the file itself (sessionstate.Load). A symlinked
// database's folder is therefore not one the sweep of the workspace visits.
func keptToolsDir(dbPath string, id int64) string {
	if dbPath == "" || id <= 0 {
		return ""
	}
	if file, err := filepath.EvalSymlinks(dbPath); err == nil {
		dbPath = file
	}
	return filepath.Join(SessionDir(dbPath, id), "tools")
}

// path is the handle's database file, "" in memory.
func (db *DB) path() string {
	if db.connector == nil {
		return ""
	}
	return db.connector.path
}

// keptToolChange is one change with its event's stamp; a kept one also has
// its file, whose name gives At and whose content may not decode.
type keptToolChange struct {
	ToolChange
	At         string `json:"-"`
	file       string
	unreadable bool
}

// KeepToolChange keeps c, an event of time at of row id that could not be
// written to the database at dbPath. The file holds ids and a time, nothing
// of the call itself. An error names no path (FILES-01).
func KeepToolChange(dbPath string, id int64, c ToolChange, at time.Time) error {
	dir := keptToolsDir(dbPath, id)
	if dir == "" {
		return errors.New("keeping a tool change: the database has no file")
	}
	body, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("keeping a tool change: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("keeping a tool change: %w", pathless(err))
	}
	// CreateTemp gives 0600 and never follows or replaces what is there. No
	// rename: a half-written file already holds the Return.
	f, err := os.CreateTemp(dir, strconv.FormatInt(at.UnixMilli(), 10)+"-*"+keptToolSuffix)
	if err != nil {
		return fmt.Errorf("keeping a tool change: %w", pathless(err))
	}
	_, err = f.Write(body)
	if err = errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("keeping a tool change: %w", pathless(err))
	}
	return nil
}

// pathless is err without the file path an fs error carries.
func pathless(err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return pe.Err
	}
	return err
}

// keptToolFiles lists the row's kept changes by name: file -> event stamp.
func keptToolFiles(dbPath string, id int64) (map[string]string, error) {
	dir := keptToolsDir(dbPath, id)
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the kept tool changes: %w", pathless(err))
	}
	files := make(map[string]string, len(entries))
	for _, e := range entries {
		ms, _, dash := strings.Cut(e.Name(), "-")
		at, err := strconv.ParseInt(ms, 10, 64)
		if !dash || err != nil || !strings.HasSuffix(e.Name(), keptToolSuffix) {
			continue // not a file of KeepToolChange
		}
		files[filepath.Join(dir, e.Name())] = AgentStateStamp(time.UnixMilli(at))
	}
	return files, nil
}

// ToolsUnrecordedAt is the event stamp of the row's newest kept tool change,
// "" with none: from then on its open calls are not known, and a reader holds
// the Return. A folder that cannot be read counts as one. Read it before the
// row, as a writer commits first and then removes the file, and again after
// it, for a change kept meanwhile; the newer stamp counts. SessionAgentStatus'
// Swift twin is KeptToolChanges.unrecordedAt.
func ToolsUnrecordedAt(dbPath string, id int64) string {
	files, err := keptToolFiles(dbPath, id)
	if err != nil {
		return unknownSince
	}
	newest := ""
	for _, at := range files {
		newest = max(newest, at)
	}
	return newest
}

func readKeptToolChanges(dbPath string, id int64) ([]keptToolChange, error) {
	files, err := keptToolFiles(dbPath, id)
	if err != nil {
		return nil, err
	}
	changes := make([]keptToolChange, 0, len(files))
	for file, at := range files {
		c := keptToolChange{}
		body, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue // another writer applied it
		}
		if err != nil || json.Unmarshal(body, &c.ToolChange) != nil || (openTools{}).apply(c.ToolChange, at) != nil {
			c = keptToolChange{unreadable: true}
		}
		c.At, c.file = at, file // the name is what the readers go by
		changes = append(changes, c)
	}
	return changes, nil
}

func removeKeptToolChanges(files []string) error {
	var errs error
	for _, file := range files {
		if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = errors.Join(errs, fmt.Errorf("removing a kept tool change: %w", pathless(err)))
		}
	}
	return errs
}
