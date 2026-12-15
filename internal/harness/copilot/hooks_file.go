package copilot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"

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
	out, err := json.MarshalIndent(hookFileFor(sessionagent.ShellQuote(binary)), "", "  ")
	if err != nil {
		panic(err) // a struct of strings always marshals
	}
	return append(out, '\n')
}

// hookCommandInfix sits between the quoted binary and the generic hook in
// every command line.
const hookCommandInfix = " workbench hook --agent " + string(ID) + " "

// hookFileFor is the hook file whose commands start with quoted, the
// binary path already shell-quoted.
func hookFileFor(quoted string) hookFile {
	f := hookFile{Version: 1, Hooks: map[string][]hookCommand{}}
	for event, hook := range copilotEventMap {
		f.Hooks[event] = []hookCommand{{
			Type:       "command",
			Bash:       quoted + hookCommandInfix + hook + " || true",
			TimeoutSec: hookTimeoutSec,
		}}
	}
	return f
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

// ownHookFile reports whether raw is a hook file Watchtower wrote: as JSON
// it equals the generated file — every event, field, type and timeout —
// with only the binary path free (read from the sessionStart command).
// Any edit, an extra field or command included, makes it someone else's.
// Only today's shape is accepted: a change to copilotEventMap or the
// command shape must also accept the previous shape, or an upgrade reads
// its own older file as foreign.
func ownHookFile(raw []byte) bool {
	var got any
	if json.Unmarshal(raw, &got) != nil {
		return false
	}
	var f hookFile
	if json.Unmarshal(raw, &f) != nil || len(f.Hooks["sessionStart"]) == 0 {
		return false
	}
	quoted, _, ok := strings.Cut(f.Hooks["sessionStart"][0].Bash, hookCommandInfix)
	if !ok || quoted == "" {
		return false
	}
	wantRaw, err := json.Marshal(hookFileFor(quoted))
	if err != nil {
		return false
	}
	var want any
	if json.Unmarshal(wantRaw, &want) != nil {
		return false
	}
	return reflect.DeepEqual(got, want)
}

// checkOwnership is nil when path is missing or holds Watchtower's own
// file, errForeignHookFile otherwise. Anything but a regular file — a
// symlink (dangling too), a FIFO, a folder — is foreign: the open follows
// no symlink and never blocks, and the type is read from the open file.
func checkOwnership(path string) error {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errForeignHookFile, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("%w: %w", errForeignHookFile, err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxHookFileBytes {
		return errForeignHookFile
	}
	// One byte past the cap: a file that grew after the Fstat is still
	// seen as too large, never judged by its first maxHookFileBytes.
	raw, err := io.ReadAll(io.LimitReader(file, maxHookFileBytes+1))
	if err != nil {
		return fmt.Errorf("%w: %w", errForeignHookFile, err)
	}
	if len(raw) > maxHookFileBytes || !ownHookFile(raw) {
		return errForeignHookFile
	}
	return nil
}

// maxHookFileBytes bounds the read of an existing hook file; Watchtower's
// is about 1 KB, so a larger one is foreign.
const maxHookFileBytes = 64 << 10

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
