package opencode

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/terminal"
)

// adapter is OpenCode as a workbench session agent. Its hooks
// are the session plugin's (normalize.go). The transcript and the pull
// signals are not here yet: each answers that there is none.
type adapter struct{}

func (adapter) Kind() sessionagent.Kind { return agentkind.Kind(ID) }

func (adapter) HookSpecs() []sessionagent.HookSpec {
	return append([]sessionagent.HookSpec(nil), hookSpecs...)
}

func (adapter) Normalize(raw []byte) (sessionagent.Event, error) { return normalize(raw) }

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

// Caps is only what works today: the app chooses the session id, and the
// plugin's hooks report the state. Every signal and every phone input stays
// off until the task that brings it.
func (adapter) Caps() sessionagent.Caps {
	return sessionagent.Caps{
		LaunchHooks:   true,
		StateEvents:   []string{"UserPromptSubmit", "PostToolUse", "PermissionRequest", "Interrupt", "Stop"},
		FailureSignal: sessionagent.SignalNone, InterruptSignal: sessionagent.SignalNone,
		AppSessionID: true,
	}
}

func (adapter) WireAgent() string { return "opencode" }

// ComposerNewline: LF inserts a line break, CR submits (L0-6).
func (adapter) ComposerNewline() []byte { return []byte{0x0A} }

// ComposerExactBackspace: Backspace erases one character (L0-6).
func (adapter) ComposerExactBackspace() bool { return true }

// loginCommand is the login shell's command: /bin/sh reads the script from
// sessionagent.LaunchScriptEnv, so only /bin/sh ever parses values.
const loginCommand = `exec /bin/sh -c 'eval "$` + sessionagent.LaunchScriptEnv + `"'`

// LaunchCommand runs OpenCode as `workbench launch-args` resolved it
// (s.Binary), TerminalLaunch's twin for an agent with a session flag. A new
// session and a resume take the same `-s <id>`: OpenCode continues the
// session or creates it under that id. PrepareSession's notice line is
// printed first and unset; its exports are evaluated after the login
// profile, so a profile's OPENCODE_CONFIG_DIR never replaces the session's. With no binary the start exits 127, the not-found
// path: a bare `opencode` would run without the workbench's tools.
func (adapter) LaunchCommand(s sessionagent.Start) sessionagent.LaunchCommand {
	var prompt *string
	if !s.Resume && s.Prompt != nil {
		p := *s.Prompt
		if strings.HasPrefix(p, "-") {
			p = " " + p // else read as a flag
		}
		prompt = &p
	}
	if s.Binary == nil {
		return sessionagent.LaunchCommand{Command: "exit 127", Prompt: prompt}
	}
	notice := `"$` + harness.LaunchNoticeEnv + `"`
	script := `[ -z ` + notice + ` ] || printf '%s\n' ` + notice + `; eval "$` + harness.LaunchExportsEnv + `"; `
	if s.Binary.PathPrepend != "" {
		script += "PATH=" + sessionagent.ShellQuote(s.Binary.PathPrepend) + `:"$PATH" `
	}
	words := []string{"exec", "env", "-u", sessionagent.FirstPromptEnv, "-u", sessionagent.LaunchScriptEnv,
		"-u", harness.LaunchNoticeEnv, "-u", harness.LaunchExportsEnv, sessionagent.ShellQuote(s.Binary.Binary)}
	for _, a := range s.Binary.Args {
		words = append(words, sessionagent.ShellQuote(a))
	}
	words = append(words, sessionagent.ShellQuote(s.Binary.SessionFlag), sessionagent.ShellQuote(s.SessionID))
	if prompt != nil {
		words = append(words, sessionagent.ShellQuote(s.Binary.PromptFlag), `"$`+sessionagent.FirstPromptEnv+`"`)
	}
	return sessionagent.LaunchCommand{
		Command: loginCommand,
		Env:     []string{sessionagent.LaunchScriptEnv + "=" + script + strings.Join(words, " ")},
		Prompt:  prompt,
		Runs:    true,
	}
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
