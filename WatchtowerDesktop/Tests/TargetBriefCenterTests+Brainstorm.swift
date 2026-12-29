import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// How a brainstorm starts (quiet start, plan Task 16): the mark is written
/// before the first message, on a chat nobody else took.
extension TargetBriefCenterTests {
    private static let text = "Prepare the client demo\n\nShow the new report."

    private struct NoProvider: LocalizedError {
        var errorDescription: String? { "No AI provider is connected" }
    }

    private func rig() throws -> BrainstormFixture {
        let rig = try BrainstormFixture()
        addTeardownBlock { @MainActor in rig.cleanUp() }
        return rig
    }

    /// The app's own wiring over the target's chat container.
    private func wired(
        _ rig: BrainstormFixture, _ service: @escaping () -> any AIServiceProtocol
    ) async -> (TargetBriefCenter, TargetAssistantViewModel) {
        let assistant = TargetAssistantViewModel(
            target: rig.target, viewModel: rig.targets, dbManager: rig.manager, writes: ChatWrites(tower: rig.tower)
        ) { rig.chat($0, service()) }
        _ = await assistant.readyChat()
        let center = TargetBriefCenter()
        center.watchPause = { await Task.yield() }
        center.wire { _ in assistant }
        return (center, assistant)
    }

    private func brainstorm(_ center: TargetBriefCenter, _ rig: BrainstormFixture, _ text: String = text) async {
        center.startBrief(target: rig.target, text: text, brainstorm: true)
        await center.task?.value
    }

    /// The mark is there before the message, and an ordinary brief writes none.
    func testBrainstormWritesTheMarkBeforeTheFirstMessage() async throws {
        let rig = try rig()
        let (center, assistant) = await wired(rig) { BrainstormFixture.service(["What must the client see?"]) }
        let id = try XCTUnwrap(assistant.activeConversationID)
        await brainstorm(center, rig)

        XCTAssertEqual(try rig.mark(id), "open")
        XCTAssertEqual(assistant.activeChat?.brainstorm, .open)
        XCTAssertEqual(try rig.messages(id, role: "user"), [Self.text])
        XCTAssertEqual(rig.tower.calls(.chatSetBrainstorm).map { $0["state"] as? String }, ["open"])

        let plain = try self.rig()
        let (ordinary, chats) = await wired(plain) { BrainstormFixture.service(["ok"]) }
        ordinary.startBrief(target: plain.target, text: Self.text)
        await ordinary.task?.value
        XCTAssertEqual(try plain.mark(XCTUnwrap(chats.activeConversationID)), "")
    }

    func testSecondBrainstormOpensANewChat() async throws {
        let rig = try rig()
        let (center, assistant) = await wired(rig) { BrainstormFixture.service(["What must the client see?"]) }
        let first = try XCTUnwrap(assistant.activeConversationID)
        await brainstorm(center, rig)
        try rig.execute("UPDATE chat_conversations SET brainstorm = 'accepted' WHERE id = \(first)")

        await brainstorm(center, rig)

        let second = try XCTUnwrap(assistant.activeConversationID)
        XCTAssertNotEqual(first, second)
        XCTAssertEqual(try rig.mark(first), "accepted", "the first chat's mark does not change")
        XCTAssertEqual(try rig.mark(second), "open")
        XCTAssertEqual(try rig.conversations().map(\.title), ["Brainstorm", "Brainstorm 2"])
    }

