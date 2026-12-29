package harness

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// The data a module hands the Swift side (spec 2026-12-13 "Data to Swift"):
// `watchtower agents --json` and the bundled agent_capabilities.json carry
// it, so Swift reads a row instead of spelling a harness. Plan
// 2026-12-13-harness-modules-phase0, Task 9.

// Presenter is a module's Swift-side data. Every registered module
// implements it; a module without a session leaves Session nil.
type Presenter interface {
	Presentation() Presentation
}

// Presentation is one module's row beyond Info and Caps.
type Presentation struct {
	// Session is the terminal-session profile; nil for a module without
	// the SessionAgent facet.
	Session *SessionProfile `json:"session,omitempty"`
	// PlanUsage is how the Desktop shows the module's subscription usage.
	PlanUsage PlanUsageCopy `json:"plan_usage"`
	// Copy is the module's own UI text.
	Copy Copy `json:"copy"`
	// ToolClasses maps an agent_actions tool name the module records to
	// its neutral class (ToolClassConnectorCall, …). The stored name is
	// data and never changes; readers key on the class.
	ToolClasses map[string]string `json:"tool_classes,omitempty"`
	// Connectors is the Desktop's assistant-connectors section: set exactly
	// when Caps declare AssistantConnectors.
	Connectors *ConnectorsCopy `json:"connectors,omitempty"`
	// Setup is the Desktop's onboarding data beyond Setup's install and
	// sign-in: the zero value for a module without a session.
	Setup SetupCopy `json:"-"`
}

// ConnectorsCopy is the Desktop's Settings section for the owner's
// assistant connectors: its text, and where the owner's switches live.
type ConnectorsCopy struct {
	// Title heads the section; Footer explains it.
	Title  string `json:"title"`
	Footer string `json:"footer"`
	// Empty: no connector listed yet. Off: the list says the tools are off
	// and gives no reason.
	Empty string `json:"empty"`
	Off   string `json:"off"`
	// ConnectLabel and ConnectURL: the link beside a connector that is not
	// connected.
	ConnectLabel string `json:"connect_label"`
	ConnectURL   string `json:"connect_url"`
	// ListError and SwitchesError lead the line when the list or the
	// switches cannot be read.
	ListError     string `json:"list_error"`
	SwitchesError string `json:"switches_error"`
	// ConfigKey is the config section of the switches (its "connectors"
	// and "disabled_connectors" keys); ServerPrefix is the prefix a
	// connector's server name carries before its display name.
	ConfigKey    string `json:"config_key"`
	ServerPrefix string `json:"server_prefix"`
}

// SetupCopy is how the Desktop's onboarding checks and updates the CLI.
type SetupCopy struct {
	// PathKey is the config key the Desktop writes a binary picked by
	// hand to: agents.<id>.path.
	PathKey string
	// LegacyPathKey is the top-level key that held the path before
	// agents.<id>.path ("" for a module that never had one). It is read
	// only when PathKey is absent and never written or removed (P3).
	LegacyPathKey string
	// LoginHelp tells whether the installed CLI has the sign-in command.
	LoginHelp *LoginHelp
	// LoginNote is the line above the sign-in terminal while the sign-in
	// runs; empty is the Desktop's browser line.
	LoginNote string
	// Updates is the update command per install way (the Install keys:
	// "native", "brew_cask", "npm"); a way without one gets no update.
	Updates map[string]Update
}

// SignInCommand is the command the chat tells the owner to run when h is not
// signed in, its LoginArgv; "" for a module with no sign-in.
func SignInCommand(h Harness) string {
	if s := h.Setup(); s != nil {
		return strings.Join(s.LoginArgv(), " ")
	}
	return ""
}

// LoginHelp is the help argv (binary first) whose output names the sign-in
// command: as an indented row starting with IndentedRow, or containing
// Text. Exactly one of the two is set.
type LoginHelp struct {
	Argv        []string `json:"argv"`
	IndentedRow string   `json:"indented_row,omitempty"`
	Text        string   `json:"text,omitempty"`
}

// Update is one way to update the CLI: Args run the agent's own resolved
// binary with them, or Command is a login-shell line.
type Update struct {
	Args    []string `json:"args,omitempty"`
	Command string   `json:"command,omitempty"`
}

// ToolClassConnectorCall is the class of a tool row that records one write
// through the owner's assistant connectors, held until the owner approves
// it and applied by the session that asked.
const ToolClassConnectorCall = "connector_call"

