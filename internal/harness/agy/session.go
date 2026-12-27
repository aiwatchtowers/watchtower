package agy

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/terminal"
)

// adapter is the Antigravity CLI as a workbench session agent. Its launch is in
// launch.go; the feed is not here yet: it answers that there is none.
type adapter struct{}

func (adapter) Kind() sessionagent.Kind { return agentkind.Kind(ID) }

// HookSpecs are the hooks the workbench install writes into the folder's
// .agents/hooks.json (workbench_install.go). None of them decides on a tool
// call, so agy's own permissions stay as they are and Watchman takes no agy
// session (Caps.Unguarded).
func (adapter) HookSpecs() []sessionagent.HookSpec {
	state := func(event string) sessionagent.HookSpec {
		return sessionagent.HookSpec{Event: event, Subcommand: hookCommand(harness.HookSessionState), TimeoutSec: 5}
	}
	return []sessionagent.HookSpec{
		state(hookSessionStart), state(hookPreInvocation), state(hookPreToolUse), state(hookPostToolUse), state(hookPostInvocation),
		{Event: hookStop, Subcommand: hookCommand(harness.HookAskGuardStop), TimeoutSec: 30},
	}
}

func hookCommand(hook string) string { return "workbench hook --agent " + string(ID) + " " + hook }

// Home is agy's data folder: the Env override, else
// ~/.gemini/antigravity-cli.
func (adapter) Home(e harness.Env) string {
	if o, ok := e.Overrides[ID]; ok && o.Home != nil {
		return o.Home()
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return userData(home)
}

// userData is agy's data folder under the user's home.
func userData(home string) string { return filepath.Join(home, ".gemini", "antigravity-cli") }

func (adapter) Transcript(sessionagent.Row) sessionagent.Transcript { return noTranscript{} }

func (adapter) Conversations(context.Context, *db.DB, int64, string, string, harness.Env) ([]sessionfeed.Conversation, error) {
	return nil, nil
}

func (adapter) AllConversations(context.Context, *db.DB, int64, string, string, harness.Env) ([]sessionfeed.Conversation, error) {
	return nil, nil
}

func (adapter) SessionModel(context.Context, *db.DB, *db.TerminalSession, harness.Env) (string, error) {
	return "", nil
}

func (adapter) Probe(sessionagent.Row, sessionagent.ProcInfo, time.Time) (outcome, raw string, err error) {
	return sessionagent.ProbeUnknown, "", nil
}

// Watch reads interrupts from the transcript: they send no hook.
func (adapter) Watch() (sessionagent.Puller, bool) { return NewPuller(), true }

func (adapter) NewProgramStatus() sessionagent.ProgramStatus { return nil }

// Caps is only what works today: every phone input stays off until the task
// that brings it. AppSessionID is off for good: agy makes its own conversation
// id. Its hooks are in the folder, but they find the row the way a launch's do
// (LaunchHooks): one file serves every workbench of the folder. StartPrompts:
// its first-run setup and the question whether to trust a folder come before
// its first hook.
func (adapter) Caps() sessionagent.Caps {
	return sessionagent.Caps{
		StateEvents:   []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop", "StopFailure", "Interrupt"},
		FailureSignal: sessionagent.SignalHook, InterruptSignal: sessionagent.SignalPull,
		LaunchHooks: true, StartPrompts: true,
	}
}

func (adapter) WireAgent() string { return "agy" }

// ComposerNewline: LF (Ctrl-J) inserts a line break, CR submits (L0-6).
func (adapter) ComposerNewline() []byte { return []byte{0x0A} }

// ReportsToolCalls implements sessionagent.HookToolReporter (toolwindow.go).
func (adapter) ReportsToolCalls() bool { return true }

// ComposerExactBackspace: Backspace erases one character (L0-6).
func (adapter) ComposerExactBackspace() bool { return true }

func (adapter) NotFoundReason() string { return "agent_not_found" }

func (adapter) NotFoundMessage() string {
	return "Antigravity CLI was not found — install it or set " + config.AgentPathKey(string(ID)) +
		" in Watchtower's config, then try again."
}

func (adapter) StoresTranscriptPath() bool { return true }

func (adapter) Binary(e harness.Env) (string, string) { return setup{}.Binary(e) }

// noTranscript is a session without a transcript file.
type noTranscript struct{}

func (noTranscript) OwnerText(int) (string, error) { return "", terminal.ErrNoTranscript }

func (noTranscript) ImportFile() (string, bool) { return "", false }

func (noTranscript) Open(string) (io.ReadCloser, bool, error) {
	return nil, false, terminal.ErrNoTranscript
}

func (noTranscript) ChildImportFile(string, []string) (string, bool, error) { return "", false, nil }
