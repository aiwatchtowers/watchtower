package agy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
// launch.go, its chat reader in feed.go.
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
	// These two may load the workbench's brief (InjectBrief), as the other
	// agents' brief hook does in the same time.
	brief := func(event string) sessionagent.HookSpec {
		s := state(event)
		s.TimeoutSec = 10
		return s
	}
	return []sessionagent.HookSpec{
		brief(hookSessionStart), brief(hookPreInvocation), state(hookPreToolUse), state(hookPostToolUse), state(hookPostInvocation),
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

func (adapter) Transcript(row sessionagent.Row) sessionagent.Transcript { return transcript{row} }

func (adapter) Conversations(_ context.Context, d *db.DB, rowID int64, _, storedPath string, e harness.Env) ([]sessionfeed.Conversation, error) {
	return conversations(d, rowID, storedPath, e, false)
}

func (adapter) AllConversations(_ context.Context, d *db.DB, rowID int64, _, storedPath string, e harness.Env) ([]sessionfeed.Conversation, error) {
	return conversations(d, rowID, storedPath, e, true)
}

// conversations are the row's, oldest first. One whose file is not there is
// kept with its place: the reader tells one not written yet from one that is
// gone. An id that names no folder has no place and is left out unless all.
func conversations(d *db.DB, rowID int64, storedPath string, e harness.Env, all bool) ([]sessionfeed.Conversation, error) {
	ledger, err := d.ListTerminalAgentSessions(rowID)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the read
	}
	home := adapter{}.Home(e)
	var out []sessionfeed.Conversation
	for _, l := range ledger {
		path, _ := puller{}.Locate(home, l.AgentSessionID, storedPath)
		if path != "" || all {
			out = append(out, sessionfeed.Conversation{AgentSessionID: l.AgentSessionID, Path: path, Harness: ID})
		}
	}
	return out, nil
}

// SessionModel is the model of the current conversation's last answer, ""
// before its first one.
func (adapter) SessionModel(_ context.Context, _ *db.DB, s *db.TerminalSession, e harness.Env) (string, error) {
	path, ok := puller{}.Locate(adapter{}.Home(e), s.AgentSessionID.String, s.TranscriptPath.String)
	if !ok {
		return "", nil
	}
	return lastModel(path)
}

func (adapter) Probe(sessionagent.Row, sessionagent.ProcInfo, time.Time) (outcome, raw string, err error) {
	return sessionagent.ProbeUnknown, "", nil
}

// Watch reads interrupts from the transcript: they send no hook.
func (adapter) Watch() (sessionagent.Puller, bool) { return NewPuller(), true }

func (adapter) NewProgramStatus() sessionagent.ProgramStatus { return nil }

// Caps is only what works today. PhoneInput without MidturnInput: a prompt
// sent while agy works waits for its own turn, so a line is held until the
// session is idle. AppSessionID is off for good: agy makes its own conversation
// id. Its hooks are in the folder, but they find the row the way a launch's do
// (LaunchHooks): one file serves every workbench of the folder. StartPrompts:
// its first-run setup and the question whether to trust a folder come before
// its first hook.
func (adapter) Caps() sessionagent.Caps {
	return sessionagent.Caps{
		StateEvents:   []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop", "StopFailure", "Interrupt"},
		FailureSignal: sessionagent.SignalHook, InterruptSignal: sessionagent.SignalPull,
		PhoneInput: true, SubagentFeed: true, Analytics: true,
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

// transcript is the row's own, for its owner's text.
type transcript struct{ row sessionagent.Row }

// OwnerText is what the owner typed, as the feed tells it apart: not the
// brief, Watchtower's own lines or, in a row the owner did not start, the
// launch prompt.
func (t transcript) OwnerText(capChars int) (string, error) {
	path, ok := puller{}.Locate(t.row.Home, t.row.SessionID, t.row.TranscriptPath)
	if !ok {
		return "", terminal.ErrNoTranscript
	}
	f, _, err := openTranscript(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", terminal.ErrNoTranscript
	}
	if err != nil {
		return "", fmt.Errorf("opening agy's transcript: %w", err)
	}
	defer func() { _ = f.Close() }()
	// The launch prompt is still to come.
	launch := t.row.Briefed
	return terminal.ScanOwnerText(bufio.NewReader(f), capChars, func(line []byte) string { //nolint:wrapcheck // names the read
		s, kind := decodeStep(line)
		if kind != lineStep || s.Type != stepUser {
			return ""
		}
		if launch {
			launch = false
			return ""
		}
		e, ok := promptEntry("", s.ownerText())
		if !ok || e.Kind != sessionfeed.KindOwner || sessionfeed.TypedByOthers(e.Text) {
			return ""
		}
		return e.Text
	})
}

func (transcript) ImportFile() (string, bool) { return "", false }

func (transcript) Open(string) (io.ReadCloser, bool, error) {
	return nil, false, terminal.ErrNoTranscript
}

func (transcript) ChildImportFile(string, []string) (string, bool, error) { return "", false, nil }
