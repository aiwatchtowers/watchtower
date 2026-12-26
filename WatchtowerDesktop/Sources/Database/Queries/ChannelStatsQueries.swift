import GRDB
import Foundation
import WatchtowerCore

enum ChannelStatsQueries {

    /// Fetch channel statistics for the current user.
    /// Matches Go `GetChannelStats` — userMessages/mentionCount are relative to currentUserID.
    ///
    /// Run it inside one read (`db.read`): the search-index readiness check
    /// and the query then see one snapshot, so a rebuild starting in between
    /// cannot leave the prefilter on an emptied index (Go runs both in one
    /// read-only transaction for the same reason).
    static func fetchAll(_ db: Database, currentUserID: String) throws -> [ChannelStat] {
        // Message text keeps raw Slack mention markup ("<@U123>") forever, while
        // currentUserID may be namespaced ("1:U123", migration 00048) — reduce
        // before embedding in the LIKE pattern, or the match never fires. Both
        // the strict `<@U123>` and resolved `<@U123|Display Name>` forms must
        // be counted (mirrors Go's watchtowerslack.MentionPatterns).
        let rawUserID = SlackAccountID.raw(currentUserID)
        let strictPattern = "%<@\(rawUserID)>%"
        let pipePattern = "%<@\(rawUserID)|%"

        // A raw mention is account-blind, so counting it against every channel
        // regardless of account would attribute another connected account's
        // mention of an unrelated person sharing the same raw Slack id to this
        // owner (audit F2). Scope to channels belonging to currentUserID's own
        // account; a bare, non-namespaced currentUserID falls back to matching
        // any channel, unchanged from before.
        let accountPrefix = SlackAccountID.split(currentUserID).map { "\($0.accountID):" } ?? ""

        // Argument order is Go's channelStatsArgs: the owner twice, the MATCH
        // term (prefilter form only), the account prefix, the two patterns.
        if try mentionPrefilterOK(db, rawUserID: rawUserID) {
            return try ChannelStat.fetchAll(db, sql: sqlPrefilter, arguments: [
                currentUserID, currentUserID, mentionMatchTerm(rawUserID), accountPrefix, strictPattern, pipePattern
            ])
        }
        return try ChannelStat.fetchAll(db, sql: sqlFallback, arguments: [
            currentUserID, currentUserID, accountPrefix, strictPattern, pipePattern
        ])
    }

    /// Go's `mentionPrefilterOK`: the mention count may read `messages_fts` as
    /// its candidate set when the raw id is one token and the search index is
    /// not pending (`MessagesSearchState.pending`). A database without
    /// `messages_fts` at all takes the fallback too. That last gate is
    /// Swift's alone: Go reaches the database only through `db.Open`, which
    /// applies every migration, so `messages_fts` (migration 1) always exists
    /// there; the Desktop never migrates and can read a file, or a test
    /// fixture, that lacks the table, where the prefilter's MATCH would throw
    /// and zero the badge instead of counting through the fallback.
    static func mentionPrefilterOK(_ db: Database, rawUserID: String) throws -> Bool {
        guard rawIDIsToken(rawUserID) else { return false }
        return try !MessagesSearchState.pending(db) && db.tableExists("messages_fts")
    }

    /// Go's `rawIDIsToken`: one unicode61 token (`[A-Za-z0-9]+`), so every
    /// `<@rawID>` / `<@rawID|` message holds it as a token.
    static func rawIDIsToken(_ rawID: String) -> Bool {
        !rawID.isEmpty && rawID.unicodeScalars.allSatisfy {
            ("a"..."z").contains($0) || ("A"..."Z").contains($0) || ("0"..."9").contains($0)
        }
    }

    /// Go's `mentionMatchTerm`: the `messages_fts` query for rawID as one
    /// token of the text column, quoted as an FTS5 string. Built from the id
    /// only, never from user text.
    static func mentionMatchTerm(_ rawID: String) -> String {
        "text:\"" + rawID.replacingOccurrences(of: "\"", with: "\"\"") + "\""
    }

