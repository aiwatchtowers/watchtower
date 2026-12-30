import ChatUI
import ChatWire
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// A send of the iPhone's Watchman chat: the field settles once, the model and the kept draft hold the text until the
/// Mac applied it (CHAT-01), and the bubble's word never goes back.
@MainActor
final class WatchmanSendTests: WatchmanBranchHarness {
    private let sentText = "Hold the release"
    private let busyLine = "This chat is already answering. Wait for it or stop it."

    // MARK: - Helpers

    /// The owner types in the field, as the text view writes it, and the pane keeps the draft.
    private func type(_ session: InboxTuneSession, _ text: String) {
        session.composer.typedDraft = text
        session.keepDraft()
    }

    private var turns: Int { recorder.sent.filter { $0.kind == .tuneTurn }.count }

    /// Types and sends; returns the turn's 1-based send index.
    private func send(_ session: InboxTuneSession, _ text: String) async throws -> Int {
        let before = turns
        type(session, text)
        session.send()
        try await pollBounded({ self.turns > before }, "tune_turn sent")
        session.keepDraft()
        return try XCTUnwrap(recorder.sent.lastIndex { $0.kind == .tuneTurn }) + 1
    }

    private func key(_ turn: Int) throws -> String {
        try TuneTurnParams(wireParams: recorder.sent[turn - 1].params).clientKey
    }

    private func apply(_ center: ChatsCenter, _ turn: Int, message: Int64 = 4) {
        center.receiveApplied(applied(turn, .tuneTurn, ["owner_message_id": .integer(message)]))
    }

    private func queue(_ center: ChatsCenter, _ turn: Int, echo: ActionStatus?) {
        var snapshot = center.snapshot
        snapshot.queued[RecordingChatSender.actionID(turn)] = QueuedChatAction(
            kind: .tuneTurn, params: recorder.sent[turn - 1].params, echoStatus: echo
        )
        center.apply(snapshot)
    }

    /// The same chat opened again (its screen was closed, or rebuilt).
    private func reopened(_ center: ChatsCenter, sentBy recorder: RecordingChatSender) async throws -> InboxTuneSession {
        let starts = { recorder.sent.filter { $0.kind == .watchmanChatStart }.count }
        let before = starts()
        let made = center.watchmanChat(sessionID: 412, targetID: 318, deviceID: Self.phone)
        made.setVisible(true)
        made.follow(Self.inputs())
        addTeardownBlock { @MainActor in made.setVisible(false) }
        try await pollBounded({ starts() > before }, "watchman_chat_start sent again")
        let index = try XCTUnwrap(recorder.sent.lastIndex { $0.kind == .watchmanChatStart }) + 1
        center.receiveApplied(applied(index, .watchmanChatStart, ["conversation_id": .integer(Self.chat)]))
        try await pollBounded({ made.conversation.conversationID == Self.chat && made.conversation.reachability == .connected }, "on chat 9")
        return made
    }

    private func reopened(_ center: ChatsCenter) async throws -> InboxTuneSession {
        try await reopened(center, sentBy: recorder)
    }

    private func patienceRanOut(_ count: Int) async throws {
        try await pollBounded({ self.sleeper.requested.filter { $0 == ChatSendCoordinator.echoPatience }.count >= count }, "waiting")
        sleeper.tick()
    }

    // MARK: - The field

