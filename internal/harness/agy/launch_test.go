package agy

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/harness/agentsjson"
	"watchtower/internal/sessionagent"
)

const testConversation = "00000000-0000-4000-8000-0000000000a1"

// launchRunner runs the start's real shell command over a stub `agy` that
// prints each argv element in brackets, then what it sees of Watchtower's
// launch variables and the head of PATH.
func launchRunner(t *testing.T) (run func(s sessionagent.Start) string, dir string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "it's here")
	require.NoError(t, os.Mkdir(dir, 0o755))
	bin := filepath.Join(dir, "agy")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\nprintf '[%s]' \"$@\"\nprintf '\\n%s|%s|%s' \"${WATCHTOWER_FIRST_PROMPT-unset}\" \"${WATCHTOWER_CODEX_COMMAND-unset}\" \"${PATH%%:*}\"\n"), 0o755))
	la, err := module{}.CLILaunchArgs(binaryEnv(bin), harness.SessionLaunch{CLI: "/w", WorkbenchID: 7})
	require.NoError(t, err)
	return func(s sessionagent.Start) string {
		t.Helper()
		s.Binary = &la
		c := adapter{}.LaunchCommand(s)
		require.True(t, c.Runs)
		cmd := exec.Command("/bin/sh", "-c", c.Command)
		cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, c.Env...)
		if c.Prompt != nil {
			cmd.Env = append(cmd.Env, sessionagent.FirstPromptEnv+"="+*c.Prompt)
		}
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		return string(out)
	}, dir
}

func binaryEnv(bin string) harness.Env {
	return harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Binary: func() (string, error) { return bin, nil }}}}
}

// agy's row in `agents --json` as a launch reads it: the CLI answers the
// launch (no recipe in the row), the folder's trust is prepared first, and the
// agent can stop at a prompt of its own. Then the argv: the edit mode always,
// the first prompt behind -i with the shared launch's space after it, no model
// of ours.
func TestAgyLaunchRecipe(t *testing.T) {
	rows := agentsjson.Static().Harnesses
	i := slices.IndexFunc(rows, func(r agentsjson.Row) bool { return r.ID == string(ID) })
	require.GreaterOrEqual(t, i, 0)
	raw, err := json.Marshal(rows[i])
	require.NoError(t, err)
	var row map[string]any
	require.NoError(t, json.Unmarshal(raw, &row))
	assert.NotContains(t, row, "launch")
	assert.Equal(t, "", row["launch_pending"])
	assert.Equal(t, "stored_path", row["session"].(map[string]any)["transcript_lookup"])
	c := row["caps"].(map[string]any)
	assert.Equal(t, true, c["launch_via_cli"])
	assert.Equal(t, true, c["prepares_session"])
	assert.NotContains(t, c, "hook_plugin", "the first hook marks the run, not the launch")
	assert.Equal(t, true, c["session"].(map[string]any)["start_prompts"])

	run, dir := launchRunner(t)
	tail := "\nunset|unset|" + dir
	for name, tc := range map[string]struct{ brief, want string }{
		"quotes and dollars": {`fix "$HOME" it's $(id)`, `fix "$HOME" it's $(id)`},
		"newlines":           {"line 1\n\nline 3\n", "line 1\n\nline 3\n"},
		"leading dash":       {"--help me", " --help me"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, "[--mode][accept-edits][-i]["+tc.want+" ]"+tail, run(sessionagent.Start{Prompt: &tc.brief}))
		})
	}
	assert.Equal(t, "[--mode][accept-edits]"+tail, run(sessionagent.Start{}), "no brief, no -i")
}

// A resume is `-r` with the stored id and no prompt.
func TestAgyResumeArgv(t *testing.T) {
	run, dir := launchRunner(t)
	brief := "the first brief"
	want := "[--mode][accept-edits][-r][" + testConversation + "]\nunset|unset|" + dir
	assert.Equal(t, want, run(sessionagent.Start{SessionID: testConversation, Resume: true}))
	assert.Equal(t, want, run(sessionagent.Start{SessionID: testConversation, Resume: true, Prompt: &brief}))
}

func TestAgyLaunchArgsWithoutBinary(t *testing.T) {
	_, err := module{}.CLILaunchArgs(binaryEnv(""), harness.SessionLaunch{})
	assert.ErrorIs(t, err, harness.ErrBinaryNotFound)
	c := adapter{}.LaunchCommand(sessionagent.Start{})
	assert.Equal(t, "exit 127", c.Command)
	assert.False(t, c.Runs)
}

