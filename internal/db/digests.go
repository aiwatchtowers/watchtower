package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// UpsertDigest inserts or replaces a digest based on the unique constraint
// (channel_id, type, period_from, period_to).
func (db *DB) UpsertDigest(d Digest) (int64, error) {
	return db.upsertDigest(d, "")
}

// UpsertDailyDigestAttempt atomically commits the daily output and its local
// completion receipt. Ordinary upserts preserve this receipt. It is deliberately
// absent from Digest and wire/replica DTOs.
func (db *DB) UpsertDailyDigestAttempt(d Digest, attemptID string) (int64, error) {
	if d.Type != "daily" || d.ChannelID != "" || attemptID == "" {
		return 0, fmt.Errorf("invalid daily digest attempt")
	}
	return db.upsertDigest(d, attemptID)
}

// DailyDigestAttemptCompleted proves this exact claim committed, irrespective
// of source freshness, row id, timestamp precision or byte-identical output.
func (db *DB) DailyDigestAttemptCompleted(from, to float64, attemptID string) (bool, error) {
	var completed bool
	err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM digests WHERE channel_id = '' AND type = 'daily' AND period_from = ? AND period_to = ? AND daily_attempt_id = ? AND daily_attempt_id != '')`, from, to, attemptID).Scan(&completed)
	if err != nil {
		return false, fmt.Errorf("checking daily digest attempt: %w", err)
	}
	return completed, nil
}

func (db *DB) upsertDigest(d Digest, dailyAttemptID string) (int64, error) {
	id, err := upsertDigestRow(db.DB, d, dailyAttemptID)
	if err != nil {
		return 0, err
	}
	if d.Situations != "" && d.Situations != "[]" {
		db.populateDigestParticipants(id, d.Situations)
	}
	return id, nil
}

type digestStore interface {
	Exec(string, ...any) (sql.Result, error)
	QueryRow(string, ...any) *sql.Row
}

func upsertDigestRow(store digestStore, d Digest, dailyAttemptID string) (int64, error) {
	_, err := store.Exec(`INSERT INTO digests (channel_id, type, period_from, period_to, summary, topics, decisions, action_items, people_signals, situations, running_summary, message_count, model, input_tokens, output_tokens, cost_usd, daily_attempt_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(channel_id, type, period_from, period_to) DO UPDATE SET
			summary = excluded.summary,
			topics = excluded.topics,
			decisions = excluded.decisions,
			action_items = excluded.action_items,
			people_signals = excluded.people_signals,
			situations = excluded.situations,
			running_summary = excluded.running_summary,
			message_count = excluded.message_count,
			model = excluded.model,
			input_tokens = excluded.input_tokens,
			output_tokens = excluded.output_tokens,
			cost_usd = excluded.cost_usd,
			daily_attempt_id = CASE WHEN excluded.daily_attempt_id != '' THEN excluded.daily_attempt_id ELSE digests.daily_attempt_id END,
			created_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')`,
		d.ChannelID, d.Type, d.PeriodFrom, d.PeriodTo,
		d.Summary, d.Topics, d.Decisions, d.ActionItems, d.PeopleSignals, d.Situations, d.RunningSummary,
		d.MessageCount, d.Model, d.InputTokens, d.OutputTokens, d.CostUSD, dailyAttemptID)
	if err != nil {
		return 0, fmt.Errorf("upserting digest: %w", err)
	}
	// LastInsertId is unreliable for ON CONFLICT DO UPDATE; query the row explicitly.
	var id int64
	err = store.QueryRow(`SELECT id FROM digests WHERE channel_id = ? AND type = ? AND period_from = ? AND period_to = ?`,
		d.ChannelID, d.Type, d.PeriodFrom, d.PeriodTo).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("getting digest id after upsert: %w", err)
	}

	return id, nil
}

// populateDigestParticipants extracts user IDs from situations JSON and inserts
// them into the digest_participants table. One row per participant per situation.
// Best-effort: errors are silently ignored.
func (db *DB) populateDigestParticipants(digestID int64, situationsJSON string) {
	var situations []Situation
	if err := json.Unmarshal([]byte(situationsJSON), &situations); err != nil {
		return
	}

	// Delete existing participants for this digest (idempotent on re-upsert)
	if _, err := db.Exec(`DELETE FROM digest_participants WHERE digest_id = ?`, digestID); err != nil {
		slog.Warn("failed to delete digest participants", "digest_id", digestID, "error", err)
	}

	for idx, s := range situations {
		for _, p := range s.Participants {
			if p.UserID != "" {
				if _, err := db.Exec(`INSERT OR IGNORE INTO digest_participants (digest_id, user_id, situation_idx, role) VALUES (?, ?, ?, ?)`,
					digestID, p.UserID, idx, p.Role); err != nil {
					slog.Warn("failed to insert digest participant", "digest_id", digestID, "user_id", p.UserID, "error", err)
				}
			}
		}
	}
}