// LookupStoredPath is the SessionProfile.TranscriptLookup of an agent whose
// conversation is known only by the transcript path its hooks stored on the
// row: no path, or no file there, is no conversation. A relaunch looks first
// (Go sessionstart.reopen, the Desktop's rowToLaunch) and starts such a row
// fresh, because the agent opens an unknown id as an empty conversation
// without an error.
const LookupStoredPath = "stored_path"

// SessionProfile is how the Desktop drives the agent's terminal.
type SessionProfile struct {
	Input InputProfile `json:"input"`
	// TranscriptLookup names the transcript reader the Desktop uses
	// (a neutral value, never an id). "none": it has no reader, so it does
	// not know whether a conversation exists and never says there is none.
	// LookupStoredPath: by the row's stored transcript path alone.
	TranscriptLookup string `json:"transcript_lookup"`
	// WorktreeDir is where the agent keeps its worktrees, relative to the
	// folder; "" when it keeps none there.
	WorktreeDir string `json:"worktree_dir"`
	// SettingsDirs are the agent's per-folder settings directories.
	SettingsDirs []string `json:"settings_dirs"`
	// EnvScrub is the variables the agent's shell carries, which the app
	// drops before it runs watchtower for the owner.
	EnvScrub []string `json:"env_scrub"`
	// PathProbeDirs are the install roots, relative to the home folder,
	// the Desktop's binary lookup probes.
	PathProbeDirs []string `json:"path_probe_dirs"`
	// SessionID is the agent's session id format; nil is a lowercase
	// canonical UUID.
	SessionID *SessionIDFormat `json:"session_id,omitempty"`
}

// SessionIDFormat is a session id of Prefix and exactly Random characters of
// 0-9A-Za-z.
type SessionIDFormat struct {
	Prefix string `json:"prefix"`
	Random int    `json:"random"`
}

// InputProfile is the agent's composer keys: Submit sends the prompt,
// Newline (empty when the agent has none of its own) inserts a line break,
// SettleMS is the wait before Submit (the answer pause), ExactDraft says a typed draft can be
// erased rune by rune.
type InputProfile struct {
	Submit     string `json:"submit"`
	Newline    string `json:"newline,omitempty"`
	SettleMS   int    `json:"settle_ms"`
	ExactDraft bool   `json:"exact_draft"`
	// PasteSettleMS is the wait after a bracketed paste before the next
	// keys (the hand-off pause); SettleMS is never shorter.
	PasteSettleMS int `json:"paste_settle_ms"`
}

// PlanUsageCopy is the plan-usage panel's row: whether the module reports
// usage, its title, its layout (compact | grouped), whether a limit
// crossing notifies the owner, and how its snapshots are kept and worded.
type PlanUsageCopy struct {
	HasUsage bool   `json:"has_usage"`
	Title    string `json:"title,omitempty"`
	Layout   string `json:"layout,omitempty"`
	Notify   bool   `json:"notify"`
	// Storage is how the Desktop keeps the snapshots: "legacy" (one
	// account, saved limits and durations kept) or "identity_scoped" (per
	// signed-in identity).
	Storage string `json:"storage,omitempty"`
	// DefaultBucket is the quota bucket a snapshot without one reads as.
	DefaultBucket string `json:"default_bucket,omitempty"`
	// SurfaceBreakdown: the usage splits by surface (CLI, web, …).
	SurfaceBreakdown bool `json:"surface_breakdown"`
	// Optional: the owner may well not have this agent. Until its first
	// reading its card says what is wrong and nothing else warns.
	Optional bool `json:"optional,omitempty"`
	// Messages is the panel's wording of the plan-limit failure codes.
	Messages *PlanUsageMessages `json:"messages,omitempty"`
}

// PlanUsageMessages is how a module words its plan-limit failure codes;
// CloudProviders maps a `cloud_*` code to its sentence.
type PlanUsageMessages struct {
	CLIMissing      string            `json:"cli_missing"`
	UnsupportedCLI  string            `json:"unsupported_cli"`
	NoCredentials   string            `json:"no_credentials"`
	UnsupportedAuth string            `json:"unsupported_auth"`
	CloudProviders  map[string]string `json:"cloud_providers"`
}

// Copy is the module's UI text: the not-installed line, the delete
// confirmation, the terminal permission-prompt hint (empty when the agent
// shows none) and the phone's not-found reason.
type Copy struct {
	NotInstalled     string `json:"not_installed"`
	Delete           string `json:"delete"`
	PermissionPrompt string `json:"permission_prompt"`
	NotFoundReason   string `json:"not_found_reason"`
}