// A launch copies the main folder's trust to the worktree, adds nothing to the
// environment, and takes its entry back once the worktree is gone. The cleanup
// does the same without a launch, and names no removed launch file.
func TestAgyPrepareSessionCopiesTrust(t *testing.T) {
	f := newTrustFixture(t)
	t.Setenv("HOME", filepath.Join(f.root, "home"))
	support, err := config.AppSupportDir()
	require.NoError(t, err)
	f.record = filepath.Join(support, "agy-trust.json")
	f.write(f.main)
	prepare := func(folder, main string) {
		env, err := module{}.PrepareSession(context.Background(), harness.PrepareInput{Folder: folder, MainFolder: main})
		require.NoError(t, err)
		assert.Empty(t, env)
	}
	prepare(f.wt, f.main)
	assert.Equal(t, []string{f.main, f.wt}, f.trusted())
	assert.Equal(t, []trustEntry{{f.wt, f.main}}, f.recorded())

	require.NoError(t, os.RemoveAll(f.wt))
	prepare(f.main, "")
	assert.Equal(t, []string{f.main}, f.trusted(), "a later launch prunes")

	require.NoError(t, os.MkdirAll(f.wt, 0o755))
	prepare(f.wt, f.main)
	require.NoError(t, os.RemoveAll(f.wt))
	paths, err := module{}.CleanupFiles("", nil)
	require.NoError(t, err)
	assert.Empty(t, paths, "a trust entry is no launch file")
	assert.Equal(t, []string{f.main}, f.trusted())
}

// A trust that cannot be copied never refuses the launch: agy asks.
func TestAgyPrepareSessionNeverFails(t *testing.T) {
	f := newTrustFixture(t)
	t.Setenv("HOME", filepath.Join(f.root, "home"))
	require.NoError(t, os.WriteFile(f.settings, []byte("{broken"), 0o600))
	env, err := module{}.PrepareSession(context.Background(), harness.PrepareInput{Folder: f.wt, MainFolder: f.main})
	require.NoError(t, err)
	assert.Empty(t, env)
	assert.Equal(t, "{broken", f.text())
}

// A launch waits for the trust lock once for both of its steps: when it stays
// held, nothing is written even if it is free a moment later, and the launch
// goes on.
func TestAgyPrepareSessionWaitsForTheLockOnce(t *testing.T) {
	f := newTrustFixture(t)
	t.Setenv("HOME", filepath.Join(f.root, "home"))
	support, err := config.AppSupportDir()
	require.NoError(t, err)
	f.record = filepath.Join(support, "agy-trust.json")
	gone := filepath.Join(f.root, "worktrees", "gone")
	f.write(f.main, gone) // an entry to take back, and one to add
	require.NoError(t, os.MkdirAll(support, 0o700))
	require.NoError(t, writeTrustRecord(f.record, []trustEntry{{Path: gone, Main: f.main}}))
	waits, budgets := 0, []time.Duration(nil)
	old := trustLockFile
	t.Cleanup(func() { trustLockFile = old })
	trustLockFile = func(ctx context.Context, path string) (func(), error) {
		waits++
		deadline, _ := ctx.Deadline()
		budgets = append(budgets, time.Until(deadline))
		if waits == 1 {
			return nil, context.DeadlineExceeded
		}
		return old(ctx, path)
	}
	prepare := func() {
		env, err := module{}.PrepareSession(context.Background(), harness.PrepareInput{Folder: f.wt, MainFolder: f.main})
		require.NoError(t, err)
		assert.Empty(t, env)
	}
	prepare()
	assert.Equal(t, 1, waits)
	assert.LessOrEqual(t, budgets[0], trustLockWait)
	assert.Equal(t, settingsText(f.main, gone), f.text())
	assert.Equal(t, []trustEntry{{gone, f.main}}, f.recorded())

	prepare()
	assert.Equal(t, 2, waits, "one lock covers the pruning and the copy")
	assert.Equal(t, settingsText(f.main, f.wt), f.text())
	assert.Equal(t, []trustEntry{{f.wt, f.main}}, f.recorded())
}

// A launch with nothing to copy and nothing recorded takes no lock.
func TestAgyPrepareSessionLocksOnlyWhenThereIsWork(t *testing.T) {
	f := newTrustFixture(t)
	t.Setenv("HOME", filepath.Join(f.root, "home"))
	f.write(f.main)
	old := trustLockFile
	t.Cleanup(func() { trustLockFile = old })
	trustLockFile = func(context.Context, string) (func(), error) {
		t.Error("the lock was taken")
		return nil, context.DeadlineExceeded
	}
	_, err := module{}.PrepareSession(context.Background(), harness.PrepareInput{Folder: f.main})
	require.NoError(t, err)
}