// DigestFilter specifies criteria for querying digests.
type DigestFilter struct {
	ChannelID string // filter by channel (empty = any)
	// ChannelIDs filters to any of these channels (empty = any). ANDed with
	// ChannelID when both are set. Lets a caller pass every stored form of one
	// channel reference (e.g. a raw id namespaced under each Slack account).
	ChannelIDs []string
	Type       string  // filter by type (empty = any)
	FromUnix   float64 // period_from >= this (0 = no filter)
	ToUnix     float64 // period_to <= this (0 = no filter)
	Limit      int     // max results (0 = no limit)
}

// digestFilterConditions renders f's WHERE conditions and their args, shared by
// GetDigests and GetDigestStats so both honor every filter field.
func digestFilterConditions(f DigestFilter) ([]string, []any) {
	var conditions []string
	var args []any
	if f.ChannelID != "" {
		conditions = append(conditions, "channel_id = ?")
		args = append(args, f.ChannelID)
	}
	if len(f.ChannelIDs) > 0 {
		conditions = append(conditions, "channel_id IN ("+strings.TrimSuffix(strings.Repeat("?,", len(f.ChannelIDs)), ",")+")")
		for _, id := range f.ChannelIDs {
			args = append(args, id)
		}
	}
	if f.Type != "" {
		conditions = append(conditions, "type = ?")
		args = append(args, f.Type)
	}
	if f.FromUnix > 0 {
		conditions = append(conditions, "period_from >= ?")
		args = append(args, f.FromUnix)
	}
	if f.ToUnix > 0 {
		conditions = append(conditions, "period_to <= ?")
		args = append(args, f.ToUnix)
	}
	return conditions, args
}

// GetDigests returns digests matching the filter, newest first.
func (db *DB) GetDigests(f DigestFilter) ([]Digest, error) {
	query := `SELECT id, channel_id, period_from, period_to, type, summary, topics, decisions, action_items, people_signals, situations, running_summary, message_count, model, input_tokens, output_tokens, cost_usd, created_at, read_at FROM digests`
	conditions, args := digestFilterConditions(f)

	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += ` ORDER BY period_to DESC, period_from DESC`

	if f.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, f.Limit)
	} else {
		// Safety limit to prevent OOM on large datasets
		query += ` LIMIT 1000`
	}

	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying digests: %w", err)
	}
	defer rows.Close()

	var digests []Digest
	for rows.Next() {
		var d Digest
		if err := rows.Scan(&d.ID, &d.ChannelID, &d.PeriodFrom, &d.PeriodTo, &d.Type,
			&d.Summary, &d.Topics, &d.Decisions, &d.ActionItems, &d.PeopleSignals, &d.Situations, &d.RunningSummary,
			&d.MessageCount, &d.Model, &d.InputTokens, &d.OutputTokens, &d.CostUSD, &d.CreatedAt, &d.ReadAt); err != nil {
			return nil, fmt.Errorf("scanning digest: %w", err)
		}
		digests = append(digests, d)
	}
	return digests, rows.Err()
}

// GetDigestsOverlapping returns channel digests whose time range overlaps [from, to].
// A digest overlaps if period_to >= from AND period_from <= to.
func (db *DB) GetDigestsOverlapping(digestType string, from, to float64) ([]Digest, error) {
	query := `SELECT id, channel_id, period_from, period_to, type, summary, topics, decisions, action_items, people_signals, situations, running_summary, message_count, model, input_tokens, output_tokens, cost_usd, created_at, read_at
		FROM digests WHERE type = ? AND period_to >= ? AND period_from <= ?
		ORDER BY period_to DESC, period_from DESC LIMIT 1000`
	rows, err := db.Query(query, digestType, from, to)
	if err != nil {
		return nil, fmt.Errorf("querying overlapping digests: %w", err)
	}
	defer rows.Close()

	var digests []Digest
	for rows.Next() {
		var d Digest
		if err := rows.Scan(&d.ID, &d.ChannelID, &d.PeriodFrom, &d.PeriodTo, &d.Type,
			&d.Summary, &d.Topics, &d.Decisions, &d.ActionItems, &d.PeopleSignals, &d.Situations, &d.RunningSummary,
			&d.MessageCount, &d.Model, &d.InputTokens, &d.OutputTokens, &d.CostUSD, &d.CreatedAt, &d.ReadAt); err != nil {
			return nil, fmt.Errorf("scanning digest: %w", err)
		}
		digests = append(digests, d)
	}
	return digests, rows.Err()
}

