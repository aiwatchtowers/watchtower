package db

import (
	"database/sql"
	"fmt"
)

// MeetingRecap is an AI-generated post-meeting summary. One row per event_id
// (UNIQUE); re-running the recap CLI overwrites the row. EventID is "" once the
// recap is orphaned (its calendar event was deleted, event_id → NULL, see
// 00056); TranscriptID is the durable link back to the meeting_transcripts row
// that keeps such a recap reachable.
type MeetingRecap struct {
	ID           int64
	EventID      string
	TranscriptID sql.NullInt64
	SourceText   string
	RecapJSON    string
	CreatedAt    string
	UpdatedAt    string
}

// recapExecer is the Exec subset of *DB / *sql.Tx, so the recap writes run
// either standalone or inside WriteTranscriptRecap's transaction.
type recapExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// UpsertMeetingRecap inserts a new recap or updates the existing row for the
// given event_id. transcriptID (0 = none) links the recap to its transcript so
// it survives event deletion; 0 unlinks it (a pasted recap belongs to no
// recording). The one exception is a row a PRIVATE recording owns: its link is
// kept whatever the writer passes, so no rewrite strips the ownership that
// hides and deletes that recap (MEETPRIV-02). updated_at is bumped to "now"
// on every call.
func (db *DB) UpsertMeetingRecap(eventID, sourceText, recapJSON string, transcriptID int64) error {
	return upsertMeetingRecap(db, eventID, sourceText, recapJSON, transcriptID)
}

func upsertMeetingRecap(q recapExecer, eventID, sourceText, recapJSON string, transcriptID int64) error {
	var tid any
	if transcriptID > 0 {
		tid = transcriptID
	}
	_, err := q.Exec(`
		INSERT INTO meeting_recaps (event_id, source_text, recap_json, transcript_id)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(event_id) DO UPDATE SET
			source_text   = excluded.source_text,
			recap_json    = excluded.recap_json,
			transcript_id = CASE WHEN EXISTS (
				SELECT 1 FROM meeting_transcripts pt
				WHERE pt.id = meeting_recaps.transcript_id AND pt.private = 1
			) THEN meeting_recaps.transcript_id ELSE excluded.transcript_id END,
			updated_at    = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
	`, eventID, sourceText, recapJSON, tid)
	if err != nil {
		return fmt.Errorf("upserting meeting recap for %s: %w", eventID, err)
	}
	return nil
}

// TranscriptRecapRow is one generated recap bound for a meeting_recaps row
// of transcript TranscriptID (see WriteTranscriptRecap).
type TranscriptRecapRow struct {
	// OwnRecapID > 0 rewrites that row in place (the recording's own row —
	// by id, so it also reaches an orphan whose event_id is NULL; event_id
	// and transcript_id are left as they are). 0 upserts EventID's row,
	// linked to TranscriptID.
	OwnRecapID   int64
	EventID      string
	TranscriptID int64
	SourceText   string
	RecapJSON    string
	// SyncSummary also rewrites the transcript's own summary_json copy (and
	// its summary_updated_at stamp) with the same recap.
	SyncSummary bool
}

// WriteTranscriptRecap writes r's meeting_recaps row and, when
// r.SyncSummary, the transcript's summary_json copy in ONE transaction: the
// Desktop's recap-refresh hint reads the copy's summary_updated_at for such a
// row, so the two must never diverge. Both writes bump their updated_at.
func (db *DB) WriteTranscriptRecap(r TranscriptRecapRow) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := WriteTranscriptRecapTx(tx, r); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing transcript %d recap: %w", r.TranscriptID, err)
	}
	return nil
}

// WriteTranscriptRecapTx is WriteTranscriptRecap in the caller's transaction.
func WriteTranscriptRecapTx(tx *sql.Tx, r TranscriptRecapRow) error {
	if r.OwnRecapID > 0 {
		if _, err := tx.Exec(`
			UPDATE meeting_recaps
			SET source_text = ?, recap_json = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
			WHERE id = ?
		`, r.SourceText, r.RecapJSON, r.OwnRecapID); err != nil {
			return fmt.Errorf("updating meeting recap %d: %w", r.OwnRecapID, err)
		}
	} else if err := upsertMeetingRecap(tx, r.EventID, r.SourceText, r.RecapJSON, r.TranscriptID); err != nil {
		return err
	}
	if r.SyncSummary {
		return setMeetingTranscriptSummary(tx, r.TranscriptID, r.RecapJSON)
	}
	return nil
}

const meetingRecapSelectCols = `SELECT id, event_id, transcript_id, source_text, recap_json, created_at, updated_at FROM meeting_recaps`

// GetMeetingRecap returns the recap for the given event, or (nil, nil) if none.
// It does not skip a recap owned by a private recording, so it serves writers
// and the owner's own CLI only and must never feed a prompt — a reader whose
// output reaches a model uses GetMeetingRecapForAI (MEETPRIV-02).
func (db *DB) GetMeetingRecap(eventID string) (*MeetingRecap, error) {
	return scanMeetingRecapRow(db.QueryRow(meetingRecapSelectCols+` WHERE event_id = ?`, eventID))
}

