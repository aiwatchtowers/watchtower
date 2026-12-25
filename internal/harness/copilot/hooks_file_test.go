package copilot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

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

// shippedHookFiles is every hook file a release wrote, for the binary
// /opt/acme/bin/watchtower, as compact JSON. Only ever add to it.
var shippedHookFiles = []string{
	`{"version":1,"hooks":{"Notification":[{"type":"command","bash":"'/opt/acme/bin/watchtower' workbench hook --agent copilot session-state || true","timeoutSec":10}],"PermissionRequest":[{"type":"command","bash":"'/opt/acme/bin/watchtower' workbench hook --agent copilot session-state || true","timeoutSec":10}],"agentStop":[{"type":"command","bash":"'/opt/acme/bin/watchtower' workbench hook --agent copilot ask-guard-stop || true","timeoutSec":10}],"postToolUse":[{"type":"command","bash":"'/opt/acme/bin/watchtower' workbench hook --agent copilot session-state || true","timeoutSec":10}],"preToolUse":[{"type":"command","bash":"'/opt/acme/bin/watchtower' workbench hook --agent copilot watchman-guard || true","timeoutSec":10}],"sessionStart":[{"type":"command","bash":"'/opt/acme/bin/watchtower' workbench hook --agent copilot brief || true","timeoutSec":10}],"userPromptSubmitted":[{"type":"command","bash":"'/opt/acme/bin/watchtower' workbench hook --agent copilot session-state || true","timeoutSec":10}]}}`,
}

// Every shape a release wrote is Watchtower's own, today's included. When
// this fails after a change to the file: add the new shape above and the
// old one to earlierHookFiles, so an upgrade replaces its own older file.
func TestCopilotHookFileEveryShippedShapeIsOurs(t *testing.T) {
	var now bytes.Buffer
	require.NoError(t, json.Compact(&now, renderHookFile("/opt/acme/bin/watchtower")))
	assert.Contains(t, shippedHookFiles, now.String())
	assert.Len(t, shippedHookFiles, len(earlierHookFiles)+1)
	for _, raw := range shippedHookFiles {
		_, _, ok := ownHookFile([]byte(raw))
		assert.True(t, ok, raw)
	}
}

// earlierShape makes a file with only its first hook an earlier release's.
func earlierShape(t *testing.T) (raw []byte) {
	t.Helper()
	shape := func(quoted string) hookFile {
		f := hookFileFor(quoted)
		f.Hooks = map[string][]hookCommand{"sessionStart": f.Hooks["sessionStart"]}
		return f
	}
	prev := earlierHookFiles
	earlierHookFiles = append(prev[:len(prev):len(prev)], shape)
	t.Cleanup(func() { earlierHookFiles = prev })
	return mustJSON(t, shape("'/opt/acme/old/watchtower'"))
}

// An upgraded install replaces and removes its own older file.
func TestCopilotHookFileUpgradesItsEarlierShape(t *testing.T) {
	old := earlierShape(t)
	for _, remove := range []bool{false, true} {
		e, path := hookFileWith(t, old)
		if remove {
			require.NoError(t, Module{}.RemoveUser(e))
			assert.NoFileExists(t, path)
			continue
		}
		require.ErrorIs(t, Module{}.UserHooksInstalled(e), errOldHookFile)
		require.NoError(t, Module{}.InstallUser(e, fakeWatchtower))
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, string(renderHookFile(fakeWatchtower)), string(raw))
	}
}

// hookFileWith is a home whose hooks/watchtower.json holds content (none
// for nil).
func hookFileWith(t *testing.T, content []byte) (harness.Env, string) {
	t.Helper()
	e, home := homeEnv(t)
	path := filepath.Join(home, "hooks", "watchtower.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	if content != nil {
		require.NoError(t, os.WriteFile(path, content, 0o600))
	}
	return e, path
}

// A file that already holds the right bytes is not written again.
func TestCopilotHookFileUnchangedIsNotWritten(t *testing.T) {
	e, path := hookFileWith(t, renderHookFile(fakeWatchtower))
	before, err := os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, Module{}.InstallUser(e, fakeWatchtower))
	after, err := os.Stat(path)
	require.NoError(t, err)
	assert.True(t, os.SameFile(before, after), "the same file, not a replacement")
}

// A file another tool writes between InstallUser's look and its write wins,
// where there was none and where there was Watchtower's own.
func TestCopilotHookFileForeignFileWinsTheRace(t *testing.T) {
	for name, content := range map[string][]byte{"absent": nil, "ours": renderHookFile("/opt/acme/old/watchtower")} {
		t.Run(name, func(t *testing.T) {
			e, path := hookFileWith(t, content)
			prev := beforeHookFilePublish
			t.Cleanup(func() { beforeHookFilePublish = prev })
			beforeHookFilePublish = func() { require.NoError(t, os.WriteFile(path, []byte(`{"mine":true}`), 0o600)) }
			require.ErrorIs(t, Module{}.InstallUser(e, fakeWatchtower), errForeignHookFile)
			raw, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.JSONEq(t, `{"mine":true}`, string(raw))
			entries, err := os.ReadDir(filepath.Dir(path))
			require.NoError(t, err)
			assert.Len(t, entries, 1, "no temp file left")
		})
	}
}