// GetDigestsCreatedAfter returns channel digests created after the given ISO timestamp.
// Used by the tracks pipeline to only process newly generated digests (not re-process old ones).
func (db *DB) GetDigestsCreatedAfter(digestType, sinceISO string) ([]Digest, error) {
	query := `SELECT id, channel_id, period_from, period_to, type, summary, topics, decisions, action_items, people_signals, situations, running_summary, message_count, model, input_tokens, output_tokens, cost_usd, created_at, read_at
		FROM digests WHERE type = ? AND created_at > ?
		ORDER BY created_at DESC LIMIT 1000`
	rows, err := db.Query(query, digestType, sinceISO)
	if err != nil {
		return nil, fmt.Errorf("querying digests created after %s: %w", sinceISO, err)
	}
	defer rows.Close()

	var digests []Digest
	for rows.Next() {
		var d Digest
		if err := rows.Scan(&d.ID, &d.ChannelID, &d.PeriodFrom, &d.PeriodTo, &d.Type,
			&d.Summary, &d.Topics, &d.Decisions, &d.ActionItems, &d.PeopleSignals, &d.Situations, &d.RunningSummary,
			&d.MessageCount, &d.Model, &d.InputTokens, &d.OutputTokens, &d.CostUSD, &d.CreatedAt, &d.ReadAt); err != nil {
			return nil, fmt.Errorf("scanning digest: %w", err)
		}
		digests = append(digests, d)
	}
	return digests, rows.Err()
}

// GetLatestDigest returns the most recent digest for a channel and type,
// or nil if none exists.
func (db *DB) GetLatestDigest(channelID, digestType string) (*Digest, error) {
	var d Digest
	err := db.QueryRow(`SELECT id, channel_id, period_from, period_to, type, summary, topics, decisions, action_items, people_signals, situations, running_summary, message_count, model, input_tokens, output_tokens, cost_usd, created_at, read_at
		FROM digests WHERE channel_id = ? AND type = ?
		ORDER BY period_to DESC LIMIT 1`, channelID, digestType).
		Scan(&d.ID, &d.ChannelID, &d.PeriodFrom, &d.PeriodTo, &d.Type,
			&d.Summary, &d.Topics, &d.Decisions, &d.ActionItems, &d.PeopleSignals, &d.Situations, &d.RunningSummary,
			&d.MessageCount, &d.Model, &d.InputTokens, &d.OutputTokens, &d.CostUSD, &d.CreatedAt, &d.ReadAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("getting latest digest: %w", err)
	}
	return &d, nil
}

// GetDigestByID returns a single digest by its ID.
func (db *DB) GetDigestByID(id int) (*Digest, error) {
	var d Digest
	err := db.QueryRow(`SELECT id, channel_id, period_from, period_to, type, summary, topics, decisions, action_items, people_signals, situations, running_summary, message_count, model, input_tokens, output_tokens, cost_usd, created_at, read_at
		FROM digests WHERE id = ?`, id).
		Scan(&d.ID, &d.ChannelID, &d.PeriodFrom, &d.PeriodTo, &d.Type,
			&d.Summary, &d.Topics, &d.Decisions, &d.ActionItems, &d.PeopleSignals, &d.Situations, &d.RunningSummary,
			&d.MessageCount, &d.Model, &d.InputTokens, &d.OutputTokens, &d.CostUSD, &d.CreatedAt, &d.ReadAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("getting digest by id: %w", err)
	}
	return &d, nil
}

// MarkDigestRead sets a single digest's read_at to now, idempotently (already-read
// rows are left untouched). Used by the catch-up acknowledge cascade.
func (db *DB) MarkDigestRead(id int) error {
	_, err := db.Exec(`UPDATE digests SET read_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ? AND read_at IS NULL`, id)
	if err != nil {
		return fmt.Errorf("marking digest %d read: %w", id, err)
	}
	// Cascade: a read digest implies its decisions are read. The Decisions feed
	// counts unread as total − COUNT(decision_reads), so without this rows read
	// via catch-up would stay stuck in that count. Mirrors the Desktop
	// markAllDecisionsRead helper. Idempotent via the (digest_id, decision_idx) PK.
	if err := db.markDigestDecisionsRead(id); err != nil {
		return err
	}
	return nil
}

