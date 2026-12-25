package harness

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
)

// The facets are the optional roles a module plays. A consumer asks for one
// with As or With and never branches on the id. Register refuses a module
// whose Caps promise a facet it does not implement, or the reverse (the
// pairs are in checkFacets).
//
// Method sets grow with the moves: Task 1 of plan
// 2026-12-13-harness-modules-phase0 declares what can be declared without
// an import cycle (this package sits below sessionagent, sessionfeed, chat,
// ai and slacklive); the Codex, Claude and Ollama tasks add the methods
// whose types move with them (the Codex module serves sessionagent.Adapter
// through SessionAdapter, and the hosts' own Codex seams — sessionfeed,
// agentlog, coach and slacklive — through interfaces those hosts declare),
// with Env in place of the old Finders and Homes. The one
// method each of Feed, PlanUsage, Analytics, Coach, WorkbenchSetup and
// SlackLive declares is provisional: a facet with no method would match
// every module, so each names the reader it stands for, and the task that
// moves that reader sets the real signature.

// SessionAgent is a workbench session's agent: today's sessionagent.Adapter
// minus what moved to the base (Kind→ID, Caps, WireAgent→Info, Binary and
// Home→Setup and Env).
type SessionAgent interface {
	// Normalize decodes one hook input of the agent: empty input is io.EOF,
	// input that is no JSON object an error.
	Normalize(raw []byte) (Event, error)
	// ComposerNewline is the agent's own composer key that inserts a line
	// break, nil when it has none beyond the shared ones.
	ComposerNewline() []byte
	// ComposerExactBackspace: the owner's Backspace erases one typed rune.
	ComposerExactBackspace() bool
	// NotFoundReason is the phone's action reason for a start whose binary
	// is missing.
	NotFoundReason() string
	// NotFoundMessage is that start's terminal line.
	NotFoundMessage() string
	// StoresTranscriptPath: the row keeps the transcript path the agent's
	// SessionStart reported.
	StoresTranscriptPath() bool
	// LegacyHookCommands is every hook command line an install of the
	// module still runs (spec 2026-12-13 P3): each stays an alias of
	// `workbench hook --agent <id> <event>`, and the command a line names
	// decides the module it runs for. Nil for a module that only ever
	// installed the generic command.
	LegacyHookCommands() []LegacyHook
}

// LegacyHook is one hook command line an older install wrote.
type LegacyHook struct {
	// Command is the line after the watchtower binary; a folder hook carries
	// PlaceholderWorkbenchID where the workbench id goes.
	Command string
	// Event is the generic hook the line runs (a Hook* name).
	Event string
}

// PlaceholderWorkbenchID stands for the workbench id in a folder hook's
// LegacyHook.Command.
const PlaceholderWorkbenchID = "{workbench_id}"

// The generic hooks `workbench hook --agent <id> <event>` runs.
const (
	HookBrief              = "brief"                  // SessionStart: the workbench brief
	HookCheck              = "check"                  // Stop: the board drift check
	HookAskGuardStop       = "ask-guard-stop"         // Stop: a plain-text question sent back to ask_owner
	HookAskGuardPreToolUse = "ask-guard-pre-tool-use" // PreToolUse: the agent's own ask tool denied
	HookWatchmanGuard      = "watchman-guard"         // PreToolUse: Watchman's hard limits
	HookPermissionWait     = "permission-wait"        // PermissionRequest held for the phone's answer
	HookSessionState       = "session-state"          // the row's state from every state event
	HookOutsideTouch       = "outside-touch"          // PostToolUse: repositories outside the bench
)

// HookEvents is every generic hook, in a fixed order.
func HookEvents() []string {
	return []string{HookBrief, HookCheck, HookAskGuardStop, HookAskGuardPreToolUse, HookWatchmanGuard,
		HookPermissionWait, HookSessionState, HookOutsideTouch}
}

// Feed reads the agent's transcripts into the Workchat feed.
type Feed interface {
	// TranscriptDir is the root the agent's session transcripts live under
	// (the agent's home; Claude Code keeps them under its projects/).
	TranscriptDir(e Env) string
}

// LLM is the harness as an LLM transport for the whole app.
type LLM interface {
	// ClassifyFailure types a failed call for the fallback and the chat.
	ClassifyFailure(err error) providers.Failure
}

// ProviderRow is an LLM harness that declares its own row of the provider
// registry (its ID and Caps come from the module). `make gen-agents` writes
// the rows of all such modules into internal/providers/caps/module_rows.json,
// where the provider tables read them. The first three modules have rows
// written by hand and no such facet; every new LLM harness has it.
type ProviderRow interface {
	ProviderRow() caps.ModuleRow
}

// Account is a harness whose CLI has credentials of its own: an API key
// variable and a plan sign-in. The always-on host's key store and model
// route read it through providers. A harness without one (a local server)
// takes no key and has no route.
type Account interface {
	Account() providers.Account
}

// PlanUsage reads the owner's subscription usage.
type PlanUsage interface {
	ReadPlanUsage(ctx context.Context, e Env) ([]UsageBucket, error)
}