    /// `fetchAll`'s query with the mention count over the search-index
    /// candidates. Its text lives once more in
    /// `internal/db/testdata/channel_stats_desktop.sql`, which the cache bench
    /// runs; `testFetchAllSQLMatchesSharedFiles` keeps the two equal.
    static let sqlPrefilter = statsSQL(mentions: """
            SELECT m.channel_id, COUNT(*) AS mention_count, MAX(m.ts_unix) AS last_mention
            FROM messages_fts
            JOIN messages m ON m.rowid = messages_fts.rowid
            WHERE messages_fts MATCH ?
                AND m.is_deleted = 0 AND m.channel_id LIKE ? || '%' AND (m.text LIKE ? OR m.text LIKE ?)
            GROUP BY m.channel_id
        """)

    /// `fetchAll`'s query with the mention count over every live message,
    /// while the search index is pending or the raw id is no token
    /// (`internal/db/testdata/channel_stats_desktop_fallback.sql`).
    static let sqlFallback = statsSQL(mentions: """
            SELECT m.channel_id, COUNT(*) AS mention_count, MAX(m.ts_unix) AS last_mention
            FROM messages m
            WHERE m.is_deleted = 0 AND m.channel_id LIKE ? || '%' AND (m.text LIKE ? OR m.text LIKE ?)
            GROUP BY m.channel_id
        """)

    /// The latest time over `ts`, `messages.ts_unix`'s generated-column
    /// expression verbatim (Go's `tsUnixExpr`): reading the generated column
    /// itself would read the table row, while this is covered by
    /// `idx_messages_channel_user_live`, which holds `ts`.
    private static let tsUnixExpr =
        "CASE WHEN INSTR(ts, '.') > 0 THEN CAST(SUBSTR(ts, 1, INSTR(ts, '.') - 1) AS REAL) ELSE CAST(ts AS REAL) END"

