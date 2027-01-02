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
	HookPermissionEvaluate = "permission-evaluate"    // a permission question answered from Watchman's limits while armed
	HookSessionState       = "session-state"          // the row's state from every state event
	HookOutsideTouch       = "outside-touch"          // PostToolUse: repositories outside the bench
)

// LaunchRowAskTool is the tool name the launch-row ask guard
// (HookAskGuardPreToolUse) denies: Codex's own ask-the-user tool (spec
// 2026-10-12 §6.4, C9). A module whose tool has another name (OpenCode's
// question) reads it as this one in Normalize.
const LaunchRowAskTool = "request_user_input"

// HookEvents is every generic hook, in a fixed order.
func HookEvents() []string {
	return []string{HookBrief, HookCheck, HookAskGuardStop, HookAskGuardPreToolUse, HookWatchmanGuard,
		HookPermissionWait, HookPermissionEvaluate, HookSessionState, HookOutsideTouch}
}

// SessionPreparer is a module whose sessions need files of their own on disk
// before the agent starts. Both launch paths call it for every start and
// resume: sessionstart before the run reaches the session host, and
// `workbench launch-args --row N` for a start the Desktop makes.
type SessionPreparer interface {
	// PrepareSession writes what the session needs and returns the NAME=value
	// entries its process starts with. It may run again for the same row, and
	// at the same time in another process. An error refuses the launch; its
	// text carries no content of the owner's files.
	PrepareSession(ctx context.Context, s PrepareInput) (env []string, err error)
}

// GuardLossReporter is a HookPlugin module whose plugin says, in a file of the
// session's own folder, that the pre-tool guard no longer answers: no hook can
// say it. The file is there while that lasts. The session host reads it and
// ignores one older than its launch.
type GuardLossReporter interface {
	// GuardLostFile is that file's path in rowDir (SessionDir).
	GuardLostFile(rowDir string) string
}

// LaunchNoticeEnv is a PrepareSession entry for the person, not the agent: a
// line the start command prints before the agent runs and then unsets.
const LaunchNoticeEnv = "WATCHTOWER_LAUNCH_NOTICE"

// LaunchExportsEnv is a PrepareSession entry of shell text, `export
// NAME='value' …`, that the start command evaluates after the login profile
// and then unsets: values a profile must not replace reach the agent under
// their own names this way. A Caps.HookPlugin agent's text also marks the run,
// `<HookBinary> workbench run-started --row N --session ID --db PATH ||
// exit <RunNotMarkedExit>`. Only the process the session host started evaluates it,
// so of two launchers of one row the one the host refuses marks nothing, and
// the mark is always before the agent's first hook.
const LaunchExportsEnv = "WATCHTOWER_LAUNCH_EXPORTS"

// RunNotMarkedExit is the exit code of a run whose LaunchExportsEnv could not
// mark it: no agent started. Never the shell's 127 (no agent binary).
// An agent may exit with it too: a launcher asks the row's mark, not the code.
const RunNotMarkedExit = 119

// PrepareInput is one session about to start.
type PrepareInput struct {
	// Workspace is the folder the session folders live under: the one that
	// holds the database.
	Workspace string
	// DBPath is the launcher's database, absolute: the run marks its row in
	// this one, whatever config its own environment would find.
	DBPath string
	Row    int64
	// Folder is the folder the agent starts in, its links resolved.
	// MainFolder is the repository's main folder when Folder lies in a linked
	// git worktree whose repository names it back (devpack.MainCheckout); ""
	// for any other folder.
	Folder, MainFolder string
	// SessionID is the row's agent session id (ValidSessionID); "" for a new
	// session of an agent that mints its own.
	SessionID string
	// HookBinary is the watchtower binary the agent's hooks and its workbench
	// MCP server run; MCPArgs is that server's arguments.
	HookBinary string
	MCPArgs    []string
	// SkillDirs are skill folders the agent reads beyond the owner's own.
	SkillDirs []string
	// LoginEnv is the environment of the owner's login shell, which the
	// session's shell has too (nil, or a nil map when it could not be read:
	// this process's environment stands for it).
	LoginEnv func() map[string]string
	// Brief is the workbench brief for this launch, built before the module
	// is asked, so no lock of the module's waits for it; its first line says
	// that it is a snapshot. Only a module whose agent has no hook that
	// prints the brief (HookBrief) uses it, or the agent would get it twice.
	// "" = no new one: a brief an earlier launch wrote stays.
	Brief string
}

