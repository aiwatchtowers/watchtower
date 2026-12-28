// Package agentkind names the coding agents a Workbench terminal session can
// run (terminal_sessions.kind): Claude Code and Codex CLI. Every place that
// means "an agent session" asks this package instead of spelling a kind.
//
// registry is the one list of agent kinds: Parse, IsAgent, Label,
// DisplayName, SQLKinds, All, Names, Choices and every "must be X or Y"
// message derive from it. Adding a session agent starts here and continues
// down docs/features/adding-a-harness.md, whose executable form is the
// TestLLMTRANSPORT01_* completeness tests.
package agentkind

import (
	"fmt"
	"strings"
	"sync/atomic"
)

// Kind is an agent kind as terminal_sessions.kind stores it.
type Kind string

const (
	Claude Kind = "claude"
	Codex  Kind = "codex"
)

// Descriptor is one registered agent kind.
type Descriptor struct {
	Kind Kind
	// Label is the kind's agent_label value (workbench comments).
	Label string
	// DisplayName is the kind's product name for UI and brief text.
	DisplayName string
	// Unguarded: nothing checks the kind's tool calls against Watchman's
	// hard limits yet, so none of its sessions is ever armed.
	Unguarded bool
	// HookPlugin: a plugin of ours, loaded into each session, runs the kind's
	// hooks (harness.Caps.HookPlugin).
	HookPlugin bool
	// ReportsToolCalls: the kind's hooks report the start and end of each
	// tool call (harness.ToolCallReporter), so a Return waits while one is open.
	ReportsToolCalls bool
	// NotLaunchable is, while the kind's session launch is not built yet,
	// why: the kind is known (rows, hooks, feeds) but no start, default
	// agent or agent flag may pick it (LaunchError). "" = launchable.
	NotLaunchable string
}

// registry is every agent kind, in display order. The session adapter of
// each lives in internal/sessionagent, which checks at start that its
// adapters are exactly these kinds.
var registry = []Descriptor{
	{Kind: Claude, Label: "claude-code", DisplayName: "Claude Code"},
	{Kind: Codex, Label: "codex-cli", DisplayName: "Codex"},
}

// view is the harness registry's session agents, installed by
// internal/harness at init (this package sits below harness, so the
// registry hands its view down instead of being imported). Nil, or an empty
// answer, leaves the table above.
var view atomic.Pointer[func() []Descriptor]

// SetView installs the harness registry's view of the session agents. A
// descriptor of a kind in the table replaces that row; a new kind is added
// after the table's rows, in the view's order. internal/harness calls it
// once, from its init.
func SetView(f func() []Descriptor) { view.Store(&f) }

// KeepView returns the call that puts the present view back, for a test that
// sets its own. The view itself is kept, not the rows it answers now: a
// module registered later in the same test binary must still be seen.
func KeepView() (restore func()) {
	kept := view.Load()
	return func() { view.Store(kept) }
}

// descriptors is every agent kind's descriptor: the table, with the
// registered modules' rows over it.
func descriptors() []Descriptor {
	out := append([]Descriptor(nil), registry...)
	f := view.Load()
	if f == nil || *f == nil {
		return out
	}
	for _, d := range (*f)() {
		i := 0
		for i < len(out) && out[i].Kind != d.Kind {
			i++
		}
		if i < len(out) {
			out[i] = d
		} else {
			out = append(out, d)
		}
	}
	return out
}

// Registry is every registered agent kind's descriptor, in display order.
func Registry() []Descriptor { return descriptors() }

// All is every agent kind, in display order.
func All() []Kind {
	reg := descriptors()
	out := make([]Kind, len(reg))
	for i, d := range reg {
		out[i] = d.Kind
	}
	return out
}

// Names is every agent kind as stored, in display order.
func Names() []string {
	reg := descriptors()
	out := make([]string, len(reg))
	for i, d := range reg {
		out[i] = string(d.Kind)
	}
	return out
}

// Choices is the kinds as one human-readable list joined by conj ("claude
// or codex"), for usage text and refusals.
func Choices(conj string) string { return choices(Names(), conj) }

func choices(names []string, conj string) string {
	if len(names) <= 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " " + conj + " " + names[len(names)-1]
}

func lookup(s string) (Descriptor, bool) {
	for _, d := range descriptors() {
		if string(d.Kind) == s {
			return d, true
		}
	}
	return Descriptor{}, false
}

// NotLaunchableError is LaunchError's answer for a kind whose launch is not
// built yet: Reason is its Descriptor.NotLaunchable.
type NotLaunchableError struct{ DisplayName, Reason string }

func (e *NotLaunchableError) Error() string {
	return e.DisplayName + " sessions are not available yet in this version: " + e.Reason
}

// LaunchError is nil when a session of k can be started, else why not:
// Unsupported for no agent kind, *NotLaunchableError for a kind whose
// launch is not built (Descriptor.NotLaunchable).
func (k Kind) LaunchError() error {
	d, ok := lookup(string(k))
	if !ok {
		return Unsupported(string(k))
	}
	if d.NotLaunchable != "" {
		return &NotLaunchableError{DisplayName: d.DisplayName, Reason: d.NotLaunchable}
	}
	return nil
}