// A file that comes and goes while it is installed ends the install with an
// error, never a loop.
func TestCopilotHookFileBusy(t *testing.T) {
	e, path := hookFileWith(t, nil)
	prevHook, prevLink := beforeHookFilePublish, linkFile
	t.Cleanup(func() { beforeHookFilePublish, linkFile = prevHook, prevLink })
	looks := 0
	beforeHookFilePublish = func() { looks++; require.NoError(t, os.WriteFile(path, []byte("{}"), 0o600)) }
	linkFile = func(from, to string) error { defer os.Remove(path); return prevLink(from, to) }
	require.ErrorIs(t, Module{}.InstallUser(e, fakeWatchtower), errHookFileBusy)
	assert.Equal(t, 3, looks)
}

// A home that goes while its hook file is installed is not made again, one
// the install made itself included.
func TestCopilotHookFileHomeGoneMeanwhile(t *testing.T) {
	for name, launch := range map[string]*harness.LaunchHome{
		"chosen": {Chosen: true, LoginKnown: true}, "not a launch": nil,
	} {
		for _, old := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, old file %v", name, old), func(t *testing.T) {
				home := ownHomes(t)
				setLoginHome(t, "", true)
				require.NoError(t, os.MkdirAll(home, 0o700))
				e := harness.Env{LaunchHome: launch}
				if launch != nil {
					launch.Dir = home
				}
				if old {
					require.NoError(t, Module{}.InstallUser(e, "/opt/acme/old/watchtower"))
				}
				prev := beforeHookFilePublish
				t.Cleanup(func() { beforeHookFilePublish = prev })
				beforeHookFilePublish = func() { require.NoError(t, os.RemoveAll(home)) }
				require.ErrorIs(t, Module{}.InstallUser(e, fakeWatchtower), errHomeMissing)
				assert.NoDirExists(t, home)
			})
		}
	}
}

// A folder of launch files that cannot be read is an error of the removal,
// which cleans the home in use all the same; a missing one is none.
func TestCopilotRemoveUserUnreadableRecords(t *testing.T) {
	e, path := hookFileWith(t, nil)
	require.NoError(t, Module{}.InstallUser(e, fakeWatchtower))
	e.LaunchDir = filepath.Join(t.TempDir(), "launch")
	require.NoError(t, os.WriteFile(e.LaunchDir, nil, 0o600)) // no folder
	require.ErrorContains(t, Module{}.RemoveUser(e), "reading the launch files")
	assert.NoFileExists(t, path)
	require.NoError(t, os.Remove(e.LaunchDir))
	require.NoError(t, Module{}.RemoveUser(e))
}

// The hooks are in place only when the file is there, ours, today's, and
// names a CLI that can run.
func TestCopilotUserHooksInstalled(t *testing.T) {
	cli := filepath.Join(t.TempDir(), "it's here", "watchtower")
	require.NoError(t, os.MkdirAll(filepath.Dir(cli), 0o700))
	require.NoError(t, os.WriteFile(cli, []byte("#!/bin/sh\n"), 0o700))
	e, path := hookFileWith(t, nil)
	require.ErrorIs(t, Module{}.UserHooksInstalled(e), errNoHookFile)
	require.NoError(t, Module{}.InstallUser(e, cli))
	require.NoError(t, Module{}.UserHooksInstalled(e))
	require.NoError(t, os.Chmod(cli, 0o600))
	require.ErrorIs(t, Module{}.UserHooksInstalled(e), errHookCLIGone)
	require.NoError(t, os.WriteFile(path, []byte("{}"), 0o600))
	require.ErrorIs(t, Module{}.UserHooksInstalled(e), errForeignHookFile)
}

// An install or a removal takes the temp files a killed install left, once
// old, and nothing else in Copilot's folder.
func TestCopilotHookFileStaleTemps(t *testing.T) {
	for name, act := range map[string]func(harness.Env) error{
		"install": func(e harness.Env) error { return Module{}.InstallUser(e, fakeWatchtower) },
		"remove":  Module{}.RemoveUser,
	} {
		t.Run(name, func(t *testing.T) {
			e, home := homeEnv(t)
			dir, old := filepath.Join(home, "hooks"), time.Now().Add(-2*staleTempAge)
			require.NoError(t, os.MkdirAll(dir, 0o700))
			add := func(name string, at time.Time) string {
				p := filepath.Join(dir, name)
				require.NoError(t, os.WriteFile(p, nil, 0o600))
				require.NoError(t, os.Chtimes(p, at, at))
				return p
			}
			stale := add(".watchtower.json.123.tmp", old)
			keep := []string{
				add(".watchtower.json.456.tmp", time.Now()),
				add(".watchtower.json.mine.tmp", old),
				add(".watchtower.json.123.tmp.bak", old),
				add(".watchtower.json..tmp", old),
				add("x.watchtower.json.123.tmp", old),
				add(".other.json.123.tmp", old),
			}
			folder := filepath.Join(dir, ".watchtower.json.789.tmp")
			require.NoError(t, os.Mkdir(folder, 0o700))
			require.NoError(t, os.Chtimes(folder, old, old))
			require.NoError(t, act(e))
			assert.NoFileExists(t, stale)
			assert.DirExists(t, folder)
			for _, p := range keep {
				assert.FileExists(t, p)
			}
		})
	}
	// The name looked for is the one a write really uses.
	orig := linkFile
	t.Cleanup(func() { linkFile = orig })
	var tmp string
	linkFile = func(from, to string) error { tmp = filepath.Base(from); return orig(from, to) }
	e, _ := homeEnv(t)
	require.NoError(t, Module{}.InstallUser(e, fakeWatchtower))
	assert.Regexp(t, hookTempRe, tmp)
}
