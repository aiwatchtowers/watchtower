package cmd

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func acceptCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	reset := func() {
		watchmanAcceptFlagRepos, watchmanAcceptFlagUndo, watchmanAcceptFlagJSON = nil, false, false
	}
	t.Cleanup(reset)
	out, err := runWatchman(t, append([]string{"accept-unprotected"}, args...)...)
	reset()
	return out, err
}

// Accepting a repository stops its check and its warning on --check and on
// the arm; --undo brings both back.
func TestWatchmanAcceptUnprotected_SilencesUntilUndo(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	asked := 0
	prev := watchmanProtectionRun
	t.Cleanup(func() { watchmanProtectionRun = prev })
	watchmanProtectionRun = func(_ context.Context, _, _ string, args ...string) ([]byte, error) {
		asked++
		if args[len(args)-1] == ".default_branch" {
			return []byte("main\n"), nil
		}
		return []byte(`{"message":"Branch not protected","status":"404"}`), errors.New("exit status 1")
	}
	id := strconv.FormatInt(s1, 10)
	before, out, err := armCLI(t, "arm", "--session", id, "--check", "--json")
	require.NoError(t, err, out)
	require.NotEmpty(t, before.ProtectionWarning)
	require.Len(t, before.ProtectionRepos, 1)

	out, err = acceptCLI(t, "--repo", before.ProtectionRepos[0], "--json")
	require.NoError(t, err, out)
	assert.JSONEq(t, `{"ok":true,"error":""}`, out)
	asked = 0
	for _, args := range [][]string{{"arm", "--session", id, "--check", "--json"}, {"arm", "--session", id, "--json"}} {
		r, out, err := armCLI(t, args...)
		require.NoError(t, err, out)
		assert.Empty(t, r.ProtectionWarning, args)
		assert.Empty(t, r.ProtectionRepos, args)
	}
	assert.Zero(t, asked, "an accepted repository is not asked about")

	out, err = acceptCLI(t, "--repo", before.ProtectionRepos[0], "--undo")
	require.NoError(t, err, out)
	r, out, err := armCLI(t, "arm", "--session", id, "--check", "--json")
	require.NoError(t, err, out)
	assert.Equal(t, before.ProtectionWarning, r.ProtectionWarning)
}

// One path that is no workbench folder writes nothing.
func TestWatchmanAcceptUnprotected_UnknownPathWritesNothing(t *testing.T) {
	wb, _ := watchmanFixture(t)
	s1, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	var path string
	d := openAgentsTestMain(t, &path)
	repo, _, err := d.SessionFolderPath(context.Background(), s1)
	require.NoError(t, err)
	out, err := acceptCLI(t, "--repo", repo, "--repo", "/nowhere", "--json")
	require.Error(t, err)
	assert.Contains(t, out, "not a workbench folder")
	accepted, err := d.ProtectionAcceptedPaths(context.Background())
	require.NoError(t, err)
	assert.Empty(t, accepted)
}

// AGENT-07: an agent never silences the warning.
func TestWatchmanAcceptUnprotected_RefusedUnderAgent(t *testing.T) {
	watchmanFixture(t)
	t.Setenv(agentEnvMarkers[0], "1")
	_, err := acceptCLI(t, "--repo", "/code/app")
	require.Error(t, err)
	assert.Contains(t, err.Error(), agentEnvMarkers[0])
}
