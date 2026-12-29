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

    /// The echo comes before the feed shows the turn: the next question waits for its answer, never refused as busy.
    func testAQuestionRightAfterAnEchoWaitsForTheAnswer() async {
        client.respond { _ in Self.applied(4) }
        await composer.ask("One", clientKey: "k1")
        client.respond { _ in Self.applied(6) }
        await composer.ask("Two", clientKey: "k2")
        XCTAssertEqual(turns.map(\.text), ["One"])
        XCTAssertEqual(composer.queued.map(\.preview), ["Two"])
        XCTAssertTrue(composer.awaitsStartedReply)
        run(4)
        XCTAssertFalse(composer.awaitsStartedReply)
        XCTAssertEqual(composer.queued.count, 1)
        end(4)
        for _ in 0..<1_000 where turns.count < 2 { await Task.yield() }
        XCTAssertEqual(turns.map(\.text), ["One", "Two"])
        assertTheFieldIsUntouched()
    }

    /// Both start and end of the turn come in one read, with an error: the question goes to the field, as any queue does.
    func testAQuestionBehindAnAnswerThatFailedJoinsTheField() async {
        composer.quotes = []
        composer.skill = nil
        client.respond { _ in Self.applied(4) }
        await composer.ask("One")
        await composer.ask("Two")
        end(4, status: ChatMessageStatus.error)
        XCTAssertTrue(composer.queued.isEmpty)
        XCTAssertEqual(turns.count, 1)
        XCTAssertEqual(composer.draft, "Two\n\nHalf a thought")
    }

    /// Behind a send on its way it is in the queue at once, and shares its luck.
    func testAQuestionBehindASendOnItsWay() async {
        composer.quotes = []
        composer.skill = nil
        for isTaken in [true, false] {
            composer.draft = "Half a thought"
            let before = turns.count
            let gate = Gate()
            client.respond { _ in
                await gate.wait()
                return isTaken ? Self.applied(4) : .refused(code: "invalid", message: "No.")
            }
            let one = Task { await self.composer.ask("One") }
            for _ in 0..<1_000 where turns.count == before { await Task.yield() }
            await composer.ask("Two")
            XCTAssertEqual(composer.queued.map(\.preview), ["Two"])
            await gate.release()
            _ = await one.value
            XCTAssertEqual(turns.count, before + 1, "only the first went")
            XCTAssertEqual(composer.queued.map(\.preview), isTaken ? ["Two"] : [])
            XCTAssertEqual(composer.draft, isTaken ? "Half a thought" : "Half a thought\n\nOne\n\nTwo")
            composer.returnQueueToField()
            end(4)
        }
    }

    /// Taken back while a Send is on its way, the question goes after the text being sent, which then leaves the field.
    func testAQuestionTakenBackBehindASendLeavesNoCopyOfIt() async throws {
        for isEdited in [true, false] {
            composer.draft = "typed"
            let before = turns.count
            let gate = Gate()
            client.respond { _ in
                await gate.wait()
                return Self.applied(4)
            }
            let send = Task { await self.composer.send() }
            for _ in 0..<1_000 where turns.count == before { await Task.yield() }
            await composer.ask("Two")
            if isEdited { composer.editQueued(try XCTUnwrap(composer.queued.first?.id)) } else { composer.returnQueueToField() }
            XCTAssertEqual(composer.draft, "typed\n\nTwo")
            await gate.release()
            _ = await send.value
            XCTAssertEqual(composer.draft.trimmingCharacters(in: .whitespacesAndNewlines), "Two")
        }
    }

    /// A card's answer or the artifact comments are on their way, after an earlier turn of this composer: the question
    /// waits for their reply, not the earlier one. Refused, it joins the field.
    func testAQuestionBehindACardAnswerOrCommentsWaitsForTheirReply() async {
        composer.quotes = []
        composer.skill = nil
        client.respond { _ in Self.applied(4) }
        await composer.ask("Earlier")
        end(4)
        for (isCard, isTaken) in [(true, true), (true, false), (false, true), (false, false)] {
            composer.draft = "Half a thought"
            let before = turns.count
            let gate = Gate()
            client.respond { _ in
                await gate.wait()
                return isTaken ? Self.applied(6) : .refused(code: "invalid", message: "No.")
            }
            let first = Task {
                if isCard { await self.composer.sendFixed("Yes") } else { _ = await self.composer.sendArtifactComments([1]) }
            }
            for _ in 0..<1_000 where turns.count == before { await Task.yield() }
            await composer.ask("Two")
            await gate.release()
            await first.value
            for _ in 0..<200 { await Task.yield() }
            XCTAssertEqual(turns.count, before + 1, "card \(isCard), taken \(isTaken): not sent into the turn just started")
            XCTAssertEqual(composer.queued.map(\.preview), isTaken ? ["Two"] : [])
            XCTAssertEqual(composer.draft, isTaken ? "Half a thought" : "Half a thought\n\nTwo")
            composer.returnQueueToField()
        }
    }

    /// A chat just opened may be answering: a question waits until its feed says so, and out of reach it joins the field.
    func testAQuestionWaitsForAFeedNotReadYet() async {
        for goesAway in [false, true] {
            conversation = ChatConversationModel(client: client, conversationID: 7, clock: ManualClock())
            composer = ChatComposerModel(conversation: conversation)
            client.respond { _ in Self.applied(6) }
            let before = turns.count
            await composer.ask("Two")
            XCTAssertEqual(turns.count, before)
            XCTAssertEqual(composer.queued.map(\.preview), ["Two"])
            if goesAway {
                conversation.reachability = .unavailable
                XCTAssertTrue(composer.queued.isEmpty)
                XCTAssertEqual(composer.draft, "Two")
                continue
            }
            run(4)
            XCTAssertEqual(composer.queued.count, 1)
            end(4)
            for _ in 0..<1_000 where turns.count == before { await Task.yield() }
            XCTAssertEqual(turns.count, before + 1)
        }
    }

    /// The owner's own Send is as it was: with the feed quiet it goes at once, also right after an echo.
    func testAnOrdinarySendDoesNotWaitForTheFeed() async {
        client.respond { _ in Self.applied(4) }
        let first = await composer.send()
        XCTAssertTrue(first)
        composer.draft = "And then?"
        XCTAssertFalse(composer.queuesSend)
        let second = await composer.send()
        XCTAssertTrue(second)
        XCTAssertEqual(turns.count, 2)
        XCTAssertTrue(composer.queued.isEmpty)
    }
}
