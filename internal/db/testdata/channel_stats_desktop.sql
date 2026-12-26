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
        SELECT channel_id, user_id, COUNT(*) AS n, MAX(CASE WHEN INSTR(ts, '.') > 0 THEN CAST(SUBSTR(ts, 1, INSTR(ts, '.') - 1) AS REAL) ELSE CAST(ts AS REAL) END) AS last
        FROM messages
        WHERE is_deleted = 0
        GROUP BY channel_id, user_id
    ) p
    LEFT JOIN users u ON u.id = p.user_id
    GROUP BY p.channel_id
) ms ON ms.channel_id = c.id
LEFT JOIN (
    SELECT m.channel_id, COUNT(*) AS mention_count, MAX(m.ts_unix) AS last_mention
    FROM messages_fts
    JOIN messages m ON m.rowid = messages_fts.rowid
    WHERE messages_fts MATCH ?
        AND m.is_deleted = 0 AND m.channel_id LIKE ? || '%' AND (m.text LIKE ? OR m.text LIKE ?)
    GROUP BY m.channel_id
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
