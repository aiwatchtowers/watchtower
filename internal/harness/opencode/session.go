package opencode

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/terminal"
)

// adapter is OpenCode as a workbench session agent. The launch, the hooks,
// the transcript and the pull signals are not here yet: each answers that
// there is none.
type adapter struct{}

func (adapter) Kind() sessionagent.Kind { return agentkind.Kind(ID) }

func (adapter) HookSpecs() []sessionagent.HookSpec { return nil }

func (adapter) Normalize(raw []byte) (sessionagent.Event, error) { return harness.DecodeEvent(raw) }

// Home is OpenCode's data folder: the Env override, else
// $XDG_DATA_HOME/opencode when absolute, else ~/.local/share/opencode.
func (adapter) Home(e harness.Env) string {
	if o, ok := e.Overrides[ID]; ok && o.Home != nil {
		return o.Home()
	}
	if v := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(v) {
		return filepath.Join(v, "opencode")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "share", "opencode")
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

// Caps is only what works today: the app chooses the session id. Every
// signal and every phone input stays off until the task that brings it.
func (adapter) Caps() sessionagent.Caps {
	return sessionagent.Caps{
		StateEvents:   []string{},
		FailureSignal: sessionagent.SignalNone, InterruptSignal: sessionagent.SignalNone,
		AppSessionID: true,
	}
}

func (adapter) WireAgent() string { return "opencode" }

// ComposerNewline: LF inserts a line break, CR submits (L0-6).
func (adapter) ComposerNewline() []byte { return []byte{0x0A} }

// ComposerExactBackspace: Backspace erases one character (L0-6).
func (adapter) ComposerExactBackspace() bool { return true }

// LaunchCommand has no launch to run yet: the start ends 127, the
// not-found path. A bare `opencode` would run without the workbench's
// tools and brief.
func (adapter) LaunchCommand(s sessionagent.Start) sessionagent.LaunchCommand {
	cmd := sessionagent.LaunchCommand{Command: "exit 127"}
	if !s.Resume {
		cmd.Prompt = s.Prompt
	}
	return cmd
}

func (adapter) NotFoundReason() string { return "agent_not_found" }

// NotFoundMessage covers both ways OpenCode reads as not installed: no
// binary, and OpenCode 1.
func (adapter) NotFoundMessage() string {
	return "OpenCode 2 is needed — install it, run `opencode upgrade` if you have an older one, or set " + pathKey +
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
