package journal

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAOHFlipPrivateAfterSeedDropsOnAOH: a recording turned private after
// its recap and its event's notes shipped is followed by a journalled
// withdrawal: the AOH drops them, the primary keeps them, and the AOH never
// held the recording's chapters (meeting_transcripts is Never). Turned back,
// they ship again. Any writer of the flag fires it (the trigger, not the
// CLI): the Desktop's own write included.
func TestAOHFlipPrivateAfterSeedDropsOnAOH(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	w := testWriter(p)
	s := &fakeSaver{}
	mustExec(t, p, `INSERT INTO meeting_transcripts (id, event_id, title, transcript_text, chapters_json) VALUES (1, 'ev1', 't', 'x', '[{"title":"canary-chapters"}]')`)
	mustExec(t, p, `INSERT INTO meeting_recaps (id, transcript_id, source_text, recap_json) VALUES (1, 1, 's', '{"r":"recap-1"}')`)
	mustExec(t, p, `INSERT INTO meeting_notes (id, event_id, type, text) VALUES (1, 'ev1', 'note', 'note-1')`)
	// Another recording's recap, never touched: it stays on the AOH.
	mustExec(t, p, `INSERT INTO meeting_transcripts (id, event_id, title, transcript_text) VALUES (2, 'ev2', 't', 'x')`)
	mustExec(t, p, `INSERT INTO meeting_recaps (id, transcript_id, source_text, recap_json) VALUES (2, 2, 's', '{"r":"recap-2"}')`)
	applyAll(t, a, atAOH, send(t, w, s))
	require.Equal(t, 2, count(t, a, `SELECT COUNT(*) FROM meeting_recaps`))
	require.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM meeting_notes`))

	mustExec(t, p, `UPDATE meeting_transcripts SET private = 1 WHERE id = 1`)
	bs := send(t, w, s)
	require.NotEmpty(t, bs)
	for _, b := range bs {
		for _, r := range b.Rows {
			assert.Equal(t, "delete", r.Op, "%s ships only its withdrawal", r.Table)
		}
	}
	applyAll(t, a, atAOH, bs)
	assert.Equal(t, `{"r":"recap-2"}`, str(t, a, `SELECT group_concat(recap_json) FROM meeting_recaps`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM meeting_notes`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM meeting_transcripts`), "chapters never reach the AOH")
	assert.NotContains(t, savedText(s), "canary")
	// The primary keeps its rows: the recording is private, not deleted.
	assert.Equal(t, 2, count(t, p, `SELECT COUNT(*) FROM meeting_recaps`))
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM meeting_notes`))

	// Turned back: they ship again.
	mustExec(t, p, `UPDATE meeting_transcripts SET private = 0 WHERE id = 1`)
	applyAll(t, a, atAOH, send(t, w, s))
	assert.Equal(t, 2, count(t, a, `SELECT COUNT(*) FROM meeting_recaps`))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM meeting_notes`))
}

// TestAOHFlipPrivateBeforeShipLogsNothing: a recording turned private
// before its recap ever shipped withdraws nothing (no relay order of the
// row): the journal carries no trace of it (MEETPRIV-02), and the AOH
// never needs a delete for what it never got.
func TestAOHFlipPrivateBeforeShipLogsNothing(t *testing.T) {
	d := journalDB(t)
	mustExec(t, d, `INSERT INTO meeting_transcripts (id, event_id, title, transcript_text) VALUES (1, 'ev1', 't', 'x')`)
	mustExec(t, d, `INSERT INTO meeting_recaps (id, transcript_id, source_text, recap_json) VALUES (1, 1, 's', '{}')`)
	mustExec(t, d, `UPDATE meeting_transcripts SET private = 1 WHERE id = 1`)
	assert.Zero(t, logCount(t, d, "meeting_recaps", "delete"))
	// The flag written while a peer batch applies logs nothing either.
	unlogged(t, d, `UPDATE meeting_transcripts SET private = 0 WHERE id = 1`)
	assert.Equal(t, 1, logCount(t, d, "meeting_recaps", "upsert"))
}

// TestAOHFlipPrivateTwoRecordingsKeepsNotesWithdrawn: an event's notes
// stay withdrawn while any of its recordings is private: both turned
// private, one back before the next Pack, still ships the notes' delete;
// the last one back ships them again.
func TestAOHFlipPrivateTwoRecordingsKeepsNotesWithdrawn(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	w := testWriter(p)
	s := &fakeSaver{}
	mustExec(t, p, `INSERT INTO meeting_transcripts (id, event_id, title, transcript_text) VALUES (1, 'ev1', 't', 'x'), (2, 'ev1', 't', 'y')`)
	mustExec(t, p, `INSERT INTO meeting_notes (id, event_id, type, text) VALUES (1, 'ev1', 'note', 'note-1')`)
	applyAll(t, a, atAOH, send(t, w, s))
	require.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM meeting_notes`))

	mustExec(t, p, `UPDATE meeting_transcripts SET private = 1`)
	mustExec(t, p, `UPDATE meeting_transcripts SET private = 0 WHERE id = 2`)
	applyAll(t, a, atAOH, send(t, w, s))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM meeting_notes`), "recording 1 is still private")

	mustExec(t, p, `UPDATE meeting_transcripts SET private = 0 WHERE id = 1`)
	applyAll(t, a, atAOH, send(t, w, s))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM meeting_notes`))
}

