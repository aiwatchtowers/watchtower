import WatchtowerChatText
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// Messages that wait in the chat's queue around the accepted text of a brainstorm (TGT-BRIEF-03: "until the owner's
/// next message"). What counts is when the owner sent a message, not when it left the queue.
extension TargetChatViewModelTests {
    private typealias Rig = BrainstormFixture

    /// A brainstorm with a turn running (call 0), `before` queued behind it, and its text then accepted; `message` is
    /// sent while the end of the brainstorm is being saved.
    private func acceptedWhileWaiting(
        _ before: [String], _ service: ScriptedAIService, whileMarkIsSaved message: String? = nil
    ) async throws -> (rig: Rig, chat: TargetChatViewModel) {
        let rig = try Rig()
        addTeardownBlock { @MainActor in rig.cleanUp() }
        let chat = rig.chat(try rig.conversation(), service)
        let text = TargetActionCard(messageID: UUID(), action: ProposedAction(type: .updateIntent, reason: "r", text: "New"),
                                    state: .pending)
        chat.actionCards = [text]
        send("go", in: chat)
        await service.untilCalls(1)
        await chat.engine.started()
        for message in before { send(message, in: chat) }
        XCTAssertEqual(chat.engine.waiting.map(\.typed), before)
        if let message {
            rig.tower.beforeApply = { [weak self, weak chat] command in
                guard command == .chatSetBrainstorm else { return }
                await MainActor.run { if let chat { self?.send(message, in: chat) } }
            }
        }
        await chat.approve(text)
        rig.tower.beforeApply = nil
        XCTAssertEqual(try rig.stored().intent, "New")
        return (rig, chat)
    }

    private func send(_ text: String, in chat: TargetChatViewModel) {
        chat.inputText = text
        chat.send()
    }

    private func reply(_ text: String, to call: Int, of service: ScriptedAIService) {
        service.emit(.text(text), .turnComplete(text), .done, call: call)
        service.finish(call: call)
    }

    /// Call `call` sends `message` and is answered with an `execute` status change; the state of its card.
    private func executeCard(
        _ call: Int, sending message: String, _ service: ScriptedAIService, _ chat: TargetChatViewModel
    ) async throws -> TargetActionCard.State? {
        await service.untilCalls(call + 1)
        await chat.engine.started()
        XCTAssertTrue(service.calls[call].prompt.hasSuffix(message), service.calls[call].prompt)
        let cards = chat.actionCards.count
        reply(try Rig.block("update_status", ["status": "in_progress"], execute: true), to: call, of: service)
        await untilObserved { chat.actionCards.count > cards && chat.actionCards.last?.state != .pending || !chat.engine.isStreaming }
        await chat.engine.finished()
        XCTAssertEqual(chat.actionCards.count, cards + 1)
        return chat.actionCards.last?.state
    }

    private static let applied = TargetActionCard.State.applied("set status to in_progress")

    func testMessagesQueuedBeforeTheAcceptedTextDoNotEndTheWait() async throws {
        for before in [["first"], ["first", "second"]] {
            let service = ScriptedAIService()
            let (rig, chat) = try await acceptedWhileWaiting(before, service)
            reply("Looking.", to: 0, of: service)
            for (index, message) in before.enumerated() {
                let state = try await executeCard(index + 1, sending: message, service, chat)
                XCTAssertEqual(state, .pending, message)
            }
            XCTAssertEqual(try rig.stored().status, "todo")

            send("go on", in: chat)
            let state = try await executeCard(before.count + 1, sending: "go on", service, chat)
            XCTAssertEqual(state, Self.applied)
            await rig.settle(chat)
        }
    }

    /// Of one queue, the message sent after the text ends the wait, not the older one ahead of it.
    func testAMessageQueuedAfterTheAcceptedTextEndsTheWait() async throws {
        let service = ScriptedAIService()
        let (rig, chat) = try await acceptedWhileWaiting(["before"], service)
        send("after", in: chat)
        XCTAssertEqual(chat.engine.waiting.map(\.typed), ["before", "after"])
        reply("Looking.", to: 0, of: service)

        let older = try await executeCard(1, sending: "before", service, chat)
        XCTAssertEqual(older, .pending)
        XCTAssertEqual(try rig.stored().status, "todo")
        let newer = try await executeCard(2, sending: "after", service, chat)
        XCTAssertEqual(newer, Self.applied)
        await rig.settle(chat)
    }

    /// Sent while the end of the brainstorm is still being saved, it is a message after the text all the same.
    func testAMessageQueuedWhileTheMarkIsSavedEndsTheWait() async throws {
        let service = ScriptedAIService()
        let (rig, chat) = try await acceptedWhileWaiting(["before"], service, whileMarkIsSaved: "during")
        XCTAssertEqual(chat.engine.waiting.map(\.typed), ["before", "during"])
        reply("Looking.", to: 0, of: service)

        let older = try await executeCard(1, sending: "before", service, chat)
        XCTAssertEqual(older, .pending)
        let newer = try await executeCard(2, sending: "during", service, chat)
        XCTAssertEqual(newer, Self.applied)
        await rig.settle(chat)
    }

    /// Pulled back to the field, by Edit or by Stop, and sent again after the text, it is a new message.
    func testAMessagePulledBackAndSentAfterTheAcceptedTextEndsTheWait() async throws {
        for byStop in [false, true] {
            let service = ScriptedAIService()
            let (rig, chat) = try await acceptedWhileWaiting(["before"], service)
            if byStop {
                chat.engine.stop()
                await rig.settle(chat)
            } else {
                chat.engine.editWaiting(id: try XCTUnwrap(chat.engine.waiting.first).id)
            }
            XCTAssertEqual(chat.inputText, "before")
            chat.send()
            if !byStop { reply("Looking.", to: 0, of: service) }

            let state = try await executeCard(1, sending: "before", service, chat)
            XCTAssertEqual(state, Self.applied, "by Stop: \(byStop)")
            await rig.settle(chat)
        }
    }

    /// No accepted text: a queued message's `execute` applies as in any chat.
    func testQueuedMessagesApplyWithNoAcceptedText() async throws {
        let rig = try Rig()
        addTeardownBlock { @MainActor in rig.cleanUp() }
        let service = ScriptedAIService()
        let chat = rig.chat(try rig.conversation(.none), service)
        send("go", in: chat)
        await service.untilCalls(1)
        await chat.engine.started()
        send("next", in: chat)
        reply("Looking.", to: 0, of: service)

        let state = try await executeCard(1, sending: "next", service, chat)
        XCTAssertEqual(state, Self.applied)
        await rig.settle(chat)
    }
}
