package localonly

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness/localserver"
)

func TestCheck_GivesTheGuardsReasons(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(r *rig)
		want   Reason // "" when a call would run
	}{
		"ready":             {func(*rig) {}, ""},
		"not loaded yet":    {func(r *rig) { r.state.ContextTokens = 0 }, ""},
		"context too small": {func(r *rig) { r.state.ContextTokens = 4096 }, ContextTooSmall},
		"model missing":     {func(r *rig) { r.state = localserver.State{Reachable: true} }, ModelMissing},
		"remote server":     {func(r *rig) { r.state = localserver.State{} }, NotThisMac},
		"cloud model":       {func(r *rig) { r.state = localserver.State{Reachable: true, Installed: true} }, NotThisMac},
		"battery":           {func(r *rig) { r.d.OnBattery = func() (bool, error) { return true, nil } }, OnBattery},
		"policy goes first": {func(r *rig) { r.d.Allowed, r.state = func() error { return errors.New("no") }, localserver.State{} }, Policy},
		"battery is allowed": {func(r *rig) {
			r.d.OnBattery, r.setting.LocalOnly.OnBattery = func() (bool, error) { return true, nil }, true
		}, ""},
		"lock folder missing": {func(r *rig) { r.t.Setenv("HOME", filepath.Join(r.t.TempDir(), "missing")) }, LockFileTrouble},
		"no home folder":      {func(r *rig) { r.t.Setenv("HOME", "") }, LockFileTrouble},
		"lock file can't be opened": {func(r *rig) {
			require.NoError(r.t, os.Mkdir(r.lockPath(ownerLockFile), 0o700))
		}, LockFileTrouble},
		"lock held": {func(r *rig) {
			unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
			require.NoError(r.t, err)
			r.t.Cleanup(unlock)
		}, ""},
		"server doesn't answer": {func(r *rig) {
			r.d.CheckLoaded = func(context.Context, string, string) (localserver.State, error) {
				return localserver.State{}, errors.New("refused")
			}
		}, ServerDown},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, config.LocalOnlySlack)
			tc.change(r)
			err := Check(context.Background(), r.setting, r.d)
			assert.NotContains(t, r.checks.all(), "load", "a look at the state never loads the model")
			assert.Empty(t, r.local.tags())
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			var w *Waiting
			require.ErrorAs(t, err, &w)
			assert.Equal(t, tc.want, w.Reason)
		})
	}
}

func TestTest_SendsOneMadeUpPromptAndReportsTheContext(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.local.reply = "OK"
	tokens, err := Test(button(""), r.cfg, r.setting, r.d)
	require.NoError(t, err)
	assert.Equal(t, 64_000, tokens)
	assert.Equal(t, []string{"probe"}, r.local.tags())
	assert.Empty(t, r.cloud.tags())
}

func TestFailureReason(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"passed":               {nil, ""},
		"battery":              {&Waiting{Reason: OnBattery}, "on_battery"},
		"context":              {fmt.Errorf("testing: %w", &Waiting{Reason: ContextTooSmall}), "context_too_small"},
		"no answer in time":    {&ItemError{Kind: TimedOut}, "timed_out"},
		"an answer of no use":  {&ItemError{Kind: BadReply}, ""},
		"stopped by the owner": {context.Canceled, ""},
	} {
		t.Run(name, func(t *testing.T) { assert.Equal(t, tc.want, FailureReason(tc.err)) })
	}
}

func TestTest_NothingIsSentToAServerElsewhere(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.state = localserver.State{}
	_, err := Test(button(""), r.cfg, r.setting, r.d)
	var w *Waiting
	require.ErrorAs(t, err, &w)
	assert.Equal(t, NotThisMac, w.Reason)
	assert.Empty(t, r.local.tags())
}

func TestTest_TooSmallAContextIsReportedWithItsSize(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.state.ContextTokens = 4096
	tokens, err := Test(button(""), r.cfg, r.setting, r.d)
	var w *Waiting
	require.ErrorAs(t, err, &w)
	assert.Equal(t, ContextTooSmall, w.Reason)
	assert.Equal(t, 4096, tokens)
	assert.Empty(t, r.local.tags())
}
