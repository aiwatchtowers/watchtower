import ChatUI
import ChatWire
import WatchtowerChatText
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Quote-reply in the Watchman goal chat on the iPhone (#3014 C3): the feed's Quote goes into the ChatUI composer,
/// and the turn's text is `ChatQuoteReply.compose` of the quotes and the typed words — the text the Mac's goal chat
/// (`EmbeddedChatEngine`) and the main chat send. The Inbox Tune sheet offers no Quote.
@MainActor
final class WatchmanQuoteTests: XCTestCase {
    private var sleeper: TickSleeper!
    private var recorder: RecordingChatSender!
    private static let phone = "PHONE-0000-4000-8000-000000000001"
    private static let chat: Int64 = 9

    override func setUp() async throws {
        sleeper = TickSleeper()
        recorder = RecordingChatSender()
    }

    override func tearDown() async throws {
        sleeper.cancelAll()
    }

    private func applied(_ index: Int, _ kind: ActionKind, _ result: [String: JSONValue]) -> ActionRequestPayload {
        var echo = ActionRequestPayload(id: RecordingChatSender.actionID(index), kind: kind, entityID: nil, createdAt: ChatFixture.now)
        echo.status = .applied
        echo.result = result
        return echo
    }

    /// A session's Watchman chat on screen, its `watchman_chat_start` answered with chat 9.
    private func openedWatchman(_ center: ChatsCenter) async throws -> InboxTuneSession {
        let made = center.watchmanChat(sessionID: 412, targetID: 318, deviceID: Self.phone)
        made.setVisible(true)
        made.follow(ChatFixture.inputs(heartbeat: nil, grant: ChatFixture.grant(chat: true, device: Self.phone), mac: .online))
        addTeardownBlock { @MainActor in made.setVisible(false) }
        let started = { self.recorder.sent.firstIndex { $0.kind == .watchmanChatStart } }
        try await pollBounded({ started() != nil }, "watchman_chat_start sent")
        center.receiveApplied(applied(try XCTUnwrap(started()) + 1, .watchmanChatStart, ["conversation_id": .integer(Self.chat)]))
        try await pollBounded({ made.conversation.conversationID == Self.chat && made.conversation.reachability == .connected }, "on chat 9")
        return made
    }

    private func quote(_ made: InboxTuneSession) throws -> (String) -> Void {
        try XCTUnwrap(made.feedContext(openURL: { _ in }, copy: { _ in }).rowActions.quote, "the Watchman chat quotes")
    }

    private func turnIndex() throws -> Int {
        try XCTUnwrap(recorder.sent.firstIndex { $0.kind == .tuneTurn }) + 1
    }

    /// Sends the composer and returns once its `tune_turn` is out.
    private func sending(_ made: InboxTuneSession) async throws -> Task<Bool, Never> {
        let send = Task { await made.composer.send() }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "tune_turn sent")
        return send
    }

    private func finished(_ task: Task<Bool, Never>) async throws -> Bool {
        let box = Box()
        Task { @MainActor in
            box.sent = await task.value
            box.done = true
        }
        try await pollBounded({ box.done }, "the send finished")
        return box.sent
    }

    func testQuoteComposesIntoTheTurn() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        try quote(made)("the plan has two phases")
        made.composer.quotes[0].comment = "why two?"
        made.composer.draft = "explain"
        made.keepDraft()
        XCTAssertEqual(center.drafts.draft(Self.chat).quotes.map(\.quote), ["the plan has two phases"], "kept with the chat")
        let expected = try XCTUnwrap(ChatQuoteReply.compose(quotes: made.composer.quotes, typed: "explain"))
        XCTAssertEqual(expected, """
        About these parts of your answers:

        1. On this passage:
        > the plan has two phases
        why two?

        explain
        """, "the format the Mac's goal chat sends")

        let send = try await sending(made)
        XCTAssertEqual(try recorder.params(TuneTurnParams.self).first?.text, expected)
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["owner_message_id": .integer(40)]))
        let sent = try await finished(send)
        XCTAssertTrue(sent)
        XCTAssertTrue(made.composer.quotes.isEmpty, "an applied turn took its quotes")
        XCTAssertEqual(made.composer.draft, "")
    }

    /// Quotes alone are a message, as in the main chat.
    func testQuotesAloneAreSent() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        XCTAssertFalse(made.composer.canSend)
        try quote(made)("the plan has two phases")
        XCTAssertTrue(made.composer.canSend)
        let send = try await sending(made)
        XCTAssertEqual(try recorder.params(TuneTurnParams.self).first?.text,
                       ChatQuoteReply.compose(quotes: [ChatQuoteDraft(quote: "the plan has two phases", comment: "")], typed: ""))
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["owner_message_id": .integer(40)]))
        _ = try await finished(send)
    }

    /// A refused turn (the Mac could not start it) keeps the quotes and the typed text in the composer.
    func testRefusedTurnKeepsTheQuotes() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        try quote(made)("the plan has two phases")
        made.composer.draft = "explain"
        let send = try await sending(made)
        var snapshot = center.snapshot
        snapshot.failures[RecordingChatSender.actionID(try turnIndex())] =
            ChatActionFailure(reason: .writeFailed, message: "Your Mac couldn't start this reply")
        center.apply(snapshot)
        let sent = try await finished(send)
        XCTAssertFalse(sent)
        XCTAssertEqual(made.composer.quotes.map(\.quote), ["the plan has two phases"])
        XCTAssertEqual(made.composer.draft, "explain", "the typed words come back without the quotes folded in")
        XCTAssertEqual(made.composer.line, "Your Mac couldn't start this reply")
    }

    /// A send refused while the app was dead comes back into the kept draft with its quotes (the coordinator's
    /// restore): the open field takes them while the owner has not changed its quotes since; the owner's own
    /// removal is never undone by a later draft change.
    func testQuotesRestoredIntoTheKeptDraftComeBackToTheField() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let restored = ChatQuoteDraft(quote: "the plan has two phases", comment: "")
        center.drafts.restore(ChatDraft(text: "explain", quotes: [restored]), conversation: Self.chat)
        XCTAssertEqual(made.composer.quotes, [restored])
        XCTAssertEqual(made.composer.draft, "explain")

        // The owner removes the quote; the kept draft still holds it (the sheet's onChange has not kept the field
        // yet) when another change of the kept draft arrives: the field does not take the quote back.
        made.composer.quotes = []
        XCTAssertEqual(center.drafts.draft(Self.chat).quotes, [restored], "the kept draft still has it")
        center.drafts.setNotice("later", conversation: Self.chat)
        XCTAssertTrue(made.composer.quotes.isEmpty, "a removed quote stays removed")
    }

    /// A quote added while a turn waits for its echo is not in that turn, and stays once the turn is applied; the
    /// sent quote leaves both the field and the kept draft.
    func testQuoteAddedDuringASendSurvivesTheEcho() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        try quote(made)("the plan has two phases")
        made.composer.draft = "explain"
        made.keepDraft()
        let send = try await sending(made)
        try quote(made)("the budget is fixed")
        made.keepDraft()
        let text = try XCTUnwrap(recorder.params(TuneTurnParams.self).first?.text)
        XCTAssertFalse(text.contains("the budget is fixed"), "the new quote is not in the turn on its way")
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["owner_message_id": .integer(40)]))
        let sent = try await finished(send)
        XCTAssertTrue(sent)
        XCTAssertEqual(made.composer.quotes.map(\.quote), ["the budget is fixed"], "only the sent quote left the field")
        XCTAssertEqual(made.composer.draft, "")
        made.keepDraft()
        XCTAssertEqual(center.drafts.draft(Self.chat).quotes.map(\.quote), ["the budget is fixed"], "and the kept draft")
    }

    /// Text typed while the chat opens joins a kept draft that has quotes: the kept text and quotes go first, a quote
    /// the field already holds is not doubled.
    func testTypedFieldTakesTheKeptQuotesWhenTheChatOpens() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = center.watchmanChat(sessionID: 412, targetID: 318, deviceID: Self.phone)
        made.setVisible(true)
        made.follow(ChatFixture.inputs(heartbeat: nil, grant: ChatFixture.grant(chat: true, device: Self.phone), mac: .online))
        addTeardownBlock { @MainActor in made.setVisible(false) }
        let started = { self.recorder.sent.firstIndex { $0.kind == .watchmanChatStart } }
        try await pollBounded({ started() != nil }, "watchman_chat_start sent")
        let kept = ChatQuoteDraft(quote: "the plan has two phases", comment: "why two?")
        let own = ChatQuoteDraft(quote: "the budget is fixed", comment: "")
        center.drafts.restore(ChatDraft(text: "from before", quotes: [kept, own]), conversation: Self.chat)
        made.composer.draft = "typed now"
        made.composer.quotes = [own]
        center.receiveApplied(applied(try XCTUnwrap(started()) + 1, .watchmanChatStart, ["conversation_id": .integer(Self.chat)]))
        try await pollBounded({ made.conversation.conversationID == Self.chat }, "on chat 9")
        XCTAssertEqual(made.composer.draft, "from before\n\ntyped now")
        XCTAssertEqual(made.composer.quotes, [kept, own], "kept quotes first, the one already there not doubled")
        XCTAssertEqual(center.drafts.draft(Self.chat).quotes, [kept, own], "and kept with the chat")
    }

    func testInboxTuneOffersNoQuote() {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let inbox = center.tuneSession(folderID: 7, deviceID: Self.phone)
        XCTAssertNil(inbox.feedContext(openURL: { _ in }, copy: { _ in }).rowActions.quote)
    }
}

@MainActor
private final class Box {
    var done = false
    var sent = false
}
