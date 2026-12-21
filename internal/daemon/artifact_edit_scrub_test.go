package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// insertStrandedArtifactEdit is an artifact_edit row its process left in
// executing an hour ago.
func insertStrandedArtifactEdit(t *testing.T, database *db.DB) int64 {
	t.Helper()
	id, err := database.InsertAgentAction(db.AgentAction{Tool: "artifact_edit", ConversationID: 1,
		ArgsJSON: `{"key":"plan","base_version":1,"edits":[{"old_text":"private words","new_text":"b"}]}`})
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE agent_actions SET status = 'executing', created_at = ? WHERE id = ?`,
		time.Now().Add(-time.Hour).UTC().Format("2006-01-02T15:04:05Z"), id)
	require.NoError(t, err)
	return id
}

// insertStaleProposal is a pending proposal past db.ApprovalMaxWait.
func insertStaleProposal(t *testing.T, database *db.DB) int64 {
	t.Helper()
	id, err := database.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{}`})
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE agent_actions SET created_at = ? WHERE id = ?`,
		time.Now().Add(-db.ApprovalMaxWait-time.Hour).UTC().Format("2006-01-02T15:04:05Z"), id)
	require.NoError(t, err)
	return id
}

func storedAction(t *testing.T, database *db.DB, id int64) (args, status string) {
	t.Helper()
	require.NoError(t, database.QueryRow(`SELECT args_json, status FROM agent_actions WHERE id = ?`, id).Scan(&args, &status))
	return args, status
}

const scrubbedEdit = `{"key":"plan","base_version":1,"edit_count":1}`

// A chat's rows live on their own host, so a linked host without the writer
// lease still clears a stranded edit; the stale closes wait for the lease.
func TestArtifactEditScrub_RunsWithoutTheWriterLease(t *testing.T) {
	fl := &fakeLease{}
	c := newAOHCycle(t, writeLinkFile(t, "", true), fl)
	edit, stale := insertStrandedArtifactEdit(t, c.database), insertStaleProposal(t, c.database)

	c.cycle(t, time.Date(2026, 10, 14, 9, 0, 0, 0, time.Local))
	args, status := storedAction(t, c.database, edit)
	assert.JSONEq(t, scrubbedEdit, args)
	assert.Equal(t, "executing", status)
	_, status = storedAction(t, c.database, stale)
	assert.Equal(t, "pending", status, "CloseStaleAgentActions waits for the lease")
	c.assertNothingGatedRan(t, "not held")

	fl.held.Store(true)
	edit = insertStrandedArtifactEdit(t, c.database)
	c.cycle(t, time.Date(2026, 10, 14, 10, 0, 0, 0, time.Local))
	args, status = storedAction(t, c.database, edit)
	assert.JSONEq(t, scrubbedEdit, args)
	assert.Equal(t, "executing", status)
	_, status = storedAction(t, c.database, stale)
	assert.Equal(t, "failed", status, "with the lease both run")
	assert.NotContains(t, c.logs.String(), "private words")
}

// A scrub that fails is logged without the text and the cycle goes on: the
// recordings cleanup, a later phase of the same runSync, still does its work.
func TestArtifactEditScrub_ErrorDoesNotStopTheCycle(t *testing.T) {
	fl := &fakeLease{}
	fl.held.Store(true)
	c := newAOHCycle(t, writeLinkFile(t, "", true), fl)
	edit, stale := insertStrandedArtifactEdit(t, c.database), insertStaleProposal(t, c.database)
	_, err := c.database.Exec(`CREATE TRIGGER refuse_scrub BEFORE UPDATE OF args_json ON agent_actions
		BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)
	recordings := t.TempDir()
	c.d.config.Transcripts.RecordingsDir, c.d.config.Transcripts.AudioRetentionDays = recordings, 30
	audio := filepath.Join(recordings, "old-meeting.m4a")
	require.NoError(t, os.WriteFile(audio, []byte("old audio"), 0o600))
	transcript := insertTranscriptWithAudio(t, c.database, "Old meeting", audio, "2020-01-01T10:00:00Z")

	c.cycle(t, time.Date(2026, 10, 14, 9, 0, 0, 0, time.Local))
	tr, err := c.database.GetMeetingTranscript(transcript)
	require.NoError(t, err)
	assert.False(t, tr.AudioPath.Valid, "the recordings cleanup ran after the failed scrub")
	assert.NoFileExists(t, audio)
	assert.Greater(t, strings.Index(c.logs.String(), "transcript cleanup: processed 1"),
		strings.Index(c.logs.String(), "artifact edit scrub:"), "the cleanup comes after the scrub in the cycle")
	_, status := storedAction(t, c.database, stale)
	assert.Equal(t, "failed", status)
	assert.Contains(t, c.logs.String(), "artifact edit scrub: clearing stranded artifact edits:")
	assert.NotContains(t, c.logs.String(), "private words")

	_, err = c.database.Exec(`DROP TRIGGER refuse_scrub`)
	require.NoError(t, err)
	c.d.phaseArtifactEditScrub()
	args, _ := storedAction(t, c.database, edit)
	assert.JSONEq(t, scrubbedEdit, args, "the next run clears what the failed one left")
}
