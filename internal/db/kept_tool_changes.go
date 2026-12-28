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

	"watchtower/internal/agentkind"
)

// A tool change the database refused (a held write lock past the hook's
// budget) is kept as one small file in the session's folder, or a reader
// would take the call for closed and a Return of ours could answer its
// permission prompt. Its name alone, `tools-<agent>/<event's unix ms>-<random>.json`,
// tells a reader that the row's calls are not known since then.
//
// The folder names the agent whose hook wrote it. A hook that cannot read the
// database has the row id of its terminal only, and an agent started inside
// another's terminal inherits that one's: such a change is in a folder the
// row's own agent never has, so no reader counts it and nobody applies it.
//
// Written by the agent's hook only (KeepToolChange). Taken back by whoever
// next writes the row's calls (writeToolChanges): the next tool or turn hook,
// the session host's held Return and the process's exit. A new run does not
// see a file from before its start, and the folder goes with its row
// (sessionstart.SweepSessionDirs). A file its writer died in the middle of
// says the same by its name and stays until a close of all calls.

const (
	keptToolSuffix = ".json"
	// keptToolsPrefix starts the name of an agent's folder of kept changes.
	keptToolsPrefix = "tools-"
)

// unknownSince is ToolsUnrecorded's answer for a folder that cannot be read:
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

// keptToolsRoot holds the agents' folders of kept changes, beside the file
// dbPath leads to: a configured path may be a symlink, while SQLite names the
// file itself (sessionstate.Load). A symlinked database's folder is therefore
// not one the sweep of the workspace visits.
func keptToolsRoot(dbPath string, id int64) string {
	if dbPath == "" || id <= 0 {
		return ""
	}
	if file, err := filepath.EvalSymlinks(dbPath); err == nil {
		dbPath = file
	}
	return SessionDir(dbPath, id)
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

// KeepToolChange keeps c, an event of time at that the hook of agent kind had
// for row id and could not write to the database at dbPath. The file holds ids
// and a time, nothing of the call itself. An error names no path (FILES-01).
func KeepToolChange(dbPath string, id int64, kind string, c ToolChange, at time.Time) error {
	root := keptToolsRoot(dbPath, id)
	if root == "" {
		return errors.New("keeping a tool change: the database has no file")
	}
	if kind == "" || filepath.Base(kind) != kind {
		return errors.New("keeping a tool change: no agent to keep it for")
	}
	dir := filepath.Join(root, keptToolsPrefix+kind)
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

// keptToolFiles lists one agent's kept changes by name: file -> event stamp.
func keptToolFiles(dir string) (map[string]string, error) {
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

// ToolsUnrecorded is, by agent kind, the event stamp of the newest tool change
// kept under row id: from then on the open calls of a row of that kind are not
// known, and a reader holds the Return. The kinds of other agents say nothing
// of the row. A folder of changes that cannot be read counts as one, and a
// session's folder that cannot be listed as one of every agent that reports its
// calls (agentkind.ToolCallReporters): it may hide a change of any. Read it
// before the row, as a writer commits first and then removes the file, and
// again after it, for a change kept meanwhile; the newer stamp counts.
// SessionAgentStatus' Swift twin is KeptToolChanges.unrecorded.
func ToolsUnrecorded(dbPath string, id int64) map[string]string {
	root := keptToolsRoot(dbPath, id)
	if root == "" {
		return nil
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	newest := map[string]string{}
	if err != nil {
		for _, kind := range agentkind.ToolCallReporters() {
			newest[string(kind)] = unknownSince
		}
		return newest
	}
	for _, e := range entries {
		kind, ok := strings.CutPrefix(e.Name(), keptToolsPrefix)
		if !ok {
			continue
		}
		files, err := keptToolFiles(filepath.Join(root, e.Name()))
		if err != nil {
			newest[kind] = unknownSince
			continue
		}
		for _, at := range files {
			newest[kind] = max(newest[kind], at)
		}
	}
	return newest
}

func readKeptToolChanges(dbPath string, id int64, kind string) ([]keptToolChange, error) {
	root := keptToolsRoot(dbPath, id)
	if root == "" {
		return nil, nil
	}
	files, err := keptToolFiles(filepath.Join(root, keptToolsPrefix+kind))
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
