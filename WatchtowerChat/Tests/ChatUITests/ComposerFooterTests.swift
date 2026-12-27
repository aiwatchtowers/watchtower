import ChatWire
import Foundation
import XCTest

/// The line under the composer for a provider that cannot hold the chat's built-in tool calls (#2595 Task 9).
final class ComposerFooterTests: XCTestCase {
    private func line(_ caps: ChatProviderCaps?) -> String? {
        ChatRoutingPresentation(pair: nil, automatic: false, actualProvider: nil, actualModel: nil, reason: nil,
                                health: nil, busy: false, capabilities: caps).builtinsUnavailableLine
    }

    func testNoChatGateProviderShowsClaudeOnlyLine() {
        let copy = "Commands and file edits in chats need the Claude provider for now"
        let claude = ChatProviderCaps(images: true, pdfs: true, readFolder: true, assistantConnectors: true, chatGate: true)
        let codex = ChatProviderCaps(images: true, readFolder: true, chatGate: false)
        let ollama = ChatProviderCaps(chatGate: false)
        XCTAssertNil(line(claude))
        XCTAssertEqual(line(codex), copy)
        XCTAssertEqual(line(ollama), copy)
        XCTAssertNil(line(nil), "an unknown row asserts nothing")
        XCTAssertNil(line(ChatProviderCaps(images: true, readFolder: true, chatGate: nil)), "an absent chat_gate is unknown")
    }

    func testRoutingRecordDecodesChatGateTrueFalseAbsent() throws {
        func gate(_ field: String) throws -> Bool? { // swiftlint:disable:this discouraged_optional_boolean
            let json = #"{"id":"p"\#(field)}"#
            return try ChatWireCoder.makeDecoder().decode(ChatList.Routing.Provider.self, from: Data(json.utf8)).chatGate
        }
        XCTAssertEqual(try gate(#","chat_gate":true"#), true)
        XCTAssertEqual(try gate(#","chat_gate":false"#), false)
        XCTAssertNil(try gate(""))
    }
}
