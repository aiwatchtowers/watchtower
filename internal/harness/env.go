package harness

import (
	"context"
	"path/filepath"
	"strconv"

	"watchtower/internal/config"
)

// Env is what every facet reads its harness's paths from: the config
// (agents.<id>.path, agents.<id>.home) and, for tests and the caller's
// seams, per-harness overrides. Each module reads only its own entry, so no
// harness reads another's home (it replaced sessionagent's Finders and
// Homes, which kept one field per agent).
type Env struct {
	Config    *config.Config
	Overrides map[ID]Override
	// LoginShell limits the login shells a binary lookup runs, for a caller
	// that must answer in time (`watchtower agents`). A limited lookup keeps
	// no answer: a timeout never becomes the process's. nil is the module's
	// own lookup, read once per process.
	LoginShell *LoginShellLimit
	// LaunchHome is the home one launch resolved (LaunchHomes), so every step
	// of it uses the same one; nil where no launch resolved it.
	LaunchHome *LaunchHome
	// Session is the agent session a home is asked for, and LaunchDir the
	// workspace's folder of launch files (LaunchFilesDir): a module that
	// records each session's home there answers that one. "" for none.
	Session, LaunchDir string
}

// LaunchHome is an agent's home as one launch found it.
type LaunchHome struct {
	// Dir is the home, "" when it is unknown.
	Dir string
	// Chosen: the owner named Dir; false for the agent's default.
	Chosen bool
	// Login is the home the owner's login shell sets, "" for none.
	// LoginKnown is false when the shell gave no answer.
	Login      string
	LoginKnown bool
}

// LaunchHomes is a module whose home can be set where only a login shell
// sees it. ResolveLaunchHome may start that shell: a launch calls it once,
// before it takes any lock, and hands the answer on (Env.LaunchHome). ctx
// ends the shell.
type LaunchHomes interface {
	ResolveLaunchHome(ctx context.Context, e Env) LaunchHome
}

// LaunchFilesDir is the folder of per-session launch files
// (SessionLaunch.RuntimeDir) of the workspace whose database is at dbPath,
// "" for a database with no file. It is beside the database so that cleanup
// compares the files with the rows that own them.
func LaunchFilesDir(dbPath string) string {
	if dbPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(dbPath), "harness", "launch")
}

// SessionDir is Watchtower's own folder of session row, beside the database
// at dbPath, "" for a database with no file or for no row.
func SessionDir(dbPath string, row int64) string {
	if dbPath == "" || row <= 0 {
		return ""
	}
	return filepath.Join(filepath.Dir(dbPath), "sessions", strconv.FormatInt(row, 10))
}

// Override replaces a harness's binary lookup or home directory; a nil
// field keeps the module's own.
type Override struct {
	Binary func() (string, error)
	Home   func() string
}
