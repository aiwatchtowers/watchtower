package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// PurgeStep is one chunked statement of an account purge (board #601,
// PURGE-02). SQL deletes (or updates) at most `limit` rows of Table per run:
// the limit is bound as its last parameter, after Args. Every step is
// idempotent — its predicate reads the current state — so a purge that
// stopped half-way simply runs its list again from the top. Count is the
// step's count form (#1769, A4): the same predicate as SELECT count(*), with
// Args alone — PurgeLeft runs it after the last step.
type PurgeStep struct {
	Name  string
	Table string // the driving table, the one the limit applies to
	SQL   string
	Count string
	Args  []any
}

// Calendar events and calendars of a Google account that a purge (and
// DeleteGoogleAccount) removes: an event a meeting transcript or recap
// references is kept, and so is the calendar row still holding one (the
// DeleteStaleCalendarEvents guard, owner decision 14). The account id is the
// only parameter. accountCalendarEventsWhere is written unaliased against
// calendar_events, accountEmptyCalendarsWhere against calendar_calendars.
const (
	accountCalendarEventsWhere = `calendar_id IN (SELECT id FROM calendar_calendars WHERE account_id = ?)
		   AND NOT EXISTS (SELECT 1 FROM meeting_transcripts t WHERE t.event_id = calendar_events.id)
		   AND NOT EXISTS (SELECT 1 FROM meeting_recaps    r WHERE r.event_id = calendar_events.id)`
	accountEmptyCalendarsWhere = `account_id = ?
		   AND NOT EXISTS (SELECT 1 FROM calendar_events e WHERE e.calendar_id = calendar_calendars.id)`
)

// Inbox trigger types per source.
const (
	slackInboxTriggers    = `('mention','dm','thread_reply','reaction','stream','decision_made','briefing_ready')`
	calendarInboxTriggers = `('calendar_invite','calendar_time_change','calendar_cancelled')`
	jiraInboxTriggers     = `('jira_assigned','jira_comment_mention','jira_comment_watching','jira_status_change','jira_priority_change')`
	linearInboxTriggers   = `('linear_assigned','linear_comment_mention')`
)

// prefixRange returns the half-open key range [prefix, prefix with its final
// ':' bumped to ';') — every key that starts with prefix, matched as an index
// range ("1:" never matches "10:"). prefix must end with ':'.
func prefixRange(prefix string) (lo, hi string) {
	return prefix, prefix[:len(prefix)-1] + ";"
}

// purgeSteps accumulates the step list of one purge.
type purgeSteps []PurgeStep

// del adds a chunked DELETE of table's rows matching where (unaliased,
// against table itself).
func (s *purgeSteps) del(name, table, where string, args ...any) {
	*s = append(*s, PurgeStep{
		Name:  name,
		Table: table,
		SQL:   `DELETE FROM ` + table + ` WHERE rowid IN (SELECT rowid FROM ` + table + ` WHERE ` + where + ` LIMIT ?)`,
		Count: `SELECT count(*) FROM ` + table + ` WHERE ` + where,
		Args:  args,
	})
}

// delParent is del for a parent row whose knowledge rows are keyed by its id
// (#1769): the DELETE also needs guard (written against table, no
// parameters) — none of its knowledge rows left —, while the count form
// counts every parent row matching where, so a parent kept by a leftover is
// reported too.
func (s *purgeSteps) delParent(name, table, where, guard string, args ...any) {
	s.del(name, table, `(`+where+`) AND `+guard, args...)
	(*s)[len(*s)-1].Count = `SELECT count(*) FROM ` + table + ` WHERE ` + where
}

// inbox adds the inbox steps for the items matching scope (written against
// alias i of inbox_items): feedback on the situations whose every signal is
// such an item, those situations, feedback on the items, then the items
// (situation_signals cascade). Situations with any other signal are kept.
func (s *purgeSteps) inbox(scope string, args ...any) {
	twice := append(append([]any{}, args...), args...)
	doomed := `SELECT s.id FROM situations s
		WHERE EXISTS (SELECT 1 FROM situation_signals ss JOIN inbox_items i ON i.id = ss.inbox_item_id
		               WHERE ss.situation_id = s.id AND (` + scope + `))
		  AND NOT EXISTS (SELECT 1 FROM situation_signals ss JOIN inbox_items i ON i.id = ss.inbox_item_id
		               WHERE ss.situation_id = s.id AND NOT (` + scope + `))`
	s.del("situation feedback", "feedback",
		`entity_type = 'situation' AND entity_id IN (SELECT CAST(id AS TEXT) FROM (`+doomed+`))`, twice...)
	s.del("situations", "situations", `id IN (`+doomed+`)`, twice...)
	items := `SELECT i.id FROM inbox_items i WHERE ` + scope
	s.del("inbox feedback", "feedback",
		`entity_type = 'inbox' AND entity_id IN (SELECT CAST(id AS TEXT) FROM (`+items+`))`, args...)
	s.del("inbox items", "inbox_items", `id IN (`+items+`)`, args...)
}