    /// Go's `channelStatsSQL` plus the digest columns. Counts and times come
    /// from `idx_messages_channel_user_live` alone (partial on
    /// `is_deleted = 0`, so the inner WHERE keeps that term literally): one
    /// aggregate per (channel, author), `users` joined once per pair, folded
    /// per channel. Mentions are a separate subquery (`mentions`), today's
    /// exact tests in either form. The `ds` and `pending` digest subqueries
    /// are unchanged.
    private static func statsSQL(mentions: String) -> String {
        """
            SELECT
                c.id,
                c.name,
                c.type,
                c.is_archived,
                c.is_member,
                c.num_members,
                COALESCE(ms.total_msgs, 0) AS total_messages,
                COALESCE(ms.user_msgs, 0) AS user_messages,
                COALESCE(ms.bot_msgs, 0) AS bot_messages,
                CASE WHEN COALESCE(ms.total_msgs, 0) > 0
                    THEN CAST(COALESCE(ms.bot_msgs, 0) AS REAL) / ms.total_msgs
                    ELSE 0.0
                END AS bot_ratio,
                COALESCE(mn.mention_count, 0) AS mention_count,
                COALESCE(ms.last_activity, 0) AS last_activity,
                COALESCE(ms.last_user_activity, 0) AS last_user_activity,
                COALESCE(mn.last_mention, 0) AS last_mention,
                COALESCE(cs.is_muted_for_llm, 0) AS is_muted_for_llm,
                COALESCE(CAST(strftime('%s', NULLIF(cs.muted_at, '')) AS REAL), 0) AS muted_at,
                COALESCE(cs.is_favorite, 0) AS is_favorite,
                CASE WHEN w.entity_id IS NOT NULL THEN 1 ELSE 0 END AS is_watched,
                COALESCE(cs.sync_excluded, 0) AS is_sync_excluded,
                cs.catchup_from AS catchup_from,
                COALESCE(ds.digest_count, 0) AS digest_count,
                ds.last_digest_at,
                COALESCE(pending.messages_since_digest, 0) AS messages_since_digest
            FROM channels c
            LEFT JOIN (
                SELECT
                    p.channel_id,
                    SUM(p.n) AS total_msgs,
                    SUM(CASE WHEN p.user_id = ? THEN p.n ELSE 0 END) AS user_msgs,
                    SUM(CASE WHEN p.user_id = '' OR COALESCE(u.is_bot_override, u.is_bot) = 1 THEN p.n ELSE 0 END) AS bot_msgs,
                    MAX(p.last) AS last_activity,
                    MAX(CASE WHEN p.user_id = ? THEN p.last END) AS last_user_activity
                FROM (
                    SELECT channel_id, user_id, COUNT(*) AS n, MAX(\(tsUnixExpr)) AS last
                    FROM messages
                    WHERE is_deleted = 0
                    GROUP BY channel_id, user_id
                ) p
                LEFT JOIN users u ON u.id = p.user_id
                GROUP BY p.channel_id
            ) ms ON ms.channel_id = c.id
            LEFT JOIN (
            \(mentions)
            ) mn ON mn.channel_id = c.id
            LEFT JOIN channel_settings cs ON cs.channel_id = c.id
            LEFT JOIN watch_list w ON w.entity_type = 'channel' AND w.entity_id = c.id
            LEFT JOIN (
                SELECT
                    channel_id,
                    COUNT(*) AS digest_count,
                    MAX(created_at) AS last_digest_at
                FROM digests
                WHERE type = 'channel'
                GROUP BY channel_id
            ) ds ON ds.channel_id = c.id
            LEFT JOIN (
                SELECT
                    m.channel_id,
                    COUNT(*) AS messages_since_digest
                FROM messages m
                JOIN (
                    SELECT channel_id, MAX(period_to) AS last_period_to
                    FROM digests WHERE type = 'channel'
                    GROUP BY channel_id
                ) ld ON ld.channel_id = m.channel_id
                WHERE m.is_deleted = 0 AND m.ts_unix > ld.last_period_to
                GROUP BY m.channel_id
            ) pending ON pending.channel_id = c.id
            ORDER BY COALESCE(ms.total_msgs, 0) DESC, c.name
            """
    }

