package harness

import "watchtower/internal/config"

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
}

// Override replaces a harness's binary lookup or home directory; a nil
// field keeps the module's own.
type Override struct {
	Binary func() (string, error)
	Home   func() string
}