// ResetDigestReadAt clears a digest's read_at back to unread. Used only by the
// daily rollup's regeneration path: when its content genuinely changes
// underneath a prior read, the owner should see it as unread again.
func (db *DB) ResetDigestReadAt(id int64) error {
	_, err := db.Exec(`UPDATE digests SET read_at = NULL WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("resetting read_at for digest %d: %w", id, err)
	}
	return nil
}

// markDigestDecisionsRead inserts a decision_reads row for every decision index
// in the digest's decisions JSON array. Best-effort on malformed JSON: the digest
// read itself stands and a corrupt decisions blob is skipped rather than failing.
func (db *DB) markDigestDecisionsRead(digestID int) error {
	var decisionsJSON string
	err := db.QueryRow(`SELECT decisions FROM digests WHERE id = ?`, digestID).Scan(&decisionsJSON)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("loading decisions for digest %d: %w", digestID, err)
	}
	if decisionsJSON == "" || decisionsJSON == "[]" {
		return nil
	}
	var decisions []json.RawMessage
	if err := json.Unmarshal([]byte(decisionsJSON), &decisions); err != nil {
		slog.Warn("skipping decision read-cascade: malformed decisions JSON", "digest_id", digestID, "err", err)
		return nil
	}
	for idx := range decisions {
		if _, err := db.Exec(
			`INSERT INTO decision_reads (digest_id, decision_idx) VALUES (?, ?) ON CONFLICT DO NOTHING`,
			digestID, idx,
		); err != nil {
			return fmt.Errorf("marking decision %d of digest %d read: %w", idx, digestID, err)
		}
	}
	return nil
}

// DeleteDigestsOlderThan removes digests with period_to before the given Unix timestamp.
func (db *DB) DeleteDigestsOlderThan(beforeUnix float64) (int64, error) {
	res, err := db.Exec(`DELETE FROM digests WHERE period_to < ?`, beforeUnix)
	if err != nil {
		return 0, fmt.Errorf("deleting old digests: %w", err)
	}
	return res.RowsAffected()
}

// DeduplicateDailyDigests removes duplicate daily/weekly rollup digests,
// keeping only the newest one per (channel_id, type, date(period_from)).
// This cleans up duplicates created when period_to was not normalized.
func (db *DB) DeduplicateDailyDigests() (int64, error) {
	res, err := db.Exec(`DELETE FROM digests WHERE id NOT IN (
		SELECT MAX(id) FROM digests
		WHERE type IN ('daily', 'weekly')
		GROUP BY channel_id, type, CAST(period_from AS INTEGER) / 86400
	) AND type IN ('daily', 'weekly')`)
	if err != nil {
		return 0, fmt.Errorf("deduplicating daily digests: %w", err)
	}
	return res.RowsAffected()
}

// DeduplicateChannelDigests removes duplicate channel digests created when
// period_from differs by seconds due to repeated pipeline runs.
// A digest goes when a newer one of the channel starts and ends in the same
// minutes and covers some of the same time. Digests that follow each other
// within a minute are pieces of one window, not duplicates.
func (db *DB) DeduplicateChannelDigests() (int64, error) {
	res, err := db.Exec(`DELETE FROM digests WHERE id IN (
		SELECT d.id FROM digests d JOIN digests n
			ON n.channel_id = d.channel_id AND n.type = d.type AND n.id > d.id
			AND n.period_from >= CAST(d.period_from AS INTEGER) / 60 * 60
			AND n.period_from < CAST(d.period_from AS INTEGER) / 60 * 60 + 60
			AND CAST(n.period_to AS INTEGER) / 60 = CAST(d.period_to AS INTEGER) / 60
		WHERE d.type = 'channel'
			AND (n.period_from = d.period_from OR (n.period_from < d.period_to AND d.period_from < n.period_to))
	)`)
	if err != nil {
		return 0, fmt.Errorf("deduplicating channel digests: %w", err)
	}
	return res.RowsAffected()
}

// DigestStats holds aggregate usage statistics for digests.
type DigestStats struct {
	TotalDigests  int
	TotalMessages int
	InputTokens   int
	OutputTokens  int
	CostUSD       float64
}

// GetDigestStats returns aggregate stats for digests matching the filter.
func (db *DB) GetDigestStats(f DigestFilter) (DigestStats, error) {
	query := `SELECT COUNT(*), COALESCE(SUM(message_count),0), COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0), COALESCE(SUM(cost_usd),0) FROM digests`
	conditions, args := digestFilterConditions(f)
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}

	var s DigestStats
	err := db.QueryRow(query, args...).Scan(&s.TotalDigests, &s.TotalMessages, &s.InputTokens, &s.OutputTokens, &s.CostUSD)
	if err != nil {
		return s, fmt.Errorf("querying digest stats: %w", err)
	}
	return s, nil
}

// ChannelsWithNewMessages returns channel IDs that have messages after the given
// Unix timestamp. Used to determine which channels need new digests.
func (db *DB) ChannelsWithNewMessages(sinceUnix float64) ([]string, error) {
	rows, err := db.Query(`SELECT DISTINCT channel_id FROM messages WHERE ts_unix > ? ORDER BY channel_id`, sinceUnix)
	if err != nil {
		return nil, fmt.Errorf("querying channels with new messages: %w", err)
	}
	defer rows.Close()

	var channels []string
	for rows.Next() {
		var ch string
		if err := rows.Scan(&ch); err != nil {
			return nil, fmt.Errorf("scanning channel id: %w", err)
		}
		channels = append(channels, ch)
	}
	return channels, rows.Err()
}

// ChannelDigestCandidate is one channel holding messages that its own channel
// digests have not covered yet.
type ChannelDigestCandidate struct {
	ChannelID string
	// NewestMessageTS is the newest message ts_unix in the channel at or before
	// the `to` bound — the newest message a load over the same bound can serve.
	NewestMessageTS float64
	// LastDigestTo is the channel's own latest channel-digest period_to,
	// or 0 when the channel has never been digested.
	LastDigestTo float64
	// ConsideredTS is channels.digest_considered_ts — the newest message the
	// channel has had rendered into a successful AI call, or 0 when never.
	// A channel the model keeps declining advances this and not LastDigestTo.
	ConsideredTS float64
}

// ChannelsWithUndigestedMessages returns one candidate per channel whose newest
// message is later than that channel's OWN high-water mark — the later of
// MAX(digests.period_to) for type 'channel' ("digested through") and
// channels.digest_considered_ts ("considered through"). A channel with neither
// is compared against neverDigestedSince instead — the first-run
// initial-history lookback.
//
// This is the per-channel replacement for selecting channels against one global
// "since" scalar: a channel whose digest failed, was capped out by the per-run
// batch budget, or was skipped by the cooldown keeps its own older high-water
// mark, so its messages are offered again next cycle instead of falling below a
// window start that some other channel's success moved.
//
// The HAVING clause mirrors digest.channelDigestSince minus its fast-forward
// floor; the floor only ever raises the window start, so this pre-filter can
// never drop a channel the caller would keep.
//
// `to` MUST be the same upper bound the caller then loads with. Without it this
// query would offer a channel whose only newer message the load cannot serve —
// a message whose Slack-assigned ts_unix is ahead of the local clock, through
// skew or a sync race — and the window would either load empty or re-render the
// same second every cycle, writing a zero-width digest row each time. A
// discovery query and a loader that disagree about which messages exist is the
// shape this whole change exists to remove, so they take the same bound.
func (db *DB) ChannelsWithUndigestedMessages(neverDigestedSince, to float64) ([]ChannelDigestCandidate, error) {
	rows, err := db.Query(`
		SELECT m.channel_id, MAX(m.ts_unix), COALESCE(d.period_to, 0), COALESCE(c.digest_considered_ts, 0)
		FROM messages m
		LEFT JOIN (
			SELECT channel_id, MAX(period_to) AS period_to
			FROM digests
			WHERE type = 'channel'
			GROUP BY channel_id
		) d ON d.channel_id = m.channel_id
		LEFT JOIN channels c ON c.id = m.channel_id
		WHERE m.ts_unix <= ?
		-- Group by the channel alone: both joins match at most one row per
		-- channel, so the bare d/c columns are functionally dependent on it.
		-- Adding them to the GROUP BY costs two temp B-trees (one for the group,
		-- one for the order) on a query that runs every digest cycle.
		GROUP BY m.channel_id
		HAVING MAX(m.ts_unix) > CASE
			WHEN max(COALESCE(d.period_to, 0), COALESCE(c.digest_considered_ts, 0)) > 0
			THEN max(COALESCE(d.period_to, 0), COALESCE(c.digest_considered_ts, 0))
			ELSE ? END
		ORDER BY m.channel_id`, to, neverDigestedSince)
	if err != nil {
		return nil, fmt.Errorf("querying channels with undigested messages: %w", err)
	}
	defer rows.Close()

	var candidates []ChannelDigestCandidate
	for rows.Next() {
		var c ChannelDigestCandidate
		if err := rows.Scan(&c.ChannelID, &c.NewestMessageTS, &c.LastDigestTo, &c.ConsideredTS); err != nil {
			return nil, fmt.Errorf("scanning channel digest candidate: %w", err)
		}
		candidates = append(candidates, c)
	}
	return candidates, rows.Err()
}

// ChannelRangeCandidate is one channel holding messages inside a history
// backfill range, with its digest progress inside that same range.
type ChannelRangeCandidate struct {
	ChannelID         string
	NewestInRange     float64 // newest message ts in (from, to]
	LastDigestInRange float64 // max channel-digest period_to with period_to in (from, to], 0 if none
}

// ChannelsWithMessagesInRange returns one candidate per channel of one Slack
// account holding messages in (from, to]. It is the backfill's discovery
// query. A backfill row belongs to one account, so only channels whose
// namespaced id ("<account>:<raw>", see 00048) carries that account's prefix
// count. A backfill range sits below every forward mark, so a channel's
// progress inside it is read from digests ending inside the range only — the
// channel's overall MAX(period_to) (the forward mark) would hide the whole
// range.
func (db *DB) ChannelsWithMessagesInRange(slackAccountID int64, from, to float64) ([]ChannelRangeCandidate, error) {
	prefix := strconv.FormatInt(slackAccountID, 10) + ":"
	rows, err := db.Query(`
		SELECT m.channel_id, MAX(m.ts_unix),
		       COALESCE((SELECT MAX(d.period_to) FROM digests d
		                 WHERE d.type = 'channel' AND d.channel_id = m.channel_id
		                   AND d.period_to > ? AND d.period_to <= ?), 0)
		FROM messages m
		WHERE m.ts_unix > ? AND m.ts_unix <= ?
		  AND substr(m.channel_id, 1, ?) = ?
		GROUP BY m.channel_id
		ORDER BY m.channel_id`, from, to, from, to, len(prefix), prefix)
	if err != nil {
		return nil, fmt.Errorf("querying channels with messages in range: %w", err)
	}
	defer rows.Close()

	var candidates []ChannelRangeCandidate
	for rows.Next() {
		var c ChannelRangeCandidate
		if err := rows.Scan(&c.ChannelID, &c.NewestInRange, &c.LastDigestInRange); err != nil {
			return nil, fmt.Errorf("querying channels with messages in range: %w", err)
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("querying channels with messages in range: %w", err)
	}
	return candidates, nil
}

// ChannelDigestPeriod is one channel digest's id and its period
// (From, To], the messages it was written from.
type ChannelDigestPeriod struct {
	ID        int64
	ChannelID string
	From, To  float64
}

// ChannelDigestsOverlapping returns every channel digest of the Slack
// account's channels (namespaced ids, see ChannelsWithMessagesInRange) whose
// period (period_from, period_to] overlaps (from, to], ordered by channel and
// period_from.
func (db *DB) ChannelDigestsOverlapping(slackAccountID int64, from, to float64) ([]ChannelDigestPeriod, error) {
	prefix := strconv.FormatInt(slackAccountID, 10) + ":"
	rows, err := db.Query(`SELECT id, channel_id, period_from, period_to FROM digests
		WHERE type = 'channel' AND period_from < ? AND period_to > ?
		  AND substr(channel_id, 1, ?) = ?
		ORDER BY channel_id, period_from`, to, from, len(prefix), prefix)
	if err != nil {
		return nil, fmt.Errorf("querying channel digests in range: %w", err)
	}
	defer rows.Close()
	var out []ChannelDigestPeriod
	for rows.Next() {
		var d ChannelDigestPeriod
		if err := rows.Scan(&d.ID, &d.ChannelID, &d.From, &d.To); err != nil {
			return nil, fmt.Errorf("querying channel digests in range: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("querying channel digests in range: %w", err)
	}
	return out, nil
}

// MaxDigestID returns the highest digests.id, 0 for an empty table. Ids are
// AUTOINCREMENT, so a digest written later always has a higher one.
func (db *DB) MaxDigestID() (int64, error) {
	var id int64
	if err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM digests`).Scan(&id); err != nil {
		return 0, fmt.Errorf("reading the highest digest id: %w", err)
	}
	return id, nil
}