    /// D14: the retry keeps the open mark and does not write it again. Ended
    /// by the owner, the old chat is an ordinary one: a new tab.
    func testBrainstormRetryKeepsTheOpenMark() async throws {
        for ended in [false, true] {
            let rig = try rig()
            var service: any AIServiceProtocol = MockClaudeService(error: NoProvider())
            // The container is made again per press: the app was restarted.
            let (center, before) = await wired(rig) { service }
            let first = try XCTUnwrap(before.activeConversationID)
            await brainstorm(center, rig)
            XCTAssertEqual(center.phase(for: rig.target.id),
                           .failed(targetID: rig.target.id, message: "No AI provider is connected"))
            XCTAssertEqual(try rig.mark(first), "open")
            if ended { await before.activeChat?.endBrainstorm() }
            let writes = rig.tower.calls(.chatSetBrainstorm).count

            service = BrainstormFixture.service(["What must the client see?"])
            let (again, after) = await wired(rig) { service }
            await brainstorm(again, rig)

            XCTAssertEqual(try rig.conversations().count, ended ? 2 : 1)
            XCTAssertEqual(try rig.mark(first), ended ? "" : "open")
            XCTAssertEqual(rig.tower.calls(.chatSetBrainstorm).count, writes + (ended ? 1 : 0))
            XCTAssertEqual(after.activeChat?.brainstorm, .open)
            XCTAssertEqual(try rig.messages(XCTUnwrap(after.activeConversationID), role: "user"), [Self.text])
        }
    }

    /// The write fails: no message goes out, the box stays as it was, the
    /// reason is shown; Brainstorm again works.
    func testFailedMarkSendsNothing() async throws {
        let rig = try rig()
        let mock = BrainstormFixture.service(["What must the client see?"])
        let (center, assistant) = await wired(rig) { mock }
        let chat = try XCTUnwrap(assistant.activeChat)
        chat.inputText = "half-typed draft"
        rig.tower.refuse(.chatSetBrainstorm, with: "The daemon is not running.")

        await brainstorm(center, rig)

        XCTAssertEqual(center.phase(for: rig.target.id), .failed(
            targetID: rig.target.id, message: "The daemon is not running. Press Brainstorm again."))
        XCTAssertTrue(mock.prompts.isEmpty)
        XCTAssertEqual(chat.inputText, "half-typed draft")
        XCTAssertTrue(chat.messages.isEmpty)
        XCTAssertEqual(chat.brainstorm, .none)
        XCTAssertEqual(try rig.conversations().count, 1)

        rig.tower.refuse(.chatSetBrainstorm, with: nil)
        await brainstorm(center, rig)
        XCTAssertEqual(mock.prompts, [Self.text])
        XCTAssertEqual(chat.inputText, "half-typed draft")
        XCTAssertEqual(chat.brainstorm, .open)
        XCTAssertEqual(center.phase(for: rig.target.id), .idle)
    }

    /// A send that failed after the mark put the text into the box. The next
    /// press takes that copy out only once its mark is written.
    func testFailedMarkLeavesAnEarlierCopyInTheBox() async throws {
        let rig = try rig()
        let mock = BrainstormFixture.service(["What must the client see?"])
        let (center, assistant) = await wired(rig) { mock }
        let chat = try XCTUnwrap(assistant.activeChat)
        try rig.execute("""
            CREATE TRIGGER fail_owner_row BEFORE INSERT ON chat_messages BEGIN SELECT RAISE(ABORT, 'disk full'); END
            """)
        await brainstorm(center, rig)
        XCTAssertEqual(chat.inputText, Self.text)
        XCTAssertEqual(chat.brainstorm, .open, "a brainstorm's text lies in a box only where the mark is open")
        try rig.execute("DROP TRIGGER fail_owner_row")

        rig.tower.refuse(.chatSetBrainstorm, with: "The daemon is not running.")
        await brainstorm(center, rig)
        XCTAssertEqual(chat.inputText, Self.text, "the box stays as it was")

        rig.tower.refuse(.chatSetBrainstorm, with: nil)
        await brainstorm(center, rig)
        XCTAssertEqual(chat.inputText, "")
        XCTAssertEqual(mock.prompts, [Self.text])
    }