// knowledge adds the steps for the knowledge-index documents under one key
// prefix of one KB source kind: the documents (kb_chunks cascade, kb_fts
// follows kb_chunks_ad), pending kb_dirty marks and the doc_links those
// documents made. Each is a primary-key range (kb_dirty is keyed by
// (source, key), doc_links by (from_kind, from_ref, …)), never a scan inside
// the write transaction. Documents are deleted directly: messages' kb_dirty
// trigger fires on UPDATE only (00139), so a deleted message would leave its
// document behind.
func (s *purgeSteps) knowledge(kind, prefix string) {
	lo, hi := prefixRange(prefix)
	s.del("knowledge documents "+prefix, "kb_documents", `id >= ? AND id < ?`, lo, hi)
	s.del("knowledge marks "+prefix, "kb_dirty", `source = ? AND key >= ? AND key < ?`, kind, lo, hi)
	s.del("document links "+prefix, "doc_links", `from_kind = ? AND from_ref >= ? AND from_ref < ?`, kind, lo, hi)
}

// freshSeenOfAccount is the predicate of what the fresh start remembered of
// one account (inbox_fresh_seen: source is the account's kind — google |
// imap | calendar | jira | linear —, then the account id). The rows go only
// with their account: a purge step, and the delete of a Google, mail or
// calendar account in its own transaction (deleteFreshSeenTx).
const freshSeenOfAccount = `source = ? AND account_id = ?`

// freshSeen adds the step for what the fresh start remembered of the
// account: its mail, events, issues and comments are deleted, so one fetched
// again later is new.
func (s *purgeSteps) freshSeen(source string, accountID int64) {
	s.del("fresh start records", "inbox_fresh_seen", freshSeenOfAccount, source, accountID)
}

// keptEventSeen is the predicate of what the fresh start remembered of the
// Google account's events that are still stored: the ones a wipe keeps for a
// recording. A row already under account 0 is left out, so a repeated step
// ends.
const keptEventSeen = `source = 'google' AND account_id = ? AND kind = 'event'
		   AND EXISTS (SELECT 1 FROM calendar_events e WHERE e.id = inbox_fresh_seen.ref)
		   AND NOT EXISTS (SELECT 1 FROM inbox_fresh_seen z
		                    WHERE z.source = 'google' AND z.account_id = 0 AND z.kind = 'event' AND z.ref = inbox_fresh_seen.ref)`

// keepEventSeen adds the step that moves those rows to account 0, the account
// of a calendar that names none: the kept event stays seen after its account
// is gone, and when another account takes its calendar. It runs after the
// step that deletes the account's events and before freshSeen.
func (s *purgeSteps) keepEventSeen(accountID int64) {
	*s = append(*s, PurgeStep{
		Name:  "fresh start records of kept events",
		Table: "inbox_fresh_seen",
		SQL: `UPDATE inbox_fresh_seen SET account_id = 0
			WHERE rowid IN (SELECT rowid FROM inbox_fresh_seen WHERE ` + keptEventSeen + ` LIMIT ?)`,
		Count: `SELECT count(*) FROM inbox_fresh_seen WHERE ` + keptEventSeen,
		Args:  []any{accountID},
	})
}

// keepEventSeenTx is keepEventSeen inside the transaction that deletes the
// account, after its events and before deleteFreshSeenTx.
func keepEventSeenTx(tx *sql.Tx, accountID int64) error {
	if _, err := tx.Exec(`UPDATE inbox_fresh_seen SET account_id = 0 WHERE `+keptEventSeen, accountID); err != nil {
		return fmt.Errorf("keeping the fresh start records of google account %d's kept events: %w", accountID, err)
	}
	return nil
}

// deleteFreshSeenTx deletes what the fresh start remembered of one account,
// inside the transaction that deletes the account.
func deleteFreshSeenTx(tx *sql.Tx, source string, accountID int64) error {
	if _, err := tx.Exec(`DELETE FROM inbox_fresh_seen WHERE `+freshSeenOfAccount, source, accountID); err != nil {
		return fmt.Errorf("deleting the fresh start records of %s account %d: %w", source, accountID, err)
	}
	return nil
}

