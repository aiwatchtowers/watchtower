package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Idea is one row in the ideas registry — a durable, dedupable idea,
// decision, or note mined from Slack digests, meeting transcripts, Gmail,
// or Jira, plus owner-authored ones from chat. Distinct from a Target: an
// idea only becomes a target when the owner converts it.
type Idea struct {
	ID                int64
	Kind              string
	Title             string
	Essence           string
	Status            string
	Source            string
	SnoozeUntil       string
	NeedsReview       bool
	ReviewReason      string
	SimilarToID       sql.NullInt64
	MergedIntoID      sql.NullInt64
	SupersededByID    sql.NullInt64
	ConvertedTargetID sql.NullInt64
	OwnerRating       int
	RatingComment     string
	LastMentionAt     string
	CreatedAt         string
	UpdatedAt         string
	// ChatBorn marks an idea first proposed from chat material: until the
	// owner approves it, knowledge readers skip it (KnowledgeVisibleIdeaCond).
	ChatBorn bool
}

// IdeaMention is a single sighting of an idea across sources — an idea
// accumulates one row per mention instead of being overwritten.
type IdeaMention struct {
	ID        int64
	IdeaID    int64
	Source    string
	Ref       string
	Quote     string
	Author    string
	SaidAt    string
	CreatedAt string
}

// IdeaFilter narrows ListIdeas. Zero values are unfiltered; Limit defaults
// to 200 when zero.
type IdeaFilter struct {
	Kind   string
	Status string
	Query  string
	Limit  int
}

const ideaSelectCols = `id, kind, title, essence, status, source, snooze_until,
	needs_review, review_reason, similar_to_id, merged_into_id, superseded_by_id,
	converted_target_id, owner_rating, rating_comment, last_mention_at, created_at, updated_at, chat_born`

func scanIdea(row interface{ Scan(...any) error }) (*Idea, error) {
	var idea Idea
	var needsReview, chatBorn int
	if err := row.Scan(
		&idea.ID, &idea.Kind, &idea.Title, &idea.Essence, &idea.Status, &idea.Source, &idea.SnoozeUntil,
		&needsReview, &idea.ReviewReason, &idea.SimilarToID, &idea.MergedIntoID, &idea.SupersededByID,
		&idea.ConvertedTargetID, &idea.OwnerRating, &idea.RatingComment, &idea.LastMentionAt, &idea.CreatedAt, &idea.UpdatedAt,
		&chatBorn,
	); err != nil {
		return nil, err
	}
	idea.NeedsReview = needsReview != 0
	idea.ChatBorn = chatBorn != 0
	return &idea, nil
}

// CreateManualIdea inserts an owner-authored idea/note (status='active',
// source='owner') plus its owner mention, in one transaction. The Go twin of
// Swift IdeaQueries.createManual.
func (db *DB) CreateManualIdea(kind, title, essence string) (int64, error) {
	var id int64
	err := db.WithTx(func(tx *sql.Tx) error {
		var err error
		id, err = db.CreateManualIdeaTx(tx, kind, title, essence, time.Now())
		return err
	})
	return id, err
}

// CreateIdeaTx inserts a new idea and returns its ID.
func (db *DB) CreateIdeaTx(tx *sql.Tx, idea Idea) (int64, error) { return createIdeaTx(tx, idea) }

// createIdeaTx is CreateIdeaTx for callers holding only a tx (the always-on
// host's owner actions); it writes through tx alone.
func createIdeaTx(tx *sql.Tx, idea Idea) (int64, error) {
	if idea.Status == "" {
		idea.Status = "proposed"
	}
	if idea.Source == "" {
		idea.Source = "mined"
	}
	now := "strftime('%Y-%m-%dT%H:%M:%SZ', 'now')"
	res, err := tx.Exec(`INSERT INTO ideas (kind, title, essence, status, source, snooze_until,
			needs_review, review_reason, similar_to_id, merged_into_id, superseded_by_id,
			converted_target_id, owner_rating, rating_comment, last_mention_at, chat_born, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, `+now+`, `+now+`)`,
		idea.Kind, idea.Title, idea.Essence, idea.Status, idea.Source, idea.SnoozeUntil,
		boolToInt(idea.NeedsReview), idea.ReviewReason, idea.SimilarToID, idea.MergedIntoID, idea.SupersededByID,
		idea.ConvertedTargetID, idea.OwnerRating, idea.RatingComment, idea.LastMentionAt, boolToInt(idea.ChatBorn),
	)
	if err != nil {
		return 0, fmt.Errorf("creating idea: %w", err)
	}
	return res.LastInsertId()
}

// InsertIdeaMentionTx records a mention and bumps the parent idea's
// last_mention_at/updated_at to the mention's said_at.
func (db *DB) InsertIdeaMentionTx(tx *sql.Tx, m IdeaMention) error { return insertIdeaMentionTx(tx, m) }

