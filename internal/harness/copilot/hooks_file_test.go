package copilot

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness"
)

const fakeWatchtower = "/opt/acme/bin/watch tower"

// homeEnv points the module's home at a temp folder.
func homeEnv(t *testing.T) (harness.Env, string) {
	t.Helper()
	home := t.TempDir()
	return harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Home: func() string { return home }}}}, home
}

func TestCopilotHookFileGolden(t *testing.T) {
	var f hookFile
	require.NoError(t, json.Unmarshal(renderHookFile(fakeWatchtower), &f))
	assert.Equal(t, 1, f.Version)
	// The golden pins each event's command line; the timeout (a number the
	// fixture redaction guard keeps out of testdata) is asserted here.
	checkGolden(t, "hooks_file.golden.json", hookLines(t, fakeWatchtower))
	for event, cmds := range f.Hooks {
		require.Len(t, cmds, 1, event)
		assert.Equal(t, 10, cmds[0].TimeoutSec, event)
		assert.Regexp(t, `^'/opt/acme/bin/watch tower' workbench hook --agent copilot [a-z-]+ \|\| true$`, cmds[0].Bash, event)
	}
}

// A rename that fails part-way keeps the file there was and leaves no temp
// file; the hook folder is created when missing.
func TestCopilotHookFileAtomicWrite(t *testing.T) {
	e, home := homeEnv(t)
	require.NoError(t, Module{}.InstallUser(e, fakeWatchtower))
	path := filepath.Join(home, "hooks", "watchtower.json")
	want := renderHookFile(fakeWatchtower)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(raw))

	orig := renameFile
	t.Cleanup(func() { renameFile = orig })
	renameFile = func(string, string) error { return errors.New("disk full") }
	require.Error(t, Module{}.InstallUser(e, "/opt/acme/bin/moved"))
	renameFile = orig
	raw, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(raw), "the old file is whole")
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temp file left")
}

// Two app processes installing at once: both write the same bytes, the
// last rename wins, the file is never partial.
func TestCopilotHookFileConcurrentInstall(t *testing.T) {
	e, home := homeEnv(t)
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Go(func() { errs[i] = Module{}.InstallUser(e, fakeWatchtower) })
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	dir := filepath.Join(home, "hooks")
	raw, err := os.ReadFile(filepath.Join(dir, "watchtower.json"))
	require.NoError(t, err)
	assert.Equal(t, string(renderHookFile(fakeWatchtower)), string(raw))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

func TestCopilotRemoveHookFile(t *testing.T) {
	e, home := homeEnv(t)
	require.NoError(t, Module{}.RemoveUser(e), "nothing installed is no error")
	require.NoError(t, Module{}.InstallUser(e, fakeWatchtower))
	require.NoError(t, Module{}.RemoveUser(e))
	assert.NoFileExists(t, filepath.Join(home, "hooks", "watchtower.json"))
	require.NoError(t, Module{}.RemoveUser(e), "twice is no error")

	none := harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Home: func() string { return "" }}}}
	assert.ErrorIs(t, Module{}.InstallUser(none, fakeWatchtower), errNoHome)
	assert.ErrorIs(t, Module{}.InstallUser(e, ""), errNoCLI)
	assert.ErrorIs(t, Module{}.RemoveUser(none), errNoHome)
}

// Other tools' hook files in Copilot's hook folder survive install and
// remove byte for byte.
func TestProj04_CopilotHookFileKeepsOtherHookFiles(t *testing.T) {
	e, home := homeEnv(t)
	dir := filepath.Join(home, "hooks")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	other := map[string]string{"acme.json": `{"version":1,"hooks":{}}`, "notes.txt": "example"}
	for n, c := range other {
		require.NoError(t, os.WriteFile(filepath.Join(dir, n), []byte(c), 0o600))
	}
	require.NoError(t, Module{}.InstallUser(e, fakeWatchtower))
	require.NoError(t, Module{}.RemoveUser(e))
	for n, c := range other {
		raw, err := os.ReadFile(filepath.Join(dir, n))
		require.NoError(t, err)
		assert.Equal(t, c, string(raw))
	}
}

// A hooks/watchtower.json Watchtower did not write — another tool's, the
// owner's own, an edited one, or unreadable JSON — survives install and
// remove byte for byte, and both report the collision.
func TestCopilotHookFileForeignFileUntouched(t *testing.T) {
	ours := string(renderHookFile(fakeWatchtower))
	for name, content := range map[string]string{
		"other tool":      `{"version":1,"hooks":{"preToolUse":[{"type":"command","bash":"acme-guard","timeoutSec":5}]}}`,
		"empty hooks":     `{"version":1,"hooks":{}}`,
		"not json":        "example",
		"one line edited": strings.Replace(ours, "session-state || true", "session-state; acme || true", 1),
		"timeout changed": strings.Replace(ours, `"timeoutSec": 10`, `"timeoutSec": 30`, 1),
		"unknown field":   strings.Replace(ours, `"version": 1,`, `"version": 1, "acme": true,`, 1),
		"event removed":   string(mustJSON(t, withoutEvent(t, ours, "agentStop"))),
		"extra command": strings.Replace(ours, `"timeoutSec": 10
      }
    ]`, `"timeoutSec": 10
      },
      {"type": "command", "bash": "acme", "timeoutSec": 5}
    ]`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			require.NotEqual(t, ours, content)
			e, home := homeEnv(t)
			path := filepath.Join(home, "hooks", "watchtower.json")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			assert.ErrorIs(t, Module{}.InstallUser(e, fakeWatchtower), errForeignHookFile)
			assert.ErrorIs(t, Module{}.RemoveUser(e), errForeignHookFile)
			raw, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, content, string(raw))
		})
	}
}

