package harness

import "watchtower/internal/config"

// Env is what every facet reads its harness's paths from: the config
// (agents.<id>.path, agents.<id>.home) and, for tests and the caller's
// seams, per-harness overrides. Each module reads only its own entry, so no
// harness reads another's home (today's Finders and Homes, one field per
// agent, become this map).
type Env struct {
	Config    *config.Config
	Overrides map[ID]Override
}

// Override replaces a harness's binary lookup or home directory; a nil
// field keeps the module's own.
type Override struct {
	Binary func() (string, error)
	Home   func() string
}