// Feed reads the agent's transcripts into the Workchat feed.
type Feed interface {
	// TranscriptDir is the root the agent's session transcripts live under
	// (the agent's home; Claude Code keeps them under its projects/).
	TranscriptDir(e Env) string
}

// SilentReplier is a harness whose transcript holds a fixed text where the
// agent ended a turn with nothing to say (a background task woke it up, and
// its reply was to be empty). The session feed shows no such answer. An
// empty answer needs no facet: the feed shows none of any harness.
type SilentReplier interface {
	// SilentReplies are those texts, each a whole answer without the
	// whitespace around it; an answer that only contains one is shown.
	SilentReplies() []string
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
	// Window is the length of the limit's window; 0 is unknown.
	Window time.Duration `json:",omitempty"`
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
	// TextVariant is the suffix of the report's texts that name the agent's
	// own files, commands and tools (h2.action, c4.action, ...). A text with
	// no wording under it is given in its neutral one, never in another
	// agent's; "" is the default agent's own wording.
	TextVariant string
	// CountsCompactions: the import stores the agent's context compactions,
	// so none stored means none happened. Off, the agent's sessions are in
	// no compaction rate: a missing event is unknown, not zero.
	CountsCompactions bool
	// CountsDenials: the same for calls that auto mode or a permission rule
	// blocked (outcome denied).
	CountsDenials bool
	// PauseKeepsCache: the vendor keeps its prompt cache on rules of its
	// own, so a write after a pause is no rewrite.
	PauseKeepsCache bool
	// ListPriceModel is the id under which package pricing lists the model of
	// a stored call, "" when the price is not known to be the listed one. It
	// only weighs the parts a call's stored cost is split into, never the cost.
	// nil: calls are stored under the listed id.
	ListPriceModel func(model string) string
}

// CommitCoAuthor is an agent that signs the commits it makes with a
// co-author trailer: the address in that trailer, by which a commit is told
// from the owner's own (Watchman's git source). An address, never a name: a
// person can share the agent's.
type CommitCoAuthor interface {
	CommitCoAuthorEmail() string
}

// OwnNotes is an agent that keeps notes of its own, by project, in its folder
// of the owner's home. Such a file is no system file to Watchman's limits,
// as the rest of that folder is.
type OwnNotes interface {
	// IsOwnNote reports that rel, a clean path relative to the owner's home
	// with forward slashes, is one of them.
	IsOwnNote(rel string) bool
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

// CoachFolders is a Coach whose instruction files need nothing of their own
// in the coach: AGENTS.md (or CoachUserFile) and, with a skill_user
// destination, skills/<name>/SKILL.md in the owner's folder, AGENTS.md and
// <repo>/skills/<name>/SKILL.md in a workbench's. The coach writes them
// through its ordinary file rules, by the neutral destination alone. A module
// with other rules (a skill in two folders, a budget of its own, an allow
// list) does not have this facet.
type CoachFolders interface {
	Coach
	// CoachFolders are the agent's config folder in the owner's home and,
	// relative with forward slashes, its folder in a repository. login is
	// PrepareInput.LoginEnv: its variables may move the first one; nil takes
	// the default below home and reads no environment.
	CoachFolders(home string, login func() map[string]string) (user, repo string)
}

// CoachUserFile is a CoachFolders agent whose instruction file in the owner's
// folder is not AGENTS.md.
type CoachUserFile interface {
	// CoachUserFile is that file's name.
	CoachUserFile() string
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