func insertIdeaMentionTx(tx *sql.Tx, m IdeaMention) error {
	_, err := tx.Exec(`INSERT INTO idea_mentions (idea_id, source, ref, quote, author, said_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		m.IdeaID, m.Source, m.Ref, m.Quote, m.Author, m.SaidAt)
	if err != nil {
		return fmt.Errorf("inserting idea mention: %w", err)
	}
	_, err = tx.Exec(`UPDATE ideas SET last_mention_at = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ?`,
		m.SaidAt, m.IdeaID)
	if err != nil {
		return fmt.Errorf("bumping idea last_mention_at: %w", err)
	}
	return nil
}

// IdeaMentionRefsKnownTx looks up which of the given refs already have a
// mention recorded under source, returning a ref -> owning idea_id map for
// the ones found (a ref absent from the result is genuinely new). Backed by
// idx_idea_mentions_ref (migration 00051). Empty refs short-circuits to an
// empty map without touching the database — the ref-level dedup check
// applyConsolidateOps runs before every insert (IDEA-05).
func (db *DB) IdeaMentionRefsKnownTx(tx *sql.Tx, source string, refs []string) (map[string]int64, error) {
	out := make(map[string]int64, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(refs))
	args := make([]any, 0, len(refs)+1)
	args = append(args, source)
	for i, ref := range refs {
		placeholders[i] = "?"
		args = append(args, ref)
	}
	// The %s below is exclusively "?" placeholders joined by ",", one per element of refs —
	// never a column/table name or any value that reaches the query text itself; every actual
	// value (source, each ref) is bound as a separate arg to Query below. Same dynamic-IN-clause
	// shape as ListJiraCommentsSince/ListJiraIssuesUpdatedSince in this file.
	//nolint:gosec // G201: no injectable content — see comment above
	query := fmt.Sprintf(`SELECT ref, idea_id FROM idea_mentions WHERE source = ? AND ref IN (%s)`,
		strings.Join(placeholders, ","))
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("looking up known idea mention refs: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var ref string
		var ideaID int64
		if err := rows.Scan(&ref, &ideaID); err != nil {
			return nil, fmt.Errorf("scanning known idea mention ref: %w", err)
		}
		out[ref] = ideaID
	}
	return out, rows.Err()
}

// IdeaHasMentionRefTx reports whether ideaID already has a mention recorded
// under (source, ref) — a deterministic, target-scoped sibling of
// IdeaMentionRefsKnownTx (GB5). IdeaMentionRefsKnownTx's ref -> idea_id map
// can only ever report ONE owning idea per ref; if the same ref is
// legitimately recorded on more than one idea (a message that separately
// evidences two already-tracked ideas), which idea "wins" that map entry
// depends on unspecified SQL row order. The attach_mention path needs to
// know specifically whether THIS idea already has this ref, not which idea
// some arbitrary row happened to report — this query answers that directly
// instead of collapsing through a lossy map.
func (db *DB) IdeaHasMentionRefTx(tx *sql.Tx, ideaID int64, source, ref string) (bool, error) {
	var exists int
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM idea_mentions WHERE idea_id = ? AND source = ? AND ref = ?)`,
		ideaID, source, ref).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("checking idea mention ref for idea %d: %w", ideaID, err)
	}
	return exists != 0, nil
}

// SetIdeaNeedsReviewTx flags an idea for owner review with a reason.
func (db *DB) SetIdeaNeedsReviewTx(tx *sql.Tx, id int64, reason string) error {
	_, err := tx.Exec(`UPDATE ideas SET needs_review = 1, review_reason = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ?`,
		reason, id)
	if err != nil {
		return fmt.Errorf("setting idea needs_review: %w", err)
	}
	return nil
}

