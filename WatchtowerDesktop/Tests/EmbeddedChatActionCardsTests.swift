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

    /// A failed card in a panel offers Dismiss, and a workbench-tool card names its workbench (#2595 fix round 1).
    func testPanelCardOffersDismissAndNamesTheWorkbench() async throws {
        let id = try await pool.write { db in
            let acme = try TestDatabase.insertWorkbench(db, name: "acme", folder: "/work/acme")
            _ = try TestDatabase.insertWorkbench(db, name: "other", folder: "/work/other")
            try TestDatabase.insertAgentAction(db, tool: BuiltinCallProposal.tool, external: true, argsJSON: Self.gitLog,
                                               conversationID: 4, turnID: "t1", status: "failed",
                                               error: ConnectorCallProposal.sessionEndedBeforeApproval)
            try TestDatabase.insertAgentAction(db, tool: "create_target", argsJSON: #"{"text":"Ship it","workbench_id":\#(acme)}"#,
                                               conversationID: 4, turnID: "t1")
            return acme
        }
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner())
        feed.start(conversationID: 4)
        await untilObserved { feed.rows.count == 2 && !feed.workbenchNames.isEmpty }
        let view = EmbeddedChatActionCards(feed: feed, turnID: "t1", takesUnattached: false, messages: [])
        let card = try view.inspect().find(MacAgentActionCard.self).actualView()
        XCTAssertNotNil(card.onDismiss, "a failed card offers Dismiss")
        XCTAssertEqual(card.workbenchName?(id), "acme")
        // Only the workbench a proposal pins is read, not the whole list (#2595 fix round 2).
        XCTAssertEqual(feed.workbenchNames, [id: "acme"])
        feed.stop()
    }

    /// A panel's feed polls only while a view draws its cards (#2595 fix round 1): hidden, it stops; shown again,
    /// it reads and polls again; a shutdown ends the poll for good.
    func testHiddenPanelStopsPolling() async throws {
        let engine = makeSurfaceEngine(spec(conversationID: 4), dbPool: pool, ai: MockClaudeService(events: [.done]))
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner(), pollsOnlyWhileShown: true)
        engine.attach(actionFeed: feed)
        XCTAssertFalse(feed.isPolling, "no view yet")
        feed.viewerAppeared()
        XCTAssertTrue(feed.isPolling)
        feed.viewerAppeared()
        feed.viewerDisappeared()
        XCTAssertTrue(feed.isPolling, "another view still shows the cards")
        feed.viewerDisappeared()
        XCTAssertFalse(feed.isPolling, "hidden: no poll until the sweep")
        feed.viewerAppeared()
        XCTAssertTrue(feed.isPolling)
        engine.shutdown(quietly: true)
        XCTAssertFalse(feed.isPolling, "a shutdown ends the poll")
    }

    /// The spec review thread draws its chat's cards (#2595 fix round 1): it renders its own rows, not the
    /// embedded feed, so the cards come from the thread's content.
    func testSpecReviewThreadDrawsTheCards() async throws {
        _ = try await pool.write { db in
            try TestDatabase.insertAgentAction(db, tool: BuiltinCallProposal.tool, external: true, argsJSON: Self.gitLog,
                                               conversationID: 4, turnID: "t1")
        }
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner())
        feed.start(conversationID: 4)
        await untilObserved { feed.rows.count == 1 }
        var content = SpecReviewThreadContent()
        content.actionFeed = feed
        let view = SpecReviewThreadView(content: content, onSend: { _ in true }, onAddToReview: { _ in }, onHide: {})
        let card = try view.inspect().find(MacAgentActionCard.self).actualView()
        XCTAssertNotNil(card.onApproveAlways)
        XCTAssertThrowsError(try SpecReviewThreadView(content: SpecReviewThreadContent(), onSend: { _ in true },
                                                      onAddToReview: { _ in }, onHide: {})
            .inspect().find(MacAgentActionCard.self), "no feed, no cards")
        feed.stop()
    }

    /// A chat with no workbench-tool proposal reads no workbench at all (#2595 fix round 2).
    func testNoPinnedWorkbenchNoNames() async throws {
        _ = try await pool.write { db in
            _ = try TestDatabase.insertWorkbench(db, name: "acme", folder: "/work/acme")
            try TestDatabase.insertAgentAction(db, tool: BuiltinCallProposal.tool, external: true, argsJSON: Self.gitLog,
                                               conversationID: 4, turnID: "t1")
        }
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner())
        feed.start(conversationID: 4)
        await untilObserved { feed.rows.count == 1 }
        XCTAssertTrue(feed.workbenchNames.isEmpty)
        XCTAssertTrue(AgentActionFeed.workbenchIDs(feed.rows).isEmpty)
        let none = try await pool.read { db in try WorkbenchQueries.names(db, ids: []) }
        XCTAssertTrue(none.isEmpty)
        feed.stop()
    }

    /// The spec review thread keeps its settled cards (#2595 fix round 2): a past Allow always and its rule line are
    /// still there when the thread opens again.
    func testSpecReviewThreadKeepsSettledCards() async throws {
        _ = try await pool.write { db in
            try TestDatabase.insertAgentAction(db, tool: BuiltinCallProposal.tool, external: true, argsJSON: Self.gitLog,
                                               conversationID: 4, turnID: "t1", status: "applied",
                                               resultJSON: #"{"rule":"saved","result":"x"}"#)
        }
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner())
        feed.start(conversationID: 4)
        await untilObserved { feed.rows.count == 1 }
        var content = SpecReviewThreadContent()
        content.actionFeed = feed
        let view = SpecReviewThreadView(content: content, onSend: { _ in true }, onAddToReview: { _ in }, onHide: {})
        let card = try view.inspect().find(MacAgentActionCard.self).actualView()
        XCTAssertEqual(card.action.status, "applied")
        feed.stop()
    }

    /// Only a row that can pin a workbench has its args decoded (#2595 fix rounds 3, 4). The built-in and connector
    /// rows name `"workbench_id"` literally in their args, so only their tool exclusion keeps them from the decode.
    func testOnlyPinnableRowsAreDecoded() {
        let builtin = AgentAction(id: 1, tool: BuiltinCallProposal.tool,
                                  argsJSON: #"{"tool":"Bash","input":{"command":"ls","workbench_id":3}}"#)
        let connector = AgentAction(id: 4, tool: ConnectorCallProposal.tool,
                                    argsJSON: #"{"server":"claude.ai Linear","input":{"filter":{"workbench_id":5}}}"#)
        let plain = AgentAction(id: 2, tool: "create_target", argsJSON: #"{"text":"Ship it"}"#)
        let pinned = AgentAction(id: 3, tool: "create_target", argsJSON: #"{"text":"Ship it","workbench_id":7}"#)
        XCTAssertTrue(builtin.argsJSON.contains(#""workbench_id""#))
        XCTAssertTrue(connector.argsJSON.contains(#""workbench_id""#))
        var decoded: [Int64] = []
        let ids = AgentActionFeed.workbenchIDs([builtin, connector, plain, pinned]) { row in
            decoded.append(row.id)
            return ActionSummaryLines.workbenchID(of: row)
        }
        XCTAssertEqual(decoded, [3], "only the row that can pin a workbench is decoded")
        XCTAssertEqual(ids, [7])
    }
}