// streamDigests adds the steps for one account's stream digests of kind
// (gmail | jira | linear): each digest's pending knowledge marks, then its
// knowledge documents, as key ranges (ids read by PurgeSteps outside any
// transaction) — the marks first, so a re-render cannot bring a document
// back after its step —, and its local model count, then the digests.
func (s *purgeSteps) streamDigests(kind string, accountID int64, ids []int64) {
	for _, id := range ids {
		lo, hi := prefixRange(fmt.Sprintf("stream_digest:%d:", id))
		s.del("stream digest marks", "kb_dirty", `source = 'stream_digest' AND key >= ? AND key < ?`, lo, hi)
		s.del("stream digest documents", "kb_documents", `id >= ? AND id < ?`, lo, hi)
		s.del("local ideas state", "ai_local_state", `tag = 'ideas.consolidate' AND item = ?`, fmt.Sprintf("stream digest %d", id))
	}
	if kind == "gmail" || kind == "jira" {
		s.del("extraction receipts", "ideas_extraction_windows", `source = ? AND account_id = ?`, kind, accountID)
	}
	// A digest goes only while none of its knowledge documents is left, in
	// the same statement: a purge resumed after this step re-reads the ids
	// above from the digests still here, so a leftover can never lose the
	// id its verify count needs (#1769).
	s.delParent("stream digests", "stream_digests", `source = ? AND account_id = ?`, `NOT EXISTS (
		SELECT 1 FROM kb_documents k WHERE k.id >= 'stream_digest:' || stream_digests.id || ':'
		                               AND k.id <  'stream_digest:' || stream_digests.id || ';')`, kind, accountID)
}

// extSpace is one Confluence space (ext_sources row) of a Jira account.
type extSpace struct {
	provider string
	id       int64
}

