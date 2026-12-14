// Package all registers every harness module this build ships: the one
// file that imports the modules (spec 2026-12-13-harness-modules-design,
// "the registry line"). main, and a test main that needs the real set,
// import it for its side effect; every other package reaches a module
// through internal/harness only.
//
// Each module adds its blank import here when it moves in (plan
// 2026-12-13-harness-modules-phase0, Tasks 2–4). The order of these lines
// is not the registration order: Go runs the modules' init functions in
// dependency order, then by import path (codex, with more dependencies,
// registers after ollama). This package's init runs after every module it
// imports, so it fixes the display order with harness.Order; all_test.go
// pins the result.
package all

import (
	"errors"
	"fmt"

	"watchtower/internal/db"
	"watchtower/internal/harness"

	_ "watchtower/internal/harness/claude"
	_ "watchtower/internal/harness/codex"
	_ "watchtower/internal/harness/ollama"
)

// shownFirst is the display order (spec D7: today's order). A module not
// named here follows them in registration order.
var shownFirst = []harness.ID{"claude", "codex", "ollama"}

// shellKind is the terminal_sessions kind of a plain terminal: the one kind
// no module owns.
const shellKind = "shell"

// errNotSessionAgent refuses a kind whose module runs no session.
var errNotSessionAgent = errors.New("the harness runs no session")

func init() {
	harness.Order(shownFirst...)
	db.RegisterKindValidator(validKind)
}

// validKind is the terminal_sessions kind check (spec
// 2026-12-13-harness-modules-design §5): "shell", or the id of a registered
// module with the SessionAgent facet. It reads the registry at call time, so
// a module a test registers for a while counts too.
func validKind(kind string) error {
	if kind == shellKind {
		return nil
	}
	h, err := harness.Lookup(harness.ID(kind))
	if err != nil {
		return fmt.Errorf("unknown harness: %w", err)
	}
	if _, ok := harness.As[harness.SessionAgent](h); !ok {
		return errNotSessionAgent
	}
	return nil
}
