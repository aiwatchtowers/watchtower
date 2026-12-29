// Package all registers every harness module this build ships: the one
// file that imports the modules (spec 2026-12-13-harness-modules-design,
// "the registry line"). main, cmd, the client factory
// (internal/providers/transport, whose tables take the modules' own
// constructors) and test mains import it for its side effect: cmd because its
// --agent flag help lists the registered agents and is built in init, and
// main's own import gives no order between the modules' registration and
// cmd's initialisation; a test main when it needs the real set. Every other package reaches a module through internal/harness only.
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

	"watchtower/internal/coach"
	"watchtower/internal/db"
	"watchtower/internal/harness"

	_ "watchtower/internal/harness/agy"
	_ "watchtower/internal/harness/claude"
	_ "watchtower/internal/harness/codex"
	_ "watchtower/internal/harness/copilot"
	_ "watchtower/internal/harness/ollama"
	_ "watchtower/internal/harness/opencode"
)

// shownFirst is the display order (spec D7: today's order). A module not
// named here follows them in registration order.
var shownFirst = []harness.ID{"claude", "codex", "ollama", "opencode", "agy", "copilot"}

// shellKind is the terminal_sessions kind of a plain terminal: the one kind
// no module owns.
const shellKind = "shell"

// errNotSessionAgent refuses a kind whose module runs no session.
var errNotSessionAgent = errors.New("the harness runs no session")

// errAppSessionIDMissing refuses a row of an agent whose session id the app
// chooses (SessionCaps.AppSessionID) created without it.
var errAppSessionIDMissing = errors.New("the harness's session id is chosen by the app and is missing")

func init() {
	harness.Order(shownFirst...)
	db.RegisterKindValidator(validKind)
	// coach_proposals stores a destination as a neutral pair (00265); every
	// reader of the rows — the coach, the orchestrator feed, the hub — names
	// it through this codec.
	db.RegisterCoachDestinationCodec(coach.DestinationCodec())
	db.RegisterConnectorCallTools(connectorCallTools)
}

// connectorCallTools is every stored tool name the registered modules put
// in the connector_call class: db's "waits on the owner" SQL reads them.
func connectorCallTools() []string { return harness.ToolNames(harness.ToolClassConnectorCall) }

// validKind is the terminal_sessions kind check (spec
// 2026-12-13-harness-modules-design §5): "shell", or the id of a registered
// module with the SessionAgent facet; a module whose agent's session id the
// app chooses (Caps().Session.AppSessionID) also needs agentSessionID — the
// rule 00231's CHECK held for claude, now by capability. It reads the
// registry at call time, so a module a test registers for a while counts too.
func validKind(kind, agentSessionID string) error {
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
	if agentSessionID == "" && h.Caps().Session.AppSessionID {
		return errAppSessionIDMissing
	}
	return nil
}