// TestAOHFlipPrivateDuringShipLogsDelete: a recap whose seq a Ship began
// saving (handback_ship_saving) but did not mark yet — a crash between
// the save and the mark — counts as shipped: the flip logs its delete,
// though it has no row order yet.
func TestAOHFlipPrivateDuringShipLogsDelete(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO meeting_transcripts (id, event_id, title, transcript_text) VALUES (1, 'ev1', 't', 'x')`)
	mustExec(t, d, `INSERT INTO meeting_recaps (id, transcript_id, source_text, recap_json) VALUES (1, 1, 's', '{}')`)
	bs, err := w.Pack(t.Context(), 0)
	require.NoError(t, err)
	require.NotEmpty(t, bs)
	mustExec(t, d, `INSERT INTO handback_ship_saving (baseline_id, seq) VALUES ('`+w.BaselineID+`', `+strconv.FormatUint(bs[0].SeqFrom, 10)+`)`)
	require.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_row_order`), "no mark yet")
	mustExec(t, d, `UPDATE meeting_transcripts SET private = 1 WHERE id = 1`)
	assert.Equal(t, 1, logCount(t, d, "meeting_recaps", "delete"))
}

// TestAOHPrivateRecordingAddedWithdrawsNotes: notes already on the AOH go
// when a recording is saved private for their event, or a private
// recording is moved to it (MEETPRIV-03), and come back when the private
// recording moves away or is deleted.
func TestAOHPrivateRecordingAddedWithdrawsNotes(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	w := testWriter(p)
	s := &fakeSaver{}
	mustExec(t, p, `INSERT INTO meeting_notes (id, event_id, type, text) VALUES (1, 'ev1', 'note', 'note-1'), (2, 'ev2', 'note', 'note-2')`)
	applyAll(t, a, atAOH, send(t, w, s))
	require.Equal(t, 2, count(t, a, `SELECT COUNT(*) FROM meeting_notes`))
	notesOf := func(ev string) int {
		return count(t, a, `SELECT COUNT(*) FROM meeting_notes WHERE event_id = '`+ev+`'`)
	}

	mustExec(t, p, `INSERT INTO meeting_transcripts (id, event_id, title, transcript_text, private) VALUES (1, 'ev1', 't', 'x', 1)`)
	applyAll(t, a, atAOH, send(t, w, s))
	assert.Zero(t, notesOf("ev1"), "saved private")
	assert.Equal(t, 1, notesOf("ev2"))

	mustExec(t, p, `UPDATE meeting_transcripts SET event_id = 'ev2' WHERE id = 1`)
	applyAll(t, a, atAOH, send(t, w, s))
	assert.Equal(t, 1, notesOf("ev1"), "the private recording moved away")
	assert.Zero(t, notesOf("ev2"), "the private recording moved in")

	mustExec(t, p, `DELETE FROM meeting_transcripts WHERE id = 1`)
	applyAll(t, a, atAOH, send(t, w, s))
	assert.Equal(t, 1, notesOf("ev2"), "the private recording is gone")
}
