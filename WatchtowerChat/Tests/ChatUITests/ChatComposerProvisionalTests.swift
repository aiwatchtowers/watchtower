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
        userMessageID: Int64? = nil,
        startedAt: Date = Date(timeIntervalSince1970: 1_000)
    ) -> ChatProvisionalTurn {
        ChatProvisionalTurn(clientKey: "k", text: text, startedAt: startedAt, ownerMessageFloor: floor,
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
        XCTAssertFalse(composer.provisionalIsDue)
        XCTAssertNil(conversation.feedContext(composer: composer, partActions: ChatPartActions()).provisional,
                     "not due: no bubble and no row")
        await drawDelayPasses()
        XCTAssertEqual(conversation.feedContext(composer: composer, partActions: ChatPartActions()).provisional?.turn.text,
                       "Hello")
        await gate.release()
        _ = await send.value
    }

    func testCaptionPerStage() {
        XCTAssertEqual(ChatProvisionalTurn.caption(.sending, waitingLine: nil), "Sending…")
        XCTAssertEqual(ChatProvisionalTurn.caption(.received, waitingLine: nil), "Tower picked it up")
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
        let gate = Gate()
        let send = await sendHeld("Hello", gate: gate)
        let stored = "Use skill review: load it with load_skill first.\n\nHello\n\nREFERENCED: person:U1 \"Anna\""
        XCTAssertEqual(ChatOwnerText.displayParts(stored).body, "Hello", "the row shows the owner's words")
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
}