// Launcher is a module whose session argv is a fixed recipe the Desktop
// fills itself (no CLI call per start).
type Launcher interface {
	LaunchRecipe() LaunchRecipe
}

// CLILauncher is a module with Caps.LaunchViaCLI: `workbench launch-args
// --agent <id>` prints its per-start argv.
type CLILauncher interface {
	// CLILaunchArgs resolves the agent's binary and launch flags for one
	// start of a session. No agent binary is ErrBinaryNotFound. A module
	// whose session id the app chooses (Caps.Session.AppSessionID) answers
	// per session: it needs s.SessionID, may write that session's files
	// into s.RuntimeDir, and refuses the start when it cannot.
	CLILaunchArgs(e Env, s SessionLaunch) (LaunchArgs, error)
}

// SessionLaunch is the start a CLILauncher answers for.
type SessionLaunch struct {
	// CLI is the watchtower binary the agent's hooks and MCP server run.
	CLI string
	// MCPCLI and MCPArgs, when set, are the binary the session's own MCP
	// entry runs instead of CLI (the launching one, where CLI is the stable
	// copy a persistent hook file names) and the global flags that keep its
	// server on the launching config and workspace.
	MCPCLI      string
	MCPArgs     []string
	WorkbenchID int64
	// SessionID is the id the app chose, "" for an agent that mints its own.
	SessionID string
	// RuntimeDir holds per-session launch files (WorkbenchSetup.CleanupFiles
	// removes the ended sessions'); it may not exist yet.
	RuntimeDir string
	// Env are the NAME=value entries the session's watchtower MCP server
	// must see (the row id, the run, the background AI origin), for an
	// agent not known to pass its own environment on.
	Env []string
	// Ran: the row that starts SessionID knows a run of it, or could not be
	// asked (sessionstart.ConversationRan). The launch then never answers
	// NeverRan.
	Ran bool
}

// PerSessionLaunch reports a module whose launch flags are made for one
// session: `workbench launch-args` answers them and the app chooses the
// session id, so they can be asked for only once the row has its id. Not a
// SessionPreparer: its flags are the same for every session, and what is
// per session goes into the files its PrepareSession writes.
func PerSessionLaunch(h Harness) bool {
	c := h.Caps()
	_, prepares := As[SessionPreparer](h)
	return c.LaunchViaCLI && c.Session.AppSessionID && !prepares
}

// LaunchArgs is a CLILauncher's answer: the binary, its directory to put
// in front of PATH, the flags, and how the caller appends the session id
// and the prompt to them.
type LaunchArgs struct {
	Binary      string   `json:"binary"`
	PathPrepend string   `json:"path_prepend"`
	Args        []string `json:"args"`
	// SessionFlag and PromptFlag say how the caller appends the session id
	// (on a start and on a resume alike) and the first prompt: each behind
	// its flag. Empty: `resume <id>` on a resume only, the prompt after `--`.
	SessionFlag string `json:"session_flag,omitempty"`
	PromptFlag  string `json:"prompt_flag,omitempty"`
	// Env are NAME=value entries the agent must start with, over whatever
	// the login shell's profile sets (a home folder; never a secret): the
	// module's own, then what a SessionPreparer's PrepareSession returned for
	// the row the caller named.
	Env []string `json:"env,omitempty"`
	// NeverRan: the row knows no run of the session (SessionLaunch.Ran) and
	// the agent's homes hold no trace of it, so there is nothing to resume and
	// a reopen starts it with its id instead. False when a home could not be
	// read: the agent then says itself that the session is lost.
	NeverRan bool `json:"never_ran,omitempty"`
	// Unchecked, with NeverRan, is why an earlier conversation could still
	// exist where the lookup could not see it, in words for the owner; "" when
	// there is no such doubt, a session's first launch included.
	Unchecked string `json:"-"`
	// Home is the agent's home this session's launch uses, nil when it names
	// none: the caller installs the user-level setup there (Env.LaunchHome).
	// It differs from the Env.LaunchHome the launch got when the session's
	// conversation is in the home of an earlier launch.
	Home *LaunchHome `json:"-"`
}

// ErrBinaryNotFound means no binary of the agent could be resolved.
var ErrBinaryNotFound = errors.New("harness: agent binary not found")

// ClassOf is the class a registered module gives the stored tool name, ""
// for an ordinary tool.
func ClassOf(tool string) string { return classOf(global, tool) }

// ToolNames is every stored tool name of class, sorted.
func ToolNames(class string) []string { return toolNames(global, class) }

// ToolClasses is every registered tool name with its class.
func ToolClasses() map[string]string { return maps.Clone(toolClasses(global)) }

