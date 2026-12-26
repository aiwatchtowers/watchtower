import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// `ChannelStatsQueries.fetchAll` on the live covering index and the search
/// index (#1286): the same rows as the full scan it replaced, the Go twin's
/// shared fixture, the fallback while the search index is pending, the plan,
/// and the SQL files the cache bench runs.
final class ChannelStatsRewriteTests: XCTestCase {

    /// The pre-#1286 `fetchAll` query, verbatim — the reference.
    private static let referenceSQL = """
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
            COALESCE(ms.mention_count, 0) AS mention_count,
            COALESCE(ms.last_activity, 0) AS last_activity,
            COALESCE(ms.last_user_activity, 0) AS last_user_activity,
            COALESCE(ms.last_mention, 0) AS last_mention,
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
                m.channel_id,
                COUNT(*) AS total_msgs,
                SUM(CASE WHEN m.user_id = ? THEN 1 ELSE 0 END) AS user_msgs,
                SUM(CASE WHEN m.user_id = '' OR COALESCE(u.is_bot_override, u.is_bot) = 1 THEN 1 ELSE 0 END) AS bot_msgs,
                SUM(CASE WHEN m.channel_id LIKE ? || '%' AND (m.text LIKE ? OR m.text LIKE ?) THEN 1 ELSE 0 END) AS mention_count,
                MAX(m.ts_unix) AS last_activity,
                MAX(CASE WHEN m.user_id = ? THEN m.ts_unix END) AS last_user_activity,
                MAX(CASE WHEN m.channel_id LIKE ? || '%' AND (m.text LIKE ? OR m.text LIKE ?) THEN m.ts_unix END) AS last_mention
            FROM messages m
            LEFT JOIN users u ON u.id = m.user_id
            WHERE m.is_deleted = 0
            GROUP BY m.channel_id
        ) ms ON ms.channel_id = c.id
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

    private static let repoRoot = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerDesktop
        .deletingLastPathComponent() // repo root

    // MARK: - Fixture (internal/db/testdata/channel_stats_cases.json)

    private struct Fixture: Decodable {
        struct User: Decodable {
            let id: String
            let isBot: Int
            let isBotOverride: Int?
            enum CodingKeys: String, CodingKey { case id, isBot = "is_bot", isBotOverride = "is_bot_override" }
        }
        struct Channel: Decodable { let id, name, type: String }
        struct Message: Decodable {
            let channelID, ts: String
            let userID: String?
            let text: String
            let isDeleted: Int
            enum CodingKeys: String, CodingKey {
                case channelID = "channel_id", ts, userID = "user_id", text, isDeleted = "is_deleted"
            }
        }
        struct Want: Decodable, Equatable {
            let channelID: String
            let totalMessages, userMessages, botMessages, mentionCount: Int
            let lastActivity, lastUserActivity, lastMention: Double
            enum CodingKeys: String, CodingKey {
                case channelID = "channel_id", totalMessages = "total_messages", userMessages = "user_messages"
                case botMessages = "bot_messages", mentionCount = "mention_count", lastActivity = "last_activity"
                case lastUserActivity = "last_user_activity", lastMention = "last_mention"
            }
        }
        let owner: String
        let users: [User]
        let channels: [Channel]
        let messages: [Message]
        let updates: [Message]
        let want: [Want]
    }

    private static func loadFixture() throws -> Fixture {
        let url = repoRoot.appendingPathComponent("internal/db/testdata/channel_stats_cases.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
    }

    /// The fixture's database, as Go's `channelStatsFixture.seed` writes it:
    /// messages in order, then the updates in order, so the search-index
    /// triggers run on edits, tombstones and heals. Digests make the `ds`
    /// and `pending` subqueries return rows too.
    private static func seededDB() throws -> (DatabaseQueue, Fixture) {
        let fixture = try loadFixture()
        let db = try TestDatabase.create()
        try db.write { db in
            for u in fixture.users {
                try db.execute(sql: "INSERT INTO users (id, name, is_bot, is_bot_override) VALUES (?, ?, ?, ?)",
                               arguments: [u.id, u.id, u.isBot, u.isBotOverride])
            }
            for c in fixture.channels {
                try db.execute(sql: "INSERT INTO channels (id, name, type) VALUES (?, ?, ?)", arguments: [c.id, c.name, c.type])
            }
            for m in fixture.messages {
                try db.execute(sql: "INSERT INTO messages (channel_id, ts, user_id, text, is_deleted) VALUES (?, ?, ?, ?, ?)",
                               arguments: [m.channelID, m.ts, m.userID ?? "", m.text, m.isDeleted])
            }
            for u in fixture.updates {
                try db.execute(sql: "UPDATE messages SET text = ?, is_deleted = ? WHERE channel_id = ? AND ts = ?",
                               arguments: [u.text, u.isDeleted, u.channelID, u.ts])
                XCTAssertEqual(db.changesCount, 1, "update \(u.channelID)/\(u.ts)")
            }
            for (channel, periodTo) in [("1:C01", 1_701_000_000.0), ("1:C02", 1_702_500_000.0), ("2:C21", 1_700_500_000.0)] {
                try TestDatabase.insertDigest(db, channelID: channel, periodFrom: periodTo - 86400, periodTo: periodTo,
                                              createdAt: "2026-01-01T00:00:00Z")
            }
        }
        return (db, fixture)
    }

    /// Every column of a row, so two runs compare in full.
    private static func describe(_ s: ChannelStat) -> String {
        [s.id, s.name, s.type, "\(s.isArchived)", "\(s.isMember)", "\(s.numMembers)",
         "\(s.totalMessages)", "\(s.userMessages)", "\(s.botMessages)", "\(s.botRatio)", "\(s.mentionCount)",
         "\(s.lastActivity)", "\(s.lastUserActivity)", "\(s.lastMention)", "\(s.isMutedForLLM)", "\(s.mutedAt)",
         "\(s.isFavorite)", "\(s.isWatched)", "\(s.isSyncExcluded)", "\(String(describing: s.catchupFrom))",
         "\(s.digestCount)", "\(String(describing: s.lastDigestAt))", "\(s.messagesSinceDigest)"].joined(separator: " ")
    }

    /// The reference query with its own (pre-#1286) bindings.
    private static func reference(_ db: Database, owner: String) throws -> [String] {
        let raw = SlackAccountID.raw(owner)
        let prefix = SlackAccountID.split(owner).map { "\($0.accountID):" } ?? ""
        let strict = "%<@\(raw)>%", pipe = "%<@\(raw)|%"
        let rows = try ChannelStat.fetchAll(db, sql: referenceSQL, arguments: [
            owner, prefix, strict, pipe, owner, prefix, strict, pipe
        ])
        return rows.map(describe)
    }

    /// fetchAll equals the reference row for row, order included.
    private func assertMatchesReference(
        _ db: DatabaseQueue,
        owner: String,
        file: StaticString = #filePath,
        line: UInt = #line
    ) throws -> [ChannelStat] {
        let (got, want) = try db.read { db in
            (try ChannelStatsQueries.fetchAll(db, currentUserID: owner), try Self.reference(db, owner: owner))
        }
        XCTAssertEqual(got.map(Self.describe), want, file: file, line: line)
        return got
    }

    private static func mentions(_ rows: [ChannelStat]) -> Int { rows.reduce(0) { $0 + $1.mentionCount } }

    // MARK: - Equivalence

    func testFetchAllRewriteEqualsReference() throws {
        let (db, fixture) = try Self.seededDB()
        XCTAssertTrue(try db.read { try ChannelStatsQueries.mentionPrefilterOK($0, rawUserID: "U0OWNER") })
        let got = try assertMatchesReference(db, owner: fixture.owner)

        // The fixture exercises what it claims to.
        XCTAssertEqual(got.count, fixture.channels.count)
        XCTAssertGreaterThan(Self.mentions(got), 0)
        XCTAssertGreaterThan(got.reduce(0) { $0 + $1.botMessages }, 0)
        XCTAssertGreaterThan(got.reduce(0) { $0 + $1.userMessages }, 0)
        XCTAssertGreaterThan(got.reduce(0) { $0 + $1.messagesSinceDigest }, 0)
        XCTAssertTrue(got.contains { $0.digestCount > 0 })

        // A bare owner id (no account) is unscoped, as before.
        _ = try assertMatchesReference(db, owner: "U0OWNER")
    }

    /// The dual-path pin: the rows Go's `GetChannelStats` returns on the
    /// shared fixture (`TestChannelStatsCases_Golden`).
    func testFetchAllMatchesGoFixture() throws {
        let (db, fixture) = try Self.seededDB()
        XCTAssertFalse(fixture.want.isEmpty)
        let got = try db.read { try ChannelStatsQueries.fetchAll($0, currentUserID: fixture.owner) }
            .map {
                Fixture.Want(channelID: $0.id, totalMessages: $0.totalMessages, userMessages: $0.userMessages,
                             botMessages: $0.botMessages, mentionCount: $0.mentionCount, lastActivity: $0.lastActivity,
                             lastUserActivity: $0.lastUserActivity, lastMention: $0.lastMention)
            }
            .sorted { $0.channelID < $1.channelID }
        XCTAssertEqual(got, fixture.want)
    }

    // MARK: - Fallback

    func testFetchAllFallsBackWhenFTSPending() throws {
        let (db, fixture) = try Self.seededDB()
        try db.write { db in
            try db.execute(sql: "INSERT INTO db_maintenance (key, value) VALUES ('fts_rebuild_pending', '1')")
            try db.execute(sql: "DELETE FROM messages_fts")
        }
        XCTAssertFalse(try db.read { try ChannelStatsQueries.mentionPrefilterOK($0, rawUserID: "U0OWNER") })
        let got = try assertMatchesReference(db, owner: fixture.owner)
        try assertPrefilterWouldMiss(db, owner: fixture.owner, want: got)
    }

    func testFetchAllFallsBackWhenLegacyTablePresent() throws {
        let (db, fixture) = try Self.seededDB()
        // The fill is not finished: the legacy table is still there and the
        // index holds only part of the rows.
        try db.write { db in
            try db.execute(sql: "CREATE TABLE messages_fts_legacy (x)")
            try db.execute(sql: "DELETE FROM messages_fts WHERE rowid % 2 = 0")
        }
        XCTAssertFalse(try db.read { try ChannelStatsQueries.mentionPrefilterOK($0, rawUserID: "U0OWNER") })
        let got = try assertMatchesReference(db, owner: fixture.owner)
        try assertPrefilterWouldMiss(db, owner: fixture.owner, want: got)
    }

    /// A database without `messages_fts` at all (nothing pending) takes the
    /// fallback, with the same rows as the reference.
    func testFetchAllFallsBackWhenFTSMissing() throws {
        let (db, fixture) = try Self.seededDB()
        try db.write { db in
            try db.execute(sql: "DROP TABLE messages_fts")
        }
        XCTAssertFalse(try db.read { try MessagesSearchState.pending($0) })
        XCTAssertFalse(try db.read { try ChannelStatsQueries.mentionPrefilterOK($0, rawUserID: "U0OWNER") })
        let got = try assertMatchesReference(db, owner: fixture.owner)
        XCTAssertGreaterThan(Self.mentions(got), 0)
    }

    /// The fallback matters: the prefilter form over the incomplete index
    /// counts fewer mentions than the reference.
    private func assertPrefilterWouldMiss(_ db: DatabaseQueue, owner: String, want: [ChannelStat]) throws {
        let raw = SlackAccountID.raw(owner)
        let prefix = SlackAccountID.split(owner).map { "\($0.accountID):" } ?? ""
        let rows = try db.read { db in
            try ChannelStat.fetchAll(db, sql: ChannelStatsQueries.sqlPrefilter, arguments: [
                owner, owner, ChannelStatsQueries.mentionMatchTerm(raw), prefix, "%<@\(raw)>%", "%<@\(raw)|%"
            ])
        }
        XCTAssertLessThan(Self.mentions(rows), Self.mentions(want), "the prefilter over the incomplete index misses mentions")
    }

    func testFetchAllFallsBackForNonAlnumID() throws {
        let db = try TestDatabase.create()
        try db.write { db in
            try TestDatabase.insertChannel(db, id: "1:C1", name: "general")
            for (i, text) in ["hey <@U0.OWNER> look", "cc <@U0.OWNER|me>", "<@U0> not me", "plain"].enumerated() {
                try TestDatabase.insertMessage(db, channelID: "1:C1", ts: String(format: "1700000000.%06d", i), userID: "1:U2", text: text)
            }
        }
        XCTAssertFalse(ChannelStatsQueries.rawIDIsToken("U0.OWNER"))
        XCTAssertFalse(try db.read { try ChannelStatsQueries.mentionPrefilterOK($0, rawUserID: "U0.OWNER") })
        XCTAssertFalse(try db.read { try ChannelStatsQueries.mentionPrefilterOK($0, rawUserID: "") })
        let got = try assertMatchesReference(db, owner: "1:U0.OWNER")
        XCTAssertEqual(got.map(\.mentionCount), [2])
    }

    /// Go's `TestRawIDIsToken`, case for case.
    func testRawIDIsTokenAndMatchTerm() {
        let cases: [String: Bool] = [
            "U0OWNER": true, "u0owner": true, "123": true,
            "": false, "U0.OWNER": false, "U0 OWNER": false, "U0\"X": false, "Ü0": false, "U0_X": false
        ]
        for (id, want) in cases {
            XCTAssertEqual(ChannelStatsQueries.rawIDIsToken(id), want, id)
        }
        XCTAssertEqual(ChannelStatsQueries.mentionMatchTerm("U0OWNER"), "text:\"U0OWNER\"")
    }

    // MARK: - Times

    /// Go's `TestGetChannelStats_OddTimestamps`: ts strings of different digit
    /// lengths, with and without a fraction, where text order differs from
    /// numeric order; the latest times equal MAX(ts_unix).
    func testFetchAllOddTimestamps() throws {
        let owner = "1:U0OWNER"
        let db = try TestDatabase.create()
        try db.write { db in
            try TestDatabase.insertChannel(db, id: "1:C1", name: "odd")
            try TestDatabase.insertChannel(db, id: "1:C2", name: "odd-2")
            for (ch, ts, user, text) in [
                ("1:C1", "999.999999", owner, "<@U0OWNER> nine"),
                ("1:C1", "1000", owner, "plain"),
                ("1:C1", "100.5", "1:U2", "<@U0OWNER|me> early"),
                ("1:C1", "99", "1:U2", "plain"),
                ("1:C2", "5", owner, "<@U0OWNER>"),
                ("1:C2", "10.000001", owner, "plain"),
                ("1:C2", "9.9", "1:U2", "<@U0OWNER> nine"),
                ("1:C2", "0010.2", "1:U2", "plain")
            ] {
                try TestDatabase.insertMessage(db, channelID: ch, ts: ts, userID: user, text: text)
            }
        }
        let got = try assertMatchesReference(db, owner: owner)
        let byID = Dictionary(uniqueKeysWithValues: got.map { ($0.id, $0) })
        let c1 = try XCTUnwrap(byID["1:C1"]), c2 = try XCTUnwrap(byID["1:C2"])
        XCTAssertEqual([c1.lastActivity, c1.lastUserActivity, c1.lastMention], [1000, 1000, 999])
        XCTAssertEqual([c2.lastActivity, c2.lastUserActivity, c2.lastMention], [10, 10, 9])
    }

    // MARK: - Plan

    /// Counts from the partial covering index, mentions from messages_fts then
    /// messages by rowid, the `pending` digest subquery a seek on
    /// idx_messages_channel_ts_unix: never a scan of the messages table.
    func testFetchAllUsesCoveringIndex() throws {
        let (db, fixture) = try Self.seededDB()
        let details = try db.read { db in
            let rows = try Row.fetchAll(db, sql: "EXPLAIN QUERY PLAN " + ChannelStatsQueries.sqlPrefilter, arguments: [
                fixture.owner, fixture.owner, ChannelStatsQueries.mentionMatchTerm("U0OWNER"), "1:",
                "%<@U0OWNER>%", "%<@U0OWNER|%"
            ])
            return rows.map { $0["detail"] as String }
        }
        let plan = details.joined(separator: "\n")
        XCTAssertTrue(details.contains("SCAN messages USING COVERING INDEX idx_messages_channel_user_live"), plan)
        XCTAssertTrue(details.contains { $0.range(of: #"^SCAN messages_fts VIRTUAL TABLE INDEX \d+:M"#, options: .regularExpression) != nil }, plan)
        XCTAssertTrue(details.contains { $0.hasPrefix("SEARCH m USING INTEGER PRIMARY KEY") }, plan)
        XCTAssertTrue(details.contains { $0.hasPrefix("SEARCH m USING INDEX idx_messages_channel_ts_unix") }, plan)
        for line in details where line.hasPrefix("SCAN m") && !line.hasPrefix("SCAN messages_fts")
            && line != "SCAN messages USING COVERING INDEX idx_messages_channel_user_live" {
            XCTFail("the plan scans the messages table: \(line)\n\(plan)")
        }
    }

    // MARK: - The SQL the cache bench runs

    /// `sqlPrefilter` and `sqlFallback` are `channel_stats_desktop.sql` and
    /// `channel_stats_desktop_fallback.sql` byte for byte (plus the file's
    /// final newline), which the Go cache bench embeds and runs.
    /// `WT_CHANNEL_STATS_SQL_UPDATE=1` rewrites the files from the app.
    func testFetchAllSQLMatchesSharedFiles() throws {
        let update = ProcessInfo.processInfo.environment["WT_CHANNEL_STATS_SQL_UPDATE"] == "1"
        for (name, sql) in [("channel_stats_desktop.sql", ChannelStatsQueries.sqlPrefilter),
                            ("channel_stats_desktop_fallback.sql", ChannelStatsQueries.sqlFallback)] {
            let url = Self.repoRoot.appendingPathComponent("internal/db/testdata/\(name)")
            if update {
                try Data((sql + "\n").utf8).write(to: url)
            }
            XCTAssertEqual(try String(contentsOf: url, encoding: .utf8), sql + "\n",
                           "\(name) differs from the app's query; rerun with WT_CHANNEL_STATS_SQL_UPDATE=1")
        }
    }
}