// ChannelMessageTimesInRange returns, per channel of the Slack account, the
// ts_unix of each of its messages in (from, to], ascending.
func (db *DB) ChannelMessageTimesInRange(slackAccountID int64, from, to float64) (map[string][]float64, error) {
	prefix := strconv.FormatInt(slackAccountID, 10) + ":"
	rows, err := db.Query(`SELECT channel_id, ts_unix FROM messages
		WHERE ts_unix > ? AND ts_unix <= ? AND substr(channel_id, 1, ?) = ?
		ORDER BY channel_id, ts_unix`, from, to, len(prefix), prefix)
	if err != nil {
		return nil, fmt.Errorf("querying message times in range: %w", err)
	}
	defer rows.Close()
	out := map[string][]float64{}
	for rows.Next() {
		var ch string
		var ts float64
		if err := rows.Scan(&ch, &ts); err != nil {
			return nil, fmt.Errorf("querying message times in range: %w", err)
		}
		out[ch] = append(out[ch], ts)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("querying message times in range: %w", err)
	}
	return out, nil
}

// ChannelForwardMarks returns, for each channel of the Slack account that
// has one, the high-water mark the forward digest starts after: the later of
// its newest channel digest's period_to and channels.digest_considered_ts
// (the mark ChannelsWithUndigestedMessages compares against). A channel with
// neither is absent; the forward digest starts it at the first-run lookback.
func (db *DB) ChannelForwardMarks(slackAccountID int64) (map[string]float64, error) {
	prefix := strconv.FormatInt(slackAccountID, 10) + ":"
	rows, err := db.Query(`SELECT channel_id, MAX(mark) FROM (
			SELECT channel_id, MAX(period_to) AS mark FROM digests
			WHERE type = 'channel' AND substr(channel_id, 1, ?) = ?
			GROUP BY channel_id
			UNION ALL
			SELECT id, digest_considered_ts FROM channels
			WHERE digest_considered_ts > 0 AND substr(id, 1, ?) = ?
		) GROUP BY channel_id`, len(prefix), prefix, len(prefix), prefix)
	if err != nil {
		return nil, fmt.Errorf("querying channel forward marks: %w", err)
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var ch string
		var mark float64
		if err := rows.Scan(&ch, &mark); err != nil {
			return nil, fmt.Errorf("querying channel forward marks: %w", err)
		}
		out[ch] = mark
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("querying channel forward marks: %w", err)
	}
	return out, nil
}