    /// Compute recommendations matching Go `ComputeRecommendations` thresholds exactly
    /// (pinned by `internal/db/testdata/channel_recommendation_cases.json`).
    static func computeRecommendations(
        from stats: [ChannelStat], signals: [String: ChannelValueSignals] = [:], now date: Date = Date()
    ) -> [ChannelRecommendation] {
        let now = date.timeIntervalSince1970
        let thirtyDaysAgo = now - 30 * 24 * 3600

        var recs: [ChannelRecommendation] = []

        for s in stats {
            // A channel that is not synced is already as quiet as it gets.
            if s.isSyncExcluded { continue }
            let vs = signals[s.id]

            // Stop syncing comes first: a >= 90% bot channel with no value
            // signals is offered it directly, never Mute first (Stop syncing
            // mutes it too; owner, ask #1359).
            if let reason = excludeReason(s, signals: vs, now: now) {
                recs.append(ChannelRecommendation(channelID: s.id, channelName: s.name, action: .exclude, reason: reason))
                continue
            }

            // Mute: total>=50 AND userMsgs==0 AND mentions==0; OR botRatio>=0.70
            // Skip if already favorite or already muted
            // Blocked by pending inbox or active tasks
            if !s.isFavorite && !s.isMutedForLLM {
                if (s.totalMessages >= 50 && s.userMessages == 0 && s.mentionCount == 0)
                    || s.botRatio >= 0.70 {
                    if (vs?.pendingInboxCount ?? 0) > 0 || (vs?.taskCount ?? 0) > 0 {
                        // Value signals block mute — fall through
                    } else {
                        var reason = s.botRatio >= 0.70
                            ? "\(Int(s.botRatio * 100))% bot messages"
                            : "high volume with no participation"
                        if (vs?.decisionCount ?? 0) == 0 && !signals.isEmpty {
                            reason += " (no value signals)"
                        }
                        recs.append(ChannelRecommendation(
                            channelID: s.id,
                            channelName: s.name,
                            action: .mute,
                            reason: reason
                        ))
                        continue
                    }
                }
            }

            // Leave: userMsgs==0 OR lastUserActivity 30+ days ago
            // AND not favorite, not watched, not already muted, not DM, is member
            // Blocked by pending inbox, active tasks, active tracks, or >=3 decisions
            if !s.isFavorite && !s.isWatched && !s.isMutedForLLM
                && s.type != "dm" && s.type != "group_dm" && s.isMember {
                if s.userMessages == 0
                    || (s.lastUserActivity > 0 && s.lastUserActivity < thirtyDaysAgo) {
                    if (vs?.pendingInboxCount ?? 0) > 0 || (vs?.taskCount ?? 0) > 0
                        || (vs?.activeTrackCount ?? 0) > 0 || (vs?.decisionCount ?? 0) >= 3 {
                        // Value signals block leave — fall through
                    } else {
                        let reason = (s.lastUserActivity > 0 && s.lastUserActivity < thirtyDaysAgo)
                            ? "inactive for 30+ days"
                            : "no messages from you"
                        recs.append(ChannelRecommendation(
                            channelID: s.id,
                            channelName: s.name,
                            action: .leave,
                            reason: reason
                        ))
                        continue
                    }
                }
            }

            // Favorite: userMsgs>=10 AND mentions>=3; OR isWatched AND not favorite
            // NEW: decisions>=5 OR active tracks>=2
            // Skip if already favorite
            if !s.isFavorite {
                if (s.userMessages >= 10 && s.mentionCount >= 3)
                    || (s.isWatched && !s.isFavorite) {
                    let reason = s.isWatched ? "watched channel" : "high engagement"
                    recs.append(ChannelRecommendation(
                        channelID: s.id,
                        channelName: s.name,
                        action: .favorite,
                        reason: reason
                    ))
                } else if (vs?.decisionCount ?? 0) >= 5 || (vs?.activeTrackCount ?? 0) >= 2 {
                    let reason = "high-value channel (\(vs?.decisionCount ?? 0) decisions, \(vs?.activeTrackCount ?? 0) active tracks)"
                    recs.append(ChannelRecommendation(
                        channelID: s.id,
                        channelName: s.name,
                        action: .favorite,
                        reason: reason
                    ))
                }
            }
        }

        return recs
    }

    /// The Stop syncing rule, Go's `excludeReason`: muted for AI 30+ days
    /// with no message from the owner and no mention of them since, or
    /// >= 90% bot messages and no value signals. Never for a favorite, a
    /// watched channel, a DM or a channel still catching up.
    private static func excludeReason(_ s: ChannelStat, signals vs: ChannelValueSignals?, now: TimeInterval) -> String? {
        if s.isFavorite || s.isWatched || s.catchupFrom != nil || s.type == "dm" || s.type == "group_dm" {
            return nil
        }
        if s.isMutedForLLM && s.mutedAt > 0 && s.mutedAt <= now - 30 * 24 * 3600
            && s.lastUserActivity < s.mutedAt && s.lastMention < s.mutedAt {
            return ChannelStatsPresentation.reasonMuted
        }
        let noSignals = (vs?.decisionCount ?? 0) == 0 && (vs?.activeTrackCount ?? 0) == 0
            && (vs?.taskCount ?? 0) == 0 && (vs?.pendingInboxCount ?? 0) == 0
        if s.totalMessages > 0 && s.botRatio >= 0.90 && noSignals {
            return ChannelStatsPresentation.reasonBots(Int(s.botRatio * 100))
        }
        return nil
    }