// toolClasses is the registry's tool-class map, built once per registry
// state (a later module's name wins). The caller must not change it.
func toolClasses(r *registry) map[string]string {
	r.mu.RLock()
	have, gen := r.classes, r.gen
	r.mu.RUnlock()
	if have != nil {
		return have
	}
	// Built outside the lock: Presentation is the module's own code.
	out := map[string]string{}
	for _, h := range with[Presenter](r) {
		p, _ := As[Presenter](h)
		for name, class := range p.Presentation().ToolClasses {
			out[name] = class
		}
	}
	r.mu.Lock()
	if r.gen == gen {
		r.classes = out
	}
	r.mu.Unlock()
	return out
}

// IsSettingsDir reports whether name is a per-folder settings directory of a
// registered session agent (SessionProfile.SettingsDirs), whatever its case.
func IsSettingsDir(name string) bool { return isSettingsDir(global, name) }

func isSettingsDir(r *registry, name string) bool { return settingsDirs(r)[strings.ToLower(name)] }

// settingsDirs is every registered session agent's settings directories,
// lower case, built once per registry state (toolClasses). The caller must
// not change it.
func settingsDirs(r *registry) map[string]bool {
	r.mu.RLock()
	have, gen := r.settings, r.gen
	r.mu.RUnlock()
	if have != nil {
		return have
	}
	// Built outside the lock: Presentation is the module's own code.
	out := map[string]bool{}
	for _, h := range with[Presenter](r) {
		p, _ := As[Presenter](h)
		if s := p.Presentation().Session; s != nil {
			for _, dir := range s.SettingsDirs {
				out[strings.ToLower(dir)] = true
			}
		}
	}
	r.mu.Lock()
	if r.gen == gen {
		r.settings = out
	}
	r.mu.Unlock()
	return out
}

// AssistantConnectorCallTool is the stored tool name a chat's assistant
// connector gate records a held call under: the connector_call tool of the
// one module whose Caps declare AssistantConnectors. No such module, two of
// them, or a module declaring other than one such tool is an error (two
// modules would need the chat's own harness to choose).
func AssistantConnectorCallTool() (string, error) { return assistantConnectorCallTool(global) }

func assistantConnectorCallTool(r *registry) (string, error) {
	var owner *entry
	for _, e := range r.entries() {
		if !e.caps.AssistantConnectors {
			continue
		}
		if owner != nil {
			return "", fmt.Errorf("harness: %q and %q both reach assistant connectors", owner.h.ID(), e.h.ID())
		}
		owner = &e
	}
	if owner == nil {
		return "", errors.New("harness: no module reaches assistant connectors")
	}
	p, ok := As[Presenter](owner.h)
	if !ok {
		return "", fmt.Errorf("harness: %q declares no connector call tool", owner.h.ID())
	}
	var names []string
	for name, class := range p.Presentation().ToolClasses {
		if class == ToolClassConnectorCall {
			names = append(names, name)
		}
	}
	if len(names) != 1 {
		return "", fmt.Errorf("harness: %q declares %d connector call tools, want 1", owner.h.ID(), len(names))
	}
	return names[0], nil
}

func classOf(r *registry, tool string) string { return toolClasses(r)[tool] }

func toolNames(r *registry, class string) []string {
	var out []string
	for name, c := range toolClasses(r) {
		if c == class {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Workbench part states (WorkbenchPart.State).
const (
	PartAbsent   = "absent"     // the agent's CLI is not there
	PartNotSetUp = "not_set_up" // the CLI is there, the folder was never set up for it
	PartReady    = "ready"
	PartBroken   = "broken" // set up, and something broke since: Repair
)

// WorkbenchPart is one agent's part of a workbench folder's install, the
// uniform row of `integrate status --json`'s agents[] (spec "Data to
// Swift"). Each module's workbench setup builds its own.
type WorkbenchPart struct {
	ID          string `json:"id"`
	Found       bool   `json:"found"`
	Skill       bool   `json:"skill"`
	MCP         *bool  `json:"mcp"` // nil: the agent has no MCP check, or it could not run
	GroupPrompt bool   `json:"group_prompt"`
	State       string `json:"state"`
	TrustError  string `json:"trust_error,omitempty"`
	// Summary is the install tooltip's line; Notice a longer warning ("" for
	// none).
	Summary string `json:"summary"`
	Notice  string `json:"notice,omitempty"`
	// RepairArgv is the watchtower argv (no binary) that repairs the part.
	RepairArgv []string `json:"repair_argv"`
}