// LaunchableNames is every agent kind a start may pick, in display order.
func LaunchableNames() []string {
	var out []string
	for _, d := range descriptors() {
		if d.NotLaunchable == "" {
			out = append(out, string(d.Kind))
		}
	}
	return out
}

// LaunchChoices is LaunchableNames as one list joined by conj, for the
// refusals of a value a start would run.
func LaunchChoices(conj string) string { return choices(LaunchableNames(), conj) }

// ParseLaunchable reads s as an agent kind a start may run: for no agent
// kind the Unsupported refusal listing only the launchable kinds (the
// choices a start offers), LaunchError for one not launchable yet.
func ParseLaunchable(s string) (Kind, error) {
	k, ok := Parse(s)
	if !ok {
		return "", fmt.Errorf("agent kind %q is not supported by this version (%s)", s, LaunchChoices("or"))
	}
	if err := k.LaunchError(); err != nil {
		return "", err
	}
	return k, nil
}

// LaunchRefusal is the refusal of input s for the field what, after
// ParseLaunchable refused it with err: "<what> must be <launchable kinds>, got <s>", the list said
// once — err, which repeats it for an unknown value, rides along only for
// a known kind not launchable yet (its LaunchError says why).
func LaunchRefusal(what, s string, err error) error {
	if _, known := Parse(s); known {
		return fmt.Errorf("%s must be %s, got %q (%w)", what, LaunchChoices("or"), s, err)
	}
	return fmt.Errorf("%s must be %s, got %q", what, LaunchChoices("or"), s)
}

// Parse reads s as an agent kind; false for any other value, `shell`
// included. The match is exact: the column stores lowercase.
func Parse(s string) (Kind, bool) {
	d, ok := lookup(s)
	return d.Kind, ok
}

// Unsupported is the refusal of a value that is no agent kind of this
// version: an honest answer instead of an empty name, a panic or a silent
// fallback to another agent.
func Unsupported(s string) error {
	return fmt.Errorf("agent kind %q is not supported by this version (%s)", s, Choices("or"))
}

// ParseOrRefuse is Parse with Unsupported as the error.
func ParseOrRefuse(s string) (Kind, error) {
	if k, ok := Parse(s); ok {
		return k, nil
	}
	return "", Unsupported(s)
}

// IsAgent reports whether a terminal_sessions.kind value is an agent kind.
func IsAgent(s string) bool {
	_, ok := Parse(s)
	return ok
}

// Label is the kind's agent_label value (workbench comments); "" for a value
// that is no agent kind.
func (k Kind) Label() string {
	d, _ := lookup(string(k))
	return d.Label
}

// DisplayName is the kind's product name for UI and brief text; "" for a
// value that is no agent kind.
func (k Kind) DisplayName() string {
	d, _ := lookup(string(k))
	return d.DisplayName
}

// SQLKinds is the agent kinds as an SQL list literal, for
// `kind IN `+SQLKinds(), so no query spells the list by hand.
func SQLKinds() string {
	reg := descriptors()
	quoted := make([]string, len(reg))
	for i, d := range reg {
		quoted[i] = "'" + string(d.Kind) + "'"
	}
	return "(" + strings.Join(quoted, ",") + ")"
}

// Unguarded reports whether the kind's sessions can never be armed
// (Descriptor.Unguarded).
func (k Kind) Unguarded() bool {
	d, _ := lookup(string(k))
	return d.Unguarded
}

// HookPlugin reports whether a plugin of ours runs the kind's hooks
// (Descriptor.HookPlugin).
func (k Kind) HookPlugin() bool {
	d, _ := lookup(string(k))
	return d.HookPlugin
}

// ToolCallReporters is the kinds whose hooks report their tool calls
// (Descriptor.ReportsToolCalls).
func ToolCallReporters() []Kind {
	var out []Kind
	for _, d := range descriptors() {
		if d.ReportsToolCalls {
			out = append(out, d.Kind)
		}
	}
	return out
}

// SQLHookPlugins is the kinds whose hooks a plugin of ours runs, as an SQL
// list literal; an empty list, which no kind is in, when there is none.
func SQLHookPlugins() string {
	var quoted []string
	for _, d := range descriptors() {
		if d.HookPlugin {
			quoted = append(quoted, "'"+string(d.Kind)+"'")
		}
	}
	return "(" + strings.Join(quoted, ",") + ")"
}

// SQLGuarded is the condition " AND <column> NOT IN (…)" that leaves out the
// kinds Watchman cannot take (Descriptor.Unguarded); "" when there is none.
func SQLGuarded(column string) string {
	var quoted []string
	for _, d := range descriptors() {
		if d.Unguarded {
			quoted = append(quoted, "'"+string(d.Kind)+"'")
		}
	}
	if len(quoted) == 0 {
		return ""
	}
	return " AND " + column + " NOT IN (" + strings.Join(quoted, ",") + ")"
}
