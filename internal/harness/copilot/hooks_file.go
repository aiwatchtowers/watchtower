package copilot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"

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

// hookFilePath is Watchtower's hook file under the Copilot home a launch
// uses (e.LaunchHome, else launchHomeOf), "" when the home is unknown. Asked
// about a session (e.Session), it is the file in that session's own home:
// the one its last launch recorded.
func hookFilePath(e harness.Env) string {
	home := ""
	if o, ok := e.Overrides[ID]; !ok || o.Home == nil {
		home = recordedHome(e.LaunchDir, e.Session)
	}
	if home == "" {
		home = launchHomeOf(e).Dir
	}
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
	errForeignHookFile = fmt.Errorf("copilot: hooks/watchtower.json %w; "+
		"move it aside to let Watchtower install its hooks", harness.ErrHooksForeign)
	errNoHookFile  = errors.New("copilot: hooks/watchtower.json is missing")
	errOldHookFile = errors.New("copilot: hooks/watchtower.json is an earlier Watchtower's")
	errHookCLIGone = errors.New("copilot: the watchtower CLI hooks/watchtower.json runs is not there")
	// errHomeMissing: a launch's home is not there, and it is not one the
	// launch may create (InstallUser).
	errHomeMissing = errors.New("copilot: the session's Copilot folder is missing (a disk not mounted, or a folder not made yet)")
	// errHookFileBusy: the file kept appearing and going while it was
	// installed.
	errHookFileBusy = errors.New("copilot: hooks/watchtower.json keeps changing; not installed")
)

// earlierHookFiles are the shapes earlier releases wrote, built from the
// quoted binary path as hookFileFor is. The rule for a change to
// copilotEventMap or to the command: the shape it replaces is added here,
// and its text stays in the test's shippedHookFiles with the new one beside
// it; otherwise an upgrade reads its own older file as foreign and
// never updates it (TestCopilotHookFileEveryShippedShapeIsOurs fails until
// both are done). There is no marker field in the file: whether Copilot
// accepts an unknown field is not established, and a marker would also
// claim a file the owner edited.
var earlierHookFiles []func(quoted string) hookFile

// ownHookFile reports whether raw is a hook file Watchtower wrote: as JSON
// it equals a generated file — every event, field, type and timeout — with
// only the binary path free (read from the sessionStart command, returned
// as quoted there). Any edit, an extra field or command included, makes it
// someone else's. current is false for an earlier release's shape.
func ownHookFile(raw []byte) (quoted string, current, ok bool) {
	var got any
	if json.Unmarshal(raw, &got) != nil {
		return "", false, false
	}
	var f hookFile
	if json.Unmarshal(raw, &f) != nil || len(f.Hooks["sessionStart"]) == 0 {
		return "", false, false
	}
	quoted, _, ok = strings.Cut(f.Hooks["sessionStart"][0].Bash, hookCommandInfix)
	if !ok || quoted == "" {
		return "", false, false
	}
	if sameJSON(got, hookFileFor(quoted)) {
		return quoted, true, true
	}
	for _, shape := range earlierHookFiles {
		if sameJSON(got, shape(quoted)) {
			return quoted, false, true
		}
	}
	return "", false, false
}

// sameJSON reports that f marshals to the JSON value got.
func sameJSON(got any, f hookFile) bool {
	raw, err := json.Marshal(f)
	if err != nil {
		return false
	}
	var want any
	return json.Unmarshal(raw, &want) == nil && reflect.DeepEqual(got, want)
}

// readOwnHookFile is the bytes of Watchtower's own file at path, nil when
// there is none, and errForeignHookFile for anything else. Anything but a
// regular file — a symlink (dangling too), a FIFO, a folder — is foreign
// (readRegular).
func readOwnHookFile(path string) ([]byte, error) {
	raw, err := readRegular(path, maxHookFileBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errForeignHookFile, err)
	}
	if _, _, ok := ownHookFile(raw); !ok {
		return nil, errForeignHookFile
	}
	return raw, nil
}

// maxHookFileBytes bounds the read of an existing hook file; Watchtower's
// is about 1 KB, so a larger one is foreign.
const maxHookFileBytes = 64 << 10

// Test seams of InstallUser: beforeHookFilePublish runs between its read of
// the file and its write.
var (
	beforeHookFilePublish = func() {}
	linkFile              = os.Link
)

