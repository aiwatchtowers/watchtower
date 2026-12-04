import XCTest
import GRDB
import SwiftUI
import ChatUI
import ChatWire
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The former draft-only panels (idea, track, meeting, "Not clear?", spec review, reviewer, code question) draw their
/// approval cards under the reply, as the target chat does (#2595 carryover 1): the engine holds the conversation's
/// feed while the panel lives, a built-in call the gate holds shows the shared card with Allow always, and a shutdown
/// lets the feed go.
@MainActor
final class EmbeddedChatActionCardsTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
    }

    override func tearDown() async throws {
        pool = nil
        TestDatabase.cleanup(path: path)
    }

    private func spec(conversationID: Int64?) -> ChatSurfaceSpec {
        ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "idea", contextID: "1", conversationID: conversationID),
            persistence: conversationID.map { .database(conversationID: $0) } ?? .memory,
            toolAccess: .actions(surface: "main"),
            ownerInstructions: false,
            systemPrompt: { "" },
            feedDrawsActionCards: true,
            turnPrompt: { $0.text },
            emptyHint: ""
        )
    }

    private static let gitLog = #"{"tool":"Bash","input":{"command":"git log -5"},"cwd":"/work/acme","turn_id":"t1","#
        + #""always_key":"Bash\u0000git log","always_label":"Allow always “git log”","reason":"runs a command"}"#

    func testPanelDrawsTheBuiltinCardWithAllowAlways() async throws {
        _ = try await pool.write { db in
            try TestDatabase.insertAgentAction(db, tool: BuiltinCallProposal.tool, external: true, argsJSON: Self.gitLog,
                                               surface: "main", conversationID: 4, turnID: "t1")
        }
        let engine = makeSurfaceEngine(spec(conversationID: 4), dbPool: pool, ai: MockClaudeService(events: [.done]))
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner())
        engine.attach(actionFeed: feed)
        XCTAssertTrue(engine.actionFeed === feed)
        await untilObserved { feed.rows.count == 1 }

        let view = EmbeddedChatActionCards(feed: feed, turnID: "t1", takesUnattached: false, messages: [])
        let card = try view.inspect().find(MacAgentActionCard.self).actualView()
        XCTAssertEqual(card.action.tool, BuiltinCallProposal.tool)
        XCTAssertNotNil(card.onApproveAlways, "the panel's card offers Allow always")
        XCTAssertNotNil(card.services.approveAlways)

        // A row of a turn no reply carries (the reply not stored yet) still shows, under the last reply.
        let loose = EmbeddedChatActionCards(feed: feed, turnID: "", takesUnattached: true, messages: [])
        XCTAssertNoThrow(try loose.inspect().find(MacAgentActionCard.self))
        let other = EmbeddedChatActionCards(feed: feed, turnID: "", takesUnattached: false, messages: [])
        XCTAssertThrowsError(try other.inspect().find(MacAgentActionCard.self), "only the last reply takes loose rows")

        // The panel closes: the feed stops reading and drops its rows.
        engine.shutdown(quietly: true)
        XCTAssertTrue(feed.rows.isEmpty)
    }

    /// A memory chat has no conversation: it holds no feed, so it draws no cards.
    func testMemoryChatHoldsNoFeed() {
        let engine = makeSurfaceEngine(spec(conversationID: nil), dbPool: pool, ai: MockClaudeService(events: [.done]))
        engine.attach(actionFeed: AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner()))
        XCTAssertNil(engine.actionFeed)
    }

    /// Another surface keeps the flag off: the target chat draws its cards itself.
    func testFlagIsOffByDefault() {
        let plain = ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "idea", contextID: "1", conversationID: 1),
            persistence: .database(conversationID: 1), toolAccess: .actions(surface: "main"), ownerInstructions: false,
            systemPrompt: { "" }, emptyHint: "")
        XCTAssertFalse(plain.feedDrawsActionCards)
    }
}