// ListIdeas returns ideas matching the filter, newest-updated first.
func (db *DB) ListIdeas(f IdeaFilter) ([]Idea, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}

	var where []string
	var args []any
	if f.Kind != "" {
		where = append(where, "kind = ?")
		args = append(args, f.Kind)
	}
	if f.Status != "" {
		where = append(where, "status = ?")
		args = append(args, f.Status)
	}
	if f.Query != "" {
		like := "%" + escapeLike(f.Query) + "%"
		where = append(where, `(title LIKE ? ESCAPE '\' OR essence LIKE ? ESCAPE '\' OR EXISTS (
			SELECT 1 FROM idea_mentions m WHERE m.idea_id = ideas.id AND m.quote LIKE ? ESCAPE '\' AND `+AgentVisibleMentionCond("m")+`))`)
		args = append(args, like, like, like)
	}

	// An unapproved chat-born item is not shown to agents (list_ideas, CLI).
	where = append(where, KnowledgeVisibleIdeaCond(""))

	query := `SELECT ` + ideaSelectCols + ` FROM ideas`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, " AND ")
	}
	query += ` ORDER BY updated_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("listing ideas: %w", err)
	}
	defer rows.Close()

	var out []Idea
	for rows.Next() {
		idea, err := scanIdea(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning idea: %w", err)
		}
		out = append(out, *idea)
	}
	return out, rows.Err()
}

// GetIdea returns a single idea by ID, or (nil, nil) if no row exists.
func (db *DB) GetIdea(id int64) (*Idea, error) {
	return ideaFromRow(db.QueryRow(`SELECT `+ideaSelectCols+` FROM ideas WHERE id = ?`, id), id)
}

// GetIdeaTx is GetIdea inside tx.
func (db *DB) GetIdeaTx(tx *sql.Tx, id int64) (*Idea, error) {
	return ideaFromRow(tx.QueryRow(`SELECT `+ideaSelectCols+` FROM ideas WHERE id = ?`, id), id)
}

func ideaFromRow(row *sql.Row, id int64) (*Idea, error) {
	idea, err := scanIdea(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("getting idea %d: %w", id, err)
	}
	return idea, nil
}

// GetKnowledgeVisibleIdea is GetIdea for agent-visible readers: an unapproved
// chat-born item answers (nil, nil), exactly as a missing id does.
func (db *DB) GetKnowledgeVisibleIdea(id int64) (*Idea, error) {
	row := db.QueryRow(`SELECT `+ideaSelectCols+` FROM ideas WHERE id = ? AND `+KnowledgeVisibleIdeaCond(""), id)
	idea, err := scanIdea(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("getting idea %d: %w", id, err)
	}
	return idea, nil
}

// ListIdeaMentions returns every mention of an idea, oldest first.
func (db *DB) ListIdeaMentions(ideaID int64) ([]IdeaMention, error) {
	return db.listIdeaMentions(ideaID, "")
}

// ListAgentVisibleIdeaMentions is ListIdeaMentions without the chat mentions
// the assistant authored (AgentVisibleMentionCond) — what get_idea returns.
func (db *DB) ListAgentVisibleIdeaMentions(ideaID int64) ([]IdeaMention, error) {
	return db.listIdeaMentions(ideaID, " AND "+AgentVisibleMentionCond(""))
}

func (db *DB) listIdeaMentions(ideaID int64, cond string) ([]IdeaMention, error) {
	rows, err := db.Query(`SELECT id, idea_id, source, ref, quote, author, said_at, created_at
		FROM idea_mentions WHERE idea_id = ?`+cond+` ORDER BY said_at, id`, ideaID)
	if err != nil {
		return nil, fmt.Errorf("listing idea mentions: %w", err)
	}
	defer rows.Close()

	var out []IdeaMention
	for rows.Next() {
		var m IdeaMention
		if err := rows.Scan(&m.ID, &m.IdeaID, &m.Source, &m.Ref, &m.Quote, &m.Author, &m.SaidAt, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("scanning idea mention: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListIdeasByMentionRef returns the ideas that have at least one mention
// with the given source and ref, newest-updated first, capped at limit.
// Backed by idx_idea_mentions_ref (migration 00051): an indexed join over
// idea_mentions(source, ref), so a match is found regardless of how large
// the registry has grown — unlike paging through ListIdeas and scanning each
// page's mentions, which misses a match whose idea falls past the page cap.
func (db *DB) ListIdeasByMentionRef(source, ref string, limit int) ([]Idea, error) {
	if limit <= 0 {
		limit = 200
	}
	query := `SELECT DISTINCT i.id, i.kind, i.title, i.essence, i.status, i.source, i.snooze_until,
			i.needs_review, i.review_reason, i.similar_to_id, i.merged_into_id, i.superseded_by_id,
			i.converted_target_id, i.owner_rating, i.rating_comment, i.last_mention_at, i.created_at, i.updated_at, i.chat_born
		FROM ideas i
		JOIN idea_mentions m ON m.idea_id = i.id
		WHERE m.source = ? AND m.ref = ? AND ` + KnowledgeVisibleIdeaCond("i") + `
		ORDER BY i.updated_at DESC LIMIT ?`
	rows, err := db.Query(query, source, ref, limit)
	if err != nil {
		return nil, fmt.Errorf("listing ideas by mention ref: %w", err)
	}
	defer rows.Close()

	var out []Idea
	for rows.Next() {
		idea, err := scanIdea(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning idea: %w", err)
		}
		out = append(out, *idea)
	}
	return out, rows.Err()
}

// ideasForPromptLimit caps the registry section of the consolidator prompt.
// The WHERE clause alone is unbounded — every still-open idea qualifies
// forever — so a long-lived registry would grow the prompt without limit.
// Newest-updated first, so the cap sheds the stalest items.
const ideasForPromptLimit = 300

// ListIdeasForPrompt returns the ideas fed into the consolidator prompt for
// dedup/merge context: everything still open (proposed/active/not_now)
// regardless of age, plus anything touched in the last 60 days so a recent
// verdict stays visible for a little while after it lands, capped at
// ideasForPromptLimit.
func (db *DB) ListIdeasForPrompt() ([]Idea, error) {
	rows, err := db.Query(`SELECT `+ideaSelectCols+` FROM ideas
		WHERE status IN ('proposed','active','not_now')
		   OR updated_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-60 days')
		ORDER BY updated_at DESC LIMIT ?`, ideasForPromptLimit)
	if err != nil {
		return nil, fmt.Errorf("listing ideas for prompt: %w", err)
	}
	defer rows.Close()

	var out []Idea
	for rows.Next() {
		idea, err := scanIdea(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning idea: %w", err)
		}
		out = append(out, *idea)
	}
	return out, rows.Err()
}

// ListIdeaVerdictExamples returns owner-rated or terminally-dispositioned
// ideas (rejected/dropped/active), newest first — few-shot examples of past
// owner verdicts for the consolidator prompt.
//
// Decisions are excluded. Since the 2026-08-12 split a mined decision is born
// `active` with no owner act at all, so without this filter every decision the
// assistant ever recorded satisfied the status arm and flooded the prompt's
// LIKED/APPROVED list — on a real workspace they outnumber owner-rated ideas
// and `LIMIT 20 ORDER BY updated_at DESC` let them dominate it, teaching the
// consolidator that the owner approves of everything. A decision is a journal
// entry, never a verdict. The `kind` filter is deliberately ANDed OUTSIDE the
// rating/status disjunction: a decision the owner rated in the Digests ledger
// is still not an example of what they want mined.
func (db *DB) ListIdeaVerdictExamples(limit int) ([]Idea, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := db.Query(`SELECT `+ideaSelectCols+` FROM ideas
		WHERE kind != 'decision'
		  AND (owner_rating != 0 OR status IN ('rejected','dropped','active'))
		ORDER BY updated_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("listing idea verdict examples: %w", err)
	}
	defer rows.Close()

	var out []Idea
	for rows.Next() {
		idea, err := scanIdea(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning idea: %w", err)
		}
		out = append(out, *idea)
	}
	return out, rows.Err()
}

// GetIdeasFloors returns the three registry watermarks: the highest
// digest_topics/stream_digests/meeting_transcripts id already folded into the
// registry by the consolidator. A fresh workspace without its singleton row
// reads as zeros (the MemoryWatermark precedent).
func (db *DB) GetIdeasFloors() (digest, stream, transcript int64, err error) {
	err = db.QueryRow(`SELECT COALESCE(ideas_digest_floor, 0), COALESCE(ideas_stream_digest_floor, 0), COALESCE(ideas_transcript_floor, 0)
		FROM workspace LIMIT 1`).Scan(&digest, &stream, &transcript)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, 0, nil
	}
	if err != nil {
		return 0, 0, 0, fmt.Errorf("getting ideas floors: %w", err)
	}
	return digest, stream, transcript, nil
}