    func testFieldIsEmptyAtOnceAndTheModelKeepsTheText() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let turn = try await send(made, sentText)
        XCTAssertEqual(made.composer.typedDraft, "", "the bubble shows the text, the field is empty")
        XCTAssertEqual(made.composer.draft, sentText, "the model keeps it until the Mac applied it")
        XCTAssertEqual(center.drafts.draft(Self.chat).text, sentText, "and so does the kept draft")
        XCTAssertEqual(made.composer.provisional?.text, sentText)
        apply(center, turn)
        try await pollBounded({ !made.composer.isSending }, "applied")
        XCTAssertEqual(made.composer.draft, "")
        made.keepDraft()
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "")
    }

    /// The field is empty from the send on: a running reply, a lost link and the chat built again never bring the
    /// text back into it.
    func testFieldStaysEmptyThroughReplyReconnectAndRebuild() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let turn = try await send(made, sentText)
        publish(center, Self.record(running: true))
        XCTAssertEqual(made.composer.typedDraft, "", "a reply runs")
        made.follow(Self.inputs(mac: .offline))
        XCTAssertEqual(made.composer.typedDraft, "", "the Mac is away")
        made.follow(Self.inputs())
        XCTAssertEqual(made.composer.typedDraft, "", "and back")
        made.setVisible(false)

        let second = try await reopened(center)
        XCTAssertEqual(second.composer.typedDraft, "", "the chat built again")
        XCTAssertEqual(second.composer.draft, sentText, "its model has the text")
        XCTAssertNotNil(second.composer.hold, "and Send waits, so it never goes twice")
        type(second, "and tell me why")
        apply(center, turn)
        try await pollBounded({ second.composer.hold == nil }, "applied")
        XCTAssertEqual(second.composer.draft, "and tell me why", "only the sent part left")
        XCTAssertEqual(center.drafts.draft(Self.chat).text, "and tell me why")
        XCTAssertEqual(turns, 1)
    }

    func testTypedTextStaysOnApplied() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let turn = try await send(made, sentText)
        type(made, "  and the notes \n")
        XCTAssertEqual(made.composer.typedDraft, "  and the notes \n")
        XCTAssertEqual(made.composer.draft, sentText + "\n  and the notes \n")
        apply(center, turn)
        try await pollBounded({ !made.composer.isSending }, "applied")
        XCTAssertEqual(made.composer.draft, "  and the notes \n", "exactly what was typed")
    }

    func testRefusalPutsTheSentTextBeforeTheTypedOne() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let turn = try await send(made, sentText)
        type(made, "and the notes")
        refuse(center, turn, .conversationBusy, busyLine)
        try await pollBounded({ !made.composer.isSending }, "refused")
        XCTAssertEqual(made.composer.typedDraft, sentText + "\nand the notes")
        XCTAssertEqual(made.composer.notice, busyLine)
        let again = try await send(made, made.composer.typedDraft)
        XCTAssertNotEqual(try key(again), try key(turn), "another message, another key")
    }

    /// Refused after its screen closed: the chat opened again shows the text once, with the Mac's reason.
    func testRefusedSendComesBackOnceWithTheReason() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let turn = try await send(made, sentText)
        type(made, "and the notes")
        made.setVisible(false)
        refuse(center, turn, .conversationBusy, busyLine)
        try await pollBounded({ !made.composer.isSending }, "refused")

        let second = try await reopened(center)
        XCTAssertEqual(second.composer.typedDraft, sentText + "\nand the notes")
        XCTAssertEqual(second.notice, busyLine)
        publish(center, Self.record(running: true))
        publish(center, Self.record())
        XCTAssertEqual(second.composer.typedDraft, sentText + "\nand the notes", "once")
        type(second, "Hold it")
        XCTAssertNil(second.notice, "the next edit clears the reason")
    }

    /// The chat opened again while the send was on its way hides it until the Mac refused it.
    func testARefusalReachesTheReopenedChat() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let turn = try await send(made, sentText)
        made.setVisible(false)
        let second = try await reopened(center)
        type(second, "and the notes")
        XCTAssertEqual(second.composer.typedDraft, "and the notes")
        refuse(center, turn, .conversationBusy, busyLine)
        try await pollBounded({ second.composer.typedDraft == self.sentText + "\nand the notes" }, "back, ahead of the typed text")
        try await pollBounded({ second.notice == self.busyLine }, "with the reason")
        XCTAssertNil(second.composer.hold)
    }

    /// The bubble as the chat's feed draws it.
    private func bubble(_ session: InboxTuneSession) -> ChatFeedProvisional? {
        session.feedContext(openURL: { _ in }, copy: { _ in }).provisional
    }

    /// The record with the message a send became.
    private func land(_ center: ChatsCenter, _ id: Int64, on session: InboxTuneSession) async throws {
        let rows = center.snapshot.tuneFeeds[Self.chat]?.feed.messages ?? []
        publish(center, Self.record(messages: rows + [ChatFixture.message(id, "user", sentText)]))
        try await pollBounded({ session.conversation.messages.count == rows.count + 1 }, "the message shows")
    }

    /// The chat opened again while a send is on its way shows its bubble, once, until the feed has the message.
    func testAReopenedChatShowsTheBubbleUntilTheMessageShows() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        // The same words were said before: that row is not this send's.
        try await land(center, 4, on: made)
        let turn = try await send(made, sentText)
        made.setVisible(false)

        let second = try await reopened(center)
        XCTAssertEqual(bubble(second)?.turn.text, sentText)
        XCTAssertEqual(bubble(second)?.turn.clientKey, try key(turn))
        XCTAssertEqual(bubble(second)?.caption, ChatProvisionalTurn.sendingLine)
        queue(center, turn, echo: .received)
        XCTAssertEqual(bubble(second)?.caption, "Received")
        apply(center, turn, message: 5)
        try await pollBounded({ second.composer.hold == nil }, "applied")
        XCTAssertEqual(bubble(second)?.caption, "Received", "it stays until the feed has the message")
        XCTAssertEqual(second.composer.typedDraft, "")
        try await land(center, 5, on: second)
        XCTAssertNil(bubble(second), "the message took its place")
        second.updateHold()
        XCTAssertNil(second.composer.provisional, "and it never comes back")
    }

    /// The Mac's row comes before its answer: the bubble goes with the row, not with the answer.
    func testAReopenedChatDropsTheBubbleOnceTheRowIsThere() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let turn = try await send(made, sentText)
        try await land(center, 4, on: made)
        made.setVisible(false)
        let second = try await reopened(center)
        try await pollBounded({ second.conversation.messages.count == 3 }, "the record shows")
        XCTAssertNil(bubble(second), "opened after the row landed")
        apply(center, turn)
        try await pollBounded({ second.composer.hold == nil }, "applied")
        XCTAssertNil(bubble(second))
    }

    func testARefusalTakesTheReopenedChatsBubble() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let turn = try await send(made, sentText)
        made.setVisible(false)
        let second = try await reopened(center)
        XCTAssertNotNil(bubble(second))
        refuse(center, turn, .conversationBusy, busyLine)
        try await pollBounded({ second.composer.hold == nil }, "refused")
        XCTAssertNil(bubble(second), "the text is in the field")
        XCTAssertEqual(second.composer.typedDraft, sentText)
    }

    /// The next run of the app after a kill, its outbox still holding the send.
    private func relaunched(_ copy: ChatOfflineCopy) throws -> ChatsCenter {
        try copy.saveOutgoing(ChatOutgoingSend(
            clientKey: "k1", conversationID: Self.chat, mode: "send", messageID: nil, text: sentText, draftText: sentText,
            quotes: [], files: [], createdAt: ChatFixture.now, tune: true
        ))
        let sleeper: TickSleeper = sleeper
        let center = ChatsCenter(sender: recorder.sender, copy: copy, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        var queued = ChatsSnapshot()
        queued.queued = ["q1": QueuedChatAction(kind: .tuneTurn, params: try TuneTurnParams(
            conversationID: Self.chat, text: sentText, clientKey: "k1").wireParams())]
        center.apply(queued)
        return center
    }

    /// The app was killed: the next run shows the send it recovered as a bubble, not in the field, until the Mac
    /// settles it.
    func testRelaunchHidesARecoveredSendUntilItSettles() async throws {
        let copy = try ChatOfflineCopy(path: nil)
        let center = try relaunched(copy)
        let made = try await reopened(center)
        XCTAssertEqual(made.composer.typedDraft, "", "on its way: not in the field")
        XCTAssertNotNil(made.composer.hold)
        XCTAssertEqual(center.sending.pending[Self.chat]?.text, sentText, "kept")
        XCTAssertEqual(bubble(made)?.turn.text, sentText, "it shows as a bubble")
        XCTAssertEqual(bubble(made)?.caption, ChatText.waitingForHub(.mac))
        type(made, "and the notes")
        XCTAssertEqual(made.composer.typedDraft, "and the notes")
        XCTAssertNotNil(bubble(made))

        var refused = center.snapshot
        refused.queued = [:]
        refused.failures = ["q1": ChatActionFailure(reason: .conversationBusy, message: busyLine)]
        center.apply(refused)
        XCTAssertEqual(made.composer.typedDraft, sentText + "\n\nand the notes", "refused: back in the field, ahead of the typed text")
        XCTAssertNil(bubble(made))
        XCTAssertNil(made.composer.hold)
        XCTAssertEqual(made.notice, busyLine)
        XCTAssertTrue(try copy.outgoing().sends.isEmpty)
    }

    /// The other end of a recovered send: applied, its bubble waits for the message and the typed text stays.
    func testRelaunchKeepsTheBubbleOfAnAppliedSendUntilItsMessage() async throws {
        let copy = try ChatOfflineCopy(path: nil)
        let center = try relaunched(copy)
        let made = try await reopened(center)
        publish(center, Self.record())
        try await pollBounded({ made.conversation.messages.count == 2 }, "the record shows")
        type(made, "and the notes")
        var echo = ActionRequestPayload(id: "q1", kind: .tuneTurn, entityID: nil, createdAt: ChatFixture.now)
        echo.status = .applied
        echo.result = ["owner_message_id": .integer(4)]
        center.receiveApplied(echo)
        XCTAssertNil(made.composer.hold)
        XCTAssertEqual(made.composer.typedDraft, "and the notes")
        XCTAssertEqual(bubble(made)?.caption, "Received")
        try await land(center, 4, on: made)
        XCTAssertNil(bubble(made))
        XCTAssertTrue(try copy.outgoing().sends.isEmpty)
    }

    /// In a chat opened again the lost first try and its resend are one wait: the field stays empty and held.
    func testALostTryNeverOpensTheReopenedChat() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let first = try await send(made, sentText)
        made.setVisible(false)
        let second = try await reopened(center)
        // Every report of the coordinator is a moment the field may change.
        var opened: [String] = []
        let report = center.sending.onPendingChange
        center.sending.onPendingChange = {
            report?()
            if second.composer.hold == nil || !second.composer.typedDraft.isEmpty { opened.append(second.composer.typedDraft) }
        }
        try await patienceRanOut(3)
        try await pollBounded({ self.turns == 2 }, "sent again")
        XCTAssertEqual(opened, [], "one message on its way, one wait")
        XCTAssertEqual(second.composer.typedDraft, "")
        XCTAssertNotNil(second.composer.hold)
        XCTAssertNotNil(bubble(second))
        type(second, "and the notes")
        XCTAssertFalse(second.composer.canSend)
        second.send()
        let again = try XCTUnwrap(recorder.sent.lastIndex { $0.kind == .tuneTurn }) + 1
        XCTAssertEqual(try key(again), try key(first))
        apply(center, again)
        try await pollBounded({ second.composer.hold == nil }, "applied")
        XCTAssertEqual(second.composer.draft, "and the notes", "the typed text alone is the next message")
        XCTAssertEqual(turns, 2, "never sent together with the old one")
    }

    /// The first try is lost and the Mac is gone, so nothing is sent again: the wait ends and the text comes back.
    func testALostTryWithNoResendGivesTheTextBack() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        _ = try await send(made, sentText)
        made.setVisible(false)
        let second = try await reopened(center)
        made.follow(Self.inputs(mac: .offline))
        try await patienceRanOut(3)
        try await pollBounded({ !made.composer.isSending }, "gave up")
        try await pollBounded({ second.composer.typedDraft == self.sentText }, "back in the field")
        XCTAssertNil(second.composer.hold)
        XCTAssertNil(bubble(second))
        XCTAssertNil(center.sending.pending[Self.chat])
        XCTAssertEqual(turns, 1)
    }

    /// The words typed while the chat opens again are the reader's, also when they equal the message on its way.
    func testTheSameWordsTypedWhileTheChatOpensStay() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let turn = try await send(made, "ok")
        made.setVisible(false)

        let second = center.watchmanChat(sessionID: 412, targetID: 318, deviceID: Self.phone)
        second.setVisible(true)
        second.follow(Self.inputs())
        addTeardownBlock { @MainActor in second.setVisible(false) }
        let starts = { self.recorder.sent.filter { $0.kind == .watchmanChatStart }.count }
        try await pollBounded({ starts() == 2 }, "watchman_chat_start sent again")
        second.composer.typedDraft = "ok"
        center.receiveApplied(applied(try sentIndex(.watchmanChatStart), .watchmanChatStart, ["conversation_id": .integer(Self.chat)]))
        try await pollBounded({ second.conversation.conversationID == Self.chat }, "on chat 9")
        XCTAssertEqual(second.composer.typedDraft, "ok", "typed here")
        XCTAssertEqual(second.composer.draft, "ok\nok")
        apply(center, turn)
        try await pollBounded({ second.composer.hold == nil }, "applied")
        XCTAssertEqual(second.composer.draft, "ok", "only the sent one left")
    }

    // MARK: - Files

    /// A message is one thing: its files leave the field with its text and come back with it on a refusal.
    func testFilesAreHiddenWithTheirMessage() async throws {
        var uploads: [ChatAttachmentUploadPayload] = []
        let center = ChatFixture.center(recorder, sleeper: sleeper, uploads: ChatUploads { payload, _ in uploads.append(payload) })
        let made = try await openedWatchman(center)
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: Self.chat))
        XCTAssertEqual(made.shownFiles.map(\.name), ["notes.md"])
        type(made, sentText)
        made.send()
        try await pollBounded({ uploads.count == 1 }, "upload sent")
        XCTAssertEqual(made.shownFiles, [], "on its way with its text")
        var echo = try XCTUnwrap(uploads.first)
        echo.status = .applied
        echo.attachmentID = 501
        center.sending.receiveUpload(echo)
        try await pollBounded({ self.turns == 1 }, "tune_turn sent")
        XCTAssertNil(center.attach(data: Data("later".utf8), fileName: "later.md", conversation: Self.chat))
        XCTAssertEqual(made.shownFiles.map(\.name), ["later.md"], "a file added meanwhile shows")
        made.setVisible(false)
        let second = try await reopened(center)
        XCTAssertEqual(second.shownFiles.map(\.name), ["later.md"], "in the chat opened again too")

        refuse(center, try sentIndex(.tuneTurn), .conversationBusy, busyLine)
        try await pollBounded({ second.composer.typedDraft == self.sentText }, "the text is back")
        XCTAssertEqual(second.shownFiles.map(\.name), ["notes.md", "later.md"], "and its file with it")
    }

    func testLostAnswerResendsOnceUnderTheSameKey() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let first = try await send(made, sentText)
        // The start's own wait was the first; the turn's is the second.
        try await patienceRanOut(2)
        try await pollBounded({ self.turns == 2 }, "sent again")
        let second = try XCTUnwrap(recorder.sent.lastIndex { $0.kind == .tuneTurn }) + 1
        XCTAssertEqual(try key(second), try key(first), "the Mac answers the same key with the first turn")
        XCTAssertEqual(made.composer.typedDraft, "", "still on its way")
        apply(center, second)
        try await pollBounded({ !made.composer.isSending }, "applied")
        XCTAssertEqual(made.composer.draft, "")
        XCTAssertEqual(turns, 2, "one resend")
    }

    // MARK: - The word under the bubble

    func testReceivedNeverGoesBackToSending() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let turn = try await send(made, sentText)
        let caption = { made.feedContext(openURL: { _ in }, copy: { _ in }).provisional?.caption }
        XCTAssertEqual(caption(), ChatProvisionalTurn.sendingLine)
        queue(center, turn, echo: .received)
        XCTAssertEqual(caption(), "Received")
        // The row leaves the outbox before the answer reaches the send, or its echo is read again without the word.
        queue(center, turn, echo: nil)
        XCTAssertEqual(caption(), "Received", "never back to Sending…")
        try await patienceRanOut(2)
        try await pollBounded({ self.turns == 2 || center.sending.pending[Self.chat]?.isStalled == true }, "the patience ran out")
        XCTAssertEqual(caption(), "Received", "the Mac has it: no waiting line either")
    }

    /// The Mac took the send and closed before its answer: the phone's copy stays until `applied`.
    func testEchoWithoutAppliedKeepsTheCopy() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let turn = try await send(made, sentText)
        queue(center, turn, echo: .received)
        XCTAssertEqual(try center.copy.outgoing().sends.map(\.text), [sentText])
        XCTAssertEqual(made.composer.draft, sentText)
        XCTAssertEqual(made.composer.typedDraft, "")
        apply(center, turn)
        try await pollBounded({ !made.composer.isSending }, "applied")
        XCTAssertTrue(try center.copy.outgoing().sends.isEmpty, "applied: nothing kept")
    }
}