    /// Fetch value signals (decisions, tracks, tasks, inbox) per channel.
    /// Mirrors Go `GetChannelValueSignals` — only channels with non-zero signals are returned.
    /// Project targets (`project_id` set) live only on their board (PROJ-01) and never count.
    static func fetchValueSignals(_ db: Database) throws -> [String: ChannelValueSignals] {
        let cutoff = Date().timeIntervalSince1970 - 30 * 86400
        let sql = """
            WITH decision_counts AS (
                SELECT d.channel_id, COUNT(*) AS cnt
                FROM digest_topics dt
                JOIN digests d ON d.id = dt.digest_id
                WHERE d.type = 'channel'
                  AND d.channel_id != ''
                  AND dt.decisions != '[]' AND dt.decisions != ''
                  AND d.period_to >= ?
                GROUP BY d.channel_id
            ),
            track_channels AS (
                SELECT je.value AS channel_id, COUNT(DISTINCT t.id) AS cnt
                FROM tracks t, json_each(t.channel_ids) je
                GROUP BY je.value
            ),
            task_via_digest AS (
                SELECT d.channel_id, COUNT(*) AS cnt
                FROM targets t
                JOIN digests d ON t.source_type = 'digest' AND t.source_id = CAST(d.id AS TEXT)
                WHERE t.status IN ('todo','in_progress','blocked') AND t.project_id IS NULL
                  AND d.channel_id != ''
                GROUP BY d.channel_id
            ),
            task_via_inbox AS (
                SELECT i.channel_id, COUNT(*) AS cnt
                FROM targets t
                JOIN inbox_items i ON t.source_type = 'inbox' AND t.source_id = CAST(i.id AS TEXT)
                WHERE t.status IN ('todo','in_progress','blocked') AND t.project_id IS NULL
                GROUP BY i.channel_id
            ),
            task_counts AS (
                SELECT channel_id, SUM(cnt) AS cnt
                FROM (SELECT * FROM task_via_digest UNION ALL SELECT * FROM task_via_inbox)
                GROUP BY channel_id
            ),
            inbox_counts AS (
                SELECT channel_id, COUNT(*) AS cnt
                FROM inbox_items WHERE status = 'pending'
                GROUP BY channel_id
            )
            SELECT c.id AS channel_id,
                COALESCE(dc.cnt, 0) AS decision_count,
                COALESCE(tc.cnt, 0) AS active_track_count,
                COALESCE(tk.cnt, 0) AS task_count,
                COALESCE(ic.cnt, 0) AS pending_inbox_count
            FROM channels c
            LEFT JOIN decision_counts dc ON dc.channel_id = c.id
            LEFT JOIN track_channels tc ON tc.channel_id = c.id
            LEFT JOIN task_counts tk ON tk.channel_id = c.id
            LEFT JOIN inbox_counts ic ON ic.channel_id = c.id
            WHERE COALESCE(dc.cnt, 0) + COALESCE(tc.cnt, 0) + COALESCE(tk.cnt, 0) + COALESCE(ic.cnt, 0) > 0
            """

        // Check if digest_topics table exists (may not in older DBs)
        guard try db.tableExists("digest_topics") else {
            // Fall back: only tracks, tasks, inbox (no decisions)
            let fallbackSQL = """
                WITH track_channels AS (
                    SELECT je.value AS channel_id, COUNT(DISTINCT t.id) AS cnt
                    FROM tracks t, json_each(t.channel_ids) je
                    GROUP BY je.value
                ),
                task_via_digest AS (
                    SELECT d.channel_id, COUNT(*) AS cnt
                    FROM targets t
                    JOIN digests d ON t.source_type = 'digest' AND t.source_id = CAST(d.id AS TEXT)
                    WHERE t.status IN ('todo','in_progress','blocked') AND t.project_id IS NULL
                      AND d.channel_id != ''
                    GROUP BY d.channel_id
                ),
                task_via_inbox AS (
                    SELECT i.channel_id, COUNT(*) AS cnt
                    FROM targets t
                    JOIN inbox_items i ON t.source_type = 'inbox' AND t.source_id = CAST(i.id AS TEXT)
                    WHERE t.status IN ('todo','in_progress','blocked') AND t.project_id IS NULL
                    GROUP BY i.channel_id
                ),
                task_counts AS (
                    SELECT channel_id, SUM(cnt) AS cnt
                    FROM (SELECT * FROM task_via_digest UNION ALL SELECT * FROM task_via_inbox)
                    GROUP BY channel_id
                ),
                inbox_counts AS (
                    SELECT channel_id, COUNT(*) AS cnt
                    FROM inbox_items WHERE status = 'pending'
                    GROUP BY channel_id
                )
                SELECT c.id AS channel_id,
                    0 AS decision_count,
                    COALESCE(tc.cnt, 0) AS active_track_count,
                    COALESCE(tk.cnt, 0) AS task_count,
                    COALESCE(ic.cnt, 0) AS pending_inbox_count
                FROM channels c
                LEFT JOIN track_channels tc ON tc.channel_id = c.id
                LEFT JOIN task_counts tk ON tk.channel_id = c.id
                LEFT JOIN inbox_counts ic ON ic.channel_id = c.id
                WHERE COALESCE(tc.cnt, 0) + COALESCE(tk.cnt, 0) + COALESCE(ic.cnt, 0) > 0
                """
            let rows = try ChannelValueSignals.fetchAll(db, sql: fallbackSQL)
            var result: [String: ChannelValueSignals] = [:]
            for row in rows { result[row.channelID] = row }
            return result
        }

        let rows = try ChannelValueSignals.fetchAll(db, sql: sql, arguments: [cutoff])
        var result: [String: ChannelValueSignals] = [:]
        for row in rows { result[row.channelID] = row }
        return result
    }