// GetDigestDecisionsForChannel returns individual decisions from digests
// that overlap with the given channel and time window.
// Decisions are parsed from the JSON decisions field of each digest.
func (db *DB) GetDigestDecisionsForChannel(channelID string, periodFrom, periodTo float64) ([]DigestDecisionRow, error) {
	// Look up channel name BEFORE opening the query cursor to avoid
	// deadlock on single-connection (in-memory) databases.
	channelName := channelID
	if name, err := db.ChannelNameByID(channelID); err == nil && name != "" {
		channelName = name
	}

	rows, err := db.Query(`SELECT id, channel_id, period_to, decisions
		FROM digests
		WHERE (channel_id = ? OR channel_id = '')
		  AND period_from <= ? AND period_to >= ?
		  AND decisions != '[]' AND decisions != ''
		ORDER BY period_to DESC LIMIT 10`,
		channelID, periodTo, periodFrom)
	if err != nil {
		return nil, fmt.Errorf("querying digest decisions: %w", err)
	}
	defer rows.Close()

	var result []DigestDecisionRow
	for rows.Next() {
		var dID int
		var chID, decisionsJSON string
		var pTo float64
		if err := rows.Scan(&dID, &chID, &pTo, &decisionsJSON); err != nil {
			return nil, fmt.Errorf("scanning digest decision row: %w", err)
		}

		// Parse JSON array of decisions.
		type decisionEntry struct {
			Text       string `json:"text"`
			By         string `json:"by"`
			Importance string `json:"importance"`
		}
		var decisions []decisionEntry
		if err := json.Unmarshal([]byte(decisionsJSON), &decisions); err != nil {
			continue // skip malformed JSON
		}

		for _, d := range decisions {
			entry := d.Text
			if d.By != "" {
				entry += " (by " + d.By + ")"
			}
			if d.Importance != "" {
				entry += " [" + d.Importance + "]"
			}
			result = append(result, DigestDecisionRow{
				DigestID:    dID,
				ChannelName: channelName,
				PeriodTo:    pTo,
				Decision:    entry,
			})
		}
	}
	return result, rows.Err()
}