// purgeIDs reads the int64 column of query (one column, read only).
func (db *DB) purgeIDs(query string, args ...any) ([]int64, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (db *DB) streamDigestIDs(kind string, accountID int64) ([]int64, error) {
	ids, err := db.purgeIDs(`SELECT id FROM stream_digests WHERE source = ? AND account_id = ? ORDER BY id`, kind, accountID)
	if err != nil {
		return nil, fmt.Errorf("purge steps: reading %s stream digests of account %d: %w", kind, accountID, err)
	}
	return ids, nil
}

func (db *DB) extSpaces(jiraAccountID int64) ([]extSpace, error) {
	rows, err := db.Query(`SELECT provider, id FROM ext_sources WHERE jira_account_id = ? ORDER BY id`, jiraAccountID)
	if err != nil {
		return nil, fmt.Errorf("purge steps: reading the Confluence spaces of Jira account %d: %w", jiraAccountID, err)
	}
	defer rows.Close()
	var out []extSpace
	for rows.Next() {
		var sp extSpace
		if err := rows.Scan(&sp.provider, &sp.id); err != nil {
			return nil, fmt.Errorf("purge steps: reading the Confluence spaces of Jira account %d: %w", jiraAccountID, err)
		}
		out = append(out, sp)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("purge steps: reading the Confluence spaces of Jira account %d: %w", jiraAccountID, err)
	}
	return out, nil
}

// PurgeSteps returns the ordered step list that deletes everything
// attributable to one account without AI (spec Q2 (a)): raw rows, inbox items
// with their situations and learned rules, knowledge documents, and digests,
// tracks and people cards that belong to the account alone. AI text that mixes
// sources (briefings, recaps, ideas, memory, chats, automation outputs,
// transcripts) is kept, and so are cross-account digests and tracks.
// Dependents come before the rows their predicates read. The ids the
// knowledge steps need (stream digests, Confluence spaces) are read here,
// outside any write transaction; a resumed purge reads them again, and rows
// an earlier run already deleted simply have no steps any more.
func (db *DB) PurgeSteps(source string, accountID int64) ([]PurgeStep, error) {
	var s purgeSteps
	switch source {
	case "slack":
		slackSteps(&s, accountID)
	case "google":
		digests, err := db.streamDigestIDs("gmail", accountID)
		if err != nil {
			return nil, err
		}
		googleSteps(&s, accountID, digests)
	case "jira":
		digests, err := db.streamDigestIDs("jira", accountID)
		if err != nil {
			return nil, err
		}
		spaces, err := db.extSpaces(accountID)
		if err != nil {
			return nil, err
		}
		jiraSteps(&s, accountID, digests, spaces)
	case "linear":
		digests, err := db.streamDigestIDs("linear", accountID)
		if err != nil {
			return nil, err
		}
		linearSteps(&s, accountID, digests)
	default:
		return nil, fmt.Errorf("purge steps: unknown source %q", source)
	}
	aohPurgeSteps(&s, source, accountID)
	return s, nil
}

func slackSteps(s *purgeSteps, id int64) {
	lo, hi := prefixRange(fmt.Sprintf("%d:", id))
	inRange := func(col string) string { return col + ` >= ? AND ` + col + ` < ?` }

	// Image and link descriptions before their messages, so the chunk limit
	// bounds them (the media_items cascade would delete them uncounted).
	// Their kb_dirty marks go with the knowledge steps below.
	s.del("media items", "media_items", inRange("slack_channel_id"), lo, hi)
	// Raw rows, heaviest first; FTS follows messages via messages_ad.
	s.del("messages", "messages", inRange("channel_id"), lo, hi)
	s.del("reactions", "reactions", inRange("channel_id"), lo, hi)
	s.del("files", "files", inRange("message_channel_id"), lo, hi)

	// Inbox: Slack trigger types in the account's namespace (memory dispute
	// items, channel_id 'memory', and briefing items are outside it).
	s.inbox(`i.trigger_type IN `+slackInboxTriggers+` AND i.channel_id >= ? AND i.channel_id < ?`, lo, hi)
	chLo, chHi := prefixRange(fmt.Sprintf("channel:%d:", id))
	sdLo, sdHi := prefixRange(fmt.Sprintf("sender:%d:", id))
	s.del("learned rules", "inbox_learned_rules", `(scope_key >= ? AND scope_key < ?) OR (scope_key >= ? AND scope_key < ?)`,
		chLo, chHi, sdLo, sdHi)

	// Channel digests of the account (cross-channel digests have
	// channel_id '' and stay); topics, participants, reads cascade.
	digestsOfAccount := `SELECT id FROM digests WHERE channel_id >= ? AND channel_id < ?`
	s.del("digest documents", "kb_documents", `id IN (SELECT 'digest:' || t.digest_id || ':' || t.idx
		FROM digest_topics t JOIN digests d ON d.id = t.digest_id WHERE d.channel_id >= ? AND d.channel_id < ?)`, lo, hi)
	s.del("digest feedback", "feedback", `(entity_type = 'digest' AND entity_id IN (SELECT CAST(id AS TEXT) FROM (`+digestsOfAccount+`)))
		OR (entity_type = 'decision' AND substr(entity_id, 1, instr(entity_id, ':') - 1) IN (SELECT CAST(id AS TEXT) FROM (`+digestsOfAccount+`)))`,
		lo, hi, lo, hi)
	// Topics the local model failed at in ideas, while the topics still tell
	// whose they are.
	s.del("local ideas state", "ai_local_state", `tag = 'ideas.consolidate' AND item IN (SELECT 'digest topic ' || t.id
		FROM digest_topics t JOIN digests d ON d.id = t.digest_id WHERE d.channel_id >= ? AND d.channel_id < ?)`, lo, hi)
	s.del("digests", "digests", inRange("channel_id"), lo, hi)

	// Tracks whose every channel belongs to the account; events and states
	// cascade. A track spanning two accounts stays.
	tracksOfAccount := `json_valid(channel_ids) AND json_array_length(channel_ids) > 0
		AND NOT EXISTS (SELECT 1 FROM json_each(tracks.channel_ids) j WHERE NOT (j.value >= ? AND j.value < ?))`
	s.del("track feedback", "feedback", `entity_type = 'track' AND entity_id IN (SELECT CAST(id AS TEXT) FROM tracks WHERE `+tracksOfAccount+`)`, lo, hi)
	s.del("tracks", "tracks", tracksOfAccount, lo, hi)

	// People of the account.
	s.del("user analysis feedback", "feedback", `entity_type = 'user_analysis' AND entity_id IN
		(SELECT CAST(id AS TEXT) FROM user_analyses WHERE user_id >= ? AND user_id < ?)`, lo, hi)
	s.del("user analyses", "user_analyses", inRange("user_id"), lo, hi)
	s.del("people cards", "people_cards", inRange("user_id"), lo, hi)
	s.del("people card exclusions", "people_card_exclusions", inRange("user_id"), lo, hi)
	s.del("user interactions", "user_interactions", `(user_a >= ? AND user_a < ?) OR (user_b >= ? AND user_b < ?)`, lo, hi, lo, hi)

	// Channel digests, the same for tracks, and reactions the local model
	// failed at, and people who wait for it: their items start with the
	// namespaced channel or user id.
	s.del("local model state", "ai_local_state",
		`tag IN ('digest.channel', 'tracks.extract_batch', 'reactioncmd.command', 'people.reduce') AND item >= ? AND item < ?`, lo, hi)

	// Account-keyed ledgers and links.
	s.del("issue links", "issue_slack_links", inRange("channel_id"), lo, hi)
	s.del("reaction commands", "reaction_commands", `account_id = ?`, id)
	s.del("reaction events", "reaction_events", `account_id = ?`, id)
	s.del("reminders", "reminders", `account_id = ?`, id)

	// Sync state and settings, then the directory rows.
	s.del("sync state", "sync_state", inRange("channel_id"), lo, hi)
	s.del("watch list", "watch_list", inRange("entity_id"), lo, hi)
	s.del("channel settings", "channel_settings", inRange("channel_id"), lo, hi)
	s.del("user checkpoints", "user_checkpoints", inRange("id"), lo, hi)
	s.del("users", "users", inRange("id"), lo, hi)
	s.del("channels", "channels", inRange("id"), lo, hi)

	s.knowledge("slack", fmt.Sprintf("slack:thread:%d:", id))
	s.knowledge("slack", fmt.Sprintf("slack:day:%d:", id))
	s.del("history daily receipts", "history_backfill_daily", `account_id = ?`, id)
	s.del("history considered receipts", "history_backfill_considered", `account_id = ?`, id)
	s.del("history backfill", "history_backfill", `source_kind = 'slack' AND account_id = ?`, id)
}

func googleSteps(s *purgeSteps, id int64, digests []int64) {
	gmailPrefix := GmailChannelPrefix(id) + ":"
	gLo, gHi := prefixRange(gmailPrefix)

	// Descriptions before their mail (see slackSteps).
	s.del("media items", "media_items", `gmail_account_id = ?`, id)
	s.del("gmail messages", "gmail_messages", `account_id = ?`, id)

	// Inbox: the account's Gmail threads and the calendar items of the events
	// this purge deletes — before those events go.
	eventsOfAccount := `SELECT id FROM calendar_events WHERE ` + accountCalendarEventsWhere
	s.inbox(`(i.channel_id >= ? AND i.channel_id < ?)
		OR (i.trigger_type IN `+calendarInboxTriggers+` AND i.channel_id IN (`+eventsOfAccount+`))`, gLo, gHi, id)
	rLo, rHi := prefixRange("channel:" + gmailPrefix)
	s.del("learned rules", "inbox_learned_rules", `scope_key >= ? AND scope_key < ?`, rLo, rHi)

	// Calendar: prep cache and knowledge documents of the events first, then
	// the events, the emptied calendars, and the kept calendars detached.
	s.del("meeting prep", "meeting_prep_cache", `event_id IN (`+eventsOfAccount+`)`, id)
	s.del("calendar documents", "kb_documents", `id IN (SELECT 'calendar:' || id FROM calendar_events WHERE `+accountCalendarEventsWhere+`)`, id)
	s.del("calendar events", "calendar_events", accountCalendarEventsWhere, id)
	s.del("calendars", "calendar_calendars", accountEmptyCalendarsWhere, id)
	*s = append(*s, PurgeStep{
		Name:  "detach kept calendars",
		Table: "calendar_calendars",
		SQL: `UPDATE calendar_calendars SET account_id = NULL, is_selected = 0
			WHERE rowid IN (SELECT rowid FROM calendar_calendars WHERE account_id = ? LIMIT ?)`,
		Count: `SELECT count(*) FROM calendar_calendars WHERE account_id = ?`,
		Args:  []any{id},
	})

	// Mail threads the local model failed at in memory: their items start with
	// the account's id.
	lo, hi := prefixRange(fmt.Sprintf("%d:", id))
	s.del("local model state", "ai_local_state",
		`tag = 'memory.extract_email_episodes' AND item >= ? AND item < ?`, lo, hi)
	// In ideas they start with the thread's ref tag, gmail:<account>:<thread>.
	s.del("local ideas state", "ai_local_state",
		`tag = 'ideas.digest_email' AND item >= ? AND item < ?`, gLo, gHi)

	s.keepEventSeen(id)
	s.freshSeen("google", id)
	s.streamDigests("gmail", id, digests)
	s.knowledge("gmail", gmailPrefix)
	s.del("history backfill", "history_backfill", `source_kind = 'gmail' AND account_id = ?`, id)
}

func jiraSteps(s *purgeSteps, id int64, digests []int64, spaces []extSpace) {
	// Jira inbox items carry the issue key only: an item is the account's
	// when its key is one of the account's issues and of no other account's.
	// Before the issues go.
	s.inbox(`i.trigger_type IN `+jiraInboxTriggers+`
		AND i.channel_id IN (SELECT key FROM jira_issues WHERE account_id = ?)
		AND i.channel_id NOT IN (SELECT key FROM jira_issues WHERE account_id != ?)`, id, id)

	for _, t := range []string{
		"jira_issue_changelog", "jira_comments", "jira_linked_issues", "jira_issue_links", "jira_issues",
		"jira_sprints", "jira_releases", "jira_board_field_map", "jira_boards", "jira_custom_fields",
		"jira_changelog_sync", "jira_sync_state",
	} {
		s.del(t, t, `account_id = ?`, id)
	}

	// The account's Confluence spaces: documents and comments, their
	// knowledge documents, marks and links (a key range per space), then the
	// source rows themselves.
	const accountSources = `(SELECT id FROM ext_sources WHERE jira_account_id = ?)`
	extOfAccount := `source_id IN ` + accountSources
	s.del("confluence media items", "media_items", `ext_source_id IN `+accountSources, id)
	s.del("confluence comments", "ext_comments", extOfAccount, id)
	s.del("confluence documents", "ext_documents", extOfAccount, id)
	for _, sp := range spaces {
		s.knowledge(sp.provider, fmt.Sprintf("%s:%d:", sp.provider, sp.id))
	}
	// A space goes only while none of its knowledge rows is left (see
	// streamDigests).
	spacePrefix := `ext_sources.provider || ':' || ext_sources.id`
	s.delParent("confluence spaces", "ext_sources", `jira_account_id = ?`, `
		NOT EXISTS (SELECT 1 FROM kb_documents k WHERE k.id >= `+spacePrefix+` || ':' AND k.id < `+spacePrefix+` || ';')
		AND NOT EXISTS (SELECT 1 FROM kb_dirty m WHERE m.source = ext_sources.provider
		                AND m.key >= `+spacePrefix+` || ':' AND m.key < `+spacePrefix+` || ';')
		AND NOT EXISTS (SELECT 1 FROM doc_links l WHERE l.from_kind = ext_sources.provider
		                AND l.from_ref >= `+spacePrefix+` || ':' AND l.from_ref < `+spacePrefix+` || ';')`, id)

	s.freshSeen("jira", id)
	s.streamDigests("jira", id, digests)
	s.knowledge("jira", fmt.Sprintf("jira:%d:", id))
	s.del("history backfill", "history_backfill", `source_kind = 'jira' AND account_id = ?`, id)
}

func linearSteps(s *purgeSteps, id int64, digests []int64) {
	s.inbox(`i.trigger_type IN `+linearInboxTriggers+`
		AND i.channel_id IN (SELECT key FROM linear_issues WHERE account_id = ?)
		AND i.channel_id NOT IN (SELECT key FROM linear_issues WHERE account_id != ?)`, id, id)
	for _, t := range []string{
		"linear_issue_history", "linear_comments", "linear_relations", "linear_issues", "linear_cycles",
		"linear_projects", "linear_labels", "linear_workflow_states", "linear_teams", "linear_sync_state",
	} {
		s.del(t, t, `account_id = ?`, id)
	}
	s.freshSeen("linear", id)
	s.streamDigests("linear", id, digests)
	s.knowledge("linear", fmt.Sprintf("linear:%d:", id))
}

// RunPurgeStep runs one chunk of step — one transaction, one statement, at
// most limit rows of the driving table — and returns the rows it affected.
// The caller repeats it until it returns 0.
func (db *DB) RunPurgeStep(ctx context.Context, step PurgeStep, limit int) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("purge step %s: %w", step.Name, err)
	}
	defer func() { _ = tx.Rollback() }() // no-op once committed
	res, err := tx.ExecContext(ctx, step.SQL, append(append([]any{}, step.Args...), limit)...)
	if err != nil {
		return 0, fmt.Errorf("purge step %s: %w", step.Name, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("purge step %s: %w", step.Name, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("purge step %s: %w", step.Name, err)
	}
	return n, nil
}

// PurgeLeft counts, per driving table, the rows steps still match (#1769,
// A4): each step's count form, in one read-only transaction under ctx. steps
// is the list the purge ran, read before its deletes, so the ids its
// knowledge steps carry (stream digests, Confluence spaces) are the original
// ones. Only tables with rows left are in the map; an empty map is a complete
// purge.
func (db *DB) PurgeLeft(ctx context.Context, steps []PurgeStep) (map[string]int64, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("purge verify: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // read only: nothing to commit
	left := map[string]int64{}
	for _, step := range steps {
		var n int64
		if err := tx.QueryRowContext(ctx, step.Count, step.Args...).Scan(&n); err != nil {
			return nil, fmt.Errorf("purge verify %s: %w", step.Name, err)
		}
		if n > 0 {
			left[step.Table] += n
		}
	}
	return left, nil
}

// purgeAccountFactsSQL is every account of the four sources with the facts
// the purge start guard reads.
const purgeAccountFactsSQL = `
SELECT 'slack' AS source, id, status, access_ok_at, revoked_at FROM slack_accounts
UNION ALL SELECT 'google', id, status, access_ok_at, revoked_at FROM google_accounts
UNION ALL SELECT 'jira', id, status, access_ok_at, revoked_at FROM jira_accounts
UNION ALL SELECT 'linear', id, status, access_ok_at, revoked_at FROM linear_accounts`

// StartAccountPurge moves a scheduled row to running and reports whether it
// did. In the same statement it re-checks that the account still qualifies,
// so an access proof written after the caller's re-plan cannot start a
// purge: a revoked row needs the account still revoked with no access_ok_at
// newer than its revoked_at (an empty time on either side is no proof); a
// lease row needs a non-purged account with no access_ok_at newer than
// leaseCutoff (purge.Cutoff: now − Lease, or now for a removed Slack
// account's zero lease) in its lease scope — its own for a removed account,
// every live account of its source otherwise (purge.Plan's deadlines) — and,
// with requireRemoved, the account still removed and no access confirmed at
// or after the row was scheduled — an "add again" after the re-plan wins, and
// so does an add-and-remove-again since the scheduling; the clocks have
// second precision, and a tie keeps the data. The clocks are fixed-width
// RFC 3339 UTC, so text order is time order. A row cancelled since the
// caller read it, already running, or whose account no longer qualifies is
// left as it is (false).
func (db *DB) StartAccountPurge(id int64, leaseCutoff time.Time, requireRemoved bool) (bool, error) {
	res, err := db.Exec(`UPDATE account_purges AS p SET state = 'running', started_at = `+nowSQL+`
		WHERE p.id = ?1 AND p.state = 'scheduled' AND EXISTS (
			SELECT 1 FROM (`+purgeAccountFactsSQL+`) a
			WHERE a.source = p.source AND a.id = p.account_id AND (
				(p.reason = 'revoked' AND a.status = 'revoked'
					AND (a.access_ok_at = '' OR a.revoked_at = '' OR a.access_ok_at <= a.revoked_at))
				OR (p.reason = 'lease' AND a.status != 'purged'
					AND (NOT ?3 OR (a.status = 'removed' AND a.access_ok_at < p.scheduled_at)) AND NOT EXISTS (
					SELECT 1 FROM (`+purgeAccountFactsSQL+`) b
					WHERE b.source = a.source AND b.access_ok_at > ?2
						AND CASE WHEN a.status = 'removed' THEN b.id = a.id
						         ELSE b.status NOT IN ('removed', 'purged') END))))`,
		id, leaseCutoff.UTC().Format(time.RFC3339), requireRemoved)
	if err != nil {
		return false, fmt.Errorf("starting account purge %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("starting account purge %d: %w", id, err)
	}
	return n > 0, nil
}

// AddPurgeRows adds n to a purge's deleted-row count. Progress resets the
// failure count: the cap counts failures in a row.
func (db *DB) AddPurgeRows(id, n int64) error {
	if _, err := db.Exec(`UPDATE account_purges SET rows_deleted = rows_deleted + ?, failures = 0 WHERE id = ?`, n, id); err != nil {
		return fmt.Errorf("counting account purge %d rows: %w", id, err)
	}
	return nil
}

// FailAccountPurge records a failure of a running purge. Below maxFailures
// failures in a row the row stays running and the next cycle resumes it; the
// maxFailures-th ends it in the terminal state failed (the purge hold is
// released, the owner sees the error). It reports whether the row failed.
func (db *DB) FailAccountPurge(id int64, msg string, maxFailures int) (bool, error) {
	res, err := db.Exec(`UPDATE account_purges SET error = ?, failures = failures + 1,
		state = CASE WHEN failures + 1 >= ? THEN 'failed' ELSE state END,
		finished_at = CASE WHEN failures + 1 >= ? THEN `+nowSQL+` ELSE finished_at END
		WHERE id = ? AND state = 'running'`, msg, maxFailures, maxFailures, id)
	if err != nil {
		return false, fmt.Errorf("recording account purge %d failure: %w", id, err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	var state string
	if err := db.QueryRow(`SELECT state FROM account_purges WHERE id = ?`, id).Scan(&state); err != nil {
		return false, fmt.Errorf("recording account purge %d failure: %w", id, err)
	}
	return state == "failed", nil
}

// resetAccountSQL resets an account row's sync clocks, so its next sync
// starts over as a first sync. purgedAccountSQL adds the purged status.
var resetAccountSQL = map[string]string{
	"slack": `UPDATE slack_accounts SET search_last_date = '', reaction_commands_seeded_at = '',
		reaction_events_seeded_at = '', roster_synced_at = '', deletion_sweep_day = '' WHERE id = ?`,
	"google": `UPDATE google_accounts SET gmail_last_internal_date = 0, memory_gmail_last_extracted_ts = 0,
		ideas_email_floor = 0, deletions_checked_at = '', updated_at = ` + nowSQL + ` WHERE id = ?`,
	"jira":   `UPDATE jira_accounts SET memory_jira_last_extracted_ts = 0, ideas_jira_floor = '' WHERE id = ?`,
	"linear": `UPDATE linear_accounts SET memory_last_extracted_ts = 0, ideas_floor = '', moved_watermark = '' WHERE id = ?`,
}

// purgedAccountSQL marks an account row purged; the row itself stays for
// history (labels, permalinks).
var purgedAccountSQL = map[string]string{
	"slack":  `UPDATE slack_accounts SET status = 'purged', error = '', enabled = 0 WHERE id = ?`,
	"google": `UPDATE google_accounts SET status = 'purged', error = '', gmail_enabled = 0, calendar_enabled = 0 WHERE id = ?`,
	"jira":   `UPDATE jira_accounts SET status = 'purged', error = '', enabled = 0 WHERE id = ?`,
	"linear": `UPDATE linear_accounts SET status = 'purged', error = '', enabled = 0 WHERE id = ?`,
}

// accessReturnedSQL (?1 = ledger id) is true when the purged account's
// access was confirmed at or after the purge started: a Re-login during the
// run (the sync phases skip a held account, so nothing else stamps it).
// Both columns are fixed-width RFC 3339 UTC.
const accessReturnedSQL = `SELECT COALESCE((
	SELECT a.access_ok_at != '' AND a.access_ok_at >= p.started_at
	FROM account_purges p JOIN (
		SELECT 'slack' AS source, id, access_ok_at FROM slack_accounts UNION ALL
		SELECT 'google', id, access_ok_at FROM google_accounts UNION ALL
		SELECT 'jira', id, access_ok_at FROM jira_accounts UNION ALL
		SELECT 'linear', id, access_ok_at FROM linear_accounts
	) a ON a.source = p.source AND a.id = p.account_id
	WHERE p.id = ?1), 0)`

// accessReturnedNote is the ledger note of a purge whose account came back
// during the run.
const accessReturnedNote = "access came back during the purge: the account was kept and syncs again from the start"

// PurgeAccessReturned reports whether the purge's account proved access
// after the purge started (see accessReturnedSQL). Read only.
func (db *DB) PurgeAccessReturned(id int64) (bool, error) {
	var back bool
	if err := db.QueryRow(accessReturnedSQL, id).Scan(&back); err != nil {
		return false, fmt.Errorf("account purge %d: reading access: %w", id, err)
	}
	return back, nil
}

// FinishAccountPurge closes a running purge in one transaction: the ledger
// row turns done and the account row purged, its sync clocks reset. When the
// account proved access after the purge started (a Re-login during the run)
// the account keeps its status and is not disabled — only its clocks are
// reset, so it syncs again from the start — and the ledger row is done with
// a note; kept reports that case. A row that is no longer running is an
// error and changes nothing.
func (db *DB) FinishAccountPurge(id int64, source string, accountID int64) (kept bool, err error) {
	resetSQL, ok := resetAccountSQL[source]
	if !ok {
		return false, fmt.Errorf("finishing account purge %d: unknown source %q", id, source)
	}
	tx, err := db.Begin()
	if err != nil {
		return false, fmt.Errorf("finishing account purge %d: %w", id, err)
	}
	defer func() { _ = tx.Rollback() }() // no-op once committed
	if err := tx.QueryRow(accessReturnedSQL, id).Scan(&kept); err != nil {
		return false, fmt.Errorf("finishing account purge %d: reading access: %w", id, err)
	}
	note := ""
	if kept {
		note = accessReturnedNote
	}
	res, err := tx.Exec(`UPDATE account_purges SET state = 'done', error = ?, failures = 0, finished_at = `+nowSQL+`
		WHERE id = ? AND state = 'running'`, note, id)
	if err != nil {
		return false, fmt.Errorf("finishing account purge %d: %w", id, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return false, fmt.Errorf("finishing account purge %d: %w", id, err)
	} else if n == 0 {
		return false, fmt.Errorf("finishing account purge %d: %w", id, ErrPurgeNotRunning)
	}
	if _, err := tx.Exec(resetSQL, accountID); err != nil {
		return false, fmt.Errorf("finishing account purge %d: resetting %s account %d: %w", id, source, accountID, err)
	}
	if !kept {
		if _, err := tx.Exec(purgedAccountSQL[source], accountID); err != nil {
			return false, fmt.Errorf("finishing account purge %d: marking %s account %d purged: %w", id, source, accountID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("finishing account purge %d: %w", id, err)
	}
	return kept, nil
}

// ErrPurgeNotRunning is returned by FinishAccountPurge for a ledger row that
// is no longer running.
var ErrPurgeNotRunning = errors.New("the purge is no longer running")