    /// The owner writes in the empty chat while the brainstorm is being
    /// started in it, before or after Go wrote the mark.
    func testChatTakenMeanwhileOpensANewTab() async throws {
        let rig = try rig()
        let owner = MockClaudeService(events: [.sessionID("s1"), .text("Looking")], thenAwaitsRelease: true)
        defer { owner.release() }
        let brainstormed = BrainstormFixture.service(["What must the client see?"])
        var services: [any AIServiceProtocol] = [owner, brainstormed]
        let (center, assistant) = await wired(rig) { services.removeFirst() }
        let taken = try XCTUnwrap(assistant.activeChat)
        let first = try XCTUnwrap(assistant.activeConversationID)
        rig.tower.beforeApply = { @Sendable command in
            guard command == .chatSetBrainstorm else { return }
            await MainActor.run {
                guard !taken.isStreaming else { return }
                taken.inputText = "Find the numbers"
                taken.send()
                taken.inputText = "and a draft"
            }
            await taken.engine.started()
        }

        await brainstorm(center, rig)

        let second = try XCTUnwrap(assistant.activeConversationID)
        XCTAssertNotEqual(first, second)
        XCTAssertEqual(try rig.mark(first), "")
        XCTAssertEqual(taken.brainstorm, .none)
        XCTAssertEqual(taken.inputText, "and a draft")
        XCTAssertTrue(taken.isStreaming, "the owner's reply goes on")
        XCTAssertEqual(owner.prompts, ["Find the numbers"])
        XCTAssertEqual(try rig.mark(second), "open")
        XCTAssertEqual(brainstormed.prompts, [Self.text])
        XCTAssertEqual(center.phase(for: rig.target.id), .idle)
        owner.release()
        await rig.settle(taken)
    }

    /// The owner's turn started while the mark was being written, too late for
    /// Go to see its message: the mark is taken back, unless the chat had it.
    func testAMarkThatLandedOnATakenChatIsTakenBack() async throws {
        for before in [BrainstormState.none, .open] { try await assertTakenChatKeeps(before) }
    }

    private func assertTakenChatKeeps(_ before: BrainstormState) async throws {
        let rig = try rig()
        let id = try rig.conversation(before)
        let chat = rig.chat(id, MockClaudeService(events: [.text("Looking")], thenHangs: true))
        rig.tower.beforeApply = { @Sendable command in
            guard command == .chatSetBrainstorm else { return }
            // Sent, its rows not written yet.
            await MainActor.run {
                guard !chat.isStreaming else { return }
                chat.inputText = "Find the numbers"
                chat.send()
            }
        }
        let opening = await chat.openBrainstorm()
        XCTAssertEqual(opening, .taken)
        XCTAssertEqual(try rig.mark(id), before.rawValue)
        XCTAssertEqual(chat.brainstorm, before)
        chat.stop()
        await chat.engine.finished()
    }

    func testChatTakenTwiceSendsNothingAndFillsNoBox() async throws {
        let rig = try rig()
        let owner = MockClaudeService(events: [.sessionID("s1"), .text("Looking")], thenAwaitsRelease: true)
        defer { owner.release() }
        let (center, assistant) = await wired(rig) { owner }
        rig.tower.beforeApply = { @Sendable command in
            guard command == .chatSetBrainstorm else { return }
            let taken = await MainActor.run { () -> TargetChatViewModel? in
                guard let chat = assistant.activeChat, !chat.isStreaming else { return nil }
                chat.inputText = "Find the numbers"
                chat.send()
                return chat
            }
            await taken?.engine.started()
        }

        await brainstorm(center, rig)

        guard case .failed(_, let message) = center.phase(for: rig.target.id) else {
            return XCTFail("expected .failed, got \(center.phase(for: rig.target.id))")
        }
        XCTAssertTrue(message.hasSuffix("Press Brainstorm again."), message)
        XCTAssertEqual(owner.prompts, ["Find the numbers", "Find the numbers"], "only the owner's own messages")
        for conversation in try rig.conversations() {
            XCTAssertEqual(try rig.mark(conversation.id), "")
            XCTAssertEqual(assistant.loadedChat(conversation.id)?.inputText, "")
        }
        XCTAssertEqual(try rig.conversations().count, 2)
        owner.release()
        for conversation in assistant.conversations {
            if let chat = assistant.loadedChat(conversation.id) { await rig.settle(chat) }
        }
    }
}
