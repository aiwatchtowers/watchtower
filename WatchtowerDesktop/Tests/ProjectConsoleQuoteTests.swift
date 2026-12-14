import SwiftUI
import ViewInspector
import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest

/// Quote-reply on the project console (#3014 C2): Watchman's reply carries a Quote button and a context-menu item
/// that add the reply's text to the composer's quotes; the owner's own message has neither.
@MainActor
final class ProjectConsoleQuoteTests: XCTestCase {
    private func entry(role: String, text: String) -> OrchestratorMessageEntry {
        OrchestratorMessageEntry(messageID: 9, role: role, text: text, status: "complete", turnID: "t")
    }

    func testQuoteActionAddsToTheComposer() throws {
        let engine = EmbeddedChatEngine(spec: OrchestratorChatSurface.spec(workbenchID: 7, conversationID: 5),
                                        store: MemoryEmbeddedChatStore(), aiService: ScriptedAIService(),
                                        gate: EmbeddedStreamGate(limit: 3))
        let view = OrchestratorMessageView(message: entry(role: "assistant", text: "Merge the two PRs first."),
                                           onQuote: { engine.addQuote($0) }, hovering: true)
        try view.inspect().find(button: OrchestratorMessageView.quoteTitle).tap()
        XCTAssertEqual(engine.quotes.map(\.quote), ["Merge the two PRs first."])
    }

    func testOwnerMessageAndNoHandlerHaveNoQuote() throws {
        let owner = OrchestratorMessageView(message: entry(role: "user", text: "ok")) { _ in }
        XCTAssertThrowsError(try owner.inspect().find(button: OrchestratorMessageView.quoteTitle))
        let none = OrchestratorMessageView(message: entry(role: "assistant", text: "hi"))
        XCTAssertThrowsError(try none.inspect().find(button: OrchestratorMessageView.quoteTitle))
    }

    /// Not hovered, the Quote button takes no click (and no VoiceOver focus); hovered, it does.
    func testHiddenQuoteButtonTakesNoClick() throws {
        var quoted: [String] = []
        let hidden = OrchestratorMessageView(message: entry(role: "assistant", text: "hi")) { quoted.append($0) }
        XCTAssertThrowsError(try hidden.inspect().find(button: OrchestratorMessageView.quoteTitle).tap())
        XCTAssertTrue(quoted.isEmpty)
        let shown = OrchestratorMessageView(message: entry(role: "assistant", text: "hi"),
                                            onQuote: { quoted.append($0) }, hovering: true)
        try shown.inspect().find(button: OrchestratorMessageView.quoteTitle).tap()
        XCTAssertEqual(quoted, ["hi"])
    }

    /// Rows drawn before the chat's engine exists get the Quote action once it loads: the handler is observed.
    func testConsoleRowsGetQuoteOnceTheEngineLoads() throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let feed = OrchestratorFeedViewModel(
            workbenchID: 7, journal: WatchmanJournalViewModel { .init(nights: [], deciding: []) },
            actions: AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner()), deps: .none)
        let engine = EmbeddedChatEngine(spec: OrchestratorChatSurface.spec(workbenchID: 7, conversationID: 5),
                                        store: MemoryEmbeddedChatStore(), aiService: ScriptedAIService(),
                                        gate: EmbeddedStreamGate(limit: 3))
        var changed = false
        withObservationTracking({ _ = feed.quote }, onChange: { changed = true })
        XCTAssertNil(feed.quote)
        feed.offerQuotes(to: engine)
        XCTAssertTrue(changed, "a row already drawn re-reads the handler")
        feed.quote?("passage")
        XCTAssertEqual(engine.quotes.map(\.quote), ["passage"])
    }
}
