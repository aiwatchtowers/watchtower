package copilot

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
)

// hookFileName is Watchtower's own file in Copilot's user hook folder
// (spec P2): the only file there Watchtower writes or removes.
const hookFileName = "watchtower.json"

// hookTimeoutSec is every hook's timeout (spec P3).
const hookTimeoutSec = 10

// copilotEventMap is each Copilot hook event the hook file names → the
// generic hook it runs. Only events whose payload the 1.0.125 capture holds
// are listed, since Normalize reads the event from the payload's shape:
// subagentStart/subagentStop, errorOccurred and postToolUseFailure wait for
// a capture. sessionStart runs the brief (it records the start, as Codex's);
// agentStop runs the combined Stop (the turn end, the ask guard and the
// drift check, blocking with {"decision":"block",…}); PermissionRequest
// and postToolUse record state. preToolUse runs the Watchman guard only:
// Copilot's own ask tool is not captured, so there is no ask guard there.
var copilotEventMap = map[string]string{
	"sessionStart":        harness.HookBrief,
	"userPromptSubmitted": harness.HookSessionState,
	"preToolUse":          harness.HookWatchmanGuard,
	"PermissionRequest":   harness.HookSessionState,
	"postToolUse":         harness.HookSessionState,
	"agentStop":           harness.HookAskGuardStop,
}

// watchtowerBinary is the watchtower binary the hook commands run (this
// process's own); a test seam.
var watchtowerBinary = os.Executable

type hookCommand struct {
	Type       string `json:"type"`
	Bash       string `json:"bash"`
	TimeoutSec int    `json:"timeoutSec"`
}

type hookFile struct {
	Version int                      `json:"version"`
	Hooks   map[string][]hookCommand `json:"hooks"`
}

// renderHookFile is the hook file for the watchtower binary: deterministic
// (the same binary gives the same bytes, so concurrent installs agree). Each
// command is `'<binary>' workbench hook --agent copilot <hook> || true`: it
// exits 0 even when the binary is gone (spec P3: Copilot denies a tool when
// a preToolUse hook fails), and the generic hook is silent outside a
// Watchtower session (P2).
func renderHookFile(binary string) []byte {
	f := hookFile{Version: 1, Hooks: map[string][]hookCommand{}}
	for event, hook := range copilotEventMap {
		f.Hooks[event] = []hookCommand{{
			Type:       "command",
			Bash:       sessionagent.ShellQuote(binary) + " workbench hook --agent " + string(ID) + " " + hook + " || true",
			TimeoutSec: hookTimeoutSec,
		}}
	}
	out, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		panic(err) // a struct of strings always marshals
	}
	return append(out, '\n')
}

// hookFilePath is Watchtower's hook file under Copilot's home, "" when the
// home is unknown.
func hookFilePath(e harness.Env) string {
	home := homeDir(e)
	if home == "" {
		return ""
	}
	return filepath.Join(home, "hooks", hookFileName)
}

var errNoHome = errors.New("copilot: home folder unknown")

// InstallUser writes Watchtower's hook file (temp + rename; the other files
// in the hook folder are never touched). Two installs at once both write
// the same bytes; the last rename wins.
func (Module) InstallUser(e harness.Env) error {
	path := hookFilePath(e)
	if path == "" {
		return errNoHome
	}
	bin, err := watchtowerBinary()
	if err != nil {
		return err //nolint:wrapcheck // os.Executable's own error
	}
	return writeAtomic(path, renderHookFile(bin))
}

// RemoveUser removes Watchtower's hook file only; a missing one is no error.
func (Module) RemoveUser(e harness.Env) error {
	path := hookFilePath(e)
	if path == "" {
		return errNoHome
	}
	return removeFile(path)
}

// HookConfigPaths is none: Copilot's hooks are user-level, none in the folder.
func (Module) HookConfigPaths(string) []string { return nil }

var _ harness.WorkbenchSetup = Module{}