    /// The owner's Slack user id (`OwnerQueries.resolve`), nil without one —
    /// channel stats match it against `messages.user_id`, so a Google- or
    /// Jira-keyed owner id would never match anything.
    static func fetchCurrentUserID(_ db: Database) throws -> String? {
        let slackUserID = try OwnerQueries.resolve(db).slackUserID
        return slackUserID.isEmpty ? nil : slackUserID
    }

    /// Set mute_for_llm for a channel (upsert into channel_settings). The twin
    /// of Go's `SetMuteForLLM`: muted_at is set when the mute turns on (kept
    /// when it already was) and cleared when it turns off, the mute becomes
    /// the user's own (muted_by_exclusion = 0), so Sync again never lifts it,
    /// and updated_at is the write's time. Pinned by
    /// `internal/db/testdata/channel_mute_cases.json`.
    static func toggleMuteForLLM(_ db: Database, channelID: String, muted: Bool) throws {
        try db.execute(sql: """
            INSERT INTO channel_settings (channel_id, is_muted_for_llm, is_favorite, muted_at, updated_at)
            VALUES (?, ?, 0, CASE WHEN ? = 1 THEN strftime('%Y-%m-%dT%H:%M:%SZ', 'now') ELSE '' END,
                strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
            ON CONFLICT(channel_id) DO UPDATE SET
                is_muted_for_llm = excluded.is_muted_for_llm,
                muted_at = CASE
                    WHEN excluded.is_muted_for_llm = 0 THEN ''
                    WHEN channel_settings.is_muted_for_llm = 1 THEN channel_settings.muted_at
                    ELSE excluded.muted_at END,
                muted_by_exclusion = 0,
                updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
            """, arguments: [channelID, muted ? 1 : 0, muted ? 1 : 0])
    }

    /// Toggle favorite setting for a channel (upsert into channel_settings).
    static func toggleFavorite(_ db: Database, channelID: String, favorite: Bool) throws {
        try db.execute(sql: """
            INSERT INTO channel_settings (channel_id, is_muted_for_llm, is_favorite)
            VALUES (?, 0, ?)
            ON CONFLICT(channel_id) DO UPDATE SET is_favorite = excluded.is_favorite
            """, arguments: [channelID, favorite ? 1 : 0])
    }
}
