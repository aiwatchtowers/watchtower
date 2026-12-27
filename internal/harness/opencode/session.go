package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/chatdir"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/terminal"
)

// adapter is OpenCode as a workbench session agent. Its hooks
// are the session plugin's (normalize.go), its conversations the event log
// the plugin writes (feed.go), which is also where the AI title's owner text
// comes from. There is no transcript file to import, and no pull signal.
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
	if v := os.Getenv(dataHomeEnv); filepath.IsAbs(v) {
		return filepath.Join(v, "opencode")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "share", "opencode")
}

func (adapter) Transcript(row sessionagent.Row) sessionagent.Transcript { return eventLog{row} }

// Conversations are the row's OpenCode sessions, all in the one event log
// its config folder holds. The folder is enough: a log that is not there yet
// is the reader's to judge.
func (adapter) Conversations(_ context.Context, d *db.DB, rowID int64, _, _ string, e harness.Env) ([]sessionfeed.Conversation, error) {
	return conversations(d, rowID, e, false)
}

func (adapter) AllConversations(_ context.Context, d *db.DB, rowID int64, _, _ string, e harness.Env) ([]sessionfeed.Conversation, error) {
	return conversations(d, rowID, e, true)
}

func conversations(d *db.DB, rowID int64, e harness.Env, all bool) ([]sessionfeed.Conversation, error) {
	path, err := logPath(d, rowID)
	if err != nil || (path == "" && !all) {
		return nil, err
	}
	ledger, err := d.ListTerminalAgentSessions(rowID)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the read
	}
	var out []sessionfeed.Conversation
	for _, l := range ledger {
		out = append(out, sessionfeed.Conversation{AgentSessionID: l.AgentSessionID, Path: path, Harness: ID, Env: &e})
	}
	return out, nil
}

// logPath is where the plugin writes row rowID's events, "" when the row was
// never prepared (PrepareSession makes the folder).
func logPath(d *db.DB, rowID int64) (string, error) {
	file, err := chatdir.DatabaseFile(d)
	if err != nil || file == "" {
		return "", err //nolint:wrapcheck // names the read
	}
	return logIn(harness.SessionDir(file, rowID)), nil
}

// logIn is the plugin's log in a row's folder, "" when that has no OpenCode
// folder.
func logIn(rowDir string) string {
	if rowDir == "" {
		return ""
	}
	dir := filepath.Join(rowDir, bareName)
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return "" // no folder: no chat yet
	}
	return filepath.Join(dir, logName)
}

// SessionModel is the model of the current conversation's last step, as
// provider/model; "" before its first one.
func (adapter) SessionModel(ctx context.Context, d *db.DB, s *db.TerminalSession, _ harness.Env) (string, error) {
	path, err := logPath(d, s.ID)
	if err != nil || path == "" || !s.AgentSessionID.Valid {
		return "", err
	}
	return logModel(ctx, path, s.AgentSessionID.String)
}

func (adapter) Probe(sessionagent.Row, sessionagent.ProcInfo, time.Time) (outcome, raw string, err error) {
	return sessionagent.ProbeUnknown, "", nil
}

func (adapter) Watch() (sessionagent.Puller, bool) { return nil, false }

func (adapter) NewProgramStatus() sessionagent.ProgramStatus { return nil }

// Caps is only what works today: the app chooses the session id, and the
// plugin's hooks report the state. A line typed and sent with Return while the
// agent works is a steer message, taken at the next step boundary (L0-6), so
// MidturnInput and PhoneInput are on. The capture sent raw typed bytes: that a
// bracketed paste and a Return, which is how Watchtower sends a line, does the
// same is assumed. Elicitation stays off: no capture shows
// that every form OpenCode can open mid-turn reaches the plugin, so Watchtower's
// own lines wait until the agent is idle (TakesLineWhileWorking), as Codex's
// do. Every other signal stays off until the task that brings it.
func (adapter) Caps() sessionagent.Caps {
	return sessionagent.Caps{
		LaunchHooks:   true,
		StateEvents:   []string{"UserPromptSubmit", "PostToolUse", "PermissionRequest", "Interrupt", "Stop", "StopFailure"},
		FailureSignal: sessionagent.SignalHook, InterruptSignal: sessionagent.SignalNone,
		MidturnInput: true, PhoneInput: true, SubagentFeed: true,
		AppSessionID: true, Analytics: true,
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
		// The space closes a list a short "/word" or a last "@word" opens,
		// which would take the Return (as pluginWatch.typePrompt); an empty
		// prompt stays empty.
		env := sessionagent.FirstPromptEnv
		words = append(words, sessionagent.ShellQuote(s.Binary.PromptFlag), `"${`+env+`:+$`+env+` }"`)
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

// eventLog is the row's log of events, no transcript file: analytics
// imports from the export.
type eventLog struct{ row sessionagent.Row }

// OwnerText is what the owner typed in the row's current conversation, as
// the feed tells it apart: never a subagent's chat, a text sent through the
// API or one of Watchtower's own lines. Watchtower pastes a line at the
// cursor, beside the owner's draft, so a prompt that holds one anywhere is
// left out whole. A launch prompt (-p) is logged as a typed one: the first
// prompt of a row the owner did not start is left out too. A log that is not there, cannot be
// opened or is over maxLog (not the plugin's work alone) is none.
func (t eventLog) OwnerText(capChars int) (string, error) {
	path := logIn(t.row.Dir)
	if path == "" {
		return "", terminal.ErrNoTranscript
	}
	f := openLog(path)
	if f == nil {
		return "", terminal.ErrNoTranscript
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || st.Size() > maxLog {
		return "", terminal.ErrNoTranscript
	}
	m := newMapper(t.row.SessionID)
	// launch is true while the launch prompt is still to come.
	launch := t.row.Briefed
	return terminal.ScanOwnerText(bufio.NewReader(f), capChars, func(line []byte) string { //nolint:wrapcheck // names the read
		var l logLine
		if json.Unmarshal(line, &l) != nil || l.Type != inboxEnqueued {
			return ""
		}
		if _, ok := l.of(m.conv); !ok {
			return ""
		}
		n := len(m.entries)
		m.event(l)
		// A message logged again (a plugin started anew) adds no entry.
		if len(m.entries) == n || m.entries[n].Kind == sessionfeed.KindEvent {
			return ""
		}
		e := m.entries[n]
		if launch {
			launch = false
			return ""
		}
		if e.Kind != sessionfeed.KindOwner || sessionfeed.TypedByOthers(e.Text) {
			return ""
		}
		return e.Text
	})
}

func (eventLog) ImportFile() (string, bool) { return "", false }

func (eventLog) Open(string) (io.ReadCloser, bool, error) {
	return nil, false, terminal.ErrNoTranscript
}

func (eventLog) ChildImportFile(string, []string) (string, bool, error) { return "", false, nil }
