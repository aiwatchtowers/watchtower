import ChatWire
import XCTest

/// The line under the composer for a provider that cannot hold the chat's built-in tool calls (#2595 Task 9).
final class ComposerFooterTests: XCTestCase {
    private func line(_ caps: ChatProviderCaps?) -> String? {
        ChatRoutingPresentation(pair: nil, automatic: false, actualProvider: nil, actualModel: nil, reason: nil,
                                health: nil, busy: false, capabilities: caps).builtinsNeedClaudeLine
    }

    func testNoChatGateProviderShowsClaudeOnlyLine() {
        let copy = "Commands and file edits in chats need the Claude provider for now"
        let claude = ChatProviderCaps(images: true, pdfs: true, readFolder: true, claudeAITools: true, chatGate: true)
        let codex = ChatProviderCaps(images: true, readFolder: true)
        let ollama = ChatProviderCaps()
        XCTAssertNil(line(claude))
        XCTAssertEqual(line(codex), copy)
        XCTAssertEqual(line(ollama), copy)
        XCTAssertNil(line(nil), "an unknown row asserts nothing")
    }
}