// IdeasFloorTops returns the current highest id of each of the three source
// tables the registry floors track (digest_topics/stream_digests/
// meeting_transcripts) — exactly the values migration 00050 seeded the
// workspace floors to at install time. It is the fast-forward counterpart to
// that seeding (internal/features): re-enabling the Ideas pillar after it
// was off calls SetIdeasFloors with these tops so the consolidator resumes
// from "now" instead of mining everything that piled up while it was off.
func (db *DB) IdeasFloorTops() (digest, stream, transcript int64, err error) {
	err = db.QueryRow(`SELECT
			(SELECT COALESCE(MAX(id), 0) FROM digest_topics),
			(SELECT COALESCE(MAX(id), 0) FROM stream_digests),
			(SELECT COALESCE(MAX(id), 0) FROM meeting_transcripts)`).Scan(&digest, &stream, &transcript)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("getting ideas floor tops: %w", err)
	}
	return digest, stream, transcript, nil
}

// IdeasChatFloorTop returns the newest chat_messages id (0 when there are
// none) — the chat floor's fast-forward target, migration 00154's seeding.
func (db *DB) IdeasChatFloorTop() (int64, error) {
	var top int64
	if err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM chat_messages`).Scan(&top); err != nil {
		return 0, fmt.Errorf("getting ideas chat floor top: %w", err)
	}
	return top, nil
}

// SetIdeasFloorsTx updates the three registry watermarks. A workspace row that
// does not exist yet is an error, not a silent zero-row update (the
// SetIdeasEmailFloor sibling shape): the caller's transaction must roll back
// rather than commit registry rows whose floors were never actually advanced,
// which would re-feed the same material on every subsequent run (IDEA-01).
func (db *DB) SetIdeasFloorsTx(tx *sql.Tx, digest, stream, transcript int64) error {
	res, err := tx.Exec(`UPDATE workspace SET ideas_digest_floor = ?, ideas_stream_digest_floor = ?, ideas_transcript_floor = ?`,
		digest, stream, transcript)
	if err != nil {
		return fmt.Errorf("setting ideas floors: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("setting ideas floors: no workspace row exists")
	}
	return nil
}

// SetIdeasFloors is SetIdeasFloorsTx's non-tx sibling, for the backfill engine's
// lower/restore steps that happen outside (before and after) a consolidate
// run's own transaction — there is no in-flight tx to piggyback on at those
// points. Same RowsAffected-checked shape.
func (db *DB) SetIdeasFloors(digest, stream, transcript int64) error {
	res, err := db.Exec(`UPDATE workspace SET ideas_digest_floor = ?, ideas_stream_digest_floor = ?, ideas_transcript_floor = ?`,
		digest, stream, transcript)
	if err != nil {
		return fmt.Errorf("setting ideas floors: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("setting ideas floors: no workspace row exists")
	}
	return nil
}

// GetIdeasChatFloor returns the highest chat_messages.id the ideas
// consolidator has consumed (seeded by 00154 to the newest message at
// install time). A workspace without its singleton row reads as 0.
func (db *DB) GetIdeasChatFloor() (int64, error) {
	var floor int64
	err := db.QueryRow(`SELECT COALESCE(ideas_chat_floor, 0) FROM workspace LIMIT 1`).Scan(&floor)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("getting ideas chat floor: %w", err)
	}
	return floor, nil
}

// SetIdeasChatFloorTx advances the chat floor inside the consolidator's
// transaction. A missing workspace row is an error (the SetIdeasFloorsTx
// shape): committing registry rows without moving the floor would re-feed
// the same turns on every run (IDEA-01).
func (db *DB) SetIdeasChatFloorTx(tx *sql.Tx, id int64) error {
	res, err := tx.Exec(`UPDATE workspace SET ideas_chat_floor = ?`, id)
	if err != nil {
		return fmt.Errorf("setting ideas chat floor: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("setting ideas chat floor: no workspace row exists")
	}
	return nil
}

// SetIdeasChatFloor is SetIdeasChatFloorTx's non-tx sibling, for the backfill
// engine's final raise (the SetIdeasFloors precedent).
func (db *DB) SetIdeasChatFloor(id int64) error {
	res, err := db.Exec(`UPDATE workspace SET ideas_chat_floor = ?`, id)
	if err != nil {
		return fmt.Errorf("setting ideas chat floor: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("setting ideas chat floor: no workspace row exists")
	}
	return nil
}

// DigestTopicFloorForTime returns the ideas_digest_floor a backfill run
// lowers to so the window starting at fromUnix (inclusive) is re-mined: one
// less than the LOWEST id among topics whose parent digest's period_to falls
// at or after fromUnix (so that topic, the first in-window one by content,
// stays on the "after floor" side and IS re-mined — the window's start is
// inclusive, matching ListDigestTopicIdeasAfter's toUnix bound being
// inclusive at the other end). When no topic is in-window at all, this falls
// back to the highest existing digest_topics.id (0 for an empty table), so
// nothing pre-existing is swept in.
//
// GB3: this is deliberately NOT "the highest id whose period_to is strictly
// before fromUnix" (id order does not track period_to order once a digest
// can be regenerated — DELETE+re-INSERT gives a re-digested OLD period a
// NEW, higher id). That formulation could return a floor higher than an
// in-window topic's own id, silently excluding it from
// ListDigestTopicIdeasAfter's `id > floor` check. Anchoring on the lowest
// in-window id instead is monotonic regardless of insertion order.
func (db *DB) DigestTopicFloorForTime(fromUnix int64) (int64, error) {
	var floor int64
	err := db.QueryRow(`SELECT COALESCE(
			(SELECT MIN(dt.id) FROM digest_topics dt JOIN digests d ON dt.digest_id = d.id WHERE d.period_to >= ?),
			(SELECT COALESCE(MAX(id), 0) + 1 FROM digest_topics)
		) - 1`, fromUnix).Scan(&floor)
	if err != nil {
		return 0, fmt.Errorf("computing digest topic floor for time: %w", err)
	}
	return floor, nil
}

// TranscriptFloorForTime returns the highest meeting_transcripts.id created
// strictly before fromISO — the ideas_transcript_floor a backfill run lowers
// to. Same inclusive-at-from boundary as DigestTopicFloorForTime.
func (db *DB) TranscriptFloorForTime(fromISO string) (int64, error) {
	var floor int64
	err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM meeting_transcripts WHERE created_at < ?`, fromISO).Scan(&floor)
	if err != nil {
		return 0, fmt.Errorf("computing transcript floor for time: %w", err)
	}
	return floor, nil
}

