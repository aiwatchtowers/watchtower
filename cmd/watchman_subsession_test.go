package cmd

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func subSessionOf(t *testing.T, wb, parent int64) int64 {
	t.Helper()
	id, _ := armSession(t, wb, "claude", nil, false)
	var path string
	_, err := openAgentsTestMain(t, &path).Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, id)
	require.NoError(t, err)
	return id
}

func coveredInCmd(t *testing.T, id int64) bool {
	t.Helper()
	var path string
	ok, err := openAgentsTestMain(t, &path).WatchmanItemCovered(id, 0)
	require.NoError(t, err)
	return ok
}

// replaceSession is session old replaced by a check-in's restart.
func replaceSession(t *testing.T, wb, old int64, target any) int64 {
	t.Helper()
	fresh, _ := armSession(t, wb, "claude", target, false)
	var path string
	d := openAgentsTestMain(t, &path)
	_, err := d.HandOverCheckinRestart(old, fresh)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE terminal_sessions SET finished_at = '2026-11-01T10:00:00.000Z' WHERE id = ?`, old)
	require.NoError(t, err)
	return fresh
}

func TestSubSession_TakeBackAloneNamesTheParent(t *testing.T) {
	wb, _ := watchmanFixture(t)
	parent, _ := armSession(t, wb, "claude", goalTarget(t, wb), false)
	child := subSessionOf(t, wb, parent)
	_, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(parent, 10))
	require.NoError(t, err, out)
	_, _, err = armCLI(t, "disarm", "--session", strconv.FormatInt(child, 10))
	require.ErrorContains(t, err, fmt.Sprintf("session %d was not handed to Watchman on its own: session %d covers it", child, parent))
	assert.Len(t, armingRows(t), 1)
	assert.Zero(t, countIn(t, `SELECT COUNT(*) FROM watchman_takebacks`))
}

// TestSubSession_TakeBackNamesWhatStays: after the parent's Take back the
// result names a sub-session handed over by itself, and one whose own row
// went says who covers it still.
func TestSubSession_TakeBackNamesWhatStays(t *testing.T) {
	wb, _ := watchmanFixture(t)
	target := goalTarget(t, wb)
	parent, _ := armSession(t, wb, "claude", target, false)
	own, _ := armSession(t, wb, "claude", target, false)
	var path string
	_, err := openAgentsTestMain(t, &path).Exec(`UPDATE terminal_sessions SET parent_session_id = ? WHERE id = ?`, parent, own)
	require.NoError(t, err)
	for _, id := range []int64{parent, own} {
		_, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(id, 10))
		require.NoError(t, err, out)
	}
	_, out, err := armCLI(t, "disarm", "--session", strconv.FormatInt(own, 10))
	require.NoError(t, err, out)
	assert.Contains(t, out, fmt.Sprintf("Watchman still decides in session %d: session %d covers it.", own, parent))
	_, out, err = armCLI(t, "arm", "--undo-take-back", "--session", strconv.FormatInt(own, 10))
	require.NoError(t, err, out)
	assert.NotContains(t, out, "Back with Watchman too")

	_, out, err = armCLI(t, "disarm", "--session", strconv.FormatInt(parent, 10))
	require.NoError(t, err, out)
	assert.Contains(t, out, fmt.Sprintf("Taken back. Watchman still has: session %d.", own))
	assert.NotContains(t, out, "Released with it")
}

func TestSubSession_TakeBackOfReplacementReleasesTheOldOne(t *testing.T) {
	wb, _ := watchmanFixture(t)
	target := goalTarget(t, wb)
	old, _ := armSession(t, wb, "claude", target, false)
	child := subSessionOf(t, wb, old)
	_, out, err := armCLI(t, "arm", "--session", strconv.FormatInt(old, 10))
	require.NoError(t, err, out)
	fresh := replaceSession(t, wb, old, target)
	require.True(t, coveredInCmd(t, child))
	id := strconv.FormatInt(fresh, 10)

	_, out, err = armCLI(t, "disarm", "--session", id)
	require.NoError(t, err, out)
	assert.Contains(t, out, fmt.Sprintf("Taken back: Watchman has nothing now.\nReleased with it: session %d\n", old))
	assert.False(t, coveredInCmd(t, child))

	_, out, err = armCLI(t, "arm", "--undo-take-back", "--session", id)
	require.NoError(t, err, out)
	assert.Contains(t, out, fmt.Sprintf("Back with Watchman too: session %d\n", old))
	assert.True(t, coveredInCmd(t, child))

	_, out, err = armCLI(t, "disarm", "--session", id, "--json")
	require.NoError(t, err, out)
	assert.Contains(t, out, `"released"`)
	r, out, err := armCLI(t, "arm", "--undo-take-back", "--session", id, "--json")
	require.NoError(t, err, out)
	assert.Equal(t, []int64{old}, r.Restored)

	// The target's Take back releases the replaced ones of its sessions; the
	// new session's own hand-over stays and is named.
	_, out, err = armCLI(t, "arm", "--target", strconv.FormatInt(target, 10))
	require.NoError(t, err, out)
	_, out, err = armCLI(t, "disarm", "--target", strconv.FormatInt(target, 10))
	require.NoError(t, err, out)
	assert.Contains(t, out, fmt.Sprintf("Watchman still has: session %d.\nReleased with it: session %d\n", fresh, old))
	assert.False(t, coveredInCmd(t, child))
}
