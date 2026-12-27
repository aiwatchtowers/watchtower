import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

@MainActor
final class TrackChatSurfaceTests: XCTestCase {
    private var dbManager: DatabaseManager!
    private var dbPath: String!

    override func setUp() {
        super.setUp()
        do { (dbManager, dbPath) = try TestDatabase.createDatabaseManager() } catch { XCTFail("setUp failed: \(error)") }
    }

    override func tearDown() {
        TestDatabase.cleanup(path: dbPath)
        super.tearDown()
    }

    private func makeTrack() throws -> Track {
        let id = try dbManager.dbPool.write { db in
            try TestDatabase.insertTrack(db, channelIDs: "[\"C1\"]", participants: "[]", assigneeUserID: "")
        }
        return try XCTUnwrap(try dbManager.dbPool.read { db in
            try Track.fetchOne(db, sql: "SELECT * FROM tracks WHERE id = ?", arguments: [id])
        })
    }

    func testTheTrackKeepsOneConversation() async throws {
        let track = try makeTrack()
        let first = try await TrackChatSurface.conversationID(for: track, dbPool: dbManager.dbPool)
        let again = try await TrackChatSurface.conversationID(for: track, dbPool: dbManager.dbPool)
        XCTAssertEqual(again, first)
        let conv = try await dbManager.dbPool.read { try ChatConversationQueries.fetchByID($0, id: first) }
        XCTAssertEqual(conv?.contextType, "track")
        XCTAssertEqual(conv?.title.hasPrefix("Track: "), true)
    }

    /// Leaving the track (the view goes, the center keeps the engine) never
    /// stops a reply (review-rules "Lifecycle & state").
    func testLeavingTheTrackNeverStopsTheReply() async throws {
        let track = try makeTrack()
        let mock = MockClaudeService(events: [.text("the latest")], thenAwaitsRelease: true)
        let pool = dbManager.dbPool
        let center = EmbeddedChatCenter { spec, _ in makeSurfaceEngine(spec, dbPool: pool, ai: mock) }
        let conv = try await TrackChatSurface.conversationID(for: track, dbPool: pool)
        let spec = TrackChatSurface.spec(track: track, conversationID: conv, dbPool: pool)
        let engine = center.engine(for: spec)
        center.markShown(spec.key)
        engine.send("what's new?")
        await engine.finished()
        center.markHidden(spec.key)
        mock.release()
        let done = await eventually { !engine.isStreaming }
        XCTAssertTrue(done)
        XCTAssertTrue(center.engine(for: spec) === engine)
        XCTAssertEqual(engine.messages.last?.message.text, "the latest")
    }

    /// On This Mac Only: the track is AI text and stays; with Slack ticked the
    /// prompt says why instead of sending the assistant to the messages.
    func testLocalOnlySlackDropsTheHintToReadMessages() async throws {
        let track = try makeTrack()
        func prompt(_ localOnly: LocalOnlySettings) -> String {
            TrackChatSurface.buildSystemPrompt(track: track, dbPool: dbManager.dbPool, memoryChatEnabled: false,
                                               memoryVaultDir: nil, skillsDir: nil, localOnly: localOnly)
        }
        let kept = prompt(.init(ticked: [.slack]))
        XCTAssertFalse(kept.contains("list_messages"), kept)
        XCTAssertTrue(kept.contains("Text: \(track.text)\n"))
        XCTAssertTrue(kept.contains(LocalOnlySettings.notice([.slack])))

        let off = prompt(.off)
        XCTAssertEqual(off, prompt(.init(ticked: [.email, .meetings])))
        XCTAssertFalse(off.contains("kept on this Mac"))
        XCTAssertTrue(off.contains("""
        for Russian word forms.
        - list_messages — search/list the user's Slack messages by person, channel, and/or keyword, \
        newest first. Pass this track's channel ids (listed above) as `channel` to scan its traffic.
        - get_person / list_people
        """), off)
        XCTAssertTrue(off.contains("""
        not "link" or "click here"
        - list_messages returns channel_id, ts, and thread_ts for every message, so you can always build correct links
        -
        """), off)
    }

    /// Once the switch was on, a config file that is missing or cut keeps the
    /// messages out too.
    func testLocalOnlyOutlivesABadConfigFile() throws {
        let track = try makeTrack()
        try LocalOnlyConfigFile.afterTheSwitchWasOn("slack") { state in
            let prompt = TrackChatSurface.buildSystemPrompt(track: track, dbPool: dbManager.dbPool, memoryChatEnabled: false,
                                                            memoryVaultDir: nil, skillsDir: nil)
            XCTAssertFalse(prompt.contains("list_messages"), state)
        }
    }

    /// The question card is taught on this surface too (spec 2026-10-02).
    func testSystemPromptTeachesTheQuestionCard() async throws {
        let track = try makeTrack()
        let prompt = TrackChatSurface.buildSystemPrompt(track: track, dbPool: dbManager.dbPool,
                                                        memoryChatEnabled: false, memoryVaultDir: nil, skillsDir: nil)
        XCTAssertTrue(prompt.hasSuffix(ChatQuestionsContract.promptBlock))
    }
}