// RunningSummaryResult holds the running summary and its age in days.
type RunningSummaryResult struct {
	Summary string
	AgeDays float64
}

// GetLatestRunningSummaryWithAge returns the running_summary from the most recent
// digest for the given channel/type, along with how many days old it is.
// Returns nil if no digest with a non-empty running_summary exists.
func (db *DB) GetLatestRunningSummaryWithAge(channelID, digestType string) (*RunningSummaryResult, error) {
	var summary, createdAt string
	err := db.QueryRow(`SELECT running_summary, created_at FROM digests
		WHERE channel_id = ? AND type = ? AND running_summary != ''
		ORDER BY period_to DESC LIMIT 1`, channelID, digestType).
		Scan(&summary, &createdAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("getting latest running summary: %w", err)
	}

	var ageDays float64
	if t, parseErr := time.Parse("2006-01-02T15:04:05Z", createdAt); parseErr == nil {
		ageDays = time.Since(t).Hours() / 24
	}

	return &RunningSummaryResult{Summary: summary, AgeDays: ageDays}, nil
}

// ResetRunningSummary clears the running_summary for all digests of the given
// channel and type. If channelID is empty, clears for all channels of that type.
// If digestType is also empty, clears all running summaries.
func (db *DB) ResetRunningSummary(channelID, digestType string) (int64, error) {
	query := `UPDATE digests SET running_summary = '' WHERE running_summary != ''`
	var args []any

	if channelID != "" {
		query += ` AND channel_id = ?`
		args = append(args, channelID)
	}
	if digestType != "" {
		query += ` AND type = ?`
		args = append(args, digestType)
	}

	res, err := db.Exec(query, args...)
	if err != nil {
		return 0, fmt.Errorf("resetting running summary: %w", err)
	}
	return res.RowsAffected()
}

// ChannelNameByID returns the channel name for a given channel ID.
func (db *DB) ChannelNameByID(channelID string) (string, error) {
	var name string
	err := db.QueryRow(`SELECT name FROM channels WHERE id = ?`, channelID).Scan(&name)
	return name, err
}

