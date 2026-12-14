package copilot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
)

// hookFileName is Watchtower's own file in Copilot's user hook folder
// (spec P2): the only file there Watchtower writes or removes.
const hookFileName = "watchtower.json"

// hookTimeoutSec is every hook's timeout (spec P3).
const hookTimeoutSec = 10

// copilotEventMap is each Copilot hook event the hook file names → the
// generic hook it runs. Normalize reads the event from the payload's shape,
// so only events whose 1.0.125 payload is captured are listed:
// subagentStart/subagentStop, errorOccurred and postToolUseFailure wait for
// a capture. sessionStart runs the brief (it records the start, as
// Codex's); agentStop runs the combined Stop (the turn end, the ask guard
// and the drift check, blocking with {"decision":"block",…});
// PermissionRequest, Notification (permission_prompt → approval) and
// postToolUse record state. preToolUse runs the Watchman guard only:
// Copilot's own ask tool is not captured, so there is no ask guard there.
// sessionEnd is captured but not listed: session-state has no state for a
// SessionEnd (agentStateFor), so it would run for nothing. The plan's C2 section lists these deviations from its map.
var copilotEventMap = map[string]string{
	"sessionStart":        harness.HookBrief,
	"userPromptSubmitted": harness.HookSessionState,
	"preToolUse":          harness.HookWatchmanGuard,
	"PermissionRequest":   harness.HookSessionState,
	"Notification":        harness.HookSessionState,
	"postToolUse":         harness.HookSessionState,
	"agentStop":           harness.HookAskGuardStop,
}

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

var (
	errNoCLI = errors.New("copilot: no watchtower CLI path for the hook file")
	// errForeignHookFile: a hooks/watchtower.json Watchtower did not write
	// sits where Watchtower's goes; it is left alone.
	errForeignHookFile = errors.New("copilot: hooks/watchtower.json was not written by Watchtower; " +
		"move it aside to let Watchtower install its hooks")
)

// ownHookFile reports whether raw is a hook file Watchtower wrote: it
// decodes as one, names at least one hook, and every command is
// `<binary> workbench hook --agent copilot <generic hook> || true` with a
// hook from the event map. Anything else is someone else's file.
func ownHookFile(raw []byte) bool {
	var f hookFile
	if json.Unmarshal(raw, &f) != nil || len(f.Hooks) == 0 {
		return false
	}
	known := map[string]bool{}
	for _, h := range copilotEventMap {
		known[h] = true
	}
	for _, cmds := range f.Hooks {
		if len(cmds) == 0 {
			return false
		}
		for _, c := range cmds {
			rest, ok := strings.CutSuffix(c.Bash, " || true")
			if !ok {
				return false
			}
			_, hook, ok := strings.Cut(rest, " workbench hook --agent "+string(ID)+" ")
			if !ok || !known[hook] {
				return false
			}
		}
	}
	return true
}

// checkOwnership is nil when path is missing or holds Watchtower's own
// file, errForeignHookFile otherwise (an unreadable file included).
func checkOwnership(path string) error {
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("%w: %w", errForeignHookFile, err)
	case !ownHookFile(raw):
		return errForeignHookFile
	}
	return nil
}

// InstallUser writes Watchtower's hook file running cli, the stable CLI
// path the caller passes (temp + rename; the other files in the hook
// folder are never touched). A hooks/watchtower.json Watchtower did not
// write is left as it is and reported. Writers: every Watchtower process
// passes the same stable path, so two installs at once write the same
// bytes and the last rename wins; a foreign tool writing the same name
// between the check and the rename is overwritten (a window of one
// rename, accepted).
func (Module) InstallUser(e harness.Env, cli string) error {
	path := hookFilePath(e)
	if path == "" {
		return errNoHome
	}
	if cli == "" {
		return errNoCLI
	}
	if err := checkOwnership(path); err != nil {
		return err
	}
	return writeAtomic(path, renderHookFile(cli))
}

// RemoveUser removes Watchtower's hook file only; a missing one is no
// error, a foreign one stays and is reported.
func (Module) RemoveUser(e harness.Env) error {
	path := hookFilePath(e)
	if path == "" {
		return errNoHome
	}
	if err := checkOwnership(path); err != nil {
		return err
	}
	return removeFile(path)
}

// HookConfigPaths is none: Copilot's hooks are user-level, none in the folder.
func (Module) HookConfigPaths(string) []string { return nil }

var _ harness.WorkbenchSetup = Module{}
