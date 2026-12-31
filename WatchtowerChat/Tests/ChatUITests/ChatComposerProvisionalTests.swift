import ChatWire
import WatchtowerChatText
import XCTest
@testable import ChatUI

/// The provisional owner bubble (spec 2026-12-13-phone-live-feedback §5): the owner's words show at once with a send
/// stage under them, and leave once the feed has the message they became, or when the send fails.
@MainActor
final class ChatComposerProvisionalTests: XCTestCase {
    private var client: FakeChatClient!
    private var conversation: ChatConversationModel!
    private var composer: ChatComposerModel!
    private var clock: ManualClock!

    override func setUp() async throws {
        client = FakeChatClient()
        clock = ManualClock()
        conversation = ChatConversationModel(client: client, conversationID: 7, clock: clock)
        client.drawDelay = .milliseconds(300) // the Mac's default (`ChatClient.provisionalDrawDelay`)
        composer = ChatComposerModel(conversation: conversation)
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [
            ChatUIFixtures.message(1, role: "user", text: "Earlier"),
            ChatUIFixtures.message(2, text: "Hi.")
        ])))
    }

    override func tearDown() async throws {
        conversation.stop()
    }

    nonisolated private static let started = ChatEcho.applied(.turn(
        ChatTurnStarted(userMessageID: 3, assistantMessageID: 4, turnID: "t4")
    ))

    /// Lets the main actor run the composer's tasks until `condition` holds.
    private func until(_ condition: @autoclosure () -> Bool, _ message: String) async {
        for _ in 0..<1_000 where !condition() { await Task.yield() }
        XCTAssertTrue(condition(), message)
    }

    /// Gives the main actor's tasks turns to run (for a change that must not happen).
    private func settle() async {
        for _ in 0..<50 { await Task.yield() }
    }

    /// The draw delay passes (the Mac client's 300 ms, on the test clock).
    private func drawDelayPasses() async {
        await until(clock.pendingSleeps > 0, "the bubble waits for its delay")
        clock.fire()
        await until(composer.provisionalIsDue, "the delay passed")
    }

    /// A send in flight whose echo waits for `gate`, answered with `echo`.
    private func sendHeld(_ text: String, gate: Gate, echo: ChatEcho = started) async -> Task<Bool, Never> {
        client.respond { _ in
            await gate.wait()
            return echo
        }
        composer.draft = text
        let send = Task { await composer.send() }
        _ = await client.nextOp()
        return send
    }

    private static func turn(
        text: String = "Hello",
        floor: Int64? = 1,
        userMessageID: Int64? = nil
    ) -> ChatProvisionalTurn {
        ChatProvisionalTurn(clientKey: "k", text: text, ownerMessageFloor: floor,
                            userMessageID: userMessageID)
    }

    func testProvisionalAppearsAtSend() async {
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return Self.started
        }
        composer.draft = "Hello"
        let send = Task { await composer.send() }
        _ = await client.nextOp()
        XCTAssertEqual(composer.provisional?.text, "Hello", "the owner's words show at once")
        XCTAssertEqual(composer.provisional?.ownerMessageFloor, 1, "the newest owner message when it went")
        XCTAssertEqual(composer.provisional?.clientKey, composer.inFlightKey)
        XCTAssertEqual(composer.draft, "Hello", "the field keeps the text until applied, as before (CHAT-01)")
        await gate.release()
        await send.value
        XCTAssertEqual(composer.draft, "")
        XCTAssertEqual(composer.provisional?.userMessageID, 3, "applied, it waits for its own message by id")
    }

    func testFailureRestoresField() async {
        client.respond { _ in .refused(code: "invalid", message: "No.") }
        composer.draft = "Hello"
        let sent = await composer.send()
        XCTAssertFalse(sent)
        XCTAssertNil(composer.provisional, "a refused send leaves no bubble")
        XCTAssertEqual(composer.draft, "Hello", "the text is still in the field")
    }

    func testFeedRowBeforeAppliedNoDuplicate() {
        let turn = Self.turn()
        XCTAssertFalse(ChatProvisionalTurn.isMatched(turn, in: conversation.messages))
        let messages = conversation.messages + [ChatUIFixtures.message(3, role: "user", text: "Hello")]
        XCTAssertTrue(ChatProvisionalTurn.isMatched(turn, in: messages), "the feed row came before the echo")
    }

    func testFeedRowBeforeAppliedClearsTheProvisional() async {
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return Self.started
        }
        composer.draft = "Hello"
        let send = Task { await composer.send() }
        _ = await client.nextOp()
        XCTAssertNotNil(composer.provisional)
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(3, role: "user", text: "Hello")))
        XCTAssertNil(composer.provisional, "the feed has the message: the bubble goes before the echo")
        await gate.release()
        await send.value
        XCTAssertNil(composer.provisional, "the late echo brings no bubble back")
    }

    func testSameTextTwiceKeepsSecondBubble() {
        // The first "Hello" is message 3 already; the second send's floor is 3.
        let first = ChatUIFixtures.message(3, role: "user", text: "Hello")
        let second = Self.turn(floor: 3)
        XCTAssertFalse(ChatProvisionalTurn.isMatched(second, in: [first]), "an older row of the same text is not it")
        let newer = ChatUIFixtures.message(5, role: "user", text: "Hello")
        XCTAssertTrue(ChatProvisionalTurn.isMatched(second, in: [first, newer]))
        let reply = ChatUIFixtures.message(6, text: "Hello")
        XCTAssertFalse(ChatProvisionalTurn.isMatched(Self.turn(floor: 5), in: [first, newer, reply]),
                       "only an owner message matches")
    }

    func testSecondSendFloorIsTheFirstSendsRow() async {
        composer.draft = "Hello"
        await composer.send()
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(3, role: "user", text: "Hello")))
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(4, text: "Hi again.")))
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .applied(.turn(ChatTurnStarted(userMessageID: 5, assistantMessageID: 6, turnID: "t6")))
        }
        composer.draft = "Hello"
        let send = Task { await composer.send() }
        _ = await client.nextOp()
        XCTAssertEqual(composer.provisional?.ownerMessageFloor, 3)
        XCTAssertNotNil(composer.provisional, "the first send's row does not take the second bubble")
        await gate.release()
        await send.value
    }

    func testAppliedMatchesByUserMessageID() {
        let applied = Self.turn(text: "Hello", userMessageID: 9)
        // A newer owner row of the same text that is not the turn's own does not match once the id is known.
        XCTAssertFalse(ChatProvisionalTurn.isMatched(applied, in: [ChatUIFixtures.message(8, role: "user", text: "Hello")]))
        // The engine composes the stored text (a skill line): the id still matches it.
        XCTAssertTrue(ChatProvisionalTurn.isMatched(applied, in: [ChatUIFixtures.message(9, role: "user", text: "other")]))
    }

    func testMacDrawsAfter300ms() async {
        let gate = Gate()
        let send = await sendHeld("Hello", gate: gate)
        XCTAssertNotNil(composer.provisional)
        await until(clock.pendingSleeps > 0, "the bubble waits for its delay")
        clock.advance(by: .milliseconds(299))
        await settle()
        XCTAssertFalse(composer.provisionalIsDue, "299 ms: not yet")
        XCTAssertNil(conversation.feedContext(composer: composer, partActions: ChatPartActions()).provisional,
                     "not due: no bubble and no row")
        clock.advance(by: .milliseconds(1))
        await until(composer.provisionalIsDue, "300 ms: due")
        XCTAssertEqual(conversation.feedContext(composer: composer, partActions: ChatPartActions()).provisional?.turn.text,
                       "Hello")
        await gate.release()
        _ = await send.value
    }

    /// A client that keeps every default of `ChatClient` (the Mac's chat.sock) waits 300 ms.
    func testTheProtocolDefaultDrawDelayIs300ms() {
        XCTAssertEqual(DefaultsChatClient().provisionalDrawDelay, .milliseconds(300))
        XCTAssertEqual(DefaultsChatClient().sendStage(clientKey: "k"), .sending)
        XCTAssertNil(DefaultsChatClient().waitingForHostLine)
    }

    func testCaptionPerStage() {
        XCTAssertEqual(ChatProvisionalTurn.caption(.sending, waitingLine: nil), "Sending…")
        XCTAssertEqual(ChatProvisionalTurn.caption(.received, waitingLine: nil), "Received")
        XCTAssertEqual(ChatProvisionalTurn.caption(.waitingForHost, waitingLine: "Waiting for the host"),
                       "Waiting for the host", "the shell's line names its host")
        XCTAssertEqual(ChatProvisionalTurn.caption(.waitingForHost, waitingLine: nil), "Sending…")
    }

    func testFeedContextCarriesTheBubbleUntilMatched() async {
        let gate = Gate()
        let send = await sendHeld("Hello", gate: gate)
        await drawDelayPasses()
        let context = conversation.feedContext(composer: composer, partActions: ChatPartActions())
        XCTAssertEqual(context.provisional?.turn.text, "Hello")
        XCTAssertEqual(context.provisional?.caption, "Sending…", "a client with no stages says Sending…")
        XCTAssertNil(context.lastMessageID, "the bubble is not the newest message for Thinking")
        await gate.release()
        _ = await send.value
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(3, role: "user", text: "Hello")))
        XCTAssertNil(conversation.feedContext(composer: composer, partActions: ChatPartActions()).provisional)
    }

    /// The same text sent again after the first was applied but before its row is in the feed: the second floor is
    /// past the first's message, so the first's row never takes the second bubble.
    func testSameTextTwiceBeforeTheFirstRowLands() async {
        client.respond { _ in Self.started }
        composer.draft = "Hello"
        await composer.send()
        XCTAssertEqual(composer.provisional?.userMessageID, 3, "applied; its row is not in the feed yet")
        let gate = Gate()
        let second = await sendHeld("Hello", gate: gate,
                                    echo: .applied(.turn(ChatTurnStarted(userMessageID: 5, assistantMessageID: 6, turnID: "t6"))))
        XCTAssertEqual(composer.provisional?.ownerMessageFloor, 3, "past the first send's message")
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(3, role: "user", text: "Hello")))
        XCTAssertNotNil(composer.provisional, "the first send's row does not take the second bubble")
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(5, role: "user", text: "Hello")))
        XCTAssertNil(composer.provisional, "its own row does")
        await gate.release()
        _ = await second.value
    }

    /// A Send can never start while another is in flight (`canSend` is off while `isSending`): two sends overlap
    /// only as above, one applied and the next going.
    func testNoSecondSendWhileOneIsInFlight() async {
        let gate = Gate()
        let send = await sendHeld("Hello", gate: gate)
        XCTAssertFalse(composer.canSend)
        await gate.release()
        _ = await send.value
    }

    /// A skill's (and a mention's) message is stored composed: the row that lands before the echo still matches by
    /// the words the bubble shows, so the bubble never doubles it.
    func testComposedRowBeforeAppliedNoDuplicate() async {
        composer.skill = "review"
        composer.mentions = [ChatCompose.Mention(kind: "person", id: "U1", label: "Anna")]
        let gate = Gate()
        let send = await sendHeld("Hello @Anna", gate: gate)
        XCTAssertEqual(composer.provisional?.skill, "review")
        XCTAssertEqual(composer.provisional?.mentionTokens, ["person:U1"])
        let stored = "Use skill review: load it with load_skill first.\n\nHello @Anna\n\nREFERENCED: person:U1 \"Anna\""
        XCTAssertEqual(ChatOwnerText.displayParts(stored).body, "Hello @Anna", "the row shows the owner's words")
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(3, role: "user", text: stored)))
        XCTAssertNil(composer.provisional, "the composed row is this send's")
        await gate.release()
        _ = await send.value
    }

    /// A queued message, once its turn goes, gets the bubble a Send gets.
    func testQueuedHeadGetsTheBubbleWhenItGoes() async {
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(
            messages: [ChatUIFixtures.message(1, role: "user", text: "Earlier"),
                       ChatUIFixtures.message(2, status: ChatMessageStatus.partial)],
            lease: ChatFeed.Lease(owner: "desktop", turnID: "t2")
        )))
        composer.draft = "And then?"
        let queued = await composer.send()
        XCTAssertFalse(queued)
        XCTAssertNil(composer.provisional, "queued: the queue shows it, not a bubble")
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return Self.started
        }
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [
            ChatUIFixtures.message(1, role: "user", text: "Earlier"),
            ChatUIFixtures.message(2, text: "Done.")
        ])))
        _ = await client.nextOp()
        XCTAssertEqual(composer.provisional?.text, "And then?")
        XCTAssertEqual(composer.provisional?.clientKey, composer.inFlightKey)
        await gate.release()
        await until(composer.provisional?.userMessageID == 3, "applied, it waits for its row")
    }

    // MARK: - Review round 2

    /// The queued head on its way shows as the bubble, not also in the strip; it stays queued until its echo, and a
    /// refused one comes back.
    func testAQueuedHeadOnItsWayLeavesTheStripAndARefusedOneComesBack() async {
        await queueBehindARunningTurn("And then?")
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .refused(code: "invalid", message: "No.")
        }
        endTheRunningTurn()
        _ = await client.nextOp()
        XCTAssertEqual(composer.visibleQueued.map(\.preview), ["And then?"], "before the bubble shows, the strip has it")
        await drawDelayPasses()
        XCTAssertEqual(composer.queued.count, 1, "still queued until its echo")
        XCTAssertTrue(composer.visibleQueued.isEmpty, "the bubble shows it: the strip does not")
        await gate.release()
        await until(composer.provisional == nil, "refused: the bubble goes")
        XCTAssertTrue(composer.draft.contains("And then?"), "the refused message comes back to the field")
        XCTAssertEqual(composer.visibleQueued, composer.queued)
    }

    /// Same words from elsewhere with another skill (or other mentions) do not take the bubble; this send's composed
    /// text does.
    func testSameBodyAnotherSkillIsNotTheSend() {
        let turn = ChatProvisionalTurn(clientKey: "k", text: "Hello", ownerMessageFloor: 1, skill: "review",
                                       mentionTokens: ["person:U1"])
        let other = "Use skill other: load it with load_skill first.\n\nHello\n\nREFERENCED: person:U1 \"Anna\""
        XCTAssertFalse(ChatProvisionalTurn.isMatched(turn, in: [ChatUIFixtures.message(3, role: "user", text: other)]))
        let noMention = "Use skill review: load it with load_skill first.\n\nHello"
        XCTAssertFalse(ChatProvisionalTurn.isMatched(turn, in: [ChatUIFixtures.message(3, role: "user", text: noMention)]))
        XCTAssertFalse(ChatProvisionalTurn.isMatched(Self.turn(), in: [ChatUIFixtures.message(3, role: "user", text: noMention)]),
                       "a plain send is not a skill's message of the same words")
        let own = "Use skill review: load it with load_skill first.\n\nHello\n\nREFERENCED: person:U1 \"Anna\""
        XCTAssertTrue(ChatProvisionalTurn.isMatched(turn, in: [ChatUIFixtures.message(3, role: "user", text: own)]))
    }

    /// A send of files alone after an applied text send leaves no stale bubble with the wrong caption.
    func testAFilesOnlySendClearsTheEarlierBubble() async {
        client.respond { _ in Self.started }
        composer.draft = "Hello"
        await composer.send()
        XCTAssertNotNil(composer.provisional, "applied; its row is not in the feed yet")
        composer.draft = ""
        composer.hasShellAttachments = true // the phone's staged files
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .applied(.turn(ChatTurnStarted(userMessageID: 5, assistantMessageID: 6, turnID: "t6")))
        }
        let send = Task { await composer.send() }
        _ = await client.nextOp()
        XCTAssertNil(composer.provisional, "files alone: no words, and the old bubble goes")
        XCTAssertFalse(composer.provisionalIsDue)
        XCTAssertNil(conversation.feedContext(composer: composer, partActions: ChatPartActions()).provisional)
        await gate.release()
        _ = await send.value
    }

    /// Applied, the bubble reads "picked up" even when the client has already forgotten the send (`.sending`).
    func testAnAppliedBubbleReadsPickedUpWhateverTheClientSays() async {
        client.respond { _ in Self.started }
        composer.draft = "Hello"
        await composer.send()
        await drawDelayPasses()
        XCTAssertEqual(client.sendStage(clientKey: composer.provisional?.clientKey ?? ""), .sending)
        XCTAssertEqual(conversation.feedContext(composer: composer, partActions: ChatPartActions()).provisional?.caption,
                       ChatProvisionalTurn.receivedLine)
    }

    /// An applied echo that names no message (the Tune chat's) keeps the bubble, "picked up", until a row past its
    /// floor with its text lands.
    func testAnAppliedEchoWithNoIDKeepsTheBubbleUntilTheRow() async {
        client.respond { _ in .applied(.none) }
        composer.draft = "Hello"
        await composer.send()
        XCTAssertEqual(composer.provisional?.isApplied, true)
        XCTAssertNil(composer.provisional?.userMessageID)
        await drawDelayPasses()
        XCTAssertEqual(conversation.feedContext(composer: composer, partActions: ChatPartActions()).provisional?.caption,
                       ChatProvisionalTurn.receivedLine)
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(1, role: "user", text: "Hello")))
        XCTAssertNotNil(composer.provisional, "a row at the floor is an older one")
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(3, role: "user", text: "Hello")))
        XCTAssertNil(composer.provisional)
    }

    // MARK: - Review round 3

    /// The queued head's row lands before its echo: the bubble goes, and the head stays out of the strip (it never
    /// shows again under its own message) until the echo settles it.
    func testAQueuedHeadWhoseRowLandsStaysOutOfTheStripUntilItsEcho() async {
        await queueBehindARunningTurn("And then?")
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return Self.started
        }
        endTheRunningTurn()
        _ = await client.nextOp()
        await drawDelayPasses()
        XCTAssertTrue(composer.visibleQueued.isEmpty, "the bubble shows it")
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(3, role: "user", text: "And then?")))
        XCTAssertNil(composer.provisional, "the feed has its row: the bubble goes")
        XCTAssertEqual(composer.queued.count, 1, "still queued until its echo")
        XCTAssertTrue(composer.visibleQueued.isEmpty, "its row is in the feed: the strip does not show it again")
        await gate.release()
        await until(composer.queued.isEmpty, "the echo settles it")
        XCTAssertTrue(composer.visibleQueued.isEmpty)
    }

    /// A send of files alone between two sends of the same words keeps the floor the first echo named: the first
    /// send's row, landing late, does not take the second bubble.
    func testAFilesOnlySendKeepsTheAckedFloor() async {
        client.respond { _ in Self.started }
        composer.draft = "ok"
        await composer.send()
        _ = await client.nextOp() // so sendHeld waits for the third send's op, not this one
        XCTAssertEqual(composer.provisional?.userMessageID, 3, "acked as 3; its row is not in the feed yet")
        composer.draft = ""
        composer.hasShellAttachments = true
        client.respond { _ in .applied(.none) }
        await composer.send()
        _ = await client.nextOp()
        XCTAssertNil(composer.provisional)
        composer.hasShellAttachments = false
        let gate = Gate()
        let second = await sendHeld("ok", gate: gate,
                                    echo: .applied(.turn(ChatTurnStarted(userMessageID: 5, assistantMessageID: 6, turnID: "t6"))))
        XCTAssertEqual(composer.provisional?.ownerMessageFloor, 3, "the first echo's message is still the floor")
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(3, role: "user", text: "ok")))
        XCTAssertNotNil(composer.provisional, "the first send's row does not take the second bubble")
        await gate.release()
        _ = await second.value
    }

    /// An applied echo that names its message but no turn (the Tune chat's) does not make Stop this client's: a
    /// running turn without a lease offers no Stop of an empty id.
    func testAnEchoWithNoTurnIDNamesNoTurnToStop() async {
        client.respond { _ in .applied(.turn(ChatTurnStarted(userMessageID: 3, assistantMessageID: 0, turnID: ""))) }
        composer.draft = "Hello"
        await composer.send()
        XCTAssertEqual(composer.provisional?.userMessageID, 3, "the bubble waits for its own row")
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [
            ChatUIFixtures.message(1, role: "user", text: "Earlier"),
            ChatUIFixtures.message(2, text: "Hi."),
            ChatUIFixtures.message(4, status: ChatMessageStatus.pending)
        ])))
        XCTAssertTrue(conversation.isTurnRunning)
        XCTAssertNil(conversation.runningTurnID, "no turn id from the echo: Stop stays the feed's")
    }

    // MARK: - A host that takes messages while a turn runs

    /// Off unless a client says so: every other chat queues a send while a turn runs.
    func testTheProtocolDefaultQueuesWhileATurnRuns() async {
        XCTAssertFalse(DefaultsChatClient().takesTurnsWhileRunning(7))
        await queueBehindARunningTurn("Behind it")
        XCTAssertEqual(composer.queued.map(\.preview), ["Behind it"])
        XCTAssertTrue(client.ops.isEmpty)
        XCTAssertTrue(conversation.feedContext(composer: composer, partActions: ChatPartActions()).waiting.isEmpty)
    }

    func testAClientThatTakesTurnsSendsWhileATurnRuns() async {
        client.takesTurns = true
        client.respond { _ in .applied(.none) }
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(
            messages: [ChatUIFixtures.message(1, role: "user", text: "Earlier"),
                       ChatUIFixtures.message(2, status: ChatMessageStatus.partial)],
            lease: ChatFeed.Lease(owner: "desktop", turnID: "t2")
        )))
        composer.draft = "At once"
        XCTAssertFalse(composer.queuesSend)
        XCTAssertTrue(composer.canSend)
        let applied = await composer.send()
        XCTAssertTrue(applied)
        XCTAssertTrue(composer.queued.isEmpty)
        guard case .turn(let request)? = client.ops.first else { return XCTFail("the turn went: \(client.ops)") }
        XCTAssertEqual(request.text, "At once")
        XCTAssertEqual(composer.provisional?.text, "At once", "its bubble stays until the host shows it")

        composer.beginEditing(ChatUIFixtures.message(1, role: "user", text: "Earlier"))
        XCTAssertFalse(composer.canSend, "an edit still waits for the turn")
    }

    /// The host's own record of a taken send takes the bubble's place, before the echo or after it, for good.
    func testAHostTakenSendGivesItsBubbleUp() async {
        let gate = Gate()
        let send = await sendHeld("Taken", gate: gate, echo: .applied(.none))
        composer.endProvisional(clientKey: "another")
        XCTAssertNotNil(composer.provisional)
        composer.endProvisional(clientKey: composer.provisional?.clientKey ?? "")
        XCTAssertNil(composer.provisional)
        XCTAssertEqual(composer.draft, "Taken", "the text stays until the echo")
        await gate.release()
        _ = await send.value
        XCTAssertNil(composer.provisional)
        XCTAssertEqual(composer.draft, "")
    }

    // MARK: - Queue helpers

    private func queueBehindARunningTurn(_ text: String) async {
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(
            messages: [ChatUIFixtures.message(1, role: "user", text: "Earlier"),
                       ChatUIFixtures.message(2, status: ChatMessageStatus.partial)],
            lease: ChatFeed.Lease(owner: "desktop", turnID: "t2")
        )))
        composer.draft = text
        let queued = await composer.send()
        XCTAssertFalse(queued)
    }

    private func endTheRunningTurn() {
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [
            ChatUIFixtures.message(1, role: "user", text: "Earlier"),
            ChatUIFixtures.message(2, text: "Done.")
        ])))
    }
}

/// A client that keeps every `ChatClient` default (it answers nothing).
private struct DefaultsChatClient: ChatClient {
    func send(_ op: ChatOperation) async throws -> ChatEcho { .refused(code: "unsupported", message: "") }
    func feed(_ conversation: Int64) -> AsyncStream<ChatFeedUpdate> { AsyncStream { $0.finish() } }
    func list() -> AsyncStream<ChatListUpdate> { AsyncStream { $0.finish() } }
    var reachability: AsyncStream<ChatReachability> { AsyncStream { $0.finish() } }
}