// HasStreamDigestCovering reports whether accountID already has a
// stream_digests row for source whose [period_from, period_to] fully covers
// [fromISO, toISO] — the backfill engine's coverage-skip check (spec §4
// layer 2): a fully-covered account window is left alone rather than
// re-digested, cost rather than correctness (ref-level dedup already makes a
// re-digest safe; this just avoids paying for one that cannot find anything
// new).
//
// GB12: for Gmail specifically this check is largely decorative in
// practice. A stream_digests row's period_from/period_to are the MIN/MAX
// of whatever messages the run actually fetched (email_digest.go's
// runEmailDigestAccount), not the requested window's exact boundaries —
// there is rarely a message at precisely `from` or `to`, so period_from <=
// fromISO typically fails even for a window that was, in substance,
// already fully mined. The skip is a cost optimization only; when it
// doesn't fire, the run just pays for a redundant re-digest that IDEA-05's
// ref-level dedup still makes safe (owner-confirmed acceptable, not worth
// a real fix here).
func (db *DB) HasStreamDigestCovering(source string, accountID int64, fromISO, toISO string) (bool, error) {
	var exists int
	err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM stream_digests
		WHERE source = ? AND account_id = ? AND period_from <= ? AND period_to >= ?)`,
		source, accountID, fromISO, toISO).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("checking stream digest coverage: %w", err)
	}
	return exists != 0, nil
}

// StreamDigest is a stage-1 pre-digest for a stream with no existing digest
// pipeline (Gmail, Jira) — a lightweight per-account topic summary the
// stage-2 consolidator reads alongside Slack digests and meeting recaps.
type StreamDigest struct {
	ID         int64
	Source     string
	AccountID  int64
	Scope      string
	PeriodFrom string
	PeriodTo   string
	TopicsJSON string
	CreatedAt  string
}

// InsertStreamDigest stores a stream pre-digest and returns its ID.
func (db *DB) InsertStreamDigest(d StreamDigest) (int64, error) {
	if d.TopicsJSON == "" {
		d.TopicsJSON = "[]"
	}
	res, err := db.Exec(`INSERT INTO stream_digests (source, account_id, scope, period_from, period_to, topics_json)
		VALUES (?, ?, ?, ?, ?, ?)`,
		d.Source, d.AccountID, d.Scope, d.PeriodFrom, d.PeriodTo, d.TopicsJSON)
	if err != nil {
		return 0, fmt.Errorf("inserting stream digest: %w", err)
	}
	return res.LastInsertId()
}

// ListStreamDigestsAfter returns stream pre-digests with id above the given
// floor, ordered by id. toISO is an optional upper bound on the row's OWN
// content window (period_to), not on created_at ("" is unbounded — parity
// with the pre-bound behavior). Bounding on created_at would make a backfill
// invisible to its own consolidate pass (GB1): a backfill's stage-1 rows are
// always written just now — after `to`, even though the material they
// summarize is entirely within [from, to] — so an created_at <= to bound
// would exclude every row the backfill itself just produced.
// ListDigestTopicIdeasAfter's period_to bound is the precedent shape;
// period_to is RFC3339 UTC for both Gmail and Jira rows (see GB4 —
// internal/ideas/jira_digest.go's normalizeJiraStreamPeriod), so the plain
// string comparison here is format-safe across both sources.
func (db *DB) ListStreamDigestsAfter(floor int64, toISO string) ([]StreamDigest, error) {
	query := `SELECT id, source, account_id, scope, period_from, period_to, topics_json, created_at
		FROM stream_digests WHERE id > ?`
	args := []any{floor}
	if toISO != "" {
		query += ` AND period_to <= ?`
		args = append(args, toISO)
	}
	query += ` ORDER BY id`
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("listing stream digests: %w", err)
	}
	defer rows.Close()

	var out []StreamDigest
	for rows.Next() {
		var d StreamDigest
		if err := rows.Scan(&d.ID, &d.Source, &d.AccountID, &d.Scope, &d.PeriodFrom, &d.PeriodTo, &d.TopicsJSON, &d.CreatedAt); err != nil {
			return nil, fmt.Errorf("scanning stream digest: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// LowestPendingStreamDigestID returns the lowest stream_digests id above the
// floor whose content window (period_to) falls strictly AFTER toISO — a row a
// bounded backfill's `period_to <= toISO` listing bound (ListStreamDigestsAfter)
// skips, so it is never consolidated in that pass. A bounded backfill uses it
// so it can keep from advancing the stream floor past such a still-unconsolidated
// row (IDEA-01, D10): a going-forward daemon row (period_to ≈ now) written
// between the window's `to` and the backfill can sit at a LOWER id than the
// in-window rows the backfill just consolidated, and would otherwise be
// stranded below the advanced floor forever. Returns 0 when no such row exists;
// toISO must be non-empty (the unbounded default path never calls this).
func (db *DB) LowestPendingStreamDigestID(floor int64, toISO string) (int64, error) {
	var id sql.NullInt64
	err := db.QueryRow(`SELECT MIN(id) FROM stream_digests WHERE id > ? AND period_to > ?`,
		floor, toISO).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("finding lowest pending stream digest: %w", err)
	}
	if !id.Valid {
		return 0, nil
	}
	return id.Int64, nil
}

// JiraComment is a bounded, locally-cached Jira comment feeding the Jira
// stream digest — not a full Jira-comment mirror. AuthorAccountID is the
// commenter's Atlassian account id (distinct from Author, the display name);
// it is what the inbox dormant comment-mention/auto-resolve code matches
// against, since Atlassian ids — not Slack ids — are what a Jira [~mention]
// and jira_comments.author_account_id actually carry.
type JiraComment struct {
	AccountID       int64
	IssueKey        string
	ID              string
	Author          string
	AuthorAccountID string
	BodyText        string
	CreatedAt       string
	UpdatedAt       string
}

// UpsertJiraComments inserts or updates comments keyed on (account_id, id),
// as one transaction: a batch either lands whole or not at all, and SQLite
// pays for a single commit instead of one per comment.
func (db *DB) UpsertJiraComments(comments []JiraComment) error {
	if len(comments) == 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("beginning jira comment upsert: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op once committed

	for _, c := range comments {
		_, err := tx.Exec(`INSERT INTO jira_comments (account_id, issue_key, id, author, author_account_id, body_text, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(account_id, id) DO UPDATE SET
				issue_key = excluded.issue_key,
				author = excluded.author,
				author_account_id = excluded.author_account_id,
				body_text = excluded.body_text,
				created_at = excluded.created_at,
				updated_at = excluded.updated_at,
				synced_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')`,
			c.AccountID, c.IssueKey, c.ID, c.Author, c.AuthorAccountID, c.BodyText, c.CreatedAt, c.UpdatedAt)
		if err != nil {
			return fmt.Errorf("upserting jira comment %s/%s: %w", c.IssueKey, c.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing jira comment upsert: %w", err)
	}
	return nil
}