// RecapNotPrivate is the SQL predicate, over the meeting_recaps alias r, that
// keeps a recap unless the recording owning it (transcript_id) is private
// (MEETPRIV-02). A recap with no owning recording (pasted text) is kept.
// Exported so the knowledge index (internal/kb) filters with the same text.
const RecapNotPrivate = `NOT EXISTS (SELECT 1 FROM meeting_transcripts pt WHERE pt.id = r.transcript_id AND pt.private = 1)`

// ChatNotPrivateMeeting is the SQL predicate, over the chat_conversations
// alias c, that keeps a conversation unless it is the meeting chat of a
// private recording (context_type 'meeting', context_id = the recording id;
// MEETPRIV-02). Exported so the knowledge index filters with the same text.
const ChatNotPrivateMeeting = `NOT (COALESCE(c.context_type, '') = 'meeting' AND EXISTS (SELECT 1 FROM meeting_transcripts pt WHERE pt.id = CAST(c.context_id AS INTEGER) AND pt.private = 1))`

// MeetingChatArtifactKeys lists the knowledge-index keys
// ("chat_artifact:<conversation>:<key>") of the artifacts kept from the
// meeting chat of recording transcriptID — the keys migration 00164's flip
// trigger marks — so kb.DropPrivateRecording can delete them at once.
func (db *DB) MeetingChatArtifactKeys(transcriptID int64) ([]string, error) {
	rows, err := db.Query(`SELECT 'chat_artifact:' || k.conversation_id || ':' || k.artifact_key
		FROM chat_knowledge_artifacts k JOIN chat_conversations c ON c.id = k.conversation_id
		WHERE c.context_type = 'meeting' AND c.context_id = CAST(? AS TEXT)`, transcriptID)
	if err != nil {
		return nil, fmt.Errorf("listing meeting chat artifacts of recording %d: %w", transcriptID, err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, fmt.Errorf("scanning meeting chat artifact key: %w", err)
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// GetMeetingRecapForAI is GetMeetingRecap for a reader whose output reaches a
// model: a recap owned by a private recording reads as none (MEETPRIV-02).
func (db *DB) GetMeetingRecapForAI(eventID string) (*MeetingRecap, error) {
	return scanMeetingRecapRow(db.QueryRow(`SELECT r.id, r.event_id, r.transcript_id, r.source_text, r.recap_json, r.created_at, r.updated_at
		FROM meeting_recaps r WHERE r.event_id = ? AND `+RecapNotPrivate, eventID))
}

// GetMeetingRecapByTranscript returns the recap linked to the given transcript,
// or (nil, nil) if none. This is the path that still resolves an orphaned recap
// (event deleted, event_id NULL) — see 00056.
func (db *DB) GetMeetingRecapByTranscript(transcriptID int64) (*MeetingRecap, error) {
	return scanMeetingRecapRow(db.QueryRow(meetingRecapSelectCols+` WHERE transcript_id = ?`, transcriptID))
}

func scanMeetingRecapRow(row *sql.Row) (*MeetingRecap, error) {
	var r MeetingRecap
	var eventID sql.NullString
	err := row.Scan(&r.ID, &eventID, &r.TranscriptID, &r.SourceText, &r.RecapJSON, &r.CreatedAt, &r.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("loading meeting recap: %w", err)
	}
	r.EventID = eventID.String
	return &r, nil
}

// MeetingNote is a single row in meeting_notes (questions or freeform notes
// attached to a calendar event).
type MeetingNote struct {
	ID        int64
	EventID   string
	Type      string // 'question' | 'note'
	Text      string
	IsChecked bool
	SortOrder int
	TaskID    sql.NullInt64
	CreatedAt string
	UpdatedAt string
}

// GetMeetingNotesForEvent returns all meeting_notes for the event, ordered
// first by type (questions before notes) then by sort_order.
func (db *DB) GetMeetingNotesForEvent(eventID string) ([]MeetingNote, error) {
	rows, err := db.Query(`
		SELECT id, event_id, type, text, is_checked, sort_order, task_id, created_at, updated_at
		FROM meeting_notes WHERE event_id = ?
		ORDER BY type DESC, sort_order ASC
	`, eventID)
	if err != nil {
		return nil, fmt.Errorf("loading meeting notes for %s: %w", eventID, err)
	}
	defer rows.Close()

	var out []MeetingNote
	for rows.Next() {
		var n MeetingNote
		var checked int
		if err := rows.Scan(&n.ID, &n.EventID, &n.Type, &n.Text, &checked, &n.SortOrder, &n.TaskID, &n.CreatedAt, &n.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scanning meeting note: %w", err)
		}
		n.IsChecked = checked != 0
		out = append(out, n)
	}
	return out, rows.Err()
}