// A file over maxHookFileBytes is foreign even when it starts with
// Watchtower's exact JSON: it is never judged by its first bytes.
func TestCopilotHookFileOversizedUntouched(t *testing.T) {
	e, home := homeEnv(t)
	path := filepath.Join(home, "hooks", "watchtower.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	content := append(renderHookFile(fakeWatchtower), bytes.Repeat([]byte(" "), maxHookFileBytes+1)...)
	require.NoError(t, os.WriteFile(path, content, 0o600))
	assert.ErrorIs(t, Module{}.InstallUser(e, fakeWatchtower), errForeignHookFile)
	assert.ErrorIs(t, Module{}.RemoveUser(e), errForeignHookFile)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, content, got)
}

// A hooks/watchtower.json that is no regular file — a FIFO (the check
// must not block on it), a dangling symlink, a symlink to Watchtower's own
// content, a folder — is foreign: install and remove leave it in place.
func TestCopilotHookFileNonRegularUntouched(t *testing.T) {
	for name, mk := range map[string]func(t *testing.T, path string){
		"fifo": func(t *testing.T, path string) { require.NoError(t, syscall.Mkfifo(path, 0o600)) },
		"dangling symlink": func(t *testing.T, path string) {
			require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "gone.json"), path))
		},
		"symlink to our content": func(t *testing.T, path string) {
			target := filepath.Join(t.TempDir(), "real.json")
			require.NoError(t, os.WriteFile(target, renderHookFile(fakeWatchtower), 0o600))
			require.NoError(t, os.Symlink(target, path))
		},
		"folder": func(t *testing.T, path string) { require.NoError(t, os.Mkdir(path, 0o700)) },
	} {
		t.Run(name, func(t *testing.T) {
			e, home := homeEnv(t)
			path := filepath.Join(home, "hooks", "watchtower.json")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			mk(t, path)
			before, err := os.Lstat(path)
			require.NoError(t, err)
			assert.ErrorIs(t, Module{}.InstallUser(e, fakeWatchtower), errForeignHookFile)
			assert.ErrorIs(t, Module{}.RemoveUser(e), errForeignHookFile)
			after, err := os.Lstat(path)
			require.NoError(t, err)
			assert.Equal(t, before.Mode(), after.Mode())
			if before.Mode()&os.ModeSymlink != 0 {
				a, _ := os.Readlink(path)
				assert.NotEmpty(t, a)
			}
		})
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	out, err := json.MarshalIndent(v, "", "  ")
	require.NoError(t, err)
	return out
}

func withoutEvent(t *testing.T, raw, event string) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &m))
	delete(m["hooks"].(map[string]any), event)
	return m
}

// Watchtower's own file written for another CLI path (the CLI store moved)
// is still Watchtower's: install rewrites it, remove removes it.
func TestCopilotHookFileOwnFileOtherPathReplaced(t *testing.T) {
	e, home := homeEnv(t)
	path := filepath.Join(home, "hooks", "watchtower.json")
	require.NoError(t, Module{}.InstallUser(e, "/opt/acme/old/watchtower"))
	require.NoError(t, Module{}.InstallUser(e, fakeWatchtower))
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(renderHookFile(fakeWatchtower)), string(raw))
	require.NoError(t, Module{}.RemoveUser(e))
	assert.NoFileExists(t, path)
}

// runHookLine runs one rendered command the way Copilot does (bash -c),
// with PATH and HOME isolated so no real copilot or watchtower is reached.
func runHookLine(t *testing.T, line string) (int, string) {
	t.Helper()
	cmd := exec.Command("/bin/bash", "-c", line)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stdin = bytes.NewReader(captureHook(t, "preToolUse.stdin.json"))
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	err := cmd.Wait()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else {
		require.NoError(t, err)
	}
	return code, out.String()
}

func hookLines(t *testing.T, binary string) map[string]string {
	t.Helper()
	var f hookFile
	require.NoError(t, json.Unmarshal(renderHookFile(binary), &f))
	lines := map[string]string{}
	for event, cmds := range f.Hooks {
		lines[event] = cmds[0].Bash
	}
	return lines
}

// The binary the file names is gone (the app moved or was deleted): every
// hook exits 0 with nothing on stdout, so Copilot denies nothing (P3).
func TestCopilotHookCommandAlwaysExitsZero(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "gone", "watchtower")
	for event, line := range hookLines(t, missing) {
		code, out := runHookLine(t, line)
		assert.Equal(t, 0, code, event)
		assert.Empty(t, out, event)
	}
}

// A stale binary that fails (an older build without the agent) allows too.
func TestCopilotHookStaleBinaryPathAllows(t *testing.T) {
	stale := filepath.Join(t.TempDir(), "watchtower")
	require.NoError(t, os.WriteFile(stale, []byte("#!/bin/sh\necho unknown flag >&2\nexit 2\n"), 0o700))
	for event, line := range hookLines(t, stale) {
		code, out := runHookLine(t, line)
		assert.Equal(t, 0, code, event)
		assert.Empty(t, out, event)
	}
}
