package journal

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// projectWorkspace merges cols onto d's workspace row in one transaction,
// as Apply does, but without Apply's handback_applying marker: the merge
// may log a projection here, which these tests do not read (the no-echo
// path is Apply's, covered with the marker elsewhere and by the T33 gate).
func projectWorkspace(t *testing.T, d *sql.DB, cols map[string]any) {
	t.Helper()
	tx, err := d.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	require.NoError(t, ProjectCursors(t.Context(), tx, "workspace", 0, cols))
	require.NoError(t, tx.Commit())
}

// #3120: a host whose own workspace writers have not run yet has no
// workspace row. The first shipped Inbox watermark creates it (with the
// statement every workspace writer uses) instead of being dropped by an
// UPDATE that matches nothing; the host's Inbox then resumes from it.
func TestAOHWorkspaceProjectionCreatesTheMissingRow(t *testing.T) {
	d := aohDB(t)
	require.Equal(t, 0, count(t, d, `SELECT COUNT(*) FROM workspace`), "a fresh host has no workspace row")
	mustExec(t, d, `INSERT INTO chat_conversations (id, title, created_at, updated_at) VALUES (1, 't', 1, 1)`)
	mustExec(t, d, `INSERT INTO chat_messages (id, conversation_id, role, text, created_at) VALUES (7, 1, 'user', 'x', 1)`)

	projectWorkspace(t, d, map[string]any{"inbox_last_processed_ts": 200.5})

	require.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM workspace`))
	var ts float64
	var chatFloor int
	require.NoError(t, d.QueryRowContext(t.Context(), `SELECT inbox_last_processed_ts, ideas_chat_floor FROM workspace`).Scan(&ts, &chatFloor))
	assert.InDelta(t, 200.5, ts, 0, "the shipped Inbox watermark landed")
	assert.Equal(t, 7, chatFloor, "the new row's ideas floors start at this host's tops, as every writer's do (IDEA-01)")

	// A later projection merges onto that row: still one row, and the
	// merge keeps the larger watermark.
	projectWorkspace(t, d, map[string]any{"inbox_last_processed_ts": 100.0})
	require.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM workspace`))
	require.NoError(t, d.QueryRowContext(t.Context(), `SELECT inbox_last_processed_ts FROM workspace`).Scan(&ts))
	assert.InDelta(t, 200.5, ts, 0, "a watermark never moves back")
}

// A projection with nothing to merge (every value empty) writes nothing,
// the row included.
func TestAOHEmptyWorkspaceProjectionMakesNoRow(t *testing.T) {
	d := aohDB(t)
	projectWorkspace(t, d, map[string]any{"inbox_last_processed_ts": nil, "compose_last_run_ts": 0.0, "ideas_digest_floor": ""})
	assert.Equal(t, 0, count(t, d, `SELECT COUNT(*) FROM workspace`))
}

// streamDigest adds a stream digest with id to d.
func streamDigest(t *testing.T, d *sql.DB, id int) {
	t.Helper()
	mustExec(t, d, `INSERT INTO stream_digests (id, source, account_id, period_from, period_to) VALUES (?, 'gmail', 1, 'a', 'b')`, id)
}

// The batch that brings the first workspace projection to a host with no
// row also brings the journalled rows the peer has not mined yet, so this
// host's top is past the shipped floor. The new row takes the shipped
// floor, not its top: the rows between stay to be mined (IDEA-01). A
// floor not shipped keeps the top.
func TestAOHWorkspaceProjectionNewRowTakesShippedFloors(t *testing.T) {
	d := aohDB(t)
	for _, id := range []int{40, 50, 60} {
		streamDigest(t, d, id)
	}
	projectWorkspace(t, d, map[string]any{"ideas_stream_digest_floor": json.Number("45"), "inbox_last_processed_ts": json.Number("10")})

	var stream, digest int
	require.NoError(t, d.QueryRowContext(t.Context(), `SELECT ideas_stream_digest_floor, ideas_digest_floor FROM workspace`).Scan(&stream, &digest))
	assert.Equal(t, 45, stream, "the shipped floor, not this host's top (60): 50 and 60 are still to mine")
	assert.Equal(t, 0, digest, "a floor not shipped starts at this host's top (no digest topics here)")
}

// A row a local writer made first (an older install's team row, its
// floors set) stays the only row and keeps its floors: the merge never
// moves one back.
func TestAOHWorkspaceProjectionKeepsTheLocalRow(t *testing.T) {
	d := aohDB(t)
	mustExec(t, d, `INSERT INTO workspace (id, name, ideas_stream_digest_floor) VALUES ('T1', 'acme', 70)`)
	projectWorkspace(t, d, map[string]any{"ideas_stream_digest_floor": 45.0, "inbox_last_processed_ts": 10.0})

	require.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM workspace`))
	var id string
	var floor int
	var ts float64
	require.NoError(t, d.QueryRowContext(t.Context(), `SELECT id, ideas_stream_digest_floor, inbox_last_processed_ts FROM workspace`).Scan(&id, &floor, &ts))
	assert.Equal(t, "T1", id)
	assert.Equal(t, 70, floor, "the larger floor stays")
	assert.InDelta(t, 10.0, ts, 0)
}

// A shipped floor of 0 (the peer's row was made over empty tables and has
// mined nothing yet) is a floor too: the new row starts at 0, not at this
// host's top. The projection is all zeros, as Apply decodes it
// (json.Number): no watermark to merge, yet the row is made for its floors.
func TestAOHWorkspaceProjectionNewRowTakesShippedZeroFloor(t *testing.T) {
	d := aohDB(t)
	streamDigest(t, d, 60)
	zero := json.Number("0")
	projectWorkspace(t, d, map[string]any{
		"ideas_stream_digest_floor": zero, "ideas_digest_floor": zero, "ideas_transcript_floor": zero,
		"inbox_last_processed_ts": zero, "compose_last_run_ts": zero, "digest_fastforward_ts": zero,
	})
	require.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM workspace`), "the row is made for its floors alone")
	assert.Equal(t, 0, count(t, d, `SELECT ideas_stream_digest_floor FROM workspace`), "digest 60 is still to mine")
}

// ideas_transcript_floor is over meeting_transcripts, which never travel
// (AOH-03): a shipped 0 says nothing about this host's meetings, and the
// new row keeps its top, so history stays unmined (IDEA-01).
func TestAOHWorkspaceProjectionNewRowKeepsItsTranscriptFloor(t *testing.T) {
	d := aohDB(t)
	mustExec(t, d, `INSERT INTO meeting_transcripts (id, title, transcript_text) VALUES (60, 'm', 'x')`)
	projectWorkspace(t, d, map[string]any{"ideas_transcript_floor": json.Number("0"), "inbox_last_processed_ts": json.Number("10")})
	assert.Equal(t, 60, count(t, d, `SELECT ideas_transcript_floor FROM workspace`))
}
