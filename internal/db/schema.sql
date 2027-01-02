-- Watchtower database schema
-- All tables for Slack workspace data storage

-- Workspace metadata. id/name/domain are a frozen legacy snapshot of Slack
-- account #1 — current_user_id/search_last_date moved to slack_accounts,
-- one row per connected Slack workspace (see 00048).
-- Vestigial since 00070 (inbox demolition — the pipelines that advanced and
-- read these watermarks are gone; kept rather than dropped to avoid a
-- table-recreation migration): compose_last_run_ts,
-- memory_last_ingested_situation_id, memory_last_interaction_id,
-- memory_last_situation_feedback_id. ClearSlackData still zeroes
-- compose_last_run_ts, but nothing consumes the value.
CREATE TABLE IF NOT EXISTS workspace (
    id                TEXT PRIMARY KEY,  -- Slack team_id
    name              TEXT NOT NULL,
    domain            TEXT NOT NULL DEFAULT '',
    synced_at         TEXT,              -- ISO8601 timestamp of last sync
    inbox_last_processed_ts REAL NOT NULL DEFAULT 0,  -- Unix timestamp of last inbox pipeline run
    secretary_profile TEXT NOT NULL DEFAULT '',  -- User-written secretary brief text
    style_profile TEXT NOT NULL DEFAULT '',  -- AI-distilled, user-editable communication style (see 00013)
    style_profile_updated_at TEXT NOT NULL DEFAULT '',
    compose_last_run_ts REAL NOT NULL DEFAULT 0,  -- Unix timestamp of last situation composer run
    memory_last_extracted_ts REAL NOT NULL DEFAULT 0,  -- Unix ts of last message consumed by the memory episode extractor (see 00017)
    memory_last_ingested_situation_id INTEGER NOT NULL DEFAULT 0,  -- ingest floor: highest terminal situation id already folded into the vault (see 00018)
    memory_chat_turn_floor INTEGER NOT NULL DEFAULT 0,  -- owner-chat ingest floor: highest chat_messages.id already folded into the belief pass (see 00019)
    memory_last_interaction_id INTEGER NOT NULL DEFAULT 0,  -- 5D interaction-ingest floor: highest owner-interaction row id already folded into episode outcomes / memory_engagement (see 00042)
    memory_calendar_last_extracted_ts REAL NOT NULL DEFAULT 0,  -- Unix ts of last ended calendar event fully folded into an episode by the calendar past-event->episode builder; a fourth independent memory watermark (see 00033)
    -- memory_jira_last_extracted_ts moved to jira_accounts (per-account, see 00049)
    memory_last_situation_feedback_id INTEGER NOT NULL DEFAULT 0,  -- 5D interaction-ingest floor over feedback(entity_type='situation') — the dashboard's situation-level thumbs; sibling of memory_last_interaction_id (see 00036, M8)
    memory_focus_fingerprint TEXT NOT NULL DEFAULT '',  -- Hash of the last APPLIED parsed focus.md directive set — runtime state (see 00041)
    ideas_digest_floor INTEGER NOT NULL DEFAULT 0,  -- ideas registry floor: highest digest_topics.id already consolidated (see 00050)
    ideas_stream_digest_floor INTEGER NOT NULL DEFAULT 0,  -- ideas registry floor: highest stream_digests.id already consolidated (see 00050)
    ideas_transcript_floor INTEGER NOT NULL DEFAULT 0,  -- ideas registry floor: highest meeting_transcripts.id already consolidated (see 00050)
    digest_fastforward_ts REAL NOT NULL DEFAULT 0,  -- Slack-digest fast-forward floor: lastDigestTime returns max(MAX(digests.period_to), this); stamped to now on a slack-digests re-enable (FEAT-03, see 00057)
    ideas_chat_floor INTEGER NOT NULL DEFAULT 0  -- ideas registry floor: highest chat_messages.id already consumed by the consolidator (see 00154)
);

-- Users
CREATE TABLE IF NOT EXISTS users (
    id            TEXT PRIMARY KEY,  -- namespaced "<slack_account_id>:<raw Slack user ID>" (see 00048)
    name          TEXT NOT NULL,
    display_name  TEXT NOT NULL DEFAULT '',
    real_name     TEXT NOT NULL DEFAULT '',
    email         TEXT NOT NULL DEFAULT '',
    is_bot        INTEGER NOT NULL DEFAULT 0,
    is_deleted    INTEGER NOT NULL DEFAULT 0,
    is_stub       INTEGER NOT NULL DEFAULT 0,
    is_bot_override INTEGER DEFAULT NULL,  -- NULL=use Slack value, 1=force bot, 0=force not-bot
    is_muted_for_llm INTEGER NOT NULL DEFAULT 0,  -- 1=exclude this user's messages from AI analysis
    profile_json  TEXT NOT NULL DEFAULT '{}',
    updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);
CREATE INDEX IF NOT EXISTS idx_users_name ON users(name);
CREATE INDEX IF NOT EXISTS idx_users_is_bot ON users(is_bot);
CREATE INDEX IF NOT EXISTS idx_users_is_stub ON users(is_stub);

-- Channels
CREATE TABLE IF NOT EXISTS channels (
    id           TEXT PRIMARY KEY,  -- namespaced "<slack_account_id>:<raw Slack channel ID>" (see 00048)
    name         TEXT NOT NULL,
    type         TEXT NOT NULL CHECK(type IN ('public', 'private', 'dm', 'group_dm')),
    topic        TEXT NOT NULL DEFAULT '',
    purpose      TEXT NOT NULL DEFAULT '',
    is_archived  INTEGER NOT NULL DEFAULT 0,
    is_member    INTEGER NOT NULL DEFAULT 0,
    dm_user_id   TEXT,
    num_members  INTEGER NOT NULL DEFAULT 0,
    last_read    TEXT NOT NULL DEFAULT '',  -- Slack conversations.mark cursor (message ts)
    updated_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    digest_considered_ts INTEGER            -- newest message ts_unix rendered into a channel-digest AI call that succeeded (NULL = never); see 00066
);
CREATE INDEX IF NOT EXISTS idx_channels_name ON channels(name);
CREATE INDEX IF NOT EXISTS idx_channels_type ON channels(type);
CREATE INDEX IF NOT EXISTS idx_channels_is_archived ON channels(is_archived);
CREATE INDEX IF NOT EXISTS idx_channels_is_member ON channels(is_member);

-- Messages
CREATE TABLE IF NOT EXISTS messages (
    channel_id   TEXT NOT NULL,  -- namespaced "<slack_account_id>:<raw channel ID>" (see 00048)
    ts           TEXT NOT NULL,       -- Slack timestamp (unique message ID)
    user_id      TEXT NOT NULL DEFAULT '',  -- namespaced "<slack_account_id>:<raw user ID>" (see 00048)
    text         TEXT NOT NULL DEFAULT '',
    thread_ts    TEXT,
    reply_count  INTEGER NOT NULL DEFAULT 0,
    is_edited    INTEGER NOT NULL DEFAULT 0,
    is_deleted   INTEGER NOT NULL DEFAULT 0,
    subtype      TEXT NOT NULL DEFAULT '',
    permalink    TEXT NOT NULL DEFAULT '',
    ts_unix      REAL GENERATED ALWAYS AS (CASE WHEN INSTR(ts, '.') > 0 THEN CAST(SUBSTR(ts, 1, INSTR(ts, '.') - 1) AS REAL) ELSE CAST(ts AS REAL) END) STORED,
    raw_json     TEXT NOT NULL DEFAULT '{}', -- kept empty ('{}'): the Slack payload is not stored (Slack API terms: minimum necessary retention)
    synced_at    REAL NOT NULL DEFAULT 0,  -- unix seconds the Slack sync first stored the row; 0 = unstamped, read as ts_unix (Slack inbox detection; see 00190)
    PRIMARY KEY (channel_id, ts)
);
CREATE INDEX IF NOT EXISTS idx_messages_user_id ON messages(user_id);
CREATE INDEX IF NOT EXISTS idx_messages_thread ON messages(channel_id, thread_ts);
CREATE INDEX IF NOT EXISTS idx_messages_ts_unix ON messages(ts_unix);
CREATE INDEX IF NOT EXISTS idx_messages_channel_ts_unix ON messages(channel_id, ts_unix);
-- Channel stats read it: live-message counts and latest times per channel and author, without the text (see 00245).
-- ts, not ts_unix: a query reading a generated column never uses a covering index.
CREATE INDEX IF NOT EXISTS idx_messages_channel_user_live ON messages(channel_id, user_id, ts) WHERE is_deleted = 0;
-- Slack inbox detection reads synced_at, an unstamped 0 as the post time (see 00190).
CREATE INDEX IF NOT EXISTS idx_messages_synced_at ON messages(CASE WHEN synced_at = 0 THEN ts_unix ELSE synced_at END);

-- FTS5 virtual table for full-text search on messages
CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
    text,
    channel_id UNINDEXED,
    ts UNINDEXED,
    user_id UNINDEXED,
    tokenize='porter unicode61'
);

-- Triggers to keep FTS index in sync with messages table. The index is keyed
-- by rowid: messages_fts.rowid = messages.rowid (migration 00147).
CREATE TRIGGER IF NOT EXISTS messages_ai AFTER INSERT ON messages
WHEN NEW.text != '' AND NEW.is_deleted = 0
BEGIN
    DELETE FROM messages_fts WHERE rowid = NEW.rowid;
    INSERT INTO messages_fts(rowid, text, channel_id, ts, user_id)
    VALUES (NEW.rowid, NEW.text, NEW.channel_id, NEW.ts, NEW.user_id);
END;

CREATE TRIGGER IF NOT EXISTS messages_ad AFTER DELETE ON messages
BEGIN
    DELETE FROM messages_fts WHERE rowid = OLD.rowid;
END;

CREATE TRIGGER IF NOT EXISTS messages_au AFTER UPDATE OF text, is_deleted ON messages
WHEN OLD.text != NEW.text OR OLD.is_deleted != NEW.is_deleted
BEGIN
    DELETE FROM messages_fts WHERE rowid = OLD.rowid;
    INSERT INTO messages_fts(rowid, text, channel_id, ts, user_id)
    SELECT NEW.rowid, NEW.text, NEW.channel_id, NEW.ts, NEW.user_id
    WHERE NEW.text != '' AND NEW.is_deleted = 0;
END;

-- Reactions
CREATE TABLE IF NOT EXISTS reactions (
    channel_id  TEXT NOT NULL,
    message_ts  TEXT NOT NULL,
    user_id     TEXT NOT NULL,
    emoji       TEXT NOT NULL,
    PRIMARY KEY (channel_id, message_ts, user_id, emoji)
);
CREATE INDEX IF NOT EXISTS idx_reactions_message ON reactions(channel_id, message_ts);

-- Files
CREATE TABLE IF NOT EXISTS files (
    id                 TEXT PRIMARY KEY,  -- Slack file ID
    message_channel_id TEXT NOT NULL DEFAULT '',
    message_ts         TEXT NOT NULL DEFAULT '',
    name               TEXT NOT NULL DEFAULT '',
    mimetype           TEXT NOT NULL DEFAULT '',
    size               INTEGER NOT NULL DEFAULT 0,
    permalink          TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_files_message ON files(message_channel_id, message_ts);

-- Sync state tracking per channel
CREATE TABLE IF NOT EXISTS sync_state (
    channel_id              TEXT PRIMARY KEY,
    last_synced_ts          TEXT NOT NULL DEFAULT '',
    oldest_synced_ts        TEXT NOT NULL DEFAULT '',
    is_initial_sync_complete INTEGER NOT NULL DEFAULT 0,
    cursor                  TEXT NOT NULL DEFAULT '',
    messages_synced         INTEGER NOT NULL DEFAULT 0,
    last_sync_at            TEXT,
    error                   TEXT NOT NULL DEFAULT ''
);

-- Watch list for priority tracking
CREATE TABLE IF NOT EXISTS watch_list (
    entity_type TEXT NOT NULL CHECK(entity_type IN ('channel', 'user')),
    entity_id   TEXT NOT NULL,
    entity_name TEXT NOT NULL DEFAULT '',
    priority    TEXT NOT NULL DEFAULT 'normal' CHECK(priority IN ('high', 'normal', 'low')),
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    PRIMARY KEY (entity_type, entity_id)
);

-- User checkpoints (singleton table for last catchup time)
CREATE TABLE IF NOT EXISTS user_checkpoints (
    id              INTEGER PRIMARY KEY CHECK(id = 1),
    last_checked_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);

-- AI-generated digests (summaries of channel activity)
CREATE TABLE IF NOT EXISTS digests (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    channel_id    TEXT NOT NULL DEFAULT '',  -- '' for cross-channel digests
    period_from   REAL NOT NULL,             -- Unix timestamp
    period_to     REAL NOT NULL,             -- Unix timestamp
    type          TEXT NOT NULL CHECK(type IN ('channel', 'daily', 'weekly')),
    summary       TEXT NOT NULL,
    topics        TEXT NOT NULL DEFAULT '[]',
    decisions     TEXT NOT NULL DEFAULT '[]',
    action_items  TEXT NOT NULL DEFAULT '[]',
    message_count INTEGER NOT NULL DEFAULT 0,
    model         TEXT NOT NULL DEFAULT '',
    input_tokens  INTEGER NOT NULL DEFAULT 0,
    output_tokens INTEGER NOT NULL DEFAULT 0,
    cost_usd      REAL NOT NULL DEFAULT 0,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    read_at         TEXT,  -- NULL = unread, ISO8601 = when read (local-only)
    prompt_version  INTEGER NOT NULL DEFAULT 0,  -- version of prompt used for generation
    people_signals  TEXT NOT NULL DEFAULT '[]',   -- JSON array of PersonSignals from MAP phase (legacy)
    situations      TEXT NOT NULL DEFAULT '[]',   -- JSON array of Situation objects from channel digest
    running_summary TEXT NOT NULL DEFAULT '',     -- JSON running context for next digest (channel memory)
    daily_attempt_id TEXT NOT NULL DEFAULT '',    -- local scheduled daily completion receipt, not replicated
    UNIQUE(channel_id, type, period_from, period_to)
);
CREATE INDEX IF NOT EXISTS idx_digests_channel ON digests(channel_id);
CREATE INDEX IF NOT EXISTS idx_digests_type ON digests(type);
CREATE INDEX IF NOT EXISTS idx_digests_period ON digests(period_from, period_to);

-- Digest participants: which users were mentioned in each digest's situations
CREATE TABLE IF NOT EXISTS digest_participants (
    digest_id      INTEGER NOT NULL REFERENCES digests(id) ON DELETE CASCADE,
    user_id        TEXT NOT NULL,
    situation_idx  INTEGER NOT NULL DEFAULT 0,
    role           TEXT NOT NULL DEFAULT '',
    topic_id       INTEGER NOT NULL DEFAULT 0,  -- 0 = legacy (pre-v39), >0 = digest_topics.id
    PRIMARY KEY (digest_id, user_id, situation_idx)
);
CREATE INDEX IF NOT EXISTS idx_digest_participants_user ON digest_participants(user_id);

-- Digest topics: each digest is decomposed into granular, self-contained topics.
-- Each topic carries its own decisions, action_items, situations, key_messages.
CREATE TABLE IF NOT EXISTS digest_topics (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    digest_id     INTEGER NOT NULL REFERENCES digests(id) ON DELETE CASCADE,
    idx           INTEGER NOT NULL DEFAULT 0,
    title         TEXT NOT NULL,
    summary       TEXT NOT NULL DEFAULT '',
    decisions     TEXT NOT NULL DEFAULT '[]',
    action_items  TEXT NOT NULL DEFAULT '[]',
    situations    TEXT NOT NULL DEFAULT '[]',
    key_messages  TEXT NOT NULL DEFAULT '[]',
    ideas         TEXT NOT NULL DEFAULT '[]',  -- ideas registry: idea/decision candidates mined from this topic (see 00050)
    UNIQUE(digest_id, idx)
);
CREATE INDEX IF NOT EXISTS idx_digest_topics_digest ON digest_topics(digest_id);

-- Per-decision read tracking (local-only, Desktop app)
CREATE TABLE IF NOT EXISTS decision_reads (
    digest_id    INTEGER NOT NULL REFERENCES digests(id) ON DELETE CASCADE,
    decision_idx INTEGER NOT NULL,  -- index in the decisions JSON array within a topic
    topic_id     INTEGER NOT NULL DEFAULT 0,  -- 0 = legacy (pre-v39), >0 = digest_topics.id
    read_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    PRIMARY KEY (digest_id, decision_idx)
);

-- User communication analyses (people analytics with sliding window)
CREATE TABLE IF NOT EXISTS user_analyses (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id             TEXT NOT NULL,
    period_from         REAL NOT NULL,             -- Unix timestamp (window start)
    period_to           REAL NOT NULL,             -- Unix timestamp (window end)
    -- Computed stats (pure SQL, no AI)
    message_count       INTEGER NOT NULL DEFAULT 0,
    channels_active     INTEGER NOT NULL DEFAULT 0,
    threads_initiated   INTEGER NOT NULL DEFAULT 0,
    threads_replied     INTEGER NOT NULL DEFAULT 0,
    avg_message_length  REAL NOT NULL DEFAULT 0,
    active_hours_json   TEXT NOT NULL DEFAULT '{}',  -- {"9":12,"10":8,...}
    volume_change_pct   REAL NOT NULL DEFAULT 0,     -- vs previous window
    -- AI-generated analysis
    summary             TEXT NOT NULL DEFAULT '',
    communication_style TEXT NOT NULL DEFAULT '',
    decision_role       TEXT NOT NULL DEFAULT '',     -- "driver","approver","observer",...
    red_flags           TEXT NOT NULL DEFAULT '[]',   -- JSON array
    highlights          TEXT NOT NULL DEFAULT '[]',   -- JSON array (positive contributions)
    style_details       TEXT NOT NULL DEFAULT '',     -- detailed communication style evaluation
    recommendations     TEXT NOT NULL DEFAULT '[]',   -- JSON array of improvement suggestions
    concerns            TEXT NOT NULL DEFAULT '[]',   -- JSON array of specific issues with examples
    accomplishments     TEXT NOT NULL DEFAULT '[]',   -- JSON array of what was delivered/completed
    -- Metadata
    model               TEXT NOT NULL DEFAULT '',
    input_tokens        INTEGER NOT NULL DEFAULT 0,
    output_tokens       INTEGER NOT NULL DEFAULT 0,
    cost_usd            REAL NOT NULL DEFAULT 0,
    prompt_version      INTEGER NOT NULL DEFAULT 0,  -- version of prompt used for generation
    created_at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    UNIQUE(user_id, period_from, period_to)
);
CREATE INDEX IF NOT EXISTS idx_user_analyses_user ON user_analyses(user_id);
CREATE INDEX IF NOT EXISTS idx_user_analyses_period ON user_analyses(period_from, period_to);

-- Period summaries (cross-user team summary for a time window)
CREATE TABLE IF NOT EXISTS period_summaries (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    period_from   REAL NOT NULL,
    period_to     REAL NOT NULL,
    summary       TEXT NOT NULL DEFAULT '',
    attention     TEXT NOT NULL DEFAULT '[]',  -- JSON array of things to pay attention to
    model         TEXT NOT NULL DEFAULT '',
    input_tokens  INTEGER NOT NULL DEFAULT 0,
    output_tokens INTEGER NOT NULL DEFAULT 0,
    cost_usd      REAL NOT NULL DEFAULT 0,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    UNIQUE(period_from, period_to)
);
CREATE INDEX IF NOT EXISTS idx_period_summaries_period ON period_summaries(period_from, period_to);

-- Custom workspace emojis (synced via emoji.list API)
CREATE TABLE IF NOT EXISTS custom_emojis (
    name       TEXT PRIMARY KEY,       -- Emoji shortcode (without colons)
    url        TEXT NOT NULL,           -- URL to emoji image (or "alias:other_name")
    alias_for  TEXT NOT NULL DEFAULT '', -- If this is an alias, the target emoji name
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);

-- Action-item tracks (hybrid v2 extraction + cross-channel merge)
CREATE TABLE IF NOT EXISTS tracks (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    assignee_user_id    TEXT NOT NULL DEFAULT '',           -- user the track is for
    text                TEXT NOT NULL,                      -- actionable description
    context             TEXT NOT NULL DEFAULT '',           -- 3-5 sentence explanation
    category            TEXT NOT NULL DEFAULT 'task',       -- code_review, decision_needed, info_request, task, approval, follow_up, bug_fix, discussion
    ownership           TEXT NOT NULL DEFAULT 'mine' CHECK(ownership IN ('mine','delegated','watching')),
    ball_on             TEXT NOT NULL DEFAULT '',           -- user_id of next actor
    owner_user_id       TEXT NOT NULL DEFAULT '',           -- for delegated: report's user_id
    requester_name      TEXT NOT NULL DEFAULT '',           -- who made the request
    requester_user_id   TEXT NOT NULL DEFAULT '',           -- requester's Slack user_id
    blocking            TEXT NOT NULL DEFAULT '',           -- who/what is blocked
    decision_summary    TEXT NOT NULL DEFAULT '',           -- how group arrived at decision
    decision_options    TEXT NOT NULL DEFAULT '[]',         -- JSON: [{option, supporters, pros, cons}]
    sub_items           TEXT NOT NULL DEFAULT '[]',         -- JSON: [{text, status}]
    participants        TEXT NOT NULL DEFAULT '[]',         -- JSON: [{name, user_id, stance}]
    source_refs         TEXT NOT NULL DEFAULT '[]',         -- JSON: [{ts, author, text}] key message quotes
    tags                TEXT NOT NULL DEFAULT '[]',         -- JSON: ["tag1","tag2"]
    channel_ids         TEXT NOT NULL DEFAULT '[]',         -- JSON: ["C1","C2"] cross-channel
    related_digest_ids  TEXT NOT NULL DEFAULT '[]',         -- JSON: [1,2,3]
    priority            TEXT NOT NULL DEFAULT 'medium' CHECK(priority IN ('high','medium','low')),
    due_date            REAL,                               -- Unix timestamp if deadline extracted
    fingerprint         TEXT NOT NULL DEFAULT '[]',         -- JSON: extracted entities for dedup
    read_at             TEXT,                               -- NULL=unread, ISO8601=when read
    has_updates         INTEGER NOT NULL DEFAULT 0,
    dismissed_at        TEXT NOT NULL DEFAULT '',           -- ''=active, ISO8601=when dismissed
    model               TEXT NOT NULL DEFAULT '',
    input_tokens        INTEGER NOT NULL DEFAULT 0,
    output_tokens       INTEGER NOT NULL DEFAULT 0,
    cost_usd            REAL NOT NULL DEFAULT 0,
    prompt_version      INTEGER NOT NULL DEFAULT 0,
    created_at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    origin              TEXT NOT NULL DEFAULT 'auto' CHECK(origin IN ('auto','custom')),
    instruction         TEXT NOT NULL DEFAULT '',       -- custom tracks: watch instruction
    enabled             INTEGER NOT NULL DEFAULT 1,      -- custom tracks: scan on/off
    last_run_at         TEXT NOT NULL DEFAULT '',        -- custom tracks: scan watermark, ''=never
    linked_target_id    INTEGER REFERENCES targets(id) ON DELETE SET NULL,
    scan_attempts       INTEGER NOT NULL DEFAULT 0,      -- custom tracks: failed scans on the UTC day of scan_attempted_at (3/day cap)
    scan_attempted_at   TEXT NOT NULL DEFAULT '',        -- custom tracks: last failed scan, ISO8601 UTC
    automation_id       INTEGER                          -- custom tracks: the watch recipe bound to it (automations.id, no FK; NULL = unbound)
);
CREATE INDEX IF NOT EXISTS idx_tracks_priority ON tracks(priority);
CREATE INDEX IF NOT EXISTS idx_tracks_has_updates ON tracks(has_updates);
CREATE INDEX IF NOT EXISTS idx_tracks_updated ON tracks(updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_tracks_ownership ON tracks(ownership);
CREATE INDEX IF NOT EXISTS idx_tracks_assignee ON tracks(assignee_user_id);
CREATE INDEX IF NOT EXISTS idx_tracks_origin ON tracks(origin);
CREATE INDEX IF NOT EXISTS idx_tracks_custom_enabled ON tracks(origin, enabled) WHERE origin = 'custom';
CREATE UNIQUE INDEX IF NOT EXISTS idx_tracks_automation_id ON tracks(automation_id) WHERE automation_id IS NOT NULL;

-- TRACKS-06: per-track narrative-state history
CREATE TABLE IF NOT EXISTS track_states (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    track_id           INTEGER NOT NULL REFERENCES tracks(id) ON DELETE CASCADE,
    text               TEXT NOT NULL,
    context            TEXT NOT NULL DEFAULT '',
    category           TEXT NOT NULL,
    ownership          TEXT NOT NULL,
    ball_on            TEXT NOT NULL DEFAULT '',  -- namespaced Slack user_id (see 00048)
    owner_user_id      TEXT NOT NULL DEFAULT '',  -- namespaced Slack user_id (see 00048)
    requester_name     TEXT NOT NULL DEFAULT '',
    requester_user_id  TEXT NOT NULL DEFAULT '',  -- namespaced Slack user_id (see 00048)
    blocking           TEXT NOT NULL DEFAULT '',
    decision_summary   TEXT NOT NULL DEFAULT '',
    decision_options   TEXT NOT NULL DEFAULT '[]',
    sub_items          TEXT NOT NULL DEFAULT '[]',
    participants       TEXT NOT NULL DEFAULT '[]',
    tags               TEXT NOT NULL DEFAULT '[]',
    priority           TEXT NOT NULL,
    due_date           REAL,
    source             TEXT NOT NULL CHECK(source IN ('extraction','manual')),
    model              TEXT NOT NULL DEFAULT '',
    prompt_version     INTEGER NOT NULL DEFAULT 0,
    created_at         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);
CREATE INDEX IF NOT EXISTS idx_track_states_track ON track_states(track_id, created_at DESC);

-- Channel digests whose track-extraction batch failed inside an otherwise
-- successful tracks run; re-offered to later runs, dropped after 3 failures.
CREATE TABLE IF NOT EXISTS track_retry_digests (
    digest_id  INTEGER PRIMARY KEY REFERENCES digests(id) ON DELETE CASCADE,
    attempts   INTEGER NOT NULL DEFAULT 0,             -- failed batches this digest was part of
    last_charged_day TEXT NOT NULL DEFAULT '',         -- UTC YYYY-MM-DD of the last charge; an all-failed run charges once per day
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);

-- Hierarchical goal targets (replaces tasks)
CREATE TABLE IF NOT EXISTS targets (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    text                TEXT NOT NULL,
    intent              TEXT NOT NULL DEFAULT '',
    level               TEXT NOT NULL DEFAULT 'day'
                        CHECK(level IN ('quarter','month','week','day','custom')),
    custom_label        TEXT NOT NULL DEFAULT '',
    period_start        TEXT NOT NULL,
    period_end          TEXT NOT NULL,
    parent_id           INTEGER REFERENCES targets(id) ON DELETE SET NULL,
    status              TEXT NOT NULL DEFAULT 'todo'
                        CHECK(status IN ('todo','in_progress','in_review','blocked','done','dismissed','snoozed')),
    priority            TEXT NOT NULL DEFAULT 'medium'
                        CHECK(priority IN ('high','medium','low')),
    ownership           TEXT NOT NULL DEFAULT 'mine'
                        CHECK(ownership IN ('mine','delegated','watching')),
    ball_on             TEXT NOT NULL DEFAULT '',  -- namespaced Slack user_id (see 00048)
    due_date            TEXT NOT NULL DEFAULT '',
    snooze_until        TEXT NOT NULL DEFAULT '',
    blocking            TEXT NOT NULL DEFAULT '',
    tags                TEXT NOT NULL DEFAULT '[]',
    sub_items           TEXT NOT NULL DEFAULT '[]',
    notes               TEXT NOT NULL DEFAULT '[]',
    progress            REAL NOT NULL DEFAULT 0.0,
    source_type         TEXT NOT NULL DEFAULT 'manual'
                        CHECK(source_type IN ('extract','track','digest','briefing','manual','chat','inbox','jira','linear','slack','promoted_subitem','idea')),
    source_id           TEXT NOT NULL DEFAULT '',
    ai_level_confidence REAL DEFAULT NULL,
    created_at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    updated_at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    notified_at         TEXT NOT NULL DEFAULT '',  -- set once when an overdue target is surfaced to inbox
    next_step           TEXT NOT NULL DEFAULT '',  -- AI-suggested next action (JSON), generated by the next-step pipeline
    next_step_at        TEXT NOT NULL DEFAULT '',  -- when next_step was generated; compared to updated_at for staleness
    next_step_attempts     INTEGER NOT NULL DEFAULT 0,  -- attempts made since the last budget reset (see 00068)
    next_step_attempted_at TEXT NOT NULL DEFAULT '',   -- UTC ISO8601 of the most recent attempt (success or failure)
    project_id          INTEGER REFERENCES projects(id) ON DELETE CASCADE, -- set = lives only on that project's board (00081)
    status_actor        TEXT DEFAULT NULL  -- who makes this status write: agent|owner|system; cleared by the history trigger (00086)
                        CHECK(status_actor IS NULL OR status_actor IN ('agent','owner','system')),
    branch              TEXT NOT NULL DEFAULT '',  -- project targets: the git branch carrying the work (00089)
    pr                  TEXT NOT NULL DEFAULT '',  -- project targets: the pull request, a number or URL (00089)
    board_column_id     INTEGER NULL REFERENCES workbench_board_columns(id) ON DELETE SET NULL, -- workbench targets: the board column, of the same workbench and status; NULL = the status's first column (00125)
    workbench_folder_id INTEGER REFERENCES workbench_folders(id) ON DELETE SET NULL, -- workbench targets: the folder the work is in; NULL = the home folder; a removed folder is told apart by its row's removed_at (00209)
    host                TEXT NOT NULL DEFAULT '',  -- AOH: writer host id, '' = this host's own row (aoh 00004)
    origin_id           INTEGER,                   -- AOH: the row's id on its writer host; NULL = local (aoh 00004)
    -- workbench targets: what holds the task (00259, times UTC ISO-8601); trigger targets_clear_block empties all ten on a status change
    blocked_who         TEXT NOT NULL DEFAULT '' CHECK (blocked_who IN ('','owner','task','outside')),  -- who can unblock it; '' = no stored block
    blocked_on          INTEGER,                   -- 'task': the targets id it waits for, no FK
    blocked_step        TEXT NOT NULL DEFAULT '',  -- the step that unblocks it
    blocked_why         TEXT NOT NULL DEFAULT '',
    blocked_until       TEXT,                      -- when to look at it again
    blocked_at          TEXT,                      -- when the block was stored
    blocked_asked_at    TEXT,                      -- when Watchman asked the agent about it
    needs_owner_at      TEXT,                      -- since when the task needs the owner
    needs_owner_text    TEXT NOT NULL DEFAULT '',  -- the text the owner's notification shows
    blocked_by_plan     INTEGER NOT NULL DEFAULT 0,  -- 1 = the hold came from a "Depends on:" line of the task's plan (00282)
    blocked_plan_line   TEXT NOT NULL DEFAULT '',  -- that line: plan, task, what it depends on; kept with blocked_by_plan 0 = the owner released the task from it, '* ' and an intent = from the one that intent's plan task has at the next look (00282)
    CHECK(status != 'in_review' OR project_id IS NOT NULL)  -- in_review exists only on a project board (00086)
);
CREATE INDEX IF NOT EXISTS idx_targets_level       ON targets(level);
CREATE INDEX IF NOT EXISTS idx_targets_parent      ON targets(parent_id);
CREATE INDEX IF NOT EXISTS idx_targets_period      ON targets(period_start, period_end);
CREATE INDEX IF NOT EXISTS idx_targets_status      ON targets(status);
CREATE INDEX IF NOT EXISTS idx_targets_priority    ON targets(priority);
CREATE INDEX IF NOT EXISTS idx_targets_due         ON targets(due_date);
CREATE INDEX IF NOT EXISTS idx_targets_source      ON targets(source_type, source_id);
CREATE INDEX IF NOT EXISTS idx_targets_updated     ON targets(updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_targets_due_unfired ON targets(due_date)
    WHERE notified_at = '' AND due_date != '';
CREATE INDEX IF NOT EXISTS idx_targets_project     ON targets(project_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_targets_host_origin ON targets(host, origin_id);
-- One task per create_target action id (00181, AGENT-05); 'action:0' is a
-- registry-less Execute and stays out. A rebuild of targets recreates it.
CREATE UNIQUE INDEX IF NOT EXISTS idx_targets_action_source ON targets(source_id)
    WHERE source_type = 'chat' AND source_id LIKE 'action:%' AND source_id != 'action:0';
-- Triggers targets_project_status_rollup_{ai,au,ad} (00085, PROJ-05): when a
-- project target (project_id set) is inserted, deleted, or changes status /
-- parent_id / project_id, its parent's status is re-derived from its direct
-- children of the same project (all closed with a done -> done; all dismissed
-- -> dismissed; every open child blocked -> blocked; any in_progress or done
-- -> in_progress; else todo; no children -> untouched), walking up the
-- ancestors while a status changes and never re-deriving a dismissed one.
-- A parent's own update is never rolled up. Full bodies: the migration file.
-- (00086: an in_review child counts as started like in_progress; a rollup
-- write sets status_actor = 'system'.)
-- Triggers targets_board_column_check_{ai,bu} and targets_board_column_clear_au
-- (00125, PROJ-19): writing a board_column_id that is not a column of the
-- target's workbench and current status aborts with 'board column does not
-- match the target'; a status or project_id change that leaves the column's
-- category sets board_column_id = NULL (no status history row).
-- Trigger targets_clear_block (00259, 00282): a status change empties the ten
-- blocked_* / needs_owner_* columns (no status history row), so a writer of
-- both sets the status first, the block in a later statement. blocked_plan_line
-- is the owner's release: his move of the card out of a plan's hold keeps it,
-- out of any other block makes it '* ' and the intent; the end of a plan's
-- hold by anybody else, or by a snooze, empties it.

-- Status history of project targets (00086, PROJ-06): one row per status
-- transition and one at creation (from_status NULL), written by the triggers
-- targets_status_history_{ai,au} for project targets only; actor copies
-- targets.status_actor (unset = 'owner'). Existing project targets were
-- seeded with one 'system' row dated by their updated_at.
CREATE TABLE IF NOT EXISTS target_status_history (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    target_id   INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
    from_status TEXT,
    to_status   TEXT NOT NULL,
    changed_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),  -- UTC ISO-8601
    actor       TEXT NOT NULL CHECK(actor IN ('agent','owner','system'))
);
CREATE INDEX IF NOT EXISTS idx_target_status_history_target ON target_status_history(target_id, changed_at);

-- Links between targets or to external references
CREATE TABLE IF NOT EXISTS target_links (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    source_target_id INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
    target_target_id INTEGER REFERENCES targets(id) ON DELETE CASCADE,
    external_ref     TEXT NOT NULL DEFAULT '',
    relation         TEXT NOT NULL
                     CHECK(relation IN ('contributes_to','blocks','related','duplicates')),
    confidence       REAL DEFAULT NULL,
    created_by       TEXT NOT NULL DEFAULT 'ai'
                     CHECK(created_by IN ('ai','user')),
    created_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    CHECK (target_target_id IS NOT NULL OR external_ref != ''),
    UNIQUE(source_target_id, target_target_id, external_ref, relation)
);
CREATE INDEX IF NOT EXISTS idx_target_links_source   ON target_links(source_target_id);
CREATE INDEX IF NOT EXISTS idx_target_links_target   ON target_links(target_target_id);
CREATE INDEX IF NOT EXISTS idx_target_links_external ON target_links(external_ref);

-- track_events: the per-track activity timeline produced by the custom-track
-- scan engine. decision / proposed_action are optional JSON blobs ('' = absent).
-- proposed_action uses the same shape as the Desktop chat ProposedAction so the
-- existing executor applies it. action_status tracks the lifecycle of a
-- proposed_action.
CREATE TABLE IF NOT EXISTS track_events (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    track_id        INTEGER NOT NULL REFERENCES tracks(id) ON DELETE CASCADE,
    summary         TEXT NOT NULL DEFAULT '',
    detail          TEXT NOT NULL DEFAULT '',
    source_type     TEXT NOT NULL DEFAULT '',
    source_id       TEXT NOT NULL DEFAULT '',
    source_refs     TEXT NOT NULL DEFAULT '[]',
    decision        TEXT NOT NULL DEFAULT '',
    proposed_action TEXT NOT NULL DEFAULT '',
    action_status   TEXT NOT NULL DEFAULT 'none'
                    CHECK(action_status IN ('none','pending','applied','dismissed')),
    read_at         TEXT,
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    source_permalink TEXT NOT NULL DEFAULT '' -- the message link of the Inbox item the event came from, kept when the fresh start deletes that item; '' = read the item's own (00290)
);
CREATE INDEX IF NOT EXISTS idx_track_events_track ON track_events(track_id, created_at DESC);

-- Inbox items — messages awaiting user response (@mentions, DMs, Jira, Calendar, etc.)
-- Defaults only since migration 00070 (inbox demolition): item_class, priority
-- and ai_reason were written by the retired triage stage, and why_matters /
-- thread_digest / draft_reply / card_status / card_generated_at / composed_at by
-- the retired card and composer stages. Detection still writes every other
-- column, so the table is live — recreating it to drop these buys nothing.
CREATE TABLE IF NOT EXISTS inbox_items (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    channel_id      TEXT NOT NULL,
    message_ts      TEXT NOT NULL,
    thread_ts       TEXT NOT NULL DEFAULT '',
    sender_user_id  TEXT NOT NULL,
    trigger_type    TEXT NOT NULL CHECK(trigger_type IN (
        'mention','dm','thread_reply','reaction',
        'jira_assigned','jira_comment_mention','jira_comment_watching','jira_status_change','jira_priority_change',
        'linear_assigned','linear_comment_mention',
        'calendar_invite','calendar_time_change','calendar_cancelled',
        'decision_made','briefing_ready',
        'target_due',
        'stream',
        'email_received','email_cc'
    )),
    snippet         TEXT NOT NULL DEFAULT '',
    context         TEXT NOT NULL DEFAULT '',
    raw_text        TEXT NOT NULL DEFAULT '',
    permalink       TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','resolved','dismissed','snoozed')),
    priority        TEXT NOT NULL DEFAULT 'medium' CHECK(priority IN ('high','medium','low')),
    ai_reason       TEXT NOT NULL DEFAULT '',
    resolved_reason TEXT NOT NULL DEFAULT '',
    snooze_until    TEXT NOT NULL DEFAULT '',
    waiting_user_ids TEXT NOT NULL DEFAULT '[]',
    target_id       INTEGER,
    read_at         TEXT,
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    item_class      TEXT NOT NULL DEFAULT 'actionable' CHECK(item_class IN ('actionable','ambient')),
    archived_at     TEXT,
    archive_reason  TEXT DEFAULT '' CHECK(archive_reason IN ('','resolved','seen_expired','stale','dismissed')),
    why_matters     TEXT NOT NULL DEFAULT '',
    thread_digest   TEXT NOT NULL DEFAULT '',
    draft_reply     TEXT NOT NULL DEFAULT '',
    card_status     TEXT NOT NULL DEFAULT 'none' CHECK(card_status IN ('none','ready','failed')),
    card_generated_at TEXT,
    composed_at     TEXT,
    mentions        TEXT NOT NULL DEFAULT '[]', -- channel-level Slack items: JSON [{ts,sender,trigger,text,permalink}] of the folded messages, oldest first, the 20 newest
    mentions_earlier INTEGER NOT NULL DEFAULT 0, -- older folded messages that fell off the 20-entry list
    mentioned_at    TEXT NOT NULL DEFAULT '', -- when a fold last added a message ('' = never); Catch-Up windows use MAX(created_at, mentioned_at)
    rule_action     TEXT NOT NULL DEFAULT '', -- what the owner's inbox_rules decide for this item: '' = no rule, 'top' or 'fold'; Go writes it in the transaction that writes the item or the rules (00290)
    rule_key        TEXT NOT NULL DEFAULT '', -- inbox_rules.rule_key of the rule that decided rule_action; '' = none (00290)
    unlisted_messages TEXT NOT NULL DEFAULT '', -- what rule matching needs about the item's messages that mentions does not list: JSON [{sender,kind}], each pair once (a thread item: every message; a channel item: those that fell off the list); '' = written before 00290; a pair with both values empty = messages nobody knows any more; no text, no screen reads it
    UNIQUE(channel_id, message_ts)
);
CREATE INDEX IF NOT EXISTS idx_inbox_items_status ON inbox_items(status);
CREATE INDEX IF NOT EXISTS idx_inbox_items_priority ON inbox_items(priority);
CREATE INDEX IF NOT EXISTS idx_inbox_items_updated ON inbox_items(updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_inbox_items_sender ON inbox_items(sender_user_id);
CREATE INDEX IF NOT EXISTS idx_inbox_items_snooze ON inbox_items(snooze_until);
CREATE INDEX IF NOT EXISTS idx_inbox_items_class_status ON inbox_items(item_class, status);
CREATE INDEX IF NOT EXISTS idx_inbox_items_archived ON inbox_items(archived_at);

-- Inbox learned rules — adaptive signal weights from implicit/explicit feedback
CREATE TABLE IF NOT EXISTS inbox_learned_rules (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    rule_type      TEXT NOT NULL CHECK(rule_type IN ('source_mute','source_boost','trigger_downgrade','trigger_boost')),
    scope_key      TEXT NOT NULL,
    weight         REAL NOT NULL,
    source         TEXT NOT NULL CHECK(source IN ('implicit','explicit_feedback','user_rule')),
    evidence_count INTEGER NOT NULL DEFAULT 0,
    last_updated   TEXT NOT NULL,
    pipeline       TEXT NOT NULL DEFAULT 'inbox',
    UNIQUE(rule_type, scope_key)
);
CREATE INDEX IF NOT EXISTS idx_inbox_learned_rules_scope ON inbox_learned_rules(rule_type, scope_key);

-- Quiet start (00290). inbox_rules: the owner's Inbox rules, written by the
-- Inbox setup and by Learned Rules, at most 20. A rule matches an item when
-- every non-empty array matches, any value of an array being enough; a rule
-- with all four arrays empty is refused. 'top' beats 'fold'; among equals the
-- lower position gives inbox_items.rule_key. Only Go writes it, in one
-- transaction with inbox_setup and the re-match of every open item.
CREATE TABLE IF NOT EXISTS inbox_rules (
    rule_key   TEXT NOT NULL PRIMARY KEY,                            -- random id; never reused
    action     TEXT NOT NULL CHECK (action IN ('top', 'fold')),
    senders    TEXT NOT NULL DEFAULT '[]',                           -- JSON array of inbox_items.sender_user_id values: namespaced Slack user ids ("<account>:<user>") and mail addresses; [] = any
    channels   TEXT NOT NULL DEFAULT '[]',                           -- JSON array of inbox_items.channel_id values: namespaced Slack channel ids ("<account>:<channel>"), or a mail key ("gmail:<account>:…", "imap:<account>:…"); [] = any
    projects   TEXT NOT NULL DEFAULT '[]',                           -- JSON array of "jira:<KEY>" and "linear:<KEY>"; [] = any
    kinds      TEXT NOT NULL DEFAULT '[]',                           -- JSON array of mention | dm | thread_reply | reaction | assigned | comment | email; [] = any
    label      TEXT NOT NULL DEFAULT '',                             -- the line the owner reads
    origin     TEXT NOT NULL CHECK (origin IN ('words', 'guess')),   -- from the owner's words, or from a guess marked important
    position   INTEGER NOT NULL DEFAULT 0,                           -- order in the list
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);

-- inbox_setup: the Inbox setup and the one-time fresh start, one row
-- (00290). The migration inserts it with state 'new', and fresh_start
-- 'pending' when the database already held an Inbox to clear (an inbox item,
-- a brief, an automation card of kind inbox, or an owner folder), else
-- 'none'. The fresh start is a daemon step in one transaction, never a
-- migration; inbox_last_processed_ts is not written by it.
CREATE TABLE IF NOT EXISTS inbox_setup (
    id                INTEGER PRIMARY KEY CHECK (id = 1),
    state             TEXT NOT NULL DEFAULT 'new' CHECK (state IN ('new', 'rules', 'skipped')), -- new = not set up; rules = set up (also after the last rule was removed); skipped = the owner skipped the setup
    words             TEXT NOT NULL DEFAULT '',                      -- what the owner wrote in the setup field
    revision          INTEGER NOT NULL DEFAULT 0,                    -- compare-and-set: a save carries the revision it was shown, as in inbox_folder_state
    fresh_start       TEXT NOT NULL DEFAULT 'none' CHECK (fresh_start IN ('none', 'pending', 'done')),
    fresh_start_at    INTEGER NOT NULL DEFAULT 0,                    -- the moment of the deletion, Unix seconds; 0 = never
    fresh_start_error TEXT NOT NULL DEFAULT '',                      -- why the last try failed; '' = none
    updated_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);

-- inbox_fresh_seen: what was already stored when the fresh start ran, one
-- short row per record, so a detector can tell an old record from a new one
-- where a time cannot (00290). A second condition next to the Inbox
-- watermark, never instead of it. Written once by the fresh start and never
-- cleaned up, except with their account: an account purge and the delete of a
-- Google, mail or calendar account remove its rows.
CREATE TABLE IF NOT EXISTS inbox_fresh_seen (
    source     TEXT NOT NULL,              -- the account's kind: google | imap | calendar | jira | linear
    account_id INTEGER NOT NULL,           -- the account of that kind (no foreign key: five account tables). An event of a CalDAV or ICS calendar (calendar_id "caldav:<id>", "ics:<id>") takes source 'calendar' and that id (calendar_accounts.id), never 0. An event of any other calendar takes source 'google' and its calendar's account, or 0 when the calendar names none: account 0 goes with 'google' only
    kind       TEXT NOT NULL,              -- mail | event | issue | comment | brief (the brief of the day ref was made before the fresh start; always 'google', account 0) | cleared (the one row ('google', 0, 'cleared', 'inbox'): version is the moment of the fresh start, Unix seconds, for a host whose inbox_setup does not have it yet)
    ref        TEXT NOT NULL,              -- the record's own id or key; a CalDAV or ICS event id embeds the calendar account ("caldav:<id>:…", "ics:<id>:…")
    version    TEXT NOT NULL DEFAULT '',   -- '' for mail and comments (seen for good); an issue's updated_at; an event's start, end, status and whether the owner is invited
    PRIMARY KEY (source, account_id, kind, ref)
);

-- Catch-Up — one persisted absence recap per time window (see 00061)
CREATE TABLE IF NOT EXISTS catchup_recaps (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    period_from     REAL NOT NULL,
    period_to       REAL NOT NULL,
    status          TEXT NOT NULL CHECK(status IN ('building','ready','failed')),
    tldr            TEXT NOT NULL DEFAULT '',
    body_json       TEXT NOT NULL DEFAULT '{}',
    coverage_json   TEXT NOT NULL DEFAULT '{}',
    error           TEXT NOT NULL DEFAULT '',
    regen_of_id     INTEGER REFERENCES catchup_recaps(id) ON DELETE SET NULL,
    acknowledged_at TEXT,
    model           TEXT NOT NULL DEFAULT '',
    input_tokens    INTEGER NOT NULL DEFAULT 0,
    output_tokens   INTEGER NOT NULL DEFAULT 0,
    cost_usd        REAL NOT NULL DEFAULT 0,
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_catchup_recaps_ack ON catchup_recaps(acknowledged_at, period_to DESC);

-- Feedback on AI-generated content (thumbs up/down)
CREATE TABLE IF NOT EXISTS feedback (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    entity_type TEXT NOT NULL CHECK(entity_type IN ('digest', 'track', 'decision', 'user_analysis', 'briefing', 'target', 'inbox', 'catchup_theme', 'situation')),
    entity_id   TEXT NOT NULL,       -- digest.id, tracks.id, or "digest_id:decision_idx"
    rating      INTEGER NOT NULL CHECK(rating IN (-1, 1)),  -- -1 = bad, +1 = good
    comment     TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);
CREATE INDEX IF NOT EXISTS idx_feedback_entity ON feedback(entity_type, entity_id);
CREATE INDEX IF NOT EXISTS idx_feedback_rating ON feedback(entity_type, rating);

-- Editable AI prompt templates with versioning
CREATE TABLE IF NOT EXISTS prompts (
    id         TEXT PRIMARY KEY,  -- 'digest.channel', 'digest.daily', 'tracks.extract', etc.
    template   TEXT NOT NULL,
    version    INTEGER NOT NULL DEFAULT 1,
    language   TEXT NOT NULL DEFAULT '',  -- '' = auto-detect, 'en', 'ru', etc.
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    customized INTEGER NOT NULL DEFAULT 0  -- 1 = a tuner/user edit moved this off the default lineage; Seed's auto-upgrade skips it
);

-- Prompt version history for rollback and audit
CREATE TABLE IF NOT EXISTS prompt_history (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    prompt_id  TEXT NOT NULL REFERENCES prompts(id) ON DELETE CASCADE,
    version    INTEGER NOT NULL,
    template   TEXT NOT NULL,
    reason     TEXT NOT NULL DEFAULT '',  -- "tuned: 12 negative feedbacks on decisions", "manual edit", "rollback to v3"
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);
CREATE INDEX IF NOT EXISTS idx_prompt_history_prompt ON prompt_history(prompt_id);
CREATE INDEX IF NOT EXISTS idx_prompt_history_version ON prompt_history(prompt_id, version);

-- User profile for personalization (role, team, reports, starred items)
CREATE TABLE IF NOT EXISTS user_profile (
    id                    INTEGER PRIMARY KEY,
    slack_user_id         TEXT NOT NULL UNIQUE,  -- namespaced "<slack_account_id>:<raw Slack user ID>" (see 00048)
    role                  TEXT NOT NULL DEFAULT '',
    team                  TEXT NOT NULL DEFAULT '',
    responsibilities      TEXT NOT NULL DEFAULT '[]',    -- JSON array of strings
    reports               TEXT NOT NULL DEFAULT '[]',    -- JSON array of Slack user_ids
    peers                 TEXT NOT NULL DEFAULT '[]',    -- JSON array of Slack user_ids
    manager               TEXT NOT NULL DEFAULT '',      -- namespaced Slack user_id (see 00048)
    starred_channels      TEXT NOT NULL DEFAULT '[]',    -- JSON array of channel_ids
    starred_people        TEXT NOT NULL DEFAULT '[]',    -- JSON array of Slack user_ids
    pain_points           TEXT NOT NULL DEFAULT '[]',    -- JSON array from onboarding
    track_focus           TEXT NOT NULL DEFAULT '[]',    -- JSON array of focus areas
    onboarding_done       INTEGER NOT NULL DEFAULT 0,
    custom_prompt_context TEXT NOT NULL DEFAULT '',
    created_at            TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at            TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);

-- User interaction edges (social graph) — computed per analysis window
CREATE TABLE IF NOT EXISTS user_interactions (
    user_a              TEXT NOT NULL,              -- current user ("me")
    user_b              TEXT NOT NULL,              -- the other person
    period_from         REAL NOT NULL,              -- analysis window start (Unix ts)
    period_to           REAL NOT NULL,              -- analysis window end (Unix ts)
    messages_to         INTEGER NOT NULL DEFAULT 0, -- A's messages in channels where B is active
    messages_from       INTEGER NOT NULL DEFAULT 0, -- B's messages in channels where A is active
    shared_channels     INTEGER NOT NULL DEFAULT 0, -- channels where both posted
    thread_replies_to   INTEGER NOT NULL DEFAULT 0, -- A replied to B's threads
    thread_replies_from INTEGER NOT NULL DEFAULT 0, -- B replied to A's threads
    shared_channel_ids  TEXT NOT NULL DEFAULT '[]', -- JSON array of shared channel IDs
    dm_messages_to      INTEGER NOT NULL DEFAULT 0, -- A's DM messages to B
    dm_messages_from    INTEGER NOT NULL DEFAULT 0, -- B's DM messages to A
    mentions_to         INTEGER NOT NULL DEFAULT 0, -- A @-mentioned B
    mentions_from       INTEGER NOT NULL DEFAULT 0, -- B @-mentioned A
    reactions_to        INTEGER NOT NULL DEFAULT 0, -- A reacted to B's messages
    reactions_from      INTEGER NOT NULL DEFAULT 0, -- B reacted to A's messages
    interaction_score   REAL NOT NULL DEFAULT 0,    -- weighted composite score
    connection_type     TEXT NOT NULL DEFAULT '',    -- peer, i_depend, depends_on_me, weak
    PRIMARY KEY (user_a, user_b, period_from, period_to)
);
CREATE INDEX IF NOT EXISTS idx_user_interactions_a ON user_interactions(user_a, period_from, period_to);

-- Unified people cards (per-user, per-window — combines analysis + guide)
CREATE TABLE IF NOT EXISTS people_cards (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id             TEXT NOT NULL,
    period_from         REAL NOT NULL,
    period_to           REAL NOT NULL,
    -- Computed stats (pure SQL, no AI)
    message_count       INTEGER NOT NULL DEFAULT 0,
    channels_active     INTEGER NOT NULL DEFAULT 0,
    threads_initiated   INTEGER NOT NULL DEFAULT 0,
    threads_replied     INTEGER NOT NULL DEFAULT 0,
    avg_message_length  REAL NOT NULL DEFAULT 0,
    active_hours_json   TEXT NOT NULL DEFAULT '{}',
    volume_change_pct   REAL NOT NULL DEFAULT 0,
    -- Analysis (from signals reduce)
    summary             TEXT NOT NULL DEFAULT '',
    communication_style TEXT NOT NULL DEFAULT '',
    decision_role       TEXT NOT NULL DEFAULT '',
    red_flags           TEXT NOT NULL DEFAULT '[]',
    highlights          TEXT NOT NULL DEFAULT '[]',
    accomplishments     TEXT NOT NULL DEFAULT '[]',
    -- Guide (coaching framing)
    communication_guide TEXT NOT NULL DEFAULT '',
    decision_style      TEXT NOT NULL DEFAULT '',
    tactics             TEXT NOT NULL DEFAULT '[]',
    -- Context
    relationship_context TEXT NOT NULL DEFAULT '',
    -- Status
    status              TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active', 'insufficient_data')),
    -- Metadata
    model               TEXT NOT NULL DEFAULT '',
    input_tokens        INTEGER NOT NULL DEFAULT 0,
    output_tokens       INTEGER NOT NULL DEFAULT 0,
    cost_usd            REAL NOT NULL DEFAULT 0,
    prompt_version      INTEGER NOT NULL DEFAULT 0,
    created_at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    UNIQUE(user_id, period_from, period_to)
);
CREATE INDEX IF NOT EXISTS idx_people_cards_user ON people_cards(user_id);
CREATE INDEX IF NOT EXISTS idx_people_cards_period ON people_cards(period_from, period_to);

-- People the owner stopped cards for (Stop card for this person; see 00195).
-- user_id is namespaced "<account>:<raw user id>"; written only by
-- `watchtower people exclude|include`. The people pipeline makes no card for
-- these ids.
CREATE TABLE IF NOT EXISTS people_card_exclusions (
    user_id    TEXT PRIMARY KEY,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);

-- People card summaries (cross-user team health for a time window)
CREATE TABLE IF NOT EXISTS people_card_summaries (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    period_from   REAL NOT NULL,
    period_to     REAL NOT NULL,
    summary       TEXT NOT NULL DEFAULT '',
    attention     TEXT NOT NULL DEFAULT '[]',
    tips          TEXT NOT NULL DEFAULT '[]',
    model         TEXT NOT NULL DEFAULT '',
    input_tokens  INTEGER NOT NULL DEFAULT 0,
    output_tokens INTEGER NOT NULL DEFAULT 0,
    cost_usd      REAL NOT NULL DEFAULT 0,
    prompt_version INTEGER NOT NULL DEFAULT 0,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    UNIQUE(period_from, period_to)
);

-- Daily personalized briefings
CREATE TABLE IF NOT EXISTS briefings (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    workspace_id     TEXT NOT NULL DEFAULT '',
    user_id          TEXT NOT NULL,
    date             TEXT NOT NULL,              -- YYYY-MM-DD
    role             TEXT NOT NULL DEFAULT '',
    attention        TEXT NOT NULL DEFAULT '[]',
    your_day         TEXT NOT NULL DEFAULT '[]',
    what_happened    TEXT NOT NULL DEFAULT '[]',
    team_pulse       TEXT NOT NULL DEFAULT '[]',
    coaching         TEXT NOT NULL DEFAULT '[]',
    model            TEXT NOT NULL DEFAULT '',
    input_tokens     INTEGER NOT NULL DEFAULT 0,
    output_tokens    INTEGER NOT NULL DEFAULT 0,
    cost_usd         REAL NOT NULL DEFAULT 0,
    prompt_version   INTEGER NOT NULL DEFAULT 0,
    read_at          TEXT,
    created_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    UNIQUE(user_id, date)
);
CREATE INDEX IF NOT EXISTS idx_briefings_user_date ON briefings(user_id, date DESC);

-- Per-channel user settings (mute for AI, favorite)
CREATE TABLE IF NOT EXISTS channel_settings (
    channel_id       TEXT PRIMARY KEY REFERENCES channels(id) ON DELETE CASCADE,
    is_muted_for_llm INTEGER NOT NULL DEFAULT 0,
    is_favorite      INTEGER NOT NULL DEFAULT 0,
    updated_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    sync_excluded    INTEGER NOT NULL DEFAULT 0,  -- 1 = Stop syncing: no new messages stored, except mentions of the user (see 00191)
    excluded_at      TEXT NOT NULL DEFAULT '',    -- when Stop syncing began
    catchup_from     REAL,                        -- Sync again's pending catch-up: fixed lower bound (unix); NULL = none
    catchup_to       REAL,                        -- the catch-up's moving upper bound (unix)
    muted_by_exclusion INTEGER NOT NULL DEFAULT 0, -- 1 = Stop syncing set the AI mute; Sync again lifts it
    muted_at         TEXT NOT NULL DEFAULT ''     -- when the AI mute turned on ('' = not muted)
);

-- Pipeline run history — logs every pipeline invocation (CLI, daemon, desktop)
CREATE TABLE IF NOT EXISTS pipeline_runs (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    pipeline         TEXT NOT NULL,                          -- 'digests', 'tracks', 'people', 'briefing'
    source           TEXT NOT NULL DEFAULT 'cli',            -- 'cli', 'daemon'
    model            TEXT NOT NULL DEFAULT '',
    status           TEXT NOT NULL DEFAULT 'running' CHECK(status IN ('running', 'done', 'error')),
    error_msg        TEXT NOT NULL DEFAULT '',
    items_found      INTEGER NOT NULL DEFAULT 0,
    input_tokens     INTEGER NOT NULL DEFAULT 0,
    output_tokens    INTEGER NOT NULL DEFAULT 0,
    cost_usd         REAL NOT NULL DEFAULT 0,
    total_api_tokens INTEGER NOT NULL DEFAULT 0,
    period_from      REAL,
    period_to        REAL,
    started_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    finished_at      TEXT,
    duration_seconds REAL NOT NULL DEFAULT 0,
    cache_read_tokens     INTEGER NOT NULL DEFAULT 0,  -- prompt-cache read tokens (billed cheaper, recorded separately)
    cache_creation_tokens INTEGER NOT NULL DEFAULT 0,  -- prompt-cache creation tokens
    host             TEXT NOT NULL DEFAULT '',     -- AOH: writer host id, '' = this host's own row (aoh 00001)
    origin_id        INTEGER                       -- AOH: the row's id on its writer host; NULL = local (aoh 00001)
);
CREATE INDEX IF NOT EXISTS idx_pipeline_runs_pipeline ON pipeline_runs(pipeline);
CREATE UNIQUE INDEX IF NOT EXISTS idx_pipeline_runs_host_origin ON pipeline_runs(host, origin_id);
CREATE INDEX IF NOT EXISTS idx_pipeline_runs_started ON pipeline_runs(started_at DESC);

-- Pipeline steps — per-step detail within a run
CREATE TABLE IF NOT EXISTS pipeline_steps (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id           INTEGER NOT NULL REFERENCES pipeline_runs(id) ON DELETE CASCADE,
    step             INTEGER NOT NULL,
    total            INTEGER NOT NULL,
    status           TEXT NOT NULL DEFAULT '',
    channel_id       TEXT NOT NULL DEFAULT '',  -- namespaced "<slack_account_id>:<raw channel ID>" (see 00048)
    channel_name     TEXT NOT NULL DEFAULT '',
    input_tokens     INTEGER NOT NULL DEFAULT 0,
    output_tokens    INTEGER NOT NULL DEFAULT 0,
    cost_usd         REAL NOT NULL DEFAULT 0,
    total_api_tokens INTEGER NOT NULL DEFAULT 0,
    message_count    INTEGER NOT NULL DEFAULT 0,
    period_from      REAL,
    period_to        REAL,
    duration_seconds REAL NOT NULL DEFAULT 0,
    created_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    host             TEXT NOT NULL DEFAULT '',     -- AOH: writer host id, '' = this host's own row (aoh 00004)
    origin_id        INTEGER                       -- AOH: the row's id on its writer host; NULL = local (aoh 00004)
);
CREATE INDEX IF NOT EXISTS idx_pipeline_steps_run ON pipeline_steps(run_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_pipeline_steps_host_origin ON pipeline_steps(host, origin_id);

-- Google Calendar calendars
CREATE TABLE IF NOT EXISTS calendar_calendars (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    is_primary  INTEGER NOT NULL DEFAULT 0,
    is_selected INTEGER NOT NULL DEFAULT 1,
    color       TEXT NOT NULL DEFAULT '',
    synced_at   TEXT NOT NULL DEFAULT '',
    account_id  INTEGER REFERENCES google_accounts(id)  -- NULL for caldav:/ics: rows (see 00043)
);

-- Calendar events (synced from Google Calendar)
CREATE TABLE IF NOT EXISTS calendar_events (
    id              TEXT PRIMARY KEY,
    calendar_id     TEXT NOT NULL REFERENCES calendar_calendars(id),
    title           TEXT NOT NULL DEFAULT '',
    description     TEXT NOT NULL DEFAULT '',
    location        TEXT NOT NULL DEFAULT '',
    start_time      TEXT NOT NULL,           -- ISO8601
    end_time        TEXT NOT NULL,           -- ISO8601
    organizer_email TEXT NOT NULL DEFAULT '',
    attendees       TEXT NOT NULL DEFAULT '[]',  -- JSON array
    is_recurring    INTEGER NOT NULL DEFAULT 0,
    is_all_day      INTEGER NOT NULL DEFAULT 0,
    event_status    TEXT NOT NULL DEFAULT 'confirmed',
    event_type      TEXT NOT NULL DEFAULT '',
    html_link       TEXT NOT NULL DEFAULT '',
    conference_url  TEXT NOT NULL DEFAULT '',  -- meeting join link (Meet/Zoom/Teams/Webex), '' when none (see 00044)
    raw_json        TEXT NOT NULL DEFAULT '{}',
    ical_uid        TEXT NOT NULL DEFAULT '',  -- dedup enabler across accounts/providers (see 00043)
    synced_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at      TEXT NOT NULL DEFAULT '',
    time_changed_at TEXT NOT NULL DEFAULT '',  -- sync pass that last saw start/end move, '' never (see 00079)
    rsvp_changed    TEXT NOT NULL DEFAULT '{}' -- JSON {lower(email): synced_at of the pass that saw their RSVP change} (see 00079)
);
CREATE INDEX IF NOT EXISTS idx_calendar_events_calendar ON calendar_events(calendar_id);
CREATE INDEX IF NOT EXISTS idx_calendar_events_start ON calendar_events(start_time);
CREATE INDEX IF NOT EXISTS idx_calendar_events_end ON calendar_events(end_time);

-- Calendar attendee email to Slack user_id mapping cache
CREATE TABLE IF NOT EXISTS calendar_attendee_map (
    email          TEXT PRIMARY KEY,
    slack_user_id  TEXT NOT NULL DEFAULT '',
    resolved_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);

CREATE TABLE IF NOT EXISTS meeting_prep_cache (
    event_id      TEXT PRIMARY KEY,
    result_json   TEXT NOT NULL DEFAULT '',
    user_notes    TEXT NOT NULL DEFAULT '',
    generated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);
CREATE INDEX IF NOT EXISTS idx_meeting_prep_cache_generated ON meeting_prep_cache(generated_at);

-- Multi-account Jira source: one row per connected Atlassian site (see 00049).
-- Site-scoped tables carry an account_id column with a composite PK (the
-- google_accounts route, not Slack's namespaced ids — issue keys are
-- user-visible and must stay bare). Bare-key lookups keep working; a key
-- shared by two sites is a documented v1 ambiguity.
CREATE TABLE IF NOT EXISTS jira_accounts (
    id                            INTEGER PRIMARY KEY AUTOINCREMENT,
    cloud_id                      TEXT NOT NULL DEFAULT '',
    site_url                      TEXT NOT NULL DEFAULT '',
    site_name                     TEXT NOT NULL DEFAULT '',
    label                         TEXT NOT NULL DEFAULT '',
    status                        TEXT NOT NULL DEFAULT 'ok',  -- ok | error | revoked | removed | purged
    error                         TEXT NOT NULL DEFAULT '',
    enabled                       INTEGER NOT NULL DEFAULT 1,
    memory_jira_last_extracted_ts REAL NOT NULL DEFAULT 0,  -- per-account memory extraction watermark (was on workspace)
    ideas_jira_floor              TEXT NOT NULL DEFAULT '',  -- ideas registry floor: per-account Jira comment-sync watermark for the jira pre-digest (see 00050)
    created_at                    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    owner_account_id              TEXT NOT NULL DEFAULT '',  -- the connecting person's own Atlassian identity from GET /rest/api/3/myself; feeds db.ResolveOwner's Jira rung (see 00071)
    owner_email                   TEXT NOT NULL DEFAULT '',
    owner_display_name            TEXT NOT NULL DEFAULT '',
    access_ok_at      TEXT NOT NULL DEFAULT '',  -- RFC 3339 UTC of the last confirmed authenticated call; '' = unknown (see 00148)
    revoked_at        TEXT NOT NULL DEFAULT '',  -- RFC 3339 UTC when status turned revoked; cleared by ok (see 00148)
    company_slug      TEXT NOT NULL DEFAULT '',  -- company bundle (<workspace>/company/<slug>.json) whose OAuth client the account signed in with; '' = our shared client (see 00210)
    auth_kind         TEXT NOT NULL DEFAULT 'oauth' CHECK (auth_kind IN ('oauth','api_token')),  -- OAuth token or Atlassian API token (see 00210)
    last_pdr_at       TEXT NOT NULL DEFAULT ''   -- RFC 3339 UTC of the last whole-account Personal Data Reporting pass; '' = never (see 00210)
);

-- Jira boards
CREATE TABLE IF NOT EXISTS jira_boards (
    account_id INTEGER NOT NULL REFERENCES jira_accounts(id) ON DELETE CASCADE,
    id INTEGER NOT NULL, name TEXT NOT NULL, project_key TEXT NOT NULL DEFAULT '',
    board_type TEXT NOT NULL DEFAULT '', is_selected INTEGER NOT NULL DEFAULT 0,
    issue_count INTEGER NOT NULL DEFAULT 0, synced_at TEXT NOT NULL DEFAULT '',
    raw_columns_json TEXT NOT NULL DEFAULT '',
    raw_config_json TEXT NOT NULL DEFAULT '',
    llm_profile_json TEXT NOT NULL DEFAULT '',
    workflow_summary TEXT NOT NULL DEFAULT '',
    user_overrides_json TEXT NOT NULL DEFAULT '',
    config_hash TEXT NOT NULL DEFAULT '',
    profile_generated_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (account_id, id)
);

-- Jira custom fields (discovered from API, classified by LLM)
CREATE TABLE IF NOT EXISTS jira_custom_fields (
    account_id INTEGER NOT NULL REFERENCES jira_accounts(id) ON DELETE CASCADE,
    id TEXT NOT NULL,
    name TEXT NOT NULL,
    field_type TEXT NOT NULL,
    items_type TEXT NOT NULL DEFAULT '',
    is_useful INTEGER NOT NULL DEFAULT 0,
    usage_hint TEXT NOT NULL DEFAULT '',
    synced_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (account_id, id)
);

-- Per-board custom field mapping
CREATE TABLE IF NOT EXISTS jira_board_field_map (
    account_id INTEGER NOT NULL REFERENCES jira_accounts(id) ON DELETE CASCADE,
    board_id INTEGER NOT NULL,
    field_id TEXT NOT NULL,
    role TEXT NOT NULL,
    PRIMARY KEY (account_id, board_id, field_id)
);

-- Jira issues
CREATE TABLE IF NOT EXISTS jira_issues (
    account_id INTEGER NOT NULL REFERENCES jira_accounts(id) ON DELETE CASCADE,
    key TEXT NOT NULL, id TEXT NOT NULL DEFAULT '', project_key TEXT NOT NULL,
    board_id INTEGER,
    summary TEXT NOT NULL, description_text TEXT NOT NULL DEFAULT '',
    issue_type TEXT NOT NULL DEFAULT '', issue_type_category TEXT NOT NULL DEFAULT '',
    is_bug INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL, status_category TEXT NOT NULL,
    status_category_changed_at TEXT NOT NULL DEFAULT '',
    assignee_account_id TEXT NOT NULL DEFAULT '', assignee_email TEXT NOT NULL DEFAULT '',
    assignee_display_name TEXT NOT NULL DEFAULT '', assignee_slack_id TEXT NOT NULL DEFAULT '',
    reporter_account_id TEXT NOT NULL DEFAULT '', reporter_email TEXT NOT NULL DEFAULT '',
    reporter_display_name TEXT NOT NULL DEFAULT '', reporter_slack_id TEXT NOT NULL DEFAULT '',
    priority TEXT NOT NULL DEFAULT '', story_points REAL,
    due_date TEXT NOT NULL DEFAULT '', sprint_id INTEGER, sprint_name TEXT NOT NULL DEFAULT '',
    epic_key TEXT NOT NULL DEFAULT '',
    labels TEXT NOT NULL DEFAULT '[]', components TEXT NOT NULL DEFAULT '[]',
    fix_versions TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL, updated_at TEXT NOT NULL, resolved_at TEXT NOT NULL DEFAULT '',
    raw_json TEXT NOT NULL DEFAULT '',
    custom_fields_json TEXT NOT NULL DEFAULT '', -- custom field name → readable value; "_people" holds picker account ids
    synced_at TEXT NOT NULL, is_deleted INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (account_id, key)
);
CREATE INDEX IF NOT EXISTS idx_jira_issues_project ON jira_issues(project_key);
CREATE INDEX IF NOT EXISTS idx_jira_issues_assignee ON jira_issues(assignee_account_id);
CREATE INDEX IF NOT EXISTS idx_jira_issues_status_cat ON jira_issues(status_category);
CREATE INDEX IF NOT EXISTS idx_jira_issues_sprint ON jira_issues(sprint_id);
CREATE INDEX IF NOT EXISTS idx_jira_issues_epic ON jira_issues(epic_key);
CREATE INDEX IF NOT EXISTS idx_jira_issues_updated ON jira_issues(updated_at);
CREATE INDEX IF NOT EXISTS idx_jira_issues_due ON jira_issues(due_date);
CREATE INDEX IF NOT EXISTS idx_jira_issues_board ON jira_issues(board_id);

-- Jira sprints
CREATE TABLE IF NOT EXISTS jira_sprints (
    account_id INTEGER NOT NULL REFERENCES jira_accounts(id) ON DELETE CASCADE,
    id INTEGER NOT NULL, board_id INTEGER NOT NULL, name TEXT NOT NULL,
    state TEXT NOT NULL, goal TEXT NOT NULL DEFAULT '',
    start_date TEXT NOT NULL DEFAULT '', end_date TEXT NOT NULL DEFAULT '',
    complete_date TEXT NOT NULL DEFAULT '', synced_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (account_id, id)
);

-- Jira issue links
CREATE TABLE IF NOT EXISTS jira_issue_links (
    account_id INTEGER NOT NULL REFERENCES jira_accounts(id) ON DELETE CASCADE,
    id TEXT NOT NULL, source_key TEXT NOT NULL, target_key TEXT NOT NULL,
    link_type TEXT NOT NULL, synced_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (account_id, id)
);
CREATE INDEX IF NOT EXISTS idx_jira_issue_links_target ON jira_issue_links(account_id, target_key);
CREATE INDEX IF NOT EXISTS idx_jira_issue_links_source ON jira_issue_links(account_id, source_key);

-- Jira user mapping — intentionally NOT account-scoped: Atlassian account
-- ids are globally unique across sites (see 00049)
CREATE TABLE IF NOT EXISTS jira_user_map (
    jira_account_id TEXT PRIMARY KEY, email TEXT NOT NULL DEFAULT '',
    slack_user_id TEXT NOT NULL DEFAULT '', display_name TEXT NOT NULL DEFAULT '',
    match_method TEXT NOT NULL DEFAULT '', match_confidence REAL NOT NULL DEFAULT 0,
    resolved_at TEXT NOT NULL DEFAULT ''
);

-- Slack <-> issue links (key detection) — intentionally NOT account-scoped:
-- keys detected in Slack text are site-ambiguous by nature (see 00049).
-- Written by the tracker-neutral key detector
-- (internal/issuekey). tracker is 'jira' or 'linear'; a key prefix known to
-- both trackers writes one link per tracker (00144, was jira_slack_links).
CREATE TABLE IF NOT EXISTS issue_slack_links (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    tracker TEXT NOT NULL DEFAULT 'jira' CHECK (tracker IN ('jira','linear')),
    issue_key TEXT NOT NULL,
    channel_id TEXT NOT NULL DEFAULT '',
    message_ts TEXT NOT NULL DEFAULT '',
    track_id INTEGER,
    digest_id INTEGER,
    link_type TEXT NOT NULL DEFAULT 'mention',
    detected_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);
CREATE INDEX IF NOT EXISTS idx_issue_slack_links_issue ON issue_slack_links(issue_key);
CREATE INDEX IF NOT EXISTS idx_issue_slack_links_channel ON issue_slack_links(channel_id, message_ts);
CREATE INDEX IF NOT EXISTS idx_issue_slack_links_track ON issue_slack_links(track_id);
CREATE INDEX IF NOT EXISTS idx_issue_slack_links_digest ON issue_slack_links(digest_id);
-- One identity per link kind and tracker (see 00067, 00144): only a mention
-- carries a real message_ts, so a track link is identified by its track and a
-- decision link by its digest. A shared identity made them overwrite one another.
CREATE UNIQUE INDEX IF NOT EXISTS idx_issue_slack_links_mention_identity
    ON issue_slack_links(tracker, issue_key, channel_id, message_ts) WHERE link_type = 'mention';
CREATE UNIQUE INDEX IF NOT EXISTS idx_issue_slack_links_track_identity
    ON issue_slack_links(tracker, issue_key, track_id) WHERE link_type = 'track';
CREATE UNIQUE INDEX IF NOT EXISTS idx_issue_slack_links_decision_identity
    ON issue_slack_links(tracker, issue_key, digest_id) WHERE link_type = 'decision';

CREATE INDEX IF NOT EXISTS idx_jira_issues_assignee_slack ON jira_issues(assignee_slack_id);
CREATE INDEX IF NOT EXISTS idx_jira_issues_assignee_status ON jira_issues(assignee_slack_id, status_category);
-- Bare-key lookups: the composite PK leads with account_id, so this index is
-- what keeps `WHERE key = ?` off a full scan (see 00049)
CREATE INDEX IF NOT EXISTS idx_jira_issues_key ON jira_issues(key);
CREATE INDEX IF NOT EXISTS idx_jira_issues_synced ON jira_issues(synced_at);

-- Jira sync state
CREATE TABLE IF NOT EXISTS jira_sync_state (
    account_id INTEGER NOT NULL REFERENCES jira_accounts(id) ON DELETE CASCADE,
    project_key TEXT NOT NULL, last_synced_at TEXT NOT NULL DEFAULT '',
    issues_synced INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '',
    last_error_at TEXT NOT NULL DEFAULT '',
    -- One-time field refetch (00214): cursor = last Jira issue id rewritten;
    -- pending = 1 until a page comes back empty.
    fields_refetch_after_id INTEGER NOT NULL DEFAULT 0,
    fields_refetch_pending INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (account_id, project_key)
);

-- Linear (00119)
-- Linear connector raw store (docs/superpowers/specs/2026-10-15-linear-integration-design.md §4.1).
-- One linear_accounts row per Linear workspace; every other table is scoped by
-- account_id. Issues are keyed by Linear's UUID: the human key ("ENG-12") moves
-- when an issue changes team, so it is a mutable column with previous_keys.
CREATE TABLE IF NOT EXISTS linear_accounts (
    id                       INTEGER PRIMARY KEY AUTOINCREMENT,
    org_id                   TEXT NOT NULL DEFAULT '',
    url_key                  TEXT NOT NULL DEFAULT '',
    org_name                 TEXT NOT NULL DEFAULT '',
    label                    TEXT NOT NULL DEFAULT '',
    status                   TEXT NOT NULL DEFAULT 'ok',  -- ok | error | revoked | removed | purged
    error                    TEXT NOT NULL DEFAULT '',
    enabled                  INTEGER NOT NULL DEFAULT 1,
    owner_user_id            TEXT NOT NULL DEFAULT '',
    owner_email              TEXT NOT NULL DEFAULT '',
    owner_display_name       TEXT NOT NULL DEFAULT '',
    memory_last_extracted_ts REAL NOT NULL DEFAULT 0,
    ideas_floor              TEXT NOT NULL DEFAULT '',
    moved_watermark          TEXT NOT NULL DEFAULT '',  -- moved-issue reconcile cursor; advances only on success
    created_at               TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    access_ok_at      TEXT NOT NULL DEFAULT '',  -- RFC 3339 UTC of the last confirmed authenticated call; '' = unknown (see 00148)
    revoked_at        TEXT NOT NULL DEFAULT '',  -- RFC 3339 UTC when status turned revoked; cleared by ok (see 00148)
    company_slug      TEXT NOT NULL DEFAULT ''   -- company bundle (<workspace>/company/<slug>.json) whose OAuth client the account signed in with; '' = our shared client (see 00210)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_linear_accounts_org ON linear_accounts(org_id) WHERE org_id != '';

CREATE TABLE IF NOT EXISTS linear_teams (
    account_id  INTEGER NOT NULL REFERENCES linear_accounts(id) ON DELETE CASCADE,
    id          TEXT NOT NULL,
    key         TEXT NOT NULL DEFAULT '',
    name        TEXT NOT NULL DEFAULT '',
    is_selected INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (account_id, id)
);
CREATE INDEX IF NOT EXISTS idx_linear_teams_key ON linear_teams(key);

CREATE TABLE IF NOT EXISTS linear_sync_state (
    account_id     INTEGER NOT NULL REFERENCES linear_accounts(id) ON DELETE CASCADE,
    team_id        TEXT NOT NULL,
    watermark      TEXT NOT NULL DEFAULT '',
    last_synced_at TEXT NOT NULL DEFAULT '',
    last_error     TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (account_id, team_id)
);

CREATE TABLE IF NOT EXISTS linear_issues (
    account_id            INTEGER NOT NULL REFERENCES linear_accounts(id) ON DELETE CASCADE,
    id                    TEXT NOT NULL,
    key                   TEXT NOT NULL,
    previous_keys         TEXT NOT NULL DEFAULT '[]',
    team_id               TEXT NOT NULL DEFAULT '',
    team_key              TEXT NOT NULL DEFAULT '',
    title                 TEXT NOT NULL DEFAULT '',
    description_text      TEXT NOT NULL DEFAULT '',
    state_name            TEXT NOT NULL DEFAULT '',
    state_type            TEXT NOT NULL DEFAULT '',
    status_category       TEXT NOT NULL DEFAULT 'todo',
    state_changed_at      TEXT NOT NULL DEFAULT '',
    assignee_id           TEXT NOT NULL DEFAULT '',
    assignee_email        TEXT NOT NULL DEFAULT '',
    assignee_display_name TEXT NOT NULL DEFAULT '',
    assignee_slack_id     TEXT NOT NULL DEFAULT '',
    creator_id            TEXT NOT NULL DEFAULT '',
    creator_email         TEXT NOT NULL DEFAULT '',
    creator_display_name  TEXT NOT NULL DEFAULT '',
    creator_slack_id      TEXT NOT NULL DEFAULT '',
    priority              INTEGER NOT NULL DEFAULT 0,
    estimate              REAL,
    due_date              TEXT NOT NULL DEFAULT '',
    cycle_id              TEXT NOT NULL DEFAULT '',
    project_id            TEXT NOT NULL DEFAULT '',
    parent_id             TEXT NOT NULL DEFAULT '',
    labels                TEXT NOT NULL DEFAULT '[]',
    url                   TEXT NOT NULL DEFAULT '',
    created_at            TEXT NOT NULL DEFAULT '',
    updated_at            TEXT NOT NULL DEFAULT '',
    completed_at          TEXT NOT NULL DEFAULT '',
    canceled_at           TEXT NOT NULL DEFAULT '',
    raw_json              TEXT NOT NULL DEFAULT '{}',
    synced_at             TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    is_deleted            INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (account_id, id)
);
CREATE INDEX IF NOT EXISTS idx_linear_issues_key ON linear_issues(key);
CREATE INDEX IF NOT EXISTS idx_linear_issues_team ON linear_issues(account_id, team_id);
CREATE INDEX IF NOT EXISTS idx_linear_issues_assignee ON linear_issues(assignee_id);
CREATE INDEX IF NOT EXISTS idx_linear_issues_assignee_status ON linear_issues(assignee_slack_id, status_category);
CREATE INDEX IF NOT EXISTS idx_linear_issues_status_cat ON linear_issues(status_category);
CREATE INDEX IF NOT EXISTS idx_linear_issues_cycle ON linear_issues(cycle_id);
CREATE INDEX IF NOT EXISTS idx_linear_issues_project ON linear_issues(project_id);
CREATE INDEX IF NOT EXISTS idx_linear_issues_updated ON linear_issues(updated_at);
CREATE INDEX IF NOT EXISTS idx_linear_issues_due ON linear_issues(due_date);
CREATE INDEX IF NOT EXISTS idx_linear_issues_synced ON linear_issues(synced_at);

CREATE TABLE IF NOT EXISTS linear_comments (
    account_id          INTEGER NOT NULL REFERENCES linear_accounts(id) ON DELETE CASCADE,
    id                  TEXT NOT NULL,
    issue_id            TEXT NOT NULL,
    issue_key           TEXT NOT NULL DEFAULT '',
    author_id           TEXT NOT NULL DEFAULT '',
    author_display_name TEXT NOT NULL DEFAULT '',
    body_text           TEXT NOT NULL DEFAULT '',
    mentioned_user_ids  TEXT NOT NULL DEFAULT '[]',
    created_at          TEXT NOT NULL DEFAULT '',
    updated_at          TEXT NOT NULL DEFAULT '',
    synced_at           TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    PRIMARY KEY (account_id, id)
);
CREATE INDEX IF NOT EXISTS idx_linear_comments_issue_author ON linear_comments(issue_key, author_id);
CREATE INDEX IF NOT EXISTS idx_linear_comments_created ON linear_comments(created_at);
CREATE INDEX IF NOT EXISTS idx_linear_comments_synced ON linear_comments(synced_at);

CREATE TABLE IF NOT EXISTS linear_issue_history (
    account_id         INTEGER NOT NULL REFERENCES linear_accounts(id) ON DELETE CASCADE,
    id                 TEXT NOT NULL,
    field              TEXT NOT NULL CHECK (field IN ('status','assignee')),
    issue_id           TEXT NOT NULL,
    from_value         TEXT NOT NULL DEFAULT '',
    from_string        TEXT NOT NULL DEFAULT '',
    to_value           TEXT NOT NULL DEFAULT '',
    to_string          TEXT NOT NULL DEFAULT '',
    actor_id           TEXT NOT NULL DEFAULT '',
    actor_display_name TEXT NOT NULL DEFAULT '',
    changed_at         TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (account_id, id, field)
);
CREATE INDEX IF NOT EXISTS idx_linear_history_issue ON linear_issue_history(account_id, issue_id, changed_at);

CREATE TABLE IF NOT EXISTS linear_cycles (
    account_id   INTEGER NOT NULL REFERENCES linear_accounts(id) ON DELETE CASCADE,
    id           TEXT NOT NULL,
    team_id      TEXT NOT NULL DEFAULT '',
    number       INTEGER NOT NULL DEFAULT 0,
    name         TEXT NOT NULL DEFAULT '',
    starts_at    TEXT NOT NULL DEFAULT '',
    ends_at      TEXT NOT NULL DEFAULT '',
    completed_at TEXT NOT NULL DEFAULT '',
    progress     REAL NOT NULL DEFAULT 0,
    synced_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    PRIMARY KEY (account_id, id)
);

CREATE TABLE IF NOT EXISTS linear_projects (
    account_id  INTEGER NOT NULL REFERENCES linear_accounts(id) ON DELETE CASCADE,
    id          TEXT NOT NULL,
    name        TEXT NOT NULL DEFAULT '',
    state       TEXT NOT NULL DEFAULT '',
    progress    REAL NOT NULL DEFAULT 0,
    target_date TEXT NOT NULL DEFAULT '',
    lead_id     TEXT NOT NULL DEFAULT '',
    url         TEXT NOT NULL DEFAULT '',
    synced_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    PRIMARY KEY (account_id, id)
);

-- issue_id blocks/relates to/duplicates related_issue_id ("A blocks B").
CREATE TABLE IF NOT EXISTS linear_relations (
    account_id       INTEGER NOT NULL REFERENCES linear_accounts(id) ON DELETE CASCADE,
    id               TEXT NOT NULL,
    issue_id         TEXT NOT NULL,
    related_issue_id TEXT NOT NULL,
    type             TEXT NOT NULL,
    PRIMARY KEY (account_id, id)
);
CREATE INDEX IF NOT EXISTS idx_linear_relations_related ON linear_relations(account_id, related_issue_id, type);
CREATE INDEX IF NOT EXISTS idx_linear_relations_issue ON linear_relations(account_id, issue_id);

-- Workflow states and labels of the selected teams (migration 00142), mirrored
-- by the sync. linear_labels.team_id '' = a workspace label.
CREATE TABLE IF NOT EXISTS linear_workflow_states (
    account_id INTEGER NOT NULL REFERENCES linear_accounts(id) ON DELETE CASCADE,
    team_id    TEXT NOT NULL DEFAULT '',
    id         TEXT NOT NULL,
    name       TEXT NOT NULL DEFAULT '',
    type       TEXT NOT NULL DEFAULT '',
    position   REAL NOT NULL DEFAULT 0,
    PRIMARY KEY (account_id, id)
);
CREATE INDEX IF NOT EXISTS idx_linear_states_team ON linear_workflow_states(account_id, team_id, position);

CREATE TABLE IF NOT EXISTS linear_labels (
    account_id INTEGER NOT NULL REFERENCES linear_accounts(id) ON DELETE CASCADE,
    id         TEXT NOT NULL,
    team_id    TEXT NOT NULL DEFAULT '',
    name       TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (account_id, id)
);
CREATE INDEX IF NOT EXISTS idx_linear_labels_team ON linear_labels(account_id, team_id);

-- Linear user UUIDs are global, so the map is not account-scoped (the
-- jira_user_map precedent).
CREATE TABLE IF NOT EXISTS linear_user_map (
    linear_user_id   TEXT PRIMARY KEY,
    email            TEXT NOT NULL DEFAULT '',
    display_name     TEXT NOT NULL DEFAULT '',
    slack_user_id    TEXT NOT NULL DEFAULT '',
    match_method     TEXT NOT NULL DEFAULT '',
    match_confidence REAL NOT NULL DEFAULT 0,
    resolved_at      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_linear_user_map_slack ON linear_user_map(slack_user_id);

-- Tracker-neutral read layer over Jira and Linear (migration 00120).
-- Tracker-neutral read layer over Jira and Linear (spec §4.2). Plain
-- projections: every normalization (status_category, state_changed_at) is
-- written by the connectors, so the views stay index-friendly. The branch
-- aliases ji/li are pinned by TestTrackerIssues_OwnerOpenQueryUsesIndexes.
CREATE VIEW IF NOT EXISTS tracker_issues AS
SELECT 'jira' AS tracker, ji.account_id, ji.id AS issue_id, ji.key, ji.project_key,
       ji.summary AS title, ji.description_text, ji.status, ji.status_category,
       ji.status_category_changed_at AS status_changed_at,
       ji.assignee_account_id AS assignee_id, ji.assignee_email, ji.assignee_display_name, ji.assignee_slack_id,
       ji.reporter_account_id AS reporter_id, ji.reporter_display_name, ji.reporter_slack_id,
       ji.priority,
       CASE ji.priority WHEN 'Highest' THEN 1 WHEN 'High' THEN 2 WHEN 'Medium' THEN 3
                        WHEN 'Low' THEN 4 WHEN 'Lowest' THEN 5 ELSE 0 END AS priority_rank,
       ji.story_points AS points, ji.due_date,
       COALESCE(CAST(ji.sprint_id AS TEXT), '') AS iteration_id, ji.sprint_name AS iteration_name,
       CASE WHEN ji.epic_key != '' THEN 'epic' ELSE '' END AS container_kind,
       ji.epic_key AS container_id,
       COALESCE((SELECT e.summary FROM jira_issues e WHERE e.account_id = ji.account_id AND e.key = ji.epic_key), '') AS container_name,
       '' AS parent_key, ji.labels, ji.is_bug,
       CASE WHEN LOWER(ji.status) LIKE '%block%' THEN 1 ELSE 0 END AS is_blocked,
       COALESCE((SELECT a.site_url FROM jira_accounts a WHERE a.id = ji.account_id), '') || '/browse/' || ji.key AS url,
       ji.created_at, ji.updated_at, ji.resolved_at, ji.synced_at, ji.is_deleted
FROM jira_issues ji
UNION ALL
SELECT 'linear', li.account_id, li.id, li.key, li.team_key,
       li.title, li.description_text, li.state_name, li.status_category, li.state_changed_at,
       li.assignee_id, li.assignee_email, li.assignee_display_name, li.assignee_slack_id,
       li.creator_id, li.creator_display_name, li.creator_slack_id,
       CASE li.priority WHEN 1 THEN 'Urgent' WHEN 2 THEN 'High' WHEN 3 THEN 'Medium' WHEN 4 THEN 'Low' ELSE '' END,
       CASE WHEN li.priority BETWEEN 1 AND 4 THEN li.priority ELSE 0 END,
       li.estimate, li.due_date, li.cycle_id,
       COALESCE((SELECT CASE WHEN c.name != '' THEN c.name ELSE 'Cycle ' || c.number END
                 FROM linear_cycles c WHERE c.account_id = li.account_id AND c.id = li.cycle_id), ''),
       CASE WHEN li.project_id != '' THEN 'project' ELSE '' END,
       li.project_id,
       COALESCE((SELECT p.name FROM linear_projects p WHERE p.account_id = li.account_id AND p.id = li.project_id), ''),
       COALESCE((SELECT par.key FROM linear_issues par WHERE par.account_id = li.account_id AND par.id = li.parent_id), ''),
       li.labels,
       EXISTS (SELECT 1 FROM json_each(li.labels) WHERE LOWER(value) = 'bug'),
       EXISTS (SELECT 1 FROM linear_relations r JOIN linear_issues b ON b.account_id = r.account_id AND b.id = r.issue_id
               WHERE r.account_id = li.account_id AND r.related_issue_id = li.id AND r.type = 'blocks'
                 AND b.status_category != 'done' AND b.is_deleted = 0),
       li.url, li.created_at, li.updated_at,
       CASE WHEN li.completed_at != '' THEN li.completed_at ELSE li.canceled_at END,
       li.synced_at, li.is_deleted
FROM linear_issues li;

CREATE VIEW IF NOT EXISTS tracker_comments AS
SELECT 'jira' AS tracker, account_id, id, issue_key, author_account_id AS author_id, author AS author_display_name,
       body_text, NULL AS mentioned_ids, created_at, updated_at, synced_at
FROM jira_comments
UNION ALL
SELECT 'linear', c.account_id, c.id,
       COALESCE((SELECT i.key FROM linear_issues i WHERE i.account_id = c.account_id AND i.id = c.issue_id), c.issue_key),
       c.author_id, c.author_display_name, c.body_text, c.mentioned_user_ids, c.created_at, c.updated_at, c.synced_at
FROM linear_comments c;

CREATE VIEW IF NOT EXISTS tracker_history AS
SELECT 'jira' AS tracker, account_id, issue_key, history_id AS id, field, from_value, from_string,
       to_value, to_string, author_account_id AS actor_id, author_display_name AS actor_display_name, changed_at
FROM jira_issue_changelog
UNION ALL
SELECT 'linear', h.account_id, COALESCE((SELECT i.key FROM linear_issues i WHERE i.account_id = h.account_id AND i.id = h.issue_id), ''),
       h.id, h.field, h.from_value, h.from_string, h.to_value, h.to_string, h.actor_id, h.actor_display_name, h.changed_at
FROM linear_issue_history h;

CREATE VIEW IF NOT EXISTS tracker_iterations AS
SELECT 'jira' AS tracker, s.account_id, CAST(s.id AS TEXT) AS id, s.name, s.state, s.start_date AS starts_at,
       s.end_date AS ends_at, s.complete_date AS completed_at,
       COALESCE((SELECT b.project_key FROM jira_boards b WHERE b.account_id = s.account_id AND b.id = s.board_id), '') AS project_key
FROM jira_sprints s
UNION ALL
SELECT 'linear', c.account_id, c.id,
       CASE WHEN c.name != '' THEN c.name ELSE 'Cycle ' || c.number END,
       CASE WHEN c.completed_at != '' OR (c.ends_at != '' AND c.ends_at < strftime('%Y-%m-%dT%H:%M:%fZ','now')) THEN 'closed'
            WHEN c.starts_at != '' AND c.starts_at > strftime('%Y-%m-%dT%H:%M:%fZ','now') THEN 'future'
            ELSE 'active' END,
       c.starts_at, c.ends_at, c.completed_at,
       COALESCE((SELECT t.key FROM linear_teams t WHERE t.account_id = c.account_id AND t.id = c.team_id), '')
FROM linear_cycles c;

CREATE VIEW IF NOT EXISTS tracker_people AS
SELECT 'jira' AS tracker, jira_account_id AS user_id, email, slack_user_id, display_name FROM jira_user_map
UNION ALL
SELECT 'linear', linear_user_id, email, slack_user_id, display_name FROM linear_user_map;

CREATE VIEW IF NOT EXISTS tracker_accounts AS
SELECT 'jira' AS tracker, id, CASE WHEN label != '' THEN label ELSE site_name END AS label, site_url AS url, status, enabled
FROM jira_accounts
WHERE enabled = 1 AND status != 'removed'
UNION ALL
SELECT 'linear', id, CASE WHEN label != '' THEN label ELSE org_name END,
       CASE WHEN url_key != '' THEN 'https://linear.app/' || url_key ELSE '' END, status, enabled
FROM linear_accounts
WHERE enabled = 1 AND status != 'removed';

-- Meeting notes (questions + freeform notes linked to calendar events)
CREATE TABLE IF NOT EXISTS meeting_notes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id TEXT NOT NULL,
    type TEXT NOT NULL CHECK(type IN ('question', 'note')),
    text TEXT NOT NULL DEFAULT '',
    is_checked INTEGER NOT NULL DEFAULT 0,
    sort_order INTEGER NOT NULL DEFAULT 0,
    task_id INTEGER,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);
CREATE INDEX IF NOT EXISTS idx_meeting_notes_event ON meeting_notes(event_id);

-- Meeting recaps (AI-generated post-meeting summary; one row per event). A
-- surrogate id PK + nullable UNIQUE event_id ON DELETE SET NULL (see 00056) —
-- the meeting_transcripts shape — so a recap outlives its calendar event when
-- the daemon's stale-event cleanup ages the event out (event_id nulled)
-- instead of being cascade-deleted. transcript_id is the durable link back to
-- the meeting_transcripts row (also ON DELETE SET NULL) so an orphaned recap
-- (event deleted) stays reachable via GetMeetingRecapByTranscript.
CREATE TABLE IF NOT EXISTS meeting_recaps (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id      TEXT UNIQUE REFERENCES calendar_events(id) ON DELETE SET NULL,
    transcript_id INTEGER REFERENCES meeting_transcripts(id) ON DELETE SET NULL,
    source_text   TEXT NOT NULL,
    recap_json    TEXT NOT NULL,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);

-- Meeting transcripts: locally-transcribed meeting audio (WhisperKit in the
-- Desktop app). One row per recording. event_id is NULL for ad-hoc recordings
-- and survives event deletion (SET NULL) — a transcript must outlive its
-- calendar event. audio_path is NULLed by the daemon retention phase once the
-- audio file is deleted; transcript_text is kept forever. summary_json holds
-- the recap for ad-hoc recordings only (event-linked recaps live in
-- meeting_recaps). segments_json is a JSON array of per-utterance segments
-- ({"idx","start_sec","end_sec","speaker","text","deleted"}); NULL for legacy
-- rows. Invariant: when non-NULL, transcript_text = render(segments where
-- !deleted). speakers_json is a JSON array of per-cluster voice embeddings
-- ({"speaker","embedding"}); NULL when the diarizer produced none.
-- chapters_json is the AI-generated chapter breakdown
-- ({"overall_summary", "chapters": [{"title","start_sec","end_sec",
-- "participants","summary","decisions","action_items","open_questions"}]});
-- each action item is {"text","converted_target_id"} — converted_target_id
-- links the Target created from it.
CREATE TABLE IF NOT EXISTS meeting_transcripts (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id        TEXT REFERENCES calendar_events(id) ON DELETE SET NULL,
    title           TEXT NOT NULL,
    audio_path      TEXT,
    duration_sec    INTEGER NOT NULL DEFAULT 0,
    lang_stats      TEXT NOT NULL DEFAULT '',
    transcript_text TEXT NOT NULL,
    summary_json    TEXT,
    notes_md        TEXT,
    segments_json   TEXT,
    speakers_json   TEXT,
    chapters_json   TEXT,
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    speaker_names_changed_at TEXT,
    summary_updated_at TEXT,
    private         INTEGER NOT NULL DEFAULT 0 CHECK (private IN (0, 1)) -- 1 = never sent to an AI provider; skip it in every prompt-feeding read
);
CREATE INDEX IF NOT EXISTS idx_meeting_transcripts_event ON meeting_transcripts(event_id);

-- FTS5 virtual table for full-text search on meeting transcripts
CREATE VIRTUAL TABLE IF NOT EXISTS transcripts_fts USING fts5(
    text,
    transcript_id UNINDEXED,
    title UNINDEXED,
    tokenize='porter unicode61'
);

-- Triggers to keep the FTS index in sync with meeting_transcripts. The index
-- is keyed by rowid: transcripts_fts.rowid = meeting_transcripts.id
-- (migration 00147).
CREATE TRIGGER IF NOT EXISTS meeting_transcripts_ai AFTER INSERT ON meeting_transcripts
WHEN NEW.transcript_text != ''
BEGIN
    DELETE FROM transcripts_fts WHERE rowid = NEW.id;
    INSERT INTO transcripts_fts(rowid, text, transcript_id, title)
    VALUES (NEW.id, NEW.transcript_text, NEW.id, NEW.title);
END;

CREATE TRIGGER IF NOT EXISTS meeting_transcripts_ad AFTER DELETE ON meeting_transcripts
BEGIN
    DELETE FROM transcripts_fts WHERE rowid = OLD.id;
END;

CREATE TRIGGER IF NOT EXISTS meeting_transcripts_au AFTER UPDATE OF transcript_text, title ON meeting_transcripts
WHEN OLD.transcript_text != NEW.transcript_text OR OLD.title != NEW.title
BEGIN
    DELETE FROM transcripts_fts WHERE rowid = OLD.id;
    INSERT INTO transcripts_fts(rowid, text, transcript_id, title)
    SELECT NEW.id, NEW.transcript_text, NEW.id, NEW.title
    WHERE NEW.transcript_text != '';
END;

-- Unstemmed words of the same transcripts, for the Meetings tab's search of
-- half-typed words (migration 00269). Contentless: rowid =
-- meeting_transcripts.id, no text can be read back; "ё" is indexed as "е".
-- M* keeps combining marks (Hindi, pointed Hebrew) inside a word.
-- owner-only: includes private recordings; no Go reader (MEETPRIV-02)
CREATE VIRTUAL TABLE IF NOT EXISTS transcripts_prefix_fts USING fts5(
    text, content='', contentless_delete=1, detail=none,
    tokenize="unicode61 remove_diacritics 2 categories 'L* N* Co M*'"
);

CREATE TRIGGER IF NOT EXISTS meeting_transcripts_prefix_ai AFTER INSERT ON meeting_transcripts
WHEN NEW.transcript_text != ''
BEGIN
    DELETE FROM transcripts_prefix_fts WHERE rowid = NEW.id;
    INSERT INTO transcripts_prefix_fts(rowid, text)
    VALUES (NEW.id, replace(replace(NEW.transcript_text, 'ё', 'е'), 'Ё', 'Е'));
END;

CREATE TRIGGER IF NOT EXISTS meeting_transcripts_prefix_ad AFTER DELETE ON meeting_transcripts
BEGIN
    DELETE FROM transcripts_prefix_fts WHERE rowid = OLD.id;
END;

CREATE TRIGGER IF NOT EXISTS meeting_transcripts_prefix_au AFTER UPDATE OF transcript_text ON meeting_transcripts
WHEN OLD.transcript_text != NEW.transcript_text
BEGIN
    DELETE FROM transcripts_prefix_fts WHERE rowid = OLD.id;
    INSERT INTO transcripts_prefix_fts(rowid, text)
    SELECT NEW.id, replace(replace(NEW.transcript_text, 'ё', 'е'), 'Ё', 'Е')
    WHERE NEW.transcript_text != '';
END;

-- Voice registry (migration 00080, spec
-- docs/superpowers/specs/2026-09-28-voice-registry-design.md): voice_prints
-- is one row per known person, learned from manual speaker renames in the
-- Desktop transcript view (person_key = attendee email, or a normalized
-- display name when no email). Voices live as per-sample rows in
-- voice_samples (nearest-sample matching, owner anchors, self-training,
-- imports) rather than one centroid embedding per person. Prints are
-- exported only by an explicit owner action as an encrypted file of
-- embeddings (never automatically).
CREATE TABLE IF NOT EXISTS voice_prints (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    person_key   TEXT NOT NULL UNIQUE,
    display_name TEXT NOT NULL,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);

-- One row per imported voice-print file (an owner sharing their exported
-- prints with a colleague). file_sha256 is the dedup key for a re-import.
CREATE TABLE IF NOT EXISTS voice_imports (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    sender_name   TEXT NOT NULL,
    sender_email  TEXT NOT NULL DEFAULT '',
    file_sha256   TEXT NOT NULL UNIQUE,
    people_count  INTEGER NOT NULL,
    sample_count  INTEGER NOT NULL,
    model_version TEXT NOT NULL,
    imported_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);

-- Per-sample voice embeddings (256-dim float32, little-endian BLOB): owner
-- anchors (origin='owner', anchor=1, the only samples an owner directly
-- confirmed), auto self-training samples pulled from diarized transcripts,
-- and imported samples from a colleague's voice_imports file. A sample is
-- matched nearest-neighbor, not centroid-averaged. anchor=1 is restricted to
-- origin='owner' by the CHECK below.
CREATE TABLE IF NOT EXISTS voice_samples (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    person_id     INTEGER NOT NULL REFERENCES voice_prints(id) ON DELETE CASCADE,
    embedding     BLOB NOT NULL,
    model_version TEXT NOT NULL,
    origin        TEXT NOT NULL CHECK (origin IN ('owner', 'auto', 'imported')),
    anchor        INTEGER NOT NULL DEFAULT 0 CHECK (anchor IN (0, 1)),
    status        TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'pending', 'retired')),
    transcript_id INTEGER REFERENCES meeting_transcripts(id) ON DELETE SET NULL,
    cluster_label TEXT,
    channel       TEXT NOT NULL DEFAULT 'unknown' CHECK (channel IN ('room', 'remote', 'unknown')),
    score         REAL,
    speech_sec    REAL NOT NULL DEFAULT 0,
    import_id     INTEGER REFERENCES voice_imports(id) ON DELETE CASCADE,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    CHECK (anchor = 0 OR origin = 'owner')
);
CREATE INDEX IF NOT EXISTS idx_voice_samples_person_status ON voice_samples(person_id, status);
CREATE INDEX IF NOT EXISTS idx_voice_samples_transcript ON voice_samples(transcript_id);

-- Queue of speaker-cluster labeling tasks the owner should resolve (an
-- unsure/unknown diarized cluster, an import awaiting confirmation, a
-- conflict, or a relabel). At most one pending task per transcript+cluster.
CREATE TABLE IF NOT EXISTS voice_label_queue (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    transcript_id       INTEGER NOT NULL REFERENCES meeting_transcripts(id) ON DELETE CASCADE,
    cluster_label       TEXT NOT NULL,
    reason              TEXT NOT NULL CHECK (reason IN ('unsure', 'unknown', 'import_confirm', 'conflict', 'relabel')),
    suggested_person_id INTEGER REFERENCES voice_prints(id) ON DELETE SET NULL,
    score               REAL,
    status              TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'done', 'skipped')),
    created_at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    resolved_at         TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_voice_label_queue_open ON voice_label_queue(transcript_id, cluster_label) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS idx_voice_label_queue_status ON voice_label_queue(status, created_at);

-- Gmail messages (synced inbox items from Gmail). account_id + composite PK
-- scope messages per Google account (see 00043); calendar_auth_state/
-- gmail_auth_state singletons are retired in favor of google_accounts below.
CREATE TABLE IF NOT EXISTS gmail_messages (
    account_id     INTEGER NOT NULL REFERENCES google_accounts(id) ON DELETE CASCADE,
    id             TEXT NOT NULL,                 -- Gmail message ID
    thread_id      TEXT NOT NULL DEFAULT '',
    from_email     TEXT NOT NULL DEFAULT '',
    from_name      TEXT NOT NULL DEFAULT '',
    to_json        TEXT NOT NULL DEFAULT '[]',    -- JSON array of recipient emails (To)
    cc_json        TEXT NOT NULL DEFAULT '[]',    -- JSON array of recipient emails (Cc)
    subject        TEXT NOT NULL DEFAULT '',
    snippet        TEXT NOT NULL DEFAULT '',      -- Gmail-provided preview (~200 chars)
    body_text      TEXT NOT NULL DEFAULT '',      -- full plain-text body (truncated at sync)
    internal_date  TEXT NOT NULL DEFAULT '',      -- ISO8601 message time
    labels_json    TEXT NOT NULL DEFAULT '[]',    -- JSON array of Gmail label IDs
    is_unread      INTEGER NOT NULL DEFAULT 0,
    permalink      TEXT NOT NULL DEFAULT '',
    synced_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    PRIMARY KEY (account_id, id)
);
CREATE INDEX IF NOT EXISTS idx_gmail_messages_thread ON gmail_messages(thread_id, account_id, internal_date);
CREATE INDEX IF NOT EXISTS idx_gmail_messages_synced ON gmail_messages(synced_at);
CREATE INDEX IF NOT EXISTS idx_gmail_messages_account_date ON gmail_messages(account_id, internal_date);

-- Multi-account Google source: one row per connected Google account (Gmail
-- and/or Calendar). Replaces the calendar_auth_state / gmail_auth_state
-- singletons — status/error/watermarks now live per account here (see 00043).
CREATE TABLE IF NOT EXISTS google_accounts (
    id                             INTEGER PRIMARY KEY AUTOINCREMENT,
    email                          TEXT NOT NULL DEFAULT '',
    label                          TEXT NOT NULL DEFAULT '',
    client_id                      TEXT NOT NULL DEFAULT '',  -- non-secret half of a custom OAuth client; '' = build-time default
    calendar_enabled               INTEGER NOT NULL DEFAULT 0,
    gmail_enabled                  INTEGER NOT NULL DEFAULT 0,
    status                         TEXT NOT NULL DEFAULT 'ok',  -- ok | error | revoked | purged
    error                          TEXT NOT NULL DEFAULT '',
    gmail_last_internal_date       REAL NOT NULL DEFAULT 0,   -- per-account Gmail sync watermark
    memory_gmail_last_extracted_ts REAL NOT NULL DEFAULT 0,   -- per-account memory extraction watermark
    ideas_email_floor              REAL NOT NULL DEFAULT 0,   -- ideas registry floor: per-account Gmail internalDate watermark for the email pre-digest (see 00050)
    deletions_checked_at           TEXT NOT NULL DEFAULT '',  -- RFC 3339 UTC of the last Gmail ID diff (see 00139)
    created_at                     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at                     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    access_ok_at      TEXT NOT NULL DEFAULT '',  -- RFC 3339 UTC of the last confirmed authenticated call; '' = unknown (see 00148)
    revoked_at        TEXT NOT NULL DEFAULT '',  -- RFC 3339 UTC when status turned revoked; cleared by ok (see 00148)
    company_slug      TEXT NOT NULL DEFAULT ''   -- company bundle (<workspace>/company/<slug>.json) whose OAuth client the account signed in with; '' = our shared client (see 00210)
);

-- Multi-account Slack source: one row per connected Slack workspace.
-- Every Slack-derived id column across the schema (channels.id, users.id,
-- messages.channel_id/user_id, etc.) is namespaced "<accountID>:<rawID>" so
-- multiple workspaces can coexist without id collisions (see 00048).
CREATE TABLE IF NOT EXISTS slack_accounts (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    team_id           TEXT NOT NULL DEFAULT '',
    team_name         TEXT NOT NULL DEFAULT '',
    team_domain       TEXT NOT NULL DEFAULT '',
    label             TEXT NOT NULL DEFAULT '',
    current_user_id   TEXT NOT NULL DEFAULT '',  -- namespaced, e.g. "1:U0123"
    status            TEXT NOT NULL DEFAULT 'ok',  -- ok | error | revoked | removed | purged
    error             TEXT NOT NULL DEFAULT '',
    enabled           INTEGER NOT NULL DEFAULT 1,
    search_last_date  TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    reaction_commands_seeded_at TEXT NOT NULL DEFAULT '',  -- when the reaction-commands ledger was seeded with this account's history; '' = never
    reaction_events_seeded_at TEXT NOT NULL DEFAULT '',  -- when reaction_events was seeded with this account's existing reactions (no events fired); '' = never
    roster_synced_at  TEXT NOT NULL DEFAULT '',  -- last full users.list roster fetch (sync and sync --users-only); '' = never
    deletion_sweep_day TEXT NOT NULL DEFAULT '',  -- last UTC day (YYYY-MM-DD) the Slack deletion sweep finished (see 00139)
    access_ok_at      TEXT NOT NULL DEFAULT '',  -- RFC 3339 UTC of the last confirmed authenticated call; '' = unknown (see 00148)
    revoked_at        TEXT NOT NULL DEFAULT '',  -- RFC 3339 UTC when status turned revoked; cleared by ok (see 00148)
    first_cycle_at    TEXT NOT NULL DEFAULT '',  -- RFC 3339 UTC of the account's first sync attempt; older messages a sync stores keep their post time as synced_at (see 00190)
    emoji_scope_missing INTEGER NOT NULL DEFAULT 0,  -- 1 = a legacy token (no recorded grant) lacks emoji:read; the emoji sync skips the account until a re-login (see 00195)
    people_prune_done_at TEXT NOT NULL DEFAULT '',  -- RFC 3339 UTC when the one-time pass deleting people cards of non-partners finished; '' = pending (see 00195)
    client_id         TEXT NOT NULL DEFAULT '',  -- Slack app client id the token was issued through; '' = connected before 00196, backfilled once (see 00196)
    app_id            TEXT NOT NULL DEFAULT '',  -- Slack App ID from oauth.v2.access; '' = unknown (see 00196)
    refresh_token_expires_at TEXT NOT NULL DEFAULT '',  -- RFC 3339 UTC expiry of a rotated token's refresh token; '' = no rotation (see 00196)
    company_slug      TEXT NOT NULL DEFAULT ''   -- company bundle (<workspace>/company/<slug>.json) whose OAuth client the account signed in with; '' = our shared client (see 00210)
);

-- One row per team whose own Slack app this install set up (slack app
-- create|adopt). "Connected" = an ok slack_accounts row with the same
-- client_id; never stored here (see 00196).
CREATE TABLE IF NOT EXISTS slack_app_setups (
    team_id              TEXT PRIMARY KEY,
    team_name            TEXT NOT NULL DEFAULT '',
    app_id               TEXT NOT NULL,
    client_id            TEXT NOT NULL,
    link_written         INTEGER NOT NULL DEFAULT 0,  -- 1 = the connect link is on the app's About page
    install_requested_at TEXT NOT NULL DEFAULT '',    -- RFC 3339 UTC of an admin approval request; '' = none
    created_at           TEXT NOT NULL,
    updated_at           TEXT NOT NULL
);

-- Multi-account IMAP/Outlook email source: one row per connected mailbox
-- (email_accounts) plus its synced messages (imap_messages). status/error
-- live directly on email_accounts, the same pattern google_accounts uses
-- for Gmail's multi-account model.
CREATE TABLE IF NOT EXISTS email_accounts (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    provider       TEXT NOT NULL CHECK(provider IN ('imap','outlook')),
    email_address  TEXT NOT NULL DEFAULT '',
    host           TEXT NOT NULL DEFAULT '',
    port           INTEGER NOT NULL DEFAULT 0,
    security       TEXT NOT NULL DEFAULT 'ssl' CHECK(security IN ('ssl','starttls','none')),
    folder         TEXT NOT NULL DEFAULT 'INBOX',
    label          TEXT NOT NULL DEFAULT '',      -- user-facing display name
    status         TEXT NOT NULL DEFAULT 'ok',    -- ok | error | revoked
    error          TEXT NOT NULL DEFAULT '',
    last_uid       INTEGER NOT NULL DEFAULT 0,    -- sync watermark: highest IMAP UID synced
    uidvalidity    INTEGER NOT NULL DEFAULT 0,    -- IMAP UIDVALIDITY; a change means last_uid must reset
    created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    ideas_email_floor REAL NOT NULL DEFAULT 0,    -- ideas registry floor: unix seconds of the newest imap_messages.internal_date the email pre-digest mined (see 00135)
    company_slug   TEXT NOT NULL DEFAULT ''       -- Outlook only: company bundle whose Microsoft client the account signed in with; '' = our shared client (see 00210)
);

CREATE TABLE IF NOT EXISTS imap_messages (
    account_id     INTEGER NOT NULL REFERENCES email_accounts(id) ON DELETE CASCADE,
    uid            INTEGER NOT NULL,              -- IMAP UID; unique within (account_id, uidvalidity, uid)
    uidvalidity    INTEGER NOT NULL DEFAULT 0,    -- IMAP UIDVALIDITY epoch this uid was assigned under
    from_email     TEXT NOT NULL DEFAULT '',
    from_name      TEXT NOT NULL DEFAULT '',
    to_json        TEXT NOT NULL DEFAULT '[]',    -- JSON array of recipient emails (To)
    cc_json        TEXT NOT NULL DEFAULT '[]',    -- JSON array of recipient emails (Cc)
    subject        TEXT NOT NULL DEFAULT '',
    snippet        TEXT NOT NULL DEFAULT '',
    body_text      TEXT NOT NULL DEFAULT '',      -- full plain-text body (truncated at sync)
    internal_date  TEXT NOT NULL DEFAULT '',      -- ISO8601 message time
    is_unread      INTEGER NOT NULL DEFAULT 0,
    permalink      TEXT NOT NULL DEFAULT '',
    synced_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    PRIMARY KEY (account_id, uidvalidity, uid)
);
CREATE INDEX IF NOT EXISTS idx_imap_messages_synced ON imap_messages(synced_at);
CREATE INDEX IF NOT EXISTS idx_imap_messages_account_date ON imap_messages(account_id, internal_date);

-- Multi-account open-protocol calendar sources: one row per connected CalDAV
-- server or secret ICS feed (the calendar analog of email_accounts). Events
-- land in the shared calendar_events table scoped by calendar_id =
-- 'caldav:<id>' / 'ics:<id>'. For provider='ics' the url column stays empty:
-- the secret feed URL is a credential and lives in the per-account
-- credential file, never the DB.
CREATE TABLE IF NOT EXISTS calendar_accounts (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    provider   TEXT NOT NULL CHECK(provider IN ('caldav','ics')),
    username   TEXT NOT NULL DEFAULT '',
    url        TEXT NOT NULL DEFAULT '',      -- CalDAV server base URL ONLY; empty for provider='ics'
    label      TEXT NOT NULL DEFAULT '',      -- user-facing display name
    status     TEXT NOT NULL DEFAULT 'ok',    -- ok | error | revoked
    error      TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);

-- Jira releases (fix versions)
CREATE TABLE IF NOT EXISTS jira_releases (
    account_id INTEGER NOT NULL REFERENCES jira_accounts(id) ON DELETE CASCADE,
    id INTEGER NOT NULL,
    project_key TEXT NOT NULL,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    release_date TEXT NOT NULL DEFAULT '',
    released INTEGER NOT NULL DEFAULT 0,
    archived INTEGER NOT NULL DEFAULT 0,
    synced_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (account_id, id),
    UNIQUE(account_id, project_key, name)
);

-- Day plans (AI-generated daily schedule for the current user)
CREATE TABLE IF NOT EXISTS day_plans (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id              TEXT NOT NULL,
    plan_date            TEXT NOT NULL,
    status               TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','archived')),
    has_conflicts        INTEGER NOT NULL DEFAULT 0,
    conflict_summary     TEXT,
    generated_at         TEXT NOT NULL,
    last_regenerated_at  TEXT,
    regenerate_count     INTEGER NOT NULL DEFAULT 0,
    feedback_history     TEXT,
    prompt_version       TEXT,
    briefing_id          INTEGER,
    read_at              TEXT,
    created_at           TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    updated_at           TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    UNIQUE (user_id, plan_date),
    FOREIGN KEY (briefing_id) REFERENCES briefings(id) ON DELETE SET NULL
);
CREATE INDEX IF NOT EXISTS idx_day_plans_date ON day_plans(plan_date DESC);
CREATE INDEX IF NOT EXISTS idx_day_plans_user_date ON day_plans(user_id, plan_date DESC);

-- Day plan items (individual blocks/backlog entries within a day plan)
CREATE TABLE IF NOT EXISTS day_plan_items (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    day_plan_id  INTEGER NOT NULL,
    kind         TEXT NOT NULL CHECK (kind IN ('timeblock','backlog')),
    source_type  TEXT NOT NULL CHECK (source_type IN ('task','briefing_attention','jira','linear','calendar','manual','focus')),
    source_id    TEXT,
    title        TEXT NOT NULL,
    description  TEXT,
    rationale    TEXT,
    start_time   TEXT,
    end_time     TEXT,
    duration_min INTEGER,
    priority     TEXT CHECK (priority IS NULL OR priority IN ('high','medium','low')),
    status       TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','done','skipped')),
    order_index  INTEGER NOT NULL DEFAULT 0,
    tags         TEXT,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    updated_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    FOREIGN KEY (day_plan_id) REFERENCES day_plans(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_day_plan_items_plan ON day_plan_items(day_plan_id);
CREATE INDEX IF NOT EXISTS idx_day_plan_items_source ON day_plan_items(source_type, source_id);

-- Situations (clusters of inbox signals composed into a single narrative unit
-- for the secretary dashboard). Frozen read-only history since migration 00070
-- (inbox demolition): the composer and its cards are gone, no writer remains,
-- and every row that was still 'open' was set to 'stale'. Kept because
-- converted_target_id/converted_track_id links and targets.source_type =
-- 'situation' rows still point here.
CREATE TABLE IF NOT EXISTS situations (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    title           TEXT NOT NULL,
    kind            TEXT NOT NULL DEFAULT 'external' CHECK(kind IN ('external','target_update','track_update','mixed')),
    status          TEXT NOT NULL DEFAULT 'open' CHECK(status IN ('open','done','dismissed','converted','stale','snoozed')),
    snooze_until    TEXT NOT NULL DEFAULT '',
    priority        TEXT NOT NULL DEFAULT 'medium' CHECK(priority IN ('high','medium','low')),
    rank            REAL NOT NULL DEFAULT 0,
    ai_reason       TEXT NOT NULL DEFAULT '',
    summary         TEXT NOT NULL DEFAULT '',
    why_matters     TEXT NOT NULL DEFAULT '',
    chronology      TEXT NOT NULL DEFAULT '',
    card_status     TEXT NOT NULL DEFAULT 'none' CHECK(card_status IN ('none','ready','failed')),
    card_generated_at TEXT,
    target_id       INTEGER,
    track_id        INTEGER,
    converted_target_id INTEGER,
    converted_track_id  INTEGER,
    last_signal_at  TEXT NOT NULL DEFAULT '',
    resolved_reason TEXT NOT NULL DEFAULT '',
    -- The secretary's "looks resolved" mark (DASH-07): set by the composer's
    -- suggest_resolve op when new material shows the story concluded without the
    -- owner acting; cleared by a later merge without a re-suggest, or by the
    -- user's "Keep open". Never closes the situation — status stays 'open'.
    suggested_resolution TEXT NOT NULL DEFAULT '',
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);
CREATE INDEX IF NOT EXISTS idx_situations_status_rank ON situations(status, rank DESC);
CREATE INDEX IF NOT EXISTS idx_situations_updated ON situations(updated_at DESC);

-- Situation signals (join table linking situations to their constituent inbox items)
CREATE TABLE IF NOT EXISTS situation_signals (
    situation_id   INTEGER NOT NULL REFERENCES situations(id) ON DELETE CASCADE,
    inbox_item_id  INTEGER NOT NULL REFERENCES inbox_items(id) ON DELETE CASCADE,
    UNIQUE(situation_id, inbox_item_id)
);
CREATE INDEX IF NOT EXISTS idx_situation_signals_item ON situation_signals(inbox_item_id);

-- Secretary memory index — rebuildable SQLite mirror of the markdown vault
-- (files + git are the source of truth; MEM-02: drop all memory_* tables and
-- reindex reproduces this index).
CREATE TABLE IF NOT EXISTS memory_nodes (
    id            TEXT PRIMARY KEY,             -- ent_*/ep_*/sum_*/bel_*
    type          TEXT NOT NULL CHECK (type IN ('entity','episode','rollup','belief')),
    tier          TEXT NOT NULL CHECK (tier IN ('short','long')),
    status        TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','closed','tombstone','shaken','retired')),  -- shaken/retired are belief-only (see 00018)
    redirect_to   TEXT,
    title         TEXT NOT NULL DEFAULT '',
    path          TEXT NOT NULL,                -- vault-relative file path
    content_hash  TEXT NOT NULL,                -- sha256 of file bytes at last index
    indexed_at    TEXT NOT NULL,
    subject       TEXT NOT NULL DEFAULT '',     -- belief subject entity id, '' for non-beliefs; file-derived (see 00019)
    confidence    REAL NOT NULL DEFAULT 0,      -- belief confidence 0..1, 0 for non-beliefs; file-derived (see 00019)
    importance_score REAL NOT NULL DEFAULT 0    -- merged override-or-computed importance snapshot, refreshed by Reconcile/Rebuild (see 00037, MEM-16)
);

-- Alias → node lookup (natural keys like slack IDs, 'situation:<id>', names).
CREATE TABLE IF NOT EXISTS memory_aliases (
    alias    TEXT PRIMARY KEY COLLATE NOCASE,
    node_id  TEXT NOT NULL REFERENCES memory_nodes(id)
);

-- Access accounting bumped by memory_open (not by memory_recall).
CREATE TABLE IF NOT EXISTS memory_node_stats (
    node_id          TEXT PRIMARY KEY REFERENCES memory_nodes(id),
    access_count     INTEGER NOT NULL DEFAULT 0,
    last_accessed_at TEXT
);

-- FTS5 index over node titles/bodies for memory_recall.
CREATE VIRTUAL TABLE IF NOT EXISTS memory_fts USING fts5(
    id UNINDEXED, title, body
);

-- Unresolved extractor entity hints, persisted for concept-entity promotion
-- once a hint recurs across enough distinct episodes (see 00018). Runtime
-- accumulation like memory_node_stats — excluded from the MEM-02 reindex-
-- equivalence comparison and NOT cleared by a reindex.
CREATE TABLE IF NOT EXISTS memory_entity_hints (
    hint        TEXT NOT NULL,          -- normalized (lowercased, trimmed) hint text
    episode_id  TEXT NOT NULL,          -- the ep_* node that emitted it (distinct-episode counting)
    first_seen  TEXT NOT NULL,
    promoted_to TEXT NOT NULL DEFAULT '', -- ent_* once a concept entity was created; '' until then
    PRIMARY KEY (hint, episode_id)
);

-- Phase-4 dispute flags (see 00019): a SIDE TABLE, not a memory_nodes
-- column — runtime state set by the belief pass / weekly reflection when a
-- belief's evidence looks contested. Write-only since migration 00070: the
-- inbox watchtower detector that read and cleared these flags (minting a
-- decision_made item for the Dashboard) went with the inbox demolition, so
-- the writers stay under MEM-06..08 and no surface reads them today (MEM-10).
-- Same memory_node_stats precedent: excluded from the MEM-02
-- reindex-equivalence comparison by construction (it lives outside
-- memory_nodes and Reconcile/Rebuild never touch it).
CREATE TABLE IF NOT EXISTS memory_dispute_flags (
    node_id     TEXT PRIMARY KEY REFERENCES memory_nodes(id),
    flagged_at  TEXT NOT NULL,
    reason      TEXT NOT NULL DEFAULT ''
);

-- Phase-5 slice-1 per-entity engagement aggregates (see 00042): the
-- retention-importance input Phase-3's RetentionInputs/RetentionScore
-- stubbed out. Its writer, the mechanical interaction-ingest step, was removed
-- with the inbox demolition (every one of its sources — inbox_feedback,
-- situation thumbs, situation verdicts — went with it), so existing rows stay
-- readable by retention scoring and no new ones are produced. A dedicated side
-- table — not memory_nodes columns, not memory_node_stats (which stays
-- write-dead). Runtime state derived from interaction rows: MEM-02-exempt like
-- memory_entity_hints (NOT like memory_node_stats) — it must survive
-- DropMemoryIndex/reindex because the rows that produced these aggregates may
-- be long gone.
CREATE TABLE IF NOT EXISTS memory_engagement (
    node_id             TEXT PRIMARY KEY REFERENCES memory_nodes(id),
    engaged_count       INTEGER NOT NULL DEFAULT 0,
    dismissed_count     INTEGER NOT NULL DEFAULT 0,
    last_interaction_at TEXT NOT NULL DEFAULT ''
);

-- Phase-5 slice-3 (see 00034): derived index of each episode/rollup node's
-- `## Provenance` refs, so a channel+window lookup does not require a full
-- vault body re-scan. Rebuildable from vault files — INSIDE the MEM-02
-- reindex-equivalence set (an extension, not a weakening; owner-review
-- flagged). scheme='' for bare Slack channel_id refs; mail:/cal:/chat:/act:
-- prefixed refs carry their scheme, naturally excluded from a Slack channel
-- window query.
CREATE TABLE IF NOT EXISTS memory_provenance (
    node_id     TEXT NOT NULL REFERENCES memory_nodes(id),
    scheme      TEXT NOT NULL DEFAULT '',
    channel_id  TEXT NOT NULL,
    ts_raw      TEXT NOT NULL,
    ts_unix     REAL NOT NULL,
    sender_id   TEXT NOT NULL DEFAULT '',    -- per-message sender (Slack user_id / Gmail from_email); '' for cal:/chat:/act: schemes (see 00038, Slice B)
    PRIMARY KEY (node_id, channel_id, ts_raw)
);
CREATE INDEX IF NOT EXISTS idx_memory_provenance_window ON memory_provenance(channel_id, ts_unix);
CREATE INDEX IF NOT EXISTS idx_memory_provenance_sender ON memory_provenance(sender_id);

-- Phase-5 slice-3 (see 00034): dark compare-mode telemetry
-- (memory.renders.digest_compare) — memory-owned, never the legacy
-- digests/digest_topics tables (MEM-05/MEM-14). Not a memory_nodes child;
-- not vault-derived, so DropMemoryIndex leaves it alone. Never read by any
-- UI; a pure reader of digests/digest_topics/messages writes here.
CREATE TABLE IF NOT EXISTS memory_digest_shadow (
    id                   INTEGER PRIMARY KEY,
    channel_id           TEXT NOT NULL,  -- namespaced "<slack_account_id>:<raw channel ID>" (see 00048)
    period_from          REAL NOT NULL,
    period_to            REAL NOT NULL,
    legacy_digest_id     INTEGER NOT NULL DEFAULT 0,
    rendered_json        TEXT NOT NULL,
    coverage             REAL NOT NULL DEFAULT 0,
    render_refs_rejected INTEGER NOT NULL DEFAULT 0,
    model                TEXT NOT NULL DEFAULT '',
    created_at           TEXT NOT NULL,
    UNIQUE(channel_id, period_from, period_to)
);

-- Wave-4 cost fix (see 00069): the "done today" memo for the three staggered
-- memory steps. dueForRewrite/dueForReflect are day-granular and STATELESS, so
-- on their slot day they answered "due" on every daemon cycle; the strong map
-- render had no change gate on its AI call at all. One row per (step, node_id):
-- node_id is the entity id for the per-node 'rewrite' step and '' for the
-- workspace-wide 'reflect'/'map' steps. last_run_at is the last ATTEMPT (not
-- success — a dispute-only reflect run writes no vault commit, so the git log
-- cannot serve as its memo); fingerprint is the sha256 of the rendered map
-- prompt input. No FK onto memory_nodes (DropMemoryIndex toggles FKs off around
-- its delete; a stale row is harmless and self-overwrites on the next stamp).
-- Runtime cadence state, NOT vault-derived: deliberately excluded from
-- DropMemoryIndex like memory_engagement/memory_entity_hints — a reindex that
-- erased it would re-trigger the strong-tier cost spike it removes (MEM-02).
CREATE TABLE IF NOT EXISTS memory_step_state (
    step        TEXT NOT NULL,            -- 'rewrite' | 'reflect' | 'map'
    node_id     TEXT NOT NULL DEFAULT '', -- entity id for 'rewrite'; '' for the workspace-wide steps
    last_run_at TEXT NOT NULL DEFAULT '', -- RFC3339 UTC of the last attempt
    fingerprint TEXT NOT NULL DEFAULT '', -- sha256 of the map prompt input; '' for the other steps
    PRIMARY KEY (step, node_id)
);

-- Extraction attempt budget (see 00093, MEM-04): one row per failing Slack
-- extraction window, keyed by channel + first message's raw Slack ts. After
-- the budget the window is quarantined (quarantined_at set) and its messages,
-- channel_id with raw ts from first_ts to last_ts, are skipped so the
-- watermark can pass them; the row stays as the record of what memory never
-- read.
-- Runtime state, excluded from DropMemoryIndex (MEM-02).
CREATE TABLE IF NOT EXISTS memory_extract_failures (
    channel_id     TEXT NOT NULL,
    first_ts       TEXT NOT NULL,            -- first message's Slack ts (e.g. "1700000000.000100")
    last_ts        TEXT NOT NULL,            -- last message's Slack ts at the latest failure
    last_ts_unix   REAL NOT NULL,            -- last_ts's ts_unix, for pruning against the watermark
    failures       INTEGER NOT NULL DEFAULT 0, -- consecutive failures; extracted alone after 3
    solo_failures  INTEGER NOT NULL DEFAULT 0, -- proven failures while alone; quarantined after 3
    last_error     TEXT NOT NULL DEFAULT '',
    quarantined_at TEXT NOT NULL DEFAULT '', -- RFC3339 UTC; '' while still retried
    updated_at     TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (channel_id, first_ts)
);

-- Slice B Task 7 (see 00039): dark retrieval-compare telemetry
-- (memory.retrieve.{recall_compare,briefing_compare,meeting_prep_compare}) —
-- append-only, no FK onto memory_nodes (a shadow row is pure telemetry that
-- must survive independently of the compared node's later eviction).
CREATE TABLE IF NOT EXISTS memory_retrieve_shadow (
    id                INTEGER PRIMARY KEY,
    surface           TEXT NOT NULL CHECK (surface IN ('recall','briefing','meeting_prep')),
    query_key         TEXT NOT NULL DEFAULT '',
    old_result_json   TEXT NOT NULL,
    new_result_json   TEXT NOT NULL,
    diff_metrics_json TEXT NOT NULL,
    ts                TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_memory_retrieve_shadow_surface ON memory_retrieve_shadow(surface, ts);

-- Focus salience (see 00041): mechanically-matched node set (state 'now' or
-- 'cooled'), rewritten wholesale on every fingerprint change. Runtime state:
-- rebuilt from focus.md + the index, cleared and rewritten by the pipeline.
-- No FK (a match may outlive its node briefly between runs; reads join
-- against live nodes).
CREATE TABLE IF NOT EXISTS memory_focus_matches (
    node_id TEXT PRIMARY KEY,
    state   TEXT NOT NULL CHECK (state IN ('now','cooled'))
);

-- Ideas & Decisions Registry (see 00050): durable, dedupable record of
-- ideas/decisions/notes mined from Slack digests, meeting transcripts,
-- Gmail and Jira, plus owner-authored ones from chat. Distinct from targets
-- (actionable goal tracking) — an idea only becomes a target when the
-- owner converts it (targets.source_type='idea').

CREATE TABLE IF NOT EXISTS ideas (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    kind            TEXT NOT NULL CHECK(kind IN ('idea','decision','note')),
    title           TEXT NOT NULL,
    essence         TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'proposed'
                    CHECK(status IN ('proposed','active','rejected','not_now',
                                     'converted','dropped','merged','superseded','reversed')),
    source          TEXT NOT NULL DEFAULT 'mined' CHECK(source IN ('mined','owner')),
    snooze_until    TEXT NOT NULL DEFAULT '',
    needs_review    INTEGER NOT NULL DEFAULT 0,
    review_reason   TEXT NOT NULL DEFAULT '',
    similar_to_id   INTEGER,
    merged_into_id  INTEGER,
    superseded_by_id INTEGER,
    converted_target_id INTEGER,
    owner_rating    INTEGER NOT NULL DEFAULT 0,
    rating_comment  TEXT NOT NULL DEFAULT '',
    last_mention_at TEXT NOT NULL DEFAULT '',
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    seen_at         TEXT,
    chat_born       INTEGER NOT NULL DEFAULT 0  -- 1 = first proposed from chat material; hidden from knowledge readers until status 'active' (see 00154)
);
CREATE INDEX IF NOT EXISTS idx_ideas_status ON ideas(status, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_ideas_kind ON ideas(kind, status);

-- Individual sightings of an idea across sources; an idea accumulates one
-- row per mention instead of being overwritten.
CREATE TABLE IF NOT EXISTS idea_mentions (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    idea_id     INTEGER NOT NULL REFERENCES ideas(id) ON DELETE CASCADE,
    source      TEXT NOT NULL CHECK(source IN ('slack','meeting','gmail','jira','owner','imap','linear','chat')),  -- 'chat' ref = chat:<conversation>:<message> (see 00154)
    ref         TEXT NOT NULL DEFAULT '',
    quote       TEXT NOT NULL DEFAULT '',
    author      TEXT NOT NULL DEFAULT '',
    said_at     TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_idea_mentions_idea ON idea_mentions(idea_id);
CREATE INDEX IF NOT EXISTS idx_idea_mentions_ref ON idea_mentions(source, ref);

-- Stage-1 pre-digests for streams that have no existing digest pipeline
-- (Gmail, IMAP/Outlook mailboxes, Jira): a lightweight per-account topic summary the stage-2
-- consolidator reads alongside Slack digests and meeting recaps.
CREATE TABLE IF NOT EXISTS stream_digests (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    source       TEXT NOT NULL CHECK(source IN ('gmail','jira','imap','linear')),  -- 'imap' = an email_accounts mailbox (IMAP or Outlook), see 00135; 'linear' = a Linear workspace, see 00144
    account_id   INTEGER NOT NULL,
    scope        TEXT NOT NULL DEFAULT '',
    period_from  TEXT NOT NULL,
    period_to    TEXT NOT NULL,
    topics_json  TEXT NOT NULL DEFAULT '[]',
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    read_at      TEXT
);
CREATE INDEX IF NOT EXISTS idx_stream_digests_source ON stream_digests(source, account_id);

-- Bounded Jira comment sync (per-account, per-issue) feeding the Jira
-- stream digest; a small local cache, not a full Jira-comment mirror.
CREATE TABLE IF NOT EXISTS jira_comments (
    account_id          INTEGER NOT NULL REFERENCES jira_accounts(id) ON DELETE CASCADE,
    issue_key           TEXT NOT NULL,
    id                  TEXT NOT NULL,
    author              TEXT NOT NULL DEFAULT '',
    author_account_id   TEXT NOT NULL DEFAULT '',
    body_text           TEXT NOT NULL DEFAULT '',
    created_at          TEXT NOT NULL DEFAULT '',
    updated_at          TEXT NOT NULL DEFAULT '',
    synced_at           TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    PRIMARY KEY (account_id, id)
);
CREATE INDEX IF NOT EXISTS idx_jira_comments_issue ON jira_comments(account_id, issue_key);
CREATE INDEX IF NOT EXISTS idx_jira_comments_issue_author ON jira_comments(issue_key, author_account_id);
CREATE INDEX IF NOT EXISTS idx_jira_comments_synced ON jira_comments(synced_at);

-- Jira status/assignee history (00095). For field 'status' *_value is the
-- status id and *_string its name; for 'assignee' *_value is the Atlassian
-- account id and *_string the display name. Timestamps are UTC.
CREATE TABLE IF NOT EXISTS jira_issue_changelog (
    account_id          INTEGER NOT NULL REFERENCES jira_accounts(id) ON DELETE CASCADE,
    issue_key           TEXT NOT NULL,
    history_id          TEXT NOT NULL,
    field               TEXT NOT NULL,
    from_value          TEXT NOT NULL DEFAULT '',
    from_string         TEXT NOT NULL DEFAULT '',
    to_value            TEXT NOT NULL DEFAULT '',
    to_string           TEXT NOT NULL DEFAULT '',
    author_account_id   TEXT NOT NULL DEFAULT '',
    author_display_name TEXT NOT NULL DEFAULT '',
    changed_at          TEXT NOT NULL,
    PRIMARY KEY (account_id, issue_key, history_id, field)
);
CREATE INDEX IF NOT EXISTS idx_jira_issue_changelog_issue ON jira_issue_changelog(account_id, issue_key, changed_at);

-- Per-issue changelog cursor: the issue updated_at the stored history belongs to.
CREATE TABLE IF NOT EXISTS jira_changelog_sync (
    account_id       INTEGER NOT NULL REFERENCES jira_accounts(id) ON DELETE CASCADE,
    issue_key        TEXT NOT NULL,
    issue_updated_at TEXT NOT NULL,
    synced_at        TEXT NOT NULL,
    PRIMARY KEY (account_id, issue_key)
);

-- Issues linked from synced issues that live on other boards (not in
-- jira_issues); fetch_error is set when the site would not return the key.
CREATE TABLE IF NOT EXISTS jira_linked_issues (
    account_id            INTEGER NOT NULL REFERENCES jira_accounts(id) ON DELETE CASCADE,
    key                   TEXT NOT NULL,
    id                    TEXT NOT NULL DEFAULT '',
    project_key           TEXT NOT NULL DEFAULT '',
    summary               TEXT NOT NULL DEFAULT '',
    issue_type            TEXT NOT NULL DEFAULT '',
    status                TEXT NOT NULL DEFAULT '',
    status_category       TEXT NOT NULL DEFAULT '',
    assignee_account_id   TEXT NOT NULL DEFAULT '',
    assignee_display_name TEXT NOT NULL DEFAULT '',
    created_at            TEXT NOT NULL DEFAULT '',
    updated_at            TEXT NOT NULL DEFAULT '',
    resolved_at           TEXT NOT NULL DEFAULT '',
    fetch_error           TEXT NOT NULL DEFAULT '',
    synced_at             TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (account_id, key)
);

CREATE TABLE IF NOT EXISTS agent_actions (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    tool            TEXT    NOT NULL,
    external        INTEGER NOT NULL DEFAULT 0,
    args_json       TEXT    NOT NULL,
    reason          TEXT    NOT NULL DEFAULT '',
    surface         TEXT    NOT NULL DEFAULT '',
    conversation_id INTEGER NOT NULL DEFAULT 0,
    context_type    TEXT    NOT NULL DEFAULT '',
    context_id      TEXT    NOT NULL DEFAULT '',
    turn_id         TEXT    NOT NULL DEFAULT '',
    -- `executing` is the claim Apply takes before it runs the tool, so two
    -- overlapping applies can never both perform the write (AGENT-05).
    status          TEXT    NOT NULL DEFAULT 'pending'
                    CHECK(status IN ('pending','approved','rejected','applied','failed','executing')),
    trust_at_create TEXT    NOT NULL DEFAULT 'ask' CHECK(trust_at_create IN ('ask','execute')),
    result_json     TEXT    NOT NULL DEFAULT '',
    error           TEXT    NOT NULL DEFAULT '',
    created_at      TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    decided_at      TEXT    NOT NULL DEFAULT '',
    applied_at      TEXT    NOT NULL DEFAULT '',
    -- The chat-session process that proposed a session-applied row
    -- (claude_ai_connector_call); only it may claim the row. '' otherwise.
    session_token   TEXT    NOT NULL DEFAULT '',
    -- When the owner dismissed a session-applied call that failed with an
    -- unknown outcome (it waits on the Inbox badge until then; `actions
    -- dismiss`). '' = not dismissed.
    dismissed_at    TEXT    NOT NULL DEFAULT '',
    host            TEXT    NOT NULL DEFAULT '',  -- AOH: writer host id, '' = this host's own row (aoh 00009)
    origin_id       INTEGER                       -- AOH: the row's id on its writer host; NULL = local (aoh 00009)
);
CREATE INDEX IF NOT EXISTS idx_agent_actions_conversation ON agent_actions(conversation_id, created_at);
CREATE INDEX IF NOT EXISTS idx_agent_actions_status ON agent_actions(status);
-- One open proposal per Inbox button (context '<output>:<index>:<action
-- hash>', 00181, AGENT-05). A rebuild of agent_actions recreates it.
CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_actions_open_context ON agent_actions(context_type, context_id)
    WHERE context_type = 'automation_output' AND status IN ('pending','approved','executing');
CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_actions_host_origin ON agent_actions(host, origin_id);
-- A settled artifact_edit row keeps no text, its reason included (00248): the
-- artifact's version holds it. A rebuild of agent_actions recreates the trigger.
CREATE TRIGGER IF NOT EXISTS agent_actions_artifact_edit_settled
AFTER UPDATE OF status ON agent_actions
WHEN NEW.tool = 'artifact_edit' AND NEW.status IN ('applied','failed','rejected')
BEGIN
    UPDATE agent_actions SET reason = '', args_json = CASE WHEN json_valid(NEW.args_json) THEN json_object(
        'key', json_extract(NEW.args_json, '$.key'),
        'base_version', json_extract(NEW.args_json, '$.base_version'),
        'edit_count', max(COALESCE(json_array_length(NEW.args_json, '$.edits'), json_extract(NEW.args_json, '$.edit_count'), 0), 1)
    ) ELSE NEW.args_json END WHERE id = NEW.id;
END;

-- Owner's standing trust per (tool, chat surface) (migration 00112): no row
-- = ask; an execute on one surface (e.g. reaction) never covers another.
CREATE TABLE IF NOT EXISTS tool_trust (
    tool       TEXT NOT NULL,
    surface    TEXT NOT NULL,
    trust      TEXT NOT NULL CHECK(trust IN ('ask','execute')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    PRIMARY KEY (tool, surface)
);

-- Reaction commands (migration 00063): the owner drives Watchtower by reacting
-- in Slack. See docs/superpowers/specs/2026-09-05-reaction-commands-design.md.
CREATE TABLE IF NOT EXISTS reaction_command_map (
    emoji      TEXT PRIMARY KEY,
    kind       TEXT    NOT NULL DEFAULT 'builtin_tool'
               CHECK(kind IN ('builtin_tool','agent')),
    tool       TEXT    NOT NULL DEFAULT '',
    handler_id INTEGER NOT NULL DEFAULT 0,
    enabled    INTEGER NOT NULL DEFAULT 1,
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    updated_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);

CREATE TABLE IF NOT EXISTS reaction_commands (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id INTEGER NOT NULL,
    channel_id TEXT    NOT NULL,
    message_ts TEXT    NOT NULL,
    emoji      TEXT    NOT NULL,
    status     TEXT    NOT NULL DEFAULT 'pending'
               CHECK(status IN ('pending','dispatched','skipped','failed')),
    action_id  INTEGER NOT NULL DEFAULT 0,
    error      TEXT    NOT NULL DEFAULT '',
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    UNIQUE(account_id, channel_id, message_ts, emoji)
);
CREATE INDEX IF NOT EXISTS idx_reaction_commands_status ON reaction_commands(status);

-- Owner reactions already published as slack.reaction_added automation events
-- (exactly once per key; a row means seen). Independent of reaction_commands.
CREATE TABLE IF NOT EXISTS reaction_events (
    account_id INTEGER NOT NULL,
    channel_id TEXT    NOT NULL,
    message_ts TEXT    NOT NULL,
    emoji      TEXT    NOT NULL,
    seen_at    TEXT    NOT NULL,
    PRIMARY KEY (account_id, channel_id, message_ts, emoji)
);

-- Owner-managed external MCP servers ("Quick Connections"). Read-only tools
-- surfaced in the chat on demand; nothing is synced. Secrets live in 0600
-- files (mcp_secret_<id>.json), never in this table.
CREATE TABLE IF NOT EXISTS external_connections (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT    NOT NULL UNIQUE,
    kind       TEXT    NOT NULL DEFAULT 'stdio'
               CHECK(kind IN ('stdio','http')),
    command    TEXT    NOT NULL DEFAULT '',
    args_json  TEXT    NOT NULL DEFAULT '[]',
    url        TEXT    NOT NULL DEFAULT '',
    enabled    INTEGER NOT NULL DEFAULT 0,
    status     TEXT    NOT NULL DEFAULT 'ok',
    error      TEXT    NOT NULL DEFAULT '',
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);

-- QC-02 per-tool allowlist (migration 00094): a Quick Connection's cached
-- tools/list ('' = never listed: no tool allowed) and the owner's explicit
-- allow list of tool names (NULL = only tools known to be read-only).
CREATE TABLE IF NOT EXISTS external_connection_tools (
    connection_id INTEGER PRIMARY KEY REFERENCES external_connections(id) ON DELETE CASCADE,
    tools_json    TEXT NOT NULL DEFAULT '',
    listed_at     TEXT NOT NULL DEFAULT '',
    allow_json    TEXT,
    list_failed_at TEXT NOT NULL DEFAULT ''
);

-- Reminders (migration 00065): the owner's ":later:" reaction parks a message
-- to resurface in the inbox action strip at remind_at.
CREATE TABLE IF NOT EXISTS reminders (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id  INTEGER NOT NULL DEFAULT 0,
    message_ref TEXT    NOT NULL DEFAULT '',
    note        TEXT    NOT NULL DEFAULT '',
    remind_at   TEXT    NOT NULL,
    status      TEXT    NOT NULL DEFAULT 'pending'
                CHECK(status IN ('pending','done','dismissed')),
    created_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    done_at     TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_reminders_due ON reminders(status, remind_at);

-- Knowledge search (see 00072)
CREATE TABLE IF NOT EXISTS kb_documents (
    id            TEXT PRIMARY KEY,
    source        TEXT NOT NULL,
    title         TEXT NOT NULL DEFAULT '',
    doc_time      TEXT NOT NULL DEFAULT '',
    doc_time_unix REAL NOT NULL DEFAULT 0,
    link          TEXT NOT NULL DEFAULT '',
    anchor_json   TEXT NOT NULL DEFAULT '{}',
    meta          TEXT NOT NULL DEFAULT '',
    content_hash  TEXT NOT NULL DEFAULT '',
    chunk_count   INTEGER NOT NULL DEFAULT 0,
    indexed_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_kb_documents_source_time ON kb_documents(source, doc_time_unix);

CREATE TABLE IF NOT EXISTS kb_chunks (
    id      INTEGER PRIMARY KEY,
    doc_id  TEXT NOT NULL REFERENCES kb_documents(id) ON DELETE CASCADE,
    idx     INTEGER NOT NULL,
    title   TEXT NOT NULL DEFAULT '',
    body    TEXT NOT NULL,
    meta    TEXT NOT NULL DEFAULT '',
    anchor  TEXT NOT NULL DEFAULT '',
    UNIQUE(doc_id, idx)
);

CREATE VIRTUAL TABLE IF NOT EXISTS kb_fts USING fts5(
    title, body, meta,
    content='kb_chunks', content_rowid='id',
    tokenize='porter unicode61 remove_diacritics 2'
);

CREATE TRIGGER IF NOT EXISTS kb_chunks_ai AFTER INSERT ON kb_chunks BEGIN
    INSERT INTO kb_fts(rowid, title, body, meta) VALUES (NEW.id, NEW.title, NEW.body, NEW.meta);
END;
CREATE TRIGGER IF NOT EXISTS kb_chunks_ad AFTER DELETE ON kb_chunks BEGIN
    INSERT INTO kb_fts(kb_fts, rowid, title, body, meta) VALUES ('delete', OLD.id, OLD.title, OLD.body, OLD.meta);
END;
CREATE TRIGGER IF NOT EXISTS kb_chunks_au AFTER UPDATE ON kb_chunks BEGIN
    INSERT INTO kb_fts(kb_fts, rowid, title, body, meta) VALUES ('delete', OLD.id, OLD.title, OLD.body, OLD.meta);
    INSERT INTO kb_fts(rowid, title, body, meta) VALUES (NEW.id, NEW.title, NEW.body, NEW.meta);
END;

CREATE TABLE IF NOT EXISTS kb_sources (
    source             TEXT PRIMARY KEY,
    cursor             TEXT NOT NULL DEFAULT '',
    last_reconciled_at TEXT NOT NULL DEFAULT '',
    updated_at         TEXT NOT NULL DEFAULT ''
);

-- Source deletions and edits (see 00139): KB documents to re-render, filled by triggers.
CREATE TABLE IF NOT EXISTS kb_dirty (
    source TEXT NOT NULL,              -- KB source name: slack | gmail | jira | transcript | recap | idea, or a media_items.kb_source
    key    TEXT NOT NULL,              -- that source's document key (kb_documents.id)
    gen    INTEGER NOT NULL DEFAULT 0, -- bumped on every re-mark; the drain deletes only the gen it rendered
    PRIMARY KEY (source, key)
);

CREATE TRIGGER IF NOT EXISTS messages_kb_dirty AFTER UPDATE OF text, is_deleted ON messages
WHEN OLD.text != NEW.text OR OLD.is_deleted != NEW.is_deleted
BEGIN
    INSERT INTO kb_dirty (source, key) VALUES ('slack',
        CASE WHEN COALESCE(NEW.thread_ts, '') != '' THEN 'slack:thread:' || NEW.channel_id || ':' || NEW.thread_ts
             ELSE 'slack:day:' || NEW.channel_id || ':' || date(NEW.ts_unix, 'unixepoch') END)
        ON CONFLICT (source, key) DO UPDATE SET gen = gen + 1;
    INSERT INTO kb_dirty (source, key) VALUES ('slack',
        CASE WHEN COALESCE(OLD.thread_ts, '') != '' THEN 'slack:thread:' || OLD.channel_id || ':' || OLD.thread_ts
             ELSE 'slack:day:' || OLD.channel_id || ':' || date(OLD.ts_unix, 'unixepoch') END)
        ON CONFLICT (source, key) DO UPDATE SET gen = gen + 1;
END;

CREATE TRIGGER IF NOT EXISTS gmail_messages_kb_dirty AFTER DELETE ON gmail_messages
BEGIN
    INSERT INTO kb_dirty (source, key) VALUES ('gmail',
        'gmail:' || OLD.account_id || ':' || CASE WHEN OLD.thread_id = '' THEN 'm:' || OLD.id ELSE OLD.thread_id END)
        ON CONFLICT (source, key) DO UPDATE SET gen = gen + 1;
END;

CREATE TRIGGER IF NOT EXISTS jira_comments_kb_dirty AFTER DELETE ON jira_comments
BEGIN
    INSERT INTO kb_dirty (source, key) VALUES ('jira', 'jira:' || OLD.account_id || ':' || OLD.issue_key)
        ON CONFLICT (source, key) DO UPDATE SET gen = gen + 1;
END;

-- A recording turned private (or back) re-renders its document, the recaps it
-- owns and the artifacts kept from its meeting chat; a private one renders as
-- nil and leaves the index (see 00164).
CREATE TRIGGER IF NOT EXISTS meeting_transcripts_private_kb_dirty AFTER UPDATE OF private ON meeting_transcripts
WHEN OLD.private != NEW.private
BEGIN
    INSERT INTO kb_dirty (source, key) VALUES ('transcript', 'transcript:' || NEW.id)
        ON CONFLICT (source, key) DO UPDATE SET gen = gen + 1;
    INSERT INTO kb_dirty (source, key) SELECT 'recap', 'recap:' || id FROM meeting_recaps WHERE transcript_id = NEW.id
        ON CONFLICT (source, key) DO UPDATE SET gen = gen + 1;
    INSERT INTO kb_dirty (source, key)
        SELECT 'chat_artifact', 'chat_artifact:' || k.conversation_id || ':' || k.artifact_key
        FROM chat_knowledge_artifacts k JOIN chat_conversations c ON c.id = k.conversation_id
        WHERE c.context_type = 'meeting' AND c.context_id = CAST(NEW.id AS TEXT)
        ON CONFLICT (source, key) DO UPDATE SET gen = gen + 1;
END;

-- Deleting a private recording deletes the recaps it owns instead of letting
-- the foreign key orphan them into a readable recap (see 00164).
CREATE TRIGGER IF NOT EXISTS meeting_transcripts_private_delete_recaps BEFORE DELETE ON meeting_transcripts
WHEN OLD.private = 1
BEGIN
    DELETE FROM meeting_recaps WHERE transcript_id = OLD.id;
END;

-- External knowledge sources (see 00074)
CREATE TABLE IF NOT EXISTS ext_sources (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  provider         TEXT NOT NULL CHECK (provider IN ('confluence')),
  jira_account_id  INTEGER REFERENCES jira_accounts(id) ON DELETE CASCADE,
  connection_id    INTEGER REFERENCES external_connections(id) ON DELETE CASCADE,
  container_key    TEXT NOT NULL,          -- space key
  container_ext_id TEXT NOT NULL DEFAULT '',-- space id (REST v2)
  container_name   TEXT NOT NULL DEFAULT '',
  enabled          INTEGER NOT NULL DEFAULT 1,
  page_cursor       TEXT NOT NULL DEFAULT '',  -- RFC3339 lastModified high-water
  comment_cursor    TEXT NOT NULL DEFAULT '',
  attachment_cursor TEXT NOT NULL DEFAULT '',
  page_token        TEXT NOT NULL DEFAULT '',  -- in-flight pagination token per stream
  comment_token     TEXT NOT NULL DEFAULT '',  --   (resume mid-backfill; cleared when
  attachment_token  TEXT NOT NULL DEFAULT '',  --    the stream's enumeration completes)
  backfill_done    INTEGER NOT NULL DEFAULT 0,
  last_reconcile_at TEXT NOT NULL DEFAULT '',
  last_synced_at   TEXT NOT NULL DEFAULT '',
  status           TEXT NOT NULL DEFAULT 'ok' CHECK (status IN ('ok','error','needs_consent','revoked')),
  error            TEXT NOT NULL DEFAULT '',
  created_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
  CHECK ((jira_account_id IS NULL) != (connection_id IS NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_ext_sources_jira ON ext_sources(provider, jira_account_id, container_key)
  WHERE jira_account_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_ext_sources_conn ON ext_sources(provider, connection_id, container_key)
  WHERE connection_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS ext_documents (
  source_id     INTEGER NOT NULL REFERENCES ext_sources(id) ON DELETE CASCADE,
  ext_id        TEXT NOT NULL,
  kind          TEXT NOT NULL CHECK (kind IN ('page','blogpost','attachment')),
  parent_ext_id TEXT NOT NULL DEFAULT '',
  title         TEXT NOT NULL DEFAULT '',
  url           TEXT NOT NULL DEFAULT '',
  version       INTEGER NOT NULL DEFAULT 0,
  status        TEXT NOT NULL DEFAULT 'current',
  author_id     TEXT NOT NULL DEFAULT '',
  created_at    TEXT NOT NULL DEFAULT '',
  modified_at   TEXT NOT NULL DEFAULT '',
  sections_json TEXT NOT NULL DEFAULT '[]',   -- [{"heading":..,"anchor":..,"text":..}]
  meta_json     TEXT NOT NULL DEFAULT '{}',
  media_type    TEXT NOT NULL DEFAULT '',
  size_bytes    INTEGER NOT NULL DEFAULT 0,
  extract_status TEXT NOT NULL DEFAULT 'ok'
      CHECK (extract_status IN ('ok','skipped_type','too_large','ocr_pending','ocr_unavailable','failed')),
  extract_attempts INTEGER NOT NULL DEFAULT 0,
  children_changed_at TEXT NOT NULL DEFAULT '',  -- a comment moved: re-render the page
  synced_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
  PRIMARY KEY (source_id, ext_id)
);
CREATE INDEX IF NOT EXISTS idx_ext_documents_synced ON ext_documents(synced_at);
CREATE INDEX IF NOT EXISTS idx_ext_documents_parent ON ext_documents(source_id, parent_ext_id);

CREATE TABLE IF NOT EXISTS ext_comments (
  source_id    INTEGER NOT NULL REFERENCES ext_sources(id) ON DELETE CASCADE,
  ext_id       TEXT NOT NULL,
  page_ext_id  TEXT NOT NULL,
  kind         TEXT NOT NULL CHECK (kind IN ('footer','inline')),
  author_id    TEXT NOT NULL DEFAULT '',
  created_at   TEXT NOT NULL DEFAULT '',
  version      INTEGER NOT NULL DEFAULT 0,
  body_text    TEXT NOT NULL DEFAULT '',
  anchor_text  TEXT NOT NULL DEFAULT '',
  resolved     INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (source_id, ext_id)
);
CREATE INDEX IF NOT EXISTS idx_ext_comments_page ON ext_comments(source_id, page_ext_id);

CREATE TABLE IF NOT EXISTS ext_users (
  provider     TEXT NOT NULL,
  ext_user_id  TEXT NOT NULL,          -- Atlassian accountId for Confluence
  display_name TEXT NOT NULL DEFAULT '',
  email        TEXT NOT NULL DEFAULT '',
  fetched_at   TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (provider, ext_user_id)
);

CREATE TABLE IF NOT EXISTS doc_links (
  from_kind TEXT NOT NULL,   -- 'confluence' | 'slack' | 'gmail' | 'imap' | 'jira' (a described image's link: its parent document's source)
  from_ref  TEXT NOT NULL,   -- kb-style ref of the mentioning document
  to_kind   TEXT NOT NULL,   -- 'jira_issue' | 'confluence_page'
  to_ref    TEXT NOT NULL,   -- 'PROJ-123' | '<cloud_id>:<page_id>'
  detected_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
  PRIMARY KEY (from_kind, from_ref, to_kind, to_ref)
);
CREATE INDEX IF NOT EXISTS idx_doc_links_to ON doc_links(to_kind, to_ref);

CREATE TABLE IF NOT EXISTS ext_link_state (          -- doc_links detection watermark per scanned kind
  from_kind TEXT PRIMARY KEY,          -- 'slack' | 'gmail' | 'imap' | 'jira_issue' | 'jira_comment' | 'media' | 'ext_relink'
  cursor    TEXT NOT NULL DEFAULT ''   -- slack: messages.rowid; gmail/imap/jira_*: '<synced_at>|<rowid>' of the last row read; media: '<described_at>|<rowid>'; ext_relink: '<source_id>|<ext_id>' resume point, then 'done'
);

-- Chat (see 00076). Adopted from the Desktop app; conversations form a tree via
-- chat_messages.parent_id, the visible thread is root → active_leaf_message_id
-- (NULL = linear). chat_fts / chat_title_fts are external-content FTS5 indexes
-- kept by triggers.
CREATE TABLE IF NOT EXISTS chat_projects (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    name         TEXT NOT NULL,
    instructions TEXT NOT NULL DEFAULT '',
    created_at   REAL NOT NULL,
    updated_at   REAL NOT NULL,
    archived_at  REAL
);

CREATE TABLE IF NOT EXISTS chat_conversations (
    id                     INTEGER PRIMARY KEY AUTOINCREMENT,
    title                  TEXT NOT NULL DEFAULT '',
    session_id             TEXT,
    context_type           TEXT,
    context_id             TEXT,
    created_at             REAL NOT NULL,
    updated_at             REAL NOT NULL,
    pinned                 INTEGER NOT NULL DEFAULT 0,
    archived_at            REAL,
    title_source           TEXT NOT NULL DEFAULT 'prefix' CHECK(title_source IN ('prefix','ai','user')),
    provider               TEXT,
    model                  TEXT,
    project_id             INTEGER REFERENCES chat_projects(id) ON DELETE SET NULL,
    active_leaf_message_id INTEGER,
    read_at                REAL,
    routing_mode           TEXT NOT NULL DEFAULT 'preferred_reserve' CHECK(routing_mode IN ('pinned','preferred_reserve')),
    actual_provider        TEXT NOT NULL DEFAULT '',
    actual_model           TEXT NOT NULL DEFAULT '',
    routing_reason         TEXT NOT NULL DEFAULT '',
    live_slack_since       INTEGER,                             -- chat_messages.id of the first Live Slack turn; NULL = never (00188)
    tail_floor             INTEGER,                             -- newest chat_messages.id when the retention sweep last ran: a row at or below it with no parent is a root on purpose, not an older binary's unlinked tail; NULL = none (00238)
    brainstorm             TEXT NOT NULL DEFAULT '' CHECK (brainstorm IN ('', 'open', 'accepted')) -- the brainstorm mark of a new target's chat: 'open' while its proposals wait for the owner, 'accepted' after the first one was accepted; '' = not a brainstorm (00290)
);
CREATE INDEX IF NOT EXISTS idx_chat_conversations_project ON chat_conversations(project_id);

CREATE TABLE IF NOT EXISTS chat_messages (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id INTEGER NOT NULL REFERENCES chat_conversations(id) ON DELETE CASCADE,
    role            TEXT NOT NULL,
    text            TEXT NOT NULL,
    created_at      REAL NOT NULL,
    turn_id         TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'complete' CHECK(status IN ('complete','partial','error')),
    provider        TEXT,
    model           TEXT,
    tokens_in       INTEGER,
    tokens_out      INTEGER,
    parent_id       INTEGER REFERENCES chat_messages(id) ON DELETE CASCADE,
    error_code      TEXT,
    error_message   TEXT,
    client_key      TEXT                                 -- the client's id of the chat_turn that inserted this row; NULL = none (00194)
);
CREATE INDEX IF NOT EXISTS idx_chat_messages_conversation ON chat_messages(conversation_id);
CREATE INDEX IF NOT EXISTS idx_chat_messages_parent ON chat_messages(parent_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_chat_messages_client_key ON chat_messages(conversation_id, client_key) WHERE client_key IS NOT NULL;
-- A chat's rows are detached before the chat goes: a parent_id chain deeper
-- than SQLite's trigger depth would otherwise fail its cascade (00242).
CREATE TRIGGER IF NOT EXISTS chat_conversations_detach_bd BEFORE DELETE ON chat_conversations
BEGIN
    UPDATE chat_messages SET parent_id = NULL WHERE conversation_id = OLD.id AND parent_id IS NOT NULL;
END;

CREATE TABLE IF NOT EXISTS chat_turn_steps (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    message_id   INTEGER NOT NULL REFERENCES chat_messages(id) ON DELETE CASCADE,
    seq          INTEGER NOT NULL,
    tool_id      TEXT NOT NULL,
    name         TEXT NOT NULL,
    args_json    TEXT NOT NULL DEFAULT '{}',
    ok           INTEGER,
    summary      TEXT NOT NULL DEFAULT '',
    sources_json TEXT NOT NULL DEFAULT '[]',
    started_at   REAL NOT NULL,
    ended_at     REAL,
    UNIQUE(message_id, tool_id)
);

-- The helpers (short sub-agents) of an answer and the events of each one's feed.
CREATE TABLE IF NOT EXISTS chat_turn_helpers (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    message_id INTEGER NOT NULL REFERENCES chat_messages(id) ON DELETE CASCADE,
    seq INTEGER NOT NULL,
    tool_id TEXT NOT NULL,
    agent_id TEXT NOT NULL DEFAULT '',
    type TEXT NOT NULL DEFAULT 'Helper',
    description TEXT NOT NULL DEFAULT '',
    task TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'running' CHECK(status IN ('running','done','failed','stopped')),
    result TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    dropped INTEGER NOT NULL DEFAULT 0,
    extra_sources_json TEXT NOT NULL DEFAULT '[]',   -- sources of steps past the limit, no repeats, at most 200
    used_live_slack INTEGER NOT NULL DEFAULT 0,
    started_at REAL NOT NULL,
    ended_at REAL,
    UNIQUE(message_id, tool_id)
);

CREATE TABLE IF NOT EXISTS chat_turn_helper_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    helper_id INTEGER NOT NULL REFERENCES chat_turn_helpers(id) ON DELETE CASCADE,
    seq INTEGER NOT NULL,
    event_key TEXT NOT NULL,          -- "<line uuid>:<block>" or the tool call's id
    kind TEXT NOT NULL CHECK(kind IN ('text','tool')),
    text TEXT NOT NULL DEFAULT '',
    name TEXT NOT NULL DEFAULT '',
    args_json TEXT NOT NULL DEFAULT '{}',
    ok INTEGER,
    waiting INTEGER NOT NULL DEFAULT 0,
    summary TEXT NOT NULL DEFAULT '',
    sources_json TEXT NOT NULL DEFAULT '[]',
    started_at REAL NOT NULL,
    ended_at REAL,
    UNIQUE(helper_id, event_key)
);

CREATE TABLE IF NOT EXISTS chat_attachments (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id INTEGER REFERENCES chat_conversations(id) ON DELETE CASCADE,
    project_id      INTEGER REFERENCES chat_projects(id) ON DELETE CASCADE,
    message_id      INTEGER REFERENCES chat_messages(id) ON DELETE SET NULL,
    name            TEXT NOT NULL,
    mime            TEXT NOT NULL,
    size            INTEGER NOT NULL,
    path            TEXT NOT NULL,
    sha256          TEXT NOT NULL,
    created_at      REAL NOT NULL,
    CHECK ((conversation_id IS NULL) <> (project_id IS NULL))
);
CREATE INDEX IF NOT EXISTS idx_chat_attachments_conversation ON chat_attachments(conversation_id);
CREATE INDEX IF NOT EXISTS idx_chat_attachments_project ON chat_attachments(project_id);

CREATE TABLE IF NOT EXISTS chat_artifacts (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id INTEGER NOT NULL REFERENCES chat_conversations(id) ON DELETE CASCADE,
    message_id      INTEGER NOT NULL REFERENCES chat_messages(id) ON DELETE CASCADE,
    artifact_key    TEXT NOT NULL,
    version         INTEGER NOT NULL,
    kind            TEXT NOT NULL CHECK(kind IN ('document','table','email','slack','event','code','html')),
    title           TEXT NOT NULL DEFAULT '',
    content         TEXT NOT NULL,
    meta_json       TEXT NOT NULL DEFAULT '{}',
    edited          INTEGER NOT NULL DEFAULT 0,
    created_at      REAL NOT NULL,
    edit_passages   INTEGER,  -- passages artifact_edit changed; NULL = not made by it (00248)
    edit_request    TEXT,     -- sha256 of the last edit's arguments; NULL as above
    UNIQUE(conversation_id, artifact_key, version)
);

-- Owner comments on an artifact's passages; Desktop-written, never read by
-- the assistant (it sees them only in the owner's own chat message).
CREATE TABLE IF NOT EXISTS chat_artifact_comments (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id  INTEGER NOT NULL REFERENCES chat_conversations(id) ON DELETE CASCADE,
    artifact_key     TEXT NOT NULL,
    artifact_version INTEGER NOT NULL,
    body             TEXT NOT NULL,
    anchor_quote     TEXT NOT NULL,
    anchor_prefix    TEXT NOT NULL DEFAULT '',
    anchor_suffix    TEXT NOT NULL DEFAULT '',
    anchor_heading   TEXT NOT NULL DEFAULT '',
    status           TEXT NOT NULL DEFAULT 'open' CHECK(status IN ('open','sent','resolved','outdated')),
    created_at       REAL NOT NULL,
    sent_at          REAL,
    CHECK (anchor_quote != '' AND body != ''),
    CHECK (status != 'sent' OR sent_at IS NOT NULL)
);
CREATE INDEX IF NOT EXISTS idx_chat_artifact_comments_key ON chat_artifact_comments(conversation_id, artifact_key);

-- Artifacts the owner kept in the knowledge base (00154): one row per
-- conversation artifact, the kept version and when; gone with the chat.
CREATE TABLE IF NOT EXISTS chat_knowledge_artifacts (
    conversation_id INTEGER NOT NULL REFERENCES chat_conversations(id) ON DELETE CASCADE,
    artifact_key    TEXT NOT NULL,
    version         INTEGER NOT NULL,
    kept_at         TEXT NOT NULL,
    PRIMARY KEY (conversation_id, artifact_key)
);

CREATE TABLE IF NOT EXISTS chat_project_sources (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES chat_projects(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL CHECK(kind IN ('jira_project','slack_channel','confluence_space','target','track','person')),
    ref        TEXT NOT NULL,
    label      TEXT NOT NULL DEFAULT '',
    UNIQUE(project_id, kind, ref)
);

CREATE VIRTUAL TABLE IF NOT EXISTS chat_fts USING fts5(
    text, content='chat_messages', content_rowid='id',
    tokenize='porter unicode61 remove_diacritics 2'
);
CREATE VIRTUAL TABLE IF NOT EXISTS chat_title_fts USING fts5(
    title, content='chat_conversations', content_rowid='id',
    tokenize='porter unicode61 remove_diacritics 2'
);
CREATE TRIGGER IF NOT EXISTS chat_messages_fts_ai AFTER INSERT ON chat_messages BEGIN
    INSERT INTO chat_fts(rowid, text) VALUES (NEW.id, NEW.text);
END;
CREATE TRIGGER IF NOT EXISTS chat_messages_fts_ad AFTER DELETE ON chat_messages BEGIN
    INSERT INTO chat_fts(chat_fts, rowid, text) VALUES ('delete', OLD.id, OLD.text);
END;
CREATE TRIGGER IF NOT EXISTS chat_messages_fts_au AFTER UPDATE OF text ON chat_messages BEGIN
    INSERT INTO chat_fts(chat_fts, rowid, text) VALUES ('delete', OLD.id, OLD.text);
    INSERT INTO chat_fts(rowid, text) VALUES (NEW.id, NEW.text);
END;
CREATE TRIGGER IF NOT EXISTS chat_conversations_fts_ai AFTER INSERT ON chat_conversations BEGIN
    INSERT INTO chat_title_fts(rowid, title) VALUES (NEW.id, NEW.title);
END;
CREATE TRIGGER IF NOT EXISTS chat_conversations_fts_ad AFTER DELETE ON chat_conversations BEGIN
    INSERT INTO chat_title_fts(chat_title_fts, rowid, title) VALUES ('delete', OLD.id, OLD.title);
END;
CREATE TRIGGER IF NOT EXISTS chat_conversations_fts_au AFTER UPDATE OF title ON chat_conversations BEGIN
    INSERT INTO chat_title_fts(chat_title_fts, rowid, title) VALUES ('delete', OLD.id, OLD.title);
    INSERT INTO chat_title_fts(rowid, title) VALUES (NEW.id, NEW.title);
END;

-- projects* tables = Workbench (UI/CLI/code name since 2026-10-02; table names kept).
-- Projects (00081, spec 2026-09-29-project-board-poc-design.md): a folder-bound
-- project worked on by Claude Code through `watchtower mcp --workbench N`. Its
-- targets carry targets.project_id and appear only on its board. Comments hang
-- off a target or a thread root (parent_id; replies are flat, parent_id = the
-- root); attached documents and their comments were replaced by owner_asks (00100).
-- author 'agent' comments are unread for the owner while read_at = ''.
CREATE TABLE IF NOT EXISTS projects (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    name        TEXT NOT NULL,
    folder_path TEXT NOT NULL UNIQUE, -- the home folder: a live workbench_folders row of this workbench (00209)
    description TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    board_language TEXT NOT NULL DEFAULT '', -- unused: the board always follows the session language (00087, retired by board item #153)
    archive_after_days INTEGER NOT NULL DEFAULT 14 CHECK (archive_after_days BETWEEN 0 AND 365), -- closed targets older than this leave the board; 0 = never (00103)
    archived_through TEXT NULL CHECK (archived_through IS NULL OR julianday(archived_through) IS NOT NULL), -- "Archive Closed Targets Now" moment (UTC, second precision); closed work not closed after it leaves the board; NULL = never pressed (00105)
    worktree_setup TEXT NOT NULL DEFAULT '', -- the command run in a new session worktree before the agent's first launch; '' = none (00114)
    agent_analytics INTEGER NOT NULL DEFAULT 0 CHECK (agent_analytics IN (0, 1)), -- 1 = Agent analytics reads this workbench's Claude Code logs (00116)
    methodology_preset TEXT NULL CHECK (methodology_preset IS NULL OR methodology_preset IN ('watchtower-flow','none')), -- the owner's methodology preset; NULL = the folder's .watchtower/workflow.md, else watchtower-flow (00123)
    ask_guard_mode TEXT NULL CHECK (ask_guard_mode IS NULL OR ask_guard_mode IN ('strict','soft','off')), -- the owner's ask guard mode; NULL = strict (00123; the folder file no longer sets it, 00133)
    finish_check TEXT NULL CHECK (finish_check IS NULL OR finish_check IN ('on','off')), -- the owner's finish check; NULL = on (00123; the folder file no longer sets it, 00133)
    board_hidden_statuses TEXT NULL, -- JSON array of statuses hidden on the board, a subset of ["in_review","blocked"]; NULL = none (00125)
    methodology_carry_pending INTEGER NOT NULL DEFAULT 0 CHECK (methodology_carry_pending IN (0, 1)), -- 1 = existed at the 00133 upgrade: its folder file's weaker checks are still to be carried into the owner's setting, once (board #558)
    ask_guard_carried_at TEXT NULL, -- when ask_guard_mode was carried over from the folder file; NULL = the owner's pick, or never carried (00133)
    finish_check_carried_at TEXT NULL, -- when finish_check was carried over from the folder file; NULL = the owner's pick, or never carried (00133)
    session_instructions TEXT NULL, -- the owner's instructions for sessions in this workbench; NULL = none (00137)
    target_procedure TEXT NULL, -- the owner's procedure for working a target in this workbench; NULL = none (00137)
    worktree_cleanup TEXT NULL CHECK (worktree_cleanup IS NULL OR worktree_cleanup IN ('remove_merged','caches_only','leave')), -- what happens to a finished session's worktree: remove_merged (remove it once merged, prune caches), caches_only (prune caches, keep the worktree), leave (touch nothing); NULL = remove_merged (00235)
    agent_browser INTEGER NOT NULL DEFAULT 1 CHECK (agent_browser IN (0,1)) -- the workbench's agent browser switch; 1 = on, the default for existing workbenches too (00247)
);

-- The cache folders of a workbench's worktree cleanup (00235, #2987). One row
-- per path: state 'added' = a folder an owner or an agent named as a cache
-- (a relative path from the worktree root, pruned like a detected cache);
-- state 'off' = a detected cache kind (path is its name, e.g. node_modules)
-- the owner switched off, so it is never pruned and counts as work. UNIQUE
-- keeps the first writer's row, its added_by and its date. session_label is a
-- snapshot of the agent session's title, not a key; NULL = the owner's row or
-- an agent with no session. The workbench's delete cascades the rows.
CREATE TABLE IF NOT EXISTS workbench_cache_folders (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    workbench_id  INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    path          TEXT NOT NULL COLLATE NOCASE, -- added: relative path; off: a cacheKinds name (NOCASE: APFS, so UNIQUE and lookups ignore case)
    state         TEXT NOT NULL CHECK (state IN ('added','off')),
    added_by      TEXT NOT NULL CHECK (added_by IN ('owner','agent')),
    session_label TEXT NULL,                    -- agent rows: the session's title when it was added
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    UNIQUE (workbench_id, path)
);

-- The folders of a workbench (00209, multi-folder workbench): all equal; the
-- home folder is the live row whose path equals projects.folder_path (the one
-- the workbench was opened with, kept there for older readers). folder_path is
-- absolute and symlink-resolved; one live row per path globally and one live
-- name per bench (both NOCASE: APFS). Removing a folder sets removed_at and
-- keeps the row, so targets and sessions can still name it; putting the same
-- path back on the same bench clears it. The Go CLI is the only writer.
CREATE TABLE IF NOT EXISTS workbench_folders (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    folder_path  TEXT NOT NULL,
    position     INTEGER NOT NULL,
    added_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    added_by     TEXT NOT NULL CHECK (added_by IN ('owner','agent_suggestion')),
    removed_at   TEXT, -- NULL while on the bench
    name         TEXT NOT NULL, -- the folder's short name: its last path component, else <parent>-<last>(-N) (db.UniqueFolderName)
    protection_accepted_at TEXT -- when the owner accepted its default branch without protection on GitHub: Watchman stops checking and warning; NULL = it does (00277)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_workbench_folders_live_path ON workbench_folders(folder_path COLLATE NOCASE) WHERE removed_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_workbench_folders_live_name ON workbench_folders(workbench_id, name COLLATE NOCASE) WHERE removed_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_workbench_folders_bench ON workbench_folders(workbench_id, position);

-- "Never for This Folder" (00209): the agent never suggests this folder for
-- this workbench again.
CREATE TABLE IF NOT EXISTS workbench_folder_declines (
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    folder_path  TEXT NOT NULL COLLATE NOCASE,
    declined_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    PRIMARY KEY (workbench_id, folder_path)
);

-- Workbench board columns (00125, PROJ-19): named columns inside one status
-- category of one workbench, ordered by position. A status with no rows has
-- one implicit column, its standard label (To Do, In Progress, In Review,
-- Blocked, Done, Dismissed). Written only by `watchtower workbench columns`.
CREATE TABLE IF NOT EXISTS workbench_board_columns (
    id          INTEGER PRIMARY KEY,
    project_id  INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    status      TEXT NOT NULL CHECK(status IN ('todo','in_progress','in_review','blocked','done','dismissed')),
    title       TEXT NOT NULL,           -- 1-40 chars, unique per workbench case-insensitively
    description TEXT NOT NULL DEFAULT '', -- up to 500 chars
    position    INTEGER NOT NULL,         -- 0..n within (project_id, status)
    created_at  TEXT NOT NULL             -- UTC ISO-8601
);
CREATE INDEX IF NOT EXISTS idx_workbench_board_columns_project ON workbench_board_columns(project_id, status, position);

-- Board archive (00103, amended 00105, PROJ-15): one row per workbench target;
-- archived = 1 iff the target and every descendant on the same board are
-- done/dismissed, and the newest close time among them (latest
-- target_status_history.changed_at, else updated_at) is either older than
-- archive_after_days days (when > 0) or not after archived_through (when set);
-- a close time that does not parse keeps the chain on the board. Computed on
-- every read; nothing is stored, so a reopened target is back at once.
CREATE VIEW IF NOT EXISTS workbench_target_archive AS
WITH RECURSIVE
    node(id, parent_id, project_id, open, closed_at) AS (
        SELECT t.id, t.parent_id, t.project_id,
               t.status NOT IN ('done', 'dismissed'),
               COALESCE((SELECT MAX(h.changed_at) FROM target_status_history h WHERE h.target_id = t.id),
                        t.updated_at)
        FROM targets t
        WHERE t.project_id IS NOT NULL
    ),
    up(ancestor, parent_id, project_id, open, closed_at) AS (
        SELECT id, parent_id, project_id, open, closed_at FROM node
        UNION
        SELECT a.id, a.parent_id, up.project_id, up.open, up.closed_at
        FROM up JOIN targets a ON a.id = up.parent_id AND a.project_id = up.project_id
    )
SELECT up.ancestor AS target_id,
       up.project_id AS project_id,
       CASE WHEN MAX(up.open) = 0
             AND COUNT(*) = COUNT(julianday(up.closed_at))
             AND ((p.archive_after_days > 0
                   AND julianday('now') - MAX(julianday(up.closed_at)) > p.archive_after_days)
               OR (p.archived_through IS NOT NULL
                   AND MAX(julianday(up.closed_at)) <= julianday(p.archived_through)))
            THEN 1 ELSE 0 END AS archived
FROM up
JOIN projects p ON p.id = up.project_id
GROUP BY up.ancestor;

CREATE TABLE IF NOT EXISTS project_sources (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL CHECK(kind IN ('slack_channel','jira_project','confluence_space','person','link')),
    ref        TEXT NOT NULL,
    label      TEXT NOT NULL DEFAULT '',
    UNIQUE(project_id, kind, ref)
);

-- Images attached to project targets (00088); path = absolute 0600 copy under
-- <workspace>/project_files/<project_id>/. Board-only (PROJ-01).
CREATE TABLE IF NOT EXISTS project_target_images (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    target_id  INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
    file_name  TEXT NOT NULL,
    mime       TEXT NOT NULL CHECK(mime IN ('image/png','image/jpeg','image/gif','image/webp')),
    size       INTEGER NOT NULL,
    sha256     TEXT NOT NULL,
    path       TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    UNIQUE(target_id, sha256)
);
CREATE INDEX IF NOT EXISTS idx_project_target_images_project ON project_target_images(project_id);

CREATE TABLE IF NOT EXISTS project_comments (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id     INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    target_id      INTEGER REFERENCES targets(id) ON DELETE CASCADE,
    parent_id      INTEGER REFERENCES project_comments(id) ON DELETE CASCADE,
    author         TEXT NOT NULL CHECK(author IN ('owner','agent')),
    agent_label    TEXT NOT NULL DEFAULT '',
    body           TEXT NOT NULL,
    status         TEXT NOT NULL DEFAULT 'open' CHECK(status IN ('open','resolved','outdated')),
    created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    read_at        TEXT NOT NULL DEFAULT '',
    CHECK (target_id IS NOT NULL OR parent_id IS NOT NULL)
);
CREATE INDEX IF NOT EXISTS idx_project_comments_project  ON project_comments(project_id, created_at);
CREATE INDEX IF NOT EXISTS idx_project_comments_target   ON project_comments(target_id);
CREATE INDEX IF NOT EXISTS idx_project_comments_parent   ON project_comments(parent_id);

-- Embedded terminal sessions; project_id NULL = a standalone terminal.
-- kind 'shell' is a plain terminal; any other kind is the id of a harness
-- module (internal/harness) running an agent session. Go validates the kind on
-- insert (db.RegisterKindValidator); the table names no agent (00262).
CREATE TABLE IF NOT EXISTS terminal_sessions (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id        INTEGER REFERENCES projects(id) ON DELETE CASCADE,
    kind              TEXT NOT NULL CHECK(kind <> ''),
    title             TEXT NOT NULL,
    title_source      TEXT NOT NULL DEFAULT 'auto' CHECK(title_source IN ('auto','ai','user')),
    target_id         INTEGER REFERENCES targets(id) ON DELETE SET NULL,
    folder_path       TEXT NOT NULL,
    agent_session_id  TEXT, -- the agent's own session id (00262, was claude_session_id); NULL on a shell row, and on an agent row until the agent reports one
    created_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    last_active_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    closed_at         TEXT, -- legacy, unused since 2026-10-01 (no Close action): not a "session open" flag
    agent_state       TEXT CHECK (agent_state IN ('working','waiting','approval')), -- written by the workbench hooks only; NULL = never reported
    agent_state_at    TEXT, -- written by the workbench hooks only; UTC ms, e.g. 2026-10-03T12:34:56.789Z
    finished_at       TEXT, -- finish_session's time, agent_state_at format; NULL = not finished; a 'working' state write clears it
    finish_summary    TEXT NOT NULL DEFAULT '', -- the agent's last finish_session summary, kept after finished_at is cleared
    agent_failed_at   TEXT, -- = agent_state_at of the StopFailure write that set it; NULL = no error
    agent_error       TEXT NOT NULL DEFAULT '', -- the StopFailure error type, clipped to 60 runes; '' = unknown
    agent_turn_end    INTEGER, -- the transcript's size in bytes at the last Stop hook of this run; NULL = none (written by Go; the Desktop's Start fresh clears it)
    agent_tool_run    INTEGER NOT NULL DEFAULT 0, -- 1 = the stored state came from a main-thread PostToolUse (written by Go; the Desktop's Start fresh resets it to 0)
    agent_background  INTEGER CHECK (agent_background IS NULL OR agent_background >= 0), -- in-flight background subagents at the last Stop of this run, lowered by later reports; NULL = none / unknown; meaningful only under agent_state = 'waiting' (written by the hooks; the Desktop's Start fresh clears it)
    agent_background_at TEXT, -- last report about those subagents (the Stop, a subagent's tool result, a SubagentStop), agent_state_at format; NULL when agent_background is NULL
    agent_background_shells INTEGER CHECK (agent_background_shells IS NULL OR agent_background_shells >= 0), -- in-flight background shells (run_in_background Bash) at the last Stop of this run, lowered by a SubagentStop's snapshot; set and NULLed with agent_background; NULL = none / unknown
    chat_question     TEXT, -- a question the Stop ask guard let through and recorded for escalation: strict, a short one while the owner was present; soft, any chat question or full request, present or away: JSON {"question": "...", "options": [{"label","recommended"}], "level": "full"} (level only for a full request soft recorded with the message's own text); NULL = none (written by Go; the Desktop's Start fresh clears it)
    chat_question_at  TEXT, -- the guard's Stop time, agent_state_at format; NULL with chat_question
    agent_turns       TEXT, -- JSON {"since": run mark, "turns": {"<agent_id>": {"start": stamp, "stop": stamp}}, "held_typed": the first prompt the session host typed, "brief": "<run>/<conversation>" last handed the workbench brief by a hook, "brief_owed": [the same form, begun in a run and still without theirs]}: the last SubagentStart/SubagentStop per subagent or teammate of this run, open while start > stop; a stamp before since writes nothing; NULL = none (written by Go; the Desktop's Start fresh clears it)
    agent_transcript_path TEXT, -- the transcript path the agent's SessionStart hook reported (00109); NULL = none (written by Go; the Desktop's Start fresh clears it)
    agent_cwd         TEXT, -- the main agent's working directory as the last main-thread hook reported it (absolute; Go only); NULL = unknown
    agent_cwd_at      TEXT, -- that report's event time, agent_state_at format; NULL with agent_cwd
    cleanup_result    TEXT, -- JSON of the last `workbench cleanup --apply` of this session (Go only); NULL = never
    cleanup_at        TEXT, -- its time, agent_state_at format; NULL with cleanup_result
    worktree_branch   TEXT, -- non-NULL = Watchtower created the worktree this row's folder_path is in, on this wt/<slug> branch; #535's cleanup owns that worktree and branch by record; NULL = every other row (00114)
    worktree_base     TEXT, -- the commit the branch was cut from; NULL with worktree_branch (00114)
    automation_run_id INTEGER REFERENCES automation_runs(id) ON DELETE SET NULL, -- the automation run that started the session (00122); NULL = none
    target_bound_at   TEXT, -- when Go last re-bound target_id after launch (set_session_target / `workbench session-target`), RFC 3339 UTC; NULL when unbound or never re-bound (the binding stamp is then created_at) (00168)
    agent_watch_issue TEXT CHECK(agent_watch_issue IN ('missing','permission','compressed','unreadable')), -- why a working row is not watched (00175, Go only): the session host cannot read its codex rollout, until the next hook event, or its plugin lost its events, until the next run; NULL = watched
    agent_watch_issue_at TEXT, -- when that issue was written, agent_state_at format; NULL with agent_watch_issue
    start_notice      TEXT, -- Go's start (`workbench session start`): the owner's line about the place (worktree warnings, "Started in the folder: …", the setup command that did not run, a failed move); NULL/'' = nothing to say (00179)
    delete_requested_at TEXT, -- the owner confirmed the delete and its background cleanup has not finished (Desktop only, 00192); NULL = not deleting
    workbench_folder_id INTEGER REFERENCES workbench_folders(id) ON DELETE SET NULL, -- the workbench folder the session was started for (its cwd is that folder or a worktree of it); NULL = a standalone terminal, or a row the Desktop wrote without the CLI (read as the home folder) (00209)
    parent_session_id INTEGER REFERENCES terminal_sessions(id) ON DELETE SET NULL, -- the session that started this one as a sub-session; NULL = none (00209)
    launch_gen        INTEGER NOT NULL DEFAULT 0, -- bumped by every launch of the row, in the statement or transaction that reads the conversation id it launches (Desktop open, Start fresh, Go reopen); Start fresh's undo writes only while it still holds the value Start fresh got (00237)
    agent_open_tools  TEXT, -- JSON {"<conversation id>": {"<step>": open time}}, times in agent_state_at format: the agent's tool calls now open, each perhaps with a permission dialog no hook reports (00276); a call opened before the running process started is not open; NULL = none (Go only: the hooks and the session host)
    claude_session_id TEXT GENERATED ALWAYS AS (agent_session_id) VIRTUAL, -- read-only alias of agent_session_id for binaries built before 00262 (an adopted session host's watch); never read or written by current code (00262)
    hook_plugin_at    TEXT, -- when the plugin that runs this agent's hooks first reported in the current run with its pre-tool guard, agent_state_at format; NULL = not in this run; the Desktop only clears it at Start fresh and puts it back when that is undone (00271)
    held_prompt       TEXT, -- the first prompt a held start waits with; NULL = none (00271)
    target_inherited  INTEGER NOT NULL DEFAULT 0, -- where target_id comes from: 0 = never inherited (a launch for a target, or none); 1 = the target of the parent session, given to a helper Watchman covers; 2 = set or cleared on purpose, never touched by the Watchman pass (Go only, 00287)
    start_prompt_sha256 TEXT, -- SHA-256 of the prompt the session was started with when an agent, an automation or the Watchman chat wrote it, never the text itself; NULL = the owner wrote it, there was none, or it was not recorded (Go only, 00291)
    restarted_from    INTEGER, -- the session this one was started in the place of, by any restart (a restart = a new row that goes on with the work); no foreign key, so it may name a deleted session; NULL = none, or restarted before 00291 (Go only, 00291)
    CHECK (title != '' AND folder_path != '')
);
CREATE INDEX IF NOT EXISTS idx_terminal_sessions_project ON terminal_sessions(project_id, last_active_at);
CREATE INDEX IF NOT EXISTS idx_terminal_sessions_target ON terminal_sessions(target_id);
CREATE INDEX IF NOT EXISTS idx_terminal_sessions_parent ON terminal_sessions(parent_session_id);

-- Asks the workbench agent puts to the owner (00100): a document review, a
-- check, questions or a folder suggestion (kind 'folder', 00209; payload
-- {"path","repo_root","touches","why","other_bench"?:{"id","name"}}). Go writes open/withdrawn/delivered; the Desktop writes
-- only open -> answered (answer + answered_at, guarded on status = 'open').
-- delivered = get_ask has read the answer. At most 30 open per workbench.
CREATE TABLE IF NOT EXISTS owner_asks (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id       INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    session_id       INTEGER REFERENCES terminal_sessions(id) ON DELETE SET NULL,
    target_id        INTEGER REFERENCES targets(id) ON DELETE SET NULL,
    kind             TEXT NOT NULL CHECK(kind IN ('review','check','question','folder')),
    title            TEXT NOT NULL CHECK(title != ''),
    summary          TEXT NOT NULL DEFAULT '',
    changes          TEXT NOT NULL DEFAULT '',   -- review re-round: what changed, agent-written
    payload          TEXT NOT NULL DEFAULT '{}', -- JSON: focus[], questions[], checklist[]
    doc_path         TEXT NOT NULL DEFAULT '',   -- review only: rel path inside its folder (doc_folder_id)
    doc_snapshot     TEXT NOT NULL DEFAULT '',   -- review only: file text at ask time
    previous_ask_id  INTEGER REFERENCES owner_asks(id) ON DELETE SET NULL,
    status           TEXT NOT NULL DEFAULT 'open'
                     CHECK(status IN ('open','answered','delivered','withdrawn')),
    withdrawn_reason TEXT NOT NULL DEFAULT '' CHECK(withdrawn_reason IN ('','agent','superseded')),
    answer           TEXT NOT NULL DEFAULT '',   -- JSON, Desktop-written
    created_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    answered_at      TEXT NOT NULL DEFAULT '',
    delivered_at     TEXT NOT NULL DEFAULT '',
    level            TEXT NOT NULL DEFAULT 'full' CHECK (level IN ('quick','full')),    -- Go's classification (00107): quick = banner, full = drawer
    origin           TEXT NOT NULL DEFAULT 'agent' CHECK (origin IN ('agent','chat')),  -- chat = a terminal question Watchtower raised after it waited
    chat_asked_at    TEXT NOT NULL DEFAULT '',   -- origin chat only: when it was asked in the terminal; '' otherwise
    withdrawn_at     TEXT NOT NULL DEFAULT '',   -- when it was withdrawn (00107); '' while not, and for asks withdrawn before 00107
    automation_run_id INTEGER REFERENCES automation_runs(id) ON DELETE SET NULL, -- the automation run the ask belongs to (00122); NULL = not an automation's
    doc_type         TEXT NOT NULL DEFAULT '',   -- review asks: design | spec | plan | other (00158); '' for any other ask
    doc_folder_id    INTEGER REFERENCES workbench_folders(id) ON DELETE SET NULL, -- review asks: the folder doc_path is relative to; NULL = the home folder (00209)
    line_unknown     INTEGER NOT NULL DEFAULT 0 CHECK (line_unknown IN (0,1)), -- 1 = the answer line went natively and was never confirmed (00254); set once on an 'answered' ask
    CHECK ((kind = 'review') = (doc_path != '')),
    CHECK ((status IN ('answered','delivered')) = (answer != ''))
);
CREATE INDEX IF NOT EXISTS idx_owner_asks_project ON owner_asks(project_id, status, created_at);
CREATE INDEX IF NOT EXISTS idx_owner_asks_session ON owner_asks(session_id);

-- Messages between the live sessions of one workbench (00209). Persisted so a
-- daemon restart resumes delivery; the daemon is the only deliverer:
-- queued -> delivering (claimed by one autocommit update) -> delivered |
-- failed, or back to queued when the session host held it. reason names
-- why (typed_not_submitted, not_running, unknown_after_restart, …).
-- prompt_cleared_at: on a typed_not_submitted row, when the text left the
-- receiver's prompt; NULL while it may still sit there. The text is never
-- indexed and never leaves the Mac. goal_target_id (00234): a Watchman goal
-- chat's line, typed only while the receiver is still the goal's — handed
-- over when goal_armed = 1, else in the goal's session tree; NULL for every
-- other sender. hold_reason (00283): why a queued row is held now (agent_busy,
-- needs_approval, prompt_has_text, …); '' = nothing holds it. Its only writer
-- is the deliverer, when the hold changes; delivery or failure clears it.
-- failed_at (00283): when the row failed, set by the update that fails it;
-- NULL = it did not fail, or it failed before 00283.
CREATE TABLE IF NOT EXISTS session_messages (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    workbench_id      INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    from_session_id   INTEGER REFERENCES terminal_sessions(id) ON DELETE SET NULL,
    to_session_id     INTEGER REFERENCES terminal_sessions(id) ON DELETE SET NULL,
    kind              TEXT NOT NULL CHECK (kind IN ('message','finished','failure')),
    text              TEXT NOT NULL,
    created_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    state             TEXT NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','delivering','delivered','failed')),
    reason            TEXT NOT NULL DEFAULT '',
    delivered_at      TEXT, -- when it was delivered (RFC 3339 UTC); NULL otherwise
    prompt_cleared_at TEXT,
    goal_target_id    INTEGER,
    goal_armed        INTEGER NOT NULL DEFAULT 0,
    notice            INTEGER NOT NULL DEFAULT 0, -- 1 = the deliverer's notice to a sender: never wakes (00236)
    hold_reason       TEXT NOT NULL DEFAULT '',
    failed_at         TEXT
);
CREATE INDEX IF NOT EXISTS idx_session_messages_state ON session_messages(state);
CREATE INDEX IF NOT EXISTS idx_session_messages_to ON session_messages(to_session_id, state);

-- A session's tool calls outside its workbench's folders, per repository root
-- (00209): the folder-suggestion hook's counter. One autocommit upsert per
-- counted call. nudged_at = the agent was told once; quiet = the owner's
-- Not Now for this root in this session.
CREATE TABLE IF NOT EXISTS session_outside_touches (
    session_id INTEGER NOT NULL REFERENCES terminal_sessions(id) ON DELETE CASCADE,
    repo_root  TEXT NOT NULL,
    touches    INTEGER NOT NULL DEFAULT 0,
    nudged_at  TEXT,
    quiet      INTEGER NOT NULL DEFAULT 0 CHECK (quiet IN (0,1)),
    PRIMARY KEY (session_id, repo_root)
);

-- Spec review (00158): one reviewer-agent run per review ask. queued -> running
-- (claimed by a pid) -> done | failed; skipped = no review runs (reason).
-- result is the reviewer's JSON; a re-queue keeps the marks and counts attempt.
CREATE TABLE IF NOT EXISTS spec_reviews (
    ask_id      INTEGER PRIMARY KEY REFERENCES owner_asks(id) ON DELETE CASCADE,
    status      TEXT NOT NULL CHECK (status IN ('queued','running','done','failed','skipped')),
    reason      TEXT NOT NULL DEFAULT '',
    result      TEXT NOT NULL DEFAULT '',
    provider    TEXT NOT NULL DEFAULT '',
    model       TEXT NOT NULL DEFAULT '',
    doc_sha     TEXT NOT NULL DEFAULT '',
    dropped     INTEGER NOT NULL DEFAULT 0,
    pid         INTEGER NOT NULL DEFAULT 0,
    attempt     INTEGER NOT NULL DEFAULT 0,
    queued_at   TEXT NOT NULL,
    started_at  TEXT NOT NULL DEFAULT '',
    finished_at TEXT NOT NULL DEFAULT '',
    loop        TEXT NOT NULL DEFAULT '' CHECK (loop IN ('','author','owner')), -- author loop (00160): '' none, author = fixing, owner = ended
    round       INTEGER NOT NULL DEFAULT 0,
    replies     TEXT NOT NULL DEFAULT '',   -- JSON the author sent with this round
    open_items  TEXT NOT NULL DEFAULT '',   -- JSON this round hands the author
    ledger      TEXT NOT NULL DEFAULT '',   -- JSON of the loop's settled items so far
    loop_end    TEXT NOT NULL DEFAULT '',
    findings    INTEGER NOT NULL DEFAULT -1, -- findings counted in result at the first finish (00162); -1 = not counted
    loop_rules  INTEGER NOT NULL DEFAULT 0   -- author loop rules (00177): 0 = cap of 3 (2026-10-26), 2 = runs while fixes hold, fuse 8
);

-- The owner's per-item marks on a spec review (00158); the Desktop writes them.
CREATE TABLE IF NOT EXISTS spec_review_marks (
    ask_id     INTEGER NOT NULL REFERENCES owner_asks(id) ON DELETE CASCADE,
    item_key   TEXT NOT NULL,
    state      TEXT NOT NULL CHECK (state IN ('ok','comment','viewed','not_useful')), -- not_useful: 00162
    body       TEXT NOT NULL DEFAULT '',
    about      TEXT NOT NULL DEFAULT '',   -- a comment's finding text, kept when a re-run drops the finding
    updated_at TEXT NOT NULL,
    PRIMARY KEY (ask_id, item_key)
);

-- An author question from a spec review thread (00178); Go is the only
-- writer, every state change is a conditional update from 'open'.
CREATE TABLE IF NOT EXISTS spec_review_questions (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    ask_id     INTEGER NOT NULL REFERENCES owner_asks(id) ON DELETE CASCADE,
    thread     TEXT NOT NULL,              -- the thread's conversation key
    item_key   TEXT NOT NULL,
    question   TEXT NOT NULL,
    answer     TEXT NOT NULL DEFAULT '',
    state      TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open','answered','expired','gone')),
    created_at TEXT NOT NULL,
    closed_at  TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_spec_review_questions_open ON spec_review_questions(thread) WHERE state = 'open';
CREATE INDEX IF NOT EXISTS idx_spec_review_questions_ask ON spec_review_questions(ask_id);

-- A finding the owner added from a spec review thread (00178); Go writes it,
-- a reviewer re-run never touches it. finding is the JSON.
CREATE TABLE IF NOT EXISTS spec_review_thread_findings (
    ask_id     INTEGER NOT NULL REFERENCES owner_asks(id) ON DELETE CASCADE,
    item_key   TEXT NOT NULL,
    thread     TEXT NOT NULL,
    finding    TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (ask_id, item_key)
);

-- Agent coach (00162): one proposed edit to the owner's setup and its outcome.
-- 00184 (tuning chat): the user skill, pack overlay, Codex and workbench
-- repository (repo_*) destinations, and origin/skill/conversation_id/
-- written_branch/measure_from. 00218 (coach v2): signal/signal_arg,
-- context_baseline/context_value and the not_measured verdict.
-- 00265 (harness modules): destination is neutral, harness names the
-- harness of an instructions/skill/allow destination (e.g. instructions_user
-- + claude is the owner's ~/.claude/CLAUDE.md).
CREATE TABLE IF NOT EXISTS coach_proposals (
    id            INTEGER PRIMARY KEY,
    fingerprint   TEXT NOT NULL UNIQUE,
    kind          TEXT NOT NULL CHECK (kind IN ('add','cut','replace')),
    destination   TEXT NOT NULL CHECK (destination IN ('session','procedure','chat','prompt_addition','pack_overlay','repo_workflow',
                  'instructions_user','instructions_repo','skill_user','skill_repo','settings_allow','rules_allow')),
    workbench_id  INTEGER REFERENCES projects(id) ON DELETE CASCADE, -- NULL = global
    prompt_id     TEXT NOT NULL DEFAULT '',
    title         TEXT NOT NULL,
    why           TEXT NOT NULL,
    metric        TEXT NOT NULL CHECK (metric IN ('corrections','task_cost','owner_loop','review_findings')),
    before_text   TEXT NOT NULL DEFAULT '', -- the whole destination text before
    after_text    TEXT NOT NULL DEFAULT '', -- the whole destination text after
    evidence      TEXT NOT NULL DEFAULT '[]', -- JSON [{kind,ref}]
    sources       INTEGER NOT NULL,         -- distinct sources, recomputed in Go
    status        TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','accepted','declined','superseded','rolled_back')),
    reverts_id    INTEGER REFERENCES coach_proposals(id) ON DELETE SET NULL, -- a cut of an earlier no-effect edit
    created_at    TEXT NOT NULL,
    decided_at    TEXT NOT NULL DEFAULT '',
    baseline      REAL,
    baseline_n    INTEGER NOT NULL DEFAULT 0,
    verdict       TEXT NOT NULL DEFAULT '' CHECK (verdict IN ('','works','no_effect','too_little_data','not_measured')),
    verdict_value REAL,
    verdict_at    TEXT NOT NULL DEFAULT '',
    origin          TEXT NOT NULL DEFAULT 'weekly' CHECK (origin IN ('weekly','chat')), -- 'chat' = filed by a tuning conversation
    skill           TEXT NOT NULL DEFAULT '',  -- the skill a skill or pack_overlay destination names
    conversation_id INTEGER REFERENCES chat_conversations(id) ON DELETE SET NULL, -- the tuning conversation of a chat proposal
    written_branch  TEXT NOT NULL DEFAULT '',  -- repo_*: the branch Accept wrote on
    measure_from    TEXT,                      -- repo_*: when the edit was first seen at HEAD; NULL = not yet / not repo_*
    pr_url          TEXT NOT NULL DEFAULT '',  -- 00208: the pull request a repo_* Accept opened ('' = not a PR row)
    revert_pr_url   TEXT NOT NULL DEFAULT '',  -- 00208: the pull request a Rollback opened to undo it
    signal           TEXT NOT NULL DEFAULT '', -- 00218: the per-session signal the edit targets ('' = before v2)
    signal_arg       TEXT NOT NULL DEFAULT '', -- 00218: the signal's argument (denied: a shell verb or tool name)
    context_baseline REAL,                     -- 00218: the workbench-wide metric at Accept (NULL = before v2)
    context_value    REAL,                     -- 00218: the workbench-wide metric at the verdict
    harness          TEXT CHECK (harness IS NULL OR harness <> ''), -- 00265: the harness (id) of a harness-specific destination, NULL otherwise
    CHECK ((harness IS NULL) = (destination IN ('session','procedure','chat','prompt_addition','pack_overlay','repo_workflow')))
);
CREATE INDEX IF NOT EXISTS coach_proposals_conversation ON coach_proposals(conversation_id);

-- Owner-accepted additions to a Watchtower prompt (00162).
CREATE TABLE IF NOT EXISTS prompt_additions (
    id          INTEGER PRIMARY KEY,
    prompt_id   TEXT NOT NULL,
    text        TEXT NOT NULL,
    proposal_id INTEGER REFERENCES coach_proposals(id) ON DELETE SET NULL,
    created_at  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS prompt_additions_prompt ON prompt_additions(prompt_id, id);

-- Owner-accepted lines rendered into a shipped skill of the pack (00184), one
-- row per overlay line.
CREATE TABLE IF NOT EXISTS skill_pack_overlays (
    id          INTEGER PRIMARY KEY,
    skill       TEXT NOT NULL,
    text        TEXT NOT NULL,
    proposal_id INTEGER REFERENCES coach_proposals(id) ON DELETE SET NULL,
    created_at  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS skill_pack_overlays_skill ON skill_pack_overlays(skill, id);

-- Home's Learn zone (00159): one row per guide card the owner has seen
-- (got_it, its button, or the feature in use). Written once by the Desktop
-- only; Show again deletes the row.
CREATE TABLE IF NOT EXISTS learn_seen (
    item_id TEXT PRIMARY KEY,
    how     TEXT NOT NULL CHECK (how IN ('got_it','action','in_use')),
    seen_at TEXT NOT NULL -- UTC ISO-8601 seconds
);

-- The one session the owner is looking at (00107): a singleton written by the
-- Desktop only (enter + 30 s heartbeat; NULL on leave, lock, sleep, quit),
-- read by Go. A seen_at older than 90 s reads as absent.
CREATE TABLE IF NOT EXISTS owner_presence (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    session_id INTEGER REFERENCES terminal_sessions(id) ON DELETE SET NULL, -- NULL = in no session
    seen_at    TEXT NOT NULL DEFAULT '' -- last write, agent_state_at format
);

-- Which targets a workbench session's agent wrote to (00101): one row per
-- (session, target), upserted by the workbench write tools. Go writes it.
CREATE TABLE IF NOT EXISTS terminal_session_targets (
    session_id INTEGER NOT NULL REFERENCES terminal_sessions(id) ON DELETE CASCADE,
    target_id  INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
    first_at   TEXT NOT NULL, -- UTC ISO-8601 seconds; kept by later links
    last_at    TEXT NOT NULL,
    status_at  TEXT,          -- last status write or owner binding (00167); NULL = comment-only link
    PRIMARY KEY (session_id, target_id)
);
CREATE INDEX IF NOT EXISTS idx_terminal_session_targets_target ON terminal_session_targets(target_id);

-- Worktrees and branches a workbench session's agents worked in (00111):
-- one row per new (session, root, branch), written by the session-state hook
-- (at most 64 per session; last_at moved once per run it is seen in) and read
-- by `workbench cleanup` and the Desktop's lanes count. Go only writes it.
CREATE TABLE IF NOT EXISTS terminal_session_worktrees (
    session_id INTEGER NOT NULL REFERENCES terminal_sessions(id) ON DELETE CASCADE,
    root       TEXT NOT NULL,             -- worktree root (the dir holding .git), symlink-resolved, absolute
    branch     TEXT NOT NULL DEFAULT '',  -- short branch name at the time; '' = detached HEAD / unreadable
    first_at   TEXT NOT NULL,             -- agent_state_at format
    last_at    TEXT,                      -- last run it was seen in (00174), agent_state_at format; NULL = first_at
    PRIMARY KEY (session_id, root, branch)
);
-- By root (00213): the cleanup's lookups of the sessions that used a worktree.
CREATE INDEX IF NOT EXISTS idx_terminal_session_worktrees_root ON terminal_session_worktrees(root);

-- Every agent session id a terminal tab has had (00127); the tab's own
-- agent_session_id holds only the latest. Filled by AFTER INSERT / AFTER UPDATE
-- OF agent_session_id triggers on terminal_sessions; ids and times only.
CREATE TABLE IF NOT EXISTS terminal_session_agent_sessions (
    terminal_session_id INTEGER NOT NULL REFERENCES terminal_sessions(id) ON DELETE CASCADE,
    agent_session_id    TEXT NOT NULL,
    first_seen_at       TEXT NOT NULL, -- UTC ISO-8601 seconds
    PRIMARY KEY (terminal_session_id, agent_session_id)
);

-- Every agent session id a deleted terminal session had (00193), written by a
-- BEFORE DELETE trigger on terminal_sessions; no foreign key, it outlives the
-- row. A tombstoned uuid counts as shared for the cleanup's subagent and scratchpad rules.
CREATE TABLE IF NOT EXISTS agent_session_tombstones (
    agent_session_id TEXT PRIMARY KEY,
    deleted_at       TEXT NOT NULL -- UTC ISO-8601 seconds
);

-- Go-only cache of a workbench's PR/branch state for session reports (00101),
-- per folder of the workbench (00209: two folders may share a branch name).
CREATE TABLE IF NOT EXISTS workbench_pr_states (
    project_id  INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    workbench_folder_id INTEGER NOT NULL REFERENCES workbench_folders(id) ON DELETE CASCADE, -- the folder whose repository the ref is of (00209)
    ref         TEXT NOT NULL, -- 'pr:<number>', 'branch:<name>' or 'into:<base>:<branch>' (a merge verdict, board #986)
    state       TEXT NOT NULL CHECK(state IN ('merged','open','closed','none','unknown')),
    pr_number   INTEGER, -- set for a pr ref, and for a branch whose PR gh found
    title       TEXT NOT NULL DEFAULT '',
    additions   INTEGER,
    deletions   INTEGER,
    merged_at   TEXT NOT NULL DEFAULT '',
    checked_at  TEXT NOT NULL,
    PRIMARY KEY (project_id, workbench_folder_id, ref)
);

-- Automations (00113, design spec 2026-10-14 §9.1–§9.4). Go writes every
-- table; the Desktop writes only automation_outputs.read_at/dismissed_at.
-- Timestamps are UTC RFC 3339 seconds. Budgets are tokens, never USD.
-- One row per recipe file, or per built-in recipe the app ships (00150,
-- origin = 'builtin', path 'builtin:<id>'). The executor runs recipe_text (the
-- parsed copy), not the file. A row is runnable iff parse_error = '', enabled = 1,
-- removed_at IS NULL and confirmed_hash = approval_hash (confirmed_hash '' =
-- never confirmed). A built-in runs only at its slot in the daemon's sync cycle.
CREATE TABLE IF NOT EXISTS automations (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    slug                TEXT NOT NULL,                       -- filename stem
    scope               TEXT NOT NULL CHECK (scope IN ('personal','workbench')),
    project_id          INTEGER REFERENCES projects(id) ON DELETE CASCADE, -- workbench id; NULL = personal
    path                TEXT NOT NULL UNIQUE,                -- absolute recipe path
    name                TEXT NOT NULL DEFAULT '',
    trigger_kind        TEXT NOT NULL DEFAULT '' CHECK (trigger_kind IN ('','schedule','button','event','manual','sync')), -- '' while unparsable; 'sync' = at its slot in every sync cycle (built-ins only)
    trigger_spec        TEXT NOT NULL DEFAULT '{}',          -- JSON of the recipe's trigger
    missed_policy       TEXT NOT NULL DEFAULT 'run_once' CHECK (missed_policy IN ('run_once','skip')),
    concurrency         INTEGER NOT NULL DEFAULT 1 CHECK (concurrency BETWEEN 1 AND 4),
    budget_tokens       INTEGER NOT NULL DEFAULT 50000,
    budget_minutes      INTEGER NOT NULL DEFAULT 5,
    pause_timeout_hours INTEGER NOT NULL DEFAULT 72,
    permissions_json    TEXT NOT NULL DEFAULT '[]',          -- normalised manifest
    outputs_json        TEXT NOT NULL DEFAULT '[]',
    recipe_text         TEXT NOT NULL DEFAULT '',            -- the indexed copy the executor runs
    content_hash        TEXT NOT NULL DEFAULT '',
    approval_hash       TEXT NOT NULL DEFAULT '',
    confirmed_hash      TEXT NOT NULL DEFAULT '',            -- '' = never confirmed; set only by a confirm
    parse_error         TEXT NOT NULL DEFAULT '',
    enabled             INTEGER NOT NULL DEFAULT 0,
    last_scheduled_for  TEXT,                                -- RFC 3339 UTC
    next_run_at         TEXT,                                -- derived by the scheduler, for the list
    removed_at          TEXT,                                -- the file is gone
    created_at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    updated_at          TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    disabled_reason     TEXT NOT NULL DEFAULT '',            -- the daemon turned it off (runaway script); '' otherwise
    disabled_at         TEXT,                                -- when; both cleared by any owner enable/disable
    origin              TEXT NOT NULL DEFAULT 'owner' CHECK (origin IN ('owner','builtin')), -- 'builtin' = shipped by the app (00150)
    builtin_id          TEXT,                                -- the built-in's id; NULL for an owner row
    overridden          INTEGER NOT NULL DEFAULT 0 CHECK (overridden IN (0,1)), -- 1 = the owner's copy of a built-in
    builtin_base_hash   TEXT NOT NULL DEFAULT '',            -- content hash of the shipped text an owner copy was made from
    inputs_json         TEXT NOT NULL DEFAULT '[]',          -- the recipe's parsed start form, a JSON array of fields (00251)
    CHECK ((scope = 'workbench') = (project_id IS NOT NULL)),
    CHECK ((origin = 'builtin') = (builtin_id IS NOT NULL)),
    CHECK (origin = 'owner' OR scope = 'personal')
);
-- Slugs are unique among owner rows only: a personal recipe may share a built-in's slug.
CREATE UNIQUE INDEX IF NOT EXISTS idx_automations_scope_slug ON automations(scope, COALESCE(project_id, 0), slug)
    WHERE origin = 'owner';
CREATE UNIQUE INDEX IF NOT EXISTS idx_automations_builtin_id ON automations(builtin_id) WHERE builtin_id IS NOT NULL;

-- One row per run. Triggers only insert queued rows; the executor claims them.
-- event_json: '' for every non-event run; for trigger = 'event' exactly
-- {"cycles": ["<cycle id>", ...], "events": [<event>, ... at most 100],
--  "count": <total matched>, "truncated": <bool>} (spec §8); for
-- trigger = 'reply' (00149, one owner press of an Inbox card's Reply button)
-- exactly {"reply": {"output_id": <id>, "action": <index>, "value": "<reply>",
--  "data": <the action's stored data, null when absent>,
--  "card": {"title": "<card title>", "link": "<card link>"}}}; for a slot
-- run's manual input (a Run Now of a built-in, 00150) {"builtin": <input>}
-- with the fields listed on automations.BuiltinInput ('' when Run Now has no
-- input). trigger = 'sync' is one in-cycle run of a built-in at its slot.
CREATE TABLE IF NOT EXISTS automation_runs (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    automation_id     INTEGER NOT NULL REFERENCES automations(id) ON DELETE CASCADE,
    trigger           TEXT NOT NULL CHECK (trigger IN ('schedule','catch_up','button','event','manual','dry_run','reply','sync')),
    scheduled_for     TEXT,
    event_cycle       TEXT,
    event_json        TEXT NOT NULL DEFAULT '',
    rerun_of          INTEGER REFERENCES automation_runs(id) ON DELETE SET NULL,
    status            TEXT NOT NULL DEFAULT 'queued'
                      CHECK (status IN ('queued','running','waiting','succeeded','failed','budget_exceeded',
                                        'timed_out','cancelled','expired')),
    waiting_reason    TEXT NOT NULL DEFAULT '' CHECK (waiting_reason IN ('','approval','ask','session','app')),
    recipe_hash       TEXT NOT NULL DEFAULT '',              -- approval_hash at claim
    recipe_snapshot   TEXT NOT NULL DEFAULT '',              -- recipe_text at claim
    budget_tokens     INTEGER NOT NULL DEFAULT 0,            -- snapshotted at claim
    budget_minutes    INTEGER NOT NULL DEFAULT 0,            -- snapshotted at claim
    input_tokens      INTEGER NOT NULL DEFAULT 0,
    output_tokens     INTEGER NOT NULL DEFAULT 0,
    tokens_estimated  INTEGER NOT NULL DEFAULT 0,            -- 1 when any call's usage was estimated
    reported_cost_usd REAL,                                  -- display only; NULL when no provider reported one
    active_ms         INTEGER NOT NULL DEFAULT 0,
    error             TEXT NOT NULL DEFAULT '',
    error_kind        TEXT NOT NULL DEFAULT ''
                      CHECK (error_kind IN ('','script','permission','budget','daily_cap','timeout','interrupted',
                                            'not_runnable','expired','cancelled','backend','input')),
    summary           TEXT NOT NULL DEFAULT '',              -- clipped 1 KiB
    queued_at         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    started_at        TEXT,
    finished_at       TEXT,
    resume_pending    INTEGER NOT NULL DEFAULT 0 CHECK (resume_pending IN (0, 1)), -- 1 = a waiting run kept by the daemon start for a resume (00146)
    not_resumable     INTEGER NOT NULL DEFAULT 0 CHECK (not_resumable IN (0, 1)),  -- 1 = its replay log is incomplete; a restart ends it (00146)
    random_seed       INTEGER NOT NULL DEFAULT 0,                                    -- the run's Math.random seed, set at claim (00146)
    live_slack        INTEGER NOT NULL DEFAULT 0,                                    -- 1 = the run used Live Slack (00188)
    input_json        TEXT,                                                          -- the start-form values, a JSON object <= 16 KiB; NULL = none given (00250)
    host              TEXT NOT NULL DEFAULT '',  -- AOH: writer host id, '' = this host's own row (aoh 00001)
    origin_id         INTEGER                    -- AOH: the row's id on its writer host; NULL = local (aoh 00001)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_automation_runs_host_origin ON automation_runs(host, origin_id);
CREATE INDEX IF NOT EXISTS idx_automation_runs_automation_status ON automation_runs(automation_id, status);
CREATE INDEX IF NOT EXISTS idx_automation_runs_status_queued ON automation_runs(status, queued_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_automation_runs_event_cycle ON automation_runs(automation_id, event_cycle)
    WHERE event_cycle IS NOT NULL;
-- At most one queued run without input per (automation, trigger); reply runs
-- (00149) and runs with start-form input (00250) are never coalesced.
CREATE UNIQUE INDEX IF NOT EXISTS idx_automation_runs_queued_trigger ON automation_runs(automation_id, trigger)
    WHERE status = 'queued' AND trigger <> 'reply' AND input_json IS NULL;
CREATE INDEX IF NOT EXISTS idx_automation_runs_rerun_of ON automation_runs(rerun_of);
CREATE INDEX IF NOT EXISTS idx_automation_runs_started_at ON automation_runs(started_at); -- per-automation token stats window

-- One row per SDK call of a run (the journal).
CREATE TABLE IF NOT EXISTS automation_run_steps (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id            INTEGER NOT NULL REFERENCES automation_runs(id) ON DELETE CASCADE,
    seq               INTEGER NOT NULL,
    kind              TEXT NOT NULL CHECK (kind IN ('llm','tool','mcp','agent','ask','state','output','session','shell','log')),
    name              TEXT NOT NULL DEFAULT '',              -- tool/output/server name
    args_json         TEXT NOT NULL DEFAULT '',              -- clipped 4 KiB; never holds secrets
    result_summary    TEXT NOT NULL DEFAULT '',              -- clipped 4 KiB
    status            TEXT NOT NULL
                      CHECK (status IN ('ok','error','denied','proposed','applied','rejected','failed','waiting','dry_run')),
    auto              INTEGER NOT NULL DEFAULT 0,
    permission        TEXT NOT NULL DEFAULT '',              -- the entry that admitted it, or the one it lacked
    action_id         INTEGER,                               -- agent_actions id, no FK
    ask_id            INTEGER,                               -- owner_asks id, no FK (P5)
    session_id        INTEGER,                               -- terminal_sessions id, no FK (P5)
    input_tokens      INTEGER NOT NULL DEFAULT 0,
    output_tokens     INTEGER NOT NULL DEFAULT 0,
    tokens_estimated  INTEGER NOT NULL DEFAULT 0,
    reported_cost_usd REAL,                                  -- display only
    duration_ms       INTEGER NOT NULL DEFAULT 0,
    error             TEXT NOT NULL DEFAULT '',
    started_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    finished_at       TEXT,
    UNIQUE (run_id, seq)
);

-- The replay log of an active live run (00146): one row per completed SDK
-- call (the whole result, not clipped) and one pending row for the call the
-- run waits in. A run waiting when the daemon stopped is resumed by
-- re-executing its snapshot against this log. Deleted when the run ends.
CREATE TABLE IF NOT EXISTS automation_run_replay (
    run_id      INTEGER NOT NULL REFERENCES automation_runs(id) ON DELETE CASCADE,
    seq         INTEGER NOT NULL,                            -- the journal step's seq
    kind        TEXT NOT NULL,
    name        TEXT NOT NULL,
    args_hash   TEXT NOT NULL,                               -- sha256 of the call's whole args JSON
    result_json TEXT,                                        -- NULL = undefined
    error_json  TEXT,                                        -- {name, message, needed} of a thrown call
    clock_json  TEXT NOT NULL DEFAULT '[]',                  -- Date.now() values (ms) read since the previous call
    pending     INTEGER NOT NULL DEFAULT 0 CHECK (pending IN (0, 1)), -- 1 = the call the run waits in
    PRIMARY KEY (run_id, seq)
);
CREATE TRIGGER IF NOT EXISTS automation_runs_replay_cleanup AFTER UPDATE OF status ON automation_runs
WHEN NEW.status NOT IN ('queued','running','waiting')
BEGIN
    DELETE FROM automation_run_replay WHERE run_id = NEW.id;
    UPDATE automation_runs SET resume_pending = 0 WHERE id = NEW.id AND resume_pending = 1;
END;

-- A watch recipe's enabled mirrors into its bound track; a deleted recipe
-- unbinds and pauses it (00151).
CREATE TRIGGER IF NOT EXISTS trg_automations_enabled_watch_track AFTER UPDATE OF enabled ON automations
WHEN NEW.enabled <> OLD.enabled
BEGIN
    UPDATE tracks SET enabled = NEW.enabled WHERE automation_id = NEW.id;
END;
CREATE TRIGGER IF NOT EXISTS trg_automations_delete_watch_track AFTER DELETE ON automations
BEGIN
    UPDATE tracks SET automation_id = NULL, enabled = 0 WHERE automation_id = OLD.id;
END;

-- The state a script keeps between runs; replaced only by a succeeded run.
CREATE TABLE IF NOT EXISTS automation_state (
    automation_id INTEGER PRIMARY KEY REFERENCES automations(id) ON DELETE CASCADE,
    state_json    TEXT NOT NULL DEFAULT '{}',
    run_id        INTEGER,                                   -- the run that wrote it; no FK
    updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);

-- What succeeded runs produced (inbox items, briefing blocks, reports).
CREATE TABLE IF NOT EXISTS automation_outputs (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    automation_id INTEGER NOT NULL REFERENCES automations(id) ON DELETE CASCADE,
    run_id        INTEGER NOT NULL REFERENCES automation_runs(id) ON DELETE CASCADE,
    kind          TEXT NOT NULL CHECK (kind IN ('inbox','briefing','report')),
    title         TEXT NOT NULL,
    body          TEXT NOT NULL,
    priority      TEXT NOT NULL DEFAULT 'medium' CHECK (priority IN ('high','medium','low')),
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    read_at       TEXT,                                      -- Desktop-written: the card was opened
    dismissed_at  TEXT,                                      -- Desktop-written
    link          TEXT NOT NULL DEFAULT '',                  -- the card's source link (http, https or watchtower-nav://); '' = none (00149)
    actions_json  TEXT NOT NULL DEFAULT '[]',                -- the card's buttons, at most 4: [{label, kind link|chat|agent|reply, open|chat|agent{task, workbench}|reply, data, primary}]
    done_at       TEXT,                                      -- Desktop-written: the owner marked the card Done (00149 backfilled it from read_at)
    pressed_action INTEGER,                                  -- CLI-written by `automations reply`: the index of the pressed Reply action
    pressed_run_id INTEGER REFERENCES automation_runs(id) ON DELETE SET NULL, -- CLI-written: the reply run the press queued
    pressed_at    TEXT,                                      -- CLI-written: when; a card is pressed at most once
    blocks_json   TEXT NOT NULL DEFAULT '',                  -- the card's canonical block document; '' = none (markdown body) (00182)
    output_key    TEXT,                                      -- a living artifact's key, upserted per (automation_id, output_key); NULL = feed (00182)
    content_hash  TEXT NOT NULL DEFAULT '',                  -- SHA-256 over {title, body, blocks, priority, link, actions}; '' on rows from before 00182
    written_at    TEXT,                                      -- the last run that wrote this row (backfilled to created_at)
    changed_at    TEXT,                                      -- the last write that changed content_hash (backfilled to created_at); the Inbox order
    folder_id     INTEGER REFERENCES inbox_folders(id) ON DELETE SET NULL, -- CLI/daemon-written: the recipe's explicit Inbox folder; NULL = follow the route (00183)
    host          TEXT NOT NULL DEFAULT '',                  -- AOH: writer host id, '' = this host's own row (aoh 00004)
    origin_id     INTEGER                                    -- AOH: the row's id on its writer host; NULL = local (aoh 00004)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_automation_outputs_host_origin ON automation_outputs(host, origin_id);
CREATE INDEX IF NOT EXISTS idx_automation_outputs_kind ON automation_outputs(kind, created_at);
CREATE INDEX IF NOT EXISTS idx_automation_outputs_automation ON automation_outputs(automation_id);
CREATE INDEX IF NOT EXISTS idx_automation_outputs_run ON automation_outputs(run_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_automation_outputs_key ON automation_outputs(automation_id, output_key) WHERE output_key IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_automation_outputs_changed ON automation_outputs(kind, changed_at);

-- The Inbox menu's folders (00183). The folder tables hold the menu's
-- arrangement only, never an item (STRIP-02). Only Go writes them: the CLI
-- (each write one BEGIN IMMEDIATE transaction that compares and bumps
-- inbox_folder_state.revision), the built-in indexer's route seed and a
-- run's commit (folder_id); the Desktop never.
CREATE TABLE IF NOT EXISTS inbox_folders (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT NOT NULL CHECK (kind IN ('root','approvals','owner')), -- one root ('inbox'), one approvals ('needs-approval'), owner folders
    parent_id  INTEGER REFERENCES inbox_folders(id),                       -- NULL only for the root
    slug       TEXT NOT NULL UNIQUE,                                       -- derived once from the title; recipes name a folder by slug
    title      TEXT NOT NULL,
    icon       TEXT NOT NULL DEFAULT '',                                   -- an SF Symbol from the allowlist; '' = the kind's default (folder; Needs approval draws its fixed symbol by kind)
    position   INTEGER NOT NULL DEFAULT 0,                                 -- dense 0..n-1 per sibling list
    hidden     INTEGER NOT NULL DEFAULT 0 CHECK (hidden IN (0,1)),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    CHECK ((kind = 'root') = (parent_id IS NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_inbox_folders_one_root ON inbox_folders(kind) WHERE kind IN ('root','approvals');
CREATE INDEX IF NOT EXISTS idx_inbox_folders_parent ON inbox_folders(parent_id, position);

-- The folder tree's revision (one row, starts at 1): every folder or route write compares and bumps it.
CREATE TABLE IF NOT EXISTS inbox_folder_state (
    id       INTEGER PRIMARY KEY CHECK (id = 1),
    revision INTEGER NOT NULL
);

-- The folder an automation's artifacts go to; no row = the root. Placement, not part of the recipe.
CREATE TABLE IF NOT EXISTS inbox_folder_routes (
    automation_id INTEGER PRIMARY KEY REFERENCES automations(id) ON DELETE CASCADE,
    folder_id     INTEGER NOT NULL REFERENCES inbox_folders(id)
);

-- An Inbox artifact's effective folder: explicit folder ?? route ?? root.
CREATE VIEW IF NOT EXISTS inbox_artifact_folders AS
SELECT o.id AS output_id,
       COALESCE(o.folder_id, r.folder_id, (SELECT id FROM inbox_folders WHERE kind = 'root')) AS folder_id
FROM automation_outputs o LEFT JOIN inbox_folder_routes r ON r.automation_id = o.automation_id
WHERE o.kind = 'inbox';

-- Plan usage samples, every provider (harness id; 00264): one row per poll per
-- limit; scope is the 64-character identity scope, '' for a provider without
-- one (Codex's is always set); a scoped or Codex sample's percent is 0..100.
-- Pruned after 8 days by each provider's writer.
CREATE TABLE IF NOT EXISTS plan_usage_samples (
    provider   TEXT NOT NULL CHECK (provider <> ''),
    scope      TEXT NOT NULL DEFAULT '' CHECK (scope = '' OR length(scope) = 64),
    limit_key  TEXT NOT NULL,
    taken_at   TEXT NOT NULL,
    percent    REAL NOT NULL,
    resets_at  TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (provider, scope, limit_key, taken_at),
    CHECK (scope = '' OR (percent >= 0 AND percent <= 100)),
    CHECK (provider <> 'codex' OR (length(scope) = 64 AND percent >= 0 AND percent <= 100))
);

-- Plan usage status, one row per provider (harness id; 00264) its poller
-- writes; limits_json carries the projection.
CREATE TABLE IF NOT EXISTS plan_usage_status (
    provider               TEXT NOT NULL PRIMARY KEY CHECK (provider <> ''),
    state                  TEXT NOT NULL CHECK (state IN ('ok','stale','unavailable','error','disabled')),
    reason                 TEXT NOT NULL DEFAULT '',
    plan                   TEXT NOT NULL DEFAULT '',
    fetched_at             TEXT,
    last_error             TEXT NOT NULL DEFAULT '',
    last_error_at          TEXT,
    limits_json            TEXT NOT NULL DEFAULT '[]',
    breakdown_json         TEXT NOT NULL DEFAULT '[]',
    updated_at             TEXT NOT NULL,
    plot_json              TEXT NOT NULL DEFAULT '{}',
    publication_proof      TEXT NOT NULL DEFAULT '',
    scope                  TEXT NOT NULL DEFAULT '',
    identity_known         INTEGER NOT NULL DEFAULT 0 CHECK (identity_known IN (0,1)),
    ordinary_usage_allowed INTEGER CHECK (ordinary_usage_allowed IN (0,1)),
    CHECK ((identity_known = 0 AND scope = '') OR (identity_known = 1 AND length(scope) = 64))
);


-- One row per built-in whose one-time move from the old pipeline settings
-- ran (done) or failed (00150); attempts counts the tries.
CREATE TABLE IF NOT EXISTS builtin_migrations (
    builtin_id TEXT PRIMARY KEY,
    status     TEXT NOT NULL CHECK (status IN ('done','failed')),
    error      TEXT NOT NULL DEFAULT '',
    attempts   INTEGER NOT NULL DEFAULT 0,
    updated_at TEXT NOT NULL,
    first_attempted_at TEXT NOT NULL DEFAULT ''  -- the first attempt (00152), kept by later ones; updated_at is the latest
);

-- The owner's per-(automation, tool) auto grant (00117, Automations P2). Active
-- only while grant_hash = automations.approval_hash = the run's recipe_hash.
CREATE TABLE IF NOT EXISTS automation_tool_grants (
    automation_id INTEGER NOT NULL REFERENCES automations(id) ON DELETE CASCADE,
    tool          TEXT NOT NULL,
    grant_hash    TEXT NOT NULL,                             -- approval_hash the owner granted
    granted_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    PRIMARY KEY (automation_id, tool)
);

-- One row per source that started a history backfill after its first sync; reached_ts only moves down from upper_ts to floor_ts.
CREATE TABLE IF NOT EXISTS history_backfill (
    id             INTEGER PRIMARY KEY,
    source_kind    TEXT    NOT NULL CHECK (source_kind IN ('slack', 'gmail', 'imap', 'jira')),
    account_id     INTEGER NOT NULL,
    floor_ts       REAL    NOT NULL,
    upper_ts       REAL    NOT NULL,
    reached_ts     REAL    NOT NULL,
    status         TEXT    NOT NULL DEFAULT 'running'
                   CHECK (status IN ('running', 'paused', 'done', 'off')),
    waiting        TEXT    NOT NULL DEFAULT '' CHECK (waiting IN ('', 'plan_limit')),
    chunk_failures INTEGER NOT NULL DEFAULT 0,
    last_error     TEXT    NOT NULL DEFAULT '',
    started_at     TEXT    NOT NULL,
    updated_at     TEXT    NOT NULL,
    done_at        TEXT,
    held_since     TEXT,  -- when transient failures began holding the row (NULL = not held; 00131)
    UNIQUE (source_kind, account_id)
);

-- Diff reviewer rounds (00121, spec 2026-10-16-workbench-diff-reviewer-design.md)
CREATE TABLE IF NOT EXISTS review_rounds (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  project_id     INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  session_id     INTEGER REFERENCES terminal_sessions(id) ON DELETE SET NULL,
  source         TEXT NOT NULL DEFAULT 'session' CHECK (source IN ('session','pr')),
  folder_root    TEXT NOT NULL,
  base_sha       TEXT NOT NULL,
  base_label     TEXT NOT NULL DEFAULT '',
  tree_sha       TEXT NOT NULL, -- snapshot tree the round reviews; moved by Refresh while open
  prev_round_id  INTEGER REFERENCES review_rounds(id) ON DELETE SET NULL, -- the round this one follows up
  status         TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','sent','delivered')), -- open -> sent (owner sends) -> delivered (agent read it via get_review)
  mode           TEXT NOT NULL DEFAULT 'quick' CHECK (mode IN ('quick','deep')),
  phase          TEXT NOT NULL DEFAULT '',
  chapter_key    TEXT NOT NULL DEFAULT '',
  active_seconds INTEGER NOT NULL DEFAULT 0 CHECK (active_seconds >= 0),
  created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
  sent_at        TEXT,
  delivered_at   TEXT,
  outcome        TEXT NOT NULL DEFAULT '' CHECK (outcome IN ('', 'changes', 'approved')), -- how the owner closed a sent round (00155)
  branch         TEXT NOT NULL DEFAULT '', -- the branch a source='pr' round reviews; '' for a folder round (00173)
  head_sha       TEXT NOT NULL DEFAULT '' -- the commit the snapshot was taken at (rev-parse HEAD / the branch tip read); '' = a round made before 00179, no lane attribution
);
CREATE UNIQUE INDEX IF NOT EXISTS review_rounds_one_open ON review_rounds(session_id) WHERE status = 'open' AND session_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS review_rounds_project ON review_rounds(project_id, id);

CREATE TABLE IF NOT EXISTS review_comments (
  id             INTEGER PRIMARY KEY AUTOINCREMENT,
  round_id       INTEGER NOT NULL REFERENCES review_rounds(id) ON DELETE CASCADE,
  path           TEXT, -- NULL = design comment (Plan 2)
  side           TEXT NOT NULL DEFAULT 'new' CHECK (side IN ('old','new')),
  start_line     INTEGER NOT NULL DEFAULT 0,
  end_line       INTEGER NOT NULL DEFAULT 0,
  quote          TEXT NOT NULL DEFAULT '',
  quote_prefix   TEXT NOT NULL DEFAULT '',
  quote_suffix   TEXT NOT NULL DEFAULT '',
  tree_sha       TEXT NOT NULL DEFAULT '',
  lens           TEXT NOT NULL DEFAULT '',
  body           TEXT NOT NULL,
  status         TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','sent','carried','resolved','outdated')), -- draft/carried are sent with the round; outdated never is
  carried_from   INTEGER REFERENCES review_comments(id) ON DELETE SET NULL, -- the earlier-round comment this one was carried from
  agent_reply    TEXT NOT NULL DEFAULT '',
  agent_reply_at TEXT,
  created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
  updated_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE INDEX IF NOT EXISTS review_comments_round ON review_comments(round_id, id);

CREATE TABLE IF NOT EXISTS review_viewed (
  round_id    INTEGER NOT NULL REFERENCES review_rounds(id) ON DELETE CASCADE,
  path        TEXT NOT NULL,
  content_sha TEXT NOT NULL, -- file content hash when marked Viewed
  PRIMARY KEY (round_id, path)
);

CREATE TABLE IF NOT EXISTS review_checks (
  round_id    INTEGER NOT NULL REFERENCES review_rounds(id) ON DELETE CASCADE,
  chapter_key TEXT NOT NULL,
  lens        TEXT NOT NULL,
  item_key    TEXT NOT NULL, -- first 16 hex of sha256 of the question text
  state       TEXT NOT NULL CHECK (state IN ('checked','commented','done','partial','not_done')), -- unticking deletes the row
  updated_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
  PRIMARY KEY (round_id, chapter_key, lens, item_key)
);

CREATE TABLE IF NOT EXISTS review_notes (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  session_id INTEGER REFERENCES terminal_sessions(id) ON DELETE SET NULL,
  tree_sha   TEXT NOT NULL,
  kind       TEXT NOT NULL CHECK (kind IN ('note','chapter')),
  ord        INTEGER NOT NULL,
  path       TEXT NOT NULL DEFAULT '',
  start_line INTEGER NOT NULL DEFAULT 0,
  end_line   INTEGER NOT NULL DEFAULT 0,
  quote      TEXT NOT NULL DEFAULT '',
  text       TEXT NOT NULL,
  paths_json TEXT NOT NULL DEFAULT '[]',
  core       INTEGER NOT NULL DEFAULT 0 CHECK (core IN (0,1)),
  why        TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE INDEX IF NOT EXISTS review_notes_session ON review_notes(project_id, session_id, kind, ord);

CREATE TABLE IF NOT EXISTS review_overviews (
  project_id  INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  tree_sha    TEXT NOT NULL,
  base_sha    TEXT NOT NULL,
  intent_hash TEXT NOT NULL,
  json        TEXT NOT NULL,
  model       TEXT NOT NULL DEFAULT '',
  created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
  PRIMARY KEY (project_id, tree_sha, base_sha, intent_hash)
);

-- One cached AI description per overview chapter (00179, board #1025):
-- part_hash = sha256 of the chapter key, its files' (path, old blob, new blob),
-- the agent's notes on them and the prompt id + version. Pruned after 30 days on write.
CREATE TABLE IF NOT EXISTS review_overview_parts (
  project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  part_hash  TEXT NOT NULL,
  json       TEXT NOT NULL,
  model      TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
  PRIMARY KEY (project_id, part_hash)
);

CREATE TABLE IF NOT EXISTS review_reverts (
  id       INTEGER PRIMARY KEY AUTOINCREMENT,
  round_id INTEGER NOT NULL REFERENCES review_rounds(id) ON DELETE CASCADE,
  hunk_id  TEXT NOT NULL,
  path     TEXT NOT NULL,
  header   TEXT NOT NULL,
  patch    TEXT NOT NULL,
  at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
  UNIQUE (round_id, hunk_id)
);

CREATE TABLE IF NOT EXISTS review_lessons (
  id                 INTEGER PRIMARY KEY AUTOINCREMENT,
  project_id         INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  lens               TEXT NOT NULL,
  text               TEXT NOT NULL,
  source_comment_ids TEXT NOT NULL DEFAULT '[]',
  status             TEXT NOT NULL DEFAULT 'proposed' CHECK (status IN ('proposed','accepted','dismissed')),
  created_at         TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
  decided_at         TEXT
);

-- The independent reviewer's thread per branch of a workbench folder (00180, Desktop writer;
-- the folder joined the key in 00209). branch = the round's branch, else the folder's
-- checked-out branch; a detached HEAD keys by 'session:<id>'. conversation_id is a chat_conversations row of context type
-- 'review_reviewer', deleted with its thread row.
CREATE TABLE IF NOT EXISTS review_reviewer_threads (
  project_id      INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  workbench_folder_id INTEGER NOT NULL REFERENCES workbench_folders(id) ON DELETE CASCADE, -- (00209)
  branch          TEXT NOT NULL CHECK (branch != ''),
  conversation_id INTEGER NOT NULL REFERENCES chat_conversations(id) ON DELETE CASCADE,
  created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
  PRIMARY KEY (project_id, workbench_folder_id, branch)
);
CREATE TRIGGER IF NOT EXISTS review_reviewer_threads_ad AFTER DELETE ON review_reviewer_threads
BEGIN
  DELETE FROM chat_conversations WHERE id = OLD.conversation_id AND context_type = 'review_reviewer';
END;

-- Permission prompts a Claude Code PermissionRequest hook waits on, answered from the phone
-- or the Mac (00130). summary is what the owner approves (clipped to 2000 chars); no tool_input.
CREATE TABLE IF NOT EXISTS permission_requests (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    terminal_session_id INTEGER NOT NULL REFERENCES terminal_sessions(id) ON DELETE CASCADE,
    workbench_id        INTEGER NOT NULL,
    tool_name           TEXT NOT NULL DEFAULT '',
    summary             TEXT NOT NULL DEFAULT '',
    summary_clipped     INTEGER NOT NULL DEFAULT 0,          -- 1: summary was cut short; the phone offers Deny only
    status              TEXT NOT NULL CHECK (status IN ('pending','allowed','denied','answered_on_mac','expired')),
    created_at          TEXT NOT NULL,                       -- agent-state stamp layout
    decided_at          TEXT,
    decided_by          TEXT,                                -- the phone's name, or 'watchman'; NULL otherwise
    terminal_call_id    TEXT NOT NULL DEFAULT '',            -- 00268: tool_use_id of a dialog only the terminal answers; '' = an ordinary prompt
    terminal_agent_id   TEXT NOT NULL DEFAULT ''             -- 00268: the subagent that made that call; '' = the main agent
);
CREATE INDEX IF NOT EXISTS idx_permission_requests_session ON permission_requests(terminal_session_id, status);
CREATE UNIQUE INDEX IF NOT EXISTS idx_permission_requests_terminal_call
    ON permission_requests(terminal_session_id, terminal_call_id) WHERE terminal_call_id <> '';

-- Agent instructions (00137): the owner's global session instructions / target procedure
-- (one row per scope; an empty body deletes the row) and mined repeat suggestions.
CREATE TABLE IF NOT EXISTS owner_instructions (
    scope      TEXT PRIMARY KEY CHECK (scope IN ('session','procedure','chat')),
    body       TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS instruction_suggestions (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    text            TEXT NOT NULL,
    field           TEXT NOT NULL CHECK (field IN ('session','procedure','chat')),
    workbench_id    INTEGER NULL REFERENCES projects(id) ON DELETE CASCADE, -- NULL = global
    session_count   INTEGER NOT NULL DEFAULT 0,
    workbench_count INTEGER NOT NULL DEFAULT 0,
    first_seen_at   TEXT NOT NULL,
    last_seen_at    TEXT NOT NULL,
    status          TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','added','dismissed')),
    fingerprint     TEXT NOT NULL UNIQUE,                                   -- normalised direction; a dismissed repeat stays dismissed
    decided_at      TEXT NULL,
    moved_to        INTEGER                                                 -- 00166: NULL = never moved, a coach_proposals id = carried into it, -1 = retired at the fold
);
CREATE INDEX IF NOT EXISTS idx_instruction_suggestions_status ON instruction_suggestions(status, first_seen_at);

-- Chat owner instructions (00153): the 'chat' scope above is the text every AI chat reads; each
-- line a "remember:" message appended is recorded here for Undo and the Settings link.
CREATE TABLE IF NOT EXISTS instruction_chat_lines (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    line            TEXT NOT NULL,
    conversation_id INTEGER NULL,   -- no foreign key: chat rows may be deleted
    message_id      INTEGER NULL,
    added_at        TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_instruction_chat_lines_message ON instruction_chat_lines(message_id);

-- The outcome of each `remember:` owner message a composed Tune turn ran
-- (00217, `ai query --persist --compose inbox_tuning`), by owner message id;
-- written only by that turn's process. outcome: added (line_id = its
-- instruction_chat_lines row) | already_present | too_long | empty |
-- not_owner_text | failed. No foreign key: chat rows may be deleted.
CREATE TABLE IF NOT EXISTS instruction_chat_outcomes (
    message_id      INTEGER PRIMARY KEY,
    conversation_id INTEGER NOT NULL,
    outcome         TEXT NOT NULL CHECK (outcome IN ('added','already_present','too_long','empty','not_owner_text','failed')),
    line_id         INTEGER NULL,
    added_at        TEXT NOT NULL
);

-- Session decisions journal (00219, #2640): one row per decision a workbench session recorded through the
-- record_decision tool. Append-only (SDEC-02): nothing updates or deletes a
-- row; the workbench's delete cascades, a deleted session, target or ask only
-- nulls its link (the journal outlives them). decided_by is set by Go from the
-- session's own state, never from the agent's word (SDEC-01). The UNIQUE key
-- makes a retried call return the existing row instead of a second one.
CREATE TABLE IF NOT EXISTS session_decisions (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    session_id   INTEGER REFERENCES terminal_sessions(id) ON DELETE SET NULL,
    target_id    INTEGER REFERENCES targets(id) ON DELETE SET NULL,
    ask_id       INTEGER REFERENCES owner_asks(id) ON DELETE SET NULL,
    owner_quote  TEXT NOT NULL DEFAULT '',
    decided_by   TEXT NOT NULL CHECK (decided_by IN ('owner','watchman','agent')),
    decision     TEXT NOT NULL,
    why          TEXT NOT NULL DEFAULT '',
    if_wrong     TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    UNIQUE (session_id, decision)
);
CREATE INDEX IF NOT EXISTS session_decisions_workbench ON session_decisions(workbench_id, created_at DESC);
CREATE INDEX IF NOT EXISTS session_decisions_session ON session_decisions(session_id, created_at);
CREATE INDEX IF NOT EXISTS session_decisions_target ON session_decisions(target_id, created_at);

-- Database maintenance (00145, #850): compaction state for `watchtower db compact`.
-- Keys: last_compacted_version, compacted_at (RFC 3339 UTC), compact_failures,
-- compact_failures_version. Absent key = never compacted / no failures.
-- Messages search fill (00147, #872): fts_rebuild_pending ('1' while the old
-- index messages_fts_legacy is being copied into messages_fts) and
-- fts_rebuild_cursor_messages (last messages.rowid covered). Absent = not
-- pending / cursor 0.
CREATE TABLE IF NOT EXISTS db_maintenance (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

-- Account purges (00148, #601): the ledger of scheduled purges of an account's
-- synced data after revoked access (reason 'revoked', due revoked_at + 72 h) or
-- a stale lease (reason 'lease', 30 days without confirmed access). At most
-- one open (scheduled/running) row per account. No foreign key: four parent
-- tables, and a purge keeps the account row (status 'purged').
CREATE TABLE IF NOT EXISTS account_purges (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    source       TEXT NOT NULL CHECK (source IN ('slack','google','jira','linear')),
    account_id   INTEGER NOT NULL,
    reason       TEXT NOT NULL CHECK (reason IN ('revoked','lease')),
    scheduled_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    due_at       TEXT NOT NULL,                          -- RFC 3339 UTC
    state        TEXT NOT NULL DEFAULT 'scheduled'
                 CHECK (state IN ('scheduled','running','done','cancelled','failed')),
    started_at   TEXT NOT NULL DEFAULT '',
    finished_at  TEXT NOT NULL DEFAULT '',
    rows_deleted INTEGER NOT NULL DEFAULT 0,
    error        TEXT NOT NULL DEFAULT '',               -- last failed chunk; a running row resumes next cycle
    failures     INTEGER NOT NULL DEFAULT 0              -- chunk failures since the last progress; 3 end the row 'failed'
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_account_purges_open
    ON account_purges(source, account_id) WHERE state IN ('scheduled','running');

-- Media items (00155, media knowledge): images and web links found on synced
-- content (Slack, Confluence, Gmail, IMAP) and the owner's own image uploads
-- (chat attachments, workbench target images), described by the daemon's
-- media pass. No bytes are stored. media_state.start_at (single row, the
-- migration time): nothing older is recorded or described. Each item hangs
-- off exactly one parent by a cascading foreign key; title/body/image_text
-- hold the AI description (images) or summary (links); error holds only an
-- error class. kb_source/kb_ref name the parent's knowledge document, marked
-- in kb_dirty when an ok row changes or goes.
CREATE TABLE IF NOT EXISTS media_state (
    id       INTEGER PRIMARY KEY CHECK (id = 1),
    start_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS media_items (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    kind               TEXT NOT NULL CHECK (kind IN ('image','link')),
    parent_kind        TEXT NOT NULL CHECK (parent_kind IN ('slack','confluence','gmail','imap','chat','target')),
    parent_key         TEXT NOT NULL,
    slack_channel_id   TEXT,
    slack_ts           TEXT,
    ext_source_id      INTEGER,
    ext_id             TEXT,
    gmail_account_id   INTEGER,
    gmail_message_id   TEXT,
    imap_account_id    INTEGER,
    imap_uidvalidity   INTEGER,
    imap_uid           INTEGER,
    chat_attachment_id INTEGER REFERENCES chat_attachments(id) ON DELETE CASCADE,
    target_image_id    INTEGER REFERENCES project_target_images(id) ON DELETE CASCADE,
    anchor             TEXT NOT NULL DEFAULT '',
    locator            TEXT NOT NULL,
    fetch_url          TEXT NOT NULL DEFAULT '',
    name               TEXT NOT NULL DEFAULT '',
    media_type         TEXT NOT NULL DEFAULT '',
    size_bytes         INTEGER NOT NULL DEFAULT 0,
    content_key        TEXT NOT NULL DEFAULT '',
    scope              TEXT NOT NULL,
    from_owner         INTEGER NOT NULL DEFAULT 0,
    content_at         TEXT NOT NULL,
    status             TEXT NOT NULL DEFAULT 'pending'
                       CHECK (status IN ('pending','ok','skipped_type','skipped_junk','too_large','unreachable','unavailable','failed')),
    attempts           INTEGER NOT NULL DEFAULT 0,
    error              TEXT NOT NULL DEFAULT '',
    title              TEXT NOT NULL DEFAULT '',
    body               TEXT NOT NULL DEFAULT '',
    image_text         TEXT NOT NULL DEFAULT '',
    keys_json          TEXT NOT NULL DEFAULT '[]',
    kb_source          TEXT NOT NULL DEFAULT '',
    kb_ref             TEXT NOT NULL DEFAULT '',
    discovered_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    described_at       TEXT NOT NULL DEFAULT '',
    -- a row that could only wait (a source off, a reference not synced yet)
    -- is not listed again before this time ('' = now)
    next_try_at        TEXT NOT NULL DEFAULT '',
    UNIQUE (parent_key, kind, locator),
    FOREIGN KEY (slack_channel_id, slack_ts) REFERENCES messages(channel_id, ts) ON DELETE CASCADE,
    FOREIGN KEY (ext_source_id, ext_id) REFERENCES ext_documents(source_id, ext_id) ON DELETE CASCADE,
    FOREIGN KEY (gmail_account_id, gmail_message_id) REFERENCES gmail_messages(account_id, id) ON DELETE CASCADE,
    FOREIGN KEY (imap_account_id, imap_uidvalidity, imap_uid) REFERENCES imap_messages(account_id, uidvalidity, uid) ON DELETE CASCADE,
    -- exactly the parent kind's columns are set
    CHECK ((slack_channel_id IS NOT NULL) = (parent_kind = 'slack')
       AND (slack_ts IS NOT NULL) = (parent_kind = 'slack')
       AND (ext_source_id IS NOT NULL) = (parent_kind = 'confluence')
       AND (ext_id IS NOT NULL) = (parent_kind = 'confluence')
       AND (gmail_account_id IS NOT NULL) = (parent_kind = 'gmail')
       AND (gmail_message_id IS NOT NULL) = (parent_kind = 'gmail')
       AND (imap_account_id IS NOT NULL) = (parent_kind = 'imap')
       AND (imap_uidvalidity IS NOT NULL) = (parent_kind = 'imap')
       AND (imap_uid IS NOT NULL) = (parent_kind = 'imap')
       AND (chat_attachment_id IS NOT NULL) = (parent_kind = 'chat')
       AND (target_image_id IS NOT NULL) = (parent_kind = 'target'))
);
CREATE INDEX IF NOT EXISTS idx_media_items_pending ON media_items(status, from_owner, content_at);
CREATE INDEX IF NOT EXISTS idx_media_items_content ON media_items(content_key, scope);
CREATE INDEX IF NOT EXISTS idx_media_items_slack ON media_items(slack_channel_id, slack_ts);
CREATE INDEX IF NOT EXISTS idx_media_items_ext ON media_items(ext_source_id, ext_id);
CREATE INDEX IF NOT EXISTS idx_media_items_gmail ON media_items(gmail_account_id, gmail_message_id);
CREATE INDEX IF NOT EXISTS idx_media_items_imap ON media_items(imap_account_id, imap_uidvalidity, imap_uid);
CREATE INDEX IF NOT EXISTS idx_media_items_chat ON media_items(chat_attachment_id);
CREATE INDEX IF NOT EXISTS idx_media_items_target ON media_items(target_image_id);
CREATE INDEX IF NOT EXISTS idx_media_items_described ON media_items(described_at);

CREATE TRIGGER IF NOT EXISTS media_items_kb_dirty_upd AFTER UPDATE OF status, body, kb_source, kb_ref ON media_items
WHEN (OLD.status = 'ok' OR NEW.status = 'ok') AND (NEW.kb_ref != '' OR OLD.kb_ref != '')
BEGIN
    INSERT INTO kb_dirty (source, key) SELECT NEW.kb_source, NEW.kb_ref WHERE NEW.kb_ref != ''
        ON CONFLICT (source, key) DO UPDATE SET gen = gen + 1;
    -- an ok row moved to another document: the old one loses its section
    INSERT INTO kb_dirty (source, key) SELECT OLD.kb_source, OLD.kb_ref
        WHERE OLD.status = 'ok' AND OLD.kb_ref != ''
          AND (OLD.kb_source != NEW.kb_source OR OLD.kb_ref != NEW.kb_ref)
        ON CONFLICT (source, key) DO UPDATE SET gen = gen + 1;
END;
CREATE TRIGGER IF NOT EXISTS media_items_kb_dirty_del AFTER DELETE ON media_items
WHEN OLD.status = 'ok' AND OLD.kb_ref != ''
BEGIN
    INSERT INTO kb_dirty (source, key) VALUES (OLD.kb_source, OLD.kb_ref)
        ON CONFLICT (source, key) DO UPDATE SET gen = gen + 1;
END;
-- A Watchman chat's files (a goal chat's, the project console's) are that
-- turn's input, not knowledge (00233 #3001, 00240 #3014).
CREATE TRIGGER IF NOT EXISTS chat_attachments_media AFTER INSERT ON chat_attachments
WHEN NEW.conversation_id IS NOT NULL
 AND NEW.mime IN ('image/png','image/jpeg','image/gif','image/webp')
 AND NOT EXISTS (SELECT 1 FROM chat_conversations c
                 WHERE c.id = NEW.conversation_id AND c.context_type IN ('watchman_goal', 'orchestrator'))
BEGIN
    INSERT INTO media_items (kind, parent_kind, parent_key, chat_attachment_id, locator, name,
                             media_type, size_bytes, scope, from_owner, content_at)
    VALUES ('image', 'chat', 'chat:' || NEW.id, NEW.id, NEW.path, NEW.name,
            NEW.mime, NEW.size, 'owner', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;
CREATE TRIGGER IF NOT EXISTS project_target_images_media AFTER INSERT ON project_target_images
BEGIN
    INSERT INTO media_items (kind, parent_kind, parent_key, target_image_id, locator, name,
                             media_type, size_bytes, scope, from_owner, content_at)
    VALUES ('image', 'target', 'target:' || NEW.id, NEW.id, NEW.path, NEW.file_name,
            NEW.mime, NEW.size, 'owner', 1, strftime('%Y-%m-%dT%H:%M:%SZ','now'));
END;

-- Automation editor draft cache (00157, #604): the newest draft_automation
-- results of an automation_editor conversation (the Draft panel's history),
-- oldest first by seq, at most a handful kept (AppendDraftCache). entry_json
-- is one DraftCacheEntry. Replaces <workspace>/automation-drafts/<id>.jsonl.
-- Deleting the conversation (Go or the Desktop) drops its rows by cascade.
CREATE TABLE IF NOT EXISTS automation_draft_cache (
    conversation_id INTEGER NOT NULL REFERENCES chat_conversations(id) ON DELETE CASCADE,
    seq             INTEGER NOT NULL,
    entry_json      TEXT NOT NULL,
    at              TEXT NOT NULL,                       -- RFC 3339 UTC
    PRIMARY KEY (conversation_id, seq)
);

-- Recordings not yet saved as a transcript (00157, #604). Written by the
-- Desktop only; Go never reads it. recording is the audio file's base name
-- (rec_<ts>.caf); transcript and meta_json stay NULL until transcription
-- succeeds. A row present = not saved yet (replaces the rec_* sidecars).
CREATE TABLE IF NOT EXISTS pending_transcripts (
    recording      TEXT PRIMARY KEY,
    event_id       TEXT,
    title          TEXT,
    transcript     TEXT,
    meta_json      TEXT,
    started_at     REAL NOT NULL,
    transcribed_at REAL,
    private        INTEGER NOT NULL DEFAULT 0 CHECK (private IN (0, 1)),
    upload_id      TEXT -- the Go hub phone upload the recording came from (Desktop only)
);

-- An embedded chat's owner message queued but not yet sent (00157, #604;
-- CHAT-01: it survives a quit). Written by the Desktop only; Go never reads
-- it. surface_key is EmbeddedChatKey.description.
CREATE TABLE IF NOT EXISTS chat_queued_drafts (
    surface_key TEXT PRIMARY KEY,
    text        TEXT NOT NULL,
    at          REAL NOT NULL
);

-- LLM usage ledger (00165): one row per finished (ok = 1) or failed (ok = 0)
-- model call a Watchtower process made. at = RFC 3339 UTC finish time.
-- surface: watchtower (Watchtower's own work, incl. automations — automation_id
-- set), chat (ai session / ai query), workbench (workbench helpers). purpose =
-- the call's source tag ('' = untagged); process = daemon, cli:<command path>,
-- mcp:<surface>, …. Tokens: input_tokens is fresh input; cache writes split by
-- TTL. usage_estimated = 1 when the tokens are a length/4 estimate.
-- reported_cost_usd = the provider's own (API-equivalent) cost, NULL when none;
-- est_cost_usd = price-table estimate, NULL when the model has no price. No
-- foreign keys (rows outlive a deleted automation); kept 90 days.
CREATE TABLE IF NOT EXISTS llm_calls (
    id                    INTEGER PRIMARY KEY,
    call_id               TEXT NOT NULL UNIQUE,                -- 16 hex chars; makes spool imports idempotent
    at                    TEXT NOT NULL,
    surface               TEXT NOT NULL CHECK (surface IN ('watchtower','chat','workbench')),
    purpose               TEXT NOT NULL DEFAULT '',
    process               TEXT NOT NULL DEFAULT '',
    provider              TEXT NOT NULL DEFAULT '',            -- claude | codex | ollama | http
    model                 TEXT NOT NULL DEFAULT '',
    input_tokens          INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens     INTEGER NOT NULL DEFAULT 0,
    cache_write_5m_tokens INTEGER NOT NULL DEFAULT 0,
    cache_write_1h_tokens INTEGER NOT NULL DEFAULT 0,
    output_tokens         INTEGER NOT NULL DEFAULT 0,
    usage_estimated       INTEGER NOT NULL DEFAULT 0,
    reported_cost_usd     REAL,
    est_cost_usd          REAL,
    duration_ms           INTEGER NOT NULL DEFAULT 0,
    ok                    INTEGER NOT NULL DEFAULT 1,
    automation_id         INTEGER,                             -- automations.id, no FK; NULL = not an automation run
    automation_run_id     INTEGER,                             -- automation_runs.id, no FK
    operation_id          TEXT NOT NULL DEFAULT '',
    attempt               INTEGER NOT NULL DEFAULT 0,
    config_revision       TEXT NOT NULL DEFAULT '',
    host                  TEXT NOT NULL DEFAULT ''             -- AOH: writer host id, '' = this host's own call (aoh 00001)
);
CREATE INDEX IF NOT EXISTS idx_llm_calls_at ON llm_calls(at);
CREATE INDEX IF NOT EXISTS idx_llm_calls_surface_at ON llm_calls(surface, at);

-- Per-day LLM spend kept for good (00244): the daemon rolls every finished
-- local day (YYYY-MM-DD) of llm_calls into it before the 90-day prune; today
-- is never written. purpose = the call's purpose, or 'process:<name>' when
-- empty. cache_write_tokens = 5m + 1h writes; cost_usd = the reported cost
-- when non-zero, else the estimate. Never deleted from.
CREATE TABLE llm_daily (
  day TEXT NOT NULL, surface TEXT NOT NULL, purpose TEXT NOT NULL, calls INTEGER NOT NULL,
  input_tokens INTEGER NOT NULL, cache_read_tokens INTEGER NOT NULL, cache_write_tokens INTEGER NOT NULL,
  output_tokens INTEGER NOT NULL, cost_usd REAL NOT NULL, written_at TEXT NOT NULL,
  PRIMARY KEY (day, surface, purpose));
CREATE TABLE ideas_extraction_windows (
    source TEXT NOT NULL CHECK (source IN ('gmail', 'imap', 'jira')),
    account_id INTEGER NOT NULL,
    window_key TEXT NOT NULL,
    from_value TEXT NOT NULL,
    to_value TEXT NOT NULL,
    reached_value TEXT NOT NULL,
    complete INTEGER NOT NULL DEFAULT 0 CHECK (complete IN (0, 1)),
    PRIMARY KEY (source, account_id, window_key)
);

CREATE TRIGGER ideas_extraction_gmail_delete AFTER DELETE ON google_accounts
BEGIN
 DELETE FROM ideas_extraction_windows WHERE source='gmail' AND account_id=OLD.id;
END;
CREATE TRIGGER ideas_extraction_gmail_reset AFTER UPDATE OF ideas_email_floor ON google_accounts WHEN NEW.ideas_email_floor = 0
BEGIN
 DELETE FROM ideas_extraction_windows WHERE source='gmail' AND account_id=OLD.id;
END;
CREATE TRIGGER ideas_extraction_imap_delete AFTER DELETE ON email_accounts
BEGIN
 DELETE FROM ideas_extraction_windows WHERE source='imap' AND account_id=OLD.id;
END;
CREATE TRIGGER ideas_extraction_imap_reset AFTER UPDATE OF ideas_email_floor ON email_accounts WHEN NEW.ideas_email_floor = 0
BEGIN
 DELETE FROM ideas_extraction_windows WHERE source='imap' AND account_id=OLD.id;
END;
CREATE TRIGGER ideas_extraction_jira_delete AFTER DELETE ON jira_accounts
BEGIN
 DELETE FROM ideas_extraction_windows WHERE source='jira' AND account_id=OLD.id;
END;
CREATE TRIGGER ideas_extraction_jira_reset AFTER UPDATE OF ideas_jira_floor ON jira_accounts WHEN NEW.ideas_jira_floor = ''
BEGIN
 DELETE FROM ideas_extraction_windows WHERE source='jira' AND account_id=OLD.id;
END;
CREATE TRIGGER ideas_extraction_history_reset AFTER DELETE ON history_backfill
BEGIN
 DELETE FROM ideas_extraction_windows WHERE source=OLD.source_kind AND account_id=OLD.account_id AND window_key <> 'forward';
END;
CREATE TRIGGER ideas_extraction_output_reset AFTER DELETE ON stream_digests
BEGIN
 DELETE FROM ideas_extraction_windows WHERE source=OLD.source AND account_id=OLD.account_id;
END;

CREATE TABLE history_backfill_considered (
 account_id INTEGER NOT NULL,
 channel_id TEXT NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
 from_ts REAL NOT NULL,
 to_ts REAL NOT NULL,
 reached_ts REAL NOT NULL,
 PRIMARY KEY(account_id, channel_id, from_ts, to_ts)
);

CREATE TRIGGER history_backfill_considered_reset AFTER DELETE ON history_backfill
BEGIN
 DELETE FROM history_backfill_considered WHERE OLD.source_kind='slack' AND account_id=OLD.account_id;
END;

CREATE TABLE history_backfill_daily (
 account_id INTEGER NOT NULL,
 chunk_from REAL NOT NULL,
 chunk_to REAL NOT NULL,
 day_from REAL NOT NULL,
 digest_id INTEGER NOT NULL REFERENCES digests(id) ON DELETE CASCADE,
 PRIMARY KEY(account_id,chunk_from,chunk_to,day_from)
);

CREATE TRIGGER history_backfill_daily_reset AFTER DELETE ON history_backfill
BEGIN
 DELETE FROM history_backfill_daily WHERE OLD.source_kind='slack' AND account_id=OLD.account_id AND chunk_from >= OLD.floor_ts AND chunk_to <= OLD.upper_ts;
END;

-- Slack Live probe verdict per workspace and provider (00188). team_id '' = workspace not identified.
-- provider is the id of the harness whose Slack Live check wrote the row (00263).
CREATE TABLE IF NOT EXISTS slack_live_status (
    team_id      TEXT NOT NULL,
    provider     TEXT NOT NULL CHECK (provider <> ''),
    status       TEXT NOT NULL CHECK (status IN ('ok','not_connected','needs_admin','no_plan','unavailable')),
    error_class  TEXT NOT NULL DEFAULT '',
    connector_id TEXT NOT NULL DEFAULT '',                    -- the Codex Slack app id the probe saw; '' for Claude
    checked_at   TEXT NOT NULL,
    PRIMARY KEY (team_id, provider)
);

-- Chat turn lease (00189): the one process (desktop or hub) running a conversation's turn. Times are Unix epoch milliseconds, UTC; a heartbeat older than 60 s is stale.
CREATE TABLE IF NOT EXISTS chat_turn_leases (
    conversation_id        INTEGER PRIMARY KEY REFERENCES chat_conversations(id) ON DELETE CASCADE,
    owner                  TEXT NOT NULL CHECK (owner IN ('desktop','hub')),
    owner_id               TEXT NOT NULL,                        -- desktop: app launch uuid; hub: hub id
    turn_id                TEXT NOT NULL,
    started_at_ms          INTEGER NOT NULL,
    heartbeat_at_ms        INTEGER NOT NULL,
    cancel_requested_at_ms INTEGER                               -- set by the other side's Stop
);

-- Tower request ledger (00197). Go-written by internal/tower: the request ledger, exactly-once writes for the socket and the hub. Rows older than the hub ledger window (8 days) are pruned by the daemon.
CREATE TABLE IF NOT EXISTS tower_requests (
    request_id  TEXT PRIMARY KEY,                                  -- the client's UUID, kept across retries of one press
    command     TEXT NOT NULL,                                     -- the tower command name (domain.verb)
    state       TEXT NOT NULL CHECK (state IN ('begun','done')),   -- begun: a non-idempotent command is acting; done: its write committed
    result_json TEXT NOT NULL DEFAULT '',                          -- the marshalled response a repeat returns ('' while begun or refused)
    refusal_json TEXT NOT NULL DEFAULT '',                         -- a non-idempotent command's marshalled refusal on a done row ('' otherwise)
    at          TEXT NOT NULL                                      -- last write, UTC %Y-%m-%dT%H:%M:%SZ
);
CREATE INDEX IF NOT EXISTS idx_tower_requests_at ON tower_requests(at);

-- Watchman (00198): precedents, profile and backtests of the phase-1 learning loop.
CREATE TABLE IF NOT EXISTS watchman_workbenches (
    workbench_id       INTEGER PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    enabled_at         TEXT NOT NULL,
    estimated_decisions INTEGER NOT NULL DEFAULT 0,  -- taken at start; the learning progress's denominator
    unlabelled         INTEGER NOT NULL DEFAULT 0,   -- decisions seen but not placed in a category
    learned_through    TEXT                          -- set when every source reports done on its backfill
);

CREATE TABLE IF NOT EXISTS watchman_precedents (
    id           INTEGER PRIMARY KEY,
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    source       TEXT NOT NULL CHECK (source IN ('ask','review','spec','permission','journal','turn','git')),
    source_key   TEXT NOT NULL,
    category     TEXT NOT NULL CHECK (category IN ('design','scope','ux_text','tests','review_code','review_doc','permission','finish')),
    situation    TEXT NOT NULL DEFAULT '',
    choice       TEXT NOT NULL DEFAULT '',
    owner_words  TEXT NOT NULL DEFAULT '',
    decided_at   TEXT NOT NULL,
    weight       REAL NOT NULL DEFAULT 1,
    is_decision  INTEGER,  -- §9.1: NULL = not flagged yet (a candidate), 0/1 set by the learner's relabel pass
    parked       INTEGER,  -- §9.1: NULL/0 = usable, 1 = parked out of the backtest
    flags_at     TEXT,     -- §9.1: when the relabel pass tried the row (even if both flags stayed NULL)
    UNIQUE (workbench_id, source, source_key)
);
CREATE INDEX IF NOT EXISTS idx_watchman_precedents_wb ON watchman_precedents(workbench_id, category, decided_at);

CREATE VIRTUAL TABLE IF NOT EXISTS watchman_fts USING fts5(
    situation, choice, owner_words,
    content='watchman_precedents', content_rowid='id',
    tokenize='porter unicode61 remove_diacritics 2'
);

CREATE TRIGGER IF NOT EXISTS watchman_precedents_ai AFTER INSERT ON watchman_precedents BEGIN
    INSERT INTO watchman_fts(rowid, situation, choice, owner_words) VALUES (NEW.id, NEW.situation, NEW.choice, NEW.owner_words);
END;
CREATE TRIGGER IF NOT EXISTS watchman_precedents_ad AFTER DELETE ON watchman_precedents BEGIN
    INSERT INTO watchman_fts(watchman_fts, rowid, situation, choice, owner_words) VALUES ('delete', OLD.id, OLD.situation, OLD.choice, OLD.owner_words);
END;
CREATE TRIGGER IF NOT EXISTS watchman_precedents_au AFTER UPDATE ON watchman_precedents BEGIN
    INSERT INTO watchman_fts(watchman_fts, rowid, situation, choice, owner_words) VALUES ('delete', OLD.id, OLD.situation, OLD.choice, OLD.owner_words);
    INSERT INTO watchman_fts(rowid, situation, choice, owner_words) VALUES (NEW.id, NEW.situation, NEW.choice, NEW.owner_words);
END;

CREATE TABLE IF NOT EXISTS watchman_cursors (
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    source       TEXT NOT NULL,
    cursor       TEXT NOT NULL DEFAULT '',
    updated_at   TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (workbench_id, source)
);

CREATE TABLE IF NOT EXISTS watchman_profile (
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    key          TEXT NOT NULL,                      -- a category or 'sleep_window'
    text         TEXT NOT NULL DEFAULT '',
    pinned       INTEGER NOT NULL DEFAULT 0,
    version      INTEGER NOT NULL DEFAULT 1,
    updated_at   TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (workbench_id, key)
);

CREATE TABLE IF NOT EXISTS watchman_backtests (
    id           INTEGER PRIMARY KEY,
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    started_at   TEXT NOT NULL,
    finished_at  TEXT,
    status       TEXT NOT NULL CHECK (status IN ('running','done','failed')),
    error        TEXT NOT NULL DEFAULT '',
    verdict      TEXT NOT NULL DEFAULT '' CHECK (verdict IN ('','go','stop')),
    cost_usd     REAL NOT NULL DEFAULT 0,
    progress     TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_watchman_backtests_wb ON watchman_backtests(workbench_id, id);

CREATE TABLE IF NOT EXISTS watchman_backtest_rows (
    backtest_id INTEGER NOT NULL REFERENCES watchman_backtests(id) ON DELETE CASCADE,
    category    TEXT NOT NULL,
    total       INTEGER NOT NULL DEFAULT 0,
    agree       INTEGER NOT NULL DEFAULT 0,  -- decisions the judge graded same as the owner's
    wrong_high  INTEGER NOT NULL DEFAULT 0,  -- decisions graded bad while the twin's confidence was high
    cost_usd    REAL NOT NULL DEFAULT 0,
    baseline    REAL NOT NULL DEFAULT 0,  -- share of the most common owner choice among the hidden items (informational)
    status      TEXT NOT NULL CHECK (status IN ('strong','weak','not_measured')),
    acceptable  INTEGER NOT NULL DEFAULT 0,  -- a different but reasonable decision
    bad         INTEGER NOT NULL DEFAULT 0,  -- a decision the owner would have had to undo; strong = bad <= 5 % and wrong_high = 0
    rec_baseline REAL NOT NULL DEFAULT 0,    -- share of decisions where the owner picked the agent's recommended option (informational)
    handed      INTEGER NOT NULL DEFAULT 0,  -- §9.1: decisions the twin handed to the owner (not scored)
    PRIMARY KEY (backtest_id, category)
);

-- Decisions a watchman source offered that the learner did not store (no
-- category); a source's lookback does not offer them again.
CREATE TABLE IF NOT EXISTS watchman_skipped_keys (
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    source       TEXT NOT NULL,
    source_key   TEXT NOT NULL,
    skipped_at   TEXT NOT NULL,
    PRIMARY KEY (workbench_id, source, source_key)
);

-- Watchman phase 2 (00202; spec §§2, 4, 6 and the phase-2 plan's item enums).
CREATE TABLE IF NOT EXISTS watchman_arming (
    id       INTEGER PRIMARY KEY AUTOINCREMENT,
    scope    TEXT NOT NULL CHECK (scope IN ('session','target')),
    ref_id   INTEGER NOT NULL,            -- session or target id
    armed_at TEXT NOT NULL,               -- RFC 3339 UTC
    armed_by TEXT NOT NULL,               -- desktop | cli | phone | orchestrator | watchman
    replaced_by_session_id INTEGER NOT NULL DEFAULT 0,  -- the session a check-in restarted this one as; 0 = none (00288)
    UNIQUE (scope, ref_id)
);

CREATE TABLE IF NOT EXISTS watchman_items (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    workbench_id  INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    session_id    INTEGER,
    target_id     INTEGER,
    kind          TEXT NOT NULL CHECK (kind IN ('ask','review_doc','check','handover','permission','review_code','guard','stall','merge','relevance','drive')),  -- 'stall': a handed agent that stopped and did not go on after 3 pings (00212); 'merge': merge an approved PR, 'relevance': close a leaf main already did, 'drive': start the next open leaf (00215)
    ref_kind      TEXT NOT NULL CHECK (ref_kind IN ('ask','permission','session','round','guard','target','start')),  -- 'guard': a guard hook denial, ref_id its own number (00205); 'target' / 'start': autofinish items (00215)
    ref_id        INTEGER NOT NULL,
    state         TEXT NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','deciding','waiting_fix','done')),  -- 'waiting_fix': a merge item waits for the agent's fix (00215)
    outcome       TEXT NOT NULL DEFAULT '' CHECK (outcome IN ('','answered','handed','parked','owner_first','approved','changes','superseded','merged','deferred_to_end','overridden')),
    attempts      INTEGER NOT NULL DEFAULT 0,
    lease_until   TEXT,
    not_before    TEXT,
    question      TEXT NOT NULL DEFAULT '',  -- redacted, at most 2048 runes; a first prompt that was not sent is whole and as written
    choice        TEXT NOT NULL DEFAULT '',
    rationale     TEXT NOT NULL DEFAULT '',
    precedent_ids TEXT NOT NULL DEFAULT '[]',  -- JSON array of watchman_precedents ids
    confidence    TEXT NOT NULL DEFAULT '',
    importance    TEXT NOT NULL DEFAULT '',
    category      TEXT NOT NULL DEFAULT '',
    unsure        INTEGER NOT NULL DEFAULT 1 CHECK (unsure IN (0, 1)),  -- every twin decision is journalled unsure (D43)
    park_reason   TEXT NOT NULL DEFAULT '',
    delivery      TEXT NOT NULL DEFAULT '',
    round_id      INTEGER,
    cost_usd      REAL NOT NULL DEFAULT 0,
    error         TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL,
    decided_at    TEXT,
    feedback      TEXT NOT NULL DEFAULT '' CHECK (feedback IN ('','ok','corrected')),  -- the owner's: the Desktop's journal, or the phone (db.WatchmanItemFeedback, same predicate)
    feedback_text TEXT NOT NULL DEFAULT '',
    feedback_at   TEXT,
    check_done_at TEXT,
    owner_done_at TEXT,       -- the owner marked a waiting item done (Desktop only)
    correction_sent_at TEXT,  -- the owner's correction reached a session (Desktop only)
    feedback_device TEXT NOT NULL DEFAULT '',  -- the phone that judged (hub device id); '' = the Mac (00229)
    correction_problem TEXT NOT NULL DEFAULT '',  -- why a correction was not sent, or that its session did not confirm it (db.WatchmanCorrectionUnconfirmed); Mac-only, while correction_sent_at IS NULL (00229)
    moves         INTEGER,    -- review_code: times its diff moved after the decision (00207)
    approved_head TEXT NOT NULL DEFAULT '',  -- merge: the PR head the review approved (00215)
    fix_reason    TEXT NOT NULL DEFAULT '',  -- merge: why the PR was sent back for a fix
    fix_head      TEXT NOT NULL DEFAULT '',  -- merge: the PR head when the fix was requested
    fix_requests  INTEGER NOT NULL DEFAULT 0,  -- merge: fix requests so far, at most 3
    fix_requested_at TEXT,  -- merge: when the latest fix was requested; the 6 h wait counts from it (WaitFixWatchmanItem; a refused fix start restarts it per PR head)
    workbench_folder_id INTEGER,  -- merge: the item's repository, read once at queue time from its session (a final item: its target); NULL = the home folder
    owner_merge_since TEXT,  -- merge: stopped at the owner-merge gate since (00223); NULL = not waiting on the owner
    owner_merge_card  TEXT,  -- merge: the owner-merge card's facts, JSON {pr, base, branch, title, has_ci, not_landed_at, reason}; cleared with the marker, but for the reason 'owner_wrote', which an item that goes on keeps
    owner_merge_ask   TEXT CHECK (owner_merge_ask IN ('check','settle')),  -- merge: the owner's gesture on the card: 'check' (I merged it) | 'settle' (Settle anyway) | NULL
    owner_merge_ask_at TEXT,  -- merge: the gesture's token, UTC time + '#' + random hex (unique per write, equality only); a pass clears the gesture only when it still is the token it read
    guard_key     TEXT NOT NULL DEFAULT '',  -- guard: the stopped call's key, one open check per session and key (00259); '' = none
    guard_text    TEXT NOT NULL DEFAULT '',  -- guard: the stopped call, secrets redacted, never the raw one: the plain command for the owner's stop of a Bash command, JSON (watchmanact.GuardCheckedCall) for everything else; '' once a check is answered or an owner's pass is used
    guard_branch  TEXT NOT NULL DEFAULT '',  -- guard: the branch the call was made on
    pass_until    TEXT,  -- guard: the one-time pass runs out then; NULL = no pass given
    pass_used_at  TEXT,  -- guard: when the call used the pass
    pass_by       TEXT NOT NULL DEFAULT '' CHECK (pass_by IN ('','watchman','owner')),  -- guard: who gave the pass
    merge_pr      TEXT NOT NULL DEFAULT '',  -- guard: a stopped merge's PR, JSON
    push_refs     TEXT NOT NULL DEFAULT '',  -- guard: the refs an allowed push may move, JSON
    push_used_at  TEXT,  -- guard: when the pre-push hook used the pass
    guard_task    INTEGER,  -- guard: the targets id an Allow was for
    prompt_used_at TEXT,  -- guard: when the owner's pass also answered the agent's permission prompt for the call
    UNIQUE (ref_kind, ref_id, kind)
);
CREATE INDEX IF NOT EXISTS idx_watchman_items_queue ON watchman_items(state, not_before);
CREATE INDEX IF NOT EXISTS idx_watchman_items_wb ON watchman_items(workbench_id, created_at);
CREATE INDEX IF NOT EXISTS idx_watchman_items_created ON watchman_items(created_at);
CREATE INDEX IF NOT EXISTS idx_watchman_items_session ON watchman_items(session_id, state);
-- One open check per stopped call of a session (00259).
CREATE UNIQUE INDEX IF NOT EXISTS idx_watchman_items_guard_open ON watchman_items(session_id, guard_key)
    WHERE kind = 'guard' AND state != 'done' AND guard_key != '';
CREATE INDEX IF NOT EXISTS idx_watchman_items_guard_key ON watchman_items(session_id, guard_key);

-- Lines the owner's buttons leave for an agent (00259): the CLI writes one,
-- the daemon types it into the session. Times UTC ISO-8601.
CREATE TABLE IF NOT EXISTS watchman_lines (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id   INTEGER REFERENCES terminal_sessions(id) ON DELETE SET NULL,
    target_id    INTEGER REFERENCES targets(id) ON DELETE CASCADE,
    line         TEXT NOT NULL,
    created_at   TEXT NOT NULL,
    delivered_at TEXT,                      -- NULL = not delivered yet
    delivery     TEXT NOT NULL DEFAULT '',  -- how it was delivered
    item_id      INTEGER                    -- Watchman's own line about this watchman_items row, typed only while its session is handed over; NULL = the owner's button left it
);

-- The stall watch's count per handed session (00212), written only by the
-- twin worker and pruned with the arming: pings since the last progress (a
-- new ask, a finish, the worktree HEAD moved), at most 3, then a 'stall' item.
CREATE TABLE IF NOT EXISTS watchman_stalls (
    session_id   INTEGER PRIMARY KEY REFERENCES terminal_sessions(id) ON DELETE CASCADE,
    stopped_at   TEXT NOT NULL,                -- RFC 3339 UTC: when the stopped state began (the turn end, or later the end of background work)
    pings        INTEGER NOT NULL DEFAULT 0,   -- pings delivered since the last progress
    last_ping_at TEXT,                         -- RFC 3339 UTC
    head         TEXT NOT NULL DEFAULT '',     -- the worktree's HEAD at the last ping
    asks_seen    INTEGER NOT NULL DEFAULT 0,   -- the session's ask count at the last ping
    parked_at    TEXT,                         -- the stall was journalled (kind 'stall')
    last_delivery TEXT NOT NULL DEFAULT '',    -- the last counted ping: 'submitted' or 'typed'
    restarted_from INTEGER NOT NULL DEFAULT 0  -- the session a stall restart replaced (00216)
);

-- Watchman autofinish (00215): the last relevance verdict per leaf; owner_kept
-- = 1 (the owner reopened it) means Watchman never closes the leaf again.
CREATE TABLE IF NOT EXISTS watchman_relevance (
    target_id     INTEGER PRIMARY KEY REFERENCES targets(id) ON DELETE CASCADE,
    main_head     TEXT NOT NULL,
    verdict       TEXT NOT NULL CHECK (verdict IN ('current','done_already','obsolete')),
    reason        TEXT NOT NULL DEFAULT '',
    commits       TEXT NOT NULL DEFAULT '',
    closed_status TEXT NOT NULL DEFAULT '',
    closed_history_id INTEGER NOT NULL DEFAULT 0,  -- the target_status_history row Watchman's close wrote; Undo only reverses that row
    owner_kept    INTEGER NOT NULL DEFAULT 0,
    checked_at    TEXT NOT NULL
);

-- Watchman autofinish (00215): the automatic starts per target, counted per day.
CREATE TABLE IF NOT EXISTS watchman_starts (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    target_id  INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
    cause      TEXT NOT NULL CHECK (cause IN ('drive','fix','restart')),
    item_id    INTEGER NOT NULL DEFAULT 0,
    session_id INTEGER NOT NULL DEFAULT 0,
    started_at TEXT NOT NULL,
    ok         INTEGER NOT NULL DEFAULT 0,
    replaces_session_id INTEGER NOT NULL DEFAULT 0, -- a restart: the stalled session it replaces
    failed     INTEGER NOT NULL DEFAULT 0 -- the start's launch failed (set when StartSession returned an error)
);
CREATE INDEX IF NOT EXISTS idx_watchman_starts_target ON watchman_starts(target_id, started_at);

CREATE TABLE IF NOT EXISTS watchman_gaps (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    started_at TEXT NOT NULL,
    ended_at   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS watchman_extra_limits (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT NOT NULL CHECK (kind IN ('command','tool')),
    pattern    TEXT NOT NULL,
    created_at TEXT NOT NULL,
    added_via  TEXT CHECK (added_via IN ('chat','cli')),   -- 'chat' | 'cli' | NULL for rows from before 00223
    UNIQUE (kind, pattern)
);

-- A project's Watchman settings (00223); a missing row is the default
-- (auto_merge: all). Keys and values are validated in Go
-- (db.WatchmanProjectSettingKeys); auto_merge: 'off' | 'umbrella' | 'all',
-- an unknown stored value reads as 'off'.
CREATE TABLE IF NOT EXISTS watchman_project_settings (
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    key          TEXT NOT NULL,
    value        TEXT NOT NULL,
    updated_at   TEXT NOT NULL,   -- UTC, fixed-width nanoseconds (sorts as text)
    PRIMARY KEY (workbench_id, key)
);

-- The owner's instruction for a handed session or target (00211), or a workbench's project goal (00221): apart from
-- watchman_arming, so Take back keeps it. The twin reads it only for an armed scope.
CREATE TABLE IF NOT EXISTS watchman_instructions (
    scope      TEXT NOT NULL CHECK (scope IN ('session','target','workbench')), -- workbench = the project goal (00221)
    ref_id     INTEGER NOT NULL,          -- session, target or workbench (projects.id) id
    text       TEXT NOT NULL,             -- trimmed, at most 2000 runes
    updated_at TEXT NOT NULL,             -- RFC 3339 UTC
    PRIMARY KEY (scope, ref_id)
);

-- Watchman mode (00224): the goal and acceptance criteria of a target.
CREATE TABLE IF NOT EXISTS watchman_goals (
    target_id      INTEGER PRIMARY KEY REFERENCES targets(id) ON DELETE CASCADE,
    goal           TEXT NOT NULL,              -- trimmed, 1..500 runes
    revision       INTEGER NOT NULL DEFAULT 1, -- bumped by every owner write of goal or criteria
    updated_at     TEXT NOT NULL,              -- RFC 3339 UTC, as every time here unless noted
    updated_by     TEXT NOT NULL CHECK (updated_by IN ('owner_ui','owner_chat','owner_phone','orchestrator','watchman_start')), -- watchman_start = the start turn (00281)
    judge_due_at   TEXT,                       -- set by a trigger (spec §5); NULL = nothing to judge
    judge_failures INTEGER NOT NULL DEFAULT 0, -- reset to 0 by a successful run
    judge_runs_day TEXT,                       -- local date of the counter below
    judge_runs     INTEGER NOT NULL DEFAULT 0, -- runs on judge_runs_day; a count only, no cap
    judged_at      TEXT,
    reached_at     TEXT,                       -- set by goal reached (spec §5), cleared by any owner write of the goal
    checkin_due_at TEXT,                       -- when the next check-in is due (00239); NULL = not scheduled yet (the claim schedules an armed goal now + interval)
    checkin_slot   TEXT,                       -- the due time the claim in flight is for (the slot id); NULL when none
    checkin_failures INTEGER NOT NULL DEFAULT 0, -- failed runs of the current slot; the third skips the slot
    checkin_at     TEXT,                       -- the last check-in's digest time: at most when its turn read the digest (where the next digest starts, the push's stamp); the next due counts from the reply instead
    checkin_ask_id INTEGER,                    -- owner_asks id the last check-in filed, no FK; NULL when none
    checkin_reply_id INTEGER,                  -- chat_messages id of the last check-in's reply, no FK (the push reads it)
    checkin_armed_at TEXT,                     -- the handover the due time belongs to: the arming target row's armed_at, 'sessions:' and the hand-over's time when only rows below arm it; NULL = not armed
    checkin_digest  TEXT NOT NULL DEFAULT '',  -- SHA-256 of what the last check-in read (00280); '' = none yet
    checkin_pr_seen TEXT NOT NULL DEFAULT '',  -- JSON {session id: "state|CI|review decision|comment count"}, the last PR line read of each armed session (00280)
    start_done_at   TEXT NOT NULL DEFAULT '',  -- when the start turn (the first check-in) had its reply (00281); '' = still ahead: that turn may write the goal and the criteria once
    start_wrote_at  TEXT NOT NULL DEFAULT '',  -- when a start turn rewrote the goal (00281); '' = none did; no owner write clears it: that rewrite happens once
    start_tasks_state TEXT NOT NULL DEFAULT '' CHECK (start_tasks_state IN ('','reminded','closed')), -- a goal without tasks after the start turn: '' = not looked at, reminded = the sessions were asked once, closed = settled
    plan_finished INTEGER NOT NULL DEFAULT 0,  -- 1 = the judge's last run found every task finished, by the merge mode (00284)
    merge_cap TEXT NOT NULL DEFAULT '' CHECK (merge_cap IN ('', 'umbrella', 'off')) -- the goal's own merge rule (00286): '' = as the project; what is in force is the narrower of it and the project's auto_merge (db.WatchmanMergeRuleOn)
);

CREATE TABLE IF NOT EXISTS watchman_criteria (
    id        INTEGER PRIMARY KEY,
    target_id INTEGER NOT NULL REFERENCES watchman_goals(target_id) ON DELETE CASCADE,
    pos       INTEGER NOT NULL,
    text      TEXT NOT NULL,                   -- trimmed, 1..300 runes; at most 12 per goal
    verdict   TEXT NOT NULL DEFAULT 'open' CHECK (verdict IN ('open','met','not_met')),
    why       TEXT NOT NULL DEFAULT '',
    evidence  TEXT NOT NULL DEFAULT '[]',      -- JSON [{kind: commit|test|file|review|target, ref, label}]
    judged_at TEXT,
    uncheckable INTEGER NOT NULL DEFAULT 0,      -- 1 = the judge found that no commit, test, file, review or target could settle it (00284); the verdict stays open
    rewrite_card_rev INTEGER NOT NULL DEFAULT 0, -- the goal revision a card with a new wording was filed for (00284); 0 = none
    UNIQUE (target_id, pos)
);

-- The tasks a criterion waits for (00284): the goal chat's
-- watchman_criterion_tasks replaces them, a criterion whose text changes loses
-- them (it is a new row).
CREATE TABLE IF NOT EXISTS watchman_criterion_tasks (
    criterion_id INTEGER NOT NULL REFERENCES watchman_criteria(id) ON DELETE CASCADE,
    target_id    INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
    PRIMARY KEY (criterion_id, target_id)
);
CREATE INDEX IF NOT EXISTS idx_watchman_criterion_tasks_target ON watchman_criterion_tasks(target_id);

-- The last revision of a goal taken away (00227): a goal set again on the
-- target starts above it, so a holder of the old revision is stale.
CREATE TABLE IF NOT EXISTS watchman_cleared_goals (
    target_id INTEGER PRIMARY KEY REFERENCES targets(id) ON DELETE CASCADE,
    revision  INTEGER NOT NULL
);

-- The long call of a session Watchman was told about (00283): one row per
-- session, its open tool call by start time. card_at = when the owner got a
-- card about that call; NULL = none. The daemon is its only writer.
CREATE TABLE IF NOT EXISTS watchman_long_calls (
    session_id      INTEGER PRIMARY KEY REFERENCES terminal_sessions(id) ON DELETE CASCADE,
    call_started_at TEXT NOT NULL,
    card_at         TEXT
);

-- Append-only: a criterion's History and the timeline. No FK: the daemon's
-- upkeep prunes the events of a goal that is gone.
CREATE TABLE IF NOT EXISTS watchman_criterion_events (
    id           INTEGER PRIMARY KEY,
    target_id    INTEGER NOT NULL,
    criterion_id INTEGER NOT NULL,
    at           TEXT NOT NULL,
    verdict      TEXT NOT NULL,
    why          TEXT NOT NULL DEFAULT '',
    evidence     TEXT NOT NULL DEFAULT '[]',
    by           TEXT NOT NULL CHECK (by IN ('judge','owner_edit','watchman_start')) -- watchman_start = the start turn's rewrite (00281)
);
CREATE INDEX IF NOT EXISTS watchman_criterion_events_target ON watchman_criterion_events(target_id, at);

-- What Undo of a Take back restores; one per session, kept 38 s.
CREATE TABLE IF NOT EXISTS watchman_takebacks (
    session_id INTEGER PRIMARY KEY,
    scope      TEXT NOT NULL,                  -- the deleted watchman_arming row
    ref_id     INTEGER NOT NULL,
    armed_by   TEXT NOT NULL,
    taken_at   TEXT NOT NULL,                  -- UTC, fixed-width nanoseconds (sorts as text)
    replaced   TEXT NOT NULL DEFAULT '[]'      -- JSON: the removed rows of the sessions this one replaced (00288)
);

-- What the owner wrote in the sessions Watchman covers (00291).
-- No foreign key to terminal_sessions: the rows outlive a closed or deleted
-- session, and the upkeep removes them when no goal handed over is left above
-- it (PruneOwnerLines). Times are UTC with fixed-width nanoseconds (sort as
-- text).
CREATE TABLE IF NOT EXISTS watchman_owner_sessions (
    session_id        INTEGER PRIMARY KEY,
    workbench_id      INTEGER NOT NULL,
    title             TEXT NOT NULL DEFAULT '',
    target_id         INTEGER NOT NULL DEFAULT 0,   -- 0 = none
    parent_session_id INTEGER NOT NULL DEFAULT 0,   -- 0 = none
    restarted_from    INTEGER NOT NULL DEFAULT 0,   -- terminal_sessions.restarted_from, kept once the session is deleted; 0 = none
    goal_targets      TEXT NOT NULL DEFAULT '[]',   -- JSON array: the targets of the goals over the session, nearest first
    conversations     TEXT NOT NULL DEFAULT '{}',   -- JSON: conversation id -> {"cursor", "read_at", "complete", "current", "gone_at", "another", "begun"}; all but "complete" are left out when empty or false
    since             TEXT NOT NULL,                -- the earliest hand-over its lines were read with
    read_to           TEXT NOT NULL DEFAULT '',     -- the newest entry read, of any kind; '' = nothing read yet
    first_saved_at    TEXT NOT NULL,
    saved_at          TEXT NOT NULL DEFAULT ''      -- the last save in which every conversation was read or known; '' = none
);

CREATE TABLE IF NOT EXISTS watchman_owner_lines (
    id         INTEGER PRIMARY KEY,                 -- the order of saving
    session_id INTEGER NOT NULL,
    conv       TEXT NOT NULL,
    entry_id   TEXT NOT NULL,
    at         TEXT NOT NULL,
    text       TEXT NOT NULL,                       -- secrets redacted
    UNIQUE (session_id, conv, entry_id)
);

-- What an approval of a branch had read: in each session its review covered,
-- the lines up to read_to.
CREATE TABLE IF NOT EXISTS watchman_owner_reads (
    round_id     INTEGER NOT NULL,                  -- review_rounds id, no FK
    workbench_id INTEGER NOT NULL,
    folder_root  TEXT NOT NULL,
    branch       TEXT NOT NULL,
    session_id   INTEGER NOT NULL,
    read_to      TEXT NOT NULL,
    PRIMARY KEY (round_id, session_id)
);

-- The trigger below runs for every deleted target.
CREATE INDEX IF NOT EXISTS idx_chat_conversations_watchman_goal ON chat_conversations(context_id) WHERE context_type = 'watchman_goal';

-- A target's Watchman chat (context_id = the target id) and its queued
-- drafts go with the target, a workbench's cascade included.
CREATE TRIGGER IF NOT EXISTS targets_watchman_chat_ad AFTER DELETE ON targets
BEGIN
    DELETE FROM chat_conversations WHERE context_type = 'watchman_goal' AND context_id = CAST(OLD.id AS TEXT);
    DELETE FROM chat_queued_drafts
    WHERE substr(surface_key, 1, length('watchman_goal.' || OLD.id || '.')) = 'watchman_goal.' || OLD.id || '.';
END;

-- The owner's "Allow always" rules for a chat's built-in tools (00220). Edit
-- covers Write/NotebookEdit, Read covers Grep/Glob/LS. pattern: a Bash program
-- (plus subcommand), an Edit workbench folder, a Read folder or a WebFetch host.
CREATE TABLE IF NOT EXISTS chat_tool_rules (
    id         INTEGER PRIMARY KEY AUTOINCREMENT, -- never reused (a stale Remove cannot hit a newer rule)
    tool       TEXT NOT NULL CHECK (tool IN ('Bash','Edit','Read','WebFetch','Skill')),
    pattern    TEXT NOT NULL,
    created_at TEXT NOT NULL,             -- RFC 3339 UTC
    UNIQUE (tool, pattern)
);

-- Watchman orchestrator (00225): the Now paragraph of a workbench. No writer
-- since #3058 removed the console; no foreign key, DeleteWorkbench and Merge
-- handle the row.
CREATE TABLE IF NOT EXISTS orchestrator_now (
    workbench_id INTEGER PRIMARY KEY,
    body         TEXT NOT NULL,
    trigger      TEXT NOT NULL,
    built_at     TEXT NOT NULL,
    error        TEXT,
    error_at     TEXT,
    finished_ids TEXT NOT NULL DEFAULT '[]' -- JSON array of the agent sessions finished when the last good build read; one not finished now was resumed
);

-- What Undo of an orchestrator action restores; one row per action.
CREATE TABLE IF NOT EXISTS orchestrator_undo (
    action_id   INTEGER PRIMARY KEY REFERENCES agent_actions(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL,
    before_json TEXT NOT NULL,
    after_json  TEXT NOT NULL,
    undone_at   TEXT
);

-- The phone's turn keys (turn id hub-<client_key>), apart from the messages so a
-- resend after a Clear still finds its turn. Deleting the conversation deletes
-- them; owner_message_id is not a key (the message may be gone).
CREATE TABLE IF NOT EXISTS orchestrator_turns (
    turn_id           TEXT PRIMARY KEY,
    conversation_id   INTEGER NOT NULL REFERENCES chat_conversations(id) ON DELETE CASCADE,
    owner_message_id  INTEGER NOT NULL,
    created_at        TEXT NOT NULL,
    -- The turn's access, read by its MCP child (never from env): origin
    -- (mac, phone, watchman = a check-in, or '' = reads only), grants (JSON; a
    -- check-in's: owner_lines:<session>=<lines or unread>,... of its prompt), sent_at
    -- (RFC 3339, the phone's send time; a phone turn older than ten minutes
    -- reads only).
    origin            TEXT NOT NULL DEFAULT '',
    grants            TEXT NOT NULL DEFAULT '',
    sent_at           TEXT NOT NULL DEFAULT '',
    pick_dropped      INTEGER NOT NULL DEFAULT 0 CHECK (pick_dropped IN (0, 1)) -- 1 = the stored model pick was not offered; the turn ran on Auto
);
CREATE INDEX IF NOT EXISTS idx_orchestrator_turns_created ON orchestrator_turns(created_at);

-- The messages of a Watchman goal chat the Mac took from a phone and has not
-- started yet (00289). turn_id is hub-<client_key>; the message's own turn
-- deletes the row in the transaction that writes the owner's message.
CREATE TABLE IF NOT EXISTS chat_taken_turns (
    turn_id         TEXT PRIMARY KEY,
    conversation_id INTEGER NOT NULL REFERENCES chat_conversations(id) ON DELETE CASCADE,
    device          TEXT NOT NULL,              -- the phone that sent it
    text            TEXT NOT NULL,
    attachment_ids  TEXT NOT NULL DEFAULT '[]', -- JSON array of chat_attachments ids
    provider        TEXT,                       -- the pick it was sent with; NULL = Auto
    model           TEXT,
    sent_at         TEXT NOT NULL,              -- the phone's send time
    taken_at        TEXT NOT NULL,              -- fixed-width UTC, so it compares as text
    attempts        INTEGER NOT NULL DEFAULT 0, -- failed starts
    error           TEXT NOT NULL DEFAULT ''    -- '' while it waits; else why it will not run
);
CREATE INDEX IF NOT EXISTS idx_chat_taken_turns_conversation ON chat_taken_turns(conversation_id);

-- Who answered an ask from the project's Watchman chat (00226): written in
-- the answer's own compare-and-set transaction, so a row means the chat's
-- answer won; the twin's learning sources leave the ask out (D7). action_id
-- has no foreign key: the provenance outlives a pruned action row.
CREATE TABLE IF NOT EXISTS orchestrator_answers (
    ask_id      INTEGER PRIMARY KEY REFERENCES owner_asks(id) ON DELETE CASCADE,
    action_id   INTEGER NOT NULL,
    answered_at TEXT NOT NULL
);

-- One orchestrator chat per workbench (context_id = the workbench id).
CREATE UNIQUE INDEX IF NOT EXISTS idx_chat_conversations_orchestrator
    ON chat_conversations(context_id) WHERE context_type = 'orchestrator';

-- Agent browser grants (00230, rebuilt by 00246). A grant belongs to an
-- owner ask (a workbench session) or an agent_actions card (a chat), exactly
-- one, and to one Desktop browser instance: instance_key 'session:N' or
-- 'chat:N', instance_id the instance's UUID. Only the owner's answer grants
-- it (the Watchman chat and twin refuse such an ask). domains is the JSON
-- array asked for; granted_domains (JSON, '' = not decided), cookie_source
-- and granted_at are written once by the first reader of the answer, while
-- granted_at = '' and ended_at IS NULL; signin_domains is written by
-- nobody any more. ended_at is set when the grant ends
-- (an open grant has ended_at IS NULL). Stamps are fixed-width UTC
-- ("2006-01-02T15:04:05.000000000Z"), so they compare as text.
CREATE TABLE IF NOT EXISTS browser_grants (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    ask_id          INTEGER REFERENCES owner_asks(id) ON DELETE CASCADE,
    action_id       INTEGER REFERENCES agent_actions(id) ON DELETE CASCADE,
    instance_key    TEXT NOT NULL CHECK (instance_key GLOB 'session:[0-9]*' OR instance_key GLOB 'chat:[0-9]*'),
    instance_id     TEXT NOT NULL,
    domains         TEXT NOT NULL,
    granted_domains TEXT NOT NULL DEFAULT '',
    signin_domains  TEXT NOT NULL DEFAULT '',
    cookie_source   TEXT NOT NULL DEFAULT '' CHECK (cookie_source IN ('','logins','chrome','firefox','none')),
    created_at      TEXT NOT NULL,
    granted_at      TEXT NOT NULL DEFAULT '',
    ended_at        TEXT,
    CHECK ((ask_id IS NULL) <> (action_id IS NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_browser_grants_ask ON browser_grants(ask_id) WHERE ask_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_browser_grants_action ON browser_grants(action_id) WHERE action_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_browser_grants_instance ON browser_grants(instance_key, ended_at);

-- Agent browser (00231): a browser_login sign-in ask, owner-only like a
-- grant ask (IsBrowserGrantAsk matches either row).
CREATE TABLE IF NOT EXISTS browser_sign_ins (
    ask_id     INTEGER PRIMARY KEY REFERENCES owner_asks(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL
);

-- Saved browser logins, one row per registrable domain: that domain's
-- storage state (cookies, localStorage). The newest updated_at wins.
CREATE TABLE IF NOT EXISTS browser_logins (
    domain        TEXT PRIMARY KEY,
    storage_state TEXT NOT NULL,
    source        TEXT NOT NULL CHECK (source IN ('signin','session','chrome','firefox')),
    updated_at    TEXT NOT NULL
);

-- One row per agent browser call: ids and sizes only, never page text
-- (00230, rebuilt by 00246). ok is NULL while the call runs (a killed CLI
-- leaves it NULL: "unfinished"); conversation_id is a chat's call, NULL for a
-- workbench session's.
CREATE TABLE IF NOT EXISTS browser_audit (
    id              INTEGER PRIMARY KEY,
    session_id      INTEGER NOT NULL,
    conversation_id INTEGER,
    ask_id          INTEGER,
    tool            TEXT NOT NULL,
    host            TEXT NOT NULL DEFAULT '',
    bytes_out       INTEGER NOT NULL DEFAULT 0,
    ok              INTEGER CHECK (ok IN (0,1)),
    created_at      TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_browser_audit_session ON browser_audit(session_id);
CREATE INDEX IF NOT EXISTS idx_browser_audit_conversation ON browser_audit(conversation_id) WHERE conversation_id IS NOT NULL;

-- Agent browser in chats (00247): the workspace switch for chats bound to no
-- workbench (a bound chat follows projects.agent_browser). At most one row;
-- no row = on. Writer: the CLI (`watchtower browser enable|disable --chats`).
CREATE TABLE IF NOT EXISTS agent_browser_settings (
    id    INTEGER PRIMARY KEY CHECK (id = 1),
    chats INTEGER NOT NULL DEFAULT 1 CHECK (chats IN (0,1))
);

-- Agent bus (#2965): channels, claims and wakes between the sessions of one
-- workbench. All rows are keyed by the workbench or by a session.
CREATE TABLE IF NOT EXISTS channel_posts (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    workbench_id    INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    channel         TEXT NOT NULL,
    from_session_id INTEGER REFERENCES terminal_sessions(id) ON DELETE SET NULL,
    text            TEXT NOT NULL,
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    from_watchman   INTEGER NOT NULL DEFAULT 0, -- 1 = a goal's Watchman wrote it (from_session_id NULL)
    watchman_goal_id INTEGER REFERENCES targets(id) ON DELETE SET NULL -- that goal; only its own reads skip the post
);
CREATE INDEX IF NOT EXISTS idx_channel_posts_channel ON channel_posts(workbench_id, channel, id);
CREATE INDEX IF NOT EXISTS idx_channel_posts_watchman_goal ON channel_posts(watchman_goal_id);

CREATE TABLE IF NOT EXISTS channel_cursors (
    session_id INTEGER NOT NULL REFERENCES terminal_sessions(id) ON DELETE CASCADE,
    channel    TEXT NOT NULL,
    last_id    INTEGER NOT NULL,
    PRIMARY KEY (session_id, channel)
);

-- Where a goal's Watchman chat has read each channel (00278): its own cursor,
-- never a session's. Written by the goal's Watchman turn
-- (agentbus.ReadForGoal); a workbench merge rewinds and moves it. It counts
-- only while the goal is on workbench_id.
CREATE TABLE IF NOT EXISTS watchman_channel_cursors (
    goal_target_id INTEGER NOT NULL REFERENCES targets(id) ON DELETE CASCADE,
    channel        TEXT NOT NULL,
    workbench_id   INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    last_id        INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (goal_target_id, channel)
);
CREATE INDEX IF NOT EXISTS idx_watchman_channel_cursors_workbench ON watchman_channel_cursors(workbench_id);

CREATE TABLE IF NOT EXISTS session_claims (
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    key          TEXT NOT NULL,
    session_id   INTEGER NOT NULL REFERENCES terminal_sessions(id) ON DELETE CASCADE,
    note         TEXT,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    PRIMARY KEY (workbench_id, key)
);

CREATE TABLE IF NOT EXISTS session_wakes (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id   INTEGER NOT NULL REFERENCES terminal_sessions(id) ON DELETE CASCADE,
    workbench_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    state        TEXT NOT NULL CHECK (state IN ('waking','resumed','failed')),
    reason       TEXT,
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    finished_at  TEXT,
    -- (00238) the queued session_messages row the wake was opened for (no
    -- FK: the row may be pruned; a NULL or missing row lists as an unknown cause)
    cause_message_id INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_session_wakes_one_waking ON session_wakes(session_id) WHERE state = 'waking';
CREATE INDEX IF NOT EXISTS idx_session_wakes_day ON session_wakes(workbench_id, created_at);

CREATE TABLE IF NOT EXISTS workbench_bus_settings (
    workbench_id INTEGER PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    agent_wakes  TEXT NOT NULL CHECK (agent_wakes IN ('on','off')),
    updated_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);

-- Always-on hub (AOH) hand-back journal (aoh_migrations/00001, its own goose
-- run recorded in aoh_goose_db_version). handback_log: one row per change of
-- a journalled table (written by the journal triggers); account_id and
-- account_source name the local account the row belongs to ('?' = the row
-- has one that could not be resolved: it waits); shipped_seq is the batch seq
-- the change was packed into (the batch's own shipped flag says whether it was
-- saved); payload is NULL until set aside.
CREATE TABLE IF NOT EXISTS handback_log (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    tbl            TEXT NOT NULL,
    op             TEXT NOT NULL CHECK (op IN ('upsert','delete')),
    nkey           TEXT NOT NULL,             -- the row's natural key
    account_id     INTEGER,
    account_source TEXT NOT NULL DEFAULT '',  -- slack | google | jira | linear; '' = no account
    baseline_id    TEXT NOT NULL DEFAULT '',
    shipped_seq    INTEGER,                   -- NULL = not packed yet
    payload        TEXT,
    created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_handback_log_shipped_seq ON handback_log(shipped_seq);
CREATE INDEX IF NOT EXISTS idx_handback_log_account ON handback_log(account_source, account_id);
-- A key's latest unpacked log row (Pack) and its late rows (Ship's void check).
CREATE INDEX IF NOT EXISTS idx_handback_log_key ON handback_log(tbl, nkey, id);

-- The no-echo marker: a row exists only inside an apply transaction.
CREATE TABLE IF NOT EXISTS handback_applying (
    id INTEGER PRIMARY KEY CHECK (id = 1)
);

-- The last batch seq applied per writer host and baseline.
CREATE TABLE IF NOT EXISTS handback_applied (
    writer_host TEXT NOT NULL,
    baseline_id TEXT NOT NULL,
    applied_seq INTEGER NOT NULL,
    PRIMARY KEY (writer_host, baseline_id)
);

-- The peer's account key mapped to this host's account row.
CREATE TABLE IF NOT EXISTS handback_account_map (
    account_key    TEXT PRIMARY KEY,
    account_source TEXT NOT NULL,
    account_id     INTEGER NOT NULL,
    generation     INTEGER NOT NULL DEFAULT 1,
    verified_at    TEXT NOT NULL
);

-- The relay order (zone_seq, pos) of the change each owner-state row last took.
CREATE TABLE IF NOT EXISTS handback_row_order (
    tbl      TEXT NOT NULL,
    nkey     TEXT NOT NULL,
    zone_seq INTEGER NOT NULL,
    pos      INTEGER NOT NULL,
    PRIMARY KEY (tbl, nkey)
);

-- AOH journal shipping (aoh_migrations/00003). handback_ship_state: per
-- baseline the highest seq ever packed (never reused) and the highest saved.
CREATE TABLE IF NOT EXISTS handback_ship_state (
    baseline_id  TEXT PRIMARY KEY,
    reserved_seq INTEGER NOT NULL DEFAULT 0,
    shipped_seq  INTEGER NOT NULL DEFAULT 0
);

-- handback_batches: a packed seq, immutable; tags (JSON) fixed at pack time.
CREATE TABLE IF NOT EXISTS handback_batches (
    baseline_id TEXT NOT NULL,
    seq         INTEGER NOT NULL,
    epoch       INTEGER NOT NULL,
    host        TEXT NOT NULL,
    tags        TEXT NOT NULL,
    shipped     INTEGER NOT NULL DEFAULT 0 CHECK (shipped IN (0, 1)),
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    PRIMARY KEY (baseline_id, seq)
);

-- handback_batch_rows: a packed seq's rows as they ship (row JSON), with the
-- journal rows behind each (log_ids) and what the re-check before a save
-- reads; rows are only ever deleted from a seq.
CREATE TABLE IF NOT EXISTS handback_batch_rows (
    baseline_id    TEXT NOT NULL,
    seq            INTEGER NOT NULL,
    ord            INTEGER NOT NULL,
    tbl            TEXT NOT NULL,
    nkey           TEXT NOT NULL,
    acct_tag       TEXT NOT NULL,
    account_id     INTEGER,
    account_source TEXT NOT NULL DEFAULT '',
    fenced         INTEGER NOT NULL DEFAULT 0 CHECK (fenced IN (0, 1)), -- 1 = withheld while the lease is lost
    written_at     TEXT NOT NULL,
    log_ids        TEXT NOT NULL,
    row            TEXT NOT NULL,
    PRIMARY KEY (baseline_id, seq, ord)
);
CREATE INDEX IF NOT EXISTS idx_handback_batch_rows_account ON handback_batch_rows(account_source, account_id);

-- handback_skipped: a journalled change that never ships ('oversize', 'fenced_void', 'unresolved_account', 'unresolved_delete_dropped').
CREATE TABLE IF NOT EXISTS handback_skipped (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    tbl            TEXT NOT NULL,
    nkey           TEXT NOT NULL,
    reason         TEXT NOT NULL CHECK (reason IN ('oversize', 'fenced_void', 'unresolved_account', 'unresolved_delete_dropped')),
    bytes          INTEGER NOT NULL DEFAULT 0,
    account_id     INTEGER,
    account_source TEXT NOT NULL DEFAULT '',
    log_id         INTEGER NOT NULL DEFAULT 0,
    occurrence     TEXT NOT NULL DEFAULT '',
    checked_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_handback_skipped_account ON handback_skipped(account_source, account_id);
CREATE INDEX IF NOT EXISTS idx_handback_skipped_key ON handback_skipped(tbl, nkey, reason);

-- handback_apply_skipped: a peer's row Apply did not write ('row_error', 'orphan', 'task21').
CREATE TABLE IF NOT EXISTS handback_apply_skipped (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    writer_host    TEXT NOT NULL,
    baseline_id    TEXT NOT NULL,
    seq            INTEGER NOT NULL,
    tbl            TEXT NOT NULL,
    nkey           TEXT NOT NULL,
    reason         TEXT NOT NULL CHECK (reason IN ('row_error', 'orphan', 'task21')),
    detail         TEXT NOT NULL DEFAULT '',
    account_id     INTEGER,
    account_source TEXT NOT NULL DEFAULT '',
    created_at     TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS idx_handback_apply_skipped_account ON handback_apply_skipped(account_source, account_id);
-- Apply looks a parent up by (tbl, nkey, reason) for each child of a skipped row.
CREATE INDEX IF NOT EXISTS idx_handback_apply_skipped_key ON handback_apply_skipped(tbl, nkey, reason);

-- handback_ship_saving: a seq of this host's own Ship started saving and has not marked shipped (Apply waits on it).
CREATE TABLE IF NOT EXISTS handback_ship_saving (
    baseline_id TEXT NOT NULL,
    seq         INTEGER NOT NULL,
    PRIMARY KEY (baseline_id, seq)
);

-- handback_ship_replace: a record (seq, tag) possibly on the relay that lost rows to a fence void; the next Ship overwrites it.
CREATE TABLE IF NOT EXISTS handback_ship_replace (
    baseline_id TEXT NOT NULL,
    seq         INTEGER NOT NULL,
    tag         TEXT NOT NULL,
    PRIMARY KEY (baseline_id, seq, tag)
);

-- handback_account_stall: an account key a peer's waiting batch names that has no local account here (or "unkeyed:<source>:<id>"); shown until verified.
CREATE TABLE IF NOT EXISTS handback_account_stall (
    account_key    TEXT PRIMARY KEY,
    account_source TEXT NOT NULL,
    writer_host    TEXT NOT NULL,
    first_seen_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    last_seen_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

-- handback_batch_directory: a packed seq's account directory (journal.BatchAccount JSON) as Pack read it; Ship sends it and never reads a key again. Written by Pack with the seq, deleted by Prune with it.
CREATE TABLE IF NOT EXISTS handback_batch_directory (
    baseline_id TEXT NOT NULL,
    seq         INTEGER NOT NULL,
    accounts    TEXT NOT NULL,
    PRIMARY KEY (baseline_id, seq)
);

-- handback_account_seen: every account key this host ever mapped, as (source, HMAC-SHA256 of the key under handback_host_secret) only — no account id, no plaintext key; a key with no map row but a hash here is gone (a peer's rows naming it are dropped). Written only by accounts.Verify.
CREATE TABLE IF NOT EXISTS handback_account_seen (
    account_source TEXT NOT NULL,
    key_hash       TEXT NOT NULL,
    PRIMARY KEY (account_source, key_hash)
) WITHOUT ROWID;

-- handback_host_secret: this host's random secret keying handback_account_seen's hashes; one row, never journalled or rotated. Written only by accounts.Verify (created on its first map).
CREATE TABLE IF NOT EXISTS handback_host_secret (
    id     INTEGER PRIMARY KEY CHECK (id = 1),
    secret BLOB NOT NULL
);

-- owner_actions: the writer-lease holder's ledger of the owner actions it applied (inserts a host without the lease sent as act/<sender>/<n> peer records); journalled, so it ships with the inserted row. result_id is the inserted row's id (0 when refused), refusal why it was not applied ('' when applied).
CREATE TABLE IF NOT EXISTS owner_actions (
    sender     TEXT NOT NULL,
    n          INTEGER NOT NULL,
    kind       TEXT NOT NULL,
    result_id  INTEGER NOT NULL DEFAULT 0,
    refusal    TEXT NOT NULL DEFAULT '',
    applied_by TEXT NOT NULL,
    applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    PRIMARY KEY (sender, n)
);

-- owner_presses: each host's record of the phone Inbox presses its tower took (aoh_migrations/00010, #3277), keyed by the phone's press id so a rerouted press is answered from the record, not applied twice; journalled host-scoped: host '' and origin_id NULL = this host's row, a peer's row carries its host id and its id there. state begun|done|void, result_json = the stored answer once done, request_id = the delivery that wrote it, at = last write (UTC).
CREATE TABLE IF NOT EXISTS owner_presses (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    host        TEXT NOT NULL DEFAULT '',
    origin_id   INTEGER,
    press_id    TEXT NOT NULL,
    command     TEXT NOT NULL,
    target      TEXT NOT NULL,
    verb        TEXT NOT NULL,
    state       TEXT NOT NULL CHECK (state IN ('begun','done','void')),
    result_json TEXT NOT NULL DEFAULT '',
    request_id  TEXT NOT NULL,
    at          TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_owner_presses_press ON owner_presses(host, press_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_owner_presses_origin ON owner_presses(host, origin_id);
CREATE INDEX IF NOT EXISTS idx_owner_presses_at ON owner_presses(at);

-- handback_action_outbox: this host's owner actions (n = act/<self>/<n>, never reused); local is what only this host keeps (a chat idea's conversation and message); saved/saved_at = the act record is in the peer zone, put again a week after (before the relay's retention drops an unanswered one); done/done_at/result_id/refusal = the holder's answer, copied once its owner_actions row is here. Never journalled.
CREATE TABLE IF NOT EXISTS handback_action_outbox (
    n          INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT NOT NULL,
    payload    TEXT NOT NULL,
    local      TEXT NOT NULL DEFAULT '',
    saved      INTEGER NOT NULL DEFAULT 0,
    saved_at   TEXT NOT NULL DEFAULT '',
    done       INTEGER NOT NULL DEFAULT 0,
    done_at    TEXT NOT NULL DEFAULT '',
    result_id  INTEGER NOT NULL DEFAULT 0,
    refusal    TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

-- AOH purge across hosts (aoh_migrations/00007, Task 19). handback_purge_generation: the purge generation a key's next map row starts from (accounts.Verify's floor), keyed like handback_account_seen; written only by the purge runner (internal/aoh/purge), never lowered.
CREATE TABLE IF NOT EXISTS handback_purge_generation (
    account_source TEXT NOT NULL,
    key_hash       TEXT NOT NULL,
    generation     INTEGER NOT NULL,
    PRIMARY KEY (account_source, key_hash)
) WITHOUT ROWID;

-- handback_purge_pending: an account whose map row a purge step deleted (the aoh_purge_capture trigger the journal installs, journal.InstallTriggers), key and generation, until the purge runner's next tick turns it into tags and deletes it.
CREATE TABLE IF NOT EXISTS handback_purge_pending (
    account_key    TEXT NOT NULL,
    account_source TEXT NOT NULL,
    generation     INTEGER NOT NULL,
    created_at     TEXT NOT NULL,
    PRIMARY KEY (account_key, generation)
) WITHOUT ROWID;

-- handback_map_rekey: guard row accounts.Verify holds around its re-key delete (no purge: the trigger captures nothing).
CREATE TABLE IF NOT EXISTS handback_map_rekey (
    one INTEGER PRIMARY KEY CHECK (one = 1)
);

-- handback_purge_relay: the relay-delete queue of opaque tags ('self': a purge here, the current epoch's row also saves purge/<tag>/<self>; 'peer': own tags of an account the peer's purge record named). Only writer: the purge runner.
CREATE TABLE IF NOT EXISTS handback_purge_relay (
    tag          TEXT PRIMARY KEY,
    origin       TEXT NOT NULL CHECK (origin IN ('self', 'peer')),
    id_tag       TEXT NOT NULL DEFAULT '',
    id_epoch     INTEGER NOT NULL DEFAULT 0,
    generation   INTEGER NOT NULL DEFAULT 0,
    record_saved INTEGER NOT NULL DEFAULT 0 CHECK (record_saved IN (0, 1)),
    deleted      INTEGER NOT NULL DEFAULT 0 CHECK (deleted IN (0, 1)),
    created_at   TEXT NOT NULL
) WITHOUT ROWID;

-- handback_purge_peer: the peer's purge records this host handled, by name; pruned after 31 days. Only writer: the purge runner.
CREATE TABLE IF NOT EXISTS handback_purge_peer (
    name       TEXT PRIMARY KEY,
    handled_at TEXT NOT NULL
) WITHOUT ROWID;

-- handback_watermarks: per projection or sync-cursor key ('[id]' of a projected account row, '[]' for workspace), safe = JSON column -> the furthest value a peer has (shipped from here or applied here; for a sync-cursor key of journal.cursorColumns, #3135, the peer's copy of its cursor columns, the latest shipped or applied; no row, or '{}' under a mark, when the peer holds none), voided_at = cut-off of a fence void not rewound yet ('' none; Pack ships nothing of the key while set). Writers: Pack/Ship void (voided_at), Ship's mark and ProjectCursors (safe), the host runner's rewind (clears voided_at), the account purge.
CREATE TABLE IF NOT EXISTS handback_watermarks (
    tbl            TEXT NOT NULL,
    nkey           TEXT NOT NULL,
    account_id     INTEGER,
    account_source TEXT NOT NULL DEFAULT '',
    safe           TEXT NOT NULL DEFAULT '{}',
    voided_at      TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (tbl, nkey)
);

-- notification_routes: per-kind delivery overrides of the notifications module (kind_id = a catalog id of internal/notify, e.g. 'briefing.ready'; mac/phone 0/1). A kind without a row uses its catalog defaults; a row for an unknown kind is kept and ignored. Writer: internal/notify (tower notifications.* commands).
CREATE TABLE IF NOT EXISTS notification_routes (
  kind_id    TEXT PRIMARY KEY,
  mac        INTEGER NOT NULL CHECK (mac IN (0,1)),
  phone      INTEGER NOT NULL CHECK (phone IN (0,1)),
  updated_at TEXT NOT NULL
);

-- notification_settings: the single row (id = 1) of global notification rules; an absent row reads as the defaults. Pause is per device; quiet hours are minutes of the Mac's local day, window [start, end), wrapping past midnight when start > end; quiet_tz = the Mac's IANA time zone the hub reads them in ('' = not stamped: the hub's local time). imported_at = when the Mac imported its pre-module preferences (NULL: not yet).
CREATE TABLE IF NOT EXISTS notification_settings (
  id               INTEGER PRIMARY KEY CHECK (id = 1),
  paused_mac       INTEGER NOT NULL DEFAULT 0 CHECK (paused_mac IN (0,1)),
  paused_phone     INTEGER NOT NULL DEFAULT 0 CHECK (paused_phone IN (0,1)),
  quiet_enabled    INTEGER NOT NULL DEFAULT 0 CHECK (quiet_enabled IN (0,1)),
  quiet_start_min  INTEGER NOT NULL DEFAULT 1320 CHECK (quiet_start_min BETWEEN 0 AND 1439),
  quiet_end_min    INTEGER NOT NULL DEFAULT 480  CHECK (quiet_end_min BETWEEN 0 AND 1439),
  phone_mode       TEXT    NOT NULL DEFAULT 'away' CHECK (phone_mode IN ('away','always')),
  reminder_minutes INTEGER NOT NULL DEFAULT 5 CHECK (reminder_minutes BETWEEN 0 AND 60),
  imported_at      TEXT,
  updated_at       TEXT NOT NULL,
  quiet_tz         TEXT NOT NULL DEFAULT ''
);

-- notification_events: outbox of Mac-detected notices for the phone (key = the producer's idempotency key, INSERT OR IGNORE; created_at = UTC '2006-01-02T15:04:05.000Z'). Every emit prunes rows older than 7 days in the same transaction. The hub reads the rows newer than its watermark.
CREATE TABLE IF NOT EXISTS notification_events (
  key        TEXT PRIMARY KEY,
  kind_id    TEXT NOT NULL,
  title      TEXT NOT NULL,
  body       TEXT NOT NULL,
  deeplink   TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_notification_events_created ON notification_events(created_at, key);

-- account_secrets: the sign-ins of the connected accounts, sealed (internal/db/secrets.go): not readable with SQL. kind = secretstore.Kind, account_id = that connector's account row. Never journalled.
CREATE TABLE IF NOT EXISTS account_secrets (
    kind       TEXT    NOT NULL,
    account_id INTEGER NOT NULL,
    sealed     BLOB    NOT NULL,
    updated_at TEXT    NOT NULL,  -- UTC, milliseconds
    PRIMARY KEY (kind, account_id)
);

-- ai_local_state: work kept for the local model ("On This Mac Only", see 00272). Holds ids, codes and counts, never text of messages. reason (a localonly.Reason code) and reason_at: why the last call of a waiting row did not run and when, '' = not noted or it reached the model. kind: waiting (model unavailable; at = the earliest wait), failing (attempts so far, 0 = tried without a failure that counts; at = the last one), skipped (given up on after 3 failures, or, a recap or chapters, after one try of the local model or 3 timeouts of the cloud model: attempts 0 = too long, 1 = failed, 3 = no answer in time; at = the time of the skip). Failing and skipped rows are deleted 30 days after at, waiting rows never by age. tag = the AI call's tag, item = an id its pipeline chooses ('' = the whole tag), at = UTC '2006-01-02T15:04:05Z'.
CREATE TABLE IF NOT EXISTS ai_local_state (
    kind     TEXT NOT NULL CHECK (kind IN ('waiting', 'failing', 'skipped')),
    tag      TEXT NOT NULL,
    item     TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    at       TEXT NOT NULL,
    reason    TEXT NOT NULL DEFAULT '',
    reason_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (kind, tag, item)
);

-- ai_local_outage: at most one row, present while the local model is missing (see 00274). since = first found missing, seen = the last look that found it missing, both UTC '2006-01-02T15:04:05Z'; server and model = what was looked for, '' matches none.
CREATE TABLE IF NOT EXISTS ai_local_outage (
    id     INTEGER PRIMARY KEY CHECK (id = 1),
    since  TEXT NOT NULL,
    seen   TEXT NOT NULL,
    server TEXT NOT NULL DEFAULT '',
    model  TEXT NOT NULL DEFAULT ''
);

-- ai_local_sent: calls of ticked data sent to a provider because the local model was missing (see 00274). Never text or message ids. at = UTC '2006-01-02T15:04:05Z', tag = the AI call's tag, sources = JSON array of the ticked sources, outage = the since of the outage the call belongs to. Rows are deleted 30 days after at.
CREATE TABLE IF NOT EXISTS ai_local_sent (
    id       INTEGER PRIMARY KEY,
    at       TEXT NOT NULL,
    tag      TEXT NOT NULL,
    sources  TEXT NOT NULL,
    provider TEXT NOT NULL,
    outage   TEXT NOT NULL,
    reason   TEXT NOT NULL CHECK (reason IN ('server_down', 'model_missing'))
);
CREATE INDEX IF NOT EXISTS idx_ai_local_sent_at ON ai_local_sent(at);

-- automation_pushes: approved workbench recipes on their way to the default branch of an In Git folder, one row per recipe path (#3778). No foreign key on path: a deletion outlives its automation. Never journalled.
CREATE TABLE IF NOT EXISTS automation_pushes (
    path            TEXT PRIMARY KEY,                    -- absolute recipe path
    workbench_id    INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    op              TEXT NOT NULL CHECK (op IN ('write','delete')),
    recipe_text     TEXT NOT NULL,                       -- the exact approved bytes; 'delete': the text that was deleted
    state           TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','waiting_network','refused_hook','conflict','refused_remote','refused_setup','pushed','idle')), -- idle = nothing to push
    saved_here      INTEGER NOT NULL DEFAULT 0 CHECK (saved_here IN (0,1)), -- 1 = saved or deleted in the app, 0 = only confirmed
    generation      INTEGER NOT NULL DEFAULT 1,          -- +1 on every enqueue and owner's choice
    pushed_blob     TEXT NOT NULL DEFAULT '',            -- the blob last known on main; '' with a pushed_commit = no such file there
    pushed_commit   TEXT NOT NULL DEFAULT '',            -- main's commit pushed_blob was seen in; '' = nothing known yet
    base_commit     TEXT NOT NULL DEFAULT '',            -- the folder's HEAD at the approval; '' = unknown
    main_exact      INTEGER NOT NULL DEFAULT 0 CHECK (main_exact IN (0,1)), -- 1 = Keep Mine: only pushed_blob may be replaced on main
    detail          TEXT NOT NULL DEFAULT '',            -- git's or the hook's last lines
    attempts        INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TEXT,                                -- RFC 3339 UTC
    synced          INTEGER NOT NULL DEFAULT 0 CHECK (synced IN (0,1)), -- 1 = the folder was brought into step
    notified_at     TEXT,                                -- the owner was told about this state
    queued_at       TEXT NOT NULL,
    updated_at      TEXT NOT NULL
);

-- module_state: which modules the owner has used or removed (00290). A row
-- per module id: workbench, watchman, meetings, catch-up, digests, people,
-- memory, statistics, tracks, morning-brief, idea-finder, track-my-threads.
-- The migration sets set_up_at for every module that already had output;
-- after it the Desktop is the only writer. Per host: never shipped.
CREATE TABLE IF NOT EXISTS module_state (
    module_id  TEXT NOT NULL PRIMARY KEY,
    set_up_at  INTEGER,                    -- Unix seconds of the first output seen; once set it never goes back; NULL = not set up
    removed_at INTEGER                     -- Unix seconds of the owner's Remove; NULL = shown
);