// InstallUser writes Watchtower's hook file running cli, the stable CLI
// path the caller passes; the other files in the hook folder are never
// touched. A file that already holds these bytes is left alone. A missing
// one is published with a hard link, which fails when any file is there: a
// file another tool put in meanwhile wins, and is read and judged like one
// that was there before. Only Watchtower's own file (an earlier release's,
// or one naming another CLI path) is replaced, by a rename after a second
// look at it; a foreign file is left as it is and reported. Writers: every
// Watchtower process passes the same stable path, so two installs at once
// write the same bytes and either may win. What remains: another tool
// replacing Watchtower's own file between that second look and the rename
// loses its file (no system call renames over one known file only).
//
// A launch (e.LaunchHome) creates its home only when it is ~/.copilot and
// certain. A chosen or recorded one that is missing may be a disk not
// mounted: an empty folder in its place would read as "no such session" at
// the next launch. Copilot makes a new one itself.
func (Module) InstallUser(e harness.Env, cli string) error {
	path := hookFilePath(e)
	if path == "" {
		return errNoHome
	}
	if cli == "" {
		return errNoCLI
	}
	mkdir := os.MkdirAll
	if h := e.LaunchHome; h != nil && (h.Chosen || !h.LoginKnown) {
		mkdir = os.Mkdir // no look first: it fails without the home
	}
	if err := mkdir(filepath.Dir(path), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return hookFolderError(err)
	}
	removeStaleHookTemps(filepath.Dir(path))
	want := renderHookFile(cli)
	for range 3 {
		have, err := readOwnHookFile(path)
		if err != nil {
			return err
		}
		if bytes.Equal(have, want) {
			return nil
		}
		beforeHookFilePublish()
		if have != nil {
			return hookFolderError(publish(path, want, func(tmp, path string) error {
				if _, err := readOwnHookFile(path); err != nil {
					return err
				}
				return renameFile(tmp, path)
			}))
		}
		if err = publish(path, want, linkFile); !errors.Is(err, fs.ErrExist) {
			return hookFolderError(err)
		}
	}
	return errHookFileBusy
}

// hookFolderError is err, errHomeMissing when the folder is not there: at
// the start, or gone since. It is not made a second time.
func hookFolderError(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return errHomeMissing
	}
	return err
}

// hookTempRe is a temp file publish made beside the hook file: os.CreateTemp
// puts digits for its "*".
var hookTempRe = regexp.MustCompile(`^` + regexp.QuoteMeta(tempPrefix+hookFileName) + `\.[0-9]+` + regexp.QuoteMeta(tempSuffix) + `$`)

// removeStaleHookTemps removes the temp files a killed InstallUser left in
// the hook folder dir: regular files of exactly that name, older than
// staleTempAge (a younger one may be another process's write). The folder is
// Copilot's: a failure is left for the next install, the hooks work without.
func removeStaleHookTemps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !hookTempRe.MatchString(e.Name()) {
			continue
		}
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) > staleTempAge {
			_ = removeFile(filepath.Join(dir, e.Name()))
		}
	}
}

// RemoveUser removes Watchtower's hook file only, and its stale temp files,
// from the home a launch would use now and from each one the launch files in
// e.LaunchDir record. A missing file is no error, a foreign one stays and is
// reported.
func (Module) RemoveUser(e harness.Env) error {
	path := hookFilePath(e)
	if path == "" {
		return errNoHome
	}
	paths := []string{path}
	homes, err := recordedHomes(e.LaunchDir)
	for _, home := range homes {
		if p := filepath.Join(home, "hooks", hookFileName); p != path {
			paths = append(paths, p)
		}
	}
	errs := []error{err}
	for _, path := range paths {
		removeStaleHookTemps(filepath.Dir(path))
		if _, err := readOwnHookFile(path); err != nil {
			errs = append(errs, err)
			continue
		}
		errs = append(errs, removeFile(path))
	}
	return errors.Join(errs...)
}

// UserHooksInstalled is nil when Watchtower's hook file is in place as this
// version writes it and the CLI it runs can run; else what is wrong. It
// says nothing about a session already running: Copilot reads its hooks
// when it starts.
func (Module) UserHooksInstalled(e harness.Env) error {
	path := hookFilePath(e)
	if path == "" {
		return errNoHome
	}
	raw, err := readOwnHookFile(path)
	if err != nil {
		return err
	}
	if raw == nil {
		return errNoHookFile
	}
	quoted, current, _ := ownHookFile(raw)
	if !current {
		return errOldHookFile
	}
	if !runnable(shellUnquote(quoted)) {
		return errHookCLIGone
	}
	return nil
}

// shellUnquote undoes sessionagent.ShellQuote.
func shellUnquote(v string) string {
	return strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(v, "'"), "'"), `'\''`, "'")
}

// CommitCoAuthorEmail implements harness.CommitCoAuthor. The CLI adds
// "Co-authored-by: Copilot <…>" to the commits it creates (its changelog,
// setting include_coauthor); the address is the one in public commits of
// GitHub's own repositories, not in a capture of ours. An owner who turns
// the setting off leaves nothing to tell the commit by.
func (Module) CommitCoAuthorEmail() string {
	return "223556219+Copilot@users.noreply.github.com" // leak-check:allow (the public GitHub account of Copilot)
}

// HookConfigPaths is none: Copilot's hooks are user-level, none in the folder.
func (Module) HookConfigPaths(string) []string { return nil }

var (
	_ harness.WorkbenchSetup = Module{}
	_ harness.UserHooks      = Module{}
	_ harness.CommitCoAuthor = Module{}
)
