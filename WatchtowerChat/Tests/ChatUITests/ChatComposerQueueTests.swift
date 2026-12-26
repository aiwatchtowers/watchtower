import ChatWire
import WatchtowerChatText
import XCTest
@testable import ChatUI

/// Send while the assistant answers: the composer queues the message and sends it when the running turn ends
/// normally, one per turn, in order; a Stop, a failure, a refusal or a lost chat puts the queue back in the field.
@MainActor
final class ChatComposerQueueTests: XCTestCase {
    private var client: FakeChatClient!
    private var conversation: ChatConversationModel!
    private var composer: ChatComposerModel!

    private static let owner = ChatUIFixtures.message(3, role: "user", text: "Q")

    override func setUp() async throws {
        client = FakeChatClient()
        conversation = ChatConversationModel(client: client, conversationID: 7, clock: ManualClock())
        composer = ChatComposerModel(conversation: conversation)
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [ChatUIFixtures.message(2, text: "Hi.")])))
    }

    override func tearDown() async throws {
        conversation.stop()
    }

    // MARK: - Helpers

    /// A turn runs (started by `owner`'s device: the lease names it).
    private func startTurn(_ reply: Int64 = 4, owner: String = "desktop") {
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(
            messages: [Self.owner, ChatUIFixtures.message(reply, status: ChatMessageStatus.partial)],
            lease: ChatFeed.Lease(owner: owner, turnID: "t\(reply)")
        )))
        XCTAssertTrue(conversation.isTurnRunning)
    }

    /// The running turn ends with its reply in `status`.
    private func endTurn(_ reply: Int64 = 4, status: String = ChatMessageStatus.complete) {
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(
            messages: [Self.owner, ChatUIFixtures.message(reply, text: "Done.", status: status)]
        )))
        XCTAssertFalse(conversation.isTurnRunning)
    }

    /// The running turn ends through the events a live feed sends, in the engine's order (`chatengine`
    /// `Subscription.update`): the reply's final upsert, then the lease-clearing conversation update.
    private func endTurnByEvents(_ reply: Int64 = 4, status: String = ChatMessageStatus.complete) {
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(reply, text: "Done.", status: status)))
        conversation.store.apply(.conversation(ChatUIFixtures.feed(messages: []).conversation))
        XCTAssertFalse(conversation.isTurnRunning)
    }

    private func queue(_ text: String) async {
        composer.draft = text
        let sent = await composer.send()
        XCTAssertFalse(sent, "a queued message is not sent yet")
    }

    private func turnRequests() -> [ChatTurnRequest] {
        client.ops.compactMap { op in
            guard case .turn(let request) = op else { return nil }
            return request
        }
    }

    /// Lets the main actor run the composer's queued send until `condition` holds.
    private func until(_ condition: @autoclosure () -> Bool, _ message: String) async {
        for _ in 0..<1_000 where !condition() { await Task.yield() }
        XCTAssertTrue(condition(), message)
    }

    /// Gives a queued send that should not happen the main actor's turns to happen.
    private func settle() async {
        for _ in 0..<50 { await Task.yield() }
    }

    nonisolated private static func started(_ reply: Int64) -> ChatEcho {
        .applied(.turn(ChatTurnStarted(userMessageID: reply - 1, assistantMessageID: reply, turnID: "t\(reply)")))
    }

    // MARK: - Queueing

    func testSendWhileAnotherDevicesTurnRunsQueuesAndClearsTheField() async {
        startTurn(owner: "phone")
        composer.draft = "And the budget?"
        composer.quotes = [ChatQuoteDraft(quote: "Q3 is late", comment: "")]
        composer.skill = "review"
        XCTAssertTrue(composer.canSend, "Send is on while a turn runs: it queues")
        XCTAssertTrue(composer.queuesSend)

        let sent = await composer.send()

        XCTAssertFalse(sent)
        XCTAssertTrue(client.ops.isEmpty, "nothing goes to the engine while the turn runs")
        XCTAssertEqual(composer.queued.count, 1)
        XCTAssertEqual(composer.queued.first?.preview,
                       ChatQuoteReply.compose(quotes: [ChatQuoteDraft(quote: "Q3 is late", comment: "")], typed: "And the budget?"))
        XCTAssertEqual(composer.draft, "")
        XCTAssertTrue(composer.quotes.isEmpty)
        XCTAssertNil(composer.skill)
        XCTAssertFalse(composer.canSend, "an empty field has nothing to send")
    }

    func testRoundButtonIsSendWithTextAndStopWithAnEmptyFieldWhileAnswering() {
        startTurn()
        composer.draft = ""
        XCTAssertEqual(ComposerButtonMode.resolve(isStreaming: conversation.isTurnRunning, sendWhileStreaming: true,
                                                  canSend: composer.canSend, canStop: conversation.canStop),
                       .stopButton(active: true))
        composer.draft = "next"
        XCTAssertEqual(ComposerButtonMode.resolve(isStreaming: conversation.isTurnRunning, sendWhileStreaming: true,
                                                  canSend: composer.canSend, canStop: conversation.canStop),
                       .sendButton(active: true))
    }

    func testEditingWhileATurnRunsIsNotQueued() async {
        startTurn()
        composer.editing = 3
        composer.draft = "Q, reworded"
        XCTAssertFalse(composer.queuesSend)
        XCTAssertFalse(composer.canSend, "an edit waits for the turn, as before")
        await composer.send()
        XCTAssertTrue(composer.queued.isEmpty)
        XCTAssertTrue(client.ops.isEmpty)
        XCTAssertEqual(composer.draft, "Q, reworded")
    }

    // MARK: - Sending at the turn's end

    func testQueuedMessagesSendOnePerTurnInOrderWhenTurnsEnd() async {
        startTurn()
        await queue("First")
        await queue("Second")
        client.respond { _ in Self.started(6) }

        endTurn()

        await until(composer.queued.count == 1, "the first queued message left the queue once applied")
        XCTAssertEqual(turnRequests().map(\.text), ["First"], "one queued message per turn")
        XCTAssertEqual(composer.queued.first?.preview, "Second")
        XCTAssertEqual(turnRequests().first?.draft?.text, "First")

        startTurn(6)
        XCTAssertEqual(turnRequests().count, 1, "the second waits for that turn's end")
        client.respond { _ in Self.started(8) }
        endTurn(6)

        await until(composer.queued.isEmpty, "the second went at the next turn's end")
        XCTAssertEqual(turnRequests().map(\.text), ["First", "Second"])
        XCTAssertEqual(Set(turnRequests().map(\.clientKey)).count, 2, "each queued send has its own client key")
        XCTAssertEqual(composer.draft, "")
    }

    func testQueuedMessageStaysQueuedUntilItsEchoIsApplied() async {
        startTurn()
        await queue("Later")
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return Self.started(6)
        }
        endTurn()
        _ = await client.nextOp()
        XCTAssertEqual(composer.queued.count, 1, "CHAT-01: it leaves the queue only once applied")
        XCTAssertTrue(composer.queued.first?.isSending ?? false)
        composer.removeQueued(composer.queued[0].id)
        XCTAssertEqual(composer.queued.count, 1, "the message on its way cannot be removed")
        await gate.release()
        await until(composer.queued.isEmpty, "applied")
    }

    /// An applied send takes out only the quotes it carried: one added while it was on its way stays for the next.
    func testQuoteAddedWhileASendIsOnItsWayStays() async {
        composer.addQuote("the plan")
        composer.draft = "Why?"
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return Self.started(6)
        }
        let send = Task { await composer.send() }
        _ = await client.nextOp()
        composer.addQuote("the budget")
        await gate.release()
        let sent = await send.value
        XCTAssertTrue(sent)
        XCTAssertFalse(turnRequests().first?.text.contains("the budget") ?? true, "it was not in the sent turn")
        XCTAssertEqual(composer.quotes.map(\.quote), ["the budget"], "the sent quote left, the new one stayed")
        XCTAssertEqual(composer.draft, "")
    }

    func testQueuedMessageCarriesItsQuotesAttachmentsMentionsSkillAndRouting() async {
        client.respond { _ in .applied(.attachment(id: 41)) }
        await composer.attach(.path("/tmp/notes.txt"))
        startTurn()
        composer.draft = "See @Anna"
        composer.mentions = [ChatCompose.Mention(kind: "person", id: "U1", label: "Anna")]
        composer.quotes = [ChatQuoteDraft(quote: "the plan", comment: "")]
        composer.skill = "review"
        composer.routing = ChatRouting(mode: "pinned", provider: "claude", model: "opus")
        await composer.send()
        XCTAssertTrue(composer.attachments.isEmpty)
        composer.routing = nil
        client.respond { _ in Self.started(6) }

        endTurn()

        await until(composer.queued.isEmpty, "sent")
        let request = try? XCTUnwrap(turnRequests().first)
        XCTAssertEqual(request?.attachmentIDs, [41])
        XCTAssertEqual(request?.compose, ChatCompose(skill: "review", mentions: [
            ChatCompose.Mention(kind: "person", id: "U1", label: "Anna")
        ]))
        XCTAssertEqual(request?.routing, ChatRouting(mode: "pinned", provider: "claude", model: "opus"))
        XCTAssertEqual(request?.draft?.quotes, ["the plan"])
        let quoted = ChatQuoteReply.compose(quotes: [ChatQuoteDraft(quote: "the plan", comment: "")], typed: "See @Anna")
        XCTAssertEqual(request?.text, quoted)
    }

    // MARK: - The engine's statuses (a live reply is `partial` under the lease)

    /// The engine's order: the reply's final upsert while the lease still holds sends nothing; the lease-clearing
    /// update then sends the queue.
    func testTheEnginesOrderReplyThenLeaseSendsTheQueue() async {
        startTurn()
        await queue("Next")
        client.respond { _ in Self.started(6) }
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(4, text: "Done.")))
        await settle()
        XCTAssertTrue(turnRequests().isEmpty, "the lease still holds")
        XCTAssertEqual(composer.queued.count, 1)
        conversation.store.apply(.conversation(ChatUIFixtures.feed(messages: []).conversation))
        await until(composer.queued.isEmpty, "sent once the lease cleared")
        XCTAssertEqual(turnRequests().map(\.text), ["Next"])
    }

    /// Stopped elsewhere: the lease goes and the reply stays `partial` (a stop may send no final upsert). With the
    /// lease gone the status is final, so the queue comes back at once.
    func testAPartialReplyWithTheLeaseGoneIsAStop() async {
        startTurn()
        await queue("Next")
        conversation.store.apply(.conversation(ChatUIFixtures.feed(messages: []).conversation))
        await until(composer.draft == "Next", "back in the field")
        XCTAssertTrue(turnRequests().isEmpty)
        XCTAssertEqual(composer.line, ChatComposerModel.queueReturnedLine)
    }

    /// The head's turn starts while more wait, its lease and live reply arriving as separate events in the engine's
    /// order (the lease first; an engine from before the queue sent it first too): the rest stays queued and goes
    /// after the head's turn ends.
    func testTheHeadsTurnStartingKeepsTheRestQueued() async {
        startTurn()
        await queue("A")
        await queue("B")
        client.respond { _ in Self.started(6) }
        endTurnByEvents()
        await until(composer.queued.count == 1, "A applied")
        let leased = ChatUIFixtures.feed(messages: [], lease: ChatFeed.Lease(owner: "desktop", turnID: "t6")).conversation
        conversation.store.apply(.conversation(leased))
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(5, role: "user", text: "A")))
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(6, status: ChatMessageStatus.partial)))
        await settle()
        XCTAssertEqual(composer.queued.map(\.preview), ["B"])
        XCTAssertEqual(composer.draft, "")
        XCTAssertNil(composer.notice)
        client.respond { _ in Self.started(8) }
        endTurnByEvents(6)
        await until(composer.queued.isEmpty, "B sent")
        XCTAssertEqual(turnRequests().map(\.text), ["A", "B"])
    }

    /// The head's own turn starts and is stopped inside one feed batch: its lease is never seen, only its reply,
    /// already `partial`. The echo named that reply, so it is a stop: the rest comes back with the line.
    func testTheHeadsOwnTurnStoppedInsideOneBatchPutsTheRestBack() async {
        startTurn()
        await queue("A")
        await queue("B")
        client.respond { _ in Self.started(6) }
        endTurnByEvents()
        await until(composer.queued.count == 1, "A applied")
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(5, role: "user", text: "A")))
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(6, text: "Half", status: ChatMessageStatus.partial)))
        await until(composer.draft == "B", "B back in the field")
        XCTAssertTrue(composer.queued.isEmpty)
        XCTAssertEqual(composer.line, ChatComposerModel.queueReturnedLine)
        XCTAssertEqual(turnRequests().map(\.text), ["A"])
    }

    func testTheQueueFormsBehindTheLivePartialReply() async {
        startTurn()
        await queue("Next")
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(4, text: "Streaming", status: ChatMessageStatus.partial)))
        await settle()
        XCTAssertTrue(turnRequests().isEmpty)
        client.respond { _ in Self.started(6) }
        endTurnByEvents()
        await until(composer.queued.isEmpty, "sent after the live reply completed")
        XCTAssertEqual(turnRequests().map(\.text), ["Next"])
    }

    // MARK: - The turn's end, however the feed shows it

    func testTurnEndThroughLiveEventsSendsTheQueue() async {
        startTurn()
        await queue("Next")
        client.respond { _ in Self.started(6) }
        endTurnByEvents()
        await until(composer.queued.isEmpty, "sent")
        XCTAssertEqual(turnRequests().map(\.text), ["Next"])
    }

    func testFailedTurnThroughLiveEventsPutsTheQueueBack() async {
        startTurn()
        await queue("Next")
        endTurnByEvents(status: ChatMessageStatus.error)
        await settle()
        XCTAssertTrue(turnRequests().isEmpty)
        XCTAssertEqual(composer.draft, "Next")
        XCTAssertEqual(composer.line, ChatComposerModel.queueReturnedLine)
    }

    func testAStreamingUpsertSendsNothing() async {
        startTurn()
        await queue("Next")
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(4, text: "Half an answer", status: ChatMessageStatus.partial)))
        await settle()
        XCTAssertTrue(client.ops.isEmpty)
        XCTAssertEqual(composer.queued.count, 1)
    }

    /// The queued turn runs and ends in the feed before its own echo arrives: the next one still goes.
    func testQueuedTurnEndingBeforeItsEchoStillSendsTheNext() async {
        startTurn()
        await queue("First")
        await queue("Second")
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return Self.started(6)
        }
        client.respond { _ in Self.started(8) }
        endTurn()
        _ = await client.nextOp()
        startTurn(6)
        endTurn(6)
        await settle()
        XCTAssertEqual(turnRequests().count, 1, "the second waits for the first's echo")
        await gate.release()
        await until(composer.queued.isEmpty, "the second went once the first's echo settled")
        XCTAssertEqual(turnRequests().map(\.text), ["First", "Second"])
    }

    /// Echo first, then the queued turn in the feed.
    func testQueuedTurnEndingAfterItsEchoSendsTheNext() async {
        startTurn()
        await queue("First")
        await queue("Second")
        client.respond { _ in Self.started(6) }
        client.respond { _ in Self.started(8) }
        endTurn()
        await until(composer.queued.count == 1, "first applied")
        endTurnByEvents(6)
        await until(composer.queued.isEmpty, "second sent")
        XCTAssertEqual(turnRequests().map(\.text), ["First", "Second"])
    }

    /// A snapshot that holds the whole queued turn (never seen running) still lets the next one go.
    func testCoalescedSnapshotOfTheQueuedTurnSendsTheNext() async {
        startTurn()
        await queue("First")
        await queue("Second")
        client.respond { _ in Self.started(6) }
        client.respond { _ in Self.started(8) }
        endTurn()
        await until(composer.queued.count == 1, "first applied")
        XCTAssertEqual(turnRequests().count, 1, "the queued turn's reply is not in yet")
        endTurn(6)
        await until(composer.queued.isEmpty, "second sent")
        XCTAssertEqual(turnRequests().map(\.text), ["First", "Second"])
    }

    // MARK: - Files still attaching when Send queues

    /// Sends with a file still attaching (its `attach` waits behind `gate`); returns the send's task.
    private func queueWhileAttaching(_ text: String, gate: Gate) async -> Task<Void, Never> {
        client.respond { _ in
            await gate.wait()
            return .applied(.attachment(id: 51))
        }
        let attach = Task { await composer.attach(.path("/tmp/plan.txt")) }
        _ = await client.nextOp()
        composer.draft = text
        let send = Task { await composer.send() }
        await until(composer.isWaitingForAttachments, "the queued send waits for the file")
        return Task {
            await attach.value
            _ = await send.value
        }
    }

    func testStopDuringTheFileWaitKeepsTheMessageInTheField() async {
        startTurn()
        let gate = Gate()
        let done = await queueWhileAttaching("With the plan", gate: gate)
        await conversation.cancelTurn()
        await gate.release()
        await done.value
        endTurn(status: ChatMessageStatus.partial)
        await settle()
        XCTAssertTrue(composer.queued.isEmpty)
        XCTAssertEqual(composer.draft, "With the plan")
        XCTAssertEqual(composer.attachments.map(\.id), [51])
        XCTAssertNil(composer.notice)
        XCTAssertTrue(turnRequests().isEmpty)
    }

    func testFailureDuringTheFileWaitPutsTheMessageBackWithTheLine() async {
        startTurn()
        let gate = Gate()
        let done = await queueWhileAttaching("With the plan", gate: gate)
        endTurn(status: ChatMessageStatus.error)
        await gate.release()
        await done.value
        await settle()
        XCTAssertTrue(composer.queued.isEmpty)
        XCTAssertEqual(composer.draft, "With the plan")
        XCTAssertEqual(composer.line, ChatComposerModel.queueReturnedLine)
        XCTAssertTrue(turnRequests().isEmpty)
    }

    func testLeavingDuringTheFileWaitQueuesAndSendsNothing() async {
        startTurn()
        let gate = Gate()
        let done = await queueWhileAttaching("With the plan", gate: gate)
        composer.leave()
        endTurn()
        await gate.release()
        await done.value
        await settle()
        XCTAssertTrue(composer.queued.isEmpty, "the left chat's draft already holds it")
        XCTAssertEqual(composer.draft, "With the plan")
        XCTAssertTrue(turnRequests().isEmpty)
    }

    func testTurnCompletingDuringTheFileWaitSendsItExactlyOnce() async {
        startTurn()
        let gate = Gate()
        let done = await queueWhileAttaching("With the plan", gate: gate)
        client.respond { _ in Self.started(6) }
        endTurn()
        await gate.release()
        await done.value
        await until(composer.queued.isEmpty, "sent")
        await settle()
        XCTAssertEqual(turnRequests().map(\.text), ["With the plan"])
        XCTAssertEqual(turnRequests().first?.attachmentIDs, [51])
    }

    // MARK: - Leaving with a queued send on its way

    /// The chat is left while the queued send is on its way and the engine refuses it: the message comes back into
    /// the left composer's field and to the shell (`onLateReturn`), which keeps it as that chat's draft.
    func testRefusedSendOnItsWayWhenTheChatIsLeftComesBackToTheShell() async {
        startTurn()
        await queue("Later")
        var returned: [ChatComposerDraft] = []
        composer.onLateReturn = { returned.append($0) }
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .refused(code: "invalid", message: "No.")
        }
        endTurn()
        _ = await client.nextOp()
        composer.draft = "typed"
        composer.leave()
        await gate.release()
        await until(!returned.isEmpty, "handed back")
        XCTAssertEqual(returned.map(\.text), ["Later"])
        XCTAssertEqual(composer.draft, "Later\n\ntyped")
        XCTAssertTrue(composer.queued.isEmpty)
    }

    func testAppliedSendOnItsWayWhenTheChatIsLeftHandsNothingBack() async {
        startTurn()
        await queue("Later")
        var returned: [ChatComposerDraft] = []
        composer.onLateReturn = { returned.append($0) }
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return Self.started(6)
        }
        endTurn()
        _ = await client.nextOp()
        composer.leave()
        await gate.release()
        await until(composer.queued.isEmpty, "applied")
        XCTAssertTrue(returned.isEmpty)
        XCTAssertEqual(composer.draft, "")
    }

    /// The shell comes back to a composer it left (the phone's screen under another one): Send queues again.
    func testRejoinAfterLeavingQueuesAgain() async {
        startTurn()
        await queue("A")
        composer.leave()
        XCTAssertEqual(composer.draft, "A")
        composer.rejoin()
        await composer.send()
        XCTAssertEqual(composer.queued.map(\.preview), ["A"])
        client.respond { _ in Self.started(6) }
        endTurn()
        await until(composer.queued.isEmpty, "sent")
    }

    /// The queued send's answer is lost and the chat is left before it comes back: the message comes back under its
    /// key, so Send on it is answered with the first turn if the engine took it.
    func testUnansweredSendAfterLeavingComesBackUnderItsKey() async {
        conversation.start()
        startTurn()
        await queue("Later")
        var returned: [ChatComposerDraft] = []
        composer.onLateReturn = { returned.append($0) }
        client.respond { _ in throw FakeChatClient.Dropped() }
        client.respond { _ in throw FakeChatClient.Dropped() }
        endTurn()
        await until(conversation.isWaitingToResend, "waits for the chat to come back")
        composer.leave()
        conversation.stop()
        await until(!returned.isEmpty, "handed back")
        XCTAssertEqual(returned.first?.text, "Later")
        XCTAssertNotNil(returned.first?.clientKey)
        XCTAssertEqual(returned.first?.clientKey, turnRequests().first?.clientKey)
        composer.rejoin()
        client.respond { _ in Self.started(6) }
        await composer.send()
        XCTAssertEqual(Set(turnRequests().map(\.clientKey)).count, 1, "the resend reuses the key")
    }

    /// A kept draft that is exactly an unanswered message carries its key into a fresh composer.
    func testAKeptDraftCarriesTheUnansweredKeyIntoAFreshComposer() async {
        client.respond { _ in .refused(code: ChatConversationModel.unreachableCode, message: ChatConversationModel.unreachableSendLine) }
        composer.draft = "Ship it"
        await composer.send()
        let kept = composer.keptDraft
        XCTAssertEqual(kept.clientKey, turnRequests().first?.clientKey)
        let fresh = ChatComposerModel(conversation: conversation)
        fresh.absorb(kept)
        client.respond { _ in Self.started(6) }
        await fresh.send()
        XCTAssertEqual(Set(turnRequests().map(\.clientKey)).count, 1)
    }

    /// Another device's turn that starts after the queue formed and fails: the queue judges by the newest turn.
    func testAnotherDevicesLaterTurnFailingPutsTheQueueBack() async {
        startTurn()
        await queue("Next")
        composer.hold = "Waiting for your Mac"
        endTurn()
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [
            Self.owner, ChatUIFixtures.message(4, text: "Done."), ChatUIFixtures.message(6, status: ChatMessageStatus.partial)
        ], lease: ChatFeed.Lease(owner: "phone", turnID: "t6"))))
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [
            Self.owner, ChatUIFixtures.message(4, text: "Done."), ChatUIFixtures.message(6, status: ChatMessageStatus.error)
        ])))
        composer.hold = nil
        await settle()
        XCTAssertTrue(turnRequests().isEmpty)
        XCTAssertEqual(composer.draft, "Next")
        XCTAssertEqual(composer.line, ChatComposerModel.queueReturnedLine)
    }

    /// The chat is left between the queue deciding to send and the send running: nothing goes.
    func testLeavingBeforeTheScheduledSendRunsSendsNothing() async {
        startTurn()
        await queue("Later")
        var returned: [ChatComposerDraft] = []
        composer.onLateReturn = { returned.append($0) }
        endTurn()
        composer.leave()
        await settle()
        XCTAssertTrue(turnRequests().isEmpty)
        XCTAssertEqual(composer.draft, "Later")
        XCTAssertEqual(returned.map(\.text), ["Later"])
        XCTAssertTrue(composer.queued.isEmpty)
    }

    /// A Send made while the queue's head is scheduled but not yet sent queues behind it, never jumps it.
    func testASendWhileTheHeadIsScheduledQueuesBehindIt() async {
        startTurn()
        await queue("A")
        client.respond { _ in Self.started(6) }
        endTurn()
        composer.draft = "B"
        await composer.send()
        await until(composer.queued.map(\.preview) == ["B"], "the head went, B waits behind it")
        XCTAssertEqual(turnRequests().map(\.text), ["A"])
    }

    /// A keyed queued message that the engine then refuses for its own reason was not taken: it comes back without
    /// its old key, so the next Send is a new message.
    func testARefusedKeyedQueuedSendDropsItsKey() async {
        startTurn()
        await queue("Only")
        client.respond { _ in .refused(code: ChatConversationModel.unreachableCode, message: ChatConversationModel.unreachableSendLine) }
        endTurn()
        await until(turnRequests().count == 1 && composer.queued.first?.isSending == false, "unanswered")
        client.respond { _ in .refused(code: "invalid", message: "No.") }
        endTurn()
        await until(composer.draft == "Only", "refused: back in the field")
        client.respond { _ in Self.started(6) }
        await composer.send()
        let keys = turnRequests().map(\.clientKey)
        XCTAssertEqual(keys.count, 3)
        XCTAssertEqual(keys[0], keys[1], "the retry repeated the key")
        XCTAssertNotEqual(keys[2], keys[0], "after a refusal the Send is a new message")
    }

    // MARK: - Back to the field

    func testOwnerStopPutsTheQueueBackAheadOfTheTypedText() async {
        startTurn()
        await queue("First")
        await queue("Second")
        composer.draft = "typed now"

        await conversation.cancelTurn()

        XCTAssertEqual(client.ops, [.cancel(conversationID: 7, turnID: "t4")])
        XCTAssertTrue(composer.queued.isEmpty)
        XCTAssertEqual(composer.draft, "First\n\nSecond\n\ntyped now")
        XCTAssertNil(composer.notice, "the owner's own Stop needs no line")
        endTurn(status: ChatMessageStatus.partial)
        await settle()
        XCTAssertTrue(turnRequests().isEmpty, "nothing is sent after a Stop")
    }

    func testFailedOrStoppedElsewhereTurnPutsTheQueueBackWithANotice() async {
        for status in [ChatMessageStatus.error, ChatMessageStatus.partial] {
            startTurn()
            await queue("Queued")
            composer.quotes = [ChatQuoteDraft(quote: "kept", comment: "")]
            endTurn(status: status)
            await settle()
            XCTAssertTrue(turnRequests().isEmpty, "\(status): nothing is sent")
            XCTAssertTrue(composer.queued.isEmpty)
            XCTAssertEqual(composer.draft, "Queued")
            XCTAssertEqual(composer.quotes.map(\.quote), ["kept"])
            XCTAssertEqual(composer.line, ChatComposerModel.queueReturnedLine)
            composer.draft = ""
            composer.quotes = []
        }
    }

    /// The Mac shows the composer's notice as the status line's error over the field (the main chat and the ⌘/
    /// panel alike): the queue's lines reach it.
    func testTheStatusNoticeCarriesTheQueuesLines() async {
        startTurn()
        await queue("Next")
        XCTAssertNil(composer.statusNotice)
        endTurn(status: ChatMessageStatus.error)
        XCTAssertEqual(composer.statusNotice, ChatComposerModel.queueReturnedLine)
        composer.draft = String(repeating: "x", count: 40_000)
        XCTAssertEqual(composer.statusNotice, ChatComposerModel.overLimitLine)
    }

    func testRefusedQueuedSendPutsTheQueueBackWithTheReason() async {
        startTurn()
        await queue("First")
        await queue("Second")
        client.respond { _ in .refused(code: "invalid", message: "The message is too long.") }

        endTurn()

        await until(composer.queued.isEmpty, "the queue went back to the field")
        XCTAssertEqual(turnRequests().map(\.text), ["First"], "only the first was tried")
        XCTAssertEqual(composer.draft, "First\n\nSecond")
        XCTAssertEqual(composer.line, "The message is too long.")
    }

    /// The engine may have taken an unanswered queued send: it stays at the head of the queue under its key, and the
    /// next look at the feed sends it again with that key (answered with the first turn if it was taken).
    func testUnansweredQueuedSendStaysQueuedAndResendsUnderItsKey() async {
        startTurn()
        await queue("First")
        await queue("Second")
        client.respond { _ in .refused(code: ChatConversationModel.unreachableCode, message: ChatConversationModel.unreachableSendLine) }
        endTurn()
        await until(turnRequests().count == 1 && composer.queued.first?.isSending == false, "refused")
        XCTAssertEqual(composer.queued.map(\.preview), ["First", "Second"], "nothing is merged into the field")
        XCTAssertEqual(composer.draft, "")
        client.respond { _ in Self.started(6) }
        endTurn()
        await until(composer.queued.count == 1, "resent")
        let keys = turnRequests().map(\.clientKey)
        XCTAssertEqual(keys.count, 2)
        XCTAssertEqual(Set(keys).count, 1, "the resend reuses its key")
        XCTAssertEqual(composer.queued.map(\.preview), ["Second"])
    }

    /// The owner presses Send again on an unchanged field whose send went unanswered, while the turn it may have
    /// started runs: it queues under the unanswered key, never a fresh one.
    func testUnchangedUnansweredDraftQueuedWhileATurnRunsKeepsItsKey() async {
        client.respond { _ in .refused(code: ChatConversationModel.unreachableCode, message: ChatConversationModel.unreachableSendLine) }
        composer.draft = "Ship it"
        await composer.send()
        XCTAssertEqual(composer.draft, "Ship it")
        startTurn()
        await composer.send()
        XCTAssertEqual(composer.queued.count, 1)
        client.respond { _ in Self.started(6) }
        endTurn()
        await until(composer.queued.isEmpty, "sent")
        let keys = turnRequests().map(\.clientKey)
        XCTAssertEqual(keys.count, 2)
        XCTAssertEqual(Set(keys).count, 1)
    }

    /// An unanswered direct send queued under its key and then refused for its own reason: the engine did not take
    /// it, so the next Send of it uses a fresh key (the unanswered one is dropped too). A quote with no typed text:
    /// clearing the field leaves the typed text as it was, so only the refusal can drop the key.
    func testAQueuedUnansweredSendRefusedForItsOwnReasonDropsTheKey() async {
        client.respond { _ in .refused(code: ChatConversationModel.unreachableCode, message: ChatConversationModel.unreachableSendLine) }
        composer.quotes = [ChatQuoteDraft(quote: "the plan", comment: "")]
        await composer.send()
        startTurn()
        await composer.send()
        XCTAssertEqual(composer.queued.count, 1)
        client.respond { _ in .refused(code: "invalid", message: "Not that.") }
        endTurn()
        await until(composer.queued.isEmpty && composer.quotes.count == 1, "refused, back in the field")
        XCTAssertNil(composer.keptDraft.clientKey)
        client.respond { _ in Self.started(6) }
        await composer.send()
        let keys = turnRequests().map(\.clientKey)
        XCTAssertEqual(keys.count, 3)
        XCTAssertEqual(keys[0], keys[1], "queued under the unanswered key")
        XCTAssertNotEqual(keys[2], keys[0], "a fresh key after the refusal")
    }

    /// A keyed message that comes back into the field alone keeps its key for the owner's Send.
    func testKeyedMessageBackInTheFieldAloneKeepsItsKey() async {
        startTurn()
        await queue("Only")
        client.respond { _ in .refused(code: ChatConversationModel.unreachableCode, message: ChatConversationModel.unreachableSendLine) }
        endTurn()
        await until(turnRequests().count == 1 && composer.queued.first?.isSending == false, "refused")
        startTurn(6)
        await conversation.cancelTurn()
        XCTAssertEqual(composer.draft, "Only")
        endTurn(6, status: ChatMessageStatus.partial)
        client.respond { _ in Self.started(8) }
        await composer.send()
        XCTAssertEqual(Set(turnRequests().map(\.clientKey)).count, 1)
    }

    /// A files-only message (the phone's staged files, frozen into the row) is content: back in the field alone it
    /// keeps its key, and its merge with an empty draft keeps it too.
    func testFilesOnlyKeyedMessageBackInTheFieldKeepsItsKey() async {
        var restored: [String] = []
        composer.shellFileHooks = ChatShellFileHooks(
            freeze: { ChatShellFiles(key: "f1", names: ["Photo.jpg"]) },
            restore: { restored.append($0) },
            discard: { _ in }
        )
        startTurn()
        composer.hasShellAttachments = true
        await composer.send()
        XCTAssertEqual(composer.queued.count, 1)
        client.respond { _ in .refused(code: ChatConversationModel.unreachableCode, message: ChatConversationModel.unreachableSendLine) }
        endTurn()
        await until(turnRequests().count == 1 && composer.queued.first?.isSending == false, "refused")
        startTurn(6)
        await conversation.cancelTurn()
        XCTAssertEqual(restored, ["f1"])
        XCTAssertEqual(composer.keptDraft.clientKey, turnRequests().first?.clientKey)
        endTurn(6, status: ChatMessageStatus.partial)
        composer.hasShellAttachments = true
        client.respond { _ in Self.started(8) }
        await composer.send()
        XCTAssertEqual(Set(turnRequests().map(\.clientKey)).count, 1)
        let filesOnly = ChatComposerDraft(hasShellFiles: true, clientKey: "K")
        XCTAssertFalse(filesOnly.isEmpty)
        XCTAssertEqual(ChatComposerDraft().followed(by: filesOnly).clientKey, "K")
        XCTAssertNil(filesOnly.followed(by: ChatComposerDraft(text: "More")).clientKey)
    }

    /// A queued send names its key while its echo is awaited, as a Send does (`inFlightKey`): the shell knows the
    /// composer that queued it is still there to settle it. Its draft carries the quotes' ids too.
    func testAQueuedSendIsInFlightUnderItsKeyWithItsQuoteIDs() async {
        startTurn()
        let quote = ChatQuoteDraft(quote: "Q3 is late", comment: "")
        composer.quotes = [quote]
        await queue("And the budget?")
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return Self.started(6)
        }
        endTurn()
        await until(turnRequests().count == 1, "the queued message went")
        let request = turnRequests().first
        XCTAssertNotNil(composer.inFlightKey)
        XCTAssertEqual(composer.inFlightKey, request?.clientKey)
        XCTAssertEqual(request?.draft?.quoteIDs, [quote.id])
        await gate.release()
        await until(composer.queued.isEmpty, "applied")
        XCTAssertNil(composer.inFlightKey, "the echo came: nothing is in flight")
    }

    /// A queued turn says so on its draft (`ChatTurnDraft.queued`), with or without a shell's file hooks (the Tune
    /// composer has none): its text left the field when it was queued, so a shell never settles a kept draft with it.
    /// A Send of the field is not queued.
    func testOnlyAQueuedTurnsDraftIsMarkedQueued() async {
        client.respond { _ in Self.started(4) }
        composer.draft = "Now"
        _ = await composer.send()
        XCTAssertEqual(turnRequests().first?.draft?.queued, false, "a Send of the field")
        startTurn(6)
        await queue("Later")
        client.respond { _ in Self.started(8) }
        endTurn(6)
        await until(turnRequests().count == 2, "the queued message went")
        XCTAssertNil(composer.shellFileHooks)
        XCTAssertEqual(turnRequests().last?.draft?.queued, true, "the queued head, with no shell file hooks")
        XCTAssertNil(turnRequests().last?.draft?.frozenFilesKey, "no shell files to name")
    }

    /// A Send applied after the chat was left hands back what it sent, so the shell takes exactly that out of the
    /// left chat's kept draft (what the owner typed after it stays); a Send applied on screen hands back nothing.
    func testASendAppliedAfterLeavingHandsBackWhatItSent() async {
        let file = ChatComposerAttachment(id: 31, name: "plan.pdf")
        composer.absorb(ChatComposerDraft(text: "Ship it", attachments: [file]))
        var applied: [ChatComposerDraft] = []
        composer.onLateApplied = { applied.append($0) }
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return Self.started(6)
        }
        let send = Task { await composer.send() }
        await until(turnRequests().count == 1, "sent")
        let kept = ChatComposerDraft(text: "Ship it\n\nand more", attachments: [file, ChatComposerAttachment(id: 32, name: "b.txt")],
                                     clientKey: turnRequests().first?.clientKey)
        composer.leave()
        await gate.release()
        await send.value
        XCTAssertEqual(applied.count, 1)
        let sent = try? XCTUnwrap(applied.first)
        XCTAssertEqual(sent?.text, "Ship it")
        XCTAssertEqual(sent?.attachments.map(\.id), [31])
        let rest = sent.map { kept.removing($0) }
        XCTAssertEqual(rest?.text, "and more")
        XCTAssertEqual(rest?.attachments.map(\.id), [32])
        XCTAssertNil(rest?.clientKey, "the key went with the sent message")
        XCTAssertEqual(sent.map { ChatComposerDraft(text: "Edited").removing($0).text }, "Edited", "an edited draft stays")

        composer.rejoin()
        client.respond { _ in Self.started(8) }
        endTurn(6)
        composer.draft = "On screen"
        await composer.send()
        XCTAssertEqual(applied.count, 1, "nothing handed back for a Send on screen")
    }

    /// A late-applied Send hands back its skill and live mentions too: the kept draft loses exactly those, and a
    /// newer pick survives.
    func testASendAppliedAfterLeavingHandsBackItsSkillAndMentions() async {
        let anna = ChatCompose.Mention(kind: "person", id: "U1", label: "Anna")
        let bob = ChatCompose.Mention(kind: "person", id: "U2", label: "Bob")
        composer.draft = "Ask @Anna"
        composer.mentions = [anna]
        composer.skill = "plan"
        var applied: [ChatComposerDraft] = []
        composer.onLateApplied = { applied.append($0) }
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return Self.started(6)
        }
        let send = Task { await composer.send() }
        await until(turnRequests().count == 1, "sent")
        composer.leave()
        await gate.release()
        await send.value
        let sent = applied.first ?? ChatComposerDraft()
        XCTAssertEqual(sent.mentions, [anna])
        XCTAssertEqual(sent.skill, "plan")
        let kept = ChatComposerDraft(text: "Ask @Anna\n\nand @Bob", mentions: [anna, bob], skill: "plan")
        let rest = kept.removing(sent)
        XCTAssertEqual(rest.mentions, [bob])
        XCTAssertNil(rest.skill)
        XCTAssertEqual(ChatComposerDraft(skill: "review").removing(sent).skill, "review", "a newer skill stays")

        let open = ChatComposerModel(conversation: conversation)
        open.absorb(kept)
        open.dropApplied(sent)
        XCTAssertEqual(open.draft, "and @Bob")
        XCTAssertEqual(open.mentions, [bob])
        XCTAssertNil(open.skill)
    }

    /// A key-only `sent` (a shell whose open composer already follows the settled kept draft) drops the key and leaves
    /// the field's text exactly as typed, trailing space included.
    func testDroppingAKeyOnlyLeavesTheTextAsTyped() {
        composer.absorb(ChatComposerDraft(text: "Hi ", clientKey: "k1"))
        XCTAssertEqual(composer.keptDraft.clientKey, "k1")
        composer.dropApplied(ChatComposerDraft(clientKey: "k1"))
        XCTAssertEqual(composer.draft, "Hi ", "no text sent: nothing cut or trimmed")
        XCTAssertNil(composer.keptDraft.clientKey, "the key leaves")
    }

    /// A file being removed is out of the kept draft at once: a chat left (and opened again) before the engine's
    /// discard answers never sends it.
    func testAFileBeingRemovedIsNotInTheKeptDraft() async {
        let file = ChatComposerAttachment(id: 31, name: "plan.pdf")
        composer.absorb(ChatComposerDraft(text: "Ship it", attachments: [file]))
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .applied(.none)
        }
        let removal = Task { await composer.removeAttachment(31) }
        await until(composer.removing.contains(31), "removing")
        let kept = composer.keptDraft
        XCTAssertTrue(kept.attachments.isEmpty, "the file is on its way out")
        XCTAssertEqual(kept.text, "Ship it")
        composer.leave()
        let reopened = ChatComposerModel(conversation: conversation)
        reopened.absorb(kept)
        await gate.release()
        await removal.value
        client.respond { _ in Self.started(6) }
        await reopened.send()
        XCTAssertEqual(turnRequests().last?.attachmentIDs ?? [], [])
    }

    /// The awaited reply leaves the feed with no turn running (another device selected an older branch): it will
    /// not end here, so the queue comes back instead of waiting forever. A reply not in the feed yet still waits.
    func testTheAwaitedReplyLeavingTheFeedPutsTheQueueBack() async {
        startTurn()
        await queue("Next")
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [ChatUIFixtures.message(2, text: "Hi.")])))
        await until(composer.draft == "Next", "back in the field")
        XCTAssertTrue(composer.queued.isEmpty)
        XCTAssertEqual(composer.line, ChatComposerModel.queueReturnedLine)
        XCTAssertTrue(turnRequests().isEmpty)
    }

    func testAQueuedTurnsReplyNotInTheFeedYetIsWaitedFor() async {
        startTurn()
        await queue("A")
        await queue("B")
        client.respond { _ in Self.started(6) }
        endTurn()
        await until(composer.queued.count == 1, "A applied")
        await settle()
        XCTAssertEqual(composer.queued.map(\.preview), ["B"], "its reply is not in the feed yet: B waits")
        XCTAssertEqual(composer.draft, "")
    }

    /// Between the look that schedules the head and its send, a later turn (another device's) ends `error`: the
    /// send re-reads the end and puts the queue back instead of sending.
    func testAFailedEndBetweenTheCheckAndTheSendPutsTheQueueBack() async {
        startTurn()
        await queue("Next")
        endTurn()
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [
            Self.owner, ChatUIFixtures.message(4, text: "Done."), ChatUIFixtures.message(5, role: "user", text: "Other"),
            ChatUIFixtures.message(6, status: ChatMessageStatus.error)
        ])))
        await until(composer.draft == "Next", "back in the field")
        XCTAssertTrue(composer.queued.isEmpty)
        XCTAssertEqual(composer.line, ChatComposerModel.queueReturnedLine)
        XCTAssertTrue(turnRequests().isEmpty)
    }

    /// A message queued while one of its files is being removed never carries that file.
    func testAQueuedMessageLeavesOutAFileBeingRemoved() async {
        composer.absorb(ChatComposerDraft(text: "Ship it", attachments: [
            ChatComposerAttachment(id: 31, name: "plan.pdf"), ChatComposerAttachment(id: 32, name: "b.txt")
        ]))
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .applied(.none)
        }
        let removal = Task { await composer.removeAttachment(31) }
        await until(composer.removing.contains(31), "removing")
        startTurn()
        await queue("Ship it")
        await gate.release()
        await removal.value
        client.respond { _ in Self.started(6) }
        endTurn()
        await until(composer.queued.isEmpty, "sent")
        XCTAssertEqual(turnRequests().last?.attachmentIDs, [32])
    }

    /// A fixed reply (a question card's answer) on its way when the head is due holds it; once that send ends,
    /// refused here, the queue looks again and the head goes.
    func testAFixedSendEndingLetsTheDueHeadGo() async {
        startTurn()
        await queue("Next")
        composer.hold = "Waiting"
        endTurn()
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .refused(code: "invalid", message: "No.")
        }
        let fixed = Task { await composer.sendFixed("Yes") }
        await until(composer.isSending, "the fixed send is on its way")
        composer.hold = nil
        await settle()
        XCTAssertEqual(turnRequests().map(\.text), ["Yes"], "the head waits for the fixed send")
        client.respond { _ in Self.started(8) }
        await gate.release()
        await fixed.value
        await until(composer.queued.isEmpty, "the head went")
        XCTAssertEqual(turnRequests().map(\.text), ["Yes", "Next"])
    }

    /// The same for artifact comments sent as the owner's message.
    func testArtifactCommentsEndingLetTheDueHeadGo() async {
        startTurn()
        await queue("Next")
        composer.hold = "Waiting"
        endTurn()
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .refused(code: "invalid", message: "No.")
        }
        let comments = Task { await composer.sendArtifactComments([1]) }
        await until(composer.isSending, "the comments are on their way")
        composer.hold = nil
        await settle()
        client.respond { _ in Self.started(8) }
        await gate.release()
        _ = await comments.value
        await until(composer.queued.isEmpty, "the head went")
        XCTAssertEqual(turnRequests().last?.text, "Next")
    }

    /// A keyed message merged with a draft whose skill differs is a new message: the key goes. The same skill, or
    /// none picked beside it, keeps it.
    func testAKeyedDraftMergedWithAnotherSkillDropsItsKey() {
        let keyed = ChatComposerDraft(text: "Ship it", skill: "plan", clientKey: "K")
        XCTAssertNil(keyed.followed(by: ChatComposerDraft(skill: "review")).clientKey)
        XCTAssertEqual(keyed.followed(by: ChatComposerDraft(skill: "plan")).clientKey, "K")
        XCTAssertEqual(keyed.followed(by: ChatComposerDraft()).clientKey, "K")
        let plain = ChatComposerDraft(text: "Ship it", clientKey: "K")
        XCTAssertNil(ChatComposerDraft(skill: "review").followed(by: plain).clientKey, "the merge picks up a skill")
        XCTAssertEqual(ChatComposerDraft().followed(by: plain).clientKey, "K")
    }

    func testGoneChatPutsTheQueueBackWithItsLine() async {
        startTurn()
        await queue("B")
        conversation.store.apply(.gone)
        XCTAssertEqual(composer.draft, "B")
        XCTAssertTrue(composer.queued.isEmpty)
        XCTAssertEqual(composer.line, ChatComposerModel.queueGoneLine)
    }

    /// Out of reach, the queue waits (its caption says so) and goes once the chat is back and the turn ended.
    func testUnreachableChatKeepsTheQueueWaitingUntilItIsBack() async {
        startTurn()
        await queue("A")
        conversation.reachability = .unavailable
        XCTAssertEqual(composer.queued.count, 1)
        XCTAssertEqual(composer.draft, "")
        XCTAssertEqual(composer.queueCaption, ChatComposerModel.queuedOfflineCaption)
        endTurn()
        await settle()
        XCTAssertTrue(turnRequests().isEmpty, "nothing goes while the chat is out of reach")
        client.respond { _ in Self.started(6) }
        conversation.reachability = .connected
        XCTAssertEqual(composer.queueCaption, ChatComposerModel.queuedCaption)
        await until(composer.queued.isEmpty, "sent once back")
    }

    /// The screen stops its subscriptions (a cover over it, the app in the background): the queue waits, and the
    /// next feed after the screen starts again sends it.
    func testScreenStopPausesTheQueue() async {
        startTurn()
        await queue("C")
        conversation.stop()
        XCTAssertEqual(composer.queued.count, 1)
        XCTAssertEqual(composer.draft, "")
        client.respond { _ in Self.started(6) }
        endTurn()
        await until(composer.queued.isEmpty, "sent")
    }

    /// Another device starts a turn between the end and the queued send: the queue waits for that turn too.
    func testAnotherDevicesTurnBetweenTheEndAndTheSendIsWaitedFor() async {
        startTurn()
        await queue("Next")
        endTurn()
        startTurn(6, owner: "phone")
        await settle()
        XCTAssertTrue(turnRequests().isEmpty)
        XCTAssertEqual(composer.queued.count, 1)
        XCTAssertNil(composer.line)
        client.respond { _ in Self.started(8) }
        endTurn(6)
        await until(composer.queued.isEmpty, "sent after the other turn")
    }

    func testHoldDelaysTheQueuedSendUntilItClears() async {
        startTurn()
        await queue("Next")
        composer.hold = "Waiting for your Mac"
        endTurn()
        await settle()
        XCTAssertTrue(turnRequests().isEmpty)
        XCTAssertEqual(composer.queued.count, 1)
        client.respond { _ in Self.started(6) }
        composer.hold = nil
        await until(composer.queued.isEmpty, "sent once the hold cleared")
    }

    func testRemovingAQueuedMessageDiscardsEachOfItsFiles() async {
        client.respond { _ in .applied(.attachment(id: 41)) }
        await composer.attach(.path("/tmp/a.txt"))
        client.respond { _ in .applied(.attachment(id: 42)) }
        await composer.attach(.path("/tmp/b.txt"))
        startTurn()
        await queue("Two files")
        composer.removeQueued(composer.queued[0].id)
        await until(client.ops.filter { if case .attachDiscard = $0 { true } else { false } }.count == 2, "discarded")
        XCTAssertTrue(client.ops.contains(.attachDiscard(conversationID: 7, attachmentID: 41)))
        XCTAssertTrue(client.ops.contains(.attachDiscard(conversationID: 7, attachmentID: 42)))
    }

    /// A queued message comes back ahead of the field: its text, quote, file and mention first; a mention in both
    /// once; the field's own skill wins over the message's.
    func testAReturnedMessageMergesAheadOfTheFieldAndTheFieldsSkillWins() async {
        client.respond { _ in .applied(.attachment(id: 41)) }
        await composer.attach(.path("/tmp/a.txt"))
        startTurn()
        let anna = ChatCompose.Mention(kind: "person", id: "U1", label: "Anna")
        let bob = ChatCompose.Mention(kind: "person", id: "U2", label: "Bob")
        composer.draft = "Ask @Anna"
        composer.mentions = [anna]
        composer.quotes = [ChatQuoteDraft(quote: "first", comment: "")]
        composer.skill = "review"
        await composer.send()
        client.respond { _ in .applied(.attachment(id: 42)) }
        await composer.attach(.path("/tmp/b.txt"))
        composer.draft = "and @Bob and @Anna"
        composer.mentions = [bob, anna]
        composer.quotes = [ChatQuoteDraft(quote: "second", comment: "")]
        composer.skill = "summarise"

        composer.editQueued(composer.queued[0].id)

        XCTAssertEqual(composer.draft, "Ask @Anna\n\nand @Bob and @Anna")
        XCTAssertEqual(composer.quotes.map(\.quote), ["first", "second"])
        XCTAssertEqual(composer.attachments.map(\.id), [41, 42])
        XCTAssertEqual(composer.mentions, [anna, bob])
        XCTAssertEqual(composer.skill, "summarise")
    }

    func testAQueuedSendKeepsItsScreenContext() async {
        startTurn()
        composer.draft = "How do I add a source?"
        await composer.send(screenContext: "Tab: connections")
        client.respond { _ in Self.started(6) }
        endTurn()
        await until(composer.queued.isEmpty, "sent")
        XCTAssertEqual(turnRequests().first?.screenContext, "Tab: connections")
    }

    // MARK: - Remove and edit

    func testRemoveAndEditQueuedMessages() async {
        startTurn()
        await queue("A")
        await queue("B")
        await queue("C")
        composer.removeQueued(composer.queued[1].id)
        XCTAssertEqual(composer.queued.map(\.preview), ["A", "C"])

        composer.draft = "typed"
        composer.editQueued(composer.queued[1].id)
        XCTAssertEqual(composer.queued.map(\.preview), ["A"])
        XCTAssertEqual(composer.draft, "C\n\ntyped", "edit pulls it back ahead of the typed text")
    }

    func testTurnEndAfterTheQueueWasEmptiedSendsNothing() async {
        startTurn()
        await queue("Never mind")
        composer.removeQueued(composer.queued[0].id)
        endTurn()
        await settle()
        XCTAssertTrue(client.ops.isEmpty)
        XCTAssertEqual(composer.draft, "")
        XCTAssertNil(composer.line)
    }
}