// ReplaceJiraIssueComments stores a complete comment listing of one issue:
// it upserts every comment, then deletes the issue's stored comments that are
// not in the list (an empty list clears the issue). One transaction. Only for
// a listing known to be complete; an incomplete one goes through
// UpsertJiraComments. Returns how many stored comments were removed.
func (db *DB) ReplaceJiraIssueComments(accountID int64, issueKey string, comments []JiraComment) (removed int, err error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("beginning jira comment replace: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op once committed

	keep := make(map[string]struct{}, len(comments))
	for _, c := range comments {
		keep[c.ID] = struct{}{}
		_, err := tx.Exec(`INSERT INTO jira_comments (account_id, issue_key, id, author, author_account_id, body_text, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(account_id, id) DO UPDATE SET
				issue_key = excluded.issue_key,
				author = excluded.author,
				author_account_id = excluded.author_account_id,
				body_text = excluded.body_text,
				created_at = excluded.created_at,
				updated_at = excluded.updated_at,
				synced_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')`,
			accountID, issueKey, c.ID, c.Author, c.AuthorAccountID, c.BodyText, c.CreatedAt, c.UpdatedAt)
		if err != nil {
			return 0, fmt.Errorf("upserting jira comment %s/%s: %w", issueKey, c.ID, err)
		}
	}

	// Diff in Go: a long listing would otherwise hit SQLite's bound-variable limit.
	stale, err := staleJiraCommentIDs(tx, accountID, issueKey, keep)
	if err != nil {
		return 0, err
	}
	for _, id := range stale {
		if _, err := tx.Exec(`DELETE FROM jira_comments WHERE account_id = ? AND issue_key = ? AND id = ?`, accountID, issueKey, id); err != nil {
			return 0, fmt.Errorf("deleting jira comment %s/%s: %w", issueKey, id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("committing jira comment replace: %w", err)
	}
	return len(stale), nil
}

// staleJiraCommentIDs lists the stored comment ids of an issue absent from keep.
func staleJiraCommentIDs(tx *sql.Tx, accountID int64, issueKey string, keep map[string]struct{}) ([]string, error) {
	rows, err := tx.Query(`SELECT id FROM jira_comments WHERE account_id = ? AND issue_key = ?`, accountID, issueKey)
	if err != nil {
		return nil, fmt.Errorf("listing stored jira comments for %s: %w", issueKey, err)
	}
	defer rows.Close()
	var stale []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scanning stored jira comment id: %w", err)
		}
		if _, ok := keep[id]; !ok {
			stale = append(stale, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing stored jira comments for %s: %w", issueKey, err)
	}
	return stale, nil
}

// jiraCommentsPerWindowLimit bounds how many comments one ideas Jira
// pre-digest window loads. Without it a burst of comment activity across the
// window's issues is unbounded input for renderJiraBlock.
const jiraCommentsPerWindowLimit = 500

// ListJiraCommentsSince returns comments for the given account and issue
// keys updated at or after sinceISO, oldest first per issue, capped at
// jiraCommentsPerWindowLimit.
func (db *DB) ListJiraCommentsSince(accountID int64, issueKeys []string, sinceISO string) ([]JiraComment, error) {
	if len(issueKeys) == 0 {
		return nil, nil
	}
	placeholders := make([]string, len(issueKeys))
	args := make([]any, 0, len(issueKeys)+3)
	args = append(args, accountID)
	for i, key := range issueKeys {
		placeholders[i] = "?"
		args = append(args, key)
	}
	args = append(args, sinceISO, jiraCommentsPerWindowLimit)

	query := fmt.Sprintf(`SELECT account_id, issue_key, id, author, author_account_id, body_text, created_at, updated_at
		FROM jira_comments WHERE account_id = ? AND issue_key IN (%s) AND updated_at >= ?
		ORDER BY issue_key, updated_at LIMIT ?`, strings.Join(placeholders, ","))
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("listing jira comments: %w", err)
	}
	defer rows.Close()

	var out []JiraComment
	for rows.Next() {
		var c JiraComment
		if err := rows.Scan(&c.AccountID, &c.IssueKey, &c.ID, &c.Author, &c.AuthorAccountID, &c.BodyText, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scanning jira comment: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetJiraCommentsByIssueKey returns one issue's comments oldest-first.
// Deliberately NOT account-scoped: an issue key is site-ambiguous by nature
// (the documented v1 limitation of the Jira multi-account design), and the
// dossier's caller addresses issues by bare key like every other reader.
func (db *DB) GetJiraCommentsByIssueKey(issueKey string, limit int) ([]JiraComment, error) {
	if issueKey == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := db.Query(`SELECT account_id, issue_key, id, author, author_account_id,
			body_text, created_at, updated_at
		FROM jira_comments WHERE issue_key = ?
		ORDER BY created_at ASC, id ASC LIMIT ?`, issueKey, limit)
	if err != nil {
		return nil, fmt.Errorf("getting comments for %s: %w", issueKey, err)
	}
	defer rows.Close()

	var out []JiraComment
	for rows.Next() {
		var c JiraComment
		if err := rows.Scan(&c.AccountID, &c.IssueKey, &c.ID, &c.Author,
			&c.AuthorAccountID, &c.BodyText, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scanning jira comment: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DigestTopicForIdeas is a digest_topics row carrying idea/decision
// candidates, joined with its parent digest and channel for display.
type DigestTopicForIdeas struct {
	TopicID     int64
	ChannelID   string
	ChannelName string
	PeriodTo    float64
	Ideas       string // JSON
	Decisions   string // JSON
}

// ListDigestTopicIdeasAfter returns channel-digest topics with id above the
// given floor that carry ideas and/or decisions, ordered by id. Pre-PR-78
// rows stored the literal string "null" (json.Marshal of a nil slice)
// instead of "[]" for an empty field, so both are treated as empty. toUnix is
// an optional upper bound on the parent digest's period_to (0 is unbounded —
// parity with the pre-bound behavior). fromUnix is an optional LOWER bound on
// the same period_to (0 is unbounded, same parity): without it, a topic from
// a REGENERATED old-period digest — DELETE+re-INSERT gives it a new, higher
// id even though its content period is old — could sit above `floor` by id
// alone and get swept into a backfill window it has no business being in
// (GB3). The ordinary unbounded daemon/incremental path never sets it.
func (db *DB) ListDigestTopicIdeasAfter(floor, fromUnix, toUnix int64) ([]DigestTopicForIdeas, error) {
	query := `SELECT dt.id, d.channel_id, COALESCE(c.name, ''), d.period_to, dt.ideas, dt.decisions
		FROM digest_topics dt
		JOIN digests d ON dt.digest_id = d.id
		LEFT JOIN channels c ON d.channel_id = c.id
		WHERE dt.id > ? AND (dt.ideas NOT IN ('[]','null') OR dt.decisions NOT IN ('[]','null')) AND d.type = 'channel'`
	args := []any{floor}
	if fromUnix != 0 {
		query += ` AND d.period_to >= ?`
		args = append(args, fromUnix)
	}
	if toUnix != 0 {
		query += ` AND d.period_to <= ?`
		args = append(args, toUnix)
	}
	query += ` ORDER BY dt.id`
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("listing digest topic ideas: %w", err)
	}
	defer rows.Close()

	var out []DigestTopicForIdeas
	for rows.Next() {
		var t DigestTopicForIdeas
		if err := rows.Scan(&t.TopicID, &t.ChannelID, &t.ChannelName, &t.PeriodTo, &t.Ideas, &t.Decisions); err != nil {
			return nil, fmt.Errorf("scanning digest topic idea row: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TranscriptForIdeas is a meeting_transcripts row with its recap resolved
// for the ideas consolidator: an event-linked transcript's meeting_recaps
// row wins over its own summary_json (the collision-guard precedent), an
// ad-hoc transcript falls back to summary_json.
type TranscriptForIdeas struct {
	ID        int64
	EventID   string
	Title     string
	RecapJSON string
	CreatedAt string
}

// ListTranscriptsForIdeasAfter returns meeting transcripts with id above the
// given floor, ordered by id. toISO is an optional upper bound on
// mt.created_at ("" is unbounded — parity with the pre-bound behavior).
// Unlike stream_digests (GB1 — bounding on created_at made a backfill's own
// stage-1 output invisible to its own consolidate pass, since created_at is
// always "now"), a meeting_transcripts row's created_at genuinely
// approximates its content time — the recording happens around when the
// row is created — so bounding on it here is correct as-is, not a variant
// of the GB1 bug ([OWNER] confirmed 2026-08-08, GB12). Private recordings,
// and a recap another private recording of the same event owns, are never
// read (MEETPRIV-02); the floor simply moves past them with later rows.
func (db *DB) ListTranscriptsForIdeasAfter(floor int64, toISO string) ([]TranscriptForIdeas, error) {
	query := `SELECT mt.id, COALESCE(mt.event_id, ''), mt.title,
			COALESCE(r.recap_json, mt.summary_json, ''), mt.created_at
		FROM meeting_transcripts mt
		LEFT JOIN meeting_recaps r ON r.event_id = mt.event_id AND ` + RecapNotPrivate + `
		WHERE mt.id > ? AND mt.private = 0`
	args := []any{floor}
	if toISO != "" {
		query += ` AND mt.created_at <= ?`
		args = append(args, toISO)
	}
	query += ` ORDER BY mt.id`
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("listing transcripts for ideas: %w", err)
	}
	defer rows.Close()

	var out []TranscriptForIdeas
	for rows.Next() {
		var t TranscriptForIdeas
		if err := rows.Scan(&t.ID, &t.EventID, &t.Title, &t.RecapJSON, &t.CreatedAt); err != nil {
			return nil, fmt.Errorf("scanning transcript for ideas: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CountIdeasForReview returns the number of ideas awaiting owner attention:
// freshly proposed, or explicitly flagged needs_review, excluding mined
// decisions (a chat-born decision awaits the owner's approval and counts).
func (db *DB) CountIdeasForReview() (int, error) {
	var count int
	err := db.QueryRow(`SELECT COUNT(*) FROM ideas WHERE (status = 'proposed' OR needs_review = 1) AND (kind != 'decision' OR chat_born = 1)`).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("counting ideas for review: %w", err)
	}
	return count, nil
}

// IdeasEmailFloor returns the ideas registry's per-account Gmail pre-digest
// watermark (unix seconds, google_accounts.ideas_email_floor) — deliberately
// separate from memory_gmail_last_extracted_ts (memory extraction) and
// gmail_last_internal_date (Gmail sync): a THIRD independent Gmail watermark,
// the MemoryGmailWatermark precedent. A missing account reads as 0.
func (db *DB) IdeasEmailFloor(accountID int64) (float64, error) {
	var ts float64
	err := db.QueryRow(`SELECT ideas_email_floor FROM google_accounts WHERE id = ?`, accountID).Scan(&ts)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("getting ideas email floor for account %d: %w", accountID, err)
	}
	return ts, nil
}

// SetIdeasEmailFloor advances the ideas registry's Gmail pre-digest watermark
// for accountID (see IdeasEmailFloor). The email pre-digest pass only moves
// this behind a successfully-inserted stream_digests row.
func (db *DB) SetIdeasEmailFloor(accountID int64, ts float64) error {
	res, err := db.Exec(`UPDATE google_accounts SET ideas_email_floor = ? WHERE id = ?`, ts, accountID)
	if err != nil {
		return fmt.Errorf("setting ideas email floor for account %d: %w", accountID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("setting ideas email floor: no google_accounts row %d", accountID)
	}
	return nil
}

// IdeasJiraFloor returns the ideas registry's per-account Jira pre-digest
// watermark (RFC3339, jira_accounts.ideas_jira_floor) — deliberately separate
// from memory_jira_last_extracted_ts (memory extraction), the
// IdeasEmailFloor precedent. A missing account reads as "".
func (db *DB) IdeasJiraFloor(accountID int64) (string, error) {
	var ts string
	err := db.QueryRow(`SELECT ideas_jira_floor FROM jira_accounts WHERE id = ?`, accountID).Scan(&ts)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("getting ideas jira floor for account %d: %w", accountID, err)
	}
	return ts, nil
}

// SetIdeasJiraFloor advances the ideas registry's Jira pre-digest watermark
// for accountID (see IdeasJiraFloor). The jira pre-digest pass only moves
// this behind a successfully-inserted stream_digests row.
func (db *DB) SetIdeasJiraFloor(accountID int64, ts string) error {
	res, err := db.Exec(`UPDATE jira_accounts SET ideas_jira_floor = ? WHERE id = ?`, ts, accountID)
	if err != nil {
		return fmt.Errorf("setting ideas jira floor for account %d: %w", accountID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("setting ideas jira floor: no jira_accounts row %d", accountID)
	}
	return nil
}

// ListJiraIssuesUpdatedSince returns accountID's non-deleted Jira issues with
// updated_at strictly above sinceISO, ascending by updated_at, capped at
// limit — the raw input the ideas Jira pre-digest pass groups per project.
// A plain string comparison: updated_at is stored in db.FormatJiraTime's
// fixed-width UTC form (migration 00092), so string order is instant order. sinceISO is the account's own
// ideas_jira_floor, itself copied from a prior row's updated_at. beforeISO is
// an optional upper bound on updated_at ("" is unbounded — parity with the
// pre-bound behavior); like sinceISO it must be rendered by db.FormatJiraTime
// for the plain string compare to be format-safe.
//
// The caller advances the floor to the highest updated_at it saw and reloads
// with a strict >, so a LIMIT cut landing inside a group of issues sharing one
// updated_at would drop the unloaded members of that group permanently. When
// the limit is hit, the query is therefore extended to include EVERY issue
// sharing the last loaded timestamp (the ListGmailThreadsForExtract
// boundary-drain precedent) — overshooting the cap by at most one timestamp's
// worth of issues. The boundary-drain query needs no beforeISO of its own:
// the boundary timestamp itself already satisfied the bound in the main
// query, so every row sharing it does too.
func (db *DB) ListJiraIssuesUpdatedSince(accountID int64, sinceISO, beforeISO string, limit int) ([]JiraIssue, error) {
	if limit <= 0 {
		limit = 300
	}
	out, err := db.queryJiraIssuesUpdated(accountID, ">", sinceISO, beforeISO, limit)
	if err != nil || len(out) < limit {
		return out, err
	}
	boundary := out[len(out)-1].UpdatedAt
	full, err := db.queryJiraIssuesUpdated(accountID, "=", boundary, "", -1) // LIMIT -1: unbounded
	if err != nil {
		return nil, err
	}
	i := len(out)
	for i > 0 && out[i-1].UpdatedAt == boundary {
		i--
	}
	return append(out[:i], full...), nil
}

// queryJiraIssuesUpdated runs the ideas Jira-window select for accountID with
// the given comparison operator (">" or "="; never user input) against
// updated_at, plus an optional beforeISO upper bound ("" is unbounded). The
// ORDER BY ends in key (part of the jira_issues primary key) so the ordering
// is fully deterministic within a same-timestamp group, which the boundary
// drain above relies on.
func (db *DB) queryJiraIssuesUpdated(accountID int64, op, tsArg, beforeISO string, limit int) ([]JiraIssue, error) {
	query := `SELECT ` + jiraIssueColumns + ` FROM jira_issues
		WHERE account_id = ? AND is_deleted = 0 AND updated_at ` + op + ` ?`
	args := []any{accountID, tsArg}
	if beforeISO != "" {
		query += ` AND updated_at <= ?`
		args = append(args, beforeISO)
	}
	query += ` ORDER BY updated_at ASC, key ASC LIMIT ?`
	args = append(args, limit)
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("listing jira issues updated since: %w", err)
	}
	defer rows.Close()

	var out []JiraIssue
	for rows.Next() {
		issue, err := scanJiraIssue(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning jira issue: %w", err)
		}
		out = append(out, issue)
	}
	return out, rows.Err()
}
