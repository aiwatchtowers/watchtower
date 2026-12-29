import ChatWire
import WatchtowerChatText
import XCTest
@testable import ChatUI

/// A question asked from outside the chat (`ask`) goes as a message of its own: the field keeps what the owner typed.
@MainActor
final class ChatComposerAskTests: XCTestCase {
    private var client: FakeChatClient!
    private var conversation: ChatConversationModel!
    private var composer: ChatComposerModel!
    private var started: [String: Int64] = [:]

    override func setUp() async throws {
        client = FakeChatClient()
        conversation = ChatConversationModel(client: client, conversationID: 7, clock: ManualClock())
        composer = ChatComposerModel(conversation: conversation)
        composer.onTurnStarted = { [weak self] key, turn in self?.started[key] = turn.userMessageID }
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [ChatUIFixtures.message(2, text: "Hi.")])))
        composer.draft = "Half a thought"
        composer.quotes = [ChatQuoteDraft(quote: "Q3 is late", comment: "")]
        composer.skill = "review"
    }

    override func tearDown() async throws {
        conversation.stop()
    }

    private var turns: [ChatTurnRequest] {
        client.ops.compactMap { op in
            guard case .turn(let request) = op else { return nil }
            return request
        }
    }

    nonisolated private static func applied(_ reply: Int64) -> ChatEcho {
        .applied(.turn(ChatTurnStarted(userMessageID: reply - 1, assistantMessageID: reply, turnID: "t\(reply)")))
    }

    private func run(_ reply: Int64) {
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(
            messages: [ChatUIFixtures.message(reply, status: ChatMessageStatus.partial)],
            lease: ChatFeed.Lease(owner: "hub", turnID: "t\(reply)"))))
    }

    private func end(_ reply: Int64, status: String = ChatMessageStatus.complete) {
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [ChatUIFixtures.message(reply, text: "Done.", status: status)])))
    }

    private func assertTheFieldIsUntouched(line: UInt = #line) {
        XCTAssertEqual(composer.draft, "Half a thought", line: line)
        XCTAssertEqual(composer.quotes.map(\.quote), ["Q3 is late"], line: line)
        XCTAssertEqual(composer.skill, "review", line: line)
    }

    func testAQuestionGoesAloneAndLeavesTheField() async throws {
        client.respond { _ in Self.applied(4) }
        let sent = await composer.ask("What is a target for?", screenContext: "screen", clientKey: "k1")
        XCTAssertTrue(sent)
        let turn = try XCTUnwrap(turns.first)
        XCTAssertEqual(turns.count, 1)
        XCTAssertEqual(turn.text, "What is a target for?")
        XCTAssertEqual(turn.screenContext, "screen")
        XCTAssertEqual(turn.clientKey, "k1")
        XCTAssertNil(turn.compose, "the field's skill is the field's")
        XCTAssertEqual(started, ["k1": 3])
        assertTheFieldIsUntouched()
    }

    func testAQuestionWaitsBehindARunningAnswer() async {
        run(4)
        let sent = await composer.ask("What is a target for?", clientKey: "k1")
        XCTAssertFalse(sent)
        XCTAssertTrue(turns.isEmpty)
        XCTAssertEqual(composer.queued.map(\.preview), ["What is a target for?"])
        assertTheFieldIsUntouched()

        client.respond { _ in Self.applied(6) }
        end(4)
        for _ in 0..<1_000 where started.isEmpty { await Task.yield() }
        XCTAssertEqual(turns.map(\.text), ["What is a target for?"])
        XCTAssertEqual(started, ["k1": 5])
        assertTheFieldIsUntouched()
    }

    /// Out of reach, or refused: after the text in the field, and it never goes by itself.
    func testAQuestionThatDoesNotGoJoinsTheField() async {
        composer.quotes = []
        composer.skill = nil
        conversation.reachability = .unavailable
        await composer.ask("What is a target for?")
        XCTAssertEqual(composer.draft, "Half a thought\n\nWhat is a target for?")
        XCTAssertTrue(composer.queued.isEmpty)
        conversation.reachability = .connected
        for _ in 0..<50 { await Task.yield() }
        XCTAssertTrue(client.ops.isEmpty)

        composer.draft = ""
        client.respond { _ in .refused(code: "busy", message: "") }
        await composer.ask("How do I split it?")
        XCTAssertEqual(composer.draft, "How do I split it?")
        XCTAssertEqual(composer.notice, ChatConversationModel.busyLine)
    }

    /// The unsent question, sent from the field as it is, is still that question.
    func testAnUnsentQuestionKeepsItsNameInTheField() async {
        composer.draft = ""
        composer.quotes = []
        composer.skill = nil
        conversation.reachability = .unavailable
        await composer.ask("What is a target for?", clientKey: "k1")
        conversation.reachability = .connected
        client.respond { _ in Self.applied(4) }
        await composer.send()
        XCTAssertEqual(turns.map(\.clientKey), ["k1"])
        XCTAssertEqual(started, ["k1": 3])
    }

    /// The chat was left while the question was on its way, and it did not go: the shell gets it.
    func testAQuestionRefusedAfterTheChatWasLeftGoesToTheShell() async {
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .refused(code: "busy", message: "")
        }
        var returned: [String] = []
        composer.onLateReturn = { returned.append($0.text) }
        let ask = Task { await composer.ask("What is a target for?") }
        _ = await client.nextOp()
        composer.leave()
        await gate.release()
        _ = await ask.value
        XCTAssertEqual(returned, ["What is a target for?"])
    }

    func testSendSettledWaitsForTheSendOnItsWay() async {
        await composer.sendSettled()
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return Self.applied(4)
        }
        let send = Task { await composer.send() }
        _ = await client.nextOp()
        let settled = Task { await composer.sendSettled() }
        XCTAssertTrue(composer.isSending)
        await gate.release()
        await settled.value
        XCTAssertFalse(composer.isSending)
        _ = await send.value
    }
}
