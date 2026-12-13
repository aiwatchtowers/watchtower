package harness

import (
	"context"
	"time"

	"watchtower/internal/providers"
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
}

// Coach is where the agent coach may write instructions for the agent.
type Coach interface {
	// InstructionFiles are the instruction-file names the agent reads in a
	// folder (CLAUDE.md, AGENTS.md, …).
	InstructionFiles() []string
}

// WorkbenchSetup integrates the agent with a workbench folder: hooks,
// skills, the MCP entry, trust.
type WorkbenchSetup interface {
	// HookConfigPaths are the hook config files integrate writes for the
	// folder; integrate merges its own entries and never removes foreign
	// ones.
	HookConfigPaths(folder string) []string
}

// SlackLive is the harness's half of Slack Live: the owner's own Slack
// connector through the harness's CLI.
type SlackLive interface {
	// SlackLiveBinary is the CLI the Slack Live probe runs.
	SlackLiveBinary(e Env) string
}
