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

// adapter is the Antigravity CLI as a workbench session agent. The launch, the hooks,
// the transcript and the pull signals are not here yet: each answers that
// there is none.
type adapter struct{}

func (adapter) Kind() sessionagent.Kind { return agentkind.Kind(ID) }

func (adapter) HookSpecs() []sessionagent.HookSpec { return nil }

func (adapter) Normalize(raw []byte) (sessionagent.Event, error) { return harness.DecodeEvent(raw) }

// Home is agy's data folder: the Env override, else
// ~/.gemini/antigravity-cli. Nothing reads it yet.
func (adapter) Home(e harness.Env) string {
	if o, ok := e.Overrides[ID]; ok && o.Home != nil {
		return o.Home()
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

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

func (adapter) Watch() (sessionagent.Puller, bool) { return nil, false }

func (adapter) NewProgramStatus() sessionagent.ProgramStatus { return nil }

// Caps is only what works today, which is nothing: every signal and every
// phone input stays off until the task that brings it. AppSessionID is off
// for good: agy makes its own conversation id.
func (adapter) Caps() sessionagent.Caps {
	return sessionagent.Caps{
		StateEvents:   []string{},
		FailureSignal: sessionagent.SignalNone, InterruptSignal: sessionagent.SignalNone,
	}
}

func (adapter) WireAgent() string { return "agy" }

// ComposerNewline: no newline key of agy's composer was captured.
func (adapter) ComposerNewline() []byte { return nil }

// ComposerExactBackspace: what Backspace erases was not captured, so it is
// not claimed.
func (adapter) ComposerExactBackspace() bool { return false }

// LaunchCommand has no launch to run yet (the module is LaunchPending): a
// start that gets here all the same ends 127, the not-found path, and never
// runs a bare agy without the workbench's tools and brief.
func (adapter) LaunchCommand(s sessionagent.Start) sessionagent.LaunchCommand {
	cmd := sessionagent.LaunchCommand{Command: "exit 127"}
	if !s.Resume {
		cmd.Prompt = s.Prompt
	}
	return cmd
}

func (adapter) NotFoundReason() string { return "agent_not_found" }

func (adapter) NotFoundMessage() string {
	return "Antigravity CLI was not found — install it or set " + config.AgentPathKey(string(ID)) +
		" in Watchtower's config, then try again."
}

func (adapter) StoresTranscriptPath() bool { return false }

func (adapter) Binary(e harness.Env) (string, string) { return setup{}.Binary(e) }

// noTranscript is a session without a transcript file.
type noTranscript struct{}

func (noTranscript) OwnerText(int) (string, error) { return "", terminal.ErrNoTranscript }

func (noTranscript) ImportFile() (string, bool) { return "", false }

func (noTranscript) Open(string) (io.ReadCloser, bool, error) {
	return nil, false, terminal.ErrNoTranscript
}

func (noTranscript) ChildImportFile(string, []string) (string, bool, error) { return "", false, nil }
