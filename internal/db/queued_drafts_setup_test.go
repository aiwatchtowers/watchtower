package db

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The Inbox setup keeps the owner's unsaved words in one row of
// chat_queued_drafts under a key no chat has (the Desktop's
// InboxSetupWordsTable). These tests pin that no chat's or account's cleanup
// takes it.

const (
	setupDraftKey  = "inbox_setup.draft"
	setupDraftText = `{"words":"less of #release","important":[{"kind":"person","id":"1:U1"}],"notReally":[]}`
)

func plantSetupDraft(t *testing.T, d *DB) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO chat_queued_drafts (surface_key, text, at) VALUES (?, ?, 1)`, setupDraftKey, setupDraftText)
	require.NoError(t, err)
}

func assertSetupDraft(t *testing.T, d *DB, after string) {
	t.Helper()
	assert.Equal(t, 1, countRows(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ? AND text = ?`,
		setupDraftKey, setupDraftText), "the setup's words after %s", after)
}

// Each cleanup also takes a chat's own draft here, so it did run on the
// table. The merge is covered in internal/workbenchfolders, a cleared goal
// in internal/watchmangoal.
func TestQueuedDraft_SetupRowSurvivesChatCleanups(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	target := insertWorkbenchTargetRow(t, d, wb, "gone")
	plantSetupDraft(t, d)
	goal := plantGoalChat(t, d, target)
	goalDraft := fmt.Sprintf("watchman_goal.%d.%d", target, goal)
	benchDrafts := []string{fmt.Sprintf("owner_ask_explain.%d:5.7", wb), fmt.Sprintf("session_decision_discuss.%d:5.8", wb)}
	for _, key := range benchDrafts {
		_, err := d.Exec(`INSERT INTO chat_queued_drafts (surface_key, text, at) VALUES (?, 'next', 1)`, key)
		require.NoError(t, err)
	}
	left := func(key string) int {
		return countRows(t, d, `SELECT COUNT(*) FROM chat_queued_drafts WHERE surface_key = ?`, key)
	}

	require.NoError(t, d.DeleteTarget(int(target)))
	assert.Zero(t, left(goalDraft), "the target's Watchman draft goes")
	assertSetupDraft(t, d, "a deleted target")

	require.NoError(t, d.DeleteWorkbench(wb))
	for _, key := range benchDrafts {
		assert.Zero(t, left(key), key)
	}
	assertSetupDraft(t, d, "a deleted workbench")
}

// The words are the owner's own: revoked access keeps them, a mark on
// somebody of that account included.
func TestQueuedDraft_SetupRowSurvivesAnAccountPurge(t *testing.T) {
	seeds := map[string]func(*testing.T, *DB){
		"slack": seedSlackIsolation, "google": seedSlackIsolation, "jira": seedTrackerIsolation, "linear": seedTrackerIsolation,
	}
	for source, seed := range seeds {
		t.Run(source, func(t *testing.T) {
			d := openTestDB(t)
			seed(t, d)
			plantSetupDraft(t, d)
			require.Positive(t, drainPurge(t, d, source, 1, 100), "the purge removed the account's rows")
			assertSetupDraft(t, d, "a purge of "+source)
		})
	}
}
