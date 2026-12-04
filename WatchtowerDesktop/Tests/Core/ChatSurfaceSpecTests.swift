import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

@MainActor
final class ChatSurfaceSpecTests: XCTestCase {
    private let key = EmbeddedChatKey(contextType: "target", contextID: "7", conversationID: 42)

    func testDraftOnlyNeverBuildsAToolMode() {
        XCTAssertNil(ChatSurfaceSpec.ToolAccess.draftOnly.toolMode(key: key, turnID: "t1", provider: "claude"))
    }

    func testActionsBuildTheSurfaceToolMode() {
        let mode = ChatSurfaceSpec.ToolAccess.actions(surface: "target").toolMode(key: key, turnID: "t1", provider: "codex")
        XCTAssertEqual(mode, ChatToolMode(surface: "target", conversationID: 42, turnID: "t1",
                                          contextType: "target", contextID: "7"))
    }

    func testActionsWithoutAConversationBuildNothing() {
        let memoryKey = EmbeddedChatKey(contextType: "setup", contextID: "calendar", conversationID: nil)
        let access = ChatSurfaceSpec.ToolAccess.actions(surface: "target")
        XCTAssertNil(access.toolMode(key: memoryKey, turnID: "t", provider: "claude"))
    }

    /// The code question's access decides per turn from that turn's
    /// provider's capability row (spec 2026-12-03 §1): the main tool mode
    /// with the chat's context on a provider with the chat gate, none on any
    /// other — codex, ollama, an unknown id, or a catalog not read yet.
    func testActionsIfChatGateFollowsTheTurnsProvider() {
        ProviderCatalogFixture.seedShared()
        let access = ChatSurfaceSpec.ToolAccess.actionsIfChatGate(surface: "main")
        let codeKey = EmbeddedChatKey(contextType: "code_question", contextID: "3:a.swift:2", conversationID: 9)
        XCTAssertEqual(access.toolMode(key: codeKey, turnID: "t1", provider: "claude"),
                       ChatToolMode(surface: "main", conversationID: 9, turnID: "t1",
                                    contextType: "code_question", contextID: "3:a.swift:2"))
        XCTAssertNil(access.toolMode(key: codeKey, turnID: "t2", provider: "codex"), "codex has no chat gate (P2)")
        XCTAssertNil(access.toolMode(key: codeKey, turnID: "t3", provider: "ollama"))
        XCTAssertNil(access.toolMode(key: codeKey, turnID: "t4", provider: "gemini"), "an unknown row has no gate")
        XCTAssertNil(access.toolMode(key: codeKey, turnID: "t5", provider: ""))
        XCTAssertTrue(access.readsChatHistory, "the main chat's history reads, as .actions(main)")
        let memoryKey = EmbeddedChatKey(contextType: "setup", contextID: "x", conversationID: nil)
        XCTAssertNil(access.toolMode(key: memoryKey, turnID: "t", provider: "claude"), "no conversation, no tool mode")
    }

    /// A turn that reads a folder takes its tool mode only on a provider
    /// with the chat gate, whatever the surface declares: `ai query` refuses
    /// a folder with the chat tools elsewhere (codex's shell reads with no
    /// press). A turn with no folder keeps the access's tool mode on every
    /// provider (ollama's runtime B serves the tools, P3).
    func testAFolderTurnWithoutTheChatGateSendsNoToolMode() {
        ProviderCatalogFixture.seedShared()
        let spec = ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "review_reviewer", contextID: "4:main", conversationID: 11),
            persistence: .database(conversationID: 11), toolAccess: .actions(surface: "main"),
            ownerInstructions: true, systemPrompt: { "" }, turnPrompt: { $0.text }, emptyHint: "")
        let main = ChatToolMode(surface: "main", conversationID: 11, turnID: "t",
                                contextType: "review_reviewer", contextID: "4:main")
        for options in [ChatRunOptions(readFolder: "/work/acme"), ChatRunOptions(readFolderAskID: 9),
                        ChatRunOptions(readFolderRoundID: 7)] {
            XCTAssertEqual(spec.turnToolMode(turnID: "t", options: options, provider: "claude"), main)
            XCTAssertNil(spec.turnToolMode(turnID: "t", options: options, provider: "codex"), "\(options)")
            XCTAssertNil(spec.turnToolMode(turnID: "t", options: options, provider: ""), "an unknown provider: no gate")
        }
        for provider in ["claude", "codex", "ollama"] {
            XCTAssertEqual(spec.turnToolMode(turnID: "t", options: ChatRunOptions(), provider: provider), main, provider)
        }
    }

    /// A `main` tool-mode turn of an embedded chat is taught how its write
    /// tools work (the main chat's AGENT ACTIONS block, appended after the
    /// surface's prompt); any other turn's prompt is sent as is.
    func testMainToolModeTurnCarriesTheMainActionsContract() {
        let main = ChatToolMode(surface: "main", conversationID: 1, turnID: "t")
        let block = AgentToolsContract.promptBlock(surface: .main)
        XCTAssertEqual(EmbeddedChatEngine.systemPrompt("Surface.", toolMode: main), "Surface.\n\n" + block)
        XCTAssertEqual(EmbeddedChatEngine.systemPrompt("Surface.", toolMode: nil), "Surface.")
        let target = ChatToolMode(surface: "target", conversationID: 1, turnID: "t")
        XCTAssertEqual(EmbeddedChatEngine.systemPrompt("Surface.", toolMode: target), "Surface.",
                       "the target chat's prompt carries its own block")
        XCTAssertEqual(EmbeddedChatEngine.systemPrompt("", toolMode: main), "", "a composed turn's prompt is Go's")
    }

    func testIdentityPostTurnKeepsTheReply() {
        let result = ChatPostTurnResult.identity(ChatPostTurnInput(reply: "hi", turnID: "t", messageID: 1))
        XCTAssertEqual(result, ChatPostTurnResult(displayText: "hi"))
    }

    func testFinalTextIsTheTextAfterTheLastStep() {
        XCTAssertEqual(ChatPostTurnInput.textAfter("Look.\n", in: "Look.\nDone."), "Done.")
        XCTAssertEqual(ChatPostTurnInput.textAfter("", in: "All."), "All.", "no tool step: the whole reply")
        XCTAssertEqual(ChatPostTurnInput.textAfter("old", in: "replaced"), "replaced",
                       "a reply that no longer starts with the prefix has no earlier segment")
        // A chunk starting with a combining mark joins the prefix's last Character.
        XCTAssertEqual(ChatPostTurnInput.textAfter("cafe", in: "cafe\u{301} ok"), "\u{301} ok")
        XCTAssertEqual(ChatPostTurnInput(reply: "r", turnID: "t", messageID: 1).finalText, "r")
    }
}
