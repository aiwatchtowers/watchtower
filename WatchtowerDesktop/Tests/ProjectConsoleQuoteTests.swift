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
        let view = OrchestratorMessageView(message: entry(role: "assistant", text: "Merge the two PRs first.")) {
            engine.addQuote($0)
        }
        try view.inspect().find(button: OrchestratorMessageView.quoteTitle).tap()
        XCTAssertEqual(engine.quotes.map(\.quote), ["Merge the two PRs first."])
    }

    func testOwnerMessageAndNoHandlerHaveNoQuote() throws {
        let owner = OrchestratorMessageView(message: entry(role: "user", text: "ok")) { _ in }
        XCTAssertThrowsError(try owner.inspect().find(button: OrchestratorMessageView.quoteTitle))
        let none = OrchestratorMessageView(message: entry(role: "assistant", text: "hi"))
        XCTAssertThrowsError(try none.inspect().find(button: OrchestratorMessageView.quoteTitle))
    }
}
