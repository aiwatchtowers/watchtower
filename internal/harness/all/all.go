// Package all registers every harness module this build ships: the one
// file that imports the modules (spec 2026-12-13-harness-modules-design,
// "the registry line"). main, and a test main that needs the real set,
// import it for its side effect; every other package reaches a module
// through internal/harness only.
//
// Each module adds its blank import here when it moves in (plan
// 2026-12-13-harness-modules-phase0, Tasks 2–4). The order of these lines
// is not the registration order: Go runs the modules' init functions in
// dependency order, then by import path. A module whose path sorts before
// claude (or that the display order must place elsewhere) needs the order
// pinned by a test when it lands.
package all

import (
	_ "watchtower/internal/harness/codex"
	_ "watchtower/internal/harness/ollama"
)