// UsageBucket is one limit of a subscription plan, in the generic shape the
// Desktop draws without knowing the harness.
type UsageBucket struct {
	ID       string
	Label    string
	Used     float64
	Limit    float64
	ResetsAt time.Time
}

// Analytics imports the agent's transcripts into agent analytics.
type Analytics interface {
	// AnalyticsRoots are the directories the agentlog scanner walks.
	AnalyticsRoots(e Env) []string
	// AnalyticsReport is what the analytics report reads of the agent.
	AnalyticsReport() AnalyticsReport
}

// AnalyticsReport is an agent's row of the analytics report's rules.
type AnalyticsReport struct {
	// ShellReadText is the suffix of the report's "code read through the
	// shell" texts (c4.action, c4.finding) that name the agent's own way of
	// reading code.
	ShellReadText string
	// PauseKeepsCache: the vendor keeps its prompt cache on rules of its
	// own, so a write after a pause is no rewrite.
	PauseKeepsCache bool
}

// CommitCoAuthor is an agent that signs the commits it makes with a
// co-author trailer: the address in that trailer, by which a commit is told
// from the owner's own (Watchman's git source). An address, never a name: a
// person can share the agent's.
type CommitCoAuthor interface {
	CommitCoAuthorEmail() string
}

// Coach is where the agent coach may write instructions for the agent.
type Coach interface {
	// InstructionFiles are the instruction-file names the agent reads in a
	// folder (CLAUDE.md, AGENTS.md, …), relative to it with forward slashes.
	// The first is the file the instructions_repo destination edits.
	InstructionFiles() []string
	// SkillFolders are the folders the agent loads skills from, each holding
	// <name>/SKILL.md: a relative path is inside the workbench folder (the
	// first relative one is the skill_repo folder), a "~/" path is under the
	// owner's home, an absolute path (a home the owner moved through the
	// agent's own variable) is used as is. getenv is the environment those
	// variables are read from (the caller's seam: os.Getenv in production);
	// nil reads none, so the module's defaults apply.
	SkillFolders(getenv func(string) string) []string
	// CoachDestinations are the coach destinations the agent has, each
	// neutral destination (instructions_user, instructions_repo, skill_user,
	// skill_repo, settings_allow, rules_allow) to the name the coach's LLM
	// tools and CLI output use for it (claude_md_user, repo_agents_md, …).
	// coach_proposals stores the pair (destination, harness id); the name is
	// what crosses the coach's boundary, unchanged since before the modules.
	CoachDestinations() map[string]string
}

// CoachDestinationName is the name of a coach destination a module added
// after the legacy names: "<destination>:<harness id>", the same text the
// Desktop shows for a pair it has no name for, so no Swift table follows it.
func CoachDestinationName(destination string, id ID) string {
	return destination + ":" + string(id)
}

// WorkbenchSetup integrates the agent with a workbench folder: hooks,
// skills, the MCP entry, trust.
type WorkbenchSetup interface {
	// HookConfigPaths are the hook config files integrate writes for the
	// folder; integrate merges its own entries and never removes foreign
	// ones.
	HookConfigPaths(folder string) []string
	// InstallUser writes the agent's user-level setup (hook files outside
	// any folder) running cli, the stable watchtower CLI path the caller
	// passes (never the running binary, so every writer writes the same
	// bytes); RemoveUser removes only what InstallUser wrote. nil for a
	// module with none.
	InstallUser(e Env, cli string) error
	RemoveUser(e Env) error
	// CleanupFiles removes the per-session files in runtimeDir (the folder a
	// CLILauncher gets as SessionLaunch.RuntimeDir) of sessions whose agent
	// session id is not in live's answer, and returns the removed paths. It
	// lists the folder first and calls live after, so a start whose row was
	// committed before it wrote its file is never taken for an ended one; a
	// live that fails removes nothing.
	CleanupFiles(runtimeDir string, live func() (map[string]bool, error)) ([]string, error)
}

// UserHooks is a module whose hooks live in a user-level file InstallUser
// writes, so a session can run without them (another tool's file there, one
// the owner removed), though Caps.Session.LaunchHooks says no folder file
// holds them.
type UserHooks interface {
	// UserHooksInstalled is nil when the hooks are in place, ours and able
	// to run, else what is wrong: ErrHooksForeign when the owner has to act.
	UserHooksInstalled(e Env) error
}

// ErrHooksForeign says another tool's file sits where UserHooks' goes. No start
// replaces it; every other problem of the file the next start repairs.
var ErrHooksForeign = errors.New("was not written by Watchtower")

// SlackLive is the harness's half of Slack Live: the owner's own Slack
// connector through the harness's CLI.
type SlackLive interface {
	// SlackLiveBinary is the CLI the Slack Live probe runs.
	SlackLiveBinary(e Env) string
}

// AbsEnv is the variable name read through getenv when it holds an absolute
// path, else "" (a nil getenv reads nothing): how a module honours a home
// the owner moved ($CODEX_HOME, $COPILOT_HOME) — a relative value is not one.
func AbsEnv(getenv func(string) string, name string) string {
	if getenv == nil {
		return ""
	}
	if v := getenv(name); filepath.IsAbs(v) {
		return v
	}
	return ""
}