// InsertDigestTopics stores topics for a digest, replacing any existing ones.
func (db *DB) InsertDigestTopics(digestID int64, topics []DigestTopic) error {
	if len(topics) == 0 {
		return nil
	}

	// Delete existing topics for this digest (idempotent on re-upsert).
	if _, err := db.Exec(`DELETE FROM digest_topics WHERE digest_id = ?`, digestID); err != nil {
		return fmt.Errorf("deleting old digest topics: %w", err)
	}

	for i, t := range topics {
		ideas := t.Ideas
		if ideas == "" {
			ideas = "[]"
		}
		_, err := db.Exec(`INSERT INTO digest_topics (digest_id, idx, title, summary, decisions, action_items, situations, key_messages, ideas)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			digestID, i, t.Title, t.Summary, t.Decisions, t.ActionItems, t.Situations, t.KeyMessages, ideas)
		if err != nil {
			return fmt.Errorf("inserting digest topic %d: %w", i, err)
		}
	}

	// Populate digest_participants from topic situations.
	db.populateDigestParticipantsFromTopics(digestID)

	return nil
}

// GetDigestTopics returns all topics for a digest, ordered by idx.
func (db *DB) GetDigestTopics(digestID int) ([]DigestTopic, error) {
	rows, err := db.Query(`SELECT id, digest_id, idx, title, summary, decisions, action_items, situations, key_messages, ideas
		FROM digest_topics WHERE digest_id = ? ORDER BY idx`, digestID)
	if err != nil {
		return nil, fmt.Errorf("querying digest topics: %w", err)
	}
	defer rows.Close()

	var topics []DigestTopic
	for rows.Next() {
		var t DigestTopic
		if err := rows.Scan(&t.ID, &t.DigestID, &t.Idx, &t.Title, &t.Summary, &t.Decisions, &t.ActionItems, &t.Situations, &t.KeyMessages, &t.Ideas); err != nil {
			return nil, fmt.Errorf("scanning digest topic: %w", err)
		}
		topics = append(topics, t)
	}
	return topics, rows.Err()
}

// GetDigestTopicsByDigestIDs returns topics for multiple digests at once.
func (db *DB) GetDigestTopicsByDigestIDs(digestIDs []int) ([]DigestTopic, error) {
	if len(digestIDs) == 0 {
		return nil, nil
	}

	placeholders := make([]string, len(digestIDs))
	args := make([]any, len(digestIDs))
	for i, id := range digestIDs {
		placeholders[i] = "?"
		args[i] = id
	}

	rows, err := db.Query(fmt.Sprintf(`SELECT id, digest_id, idx, title, summary, decisions, action_items, situations, key_messages, ideas
		FROM digest_topics WHERE digest_id IN (%s) ORDER BY digest_id, idx`, strings.Join(placeholders, ",")), args...)
	if err != nil {
		return nil, fmt.Errorf("querying digest topics by IDs: %w", err)
	}
	defer rows.Close()

	var topics []DigestTopic
	for rows.Next() {
		var t DigestTopic
		if err := rows.Scan(&t.ID, &t.DigestID, &t.Idx, &t.Title, &t.Summary, &t.Decisions, &t.ActionItems, &t.Situations, &t.KeyMessages, &t.Ideas); err != nil {
			return nil, fmt.Errorf("scanning digest topic: %w", err)
		}
		topics = append(topics, t)
	}
	return topics, rows.Err()
}

// GetDigestTopicByID returns a single topic by its primary key.
func (db *DB) GetDigestTopicByID(topicID int) (*DigestTopic, error) {
	var t DigestTopic
	err := db.QueryRow(`SELECT id, digest_id, idx, title, summary, decisions, action_items, situations, key_messages, ideas
		FROM digest_topics WHERE id = ?`, topicID).
		Scan(&t.ID, &t.DigestID, &t.Idx, &t.Title, &t.Summary, &t.Decisions, &t.ActionItems, &t.Situations, &t.KeyMessages, &t.Ideas)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("getting digest topic by id: %w", err)
	}
	return &t, nil
}

// populateDigestParticipantsFromTopics extracts participants from all topic
// situations and inserts them into digest_participants with topic_id set.
func (db *DB) populateDigestParticipantsFromTopics(digestID int64) {
	topics, err := db.GetDigestTopics(int(digestID))
	if err != nil {
		slog.Warn("failed to get digest topics for participants", "digest_id", digestID, "error", err)
		return
	}

	// Delete existing participants for this digest.
	if _, err := db.Exec(`DELETE FROM digest_participants WHERE digest_id = ?`, digestID); err != nil {
		slog.Warn("failed to delete digest participants", "digest_id", digestID, "error", err)
	}

	for _, t := range topics {
		var situations []Situation
		if err := json.Unmarshal([]byte(t.Situations), &situations); err != nil {
			continue
		}
		for idx, s := range situations {
			for _, p := range s.Participants {
				if p.UserID != "" {
					if _, err := db.Exec(`INSERT OR IGNORE INTO digest_participants (digest_id, user_id, situation_idx, role, topic_id) VALUES (?, ?, ?, ?, ?)`,
						digestID, p.UserID, idx, p.Role, t.ID); err != nil {
						slog.Warn("failed to insert digest participant", "digest_id", digestID, "user_id", p.UserID, "error", err)
					}
				}
			}
		}
	}
}
