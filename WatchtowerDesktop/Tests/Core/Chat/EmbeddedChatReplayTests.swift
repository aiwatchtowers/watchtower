import XCTest
@testable import WatchtowerCore

/// The earlier turns of a code question, replayed into a turn that resumes
/// no provider session (board #361), worded as the main chat's Go replay.
final class EmbeddedChatReplayTests: XCTestCase {
    private var nextID: Int64 = 0

    private func message(_ role: String, _ text: String, turn: String, status: String = "complete") -> ChatMessageRecord {
        nextID += 1
        return ChatMessageRecord(id: nextID, conversationID: 1, role: role, text: text, createdAt: Double(nextID),
                                 turnID: turn, status: status)
    }

    func testEarlierTurnsAreReplayedWithoutTheCurrentOne() {
        let messages = [
            message("user", "Explain this.", turn: "t1"),
            message("assistant", "It loads the config.", turn: "t1"),
            message("system", "This model cannot read other files.", turn: ""),
            message("user", "And the caller?", turn: "t2"),
            message("assistant", "", turn: "t2", status: "partial")
        ]
        XCTAssertEqual(EmbeddedChatReplay.block(messages: messages, before: "t2", prompt: "And the caller?"), """
            \(EmbeddedChatReplay.header)
            Owner: Explain this.
            Assistant: It loads the config.
            \(EmbeddedChatReplay.footer)


            """)
    }

    /// Go's `boundConversation` list and this copy read the same shared
    /// list (`TestHistoryUnreadable_GoMatchesTheSharedList` checks Go's).
    func testHistoryUnreadableMatchesTheSharedList() throws {
        struct Fixture: Decodable {
            let contextTypes: [String]
            enum CodingKeys: String, CodingKey { case contextTypes = "context_types" }
        }
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()  // …/Tests/Core/Chat
            .deletingLastPathComponent()  // …/Tests/Core
            .deletingLastPathComponent()  // …/Tests
            .deletingLastPathComponent()  // …/WatchtowerDesktop
            .deletingLastPathComponent()  // the repository
            .appendingPathComponent("internal/tools/testdata/history_unreadable_context_types.json")
        let fixture = try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
        XCTAssertEqual(EmbeddedChatReplay.historyUnreadableContextTypes, Set(fixture.contextTypes))
    }

    func testTheFirstTurnHasNothingToReplay() {
        let messages = [message("user", "Explain this.", turn: "t1"), message("assistant", "", turn: "t1", status: "partial")]
        XCTAssertNil(EmbeddedChatReplay.block(messages: messages, before: "t1", prompt: "Explain this."))
        XCTAssertNil(EmbeddedChatReplay.block(messages: [], before: "t1", prompt: "x"))
    }

    /// A failed reply is left out, and so is the question a Retry sends
    /// again; a reply stopped early says so.
    func testFailedRepliesAndTheRetriedQuestionAreLeftOut() throws {
        let messages = [
            message("user", "Explain this.", turn: "t1"),
            message("assistant", "It loads", turn: "t1", status: "partial"),
            message("user", "Why?", turn: "t2"),
            message("assistant", "boom", turn: "t2", status: "error"),
            message("assistant", "", turn: "t3", status: "partial")
        ]
        let block = try XCTUnwrap(EmbeddedChatReplay.block(messages: messages, before: "t3", prompt: "Why?"))
        XCTAssertTrue(block.contains("Assistant (stopped early): It loads\n"), block)
        XCTAssertFalse(block.contains("Why?"), block)
        XCTAssertFalse(block.contains("boom"), block)
    }

    /// A question that failed and that the owner moved on from (a new
    /// question, not a Retry) is still replayed.
    func testAnUnansweredQuestionTheOwnerMovedOnFromStays() throws {
        let messages = [
            message("user", "Q1", turn: "t1"),
            message("assistant", "boom", turn: "t1", status: "error"),
            message("user", "Q2", turn: "t2"),
            message("assistant", "", turn: "t2", status: "partial")
        ]
        let block = try XCTUnwrap(EmbeddedChatReplay.block(messages: messages, before: "t2", prompt: "Q2"))
        XCTAssertTrue(block.contains("Owner: Q1\n"), block)
        XCTAssertFalse(block.contains("boom"), block)
    }

    /// The wording and the cap are the main chat's Go replay's
    /// (`internal/chat/replay.go`).
    func testTheBlockMatchesTheGoReplay() {
        XCTAssertEqual(EmbeddedChatReplay.capCharacters, 24000)
        XCTAssertEqual(EmbeddedChatReplay.header,
                       "=== CONVERSATION SO FAR (replayed from Watchtower's history; the earlier model session is not available) ===")
        XCTAssertEqual(EmbeddedChatReplay.footer, "=== END OF CONVERSATION SO FAR — the owner's new message follows ===")
    }

    /// Over the cap the oldest messages go and are counted; a newest one
    /// alone over the cap is cut.
    func testTheCapKeepsTheNewestMessages() throws {
        let messages = [
            message("user", String(repeating: "a", count: 30), turn: "t1"),
            message("assistant", String(repeating: "b", count: 30), turn: "t1"),
            message("user", "c", turn: "t2"),
            message("assistant", "d", turn: "t2")
        ]
        let block = try XCTUnwrap(EmbeddedChatReplay.block(messages: messages, before: "t3", prompt: "e", capCharacters: 50))
        XCTAssertTrue(block.contains("[2 earlier messages omitted]\nOwner: c\nAssistant: d\n"), "a draft-only chat names no tool: \(block)")
        let withTools = try XCTUnwrap(EmbeddedChatReplay.block(
            messages: messages, before: "t3", prompt: "e", capCharacters: 50, historyTools: true))
        XCTAssertTrue(withTools.contains("[2 earlier messages omitted\(EmbeddedChatReplay.omittedHint)]\nOwner: c\n"), withTools)
        let long = try XCTUnwrap(EmbeddedChatReplay.block(
            messages: [message("user", "q", turn: "t1"), message("assistant", String(repeating: "x", count: 100), turn: "t1")],
            before: "t2", prompt: "next", capCharacters: 20))
        XCTAssertTrue(long.contains("[1 earlier messages omitted]\nAssistant: xxxxxxxx"), long)
        XCTAssertFalse(long.contains(String(repeating: "x", count: 20)), long)
    }

    /// Only the surfaces Go mounts the chat-history reads on (`chatHistorySurfaces`).
    func testOnlyHistorySurfacesReadChatHistory() {
        XCTAssertTrue(ChatSurfaceSpec.ToolAccess.actions(surface: "target").readsChatHistory)
        XCTAssertTrue(ChatSurfaceSpec.ToolAccess.actionsWithoutContext(surface: "automation_editor").readsChatHistory)
        XCTAssertFalse(ChatSurfaceSpec.ToolAccess.actions(surface: "project").readsChatHistory)
        XCTAssertFalse(ChatSurfaceSpec.ToolAccess.draftOnly.readsChatHistory)
    }
}
