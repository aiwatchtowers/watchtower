import ChatWire
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The footer line of an embedded chat whose provider cannot hold the chat's tool calls (#2595 Task 9).
@MainActor
final class ChatSurfaceBuiltinsLineTests: XCTestCase {
    private let copy = "Commands and file edits in chats need the Claude provider for now"

    private func spec(_ access: ChatSurfaceSpec.ToolAccess, catalog: AIModelCatalog) -> ChatSurfaceSpec {
        ChatSurfaceSpec(key: EmbeddedChatKey(contextType: "track", contextID: "1", conversationID: nil),
                        persistence: .memory, toolAccess: access, ownerInstructions: false,
                        systemPrompt: { "S" }, catalog: catalog, emptyHint: "")
    }

    func testLineShowsForToolSurfacesOnProvidersWithoutTheGate() {
        let loaded = AIModelCatalog(providers: ProviderCatalogFixture.providers())
        for access: ChatSurfaceSpec.ToolAccess in [.actions(surface: "s"), .actionsIfChatGate(surface: "s"),
                                                   .actionsWithoutContext(surface: "s")] {
            let spec = spec(access, catalog: loaded)
            XCTAssertNil(spec.builtinsNeedClaudeLine(provider: "claude"), "\(access)")
            XCTAssertEqual(spec.builtinsNeedClaudeLine(provider: "codex"), copy, "\(access)")
            XCTAssertEqual(spec.builtinsNeedClaudeLine(provider: "ollama"), copy, "\(access)")
        }
    }

    func testDraftOnlyAndConnectShowNothing() {
        let loaded = AIModelCatalog(providers: ProviderCatalogFixture.providers())
        XCTAssertNil(spec(.draftOnly, catalog: loaded).builtinsNeedClaudeLine(provider: "codex"))
    }

    func testUnreadCatalogShowsNothing() {
        let unread = AIModelCatalog(providers: [])
        XCTAssertNil(spec(.actions(surface: "s"), catalog: unread).builtinsNeedClaudeLine(provider: "codex"))
    }

    /// Only a known row with an explicit false gate says it: an unknown id, an empty one and a row that does not carry
    /// `chat_gate` (an older CLI) show nothing.
    func testUnknownEmptyAndUndeclaredRowsShowNothing() throws {
        var rows = ProviderCatalogFixture.providers()
        let index = try XCTUnwrap(rows.firstIndex { $0.id == "codex" })
        let old = try XCTUnwrap(rows[index].capabilities)
        rows[index].capabilities = ProviderCapabilities(
            tools: old.tools, toolEvents: old.toolEvents, textStream: old.textStream, usage: old.usage,
            costReported: old.costReported, images: old.images, pdfs: old.pdfs, webSearch: old.webSearch,
            readFolder: old.readFolder, turnCap: old.turnCap, interrupt: old.interrupt, warmSession: old.warmSession,
            assistantConnectors: old.assistantConnectors, reservePeer: old.reservePeer, quota: old.quota, chatGateKnown: false)
        let surface = spec(.actions(surface: "s"), catalog: AIModelCatalog(providers: rows))
        XCTAssertNil(surface.builtinsNeedClaudeLine(provider: "codex"), "a row without chat_gate")
        XCTAssertNil(surface.builtinsNeedClaudeLine(provider: "no-such-provider"))
        XCTAssertNil(surface.builtinsNeedClaudeLine(provider: ""))
        XCTAssertEqual(surface.builtinsNeedClaudeLine(provider: "ollama"), copy)
    }
}
